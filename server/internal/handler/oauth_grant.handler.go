package handler

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/JustinBeaudry/kb/server/internal/domain"
	"github.com/JustinBeaudry/kb/server/internal/service"
)

// oauthRequestCookieGrace keeps the polling cookie a little past the
// request's expiry, so the page's next poll still reaches kb and learns of a
// last-second approval or of the expiry itself. Expired requests are kept for
// an hour, so the poll still finds them.
const oauthRequestCookieGrace = 2 * time.Minute

const (
	// OAuthAuthorizePath starts a grant request and shows the approval page.
	OAuthAuthorizePath = OAuthPathPrefix + "authorize"
	// OAuthRequestsPath is polled by the approval page.
	OAuthRequestsPath = OAuthPathPrefix + "requests/"
	// OAuthContinueSuffix, after a request's poll path, is where the approval
	// page sends the browser: a top-level navigation that answers with the
	// outcome, or with the approval page again, reloading itself, until then.
	// The page runs no script, so this is the one place its outcome is
	// released.
	OAuthContinueSuffix = "/continue"
	// oauthContinueRefresh is the seconds before the approval page loads the
	// continue address, and loads it again while the request is pending.
	oauthContinueRefresh = "3"
	// oauthUnavailableRetry is the seconds a continue address that kb could not
	// answer waits before trying again.
	oauthUnavailableRetry = 5
	oauthStaticPath       = OAuthPathPrefix + "static/"
	// OAuthRequestCookie binds a request to the browser that started it.
	OAuthRequestCookie = "__Secure-kb_oauth_request"
	// OAuthResumeCookiePrefix names the cookie, one per request and sent only
	// to the authorize path, that lets the browser that started a request load
	// the same authorization address again and get that request back. It holds
	// the same secret as the request's poll cookie.
	OAuthResumeCookiePrefix = "__Secure-kb_oauth_resume_"

	oauthPageCSP = "default-src 'none'; style-src 'self'; img-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
)

// OAuthGrants starts grant requests and answers the approval page's checks.
type OAuthGrants interface {
	Issuer() string
	Authorize(context.Context, service.OAuthAuthorizeInput) (service.OAuthAuthorization, error)
	Poll(ctx context.Context, id, cookie string) (service.OAuthPoll, error)
}

// No page loads approve.js any more: the approval page runs no script, so its
// continue address is the one place the outcome is released. The file, and
// the JSON poll it reads, stay served for compatibility.
//
//go:embed oauthpage/approve.js oauthpage/approve.css
var oauthStatic embed.FS

var oauthPages = template.Must(template.New("approve").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Approve access to kb</title><meta http-equiv="refresh" content="{{.Refresh}};url={{.Continue}}"><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main id="kb-request" data-request="{{.ID}}">
<h1>An app is asking for access to kb</h1>
<p>It will send you back to</p>
<p class="host">{{.Host}}</p>
{{if .Publisher}}<p>It is published by</p>
<p class="host">{{.Publisher}}</p>
<p>kb read its description from that site. It calls itself <strong>{{if .Name}}{{.Name}}{{else}}(no name){{end}}</strong>.</p>
{{else}}<p>It calls itself <strong>{{if .Name}}{{.Name}}{{else}}(no name){{end}}</strong> <span class="unverified">(not verified)</span>.</p>{{end}}
<p>It asks for projects: <strong>{{if .Projects}}{{.Projects}}{{else}}none named, you choose{{end}}</strong>,
and capabilities: <strong>{{if .Capabilities}}{{.Capabilities}}{{else}}none named, you choose{{end}}</strong>.</p>
<p>Its access would work only {{if .API}}with kb's HTTP API, as the kb command line uses it, and not with MCP{{else}}with kb's MCP tools, and not with kb's HTTP API{{end}}.</p>
<p>Approval code</p>
<p class="code">{{.Code}}</p>
<p>Nothing is granted from this page. If you started this and the host above is the app you expect, approve it on the kb host:</p>
<pre>kb-admin oauth-approve --code {{.Code}}{{.ApproveArgs}}</pre>{{if .NeedsProject}}
<p>Replace PROJECT with the projects to grant, separated by commas.</p>{{end}}
<p>or refuse it with <code>kb-admin oauth-deny --code {{.Code}}</code>. If you did not start this, close this page. The request expires in 10 minutes.</p>
<p role="status">Waiting for your decision. This page checks again every few seconds and returns you to the app once you decide.</p>
<p><a href="{{.Continue}}">I've approved it, continue</a></p>
</main></body></html>
{{define "invalid"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Invalid request</title><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main><h1>This sign-in link isn't valid</h1>
<p>kb doesn't recognize the app or the address it asked to return to, so nothing was sent back to it. Start again from your app.</p></main></body></html>
{{end}}
{{define "opened"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign-in already open</title><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main><h1>This sign-in is already open in another browser</h1>
<p>kb shows a sign-in's approval code, and sends the answer back to the app, only in the browser that opened this address first. Go back to that browser to finish.</p>
<p>If you can't get back to it, start again from your app. Nothing was granted from this page.</p></main></body></html>
{{end}}
{{define "retry"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Checking again shortly</title><meta http-equiv="refresh" content="{{.}}"><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main><h1>kb is busy for a moment</h1>
<p role="status">This page checks again in {{.}} seconds and returns you to the app once you decide. Keep it open.</p></main></body></html>
{{end}}
{{define "gone"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Request no longer active</title><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main><h1>This request is no longer active</h1>
<p>It finished, expired, or belongs to another browser. If another window of this browser already returned to the app, you can close this one; otherwise start again from your app.</p></main></body></html>
{{end}}
{{define "finished"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Sign-in finished</title><link rel="stylesheet" href="/oauth/static/approve.css"></head>
<body><main><h1>This sign-in has finished</h1>
<p>kb already sent this browser back to the app with the answer. You can close this page. To sign in again, start again from your app.</p></main></body></html>
{{end}}`))

type approvalPage struct {
	ID, Host, Publisher, Name, Projects, Capabilities, Code string
	ApproveArgs                                             string // the rest of the suggested approve command, after the code
	NeedsProject                                            bool   // the suggested command holds a PROJECT placeholder
	Continue, Refresh                                       string // where, and after how many seconds, the page checks again
	API                                                     bool   // the grant's tokens reach /v1/, not /mcp
}

// newApprovalPage describes a pending request for the approval page, which
// the authorize address and the continue address both show.
func newApprovalPage(req domain.OAuthRequest) approvalPage {
	host := ""
	if u, err := url.Parse(req.RedirectURI); err == nil {
		host = u.Host
	}
	publisher := ""
	if domain.IsClientMetadataID(req.ClientID) {
		if u, err := url.Parse(req.ClientID); err == nil {
			publisher = u.Host
		}
	}
	args, needsProject := approveArguments(req.Requested)
	return approvalPage{
		ApproveArgs: args, NeedsProject: needsProject,
		ID: req.ID, Host: host, Publisher: publisher, Name: req.ClientName, Code: displayCode(req.ApprovalCode),
		Continue: OAuthRequestsPath + url.PathEscape(req.ID) + OAuthContinueSuffix, Refresh: oauthContinueRefresh,
		Projects: strings.Join(req.Requested.Projects, ", "), Capabilities: strings.Join(req.Requested.Capabilities, ", "),
		API: req.Resource == domain.OAuthResourceAPI,
	}
}

// approveArguments suggests the kb-admin oauth-approve arguments that grant
// what the request asked for: no --project when it names one project, since
// kb-admin then grants that one, the named projects when it names several,
// and a PROJECT placeholder when it names none. It reports whether the
// placeholder is there. Every value it copies has passed ParseOAuthScope, and
// it checks again that each is plain, so the line is safe to paste into a
// shell; anything else falls back to the placeholder or to retrieval:read.
func approveArguments(requested domain.OAuthScope) (string, bool) {
	var b strings.Builder
	needsProject := false
	switch projects := requested.Projects; {
	case len(projects) == 1 && shellPlain(projects[0]):
	case len(projects) > 1 && allFunc(projects, shellPlain):
		b.WriteString(" --project " + strings.Join(projects, ","))
	default:
		b.WriteString(" --project PROJECT")
		needsProject = true
	}
	capabilities := "retrieval:read"
	if caps := requested.Capabilities; len(caps) > 0 && allFunc(caps, func(c string) bool { return slices.Contains(domain.OAuthGrantCapabilities, c) }) {
		capabilities = strings.Join(caps, ",")
	}
	b.WriteString(" --capabilities " + capabilities + " --ttl 720h")
	return b.String(), needsProject
}

// shellPlain reports whether s is a project name a shell reads as one word.
func shellPlain(s string) bool {
	if s == "" || len(s) > 128 || s[0] == '-' {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}
	return true
}

func allFunc(values []string, ok func(string) bool) bool {
	for _, v := range values {
		if !ok(v) {
			return false
		}
	}
	return true
}

// serveGrants answers the grant endpoints and reports whether the path was
// one of them.
func (h *oauthHandler) serveGrants(w http.ResponseWriter, r *http.Request, grants OAuthGrants, started time.Time) bool {
	switch {
	case r.URL.Path == OAuthAuthorizePath:
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeOAuthError(w, r, h.logger, started, h.now, http.StatusMethodNotAllowed, "invalid_request", "Use GET.")
			return true
		}
		h.authorize(w, r, grants, started)
	case strings.HasPrefix(r.URL.Path, OAuthRequestsPath):
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			writeOAuthError(w, r, h.logger, started, h.now, http.StatusMethodNotAllowed, "invalid_request", "Use GET.")
			return true
		}
		rest := strings.TrimPrefix(r.URL.Path, OAuthRequestsPath)
		if id, ok := strings.CutSuffix(rest, OAuthContinueSuffix); ok {
			h.continueRequest(w, r, grants, id, started)
			return true
		}
		h.poll(w, r, grants, rest, started)
	case r.URL.Path == oauthStaticPath+"approve.js" || r.URL.Path == oauthStaticPath+"approve.css":
		h.static(w, r, strings.TrimPrefix(r.URL.Path, oauthStaticPath), started)
	default:
		return false
	}
	return true
}

func (h *oauthHandler) authorize(w http.ResponseWriter, r *http.Request, grants OAuthGrants, started time.Time) {
	q := r.URL.Query()
	in := service.OAuthAuthorizeInput{
		ClientID: q.Get("client_id"), RedirectURI: q.Get("redirect_uri"), ResponseType: q.Get("response_type"),
		CodeChallenge: q.Get("code_challenge"), CodeChallengeMethod: q.Get("code_challenge_method"),
		State: q.Get("state"), Resource: q.Get("resource"), Scope: q.Get("scope"),
	}
	for _, c := range r.Cookies() {
		if strings.HasPrefix(c.Name, OAuthResumeCookiePrefix) && c.Value != "" && len(in.Resume) < service.MaxOAuthResumeCookies {
			in.Resume = append(in.Resume, c.Value)
		}
	}
	setPageHeaders(w.Header())
	a, err := grants.Authorize(r.Context(), in)
	var redirect *service.OAuthRedirectError
	switch {
	case err == nil:
	case errors.Is(err, service.ErrOAuthRequestOpen):
		h.page(w, r, http.StatusConflict, "opened", nil, started)
		return
	case errors.As(err, &redirect):
		params := url.Values{"error": {redirect.Code}, "error_description": {redirect.Description}, "iss": {grants.Issuer()}}
		if domain.ValidOAuthState(in.State) {
			params.Set("state", in.State)
		}
		target, ok := appendQuery(redirect.RedirectURI, params)
		if !ok || redirect.RedirectURI == "" {
			h.page(w, r, http.StatusBadRequest, "invalid", nil, started)
			return
		}
		http.Redirect(w, r, target, http.StatusFound)
		h.log(r, http.StatusFound, started)
		return
	case errors.Is(err, domain.ErrUnauthorized), errors.Is(err, domain.ErrInvalidInput):
		h.page(w, r, http.StatusBadRequest, "invalid", nil, started)
		return
	default:
		w.Header().Set("Retry-After", "30")
		writeOAuthError(w, r, h.logger, started, h.now, http.StatusServiceUnavailable, "temporarily_unavailable", "Authorization is unavailable. Retry later.")
		return
	}
	req := a.Request
	switch {
	case a.Redirect != "":
		// The browser that opened this request loaded it again after the
		// owner decided, or after it expired: send it on, as the poll would.
		http.Redirect(w, r, a.Redirect, http.StatusFound)
		h.log(r, http.StatusFound, started)
		return
	case a.Finished:
		h.page(w, r, http.StatusOK, "finished", nil, started)
		return
	}
	// Both cookies last until the request's own expiry plus the grace, however
	// often the page is reloaded.
	maxAge := max(1, int(req.ExpiresAt.Add(oauthRequestCookieGrace).Sub(h.now()).Seconds()))
	http.SetCookie(w, &http.Cookie{Name: OAuthRequestCookie, Value: a.Cookie, Path: OAuthRequestsPath + req.ID, MaxAge: maxAge, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.SetCookie(w, &http.Cookie{Name: OAuthResumeCookiePrefix + req.ID, Value: a.Cookie, Path: OAuthAuthorizePath, MaxAge: maxAge, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	h.page(w, r, http.StatusOK, "approve", newApprovalPage(req), started)
}

// displayCode splits an approval code in two halves for reading.
func displayCode(code string) string {
	if len(code) == domain.OAuthApprovalCodeLength {
		return code[:4] + "-" + code[4:]
	}
	return code
}

func (h *oauthHandler) page(w http.ResponseWriter, r *http.Request, status int, name string, data any, started time.Time) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = oauthPages.ExecuteTemplate(w, name, data)
	h.log(r, status, started)
}

// requestCookie returns the request's poll cookie, or "" when the request ID
// is malformed or the browser sent none.
func requestCookie(r *http.Request, id string) string {
	cookie, _ := r.Cookie(OAuthRequestCookie)
	if cookie == nil || id == "" || len(id) > 64 || strings.Contains(id, "/") {
		return ""
	}
	return cookie.Value
}

// continueRequest answers the approval page's navigation, bound to the same
// cookie as the poll: a 303 to the outcome once the owner decides or the
// request expires, the approval page again, reloading this address, while it
// is pending, and a page saying the request is gone otherwise.
func (h *oauthHandler) continueRequest(w http.ResponseWriter, r *http.Request, grants OAuthGrants, id string, started time.Time) {
	setPageHeaders(w.Header())
	value := requestCookie(r, id)
	if value == "" {
		h.page(w, r, http.StatusNotFound, "gone", nil, started)
		return
	}
	poll, err := grants.Poll(r.Context(), id, value)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrForbidden):
		h.page(w, r, http.StatusNotFound, "gone", nil, started)
		return
	default:
		writeOAuthRetryPage(w, r, h.logger, started, h.now, http.StatusServiceUnavailable, oauthUnavailableRetry)
		return
	}
	if !poll.Pending {
		http.Redirect(w, r, poll.Redirect, http.StatusSeeOther)
		h.log(r, http.StatusSeeOther, started)
		return
	}
	h.page(w, r, http.StatusOK, "approve", newApprovalPage(poll.Request), started)
}

// isOAuthContinue reports whether r is a GET of a request's continue address,
// a page the browser shows, where an early refusal must keep it checking.
func isOAuthContinue(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, OAuthRequestsPath) && strings.HasSuffix(r.URL.Path, OAuthContinueSuffix)
}

// writeOAuthRetryPage answers a continue address kb cannot serve right now
// with a page that loads it again after the Retry-After seconds, so a waiting
// browser keeps checking instead of stopping at an error.
func writeOAuthRetryPage(w http.ResponseWriter, r *http.Request, logger *slog.Logger, started time.Time, now func() time.Time, status, seconds int) {
	setPageHeaders(w.Header())
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = oauthPages.ExecuteTemplate(w, "retry", strconv.Itoa(seconds))
	logOAuth(r, logger, status, started, now)
}

func (h *oauthHandler) poll(w http.ResponseWriter, r *http.Request, grants OAuthGrants, id string, started time.Time) {
	value := requestCookie(r, id)
	if value == "" {
		writeOAuthError(w, r, h.logger, started, h.now, http.StatusNotFound, "not_found", "No such request.")
		return
	}
	poll, err := grants.Poll(r.Context(), id, value)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrForbidden):
		writeOAuthError(w, r, h.logger, started, h.now, http.StatusNotFound, "not_found", "No such request.")
		return
	default:
		w.Header().Set("Retry-After", "5")
		writeOAuthError(w, r, h.logger, started, h.now, http.StatusServiceUnavailable, "temporarily_unavailable", "Retry later.")
		return
	}
	body := map[string]string{"status": "pending"}
	if !poll.Pending {
		body = map[string]string{"status": "done", "redirect": poll.Redirect}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(body)
	h.log(r, http.StatusOK, started)
}

func (h *oauthHandler) static(w http.ResponseWriter, r *http.Request, name string, started time.Time) {
	body, err := oauthStatic.ReadFile("oauthpage/" + name)
	if err != nil {
		writeOAuthError(w, r, h.logger, started, h.now, http.StatusNotFound, "not_found", "No such file.")
		return
	}
	kind := "text/css; charset=utf-8"
	if strings.HasSuffix(name, ".js") {
		kind = "text/javascript; charset=utf-8"
	}
	w.Header().Set("Content-Type", kind)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	h.log(r, http.StatusOK, started)
}

// setPageHeaders locks the approval page down: no framing, no inline script,
// no referrer, and nothing but kb itself to load or fetch from.
func setPageHeaders(h http.Header) {
	h.Set("Content-Security-Policy", oauthPageCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Del("Access-Control-Allow-Origin")
}

// appendQuery adds params to a registered redirect URI, keeping its own query.
func appendQuery(base string, params url.Values) (string, bool) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	q := u.Query()
	for k, v := range params {
		q[k] = v
	}
	u.RawQuery = q.Encode()
	return u.String(), true
}
