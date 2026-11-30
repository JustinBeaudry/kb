import { createHash } from "node:crypto";
import type { Result } from "../capture/types";
import type { RemoteError, RemoteResult } from "./remote.service";

export type ClipDraft = { text: string; kind: string; entity_ids?: string[] };
export type ClipDistillError = {
  code: "invalid_config" | "adapter_unavailable" | "provider_auth" | "cancelled" | "timeout" | "invalid_output" | "content_limit";
};
export interface ClipDistiller {
  distill(
    input: { markdown: string; note?: string; context: string },
    signal?: AbortSignal,
  ): Promise<Result<ReadonlyArray<ClipDraft>, ClipDistillError>>;
}

export type ClipStatus = "pending" | "ingested" | "failed";
export type ClipFailureCode = "content_limit" | "invalid_output" | "timeout" | "source_unavailable";
export type ClipMetadata = {
  clip_id: string;
  project_id: string;
  task_id: string;
  artifact_id: string;
  revision: string;
  status: ClipStatus;
  attempts: number;
  title: string;
  source_url: string;
  ingestion_note?: string;
  bytes: number;
  digest: string;
  created_at: string;
  last_error_code?: ClipFailureCode;
};
export type ClipCompletion = {
  project_id: string;
  expected_revision: string;
} & ({ outcome: "ingested"; drafts: ClipDraft[] } | { outcome: "failed"; failure_code: ClipFailureCode } | { outcome: "retry" });

export interface ClipGateway {
  listClips(project: string, status: ClipStatus, limit: number, signal: AbortSignal): Promise<RemoteResult<{ clips: ClipMetadata[] }>>;
  fetchClip(id: string, project: string, metadataOnly: boolean, signal: AbortSignal): Promise<RemoteResult<{ clip: ClipMetadata; markdown_b64?: string }>>;
  completeClip(id: string, input: ClipCompletion, signal: AbortSignal): Promise<RemoteResult<{ clip: ClipMetadata }>>;
  context(clip: ClipMetadata, signal: AbortSignal): Promise<RemoteResult<string>>;
}
type IngestError = RemoteError | ClipDistillError;
type ClipIngestSummary = { ingested: number; failed: number; skipped: number };
type ClipAction = keyof ClipIngestSummary;
const ok = <T>(value: T): { ok: true; value: T } => ({ ok: true, value });
const fail = (code: IngestError["code"]): { ok: false; error: IngestError } => ({ ok: false, error: { code } });

function readMarkdown(clip: ClipMetadata, base64: string | undefined): string | undefined {
  if (typeof base64 !== "string" || !Number.isSafeInteger(clip.bytes) || clip.bytes < 1 || clip.bytes > 8 * 1024 * 1024 || base64.length !== Math.ceil(clip.bytes / 3) * 4) return undefined;
  const bytes = Buffer.from(base64, "base64");
  if (bytes.length !== clip.bytes || bytes.toString("base64") !== base64 || createHash("sha256").update(bytes).digest("hex") !== clip.digest) return undefined;
  try { return new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(bytes); }
  catch { return undefined; }
}
function isContentFailure(code: IngestError["code"]): code is ClipDistillError["code"] & ClipFailureCode {
  return code === "content_limit" || code === "invalid_output" || code === "timeout";
}
function matches(clip: ClipMetadata, other: ClipMetadata): boolean {
  return clip.clip_id === other.clip_id && clip.project_id === other.project_id && clip.artifact_id === other.artifact_id && clip.task_id === other.task_id && clip.digest === other.digest;
}

function validBatch(project: string, limit: number): boolean {
  return !!project && Number.isInteger(limit) && limit >= 1 && limit <= 50;
}

export class ClipIngestService {
  constructor(private readonly gateway: ClipGateway, private readonly distiller: ClipDistiller) {}

  async resetFailed(project: string, limit: number, signal: AbortSignal): Promise<Result<void, IngestError>> {
    if (!validBatch(project, limit)) return fail("invalid_input");
    if (signal.aborted) return fail("cancelled");
    const failed = await this.gateway.listClips(project, "failed", limit, signal);
    if (!failed.ok) return failed;
    for (const clip of failed.value.clips) {
      if (signal.aborted) return fail("cancelled");
      if (clip.project_id !== project || clip.status !== "failed") return fail("unavailable");
      const reset = await this.gateway.completeClip(clip.clip_id, { project_id: project, expected_revision: clip.revision, outcome: "retry" }, signal);
      if (!reset.ok && reset.error.code !== "conflict" && reset.error.code !== "deleted") return reset;
    }
    return ok(undefined);
  }

  async run(options: { project: string; limit: number }, signal: AbortSignal): Promise<Result<ClipIngestSummary, IngestError>> {
    const { project, limit } = options;
    if (!validBatch(project, limit)) return fail("invalid_input");
    if (signal.aborted) return fail("cancelled");
    const pending = await this.gateway.listClips(project, "pending", limit, signal);
    if (!pending.ok) return pending;
    const summary = { ingested: 0, failed: 0, skipped: 0 };
    for (const clip of pending.value.clips) {
      if (signal.aborted) return fail("cancelled");
      if (clip.project_id !== project || clip.status !== "pending") return fail("unavailable");
      const result = await this.ingest(clip, signal);
      if (!result.ok) return result;
      summary[result.value]++;
    }
    return ok(summary);
  }

  private async ingest(clip: ClipMetadata, signal: AbortSignal): Promise<Result<ClipAction, IngestError>> {
    const read = await this.gateway.fetchClip(clip.clip_id, clip.project_id, false, signal);
    if (!read.ok) {
      if (read.error.code === "deleted") return ok("skipped");
      if (read.error.code === "incomplete") return this.recordFailure(clip, "source_unavailable", signal);
      return read;
    }
    if (!matches(clip, read.value.clip)) return fail("unavailable");
    if (read.value.clip.status !== "pending" || read.value.clip.revision !== clip.revision) return ok("skipped");
    const markdown = readMarkdown(clip, read.value.markdown_b64);
    if (markdown === undefined) return this.recordFailure(clip, "source_unavailable", signal);
    const context = await this.gateway.context(clip, signal);
    if (!context.ok) return context;
    if (signal.aborted) return fail("cancelled");

    const drafts = await this.distiller.distill({ markdown, note: clip.ingestion_note, context: context.value }, signal);
    if (signal.aborted) return fail("cancelled");
    if (!drafts.ok) return isContentFailure(drafts.error.code) ? this.recordFailure(clip, drafts.error.code, signal) : drafts;
    const input: ClipCompletion = { project_id: clip.project_id, expected_revision: clip.revision, outcome: "ingested", drafts: [...drafts.value] };
    let done = await this.gateway.completeClip(clip.clip_id, input, signal);
    if (!done.ok && done.error.unknownOutcome && !signal.aborted) {
      // Only an exact replay receipt establishes that this request committed.
      done = await this.gateway.completeClip(clip.clip_id, input, signal);
    }
    if (done.ok) return matches(clip, done.value.clip) && done.value.clip.status === "ingested" ? ok("ingested") : fail("unavailable");
    return done.error.code === "deleted" || done.error.code === "conflict" ? ok("skipped") : done;
  }

  private async recordFailure(clip: ClipMetadata, code: ClipFailureCode, signal: AbortSignal): Promise<Result<ClipAction, IngestError>> {
    if (signal.aborted) return fail("cancelled");
    const failed = await this.gateway.completeClip(clip.clip_id, {
      project_id: clip.project_id, expected_revision: clip.revision, outcome: "failed", failure_code: code,
    }, signal);
    if (failed.ok) return ok("failed");
    return failed.error.code === "conflict" || failed.error.code === "deleted" || failed.error.code === "incomplete" ? ok("skipped") : failed;
  }
}
