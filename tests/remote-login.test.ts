import { expect, test } from "bun:test";
import { runCommand } from "citty";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "./fixtures/tmp";
import { join } from "node:path";
import { createRemoteCommand } from "../src/commands/remote";
import { RemoteCredentials } from "../src/gateways/remote-credentials";
import { challengeFor, smallJSON, type OAuthRecord } from "../src/gateways/remote-oauth";
import { login, loopbackCallback, type Callback, type LoginDependencies } from "../src/services/remote-login.service";
import { profileAccount } from "../src/services/remote.service";

const origin = "https://kb.example";
const access = "a".repeat(64), refresh = "b".repeat(64), access2 = "c".repeat(64), refresh2 = "d".repeat(64);
const meta = { issuer: origin, authorization_endpoint: origin + "/oauth/authorize", token_endpoint: origin + "/oauth/token", registration_endpoint: origin + "/oauth/register", code_challenge_methods_supported: ["S256"] };

type Call = { url: string; method: string; body: string };
/** A scripted kb authorization server. */
function server(options: { meta?: Record<string, unknown>; token?: (form: URLSearchParams) => Response } = {}) {
  const calls: Call[] = [];
  const fetcher = async (url: string, init?: RequestInit) => {
    const body = typeof init?.body === "string" ? init.body : "";
    calls.push({ url, method: init?.method ?? "GET", body });
    if (url === origin + "/.well-known/oauth-authorization-server") return Response.json(options.meta ?? meta);
    if (url === origin + "/oauth/register") return Response.json({ client_id: "oc_cli" }, { status: 201 });
    if (url === origin + "/oauth/token") return options.token ? options.token(new URLSearchParams(body)) : Response.json({ access_token: access, refresh_token: refresh, expires_in: 3600, token_type: "Bearer" });
    return new Response("no", { status: 404 });
  };
  return { calls, fetcher };
}
/** A callback that answers with whatever redirects the test feeds it. */
function scripted(redirects: ((authorize: URL) => Record<string, string>)[]) {
  let authorize: URL | undefined;
  let closed = false;
  const callback: Callback = {
    redirectURI: "http://127.0.0.1:4567/callback/x",
    async next() {
      const r = redirects.shift();
      return r && authorize ? new URLSearchParams(r(authorize)) : null;
    },
    close() { closed = true; },
  };
  return { callback, show: (u: string) => { authorize = new URL(u); }, closed: () => closed, authorize: () => authorize! };
}
const deps = (fetcher: LoginDependencies["fetch"], s: ReturnType<typeof scripted>, now = () => 1_000): LoginDependencies => ({ fetch: fetcher, listen: () => s.callback, show: s.show, now });

test("login registers, sends PKCE and the /v1 resource, and keeps the grant", async () => {
  const kb = server();
  const s = scripted([(a) => ({ code: "the-code", state: a.searchParams.get("state")!, iss: origin })]);
  const result = await login(origin, "project:demo retrieval:read", deps(kb.fetcher, s));
  expect(result).toEqual({ ok: true, value: { v: 1, origin, client_id: "oc_cli", access, refresh, expires_at: 1_000 + 3_600_000 } });
  expect(s.closed()).toBe(true);
  const a = s.authorize().searchParams;
  expect(a.get("resource")).toBe(origin + "/v1");
  expect(a.get("code_challenge_method")).toBe("S256");
  expect(a.get("scope")).toBe("project:demo retrieval:read");
  expect(a.get("redirect_uri")).toBe("http://127.0.0.1:4567/callback/x");
  const registration = JSON.parse(kb.calls.find((c) => c.url.endsWith("/oauth/register"))!.body);
  expect(registration.redirect_uris).toEqual(["http://127.0.0.1:4567/callback/x"]);
  expect(registration.token_endpoint_auth_method).toBe("none");
  const form = new URLSearchParams(kb.calls.find((c) => c.url.endsWith("/oauth/token"))!.body);
  expect(form.get("grant_type")).toBe("authorization_code");
  expect(form.get("code")).toBe("the-code");
  expect(form.get("resource")).toBe(origin + "/v1");
  expect(challengeFor(form.get("code_verifier")!)).toBe(a.get("code_challenge")!);
  expect(form.get("code_verifier")!.length).toBeGreaterThanOrEqual(43);
});

test("a redirect with another state is ignored", async () => {
  const kb = server();
  const s = scripted([() => ({ code: "forged", state: "guess" }), (a) => ({ code: "real", state: a.searchParams.get("state")! })]);
  expect((await login(origin, "project:demo retrieval:read", deps(kb.fetcher, s))).ok).toBe(true);
  expect(new URLSearchParams(kb.calls.filter((c) => c.url.endsWith("/oauth/token"))[0]!.body).get("code")).toBe("real");
});

test("login refuses what it cannot trust", async () => {
  const cases: [string, Parameters<typeof server>[0], ((a: URL) => Record<string, string>)[], string][] = [
    ["token endpoint elsewhere", { meta: { ...meta, token_endpoint: "https://evil.example/oauth/token" } }, [], "unavailable"],
    ["other issuer", { meta: { ...meta, issuer: "https://evil.example" } }, [], "unavailable"],
    ["no S256", { meta: { ...meta, code_challenge_methods_supported: ["plain"] } }, [], "unavailable"],
    ["other iss", {}, [(a) => ({ code: "c", state: a.searchParams.get("state")!, iss: "https://evil.example" })], "unavailable"],
    ["denied", {}, [(a) => ({ error: "access_denied", state: a.searchParams.get("state")! })], "denied"],
    ["no answer", {}, [], "timed_out"],
    ["short token", { token: () => Response.json({ access_token: "abc", refresh_token: refresh, expires_in: 3600 }) }, [(a) => ({ code: "c", state: a.searchParams.get("state")! })], "unavailable"],
  ];
  for (const [name, options, redirects, code] of cases) {
    const kb = server(options);
    const s = scripted(redirects);
    const result = await login(origin, "project:demo retrieval:read", deps(kb.fetcher, s));
    expect(result, name).toEqual({ ok: false, error: { code: code as "unavailable" } });
    if (name === "token endpoint elsewhere") expect(kb.calls.every((c) => new URL(c.url).origin === origin)).toBe(true);
  }
  expect(await login("http://kb.example", "project:demo", deps(server().fetcher, scripted([])))).toEqual({ ok: false, error: { code: "invalid_input" } });
  expect(await login(origin, "project:demo\nx", deps(server().fetcher, scripted([])))).toEqual({ ok: false, error: { code: "invalid_input" } });
});

function nativeStore() {
  const entries = new Map<string, string>();
  const key = (o: { service: string; name: string }) => JSON.stringify([o.service, o.name]);
  return {
    entries,
    async get(o: { service: string; name: string }) { return entries.get(key(o)) ?? null; },
    async set(o: { service: string; name: string; value: string }) { entries.set(key(o), o.value); },
    async delete(o: { service: string; name: string }) { return entries.delete(key(o)); },
  };
}
const account = profileAccount("p", origin)!;
const record = (expires_at: number): OAuthRecord => ({ v: 1, origin, client_id: "oc_cli", access, refresh, expires_at });

test("credentials hand out the grant's access token and refresh it once near expiry", async () => {
  const dir = await mkdtemp(join(tmpdir(), "kb-oauth-"));
  try {
    let now = 0, refreshes = 0;
    const kb = server({ token: (form) => {
      refreshes++;
      expect(form.get("grant_type")).toBe("refresh_token");
      expect(form.get("refresh_token")).toBe(refresh);
      expect(form.get("resource")).toBe(origin + "/v1");
      return Response.json({ access_token: access2, refresh_token: refresh2, expires_in: 3600 });
    } });
    const store = nativeStore();
    const credentials = new RemoteCredentials(store, { fetch: kb.fetcher, now: () => now, lockDir: dir });
    expect((await credentials.set(account, "e".repeat(64))).ok).toBe(true);
    expect((await credentials.setGrant(account, record(3_600_000))).ok).toBe(true);
    expect(await credentials.get(account)).toEqual({ ok: true, value: access });
    expect(refreshes).toBe(0);

    now = 3_600_000 - 60_000;
    const [one, two] = await Promise.all([credentials.get(account), credentials.get(account)]);
    expect(one).toEqual({ ok: true, value: access2 });
    expect(two).toEqual({ ok: true, value: access2 });
    expect(refreshes).toBe(1);
    expect(JSON.parse([...store.entries.values()].find((v) => v.startsWith("{"))!).refresh).toBe(refresh2);
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test("a refused refresh forgets the grant; an outage keeps a live token", async () => {
  const dir = await mkdtemp(join(tmpdir(), "kb-oauth-"));
  try {
    const store = nativeStore();
    const down = server({ token: () => new Response("down", { status: 503 }) });
    const credentials = new RemoteCredentials(store, { fetch: down.fetcher, now: () => 3_590_000, lockDir: dir });
    await credentials.setGrant(account, record(3_600_000));
    expect(await credentials.get(account)).toEqual({ ok: true, value: access });

    const refused = server({ token: () => Response.json({ error: "invalid_grant" }, { status: 400 }) });
    const ended = new RemoteCredentials(store, { fetch: refused.fetcher, now: () => 3_590_000, lockDir: dir });
    expect(await ended.get(account)).toEqual({ ok: false, error: { code: "credential_unavailable" } });
    expect(store.entries.size).toBe(0);
  } finally { await rm(dir, { recursive: true, force: true }); }
});

test("a static bearer replaces a grant and a grant replaces a static bearer", async () => {
  const store = nativeStore();
  const credentials = new RemoteCredentials(store, { now: () => 0 });
  await credentials.setGrant(account, record(3_600_000));
  await credentials.set(account, "e".repeat(64));
  expect(await credentials.get(account)).toEqual({ ok: true, value: "e".repeat(64) });
  await credentials.setGrant(account, record(3_600_000));
  expect(store.entries.size).toBe(1);
  expect(await credentials.get(account)).toEqual({ ok: true, value: access });
  expect((await credentials.setGrant(account, { ...record(1), access: "short" })).ok).toBe(false);
});

test("the loopback callback answers only its own path", async () => {
  const cb = loopbackCallback();
  try {
    expect(cb.redirectURI).toMatch(/^http:\/\/127\.0\.0\.1:\d+\/callback\/[A-Za-z0-9_-]+$/);
    const port = new URL(cb.redirectURI).port;
    expect((await fetch(`http://127.0.0.1:${port}/callback/other?code=x`)).status).toBe(404);
    const waiting = cb.next(5_000);
    const page = await fetch(cb.redirectURI + "?code=abc&state=s");
    expect(page.status).toBe(200);
    expect((await waiting)?.get("code")).toBe("abc");
    expect(await cb.next(10)).toBeNull();
  } finally { cb.close(); }
});

test("kb remote login saves the grant for the profile and origin", async () => {
  const saved: [string, OAuthRecord][] = [];
  let asked: [string, string] | undefined;
  const command = createRemoteCommand({
    credentials: { get: async () => ({ ok: false, error: { code: "credential_unavailable" } }), set: async () => ({ ok: true, value: undefined }) },
    gateway: () => { throw Error("no gateway"); },
    readCredential: async () => "",
    login: async (endpoint, scope) => { asked = [endpoint, scope]; return { ok: true, value: record(5) }; },
    saveGrant: async (a, r) => { saved.push([a, r]); return { ok: true }; },
  });
  const originalOut = process.stdout.write, originalErr = process.stderr.write, previous = process.exitCode;
  let out = "", err = "";
  process.stdout.write = ((c: string) => { out += c; return true; }) as typeof process.stdout.write;
  process.stderr.write = ((c: string) => { err += c; return true; }) as typeof process.stderr.write;
  try {
    process.exitCode = 0;
    await runCommand(command, { rawArgs: ["login", "--profile", "p", "--endpoint", origin, "--scope", "project:demo retrieval:read"] });
    expect(out).toBe('{"ok":true}\n');
    expect(asked).toEqual([origin, "project:demo retrieval:read"]);
    expect(saved).toEqual([[account, record(5)]]);

    out = ""; err = ""; process.exitCode = 0;
    await runCommand(command, { rawArgs: ["login", "--profile", "p", "--endpoint", origin] });
    expect(process.exitCode).toBe(1);
    expect(JSON.parse(err).error.detail).toContain("--scope is required");

    out = ""; err = ""; process.exitCode = 0;
    await runCommand(command, { rawArgs: ["status", "--profile", "p", "--endpoint", origin, "--scope", "x"] });
    expect(JSON.parse(err).error.detail).toBe("--scope is only for login.");
  } finally { process.stdout.write = originalOut; process.stderr.write = originalErr; process.exitCode = previous ?? 0; }
});

test("an OAuth response body stops being read once it passes the limit", async () => {
  let pulls = 0;
  const endless = new ReadableStream<Uint8Array>({
    pull(controller) { pulls++; controller.enqueue(new Uint8Array(4096).fill(0x20)); },
  });
  await expect(smallJSON(new Response(endless), 16384)).rejects.toThrow("response too large");
  expect(pulls).toBeLessThan(10);
  await expect(smallJSON(new Response("x".repeat(10), { headers: { "content-length": "999999" } }), 16384)).rejects.toThrow("response too large");
  expect(await smallJSON(new Response(JSON.stringify({ ok: 1 })))).toEqual({ ok: 1 });
});
