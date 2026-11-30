import { KBError, type ClipStageInput } from "@beaudry/kb-client";
import { encodeBase64 } from "../shared/bytes";
import { activeMarkdown, draftSizeIssue, type ClipDraft, type ClipReceipt } from "../shared/draft";
import { ClipperError } from "../shared/errors";
import type { CollectorAuth } from "./oauth";
import type { DraftStore } from "./drafts";

const largestAutomaticWait = 5_000;

export class ClipperStaging {
  constructor(
    private readonly auth: Pick<CollectorAuth, "credential" | "client" | "invalidate">,
    private readonly drafts: Pick<DraftStore, "save" | "completed">,
    private readonly wait: (milliseconds: number) => Promise<void>,
  ) {}

  async submit(draft: ClipDraft): Promise<ClipReceipt> {
    const sizeIssue = draftSizeIssue(draft);
    if (sizeIssue) throw new ClipperError(sizeIssue);
    if (!draft.projectId || !activeMarkdown(draft).trim()) throw new ClipperError("invalid_input");
    try {
      if (!await this.drafts.save(draft)) throw new ClipperError("draft_changed");
    } catch (error) {
      if (error instanceof ClipperError) throw error;
      throw new ClipperError("draft_storage");
    }

    const credential = await this.auth.credential();
    if (credential.origin !== draft.origin) throw new ClipperError("reauth_required");
    if (!credential.projects.includes(draft.projectId)) throw new ClipperError("forbidden");
    const client = this.auth.client(credential.origin, credential.access);

    try {
      const { policy } = await client.getPolicy(draft.projectId);
      if (!policy?.revision) throw new ClipperError("policy_required");
      if (policy.paused) throw new ClipperError("policy_paused");
      const markdown = new TextEncoder().encode(activeMarkdown(draft));
      if (policy.spool_limit_bytes > 0 && markdown.byteLength > policy.spool_limit_bytes) {
        throw new ClipperError("policy_size_limit");
      }
      const digestBytes = new Uint8Array(await crypto.subtle.digest("SHA-256", markdown));
      const digest = Array.from(digestBytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
      const body = {
        project_id: draft.projectId, source_url: draft.url, title: draft.title,
        ingestion_note: draft.note || undefined, markdown_b64: encodeBase64(markdown),
        digest, policy_revision: policy.revision,
      } satisfies ClipStageInput;
      const { clip_id: clipId, duplicate } = await client.stageClip(body).catch(async (error: unknown) => {
        if (!(error instanceof KBError) || (error.status !== 429 || error.detail.retryAfterUnrecognized)) throw error;
        const delay = Math.max(1000, (error.detail.retryAfterSeconds ?? 1) * 1000);
        if (!Number.isFinite(delay) || delay > largestAutomaticWait) throw error;
        await this.wait(delay);
        const current = await this.auth.credential();
        if (current.generation !== credential.generation || current.origin !== draft.origin) {
          throw new ClipperError("reauth_required");
        }
        try {
          return await this.auth.client(current.origin, current.access).stageClip(body);
        } catch (retryError) {
          if (retryError instanceof KBError && retryError.status === 401) await this.auth.invalidate(current);
          throw retryError;
        }
      });
      if (typeof clipId !== "string" || typeof duplicate !== "boolean") throw new ClipperError("unavailable");
      const receipt = { clipId, duplicate };
      // Stage is durable on the server. A local receipt write failure leaves a
      // retryable snapshot, which the server recognizes as a duplicate.
      await this.drafts.completed(draft, receipt).catch(() => {});
      return receipt;
    } catch (error) {
      if (error instanceof KBError && error.status === 401) await this.auth.invalidate(credential);
      throw error;
    }
  }
}
