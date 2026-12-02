package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testMetadataID = "https://app.example/oauth/client.json"

type metadataFetcherFake struct {
	body   string
	maxAge time.Duration
	err    error
	calls  int
}

func (f *metadataFetcherFake) FetchClientMetadata(_ context.Context, id string) ([]byte, time.Duration, error) {
	f.calls++
	return []byte(f.body), f.maxAge, f.err
}

func metadataDoc(extra string) string {
	return `{"client_id":"` + testMetadataID + `","client_name":"App","redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"none","grant_types":["authorization_code","refresh_token"],"response_types":["code"]` + extra + `}`
}

func newMetadataFlow(t *testing.T, fetcher *metadataFetcherFake) *oauthFlow {
	f := newOAuthFlow(t)
	f.svc.WithClientMetadata(fetcher)
	return f
}

func metadataInput(f *oauthFlow) OAuthAuthorizeInput {
	in := f.input()
	in.ClientID = testMetadataID
	in.RedirectURI = "https://app.example/cb"
	return in
}

func TestOAuthAuthorizeAcceptsAClientIDMetadataDocument(t *testing.T) {
	fetcher := &metadataFetcherFake{body: metadataDoc(""), maxAge: 5 * time.Minute}
	f := newMetadataFlow(t, fetcher)
	a, err := f.svc.Authorize(t.Context(), metadataInput(f))
	require.NoError(t, err)
	assert.Equal(t, testMetadataID, a.Request.ClientID, "the request names the document URL, which token exchange then checks")
	assert.Equal(t, "App", a.Request.ClientName)

	var stored *domain.OAuthRegistration
	for i := range f.repo.regs {
		if f.repo.regs[i].ID == testMetadataID {
			stored = &f.repo.regs[i]
		}
	}
	require.NotNil(t, stored, "a registration keyed by the URL backs grants and pruning")
	assert.Equal(t, []string{"https://app.example/cb"}, stored.RedirectURIs)
	assert.Equal(t, f.now.Add(domain.OAuthRegistrationTTL), stored.ExpiresAt)

	f.now = f.now.Add(2 * time.Minute)
	again := metadataInput(f)
	again.State = "st-2"
	_, err = f.svc.Authorize(t.Context(), again)
	require.NoError(t, err)
	assert.Equal(t, 1, fetcher.calls, "a document is reused for its default lifetime")

	f.now = f.now.Add(5 * time.Minute)
	fetcher.body = `{"client_id":"` + testMetadataID + `","client_name":"App 2","redirect_uris":["https://app.example/new"]}`
	in := metadataInput(f)
	_, err = f.svc.Authorize(t.Context(), in)
	assert.ErrorIs(t, err, domain.ErrUnauthorized, "after expiry the document is read again, and it no longer lists the old redirect URI")
	assert.Equal(t, 2, fetcher.calls)
	in.RedirectURI = "https://app.example/new"
	a, err = f.svc.Authorize(t.Context(), in)
	require.NoError(t, err)
	assert.Equal(t, "App 2", a.Request.ClientName)
	assert.Equal(t, 2, fetcher.calls)
}

func TestOAuthAuthorizeRefusesMetadataClientsKbCannotTrust(t *testing.T) {
	cases := map[string]struct {
		id, body string
		err      error
		fetches  int
	}{
		"fetch failed":          {testMetadataID, "", errors.New("dial refused"), 1},
		"not json":              {testMetadataID, "<html>", nil, 1},
		"two objects":           {testMetadataID, metadataDoc("") + "{}", nil, 1},
		"trailing garbage":      {testMetadataID, metadataDoc("") + "x", nil, 1},
		"array":                 {testMetadataID, "[]", nil, 1},
		"null":                  {testMetadataID, "null", nil, 1},
		"other client_id":       {testMetadataID, `{"client_id":"https://evil.example/c.json","redirect_uris":["https://app.example/cb"]}`, nil, 1},
		"client_id differs":     {testMetadataID, `{"client_id":"https://app.example/oauth/client.json/","redirect_uris":["https://app.example/cb"]}`, nil, 1},
		"shared secret":         {testMetadataID, metadataDoc(`,"client_secret":"s"`), nil, 1},
		"secret expiry":         {testMetadataID, metadataDoc(`,"client_secret_expires_at":0`), nil, 1},
		"confidential":          {testMetadataID, `{"client_id":"` + testMetadataID + `","redirect_uris":["https://app.example/cb"],"token_endpoint_auth_method":"private_key_jwt"}`, nil, 1},
		"implicit grant":        {testMetadataID, `{"client_id":"` + testMetadataID + `","redirect_uris":["https://app.example/cb"],"grant_types":["implicit"]}`, nil, 1},
		"no redirect uris":      {testMetadataID, `{"client_id":"` + testMetadataID + `"}`, nil, 1},
		"http redirect":         {testMetadataID, `{"client_id":"` + testMetadataID + `","redirect_uris":["http://app.example/cb"]}`, nil, 1},
		"unlisted redirect uri": {testMetadataID, `{"client_id":"` + testMetadataID + `","redirect_uris":["https://app.example/other"]}`, nil, 1},
		"not a metadata url":    {"https://app.example:8443/c.json", metadataDoc(""), nil, 0},
		"query in url":          {"https://app.example/c.json?x=1", metadataDoc(""), nil, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fetcher := &metadataFetcherFake{body: tc.body, err: tc.err}
			f := newMetadataFlow(t, fetcher)
			in := metadataInput(f)
			in.ClientID = tc.id
			_, err := f.svc.Authorize(t.Context(), in)
			assert.ErrorIs(t, err, domain.ErrUnauthorized, "never redirected: the redirect URI is not known to be the client's")
			assert.Equal(t, tc.fetches, fetcher.calls)
			assert.Len(t, f.repo.regs, 1, "nothing is stored for a refused client")
			assert.Empty(t, f.repo.requests)
		})
	}
}

func TestOAuthAuthorizeIgnoresMetadataClientsWhenNotEnabled(t *testing.T) {
	f := newOAuthFlow(t)
	_, err := f.svc.Authorize(t.Context(), metadataInput(f))
	assert.ErrorIs(t, err, domain.ErrUnauthorized)
}

func TestOAuthMetadataRegistrationsShareTheRegistrationCap(t *testing.T) {
	fetcher := &metadataFetcherFake{body: metadataDoc("")}
	f := newMetadataFlow(t, fetcher)
	f.repo.full = true
	_, err := f.svc.Authorize(t.Context(), metadataInput(f))
	var redirect *OAuthRedirectError
	require.ErrorAs(t, err, &redirect, "the redirect URI is known by now, so the client hears it should retry")
	assert.Equal(t, "temporarily_unavailable", redirect.Code)
	assert.Equal(t, metadataInput(f).RedirectURI, redirect.RedirectURI)
}

func TestMetadataAuthorizationRefreshesChangedRedirects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		maxAge time.Duration
	}{
		{"no reuse", 0},
		{"short lifetime", 4 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fetcher := &metadataFetcherFake{body: metadataDoc(""), maxAge: tc.maxAge}
			f := newMetadataFlow(t, fetcher)
			in := metadataInput(f)
			_, err := f.svc.Authorize(t.Context(), in)
			require.NoError(t, err)
			fetcher.body = `{"client_id":"` + testMetadataID + `","redirect_uris":["https://app.example/new"]}`
			if tc.maxAge > 0 {
				f.now = f.now.Add(tc.maxAge - time.Nanosecond)
				in.State = "before-expiry"
				_, err = f.svc.Authorize(t.Context(), in)
				require.NoError(t, err)
				require.Equal(t, 1, fetcher.calls)
				f.now = f.now.Add(time.Nanosecond)
			}
			in.State = "next-authorization"
			_, err = f.svc.Authorize(t.Context(), in)
			assert.ErrorIs(t, err, domain.ErrUnauthorized)
			assert.Equal(t, 2, fetcher.calls)
			in.RedirectURI = "https://app.example/new"
			_, err = f.svc.Authorize(t.Context(), in)
			require.NoError(t, err)
			if tc.maxAge == 0 {
				assert.Empty(t, f.svc.meta.entries)
				assert.Equal(t, 3, fetcher.calls)
			}
		})
	}
}

func TestClientMetadataCacheHonorsBoundedLifetimesAndSize(t *testing.T) {
	now := time.Date(2026, 11, 28, 9, 0, 0, 0, time.UTC)
	fetcher := &metadataFetcherFake{body: metadataDoc(""), maxAge: 30 * 24 * time.Hour}
	svc := newOAuthFlow(t).svc
	svc.now = func() time.Time { return now }
	c := svc.WithClientMetadata(fetcher).meta
	_, err := c.get(t.Context(), testMetadataID)
	require.NoError(t, err)
	assert.Equal(t, now.Add(24*time.Hour), c.entries[testMetadataID].expires, "a long max-age is capped")

	c.entries = map[string]clientMetadata{}
	for i := range clientMetadataCacheEntries {
		c.entries[time.Duration(i).String()] = clientMetadata{expires: now.Add(time.Hour + time.Duration(i))}
	}
	_, err = c.get(t.Context(), testMetadataID)
	require.NoError(t, err)
	assert.Len(t, c.entries, clientMetadataCacheEntries, "a full cache drops the entry closest to expiry")
	_, kept := c.entries["0s"]
	assert.False(t, kept)
}

type metadataFetchFunc func(context.Context, string) ([]byte, time.Duration, error)

func (f metadataFetchFunc) FetchClientMetadata(ctx context.Context, id string) ([]byte, time.Duration, error) {
	return f(ctx, id)
}

func TestOverlappingClientMetadataReadsObserveCurrentRedirects(t *testing.T) {
	for _, tc := range []struct {
		name         string
		firstTTL     time.Duration
		nextTTL      time.Duration
		totalFetches int32
	}{
		{"expired first response then no store", time.Second, 0, 3},
		{"no store then cacheable response", 0, time.Minute, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				release := make(chan struct{})
				fetch := metadataFetchFunc(func(_ context.Context, id string) ([]byte, time.Duration, error) {
					if id != testMetadataID {
						return []byte(`{"client_id":"` + id + `","redirect_uris":["https://other.example/cb"]}`), time.Minute, nil
					}
					if calls.Add(1) == 1 {
						<-release
						return []byte(metadataDoc("")), tc.firstTTL, nil
					}
					return []byte(`{"client_id":"` + id + `","redirect_uris":["https://app.example/new"]}`), tc.nextTTL, nil
				})
				svc := newOAuthFlow(t).svc
				svc.now = time.Now
				cache := svc.WithClientMetadata(fetch).meta
				type result struct {
					doc clientMetadata
					err error
				}
				read := func(ctx context.Context, id string) <-chan result {
					ch := make(chan result, 1)
					go func() {
						doc, err := cache.get(ctx, id)
						ch <- result{doc, err}
					}()
					return ch
				}
				first := read(t.Context(), testMetadataID)
				synctest.Wait()
				next := read(t.Context(), testMetadataID)
				ctx, cancel := context.WithCancel(t.Context())
				waiter := read(ctx, testMetadataID)
				other := read(t.Context(), "https://other.example/metadata.json")
				synctest.Wait()
				cancel()
				synctest.Wait()
				canceled := len(waiter) == 1
				otherReady := len(other) == 1
				beforeRelease := calls.Load()
				time.Sleep(2 * time.Second)
				close(release)
				assert.NoError(t, (<-first).err)
				second := <-next
				assert.NoError(t, second.err)
				assert.Equal(t, []string{"https://app.example/new"}, second.doc.redirectURIs)
				assert.True(t, canceled, "a canceled waiter can return while the fetch is running")
				assert.ErrorIs(t, (<-waiter).err, context.Canceled)
				assert.True(t, otherReady, "different clients can fetch concurrently")
				assert.NoError(t, (<-other).err)
				assert.Equal(t, int32(1), beforeRelease)
				latest := <-read(t.Context(), testMetadataID)
				assert.NoError(t, latest.err)
				assert.Equal(t, []string{"https://app.example/new"}, latest.doc.redirectURIs)
				assert.Equal(t, tc.totalFetches, calls.Load())
				assert.Empty(t, cache.loading, "completed fetches retain no per-client state")
			})
		})
	}
}

// Claude's published client metadata lists jwt-bearer beside the grants kb
// serves. kb must accept it and serve only the code flow.
func TestParseClientMetadataAcceptsClaudesPublishedDocument(t *testing.T) {
	const id = "https://claude.ai/oauth/mcp-oauth-client-metadata"
	body := `{"client_id":"https://claude.ai/oauth/mcp-oauth-client-metadata","client_name":"Claude","client_uri":"https://claude.ai","redirect_uris":["https://claude.ai/api/mcp/auth_callback"],"grant_types":["authorization_code","refresh_token","urn:ietf:params:oauth:grant-type:jwt-bearer"],"response_types":["code"],"token_endpoint_auth_method":"none"}`
	got, err := parseClientMetadata([]byte(body), id)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://claude.ai/api/mcp/auth_callback"}, got.redirectURIs)
	assert.Equal(t, "Claude", got.name)
}
