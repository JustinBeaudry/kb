import { setTimeout as delay } from "node:timers/promises";
import { KBClient, KBError } from "../../sdk/typescript/src/kb";
import type { ClipCompletion, ClipGateway, ClipMetadata, ClipStatus } from "../services/clip-ingest.service";
import type { RemoteError, RemoteResult } from "../services/remote.service";
import { admissionRetryWaitMs, HTTPMemoryGateway, TRANSFER_ATTEMPTS } from "./memory.gateway";

const ok = <T>(value: T): RemoteResult<T> => ({ ok: true, value });
const fail = (code: RemoteError["code"]): RemoteResult<never> => ({ ok: false, error: { code } });
const wait = (ms: number, signal: AbortSignal) => delay(ms, undefined, { signal });
const bounded = (v: unknown, bytes: number): v is string => typeof v === "string" && v.isWellFormed() && v.length > 0 && Buffer.byteLength(v) <= bytes;
const statuses: ReadonlySet<string> = new Set(["pending", "ingested", "failed"]);
const failureCodes: ReadonlySet<string> = new Set(["content_limit", "invalid_output", "timeout", "source_unavailable"]);

function validClip(clip: ClipMetadata, project: string): boolean {
  return !!clip && clip.project_id === project && bounded(clip.clip_id, 4096) && bounded(clip.task_id, 4096)
    && bounded(clip.artifact_id, 4096) && bounded(clip.revision, 256) && statuses.has(clip.status)
    && Number.isSafeInteger(clip.attempts) && clip.attempts >= 0 && clip.attempts <= 3
    && bounded(clip.title, 1024) && bounded(clip.source_url, 8192)
    && (clip.ingestion_note === undefined || clip.ingestion_note === "" || bounded(clip.ingestion_note, 16384))
    && typeof clip.digest === "string" && /^[a-f0-9]{64}$/.test(clip.digest)
    && Number.isSafeInteger(clip.bytes) && clip.bytes > 0 && clip.bytes <= 8 * 1024 * 1024
    && typeof clip.created_at === "string" && Number.isFinite(Date.parse(clip.created_at))
    && (clip.last_error_code === undefined || failureCodes.has(clip.last_error_code));
}

function remoteError(error: KBError): RemoteError["code"] {
  switch (error.status) {
    case 400: return "invalid_input";
    case 401: return "unauthorized";
    case 403: return "forbidden";
    case 409: return error.code === "conflict" ? "conflict" : "stale";
    case 410: return "deleted";
    case 413: return "budget";
    case 503: return error.code === "incomplete" ? "incomplete" : "unavailable";
    default: return "unavailable";
  }
}

export class HTTPClipGateway implements ClipGateway {
  private readonly sdk: KBClient;

  constructor(
    private readonly origin: string,
    private readonly token: string,
    private readonly send: typeof fetch = fetch,
    private readonly sleep: (ms: number, signal: AbortSignal) => Promise<void> = wait,
  ) {
    this.sdk = new KBClient({ origin, bearer: token, fetch: send });
  }

  private async retry<T>(signal: AbortSignal, call: () => Promise<T>, couldCommit = false): Promise<RemoteResult<T>> {
    for (let attempt = 0; attempt < TRANSFER_ATTEMPTS; attempt++) {
      if (signal.aborted) break;
      try {
        return ok(await call());
      } catch (error) {
        if (!(error instanceof KBError)) return fail("unavailable");
        // A transport failure during completion may have lost the receipt.
        if (couldCommit && error.status === 0 && (error.code === "network" || error.code === "timeout")) {
          return { ok: false, error: { code: "unavailable", unknownOutcome: true } };
        }
        const ms = error.detail.retryAfterUnrecognized ? undefined : admissionRetryWaitMs(error.status, error.detail.retryAfterSeconds, attempt);
        if (ms === undefined || attempt + 1 === TRANSFER_ATTEMPTS) return fail(remoteError(error));
        try { await this.sleep(ms, signal); } catch { break; }
      }
    }
    return fail("unavailable");
  }

  async listClips(project: string, status: ClipStatus, limit: number, signal: AbortSignal) {
    const result = await this.retry(signal, () => this.sdk.listClips({ project_id: project, status, limit }, { signal }));
    if (!result.ok) return result;
    const clips = result.value?.clips;
    if (!Array.isArray(clips) || clips.length > limit || !clips.every((clip) => validClip(clip, project) && clip.status === status)
      || new Set(clips.map((clip) => clip.clip_id)).size !== clips.length) return fail("unavailable");
    return ok({ clips });
  }

  async fetchClip(id: string, project: string, metadataOnly: boolean, signal: AbortSignal) {
    const result = await this.retry(signal, () => this.sdk.fetchClip(id, { project_id: project, metadata_only: metadataOnly }, { signal }));
    if (!result.ok) return result;
    const value = result.value;
    return validClip(value?.clip, project) && value.clip.clip_id === id && (metadataOnly || typeof value.markdown_b64 === "string")
      ? result : fail("unavailable");
  }

  async completeClip(id: string, input: ClipCompletion, signal: AbortSignal) {
    const result = await this.retry(signal, () => this.sdk.completeClip(id, input, { signal }), true);
    if (!result.ok) return result;
    const clip = result.value?.clip;
    return validClip(clip, input.project_id) && clip.clip_id === id ? ok({ clip }) : fail("unavailable");
  }

  async context(clip: ClipMetadata, signal: AbortSignal): Promise<RemoteResult<string>> {
    const memory = new HTTPMemoryGateway(this.origin, this.token, this.send, { signal, waitForAdmission: (ms) => this.sleep(ms, signal) });
    const scope = { project_id: clip.project_id };
    const orientation = await memory.orient({ scope, budget_bytes: 4096, mode: "orientation" });
    if (!orientation.ok) return orientation;
    const query = [clip.title, [...(clip.ingestion_note ?? "")].slice(0, 512).join("")].filter(Boolean).join(" ");
    const search = await memory.search({ scope, query, budget_bytes: 16384, mode: "evidence" });
    if (!search.ok) return search;
    const passages: string[] = [];
    let bytes = 2; // JSON brackets
    for (const { text, claim_status } of [...search.value.chunks, ...orientation.value.chunks]) {
      const encoded = JSON.stringify({ text, claim_status });
      const added = Buffer.byteLength(encoded) + (passages.length ? 1 : 0);
      if (bytes + added > 16 * 1024) continue;
      passages.push(encoded);
      bytes += added;
    }
    return ok(`[${passages.join(",")}]`);
  }
}
