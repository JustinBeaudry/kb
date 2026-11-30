import { canonicalOrigin } from "@beaudry/kb-client";
import { MAX_MARKDOWN_BYTES, MAX_NOTE_BYTES, MAX_SOURCE_URL_BYTES, MAX_TITLE_BYTES, utf8Size } from "./bytes";
import type { ClipMode } from "./types";

export type PageKey = { origin: string; tabId: number; url: string };
export type ClipDraft = PageKey & {
  title: string;
  projectId: string;
  note: string;
  mode: ClipMode;
  markdown: { full: string; selection?: string };
  revision: number;
};
export type ClipReceipt = { clipId: string; duplicate: boolean };
export type DraftView = { draft?: ClipDraft; receipt?: ClipReceipt };

export function canClipPage(value: string): boolean {
  try {
    const url = new URL(value);
    return (url.protocol === "http:" || url.protocol === "https:")
      && !url.username && !url.password
      && url.hostname !== "chromewebstore.google.com"
      && !(url.hostname === "chrome.google.com" && url.pathname.startsWith("/webstore"));
  } catch {
    return false;
  }
}

export function record(value: unknown): Record<string, unknown> | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  // SAFETY: A runtime object check permits property access as unknown.
  return value as Record<string, unknown>;
}

export function validPageKey(value: unknown): value is PageKey {
  const key = record(value);
  return !!key && typeof key.origin === "string" && canonicalOrigin(key.origin) === key.origin
    && typeof key.tabId === "number" && Number.isSafeInteger(key.tabId) && key.tabId >= 0
    && typeof key.url === "string" && key.url.length <= MAX_SOURCE_URL_BYTES && canClipPage(key.url)
    && utf8Size(key.url) <= MAX_SOURCE_URL_BYTES;
}

export function validDraft(value: unknown): value is ClipDraft {
  const draft = record(value);
  const markdown = record(draft?.markdown);
  return !!draft && validPageKey(value)
    && typeof draft.title === "string" && utf8Size(draft.title) > 0 && utf8Size(draft.title) <= MAX_TITLE_BYTES
    && typeof draft.projectId === "string" && draft.projectId.length <= 1024
    && typeof draft.note === "string"
    && (draft.mode === "selection" || draft.mode === "full")
    && !!markdown && typeof markdown.full === "string"
    && (markdown.selection === undefined || typeof markdown.selection === "string")
    && (draft.mode !== "selection" || typeof markdown.selection === "string")
    && typeof draft.revision === "number" && Number.isSafeInteger(draft.revision) && draft.revision > 0;
}

export function activeMarkdown(draft: ClipDraft): string {
  return draft.markdown[draft.mode] ?? "";
}

export function draftSizeIssue(draft: ClipDraft): "too_large" | "note_too_large" | undefined {
  if (utf8Size(activeMarkdown(draft)) > MAX_MARKDOWN_BYTES) return "too_large";
  if (utf8Size(draft.note) > MAX_NOTE_BYTES) return "note_too_large";
}
