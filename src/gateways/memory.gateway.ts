import { randomUUID } from "node:crypto";
import { validBearer } from "../capture/credentials";
import type { Result } from "../capture/types";
import { operations, type ArtifactInput, type CandidateInput, type CompleteArtifactInput, type ExportInput, type OrientInput, type SearchInput, type FetchEvidenceQuery } from "../generated/memory-api";
import { parseRemoteEnvelope, parseRemoteStatus, type RemoteEnvelope, type RemoteStatus } from "../lib/remote-envelope";
import type { FetchInput, MemoryGateway, RemoteError, RemoteResult, RetrievalInput } from "../services/remote.service";
import { MAX_CLAIM_TEXT_BYTES, MAX_NOTE_WIRE_BYTES, type CandidateSubmission, type EvidenceStage, type ExportedClaim, type ExportPage, type ExportScope, type GatewayError, type TransferGateway, type TransferPolicy } from "../services/transfer.service";

export function canonicalOrigin(value: string): string | null {
  try {
    const u = new URL(value);
    if (u.username || u.password || u.search || u.hash || u.pathname !== "/" || !(u.protocol === "https:" || (u.protocol === "http:" && ["127.0.0.1", "[::1]"].includes(u.hostname)))) return null;
    return u.origin;
  } catch { return null; }
}
const fail = (code: RemoteError["code"]): RemoteResult<never> => ({ ok: false, error: { code } });
async function readJSON(response: Response, limit: number): Promise<unknown> {
  if (!response.body) throw Error("missing response");
  const reader = response.body.getReader();
  const parts: Uint8Array[] = [];
  let total = 0;
  try {
    for (;;) {
      const part = await reader.read();
      if (part.done) break;
      total += part.value.byteLength;
      if (total > limit) throw Error("oversized response");
      parts.push(part.value);
    }
    return JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(Buffer.concat(parts)));
  } finally { await reader.cancel().catch(() => {}); }
}
function problem(value: unknown): string | undefined {
  if (value !== null && typeof value === "object" && "code" in value && typeof value.code === "string") return value.code;
  return undefined;
}
/** Only a schema property pointer is forwarded; any other server text is dropped. */
function problemField(value: unknown): string | undefined {
  if (value !== null && typeof value === "object" && "field" in value && typeof value.field === "string" && /^(\/[A-Za-z0-9_]{1,64}){1,8}$/.test(value.field)) return value.field;
  return undefined;
}
// The server authenticates this cursor. Decoding it here only checks that its
// publicly readable next offset agrees with the returned passage, not its MAC.
// Retrieval does not carry claim scope on the wire, so the server remains
// responsible for authorization. Reject the request contradictions we can see.
function validRetrievalForRequest(value: RemoteEnvelope, input: RetrievalInput, defaultMode: "orientation" | "evidence"): boolean {
  const mode = input.mode ?? defaultMode;
  if (input.max_visited !== undefined && value.visited > input.max_visited) return false;
  const canIncludeTaskState = mode !== "evidence" && !!input.scope.task_id && !input.continuation;
  if ((value.task_checkpoint || value.task_state_omitted) && !canIncludeTaskState) return false;
  const checkpoint = value.task_checkpoint?.checkpoint;
  // Task ownership is independent of session. A checkpoint from an earlier
  // session of the same project/task is legitimate, but its evidence IDs are not.
  if (checkpoint && (checkpoint.scope.project_id !== input.scope.project_id || checkpoint.scope.task_id !== input.scope.task_id || checkpoint.evidence_revision_ids.length !== 0)) return false;
  return value.chunks.every((chunk) => {
    // A claim's passage is the part of a long claim's text this page shows;
    // it is never a source passage.
    if (chunk.passage && (!chunk.warnings.includes("claim_excerpt") || chunk.warnings.includes("partial_source_passage") || chunk.passage.source_bytes > MAX_CLAIM_TEXT_BYTES)) return false;
    if (chunk.claim_status === "verified" || chunk.claim_status === "disputed") return true;
    // A candidate is the task's own in working retrieval, or one of the
    // project's shared candidates elsewhere, and is labeled unverified either way.
    const own = mode === "working" && !!input.scope.task_id;
    const shared = mode !== "working" && chunk.warnings.includes("unverified_shared_candidate");
    return chunk.claim_status === "candidate" && (own || shared) && chunk.verification_outcome === undefined && chunk.warnings.includes("unverified_task_candidate");
  });
}
function passageOffset(cursor: string): number | null {
  try {
    const parts = cursor.split(".");
    if (parts.length !== 2 || !/^[A-Za-z0-9_-]+$/.test(parts[0]!) || !/^[A-Za-z0-9_-]+$/.test(parts[1]!)) return null;
    const payload: unknown = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(Buffer.from(parts[0]!, "base64url")));
    if (!payload || typeof payload !== "object" || Array.isArray(payload) || !("k" in payload) || payload.k !== "passage" || !("o" in payload) || typeof payload.o !== "number" || !Number.isSafeInteger(payload.o) || payload.o < 0 || payload.o > 8 * 1024 * 1024) return null;
    return payload.o;
  } catch { return null; }
}
type MemoryRequestOptions = {
  signal?: AbortSignal;
  waitForAdmission?: (ms: number) => Promise<void>;
};

export class HTTPMemoryGateway implements MemoryGateway {
  private readonly origin: string;
  constructor(origin: string, private readonly token: string, private readonly send: typeof fetch = fetch, private readonly options: MemoryRequestOptions = {}) {
    const normalized = canonicalOrigin(origin);
    if (!normalized || !validBearer(token)) throw Error("invalid configuration");
    this.origin = normalized;
  }
  private async request(path: string, body: OrientInput | SearchInput | undefined, budget: number): Promise<RemoteResult<unknown>> {
    try {
      const payload = body === undefined ? undefined : JSON.stringify(body);
      const { signal, waitForAdmission } = this.options;
      let response: Response;
      for (let attempt = 0; ; attempt++) {
        const timeout = AbortSignal.timeout(20_000);
        response = await this.send(this.origin + path, {
          method: body === undefined ? "GET" : "POST",
          headers: { Authorization: `Bearer ${this.token}`, "Content-Type": "application/json", "X-Request-Id": randomUUID() },
          body: payload,
          redirect: "error", signal: signal ? AbortSignal.any([signal, timeout]) : timeout,
        });
        if (!waitForAdmission || attempt + 1 === TRANSFER_ATTEMPTS) break;
        const delay = retryWaitMs(response, attempt);
        if (delay === undefined) break;
        await response.body?.cancel().catch(() => undefined);
        await waitForAdmission(delay);
      }
      if (response.status >= 300 && response.status < 400) return fail("unavailable");
      if (response.status === 200) return { ok: true, value: await readJSON(response, budget) };
      let code: string | undefined, field: string | undefined;
      try { const body = await readJSON(response, 65536); code = problem(body); field = problemField(body); } catch { /* never forward remote text */ }
      if (response.status === 401) return fail("unauthorized");
      if (response.status === 403) return fail("forbidden");
      if (response.status === 409) return fail(code === "conflict" ? "conflict" : "stale");
      if (response.status === 410) return fail("deleted");
      if (response.status === 413 && code === "budget") return fail("budget");
      if (response.status === 400 && field !== undefined) return { ok: false, error: { code: "invalid_input", field } };
      if (response.status === 400 || response.status === 413) return fail("invalid_input");
      if (response.status === 503 && code === "incomplete") return fail("incomplete");
      return fail("unavailable");
    } catch { return fail("unavailable"); }
  }
  private async retrieval(path: string, body: OrientInput | SearchInput | undefined, budget: number): Promise<RemoteResult<RemoteEnvelope>> {
    const result = await this.request(path, body, budget);
    if (!result.ok) return result;
    const value = parseRemoteEnvelope(result.value);
    if (!value || (value.continuation !== undefined && !/^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$/.test(value.continuation))) return fail("unavailable");
    return { ok: true, value };
  }
  async orient(input: RetrievalInput & { budget_bytes: number }): Promise<RemoteResult<RemoteEnvelope>> {
    const wire: OrientInput = input;
    const result = await this.retrieval(operations.orientMemory.path, wire, input.budget_bytes);
    return result.ok && !validRetrievalForRequest(result.value, input, "orientation") ? fail("unavailable") : result;
  }
  async search(input: RetrievalInput & { budget_bytes: number }): Promise<RemoteResult<RemoteEnvelope>> {
    const wire: SearchInput = input;
    const result = await this.retrieval(operations.searchMemory.path, wire, input.budget_bytes);
    return result.ok && !validRetrievalForRequest(result.value, input, "evidence") ? fail("unavailable") : result;
  }
  async fetch(input: FetchInput & { budget_bytes: number }): Promise<RemoteResult<RemoteEnvelope>> {
    const { id, ...params } = input;
    const wire: FetchEvidenceQuery = params;
    const q = new URLSearchParams();
    for (const [key, value] of Object.entries(wire)) if (value !== undefined) q.set(key, String(value));
    const result = await this.retrieval(operations.fetchEvidence.path.replace("{id}", encodeURIComponent(id)) + "?" + q, undefined, input.budget_bytes);
    if (!result.ok) return result;
    const c = result.value.chunks[0];
    const ref = c?.evidence[0];
    const expectedStart = input.continuation ? passageOffset(input.continuation) : input.start_byte ?? 0;
    const nextOffset = result.value.continuation ? passageOffset(result.value.continuation) : undefined;
    if (result.value.no_results || result.value.visited !== 0 || result.value.task_checkpoint || result.value.task_state_omitted || result.value.chunks.length !== 1 || !c || !c.passage || c.record_id !== id || c.claim_status !== "candidate" || !c.warnings.includes("source_evidence_is_not_a_verified_claim") || (input.mode === "working" && !c.warnings.includes("unverified_task_evidence")) || c.evidence.length !== 1 || !ref || ref.artifact_id !== id || ref.locator !== input.locator || ref.digest !== c.revision || c.origin_trust !== "submitted" || ref.origin.trust !== "submitted" || expectedStart === null || c.passage.start_byte < expectedStart || c.passage.start_byte > expectedStart + (input.continuation ? 0 : 3) || (nextOffset !== undefined && (nextOffset === null || nextOffset !== c.passage.end_byte || nextOffset <= c.passage.start_byte)) || (input.end_byte !== undefined && c.passage.end_byte > input.end_byte)) return fail("unavailable");
    return result;
  }
  async status(): Promise<RemoteResult<RemoteStatus>> {
    const result = await this.request(operations.getStatus.path, undefined, 65536);
    if (!result.ok) return result;
    const value = parseRemoteStatus(result.value);
    return value ? { ok: true, value } : fail("unavailable");
  }
}

/** F4/F5 transfer client. Evidence staging uses a collector credential
 * (artifacts:write) and candidates/policy/export use an agent credential; the
 * two are never interchanged. Generated wire types stay inside this file. */
/** How many times one transfer request is sent when kb asks the client to
 * wait: an import runs faster than one credential's request rate, and each
 * refusal arrives before kb does any work. */
export const TRANSFER_ATTEMPTS = 8;
const MAX_RETRY_WAIT_MS = 30_000;

/** The wait kb asked for before a retry, or undefined when the response is not
 * a refusal that is safe to resend. 429 comes from the per-credential rate
 * guard and 503 with Retry-After from maintenance admission, both of which
 * refuse before the request is handled; any other failure may have committed. */
export function admissionRetryWaitMs(status: number, seconds: number | undefined, attempt: number): number | undefined {
  if (status !== 429 && !(status === 503 && seconds !== undefined)) return undefined;
  const serverDelay = (seconds ?? 0) * 1000;
  if (serverDelay > MAX_RETRY_WAIT_MS) return undefined;
  const backoff = Math.min(1000 * 2 ** attempt, MAX_RETRY_WAIT_MS);
  return Math.max(serverDelay, backoff);
}

export function retryWaitMs(response: Response, attempt: number): number | undefined {
  const header = response.headers.get("Retry-After")?.trim();
  if (header !== undefined && !/^\d+$/.test(header)) return undefined;
  const seconds = header === undefined ? undefined : Number(header);
  return admissionRetryWaitMs(response.status, seconds, attempt);
}

const realWait = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms));

export class HTTPTransferGateway implements TransferGateway {
  private readonly origin: string;
  constructor(origin: string, private readonly agentToken: string, private readonly evidenceToken: string | undefined, private readonly send: typeof fetch = fetch, private readonly wait: (ms: number) => Promise<void> = realWait) {
    const normalized = canonicalOrigin(origin);
    if (!normalized || !validBearer(agentToken) || (evidenceToken !== undefined && !validBearer(evidenceToken))) throw Error("invalid configuration");
    this.origin = normalized;
  }
  private async call(token: string, method: "GET" | "POST", path: string, body: unknown, success: number, limit: number): Promise<Result<Record<string, unknown>, GatewayError>> {
    try {
      const payload = body === undefined ? undefined : JSON.stringify(body);
      let response: Response;
      for (let attempt = 0; ; attempt++) {
        response = await this.send(this.origin + path, {
          method,
          headers: { Authorization: `Bearer ${token}`, "Content-Type": "application/json", "X-Request-Id": randomUUID() },
          body: payload,
          redirect: "error", signal: AbortSignal.timeout(30_000),
        });
        const wait = attempt + 1 < TRANSFER_ATTEMPTS ? retryWaitMs(response, attempt) : undefined;
        if (wait === undefined) break;
        await response.body?.cancel().catch(() => undefined);
        await this.wait(wait);
      }
      if (response.status === success) {
        const value = await readJSON(response, limit);
        return value && typeof value === "object" && !Array.isArray(value) && "schema_version" in value && value.schema_version === "3" ? { ok: true, value: { ...value } } : fail("unavailable");
      }
      let code: string | undefined;
      try { code = problem(await readJSON(response, 65536)); } catch { /* never forward remote text */ }
      if (response.status === 401) return fail("unauthorized");
      if (response.status === 403) return fail("forbidden");
      if (response.status === 409) return fail(code === "conflict" ? "conflict" : "stale");
      if (response.status === 410 || code === "deleted") return fail("deleted");
      if (response.status === 400 || response.status === 413) return fail("invalid_input");
      if (code === "incomplete") return fail("incomplete");
      return fail("unavailable");
    } catch { return fail("unavailable"); }
  }
  async policy(projectId: string): Promise<Result<TransferPolicy, GatewayError>> {
    const result = await this.call(this.agentToken, "GET", operations.getPolicy.path.replace("{project}", encodeURIComponent(projectId)), undefined, 200, 65536);
    if (!result.ok) return result;
    const p = result.value.policy;
    const list = (v: unknown): v is string[] => Array.isArray(v) && v.length <= 256 && v.every((s) => typeof s === "string");
    if (!p || typeof p !== "object" || !("revision" in p) || typeof p.revision !== "string" || !p.revision || !("paused" in p) || typeof p.paused !== "boolean" || !("excluded_paths" in p) || !list(p.excluded_paths) || !("excluded_fields" in p) || !list(p.excluded_fields)) return fail("unavailable");
    return { ok: true, value: { revision: p.revision, paused: p.paused, excluded_paths: p.excluded_paths, excluded_fields: p.excluded_fields } };
  }
  async stageEvidence(input: EvidenceStage): Promise<Result<{ artifact_id: string }, GatewayError>> {
    if (!this.evidenceToken) return fail("credential_unavailable");
    const wire: ArtifactInput = { scope: input.scope, digest: input.digest, bytes: input.bytes, policy_revision: input.policy_revision, source_locator: input.source_locator, source_path: input.source_path, content_base64: Buffer.from(input.content).toString("base64") };
    const staged = await this.call(this.evidenceToken, "POST", operations.stageArtifact.path, wire, 201, 65536);
    if (!staged.ok) return staged;
    const a = staged.value.artifact;
    if (!a || typeof a !== "object" || !("id" in a) || typeof a.id !== "string" || !a.id || !("digest" in a) || a.digest !== input.digest) return fail("unavailable");
    const complete: CompleteArtifactInput = { digest: input.digest };
    const done = await this.call(this.evidenceToken, "POST", operations.completeArtifact.path.replace("{id}", encodeURIComponent(a.id)), complete, 200, 65536);
    if (!done.ok) return done;
    const r = done.value.receipt;
    if (!r || typeof r !== "object" || !("id" in r) || r.id !== a.id || !("state" in r) || r.state !== "ready") return fail("unavailable");
    return { ok: true, value: { artifact_id: a.id } };
  }
  async submitCandidate(input: CandidateSubmission): Promise<Result<{ claim_id: string; revision: string; claim_status: string }, GatewayError>> {
    const wire: CandidateInput = { claim_id: input.claim_id, text: input.text, kind: input.kind, scope: input.scope, evidence: input.evidence, depends_on: input.depends_on, applicability: input.applicability };
    const result = await this.call(this.agentToken, "POST", operations.submitCandidate.path, wire, 201, MAX_NOTE_WIRE_BYTES);
    if (!result.ok) return result;
    const c = result.value.claim;
    if (!c || typeof c !== "object" || !("claim_id" in c) || typeof c.claim_id !== "string" || !("revision" in c) || typeof c.revision !== "string" || !("claim_status" in c) || typeof c.claim_status !== "string") return fail("unavailable");
    return { ok: true, value: { claim_id: c.claim_id, revision: c.revision, claim_status: c.claim_status } };
  }
  async authorizedProjects(): Promise<Result<string[], GatewayError>> {
    const result = await this.call(this.agentToken, "GET", operations.getStatus.path, undefined, 200, 65536);
    if (!result.ok) return result;
    const status = parseRemoteStatus(result.value);
    return status ? { ok: true, value: status.authorized_project_ids } : fail("unavailable");
  }
  async exportPage(input: { scope: ExportScope; continuation?: string }): Promise<Result<ExportPage, GatewayError>> {
    const wire: ExportInput = input;
    const result = await this.call(this.agentToken, "POST", operations.exportMemory.path, wire, 200, 16 * 1024 * 1024);
    if (!result.ok) return result;
    const { claims, omitted, completeness, continuation } = result.value;
    if (!Array.isArray(claims) || typeof omitted !== "number" || (completeness !== "complete" && completeness !== "partial" && completeness !== "withheld") || (continuation !== undefined && typeof continuation !== "string")) return fail("unavailable");
    // SAFETY: TransferService validates every claim field, status, and trust
    // value before writing anything; only the page envelope is checked here.
    const page: ExportPage = { claims: claims as ExportedClaim[], omitted, completeness, ...(continuation !== undefined ? { continuation } : {}) };
    return { ok: true, value: page };
  }
}
