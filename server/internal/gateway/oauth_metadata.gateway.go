package gateway

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

// ClientMetadataFetcher fetches OAuth client ID metadata documents. Because
// anyone can make kb fetch a URL by naming it as a client_id, it only connects
// to public unicast addresses (checked on the address actually dialed, after
// DNS, so a name that resolves to an internal address is refused), never uses
// a proxy, follows no redirects, sends no cookies or credentials, and reads at
// most domain.MaxOAuthClientMetadataBytes within domain.OAuthClientMetadataTimeout.
type ClientMetadataFetcher struct {
	client *http.Client
}

// NewClientMetadataFetcher returns a fetcher that dials public addresses only.
func NewClientMetadataFetcher() *ClientMetadataFetcher {
	return newClientMetadataFetcher(PublicAddress, nil)
}

func newClientMetadataFetcher(allow func(netip.Addr) bool, roots *tls.Config) *ClientMetadataFetcher {
	dialer := &net.Dialer{
		Timeout: domain.OAuthClientMetadataTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil || !allow(ap.Addr().Unmap()) {
				return errNotPublic
			}
			return nil
		},
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if roots != nil {
		tlsConfig = roots.Clone()
	}
	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            dialer.DialContext,
		TLSClientConfig:        tlsConfig,
		TLSHandshakeTimeout:    domain.OAuthClientMetadataTimeout,
		ResponseHeaderTimeout:  domain.OAuthClientMetadataTimeout,
		MaxResponseHeaderBytes: 16 << 10,
		MaxIdleConns:           4,
		IdleConnTimeout:        30 * time.Second,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
	}
	return &ClientMetadataFetcher{client: &http.Client{
		Transport:     transport,
		Timeout:       domain.OAuthClientMetadataTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errRedirect },
	}}
}

var (
	errNotPublic       = errors.New("client metadata: address is not public")
	errRedirect        = errors.New("client metadata: redirects are not followed")
	errMetadataRefused = errors.New("client metadata: document refused")
)

// clientIDShape is a second, independent check on the URL before it is
// requested: https, a lowercase DNS name with at least one dot, the default
// port, and a path of URL path characters only (no query, fragment or user
// info). domain.ValidClientMetadataURL is the full check; this one keeps the
// fetcher safe even if it is ever called without it.
var clientIDShape = regexp.MustCompile(`^https://[a-z0-9-]+(\.[a-z0-9-]+)+/[A-Za-z0-9._~!$&'()*+,;=:@%/-]+$`)

// FetchClientMetadata implements service.OAuthClientMetadataFetcher.
func (f *ClientMetadataFetcher) FetchClientMetadata(ctx context.Context, clientID string) ([]byte, time.Duration, error) {
	if !clientIDShape.MatchString(clientID) || !domain.ValidClientMetadataURL(clientID) {
		return nil, 0, errMetadataRefused
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, clientID, nil)
	if err != nil || req.URL.Scheme != "https" {
		return nil, 0, errMetadataRefused
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kb-oauth")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", errMetadataRefused, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, errMetadataRefused
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (media != "application/json" && !strings.HasSuffix(media, "+json")) {
		return nil, 0, errMetadataRefused
	}
	if resp.ContentLength > domain.MaxOAuthClientMetadataBytes {
		return nil, 0, errMetadataRefused
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, domain.MaxOAuthClientMetadataBytes+1))
	if err != nil || len(body) > domain.MaxOAuthClientMetadataBytes {
		return nil, 0, errMetadataRefused
	}
	return body, cacheLifetime(resp.Header), nil
}

// cacheLifetime translates the publisher's cache directives into remaining
// reuse time. Missing max-age gets a five-minute default. Conflicting or
// malformed freshness information is treated as stale (RFC 9111 §4.2.1).
func cacheLifetime(h http.Header) time.Duration {
	lifetime := 5 * time.Minute
	foundMaxAge := false
	for _, field := range h.Values("Cache-Control") {
		for directive := range strings.SplitSeq(field, ",") {
			name, value, _ := strings.Cut(strings.TrimSpace(directive), "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "no-store", "no-cache":
				return 0
			case "max-age":
				if foundMaxAge {
					return 0
				}
				foundMaxAge = true
				value = strings.TrimSpace(value)
				if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
					value = value[1 : len(value)-1]
				}
				var valid bool
				lifetime, valid = metadataDeltaSeconds(value)
				if !valid {
					return 0
				}
			default:
				// A comma inside an extension's quoted value isn't a
				// directive boundary. Avoid inferring a TTL in that case.
				if strings.Count(directive, `"`)%2 != 0 {
					return 0
				}
			}
		}
	}
	if age := h.Values("Age"); len(age) > 0 {
		elapsed, valid := metadataDeltaSeconds(strings.TrimSpace(age[0]))
		if len(age) != 1 || !valid {
			return 0
		}
		return max(0, lifetime-elapsed)
	}
	return lifetime
}

// metadataDeltaSeconds accepts RFC 9111's decimal digits and saturates huge
// positive values at the gateway's one-year bound before duration arithmetic.
func metadataDeltaSeconds(value string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
	}
	const limit = 365 * 24 * time.Hour
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil || seconds >= int64(limit/time.Second) {
		// After digit validation the only possible parse error is overflow.
		return limit, true
	}
	return time.Duration(seconds) * time.Second, true
}

var nonPublicPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
		"198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/128", "::1/128", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23",
		"2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// globalUnicast6 is the only IPv6 range IANA allocates for global unicast, so
// anything outside it (site-local fec0::/10 included) is never dialed.
var globalUnicast6 = netip.MustParsePrefix("2000::/3")

// PublicAddress reports whether addr is a globally routable unicast address,
// excluding private, shared, loopback, link-local, documentation, benchmark,
// multicast, reserved and translation ranges (which could reach an internal
// IPv4 address through a gateway).
func PublicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || !addr.IsGlobalUnicast() || addr.IsPrivate() || (addr.Is6() && !globalUnicast6.Contains(addr)) {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}
