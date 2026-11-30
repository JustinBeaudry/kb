import type { ConnectionView } from "../background/oauth";
import type { ClipDraft, ClipReceipt, DraftView, PageKey } from "./draft";

export type Message =
  | { type: "connection" | "disconnect" }
  | { type: "connect"; origin: string; bearer?: string }
  | { type: "load_draft"; key: PageKey }
  | { type: "save_draft" | "stage_clip"; draft: ClipDraft }
  | { type: "remember_project"; origin: string; projectId: string };

export type Reply<T> = { ok: true; value: T } | { ok: false; code: string };
export type WorkerReply =
  | Reply<ConnectionView | DraftView & { projectId?: string } | ClipReceipt | boolean | undefined>;
