package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testIssuer = "https://kb.example"

type ownerFake struct{ owner OwnerIdentity }

func (o ownerFake) Owner(context.Context, Tx) (OwnerIdentity, error) { return o.owner, nil }

type oauthFlow struct {
	t    *testing.T
	now  time.Time
	repo *oauthRepoFake
	svc  *OAuthService
}

func newOAuthFlow(t *testing.T) *oauthFlow {
	f := &oauthFlow{t: t, now: time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC), repo: &oauthRepoFake{}}
	f.svc = NewOAuthService(directTx{}, f.repo, func() time.Time { return f.now }).WithGrants(testIssuer, ownerFake{OwnerIdentity{ID: "owner", PublicKey: strings.Repeat("a", 64)}})
	f.repo.regs = []domain.OAuthRegistration{{ID: "oc_client", RedirectURIs: []string{"https://client.example/cb?tenant=1"}, ClientName: "Client", CreatedAt: f.now, ExpiresAt: f.now.Add(24 * time.Hour)}}
	return f
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func (f *oauthFlow) input() OAuthAuthorizeInput {
	return OAuthAuthorizeInput{ClientID: "oc_client", RedirectURI: "https://client.example/cb?tenant=1", ResponseType: "code", CodeChallenge: challenge("verifier"), CodeChallengeMethod: "S256", State: "st-1", Resource: testIssuer + "/mcp", Scope: "project:demo project:notes retrieval:read candidate:write"}
}

func (f *oauthFlow) authorize() OAuthAuthorization {
	a, err := f.svc.Authorize(f.t.Context(), f.input())
	require.NoError(f.t, err)
	return a
}

func TestOAuthAuthorizeStoresRequestBoundToBrowser(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	req := a.Request
	assert.True(t, strings.HasPrefix(req.ID, "or_"))
	_, ok := domain.NormalizeApprovalCode(req.ApprovalCode)
	assert.True(t, ok, req.ApprovalCode)
	assert.Equal(t, domain.OAuthScope{Projects: []string{"demo", "notes"}, Capabilities: []string{"retrieval:read", "candidate:write"}}, req.Requested)
	assert.Equal(t, f.now.Add(domain.OAuthRequestTTL), req.ExpiresAt)
	stored := f.repo.requests[req.ID]
	assert.NotEmpty(t, a.Cookie)
	assert.NotContains(t, stored.CookieDigest, a.Cookie, "only the cookie digest is stored")
	assert.Equal(t, oauthDigest(a.Cookie), stored.CookieDigest)

	poll, err := f.svc.Poll(t.Context(), req.ID, a.Cookie)
	require.NoError(t, err)
	assert.True(t, poll.Pending)
	assert.Equal(t, req, poll.Request, "the page can show again what its browser was shown")
	for _, cookie := range []string{"", "wrong", strings.ToUpper(a.Cookie) + "x"} {
		_, err := f.svc.Poll(t.Context(), req.ID, cookie)
		assert.ErrorIs(t, err, domain.ErrForbidden, "a poll without the request cookie learns nothing")
	}
	_, err = f.svc.Poll(t.Context(), "or_unknown", a.Cookie)
	assert.ErrorIs(t, err, domain.ErrForbidden)
}

func TestOAuthAuthorizeNeverRedirectsToAnUnregisteredURI(t *testing.T) {
	f := newOAuthFlow(t)
	for name, mutate := range map[string]func(*OAuthAuthorizeInput){
		"unknown client":     func(in *OAuthAuthorizeInput) { in.ClientID = "oc_other" },
		"no redirect":        func(in *OAuthAuthorizeInput) { in.RedirectURI = "" },
		"other redirect":     func(in *OAuthAuthorizeInput) { in.RedirectURI = "https://evil.example/cb" },
		"prefix of redirect": func(in *OAuthAuthorizeInput) { in.RedirectURI = "https://client.example/cb" },
		"bad everything too": func(in *OAuthAuthorizeInput) { in.RedirectURI = "https://evil.example/cb"; in.ResponseType = "token" },
	} {
		in := f.input()
		mutate(&in)
		_, err := f.svc.Authorize(t.Context(), in)
		assert.ErrorIs(t, err, domain.ErrUnauthorized, name)
	}
	f.now = f.now.Add(25 * time.Hour)
	_, err := f.svc.Authorize(t.Context(), f.input())
	assert.ErrorIs(t, err, domain.ErrUnauthorized, "an expired registration is unknown")
	assert.Empty(t, f.repo.requests)
}

func TestOAuthAuthorizeRedirectsProtocolErrors(t *testing.T) {
	f := newOAuthFlow(t)
	for name, tc := range map[string]struct {
		mutate func(*OAuthAuthorizeInput)
		code   string
	}{
		"token response":     {func(in *OAuthAuthorizeInput) { in.ResponseType = "token" }, "unsupported_response_type"},
		"no state":           {func(in *OAuthAuthorizeInput) { in.State = "" }, "invalid_request"},
		"state with newline": {func(in *OAuthAuthorizeInput) { in.State = "a\nb" }, "invalid_request"},
		"long state":         {func(in *OAuthAuthorizeInput) { in.State = strings.Repeat("s", 513) }, "invalid_request"},
		"plain pkce":         {func(in *OAuthAuthorizeInput) { in.CodeChallengeMethod = "plain" }, "invalid_request"},
		"no pkce":            {func(in *OAuthAuthorizeInput) { in.CodeChallenge = "" }, "invalid_request"},
		"short challenge":    {func(in *OAuthAuthorizeInput) { in.CodeChallenge = "abc" }, "invalid_request"},
		"no resource":        {func(in *OAuthAuthorizeInput) { in.Resource = "" }, "invalid_target"},
		"other resource":     {func(in *OAuthAuthorizeInput) { in.Resource = "https://other.example/mcp" }, "invalid_target"},
		"resource sub path":  {func(in *OAuthAuthorizeInput) { in.Resource = testIssuer + "/mcp/x" }, "invalid_target"},
		"api sub path":       {func(in *OAuthAuthorizeInput) { in.Resource = testIssuer + "/v1/status" }, "invalid_target"},
		"api with slash":     {func(in *OAuthAuthorizeInput) { in.Resource = testIssuer + "/v1/" }, "invalid_target"},
		"owner capability":   {func(in *OAuthAuthorizeInput) { in.Scope = "project:demo verification:write" }, "invalid_scope"},
		"unknown scope":      {func(in *OAuthAuthorizeInput) { in.Scope = "admin" }, "invalid_scope"},
		"bad project":        {func(in *OAuthAuthorizeInput) { in.Scope = "project:<script>" }, "invalid_scope"},
	} {
		in := f.input()
		tc.mutate(&in)
		_, err := f.svc.Authorize(t.Context(), in)
		var redirect *OAuthRedirectError
		require.ErrorAs(t, err, &redirect, name)
		assert.Equal(t, tc.code, redirect.Code, name)
		assert.Equal(t, in.RedirectURI, redirect.RedirectURI, "errors go only to the registered URI the request matched: %s", name)
	}
	assert.Empty(t, f.repo.requests)
}

func TestOAuthAuthorizeRecordsWhichResourceTheGrantWillReach(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	assert.Equal(t, domain.OAuthResourceMCP, a.Request.Resource)

	in := f.input()
	in.Resource = testIssuer + "/v1"
	a, err := f.svc.Authorize(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, domain.OAuthResourceAPI, a.Request.Resource)
	assert.Equal(t, domain.OAuthResourceAPI, f.repo.requests[a.Request.ID].Resource, "the binding is stored with the request")
}

func TestOAuthAuthorizeCapsPendingRequests(t *testing.T) {
	f := newOAuthFlow(t)
	for i := range domain.MaxPendingOAuthRequests {
		in := f.input()
		in.State = fmt.Sprintf("st-cap-%d", i)
		_, err := f.svc.Authorize(t.Context(), in)
		require.NoError(t, err)
	}
	_, err := f.svc.Authorize(t.Context(), f.input())
	var redirect *OAuthRedirectError
	require.ErrorAs(t, err, &redirect)
	assert.Equal(t, "temporarily_unavailable", redirect.Code)
	assert.Equal(t, f.input().RedirectURI, redirect.RedirectURI)

	f2 := newOAuthFlow(t)
	f2.repo.clashes = 2
	f2.authorize()
	f2.repo.clashes = 5
	in := f2.input()
	in.State = "st-2"
	_, err = f2.svc.Authorize(t.Context(), in)
	assert.ErrorIs(t, err, domain.ErrUnavailable, "approval code clashes are retried a few times only")
}

func TestOAuthApprovedRequestReleasesOneCodeToItsBrowser(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	granted, err := f.svc.ApproveHost(t.Context(), strings.ToLower(a.Request.ApprovalCode[:4])+"-"+a.Request.ApprovalCode[4:], domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, 7*24*time.Hour)
	require.NoError(t, err)
	assert.Equal(t, domain.OAuthRequestApproved, granted.Status)

	poll, err := f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
	require.NoError(t, err)
	require.False(t, poll.Pending)
	u, err := url.Parse(poll.Redirect)
	require.NoError(t, err)
	assert.Equal(t, "client.example", u.Host)
	assert.Equal(t, "/cb", u.Path)
	q := u.Query()
	assert.Equal(t, "1", q.Get("tenant"), "the registered query is kept")
	assert.Equal(t, "st-1", q.Get("state"))
	assert.Equal(t, testIssuer, q.Get("iss"))
	assert.Empty(t, q.Get("error"))
	code := q.Get("code")
	require.Len(t, code, 52)
	stored := f.repo.requests[a.Request.ID]
	assert.Equal(t, oauthDigest(code), stored.CodeDigest, "only the code digest is stored")
	assert.Equal(t, f.now.Add(domain.OAuthCodeTTL), stored.CodeExpiresAt)
	assert.Equal(t, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, stored.Granted)
	assert.Equal(t, 7*24*time.Hour, stored.GrantTTL)

	_, err = f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
	assert.ErrorIs(t, err, domain.ErrForbidden, "the redirect is released once")
	_, err = f.svc.DenyHost(t.Context(), a.Request.ApprovalCode)
	assert.ErrorIs(t, err, domain.ErrForbidden, "a decided request cannot be decided again")
}

func TestOAuthDeniedOrExpiredRequestRedirectsAccessDenied(t *testing.T) {
	for name, decide := range map[string]func(f *oauthFlow, a OAuthAuthorization){
		"denied": func(f *oauthFlow, a OAuthAuthorization) {
			_, err := f.svc.DenyHost(f.t.Context(), a.Request.ApprovalCode)
			require.NoError(f.t, err)
		},
		"expired": func(f *oauthFlow, a OAuthAuthorization) {
			f.now = f.now.Add(domain.OAuthRequestTTL)
			_, err := f.svc.ApproveHost(f.t.Context(), a.Request.ApprovalCode, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, 0)
			require.ErrorIs(f.t, err, domain.ErrForbidden, "an expired request cannot be approved")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOAuthFlow(t)
			a := f.authorize()
			decide(f, a)
			poll, err := f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
			require.NoError(t, err)
			u, err := url.Parse(poll.Redirect)
			require.NoError(t, err)
			assert.Equal(t, "access_denied", u.Query().Get("error"))
			assert.Equal(t, "st-1", u.Query().Get("state"))
			assert.Empty(t, u.Query().Get("code"))
			assert.Empty(t, f.repo.requests[a.Request.ID].CodeDigest)
			_, err = f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
			assert.ErrorIs(t, err, domain.ErrForbidden)
		})
	}
}

func TestOAuthGrantNeverWidensTheRequest(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	for name, tc := range map[string]struct {
		grant domain.OAuthScope
		ttl   time.Duration
		want  error
	}{
		"other project":             {domain.OAuthScope{Projects: []string{"secret"}, Capabilities: []string{"retrieval:read"}}, 0, domain.ErrForbidden},
		"extra capability":          {domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"memory:export"}}, 0, domain.ErrForbidden},
		"owner capability":          {domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"verification:write"}}, 0, domain.ErrInvalidInput},
		"no project":                {domain.OAuthScope{Capabilities: []string{"retrieval:read"}}, 0, domain.ErrInvalidInput},
		"no capability":             {domain.OAuthScope{Projects: []string{"demo"}}, 0, domain.ErrInvalidInput},
		"too long":                  {domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, domain.MaxOAuthGrantTTL + time.Second, domain.ErrInvalidInput},
		"duplicate project":         {domain.OAuthScope{Projects: []string{"demo", "demo"}, Capabilities: []string{"retrieval:read"}}, 0, domain.ErrInvalidInput},
		"project hiding a scope":    {domain.OAuthScope{Projects: []string{"demo project:secret", "demo"}, Capabilities: []string{"retrieval:read"}}, 0, domain.ErrInvalidInput},
		"capability hiding a scope": {domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read project:secret", "retrieval:read"}}, 0, domain.ErrInvalidInput},
		"duplicate capability":      {domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read", "retrieval:read"}}, 0, domain.ErrInvalidInput},
		"project with spaces":       {domain.OAuthScope{Projects: []string{"demo notes"}, Capabilities: []string{"retrieval:read"}}, 0, domain.ErrInvalidInput},
	} {
		_, err := f.svc.ApproveHost(t.Context(), a.Request.ApprovalCode, tc.grant, tc.ttl)
		assert.ErrorIs(t, err, tc.want, name)
	}
	assert.Equal(t, domain.OAuthRequestPending, f.repo.requests[a.Request.ID].Status)

	// A request that names nothing leaves the choice to the owner, within the
	// agent capabilities.
	in := f.input()
	in.Scope = ""
	open, err := f.svc.Authorize(t.Context(), in)
	require.NoError(t, err)
	_, err = f.svc.ApproveHost(t.Context(), open.Request.ApprovalCode, domain.OAuthScope{Projects: []string{"any"}, Capabilities: []string{"verification:write"}}, 0)
	assert.ErrorIs(t, err, domain.ErrInvalidInput)
	req, err := f.svc.ApproveHost(t.Context(), open.Request.ApprovalCode, domain.OAuthScope{Projects: []string{"any"}, Capabilities: []string{"retrieval:read"}}, 0)
	require.NoError(t, err)
	assert.Equal(t, domain.DefaultOAuthGrantTTL, req.GrantTTL)
}

func TestOAuthApprovalDefaultsToTheRequestsOnlyProject(t *testing.T) {
	f := newOAuthFlow(t)
	in := f.input()
	in.Scope = "project:demo retrieval:read"
	one, err := f.svc.Authorize(t.Context(), in)
	require.NoError(t, err)

	req, err := f.svc.ApproveHost(t.Context(), one.Request.ApprovalCode, domain.OAuthScope{Capabilities: []string{"retrieval:read"}}, 0)

	require.NoError(t, err)
	assert.Equal(t, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, req.Granted)
	assert.Equal(t, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, f.repo.requests[one.Request.ID].Granted)

	for name, scope := range map[string]string{"several projects": "project:demo project:notes retrieval:read", "no project": "retrieval:read"} {
		in := f.input()
		in.Scope = scope
		a, err := f.svc.Authorize(t.Context(), in)
		require.NoError(t, err)

		_, err = f.svc.ApproveHost(t.Context(), a.Request.ApprovalCode, domain.OAuthScope{Capabilities: []string{"retrieval:read"}}, 0)

		assert.ErrorIs(t, err, domain.ErrProjectRequired, name)
		assert.ErrorIs(t, err, domain.ErrInvalidInput, name)
		assert.Equal(t, domain.OAuthRequestPending, f.repo.requests[a.Request.ID].Status, name)
	}
}

func TestOAuthHostDecisionsNeedAnEnrolledOwner(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	f.svc.WithGrants(testIssuer, ownerFake{})
	_, err := f.svc.ApproveHost(t.Context(), a.Request.ApprovalCode, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, 0)
	assert.ErrorIs(t, err, domain.ErrForbidden)
	_, err = f.svc.ListRequestsHost(t.Context())
	assert.ErrorIs(t, err, domain.ErrForbidden)
	_, err = f.svc.DenyHost(t.Context(), "nope")
	assert.ErrorIs(t, err, domain.ErrInvalidInput)
}

func TestApprovalCodesAvoidLookAlikes(t *testing.T) {
	for range 200 {
		code := newApprovalCode()
		assert.Len(t, code, domain.OAuthApprovalCodeLength)
		assert.NotContains(t, code, "0")
		assert.NotContains(t, code, "O")
		assert.NotContains(t, code, "1")
		assert.NotContains(t, code, "I")
		assert.NotContains(t, code, "L")
	}
}

// reload loads the same authorization request again from a browser holding
// the given resume cookies.
func (f *oauthFlow) reload(cookies ...string) (OAuthAuthorization, error) {
	in := f.input()
	in.Resume = cookies
	return f.svc.Authorize(f.t.Context(), in)
}

func TestOAuthAuthorizeReloadWithTheCookieShowsTheSameRequest(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	f.now = f.now.Add(3 * time.Minute)
	b, err := f.reload("unrelated", a.Cookie)
	require.NoError(t, err)
	assert.Equal(t, a.Request.ID, b.Request.ID)
	assert.Equal(t, a.Request.ApprovalCode, b.Request.ApprovalCode, "the reloaded page shows the code the owner may already have approved")
	assert.Equal(t, a.Cookie, b.Cookie, "the browser keeps the cookie it already holds")
	assert.Equal(t, a.Request.ExpiresAt, b.Request.ExpiresAt, "a reload does not extend the request")
	assert.Empty(t, b.Redirect)
	assert.False(t, b.Finished)
	assert.Len(t, f.repo.requests, 1, "no second request is stored")
}

func TestOAuthApprovalReachesTheReloadedPage(t *testing.T) {
	approve := func(f *oauthFlow, code string) {
		_, err := f.svc.ApproveHost(f.t.Context(), code, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, 0)
		require.NoError(f.t, err)
	}
	t.Run("the reloaded page's poll", func(t *testing.T) {
		f := newOAuthFlow(t)
		a := f.authorize()
		b, err := f.reload(a.Cookie)
		require.NoError(t, err)
		approve(f, a.Request.ApprovalCode)
		poll, err := f.svc.Poll(t.Context(), b.Request.ID, b.Cookie)
		require.NoError(t, err)
		require.False(t, poll.Pending)
		u, err := url.Parse(poll.Redirect)
		require.NoError(t, err)
		assert.Equal(t, "st-1", u.Query().Get("state"))
		assert.Len(t, u.Query().Get("code"), 52)
	})
	t.Run("a reload after approval", func(t *testing.T) {
		f := newOAuthFlow(t)
		a := f.authorize()
		approve(f, a.Request.ApprovalCode)
		b, err := f.reload(a.Cookie)
		require.NoError(t, err)
		u, err := url.Parse(b.Redirect)
		require.NoError(t, err)
		assert.Equal(t, "client.example", u.Host)
		assert.Equal(t, "st-1", u.Query().Get("state"))
		code := u.Query().Get("code")
		require.Len(t, code, 52)
		assert.Equal(t, oauthDigest(code), f.repo.requests[a.Request.ID].CodeDigest)
		assert.Empty(t, b.Cookie)

		_, err = f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
		assert.ErrorIs(t, err, domain.ErrForbidden, "the outcome is released once, to the reload or the poll")
		c, err := f.reload(a.Cookie)
		require.NoError(t, err)
		assert.True(t, c.Finished, "a later reload learns the sign-in finished")
		assert.Empty(t, c.Redirect)
		assert.Len(t, f.repo.requests, 1)
	})
	t.Run("a reload after denial or expiry", func(t *testing.T) {
		for name, decide := range map[string]func(f *oauthFlow, a OAuthAuthorization){
			"denied": func(f *oauthFlow, a OAuthAuthorization) {
				_, err := f.svc.DenyHost(f.t.Context(), a.Request.ApprovalCode)
				require.NoError(f.t, err)
			},
			"expired": func(f *oauthFlow, _ OAuthAuthorization) { f.now = f.now.Add(domain.OAuthRequestTTL) },
		} {
			f := newOAuthFlow(t)
			a := f.authorize()
			decide(f, a)
			b, err := f.reload(a.Cookie)
			require.NoError(t, err, name)
			u, err := url.Parse(b.Redirect)
			require.NoError(t, err, name)
			assert.Equal(t, "access_denied", u.Query().Get("error"), name)
			assert.Empty(t, u.Query().Get("code"), name)
			assert.Len(t, f.repo.requests, 1, name)
		}
	})
}

func TestOAuthAuthorizeRefusesALiveRequestToAnotherBrowser(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	for name, cookies := range map[string][]string{"no cookie": nil, "wrong cookie": {"wrong", strings.ToUpper(a.Cookie) + "x"}} {
		_, err := f.reload(cookies...)
		assert.ErrorIs(t, err, ErrOAuthRequestOpen, name)
	}
	other := f.input()
	other.State = "st-other"
	o, err := f.svc.Authorize(t.Context(), other)
	require.NoError(t, err)
	_, err = f.reload(o.Cookie)
	assert.ErrorIs(t, err, ErrOAuthRequestOpen, "another request's cookie does not open this one")

	_, err = f.svc.ApproveHost(t.Context(), a.Request.ApprovalCode, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}}, 0)
	require.NoError(t, err)
	f.now = f.now.Add(domain.OAuthRequestTTL)
	_, err = f.reload()
	assert.ErrorIs(t, err, ErrOAuthRequestOpen, "an approved request not yet handed over stays with its browser, even past expiry")
	assert.Len(t, f.repo.requests, 2)

	poll, err := f.svc.Poll(t.Context(), a.Request.ID, a.Cookie)
	require.NoError(t, err)
	assert.Contains(t, poll.Redirect, "code=", "the browser that opened it still gets the outcome")

	b, err := f.reload()
	require.NoError(t, err, "once handed over, the same address starts a new request")
	assert.NotEqual(t, a.Request.ID, b.Request.ID)
	assert.NotEqual(t, a.Request.ApprovalCode, b.Request.ApprovalCode)
	assert.NotEqual(t, a.Cookie, b.Cookie)
	assert.Equal(t, domain.OAuthRequestPending, f.repo.requests[b.Request.ID].Status)
}

func TestOAuthAuthorizeExpiredPendingRequestNoLongerBlocks(t *testing.T) {
	f := newOAuthFlow(t)
	a := f.authorize()
	f.now = f.now.Add(domain.OAuthRequestTTL)
	b, err := f.reload()
	require.NoError(t, err)
	assert.NotEqual(t, a.Request.ID, b.Request.ID)
	c, err := f.reload(a.Cookie)
	require.NoError(t, err)
	assert.Equal(t, a.Request.ID, c.Request.ID, "the first browser still learns its own request's outcome")
	assert.Contains(t, c.Redirect, "error=access_denied")
}

func TestOAuthAuthorizeDistinctParametersMakeDistinctRequests(t *testing.T) {
	f := newOAuthFlow(t)
	f.repo.regs[0].RedirectURIs = append(f.repo.regs[0].RedirectURIs, "http://127.0.0.1:9/cb")
	a := f.authorize()
	for name, mutate := range map[string]func(*OAuthAuthorizeInput){
		"state":     func(in *OAuthAuthorizeInput) { in.State = "st-2" },
		"challenge": func(in *OAuthAuthorizeInput) { in.CodeChallenge = challenge("other-verifier") },
		"scope":     func(in *OAuthAuthorizeInput) { in.Scope = "project:demo retrieval:read" },
		"resource":  func(in *OAuthAuthorizeInput) { in.Resource = testIssuer + "/v1" },
		"redirect":  func(in *OAuthAuthorizeInput) { in.RedirectURI = "http://127.0.0.1:9/cb" },
	} {
		in := f.input()
		mutate(&in)
		in.Resume = []string{a.Cookie}
		b, err := f.svc.Authorize(t.Context(), in)
		require.NoError(t, err, name)
		assert.NotEqual(t, a.Request.ID, b.Request.ID, name)
		assert.NotEqual(t, a.Request.ApprovalCode, b.Request.ApprovalCode, name)
		assert.NotEqual(t, a.Cookie, b.Cookie, name)
	}
	assert.Len(t, f.repo.requests, 6)
}

func TestOAuthAuthorizeFindsTheRequestAmongManyWithTheSameState(t *testing.T) {
	f := newOAuthFlow(t)
	// Requests that share the state and challenge but ask for other scopes,
	// stored before the one the browser opens, never hide it.
	for i := range 2 * maxSameOAuthRequests {
		in := f.input()
		in.Scope = fmt.Sprintf("project:other-%02d retrieval:read", i)
		_, err := f.svc.Authorize(t.Context(), in)
		require.NoError(t, err, i)
		f.now = f.now.Add(time.Second)
	}
	a := f.authorize()
	f.now = f.now.Add(time.Second)
	_, err := f.reload()
	assert.ErrorIs(t, err, ErrOAuthRequestOpen, "another browser is still refused")
	_, err = f.reload("wrong")
	assert.ErrorIs(t, err, ErrOAuthRequestOpen)
	b, err := f.reload(a.Cookie)
	require.NoError(t, err)
	assert.Equal(t, a.Request.ID, b.Request.ID, "the browser that opened it gets it back")
	assert.Len(t, f.repo.requests, 2*maxSameOAuthRequests+1)
}
