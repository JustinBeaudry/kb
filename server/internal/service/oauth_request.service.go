package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
)

// OAuthResourcePath is the resource an OAuth grant names to reach kb's MCP
// endpoint, and OAuthAPIResourcePath the one for kb's HTTP API under /v1/.
const (
	OAuthResourcePath    = "/mcp"
	OAuthAPIResourcePath = "/v1"
)

// oauthResource maps a resource parameter (RFC 8707) to the binding its
// tokens carry. Only kb's own two resource URIs are accepted.
func (s *OAuthService) oauthResource(raw string) (string, bool) {
	switch raw {
	case s.issuer + OAuthResourcePath:
		return domain.OAuthResourceMCP, true
	case s.issuer + OAuthAPIResourcePath:
		return domain.OAuthResourceAPI, true
	}
	return "", false
}

const (
	oauthRequestPruneBatch = 100
	oauthRequestKeep       = time.Hour
	maxListedOAuthRequests = 100
	// maxSameOAuthRequests bounds the stored requests Authorize compares with a
	// new one. The repository matches every parameter before this limit, and
	// a request with the same parameters is stored again only once the one
	// before it is no longer live, so the newest, the only one that can be
	// live, is always among them.
	maxSameOAuthRequests = 16
	// MaxOAuthResumeCookies bounds the resume cookies Authorize checks.
	MaxOAuthResumeCookies = 16
)

// ErrOAuthRequestOpen means a live request with exactly these parameters is
// already stored, and the browser asking holds no cookie for it. kb shows a request's
// approval code, and releases its outcome, only to the browser that opened it,
// so a second browser is refused instead of given the same request or a new
// one.
var ErrOAuthRequestOpen = errors.New("oauth request already open in another browser")

// OAuthAuthorizeInput is an authorization request's query parameters, and the
// resume cookies the browser holds from earlier Authorize answers.
type OAuthAuthorizeInput struct {
	ClientID, RedirectURI, ResponseType, CodeChallenge, CodeChallengeMethod, State, Resource, Scope string
	Resume                                                                                          []string
}

// OAuthRedirectError is an error the client learns at its redirect URI
// (RFC 6749 §4.1.2.1). Every other Authorize error is shown on kb's own page
// and never redirected, because the redirect URI is not yet known to be the
// client's. RedirectURI is the registered URI the request matched, taken from
// the registration rather than the request, so the error can only be sent to
// an address the client registered.
type OAuthRedirectError struct{ Code, Description, RedirectURI string }

func (e *OAuthRedirectError) Error() string { return "oauth " + e.Code }

// OAuthAuthorization is a stored grant request and the cookie that binds it to
// the browser that started it. The cookie is returned only here, and again
// when that browser loads the same authorization request while it is pending.
// When that browser loads it after the owner decided, or after it expired,
// Redirect holds the outcome, released as a poll would release it; Finished
// means the outcome was released already.
type OAuthAuthorization struct {
	Request  domain.OAuthRequest
	Cookie   string
	Redirect string
	Finished bool
}

// OAuthPoll is what the approval page learns: still pending, or where to send
// the browser. While pending, Request is the request itself, which the
// browser asking was shown already, so its page can show it again.
type OAuthPoll struct {
	Pending  bool
	Redirect string
	Request  domain.OAuthRequest
}

// Issuer is kb's public origin, empty when grants are disabled.
func (s *OAuthService) Issuer() string { return s.issuer }

// Authorize validates an authorization request and stores it for the owner to
// decide. The client and redirect URI are checked first; until both match a
// registration, errors are domain.ErrUnauthorized and must not be redirected.
//
// A request with exactly the parameters of one already stored is not stored
// again while that one is live. If the browser holds that request's cookie in
// in.Resume, as after a reload, Authorize answers with that request: the same
// approval code while it is pending, its outcome once decided or expired, or
// Finished once the outcome was handed over. Any other browser gets
// ErrOAuthRequestOpen while the request is live, and a new request after.
func (s *OAuthService) Authorize(ctx context.Context, in OAuthAuthorizeInput) (OAuthAuthorization, error) {
	if s.issuer == "" {
		return OAuthAuthorization{}, domain.ErrUnavailable
	}
	now := s.now().UTC()
	var reg domain.OAuthRegistration
	var err error
	if domain.IsClientMetadataID(in.ClientID) {
		reg, err = s.metadataRegistration(ctx, in.ClientID, in.RedirectURI, now)
	} else {
		err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) (err error) {
			reg, err = s.repo.FindRegistration(ctx, tx, in.ClientID, now)
			return err
		})
	}
	if err != nil {
		return OAuthAuthorization{}, err
	}
	registered := slices.Index(reg.RedirectURIs, in.RedirectURI)
	if in.RedirectURI == "" || registered < 0 {
		return OAuthAuthorization{}, domain.ErrUnauthorized
	}
	redirectTo := reg.RedirectURIs[registered]
	redirectErr := func(code, description string) error {
		return &OAuthRedirectError{Code: code, Description: description, RedirectURI: redirectTo}
	}
	if in.ResponseType != "code" {
		return OAuthAuthorization{}, redirectErr("unsupported_response_type", "kb supports response_type=code only.")
	}
	if !domain.ValidOAuthState(in.State) {
		return OAuthAuthorization{}, redirectErr("invalid_request", "state is required: up to 512 printable ASCII characters.")
	}
	if in.CodeChallengeMethod != "S256" || !domain.ValidCodeChallenge(in.CodeChallenge) {
		return OAuthAuthorization{}, redirectErr("invalid_request", "PKCE is required: code_challenge_method=S256 with a 43-character code_challenge.")
	}
	resource, ok := s.oauthResource(in.Resource)
	if !ok {
		return OAuthAuthorization{}, redirectErr("invalid_target", "resource must be kb's MCP endpoint or its /v1 API.")
	}
	scope, err := domain.ParseOAuthScope(in.Scope)
	if err != nil {
		return OAuthAuthorization{}, redirectErr("invalid_scope", "scope holds project:<id> entries and either agent capabilities or collector capabilities (artifacts:write with policy:read or status:read).")
	}
	// A collector grant stages evidence over the /v1 API for an import; MCP
	// has no use for it.
	if scope.Collector() && resource != domain.OAuthResourceAPI {
		return OAuthAuthorization{}, redirectErr("invalid_scope", "artifacts:write is granted only for kb's /v1 API.")
	}
	cookie := rand.Text()
	var out OAuthAuthorization
	req := domain.OAuthRequest{
		ID: "or_" + rand.Text(), ClientID: reg.ID, ClientName: reg.ClientName, RedirectURI: in.RedirectURI,
		State: in.State, CodeChallenge: in.CodeChallenge, Requested: scope, Resource: resource, Status: domain.OAuthRequestPending,
		CookieDigest: oauthDigest(cookie), CreatedAt: now, ExpiresAt: now.Add(domain.OAuthRequestTTL),
	}
	err = s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := s.repo.PruneRequests(ctx, tx, now.Add(-oauthRequestKeep), oauthRequestPruneBatch); err != nil {
			return err
		}
		stored, err := s.repo.FindRequestsFor(ctx, tx, req, now, maxSameOAuthRequests)
		if err != nil {
			return err
		}
		// The repository matched the parameters already; checking again here
		// keeps a looser match from ever handing over another request.
		stored = slices.DeleteFunc(stored, func(r domain.OAuthRequest) bool { return !sameOAuthRequest(r, req) })
		for _, r := range stored {
			if secret, ok := heldCookie(r, in.Resume); ok {
				out, err = s.resume(ctx, tx, r, secret, now)
				return err
			}
		}
		if slices.ContainsFunc(stored, func(r domain.OAuthRequest) bool { return liveOAuthRequest(r, now) }) {
			return ErrOAuthRequestOpen
		}
		out = OAuthAuthorization{Request: req, Cookie: cookie}
		for range 5 {
			out.Request.ApprovalCode = newApprovalCode()
			err := s.repo.AddRequest(ctx, tx, out.Request, domain.MaxPendingOAuthRequests)
			if !errors.Is(err, domain.ErrConflict) {
				return err
			}
		}
		return domain.ErrUnavailable
	})
	if errors.Is(err, domain.ErrBudget) {
		return OAuthAuthorization{}, redirectErr("temporarily_unavailable", "Too many requests are waiting for the owner. Try again later.")
	}
	if err != nil {
		return OAuthAuthorization{}, err
	}
	return out, nil
}

// sameOAuthRequest reports whether a stored request has exactly the
// parameters of a new one: client, redirect URI, state, PKCE challenge,
// resource and scope.
func sameOAuthRequest(stored, req domain.OAuthRequest) bool {
	return stored.ClientID == req.ClientID && stored.RedirectURI == req.RedirectURI && stored.State == req.State &&
		stored.CodeChallenge == req.CodeChallenge && stored.Resource == req.Resource &&
		slices.Equal(stored.Requested.Projects, req.Requested.Projects) && slices.Equal(stored.Requested.Capabilities, req.Requested.Capabilities)
}

// liveOAuthRequest reports whether a request's outcome is still to be handed
// to its browser: pending and unexpired, or decided and not yet released. A
// request released already, or one that expired while pending, no longer
// blocks a new request with the same parameters.
func liveOAuthRequest(req domain.OAuthRequest, now time.Time) bool {
	return !req.Released && (req.Status != domain.OAuthRequestPending || now.Before(req.ExpiresAt))
}

// heldCookie returns the resume cookie, among those the browser sent, that
// matches the request's cookie digest.
func heldCookie(req domain.OAuthRequest, cookies []string) (string, bool) {
	for _, c := range cookies[:min(len(cookies), MaxOAuthResumeCookies)] {
		if c != "" && subtle.ConstantTimeCompare([]byte(oauthDigest(c)), []byte(req.CookieDigest)) == 1 {
			return c, true
		}
	}
	return "", false
}

// resume answers the browser that opened req and loads it again: the same
// request while it is pending, its outcome once decided or expired, or
// Finished when the outcome was released already.
func (s *OAuthService) resume(ctx context.Context, tx Tx, req domain.OAuthRequest, cookie string, now time.Time) (OAuthAuthorization, error) {
	if req.Released {
		return OAuthAuthorization{Request: req, Finished: true}, nil
	}
	if req.Status == domain.OAuthRequestPending && now.Before(req.ExpiresAt) {
		return OAuthAuthorization{Request: req, Cookie: cookie}, nil
	}
	poll, err := s.release(ctx, tx, req, now)
	if errors.Is(err, domain.ErrConflict) {
		// The page's own poll released it a moment ago.
		return OAuthAuthorization{Request: req, Finished: true}, nil
	}
	if err != nil {
		return OAuthAuthorization{}, err
	}
	return OAuthAuthorization{Request: req, Redirect: poll.Redirect}, nil
}

// Poll answers the browser that started a request, identified by its cookie.
// Once the owner decides, or the request expires, it returns the redirect for
// the browser exactly once: with a fresh authorization code, or with
// error=access_denied. Anyone else, or a second ask, gets ErrForbidden.
func (s *OAuthService) Poll(ctx context.Context, id, cookie string) (OAuthPoll, error) {
	if s.issuer == "" {
		return OAuthPoll{}, domain.ErrUnavailable
	}
	now := s.now().UTC()
	var poll OAuthPoll
	err := s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		req, err := s.repo.FindRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		if cookie == "" || subtle.ConstantTimeCompare([]byte(oauthDigest(cookie)), []byte(req.CookieDigest)) != 1 || req.Released {
			return domain.ErrForbidden
		}
		poll, err = s.release(ctx, tx, req, now)
		if poll.Pending {
			poll.Request = req
		}
		return err
	})
	if errors.Is(err, domain.ErrConflict) {
		return OAuthPoll{}, domain.ErrForbidden
	}
	return poll, err
}

// release hands a decided or expired request's outcome to its browser, once:
// a fresh authorization code, or error=access_denied. A pending, unexpired
// request is still pending. A request released already is ErrConflict.
func (s *OAuthService) release(ctx context.Context, tx Tx, req domain.OAuthRequest, now time.Time) (OAuthPoll, error) {
	params := url.Values{"state": {req.State}, "iss": {s.issuer}}
	switch {
	case req.Status == domain.OAuthRequestApproved:
		code := rand.Text() + rand.Text()
		if err := s.repo.ReleaseRequest(ctx, tx, req.ID, oauthDigest(code), now.Add(domain.OAuthCodeTTL)); err != nil {
			return OAuthPoll{}, err
		}
		params.Set("code", code)
	case req.Status == domain.OAuthRequestDenied || !now.Before(req.ExpiresAt):
		if err := s.repo.ReleaseRequest(ctx, tx, req.ID, "", time.Time{}); err != nil {
			return OAuthPoll{}, err
		}
		params.Set("error", "access_denied")
	default:
		return OAuthPoll{Pending: true}, nil
	}
	redirect, err := withQuery(req.RedirectURI, params)
	if err != nil {
		return OAuthPoll{}, err
	}
	return OAuthPoll{Redirect: redirect}, nil
}

// ListRequestsHost lists requests waiting for the owner, on the service host.
func (s *OAuthService) ListRequestsHost(ctx context.Context) ([]domain.OAuthRequest, error) {
	var out []domain.OAuthRequest
	err := s.tx.Within(ctx, func(ctx context.Context, tx Tx) (err error) {
		if _, err := s.hostOwner(ctx, tx); err != nil {
			return err
		}
		out, err = s.repo.ListPendingRequests(ctx, tx, s.now().UTC(), maxListedOAuthRequests)
		return err
	})
	return out, err
}

// ApproveHost grants the request holding code, on the service host. The grant
// must name at least one capability, may narrow the request and never widen
// it, and lives at most MaxOAuthGrantTTL; zero means the default. A grant that
// names no project grants the one project the request asked for; a request
// that asked for several projects, or none, needs the grant to name them.
func (s *OAuthService) ApproveHost(ctx context.Context, code string, grant domain.OAuthScope, ttl time.Duration) (domain.OAuthRequest, error) {
	if ttl == 0 {
		ttl = domain.DefaultOAuthGrantTTL
	}
	if ttl < 0 || ttl > domain.MaxOAuthGrantTTL || len(grant.Projects) > 50 || len(grant.Capabilities) == 0 {
		return domain.OAuthRequest{}, domain.ErrInvalidInput
	}
	parsed, err := domain.ParseOAuthScope(grant.String())
	// The round trip must give back exactly what the owner named: an element
	// that splits into several scope tokens, or a duplicate, is refused.
	if err != nil || !slices.Equal(parsed.Projects, grant.Projects) || !slices.Equal(parsed.Capabilities, grant.Capabilities) {
		return domain.OAuthRequest{}, domain.ErrInvalidInput
	}
	return s.decideHost(ctx, code, domain.OAuthRequestApproved, parsed, ttl)
}

// DenyHost refuses the request holding code, on the service host.
func (s *OAuthService) DenyHost(ctx context.Context, code string) (domain.OAuthRequest, error) {
	return s.decideHost(ctx, code, domain.OAuthRequestDenied, domain.OAuthScope{}, 0)
}

func (s *OAuthService) decideHost(ctx context.Context, raw string, status domain.OAuthRequestStatus, grant domain.OAuthScope, ttl time.Duration) (domain.OAuthRequest, error) {
	code, ok := domain.NormalizeApprovalCode(raw)
	if !ok {
		return domain.OAuthRequest{}, domain.ErrInvalidInput
	}
	now := s.now().UTC()
	var req domain.OAuthRequest
	err := s.tx.Within(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := s.hostOwner(ctx, tx); err != nil {
			return err
		}
		var err error
		req, err = s.repo.FindPendingRequest(ctx, tx, code, now)
		if err != nil {
			return err
		}
		if status == domain.OAuthRequestApproved && len(grant.Projects) == 0 {
			// Default to the request's only project, read in this same
			// transaction; it is still checked against the request below.
			project, err := domain.DefaultProject("", req.Requested.Projects)
			if err != nil {
				return err
			}
			grant.Projects = []string{project}
		}
		if status == domain.OAuthRequestApproved && (!req.Requested.Within(grant) || (grant.Collector() && req.Resource != domain.OAuthResourceAPI)) {
			return domain.ErrForbidden
		}
		if err := s.repo.DecideRequest(ctx, tx, req.ID, status, grant, ttl, now); err != nil {
			return err
		}
		req.Status, req.Granted, req.GrantTTL = status, grant, ttl
		return nil
	})
	if err != nil {
		return domain.OAuthRequest{}, err
	}
	return req, nil
}

func (s *OAuthService) hostOwner(ctx context.Context, tx Tx) (domain.Principal, error) {
	if s.owners == nil {
		return domain.Principal{}, domain.ErrUnavailable
	}
	return hostOwner(ctx, tx, s.owners)
}

func oauthDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func newApprovalCode() string {
	alphabet := domain.OAuthApprovalCodeAlphabet
	out := make([]byte, domain.OAuthApprovalCodeLength)
	var b [1]byte
	for i := range out {
		for {
			_, _ = rand.Read(b[:])
			// Reject the top of the byte range so every letter is equally likely.
			if int(b[0]) < 256-256%len(alphabet) {
				out[i] = alphabet[int(b[0])%len(alphabet)]
				break
			}
		}
	}
	return string(out)
}

func withQuery(base string, params url.Values) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", domain.ErrUnavailable
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}
