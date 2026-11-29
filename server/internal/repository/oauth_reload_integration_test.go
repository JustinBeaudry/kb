package repository_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/gateway"
	"github.com/JustinBeaudry/kb/server/internal/handler"
	"github.com/JustinBeaudry/kb/server/internal/repository"
	"github.com/JustinBeaudry/kb/server/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOAuthAuthorizeReloadRealGraph loads the same authorization address
// again, as a browser reload or a second open does, against a real graph: the
// browser that opened it gets the same request and code back and is sent on
// once the owner decides; another browser is refused while the request is
// live, even among many requests with the same state and other scopes;
// identical loads arriving together store one request.
func TestOAuthAuthorizeReloadRealGraph(t *testing.T) {
	store, _, _ := jobsGraph(t)
	identities := repository.NewIdentityRepository(store)
	identity := service.NewIdentityService(store, identities, gateway.NostrIdentity{})
	_, err := identity.Setup(t.Context(), domain.OwnerIdentity{ID: "owner", PublicKey: "79be667ef9dcbbac55a06295ce870b07029bfcdb2dce28d959f2815b16f81798"}, service.EnrollInput{ClientID: "collector", Role: domain.RoleCollector, ProjectIDs: []string{"demo"}, Capabilities: []string{"artifacts:write"}})
	require.NoError(t, err)

	var root http.Handler
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { root.ServeHTTP(w, r) }))
	t.Cleanup(server.Close)
	origin := server.URL
	grants := service.NewOAuthService(store, repository.NewOAuthRepository(store), time.Now).WithGrants(origin, identities)
	root = handler.NewOAuthHandler(grants, slog.New(slog.DiscardHandler))
	redirect := "http://127.0.0.1:9/callback"
	reg, err := grants.Register(t.Context(), service.OAuthRegistrationInput{RedirectURIs: []string{redirect}, ClientName: "CLI", TokenEndpointAuthMethod: "none", GrantTypes: []string{"authorization_code", "refresh_token"}, ResponseTypes: []string{"code"}})
	require.NoError(t, err)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	scoped := func(state, scope string) string {
		sum := sha256.Sum256([]byte(strings.Repeat("v", 42) + state))
		return origin + handler.OAuthAuthorizePath + "?" + url.Values{
			"client_id": {reg.ID}, "redirect_uri": {redirect}, "response_type": {"code"},
			"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
			"state": {state}, "resource": {origin + "/v1"}, "scope": {scope},
		}.Encode()
	}
	address := func(state string) string { return scoped(state, "project:demo status:read") }
	type page struct {
		status         int
		body, location string
		id, code       string
		poll, resume   *http.Cookie
	}
	load := func(target string, cookies ...*http.Cookie) page {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, target, nil)
		require.NoError(t, err)
		for _, c := range cookies {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		p := page{status: resp.StatusCode, body: string(body), location: resp.Header.Get("Location")}
		if m := regexp.MustCompile(`data-request="([^"]+)"`).FindStringSubmatch(p.body); m != nil {
			p.id = m[1]
		}
		if m := regexp.MustCompile(`<p class="code">([^<]+)</p>`).FindStringSubmatch(p.body); m != nil {
			p.code = m[1]
		}
		for _, c := range resp.Cookies() {
			switch {
			case c.Name == handler.OAuthRequestCookie:
				p.poll = c
			case strings.HasPrefix(c.Name, handler.OAuthResumeCookiePrefix):
				p.resume = c
			}
		}
		return p
	}
	poll := func(id string, cookie *http.Cookie) (int, map[string]string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, origin+handler.OAuthRequestsPath+id, nil)
		require.NoError(t, err)
		req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var body map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}
	approve := func(code string) {
		t.Helper()
		_, err := grants.ApproveHost(t.Context(), code, domain.OAuthScope{Projects: []string{"demo"}, Capabilities: []string{"status:read"}}, 0)
		require.NoError(t, err)
	}

	// The browser that opened the address reloads it: same request, same code.
	first := load(address("st-1"))
	require.Equal(t, http.StatusOK, first.status, first.body)
	require.NotEmpty(t, first.id)
	require.NotEmpty(t, first.code)
	require.NotNil(t, first.poll)
	require.NotNil(t, first.resume)
	again := load(address("st-1"), first.poll, first.resume)
	require.Equal(t, http.StatusOK, again.status, again.body)
	assert.Equal(t, first.id, again.id)
	assert.Equal(t, first.code, again.code)
	require.NotNil(t, again.poll)
	assert.Equal(t, first.poll.Value, again.poll.Value)

	// Another browser, with no cookie or another request's, is refused.
	other := load(address("st-1"))
	assert.Equal(t, http.StatusConflict, other.status)
	assert.Empty(t, other.code)
	assert.Nil(t, other.poll)
	unrelated := load(address("st-unrelated"))
	require.Equal(t, http.StatusOK, unrelated.status, "distinct parameters make a distinct request")
	assert.NotEqual(t, first.id, unrelated.id)
	assert.NotEqual(t, first.code, unrelated.code)
	assert.Equal(t, http.StatusConflict, load(address("st-1"), unrelated.resume).status)
	pending, err := grants.ListRequestsHost(t.Context())
	require.NoError(t, err)
	assert.Len(t, pending, 2)

	// Approving the code the page shows sends the reloaded page on.
	approve(again.code)
	status, done := poll(again.id, again.poll)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "done", done["status"])
	back, err := url.Parse(done["redirect"])
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9", back.Host)
	assert.Equal(t, "st-1", back.Query().Get("state"))
	assert.NotEmpty(t, back.Query().Get("code"))
	finished := load(address("st-1"), first.resume)
	assert.Equal(t, http.StatusOK, finished.status)
	assert.Contains(t, finished.body, "has finished")
	assert.Empty(t, finished.code)
	fresh := load(address("st-1"))
	require.Equal(t, http.StatusOK, fresh.status, "once handed over, the address starts a new request")
	assert.NotEqual(t, first.id, fresh.id)

	// A reload after the owner decided goes straight to the outcome.
	second := load(address("st-2"))
	require.Equal(t, http.StatusOK, second.status)
	approve(second.code)
	outcome := load(address("st-2"), second.resume)
	require.Equal(t, http.StatusFound, outcome.status)
	back, err = url.Parse(outcome.location)
	require.NoError(t, err)
	assert.Equal(t, "st-2", back.Query().Get("state"))
	assert.NotEmpty(t, back.Query().Get("code"))
	status, _ = poll(second.id, second.poll)
	assert.Equal(t, http.StatusNotFound, status, "the outcome is released once")

	// Without script, the page's continue address waits, then sends it on.
	third := load(address("st-4"))
	require.Equal(t, http.StatusOK, third.status)
	assert.Contains(t, third.body, handler.OAuthRequestsPath+third.id+handler.OAuthContinueSuffix)
	waiting := load(origin+handler.OAuthRequestsPath+third.id+handler.OAuthContinueSuffix, third.poll)
	require.Equal(t, http.StatusOK, waiting.status)
	assert.Contains(t, waiting.body, `http-equiv="refresh"`)
	assert.Contains(t, waiting.body, third.code)
	assert.Equal(t, http.StatusNotFound, load(origin+handler.OAuthRequestsPath+third.id+handler.OAuthContinueSuffix).status)
	approve(third.code)
	sent := load(origin+handler.OAuthRequestsPath+third.id+handler.OAuthContinueSuffix, third.poll)
	require.Equal(t, http.StatusSeeOther, sent.status)
	back, err = url.Parse(sent.location)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1:9", back.Host)
	assert.Equal(t, "st-4", back.Query().Get("state"))
	assert.NotEmpty(t, back.Query().Get("code"))
	assert.Equal(t, http.StatusNotFound, load(origin+handler.OAuthRequestsPath+third.id+handler.OAuthContinueSuffix, third.poll).status, "the outcome is released once")

	// Identical loads arriving together store one request.
	var wg sync.WaitGroup
	statuses := make([]int, 4)
	for i := range statuses {
		wg.Go(func() { statuses[i] = load(address("st-3")).status })
	}
	wg.Wait()
	ok := 0
	for _, s := range statuses {
		if s == http.StatusOK {
			ok++
		} else {
			assert.Equal(t, http.StatusConflict, s)
		}
	}
	assert.Equal(t, 1, ok, statuses)

	// Many requests with the same state and challenge but other scopes,
	// stored first, never hide the request a browser opened from the lookup.
	for i := range 20 {
		require.Equal(t, http.StatusOK, load(scoped("st-5", fmt.Sprintf("project:other-%02d status:read", i))).status, i)
	}
	target := load(address("st-5"))
	require.Equal(t, http.StatusOK, target.status, target.body)
	assert.Equal(t, http.StatusConflict, load(address("st-5")).status, "another browser is still refused")
	resumed := load(address("st-5"), target.resume)
	require.Equal(t, http.StatusOK, resumed.status, resumed.body)
	assert.Equal(t, target.id, resumed.id, "the browser that opened it gets it back")
	assert.Equal(t, target.code, resumed.code)
}
