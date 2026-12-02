package gateway

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func metadataServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, *tls.Config) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

func allowAll(netip.Addr) bool { return true }

// testClientID is a name the test server's certificate covers.
const testClientID = "https://example.com/client.json"

// fetcherFor sends every connection to srv, still through the fetcher's own
// dialer and its address check, so tests can use a real client ID URL.
func fetcherFor(allow func(netip.Addr) bool, roots *tls.Config, srv *httptest.Server) *ClientMetadataFetcher {
	f := newClientMetadataFetcher(allow, roots)
	tr := f.client.Transport.(*http.Transport)
	dial, target := tr.DialContext, srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return dial(ctx, network, target)
	}
	return f
}

func TestClientMetadataFetcherReadsADocumentAndItsLifetime(t *testing.T) {
	var got *http.Request
	srv, roots := metadataServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=600")
		_, _ = w.Write([]byte(`{"client_id":"x"}`))
	})
	body, maxAge, err := fetcherFor(allowAll, roots, srv).FetchClientMetadata(t.Context(), testClientID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"client_id":"x"}`, string(body))
	assert.Equal(t, 10*time.Minute, maxAge)
	assert.Equal(t, "application/json", got.Header.Get("Accept"))
	assert.Empty(t, got.Header.Get("Cookie"))
	assert.Empty(t, got.Header.Get("Authorization"))
}

func TestClientMetadataFetcherRefusesWhatIsNotAPlainDocument(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		},
		"not found": func(w http.ResponseWriter, r *http.Request) { http.NotFound(w, r) },
		"html": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("{}"))
		},
		"declared too large": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "100000")
			_, _ = w.Write([]byte("{}"))
		},
		"streamed too large": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte(strings.Repeat(" ", domain.MaxOAuthClientMetadataBytes+1)))
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv, roots := metadataServer(t, h)
			_, _, err := fetcherFor(allowAll, roots, srv).FetchClientMetadata(t.Context(), testClientID)
			assert.ErrorIs(t, err, errMetadataRefused)
		})
	}
}

func TestClientMetadataFetcherNeverDialsANonPublicAddress(t *testing.T) {
	called := false
	srv, roots := metadataServer(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	_, _, err := fetcherFor(PublicAddress, roots, srv).FetchClientMetadata(t.Context(), testClientID)
	require.Error(t, err)
	assert.False(t, called, "a loopback test server is never reached")

	_, _, err = NewClientMetadataFetcher().FetchClientMetadata(t.Context(), "http://app.example/client.json")
	assert.ErrorIs(t, err, errMetadataRefused, "plain http is never fetched")
}

func TestClientMetadataFetcherRefusesAMalformedClientIDBeforeDialing(t *testing.T) {
	called := false
	srv, roots := metadataServer(t, func(w http.ResponseWriter, r *http.Request) { called = true })
	for _, id := range []string{
		srv.URL + "/client.json", "https://Example.com/client.json", "https://example.com/", "https://example.com/a?x=1",
		"https://user@example.com/a", "https://example.com:8443/a", "https://localhost/a", "https://example.com/a#f",
	} {
		_, _, err := fetcherFor(allowAll, roots, srv).FetchClientMetadata(t.Context(), id)
		assert.ErrorIs(t, err, errMetadataRefused, id)
	}
	assert.False(t, called)
}

func TestPublicAddressExcludesInternalAndSpecialRanges(t *testing.T) {
	for _, public := range []string{"8.8.8.8", "1.1.1.1", "2606:4700:4700::1111", "::ffff:8.8.8.8"} {
		assert.True(t, PublicAddress(netip.MustParseAddr(public)), public)
	}
	for _, internal := range []string{
		"0.0.0.0", "10.1.2.3", "100.64.0.1", "127.0.0.1", "169.254.169.254", "172.16.0.1", "192.0.0.8", "192.0.2.1",
		"192.168.1.1", "198.18.0.1", "198.51.100.1", "203.0.113.1", "224.0.0.1", "240.0.0.1", "255.255.255.255",
		"::", "::1", "::ffff:10.0.0.1", "::ffff:127.0.0.1", "64:ff9b::a00:1", "2001:db8::1", "2002:a00:1::1",
		"fc00::1", "fd12:3456::1", "fe80::1", "fec0::1", "4000::1", "ff02::1",
	} {
		assert.False(t, PublicAddress(netip.MustParseAddr(internal)), internal)
	}
}

func TestCacheLifetimeReadsMaxAgeAndRefusals(t *testing.T) {
	huge := strings.Repeat("9", 80)
	for _, tc := range []struct {
		name   string
		values []string
		age    string
		want   time.Duration
	}{
		{"no lifetime", nil, "", 5 * time.Minute},
		{"short lifetime", []string{"public, Max-Age=5"}, "", 5 * time.Second},
		{"quoted lifetime", []string{`max-age="120"`}, "", 2 * time.Minute},
		{"zero", []string{"max-age=0"}, "", 0},
		{"no store", []string{"no-store"}, "", 0},
		{"no cache", []string{"max-age=600, no-cache"}, "", 0},
		{"repeated fields", []string{"max-age=86400", "no-store"}, "", 0},
		{"no cache first", []string{"no-cache", "max-age=60"}, "", 0},
		{"invalid age", []string{"max-age=-5"}, "", 0},
		{"conflicting ages", []string{"max-age=5", "max-age=60"}, "", 0},
		{"intermediary age", []string{"max-age=10"}, "7", 3 * time.Second},
		{"already stale", []string{"max-age=5"}, "9", 0},
		{"large integer", []string{"max-age=99999999999999"}, "", 365 * 24 * time.Hour},
		{"max age exceeds integer range", []string{"max-age=" + huge}, "3", 365*24*time.Hour - 3*time.Second},
		{"age exceeds integer range", []string{"max-age=100"}, huge, 0},
		{"both exceed integer range", []string{"max-age=" + huge}, huge, 0},
		{"max age with a sign", []string{"max-age=+5"}, "", 0},
		{"age with a sign", []string{"max-age=10"}, "+5", 0},
		{"max age with trailing text after huge integer", []string{"max-age=" + huge + "x"}, "", 0},
		{"age with trailing text", []string{"max-age=10"}, "5x", 0},
		{"leading zeroes", []string{"max-age=00010"}, "00003", 7 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, value := range tc.values {
				h.Add("Cache-Control", value)
			}
			if tc.age != "" {
				h.Set("Age", tc.age)
			}
			assert.Equal(t, tc.want, cacheLifetime(h))
		})
	}
}
