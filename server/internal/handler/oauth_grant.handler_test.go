package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type grantsFake struct {
	registrarFake
	issuer    string
	auth      service.OAuthAuthorization
	authErr   error
	got       service.OAuthAuthorizeInput
	poll      service.OAuthPoll
	pollErr   error
	pollID    string
	pollValue string
}

func (f *grantsFake) Issuer() string { return f.issuer }

func (f *grantsFake) Authorize(_ context.Context, in service.OAuthAuthorizeInput) (service.OAuthAuthorization, error) {
	f.got = in
	return f.auth, f.authErr
}

func (f *grantsFake) Poll(_ context.Context, id, cookie string) (service.OAuthPoll, error) {
	f.pollID, f.pollValue = id, cookie
	return f.poll, f.pollErr
}

func newGrantsFake() *grantsFake {
	return &grantsFake{
		issuer: "https://kb.example",
		auth: service.OAuthAuthorization{Cookie: "browser-cookie", Request: domain.OAuthRequest{
			ID: "or_ABC", ApprovalCode: "ABCDEFGH", ClientName: "<script>alert(1)</script>", RedirectURI: "https://app.example/cb",
			Requested: domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read"}},
			ExpiresAt: time.Now().Add(domain.OAuthRequestTTL),
		}},
	}
}

const authorizeQuery = "?client_id=oc_1&redirect_uri=https%3A%2F%2Fapp.example%2Fcb%3Fkeep%3D1&response_type=code&code_challenge=c&code_challenge_method=S256&state=s1&resource=https%3A%2F%2Fkb.example%2Fmcp&scope=project%3Ademo"

func TestOAuthAuthorizeShowsALockedDownApprovalPage(t *testing.T) {
	f := newGrantsFake()
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, service.OAuthAuthorizeInput{ClientID: "oc_1", RedirectURI: "https://app.example/cb?keep=1", ResponseType: "code", CodeChallenge: "c", CodeChallengeMethod: "S256", State: "s1", Resource: "https://kb.example/mcp", Scope: "project:demo"}, f.got)

	h := w.Header()
	assert.Contains(t, h.Get("Content-Security-Policy"), "frame-ancestors 'none'")
	assert.Contains(t, h.Get("Content-Security-Policy"), "default-src 'none'")
	assert.NotContains(t, h.Get("Content-Security-Policy"), "script-src", "the page runs no script at all")
	assert.NotContains(t, h.Get("Content-Security-Policy"), "connect-src")
	assert.NotContains(t, h.Get("Content-Security-Policy"), "unsafe-inline")
	assert.Equal(t, "DENY", h.Get("X-Frame-Options"))
	assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
	assert.Equal(t, "no-store", h.Get("Cache-Control"))
	assert.Empty(t, h.Get("Access-Control-Allow-Origin"), "the page is never readable cross-origin")

	cookies := w.Result().Cookies()
	require.Len(t, cookies, 2)
	c := cookies[0]
	assert.Equal(t, OAuthRequestCookie, c.Name)
	assert.Equal(t, "browser-cookie", c.Value)
	assert.Equal(t, OAuthRequestsPath+"or_ABC", c.Path, "the cookie is sent only to this request's poll")
	resume := cookies[1]
	assert.Equal(t, OAuthResumeCookiePrefix+"or_ABC", resume.Name)
	assert.Equal(t, "browser-cookie", resume.Value)
	assert.Equal(t, OAuthAuthorizePath, resume.Path, "the resume cookie is sent only to the authorize address")
	for _, c := range cookies {
		assert.True(t, c.Secure, c.Name)
		assert.True(t, c.HttpOnly, c.Name)
		assert.Equal(t, http.SameSiteStrictMode, c.SameSite, c.Name)
		assert.Greater(t, c.MaxAge, int(domain.OAuthRequestTTL.Seconds()), "the cookie outlives the request, so the poll after expiry still reaches kb")
		assert.LessOrEqual(t, c.MaxAge, int((domain.OAuthRequestTTL + 5*time.Minute).Seconds()))
	}

	body := w.Body.String()
	assert.Contains(t, body, "app.example", "the page names where the browser will be sent")
	assert.Contains(t, body, "ABCD-EFGH")
	assert.Contains(t, body, "not verified")
	assert.NotContains(t, body, "<script>alert", "the client's name is escaped")
	assert.NotContains(t, body, "<script", "no script, so the continue address is the page's one consumer of the outcome")
	assert.NotContains(t, body, "approve.js")
	assert.Contains(t, body, `data-request="or_ABC"`)
	assert.Contains(t, body, `<meta http-equiv="refresh" content="3;url=/oauth/requests/or_ABC/continue">`, "the page returns to the app without script")
	assert.Contains(t, body, `<a href="/oauth/requests/or_ABC/continue">I've approved it, continue</a>`)
	assert.NotContains(t, body, `url=/oauth/authorize`, "the page never reloads the authorize address, which would start a new request")
}

func TestOAuthApprovalPageNamesTheSiteThatPublishedAMetadataClient(t *testing.T) {
	f := newGrantsFake()
	f.auth.Request.ClientID = "https://publisher.example/oauth/client.json"
	f.auth.Request.ClientName = "Published App"
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, "publisher.example")
	assert.Contains(t, body, "Published App")
	assert.NotContains(t, body, "not verified", "the publisher was read from the client ID itself")
}

func TestOAuthAuthorizeNeverRedirectsBeforeTheRedirectURIIsKnown(t *testing.T) {
	for _, err := range []error{domain.ErrUnauthorized, domain.ErrInvalidInput} {
		f := newGrantsFake()
		f.authErr = err
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
		assert.Equal(t, http.StatusBadRequest, w.Code, err)
		assert.Empty(t, w.Header().Get("Location"), err)
		assert.Empty(t, w.Result().Cookies(), err)
		assert.Contains(t, w.Body.String(), "isn't valid", err)
	}
	f := newGrantsFake()
	f.authErr = domain.ErrUnavailable
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Empty(t, w.Header().Get("Location"))
}

func TestOAuthAuthorizeNeverRedirectsWithoutARegisteredURI(t *testing.T) {
	f := newGrantsFake()
	f.authErr = &service.OAuthRedirectError{Code: "invalid_scope", Description: "Unknown scope."}
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	assert.Equal(t, http.StatusBadRequest, w.Code, "the request's own redirect_uri is never trusted")
	assert.Empty(t, w.Header().Get("Location"))
}

func TestOAuthAuthorizeRedirectsClientErrorsWithStateAndIssuer(t *testing.T) {
	f := newGrantsFake()
	f.authErr = &service.OAuthRedirectError{Code: "invalid_scope", Description: "Unknown scope.", RedirectURI: "https://app.example/cb?keep=1"}
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	require.Equal(t, http.StatusFound, w.Code)
	target, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "app.example", target.Host)
	assert.Equal(t, "/cb", target.Path)
	q := target.Query()
	assert.Equal(t, "invalid_scope", q.Get("error"))
	assert.Equal(t, "s1", q.Get("state"))
	assert.Equal(t, "https://kb.example", q.Get("iss"))
	assert.Equal(t, "1", q.Get("keep"), "the registered URI keeps its own query")
	assert.Empty(t, w.Result().Cookies())

	f.got = service.OAuthAuthorizeInput{}
	w = httptest.NewRecorder()
	bad := strings.Replace(authorizeQuery, "state=s1", "state=%0A", 1)
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+bad, nil))
	require.Equal(t, http.StatusFound, w.Code)
	target, err = url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.False(t, target.Query().Has("state"), "an invalid state is never echoed")
}

func TestOAuthPollAnswersOnlyTheBrowserThatStartedTheRequest(t *testing.T) {
	poll := func(f *grantsFake, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, r)
		return w
	}
	cookie := &http.Cookie{Name: OAuthRequestCookie, Value: "browser-cookie"}

	f := newGrantsFake()
	f.poll = service.OAuthPoll{Pending: true}
	w := poll(f, OAuthRequestsPath+"or_ABC", nil)
	assert.Equal(t, http.StatusNotFound, w.Code, "no cookie learns nothing")
	assert.Empty(t, f.pollID, "and costs no graph work")

	w = poll(f, OAuthRequestsPath+"or_ABC", cookie)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "or_ABC", f.pollID)
	assert.Equal(t, "browser-cookie", f.pollValue)
	assert.JSONEq(t, `{"status":"pending"}`, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	f.poll = service.OAuthPoll{Redirect: "https://app.example/cb?code=x&state=s1"}
	w = poll(f, OAuthRequestsPath+"or_ABC", cookie)
	require.Equal(t, http.StatusOK, w.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, map[string]string{"status": "done", "redirect": "https://app.example/cb?code=x&state=s1"}, body)

	f.pollErr = domain.ErrForbidden
	w = poll(f, OAuthRequestsPath+"or_ABC", cookie)
	assert.Equal(t, http.StatusNotFound, w.Code, "a wrong cookie or a released request is indistinguishable from none")
	assert.NotContains(t, w.Body.String(), "redirect")

	for _, path := range []string{OAuthRequestsPath, OAuthRequestsPath + "a/b", OAuthRequestsPath + strings.Repeat("a", 65)} {
		f := newGrantsFake()
		w := poll(f, path, cookie)
		assert.Equal(t, http.StatusNotFound, w.Code, path)
		assert.Empty(t, f.pollID, path)
	}

	r := httptest.NewRequest(http.MethodPost, OAuthRequestsPath+"or_ABC", nil)
	r.AddCookie(cookie)
	w = httptest.NewRecorder()
	NewOAuthHandler(newGrantsFake(), nil).ServeHTTP(w, r)
	assert.Equal(t, http.StatusMethodNotAllowed, w.Code)
}

func TestOAuthApprovalPageAssetsAreServedAndNothingElse(t *testing.T) {
	f := newGrantsFake()
	for path, kind := range map[string]string{"/oauth/static/approve.js": "text/javascript", "/oauth/static/approve.css": "text/css"} {
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusOK, w.Code, path)
		assert.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), kind), path)
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"), path)
	}
	for _, path := range []string{"/oauth/static/", "/oauth/static/../oauth.handler.go", "/oauth/static/other.js"} {
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusNotFound, w.Code, path)
	}
}

func TestOAuthGrantEndpointsStayClosedWithoutAnIssuer(t *testing.T) {
	f := newGrantsFake()
	f.issuer = ""
	for _, path := range []string{OAuthAuthorizePath + authorizeQuery, OAuthRequestsPath + "or_ABC", "/oauth/static/approve.js"} {
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		assert.Equal(t, http.StatusNotFound, w.Code, path)
	}
	assert.Empty(t, f.got.ClientID)
}

func TestOAuthAuthorizeReloadSendsTheResumeCookiesAndKeepsTheExpiry(t *testing.T) {
	f := newGrantsFake()
	f.auth.Request.ExpiresAt = time.Now().Add(3 * time.Minute)
	r := httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil)
	r.AddCookie(&http.Cookie{Name: OAuthResumeCookiePrefix + "or_ABC", Value: "browser-cookie"})
	r.AddCookie(&http.Cookie{Name: OAuthRequestCookie, Value: "poll-only"})
	r.AddCookie(&http.Cookie{Name: "other", Value: "x"})
	for i := range 20 {
		r.AddCookie(&http.Cookie{Name: OAuthResumeCookiePrefix + "or_" + strings.Repeat("Z", i+1), Value: "old"})
	}
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, r)
	require.Equal(t, http.StatusOK, w.Code)
	require.Len(t, f.got.Resume, service.MaxOAuthResumeCookies, "only resume cookies, and only a few, reach the service")
	assert.Equal(t, "browser-cookie", f.got.Resume[0])
	assert.NotContains(t, f.got.Resume, "poll-only")
	assert.NotContains(t, f.got.Resume, "x")
	assert.Contains(t, w.Body.String(), "ABCD-EFGH")
	cookies := w.Result().Cookies()
	require.Len(t, cookies, 2)
	for _, c := range cookies {
		assert.LessOrEqual(t, c.MaxAge, int((3*time.Minute + oauthRequestCookieGrace).Seconds()), "a reload never extends the cookies past the request")
		assert.Greater(t, c.MaxAge, int((3 * time.Minute).Seconds()))
	}
}

func TestOAuthAuthorizeReloadAfterTheDecisionGoesToTheOutcome(t *testing.T) {
	f := newGrantsFake()
	f.auth = service.OAuthAuthorization{Request: f.auth.Request, Redirect: "https://app.example/cb?code=x&state=s1"}
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	require.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "https://app.example/cb?code=x&state=s1", w.Header().Get("Location"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	assert.Empty(t, w.Result().Cookies())

	f.auth = service.OAuthAuthorization{Request: f.auth.Request, Finished: true}
	w = httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "has finished")
	assert.NotContains(t, w.Body.String(), "ABCD-EFGH")
	assert.NotContains(t, w.Body.String(), "approve.js", "nothing polls a finished request")
	assert.Empty(t, w.Header().Get("Location"))
	assert.Empty(t, w.Result().Cookies())
}

func TestOAuthAuthorizeRefusesASecondBrowser(t *testing.T) {
	f := newGrantsFake()
	f.authErr = service.ErrOAuthRequestOpen
	w := httptest.NewRecorder()
	NewOAuthHandler(f, nil).ServeHTTP(w, httptest.NewRequest(http.MethodGet, OAuthAuthorizePath+authorizeQuery, nil))
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Empty(t, w.Header().Get("Location"), "the app's own browser is still waiting, so nothing is sent back to it")
	assert.Empty(t, w.Result().Cookies())
	body := w.Body.String()
	assert.Contains(t, body, "already open in another browser")
	assert.NotContains(t, body, "ABCD-EFGH")
	assert.NotContains(t, body, "data-request")
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
}

func TestOAuthContinueWorksWithoutScript(t *testing.T) {
	cont := func(f *grantsFake, method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		NewOAuthHandler(f, nil).ServeHTTP(w, r)
		return w
	}
	path := OAuthRequestsPath + "or_ABC" + OAuthContinueSuffix
	cookie := &http.Cookie{Name: OAuthRequestCookie, Value: "browser-cookie"}
	// The poll cookie's path, the request's poll path, covers its continue path.
	assert.True(t, strings.HasPrefix(path, OAuthRequestsPath+"or_ABC/"))

	f := newGrantsFake()
	f.auth.Request.ClientID = "https://publisher.example/oauth/client.json"
	f.auth.Request.Resource = domain.OAuthResourceAPI
	f.poll = service.OAuthPoll{Pending: true, Request: f.auth.Request}
	w := cont(f, http.MethodGet, path, cookie)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "or_ABC", f.pollID)
	assert.Equal(t, "browser-cookie", f.pollValue)
	body := w.Body.String()
	assert.Contains(t, body, "Waiting for your decision")
	assert.Contains(t, body, `<meta http-equiv="refresh" content="3;url=/oauth/requests/or_ABC/continue">`, "the page checks this address again")
	assert.Contains(t, body, `<a href="/oauth/requests/or_ABC/continue">I've approved it, continue</a>`)
	for _, want := range []string{
		"An app is asking for access to kb", "app.example", "publisher.example", "&lt;script&gt;alert(1)&lt;/script&gt;",
		"demo", "retrieval:read", "kb's HTTP API", "ABCD-EFGH",
		"kb-admin oauth-approve --code ABCD-EFGH --capabilities retrieval:read --ttl 720h", "kb-admin oauth-deny --code ABCD-EFGH", "expires in 10 minutes",
	} {
		assert.Contains(t, body, want, "the page shows the whole request again")
	}
	assert.NotContains(t, body, "<script")
	assert.Empty(t, w.Result().Cookies(), "the continue address sets no cookie")
	assert.Equal(t, oauthPageCSP, w.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))
	assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.True(t, strings.HasPrefix(w.Header().Get("Content-Type"), "text/html"))

	f.poll = service.OAuthPoll{Redirect: "http://127.0.0.1:9/callback?code=x&iss=https%3A%2F%2Fkb.example&state=s1"}
	w = cont(f, http.MethodGet, path, cookie)
	require.Equal(t, http.StatusSeeOther, w.Code)
	target, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9", target.Host)
	assert.Equal(t, "x", target.Query().Get("code"))
	assert.Equal(t, "s1", target.Query().Get("state"))
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	f.pollErr = domain.ErrForbidden
	w = cont(f, http.MethodGet, path, &http.Cookie{Name: OAuthRequestCookie, Value: "wrong"})
	assert.Equal(t, http.StatusNotFound, w.Code, "a wrong cookie or a released request learns nothing")
	assert.Contains(t, w.Body.String(), "start again from your app")
	assert.Empty(t, w.Header().Get("Location"))

	f = newGrantsFake()
	w = cont(f, http.MethodGet, path, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	assert.Contains(t, w.Body.String(), "no longer active")
	assert.Empty(t, f.pollID, "no cookie costs no graph work")
	for _, bad := range []string{OAuthRequestsPath + OAuthContinueSuffix, OAuthRequestsPath + "a/b" + OAuthContinueSuffix, OAuthRequestsPath + strings.Repeat("a", 65) + OAuthContinueSuffix} {
		w = cont(f, http.MethodGet, bad, cookie)
		assert.Equal(t, http.StatusNotFound, w.Code, bad)
		assert.Empty(t, f.pollID, bad)
	}

	f.pollErr = domain.ErrUnavailable
	w = cont(f, http.MethodGet, path, cookie)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Equal(t, "5", w.Header().Get("Retry-After"))
	assert.Contains(t, w.Body.String(), `<meta http-equiv="refresh" content="5">`, "a passing outage is retried by the page itself")
	assert.Equal(t, "DENY", w.Header().Get("X-Frame-Options"))

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		w = cont(newGrantsFake(), method, path, cookie)
		assert.Equal(t, http.StatusMethodNotAllowed, w.Code, method)
		assert.Equal(t, "GET", w.Header().Get("Allow"), method)
	}
}

func TestApproveArgumentsSuggestWhatTheRequestAsked(t *testing.T) {
	for name, tc := range map[string]struct {
		scope        domain.OAuthScope
		want         string
		needsProject bool
	}{
		"one project is inferred": {
			domain.OAuthScope{Projects: []string{"justin"}, Capabilities: []string{"retrieval:read", "status:read", "memory:export"}},
			" --capabilities retrieval:read,status:read,memory:export --ttl 720h", false,
		},
		"several projects are named": {
			domain.OAuthScope{Projects: []string{"demo", "notes"}, Capabilities: []string{"retrieval:read"}},
			" --project demo,notes --capabilities retrieval:read --ttl 720h", false,
		},
		"no project needs a choice": {
			domain.OAuthScope{},
			" --project PROJECT --capabilities retrieval:read --ttl 720h", true,
		},
		"an unsafe project falls back": {
			domain.OAuthScope{Projects: []string{"a;rm -rf ~"}, Capabilities: []string{"retrieval:read"}},
			" --project PROJECT --capabilities retrieval:read --ttl 720h", true,
		},
		"a project like a flag falls back": {
			domain.OAuthScope{Projects: []string{"-x"}},
			" --project PROJECT --capabilities retrieval:read --ttl 720h", true,
		},
		"an unknown capability falls back": {
			domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"retrieval:read", "$(id)"}},
			" --capabilities retrieval:read --ttl 720h", false,
		},
	} {
		got, needs := approveArguments(tc.scope)
		assert.Equal(t, tc.want, got, name)
		assert.Equal(t, tc.needsProject, needs, name)
	}
}
