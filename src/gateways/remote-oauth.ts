import { createHash, randomBytes, timingSafeEqual } from "node:crypto";
import { validBearer } from "../capture/credentials";
import { canonicalOrigin } from "./memory.gateway";

/** What `kb remote login` keeps for a profile and origin: the grant's current
 * access and refresh tokens, and the registration they belong to. */
export type OAuthRecord = { v: 1; origin: string; client_id: string; access: string; refresh: string; expires_at: number };

/** The resource a kb command line grant names (RFC 8707): kb's HTTP API. */
export const apiResource = (origin: string): string => origin + "/v1";

const clientID = (v: unknown): v is string => typeof v === "string" && /^[A-Za-z0-9_-]{1,128}$/.test(v);

export function parseOAuthRecord(raw: string | null): OAuthRecord | null {
  if (!raw || raw.length > 1024) return null;
  let v: unknown;
  try { v = JSON.parse(raw); } catch { return null; }
  if (!v || typeof v !== "object" || Array.isArray(v)) return null;
  const r = v as Record<string, unknown>;
  if (r.v !== 1 || typeof r.origin !== "string" || canonicalOrigin(r.origin) !== r.origin || !clientID(r.client_id) || typeof r.access !== "string" || !validBearer(r.access) || typeof r.refresh !== "string" || !validBearer(r.refresh) || typeof r.expires_at !== "number" || !Number.isSafeInteger(r.expires_at)) return null;
  return { v: 1, origin: r.origin, client_id: r.client_id, access: r.access, refresh: r.refresh, expires_at: r.expires_at };
}

export type Fetch = (input: string, init?: RequestInit) => Promise<Response>;
export type TokenResult = { ok: true; value: { access: string; refresh: string; expiresIn: number } } | { ok: false; error: "invalid_grant" | "unavailable" };

/** Reads a small JSON body, refusing anything larger than limit bytes. The
 * body is read a chunk at a time and the read stops once the limit is
 * passed, so an endless or huge response cannot fill the command's memory. */
export async function smallJSON(response: Response, limit = 16384): Promise<unknown> {
  const declared = Number(response.headers.get("content-length") ?? "");
  const reader = response.body?.getReader();
  if (Number.isFinite(declared) && declared > limit) {
    await reader?.cancel().catch(() => {});
    throw Error("response too large");
  }
  const chunks: Uint8Array[] = [];
  let size = 0;
  for (;;) {
    const next = reader ? await reader.read() : { done: true as const, value: undefined };
    if (next.done) break;
    size += next.value.byteLength;
    if (size > limit) {
      await reader?.cancel().catch(() => {});
      throw Error("response too large");
    }
    chunks.push(next.value);
  }
  return JSON.parse(Buffer.concat(chunks).toString("utf8"));
}

/** Posts to kb's token endpoint. Only 64-hex tokens are accepted back. */
export async function tokenRequest(fetcher: Fetch, origin: string, form: Record<string, string>): Promise<TokenResult> {
  let response: Response;
  try {
    response = await fetcher(origin + "/oauth/token", { method: "POST", redirect: "error", headers: { "content-type": "application/x-www-form-urlencoded", accept: "application/json" }, body: new URLSearchParams(form).toString(), signal: AbortSignal.timeout(15_000) });
  } catch { return { ok: false, error: "unavailable" }; }
  let body: unknown;
  try { body = await smallJSON(response); } catch { return { ok: false, error: "unavailable" }; }
  const b = (body && typeof body === "object" ? body : {}) as Record<string, unknown>;
  if (!response.ok) return { ok: false, error: response.status === 400 && b.error === "invalid_grant" ? "invalid_grant" : "unavailable" };
  if (typeof b.access_token !== "string" || !validBearer(b.access_token) || typeof b.refresh_token !== "string" || !validBearer(b.refresh_token) || b.access_token === b.refresh_token || typeof b.expires_in !== "number" || !Number.isSafeInteger(b.expires_in) || b.expires_in < 1 || (b.token_type !== undefined && String(b.token_type).toLowerCase() !== "bearer")) return { ok: false, error: "unavailable" };
  return { ok: true, value: { access: b.access_token, refresh: b.refresh_token, expiresIn: b.expires_in } };
}

/** Refreshes record's tokens. The refresh token rotates: the caller must store
 * the result before anyone else refreshes, because kb ends a grant whose
 * refresh token is used twice. */
export async function refreshRecord(fetcher: Fetch, record: OAuthRecord, now: number): Promise<{ ok: true; value: OAuthRecord } | { ok: false; error: "invalid_grant" | "unavailable" }> {
  const result = await tokenRequest(fetcher, record.origin, { grant_type: "refresh_token", client_id: record.client_id, refresh_token: record.refresh, resource: apiResource(record.origin) });
  if (!result.ok) return result;
  return { ok: true, value: { ...record, access: result.value.access, refresh: result.value.refresh, expires_at: now + result.value.expiresIn * 1000 } };
}

export const base64url = (b: Buffer): string => b.toString("base64url");
export const newVerifier = (): string => base64url(randomBytes(32));
export const challengeFor = (verifier: string): string => base64url(createHash("sha256").update(verifier).digest());
export function sameSecret(a: string, b: string): boolean {
  const x = Buffer.from(a), y = Buffer.from(b);
  return x.length === y.length && timingSafeEqual(x, y);
}
