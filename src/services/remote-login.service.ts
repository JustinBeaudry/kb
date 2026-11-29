import { randomBytes } from "node:crypto";
import { canonicalOrigin } from "../gateways/memory.gateway";
import { apiResource, base64url, challengeFor, newVerifier, sameSecret, smallJSON, tokenRequest, type Fetch, type OAuthRecord } from "../gateways/remote-oauth";

export type LoginError = { code: "invalid_input" | "unavailable" | "denied" | "timed_out" };
export type LoginResult = { ok: true; value: OAuthRecord } | { ok: false; error: LoginError };

/** The loopback listener that receives the browser redirect (RFC 8252 §7.3). */
export interface Callback {
  redirectURI: string;
  /** Resolves with the redirect's query, or null when the wait ran out. */
  next(timeoutMs: number): Promise<URLSearchParams | null>;
  close(): void;
}

export type LoginDependencies = {
  fetch: Fetch;
  listen: () => Callback;
  /** Shows the person the address to open. Never receives a secret. */
  show: (authorizeURL: string) => void;
  now: () => number;
};

/** How long the owner has to approve, matching kb's OAuthRequestTTL. */
const approvalWindow = 10 * 60 * 1000;
const fail = (code: LoginError["code"]): LoginResult => ({ ok: false, error: { code } });

/** A scope is project:<id> entries and capabilities; the server validates it. */
export function validScope(scope: string): boolean {
  return scope.length > 0 && scope.length <= 1024 && /^[A-Za-z0-9:_.-]+( [A-Za-z0-9:_.-]+)*$/.test(scope);
}

/** True when value is an absolute URL on origin under /oauth/, with no user info. */
function onOrigin(value: unknown, origin: string): boolean {
  if (typeof value !== "string") return false;
  try {
    const u = new URL(value);
    return u.origin === origin && !u.username && !u.password && u.pathname.startsWith("/oauth/") && !u.hash;
  } catch { return false; }
}

async function metadata(fetcher: Fetch, origin: string): Promise<{ authorize: string; token: string; register: string } | null> {
  try {
    const response = await fetcher(origin + "/.well-known/oauth-authorization-server", { redirect: "error", headers: { accept: "application/json" }, signal: AbortSignal.timeout(15_000) });
    if (!response.ok) return null;
    const m = (await smallJSON(response)) as Record<string, unknown>;
    // kb is its own authorization server: every endpoint must be on the
    // origin the person named, so a tampered document cannot send the
    // code or the verifier elsewhere.
    const endpoints = [m.authorization_endpoint, m.token_endpoint, m.registration_endpoint];
    if (m.issuer !== origin || endpoints.some((e) => !onOrigin(e, origin))) return null;
    if (!Array.isArray(m.code_challenge_methods_supported) || !m.code_challenge_methods_supported.includes("S256")) return null;
    return { authorize: m.authorization_endpoint as string, token: m.token_endpoint as string, register: m.registration_endpoint as string };
  } catch { return null; }
}

async function register(fetcher: Fetch, endpoint: string, redirectURI: string): Promise<string | null> {
  try {
    const response = await fetcher(endpoint, {
      method: "POST", redirect: "error", headers: { "content-type": "application/json", accept: "application/json" }, signal: AbortSignal.timeout(15_000),
      body: JSON.stringify({ client_name: "kb command line", redirect_uris: [redirectURI], grant_types: ["authorization_code", "refresh_token"], response_types: ["code"], token_endpoint_auth_method: "none" }),
    });
    if (response.status !== 201 && response.status !== 200) return null;
    const body = (await smallJSON(response)) as Record<string, unknown>;
    return typeof body.client_id === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(body.client_id) ? body.client_id : null;
  } catch { return null; }
}

/** Signs this command line in to kb with OAuth 2.1: dynamic registration, a
 * loopback redirect, PKCE, and a grant bound to kb's /v1 API. The owner
 * approves the grant on the host; nothing here can approve it. */
export async function login(endpoint: string, scope: string, deps: LoginDependencies): Promise<LoginResult> {
  const origin = canonicalOrigin(endpoint);
  if (!origin || !validScope(scope)) return fail("invalid_input");
  const m = await metadata(deps.fetch, origin);
  if (!m) return fail("unavailable");
  const callback = deps.listen();
  try {
    const client = await register(deps.fetch, m.register, callback.redirectURI);
    if (!client) return fail("unavailable");
    const verifier = newVerifier(), state = base64url(randomBytes(24));
    const url = new URL(m.authorize);
    url.search = new URLSearchParams({ response_type: "code", client_id: client, redirect_uri: callback.redirectURI, code_challenge: challengeFor(verifier), code_challenge_method: "S256", state, resource: apiResource(origin), scope }).toString();
    deps.show(url.toString());
    const deadline = deps.now() + approvalWindow;
    for (;;) {
      const left = deadline - deps.now();
      if (left <= 0) return fail("timed_out");
      const query = await callback.next(left);
      if (!query) return fail("timed_out");
      // A redirect that is not this request's (wrong state) is ignored, so a
      // page that guesses the port cannot end or hijack the sign-in.
      if (!sameSecret(query.get("state") ?? "", state)) continue;
      const iss = query.get("iss");
      if (iss !== null && iss !== origin) return fail("unavailable");
      if (query.get("error")) return fail(query.get("error") === "access_denied" ? "denied" : "unavailable");
      const code = query.get("code");
      if (!code || code.length > 256) return fail("unavailable");
      const tokens = await tokenRequest(deps.fetch, origin, { grant_type: "authorization_code", client_id: client, code, redirect_uri: callback.redirectURI, code_verifier: verifier, resource: apiResource(origin) });
      if (!tokens.ok) return fail("unavailable");
      return { ok: true, value: { v: 1, origin, client_id: client, access: tokens.value.access, refresh: tokens.value.refresh, expires_at: deps.now() + tokens.value.expiresIn * 1000 } };
    }
  } finally { callback.close(); }
}

/** Listens on 127.0.0.1 at a port the system picks, for one redirect path. */
export function loopbackCallback(): Callback {
  const waiting: ((q: URLSearchParams) => void)[] = [];
  const queued: URLSearchParams[] = [];
  const path = "/callback/" + base64url(randomBytes(12));
  const server = Bun.serve({
    hostname: "127.0.0.1", port: 0,
    fetch(request) {
      const url = new URL(request.url);
      if (request.method !== "GET" || url.pathname !== path) return new Response("Not found", { status: 404 });
      const resolve = waiting.shift();
      if (resolve) resolve(url.searchParams); else if (queued.length < 8) queued.push(url.searchParams);
      return new Response("<!doctype html><meta charset=utf-8><title>kb</title><p>You can close this tab and return to the terminal.</p>", { headers: { "content-type": "text/html; charset=utf-8", "cache-control": "no-store", "referrer-policy": "no-referrer" } });
    },
  });
  return {
    redirectURI: `http://127.0.0.1:${server.port}${path}`,
    next(timeoutMs) {
      const ready = queued.shift();
      if (ready) return Promise.resolve(ready);
      return new Promise((resolve) => {
        const timer = setTimeout(() => { const i = waiting.indexOf(done); if (i >= 0) waiting.splice(i, 1); resolve(null); }, timeoutMs);
        const done = (q: URLSearchParams) => { clearTimeout(timer); resolve(q); };
        waiting.push(done);
      });
    },
    close() { server.stop(true); },
  };
}
