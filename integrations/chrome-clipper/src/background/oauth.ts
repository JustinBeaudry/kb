import { canonicalOrigin, KBClient, KBError } from "@beaudry/kb-client";
import { encodeBase64 } from "../shared/bytes";
import { ClipperError, errorCode } from "../shared/errors";
import type { AuthState, AuthStorage, Grant, PendingLogin } from "./storage";

export type ConnectionView = {
  phase: AuthState["phase"];
  origin?: string;
  projects?: string[];
  code?: string;
};

type TokenResult = { access: string; refresh: string; expiresIn: number };
type AuthDependencies = {
  storage: AuthStorage;
  fetch: typeof fetch;
  permission: (origin: string) => Promise<boolean>;
  redirect: () => string;
  launch: (url: string) => Promise<string | undefined>;
  now: () => number;
};

const capabilities = ["policy:read", "status:read", "artifacts:write"];
const clientIdPattern = /^[A-Za-z0-9_-]{1,128}$/;
const bearerPattern = /^[a-f0-9]{64}$/;
const responseLimit = 16 * 1024;
const oauthTimeout = 15_000;
const pkceTTL = 15 * 60_000;
const refreshWindow = 120_000;
const registrationTTL = 24 * 60 * 60_000;

function base64url(bytes: Uint8Array): string {
  return encodeBase64(bytes).replaceAll("+", "-").replaceAll("/", "_").replace(/=+$/, "");
}

function randomToken(): string {
  return base64url(crypto.getRandomValues(new Uint8Array(32)));
}

function objectRecord(value: unknown): Record<string, unknown> {
  if (value === null || typeof value !== "object" || Array.isArray(value)) throw new ClipperError("unavailable");
  // SAFETY: The non-array object check permits indexed access to unknown values.
  return value as Record<string, unknown>;
}

async function readOAuthBody(response: Response): Promise<Record<string, unknown>> {
  const reader = response.body?.getReader();
  if (!reader) throw new ClipperError("unavailable");
  const decoder = new TextDecoder("utf-8", { fatal: true });
  let body = "";
  let bytes = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      bytes += part.value.byteLength;
      if (bytes > responseLimit) throw new ClipperError("unavailable");
      body += decoder.decode(part.value, { stream: true });
    }
    return objectRecord(JSON.parse(body + decoder.decode()));
  } finally {
    await reader.cancel().catch(() => {});
  }
}

export function hostPermission(origin: string): string {
  return `${origin}/*`;
}

export function canUseLocalBearer(origin: string): boolean {
  const hostname = new URL(origin).hostname;
  return hostname === "127.0.0.1" || hostname === "[::1]";
}

export class CollectorAuth {
  private activeGeneration?: string;
  private fallbackLock: Promise<unknown> = Promise.resolve();

  constructor(private readonly deps: AuthDependencies) {}

  private exclusive<T>(work: () => Promise<T>): Promise<T> {
    if (typeof navigator !== "undefined" && navigator.locks) {
      // lib.dom types this as Promise<Promise<T>>; then() flattens the type the runtime already flattens.
      return navigator.locks.request("kb-clipper-oauth-refresh", work).then((result) => result);
    }
    const next = this.fallbackLock.then(work, work);
    this.fallbackLock = next.catch(() => {});
    return next;
  }

  async view(): Promise<ConnectionView> {
    return this.exclusive(async () => {
      const current = await this.deps.storage.state();
      if (current.phase === "disconnected") return { phase: current.phase };
      if (current.phase === "connected") return { phase: current.phase, origin: current.origin, projects: current.projects };
      if (current.phase === "connecting" && this.activeGeneration !== current.generation) {
        await this.deps.storage.setPending();
        const state: AuthState = { ...current, phase: "reauth_required", code: "reauth_required" };
        await this.deps.storage.setState(state);
        return { phase: state.phase, origin: state.origin, code: state.code };
      }
      return { phase: current.phase, origin: current.origin, code: current.code };
    });
  }

  async connect(rawOrigin: string, bearer?: string): Promise<ConnectionView> {
    const origin = canonicalOrigin(rawOrigin);
    if (!origin) throw new ClipperError("invalid_origin");
    if (bearer !== undefined && (!canUseLocalBearer(origin) || !bearerPattern.test(bearer))) {
      throw new ClipperError("invalid_bearer");
    }
    await this.requirePermission(origin);
    const generation = crypto.randomUUID();
    await this.exclusive(async () => {
      this.activeGeneration = generation;
      await this.deps.storage.setPending();
      await this.deps.storage.setState({ phase: "connecting", generation, origin });
    });
    try {
      const token = bearer === undefined ? await this.signIn(origin, generation) : undefined;
      const access = bearer ?? token?.access;
      if (!access) throw new ClipperError("reauth_required");
      const projects = await this.projects(origin, access);
      await this.exclusive(async () => {
        await this.assertCurrent(generation);
        await this.deps.storage.setState({
          phase: "connected", origin, generation, access, projects,
          oauth: token ? { clientId: token.clientId, refresh: token.refresh, expiresAt: token.expiresAt } : undefined,
        });
        await this.deps.storage.setPending();
      });
      return { phase: "connected", origin, projects };
    } catch (error) {
      const code = errorCode(error);
      await this.exclusive(async () => {
        if ((await this.deps.storage.state()).generation !== generation) return;
        await this.deps.storage.setPending();
        await this.deps.storage.setState({ phase: "reauth_required", origin, generation, code });
      });
      throw new ClipperError(code);
    } finally {
      if (this.activeGeneration === generation) this.activeGeneration = undefined;
    }
  }

  async disconnect(): Promise<ConnectionView> {
    return this.exclusive(async () => {
      this.activeGeneration = undefined;
      await this.deps.storage.setPending();
      await this.deps.storage.setState({ phase: "disconnected", generation: crypto.randomUUID() });
      return { phase: "disconnected" };
    });
  }

  async credential(): Promise<Grant> {
    return this.exclusive(async () => {
      const state = await this.deps.storage.state();
      if (state.phase !== "connected") throw new ClipperError("reauth_required");
      await this.requirePermission(state.origin);
      if (!state.oauth || state.oauth.expiresAt - this.deps.now() > refreshWindow) return state;
      let token: TokenResult;
      try {
        token = await this.tokenRequest(state.origin, {
          grant_type: "refresh_token", client_id: state.oauth.clientId, refresh_token: state.oauth.refresh,
          resource: state.origin + "/v1",
        });
      } catch (error) {
        if (errorCode(error) === "reauth_required") await this.dropGrant(state);
        throw error;
      }
      const updated: Grant = {
        ...state, access: token.access,
        oauth: { ...state.oauth, refresh: token.refresh, expiresAt: this.deps.now() + token.expiresIn * 1000 },
      };
      await this.deps.storage.setState(updated);
      return updated;
    });
  }

  async invalidate(failed: Grant): Promise<void> {
    await this.exclusive(async () => {
      const current = await this.deps.storage.state();
      if (current.phase === "connected" && current.generation === failed.generation && current.access === failed.access) {
        await this.dropGrant(current);
      }
    });
  }

  client(origin: string, access: string): KBClient {
    return new KBClient({ origin, bearer: access, fetch: this.deps.fetch, timeoutMs: 20_000, maxResponseBytes: 128 * 1024 });
  }

  private async projects(origin: string, access: string): Promise<string[]> {
    await this.requirePermission(origin);
    const status = await this.client(origin, access).getStatus();
    const allowed = status.authorized_capabilities;
    if (!Array.isArray(allowed) || capabilities.some((cap) => !allowed.includes(cap))
      || allowed.some((cap) => !capabilities.includes(cap))) throw new ClipperError("missing_capability");
    const projects = status.authorized_project_ids;
    if (!Array.isArray(projects) || projects.length === 0
      || projects.some((project) => typeof project !== "string" || !project)) throw new ClipperError("no_projects_granted");
    return projects;
  }

  private async assertCurrent(generation: string): Promise<void> {
    if ((await this.deps.storage.state()).generation !== generation) throw new ClipperError("reauth_required");
  }

  private async requirePermission(origin: string): Promise<void> {
    if (!await this.deps.permission(origin)) throw new ClipperError("permission_required");
  }

  private async dropGrant(grant: Grant): Promise<void> {
    await this.deps.storage.setState({
      phase: "reauth_required", generation: grant.generation, origin: grant.origin, code: "reauth_required",
    });
  }

  private async request(origin: string, path: string, contentType: string, body: string): Promise<{ ok: boolean; body: Record<string, unknown> }> {
    await this.requirePermission(origin);
    try {
      const response = await this.deps.fetch(origin + path, {
        method: "POST", redirect: "error", credentials: "omit",
        headers: { "Content-Type": contentType, Accept: "application/json" },
        body, signal: AbortSignal.timeout(oauthTimeout),
      });
      return { ok: response.ok, body: await readOAuthBody(response) };
    } catch {
      throw new ClipperError("unavailable");
    }
  }

  private async tokenRequest(origin: string, form: Record<string, string>): Promise<TokenResult> {
    const result = await this.request(origin, "/oauth/token", "application/x-www-form-urlencoded", new URLSearchParams(form).toString());
    const { access_token: access, refresh_token: refresh, expires_in: expiresIn, token_type: type } = result.body;
    if (!result.ok) {
      if (result.body.error === "invalid_grant") throw new ClipperError("reauth_required");
      throw new ClipperError("unavailable");
    }
    if (typeof access !== "string" || !bearerPattern.test(access) || typeof refresh !== "string" || !bearerPattern.test(refresh)
      || access === refresh || typeof expiresIn !== "number" || !Number.isSafeInteger(expiresIn) || expiresIn < 1
      || expiresIn > 7 * 24 * 3600 || (type !== undefined && (typeof type !== "string" || type.toLowerCase() !== "bearer"))) {
      throw new KBError(0, "unavailable");
    }
    return { access, refresh, expiresIn };
  }

  private async registration(origin: string, redirectUri: string): Promise<string> {
    const cached = await this.deps.storage.client(origin, redirectUri);
    // Leave enough time to approve before an unused registration expires.
    if (cached && clientIdPattern.test(cached.clientId) && cached.expiresAt > this.deps.now() + pkceTTL) return cached.clientId;
    const expiresAt = this.deps.now() + registrationTTL;
    const result = await this.request(origin, "/oauth/register", "application/json", JSON.stringify({
      client_name: "kb Chrome clipper", redirect_uris: [redirectUri], grant_types: ["authorization_code", "refresh_token"],
      response_types: ["code"], token_endpoint_auth_method: "none",
    }));
    const { client_id: clientId } = result.body;
    if (!result.ok || typeof clientId !== "string" || !clientIdPattern.test(clientId)) throw new ClipperError("unavailable");
    await this.deps.storage.setClient(origin, redirectUri, { clientId, expiresAt });
    return clientId;
  }

  private async signIn(origin: string, generation: string): Promise<TokenResult & { clientId: string; expiresAt: number }> {
    const redirectUri = this.deps.redirect();
    const clientId = await this.registration(origin, redirectUri);
    const verifier = randomToken();
    const state = randomToken();
    const pkce: PendingLogin = { origin, generation, clientId, redirectUri, verifier, state, expiresAt: this.deps.now() + pkceTTL };
    const codeChallenge = base64url(new Uint8Array(await crypto.subtle.digest("SHA-256", new TextEncoder().encode(verifier))));
    const authorize = new URL(origin + "/oauth/authorize");
    authorize.search = new URLSearchParams({
      response_type: "code", client_id: clientId, redirect_uri: redirectUri, state,
      code_challenge: codeChallenge, code_challenge_method: "S256", scope: capabilities.join(" "), resource: origin + "/v1",
    }).toString();
    await this.exclusive(async () => {
      await this.assertCurrent(generation);
      await this.deps.storage.setPending(pkce);
    });
    let returned: string | undefined;
    try {
      returned = await this.deps.launch(authorize.href);
    } catch {
      await this.deps.storage.setClient(origin, redirectUri);
      throw new ClipperError("reauth_required");
    }
    return this.exclusive(async () => {
      await this.assertCurrent(generation);
      const pending = await this.deps.storage.pending();
      if (!returned || !pending || pending.origin !== origin || pending.generation !== generation
        || pending.expiresAt <= this.deps.now()) throw new ClipperError("reauth_required");
      const url = new URL(returned);
      const callback = `${url.origin}${url.pathname}`;
      const code = url.searchParams.get("code");
      if (callback !== pending.redirectUri || url.hash || url.searchParams.getAll("code").length !== 1
        || url.searchParams.getAll("state").length !== 1 || url.searchParams.get("state") !== pending.state
        || !code || url.searchParams.has("error")) throw new ClipperError("reauth_required");
      const token = await this.tokenRequest(origin, {
        grant_type: "authorization_code", code, client_id: pending.clientId, code_verifier: pending.verifier,
        redirect_uri: pending.redirectUri, resource: origin + "/v1",
      });
      return { ...token, clientId, expiresAt: this.deps.now() + token.expiresIn * 1000 };
    });
  }
}
