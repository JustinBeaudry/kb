import { canonicalOrigin } from "@beaudry/kb-client";
import type { ConnectionView } from "../background/oauth";
import { hostPermission } from "../background/oauth";
import { MAX_MARKDOWN_BYTES, utf8Size } from "../shared/bytes";
import { activeMarkdown, canClipPage, draftSizeIssue, record, type ClipDraft, type ClipReceipt, type DraftView } from "../shared/draft";
import { ClipperError, errorCode } from "../shared/errors";
import type { Message, Reply } from "../shared/messages";
import type { CaptureResult, ClipMode } from "../shared/types";

function element<T extends HTMLElement>(id: string): T {
  const node = document.getElementById(id);
  if (!node) throw new Error("Missing popup control " + id);
  // SAFETY: popup.html defines the element type at each stable control ID.
  return node as T;
}

const ui = {
  status: element("status"),
  connection: element("connection"),
  connect: element<HTMLFormElement>("connect"),
  bearerForm: element<HTMLFormElement>("connect-with-bearer"),
  origin: element<HTMLInputElement>("origin"),
  bearer: element<HTMLInputElement>("bearer"),
  signIn: element<HTMLButtonElement>("sign-in"),
  connectBearer: element<HTMLButtonElement>("connect-bearer"),
  disconnect: element<HTMLButtonElement>("disconnect"),
  form: element<HTMLFormElement>("clip"),
  title: element("page-title"),
  mode: element("mode"),
  selection: element<HTMLButtonElement>("selection"),
  full: element<HTMLButtonElement>("full"),
  project: element<HTMLSelectElement>("project"),
  note: element<HTMLInputElement>("note"),
  markdown: element<HTMLTextAreaElement>("markdown"),
  bytes: element<HTMLOutputElement>("clip-bytes"),
  draftStatus: element("draft-status"),
  submit: element<HTMLButtonElement>("submit-clip"),
};

const instructions: Record<string, string> = {
  invalid_origin: "Enter an HTTPS KB origin or a loopback address for local development.",
  invalid_bearer: "Enter a 64-character enrolled collector token for a loopback KB origin.",
  permission_required: "Allow access to this KB origin, then try again.",
  reauth_required: "Sign in to remote KB again. Saved edits will return after sign-in.",
  missing_capability: "Approve a collector grant with policy:read, status:read, and artifacts:write.",
  no_projects_granted: "Ask the KB owner to approve at least one project, then sign in again.",
  unclippable_page: "This browser page cannot be clipped.",
  empty_extraction: "No article text was found in this page. Select text on the page and open the clipper again.",
  forbidden: "This project or page is excluded by the grant or capture policy.",
  deleted: "This source was removed from KB. It cannot be staged again.",
  too_large: "Trim the Markdown to 8 MiB or less.",
  policy_size_limit: "Trim the Markdown to your project's capture policy limit.",
  note_too_large: "Shorten the ingestion note to 16 KiB or less.",
  policy_required: "Ask the KB owner to initialize capture policy for this project.",
  policy_paused: "Capture is paused for this project. Ask the KB owner to resume it.",
  stale: "The capture policy changed. Check the project and try again.",
  invalid_input: "Choose a project and enter some Markdown before clipping.",
  draft_changed: "The draft changed. Clip the newest version.",
  draft_storage: "Draft could not be saved. Keep this popup open and try again.",
  rate_limited: "KB is receiving too many requests. Wait a moment and try again.",
  timeout: "KB took too long to respond. You can retry this draft.",
  network: "Could not reach KB. Check the connection and try again.",
  unavailable: "KB is unavailable. Try again when the connection is restored.",
};

const AWAITING_APPROVAL = "On your KB host, run the kb-admin command shown on the approval page, with PROJECT replaced by the project to clip into.";

let draft: ClipDraft | undefined;
let submitting = false;
let completedRevision: number | undefined;
let connectionAttempt = false;
let connectionPoll: number | undefined;

function showStatus(text: string, error = false): void {
  ui.status.textContent = text;
  ui.status.dataset.error = String(error);
}

function showError(code: string): void {
  showStatus(instructions[code] ?? instructions.unavailable ?? "", true);
}

async function send<T>(message: Message): Promise<T> {
  let reply: Reply<T> | undefined;
  try {
    // SAFETY: The background worker uses the paired response type for each message.
    reply = await chrome.runtime.sendMessage(message) as Reply<T> | undefined;
  } catch {
    throw new ClipperError("unavailable");
  }
  if (!reply?.ok) throw new ClipperError(reply?.code ?? "unavailable");
  return reply.value;
}

function canCapture(value: unknown): value is Extract<CaptureResult, { ok: true }> {
  const result = record(value);
  return !!result && result.ok === true && typeof result.title === "string" && typeof result.url === "string"
    && (result.defaultMode === "selection" || result.defaultMode === "full")
    && (result.selectionMarkdown === undefined || typeof result.selectionMarkdown === "string")
    && typeof result.fullPageMarkdown === "string";
}

async function activePage(): Promise<{ tabId: number; url: string }> {
  const [tab] = await chrome.tabs.query({ active: true, currentWindow: true });
  if (typeof tab?.id !== "number" || !tab.url || !canClipPage(tab.url)) throw new ClipperError("unclippable_page");
  return { tabId: tab.id, url: tab.url };
}

async function extractPage(tabId: number, url: string): Promise<Extract<CaptureResult, { ok: true }>> {
  let injection: chrome.scripting.InjectionResult<unknown> | undefined;
  try {
    [injection] = await chrome.scripting.executeScript({
      world: "ISOLATED", target: { tabId, frameIds: [0] }, files: ["content-extract.js"],
    });
  } catch {
    throw new ClipperError("unclippable_page");
  }
  const result = injection?.result;
  if (!injection || injection.frameId !== 0 || !injection.documentId) throw new ClipperError("unclippable_page");
  if (!canCapture(result)) throw new ClipperError(record(result)?.code === "unclippable_page" ? "unclippable_page" : "empty_extraction");
  if (result.url !== url || (await chrome.tabs.get(tabId)).url !== url) throw new ClipperError("unclippable_page");
  return result;
}

function refreshForm(): void {
  if (!draft) return;
  ui.markdown.value = activeMarkdown(draft);
  ui.note.value = draft.note;
  ui.project.value = draft.projectId;
  ui.mode.hidden = draft.markdown.selection === undefined;
  ui.selection.setAttribute("aria-pressed", String(draft.mode === "selection"));
  ui.full.setAttribute("aria-pressed", String(draft.mode === "full"));
  refreshLimits();
}

function refreshLimits(): void {
  if (!draft) return;
  const markdown = activeMarkdown(draft);
  const bytes = utf8Size(markdown);
  const issue = draftSizeIssue(draft);
  const used = bytes < 1024 ? `${bytes} B` : `${(bytes / 1024).toFixed(1)} KiB`;
  ui.bytes.textContent = issue ? instructions[issue] ?? "" : `${used} / ${MAX_MARKDOWN_BYTES / (1024 * 1024)} MiB`;
  ui.bytes.dataset.error = String(!!issue);
  ui.submit.disabled = submitting || draft.revision === completedRevision || !!issue || !markdown.trim() || !draft.projectId;
}

function showReceipt(receipt: ClipReceipt): void {
  showStatus(receipt.duplicate ? "Already queued in KB." : "Clipped to KB.");
}

async function initializeClip(origin: string, projects: string[]): Promise<void> {
  const { tabId, url } = await activePage();
  completedRevision = undefined;
  const key = { origin, tabId, url };
  const stored = await send<DraftView & { projectId?: string }>({ type: "load_draft", key });
  const projectId = [stored.draft?.projectId, stored.projectId, projects[0]]
    .find((project) => project !== undefined && projects.includes(project)) ?? "";
  if (stored.draft) {
    draft = { ...stored.draft, projectId };
  } else {
    const page = await extractPage(tabId, url);
    draft = {
      ...key, projectId, title: page.title, note: "", revision: Date.now(),
      mode: page.defaultMode, markdown: { full: page.fullPageMarkdown, selection: page.selectionMarkdown },
    };
  }
  ui.project.replaceChildren(...projects.map((project) => new Option(project, project)));
  ui.title.textContent = draft.title;
  refreshForm();
  ui.draftStatus.hidden = true;
  ui.form.hidden = false;
  if (!stored.draft) void persist(draft);
  if (stored.receipt && !stored.draft) showReceipt(stored.receipt);
  else showStatus("");
}

async function refreshConnection(): Promise<void> {
  if (connectionPoll !== undefined) window.clearTimeout(connectionPoll);
  try {
    const state = await send<ConnectionView>({ type: "connection" });
    const connected = state.phase === "connected" && state.origin && state.projects?.length;
    ui.disconnect.hidden = state.phase === "disconnected";
    ui.connection.hidden = !!connected;
    ui.form.hidden = true;
    const waiting = state.phase === "connecting";
    ui.signIn.disabled = waiting;
    ui.connectBearer.disabled = waiting;
    if (connected && state.origin && state.projects) {
      await initializeClip(state.origin, state.projects);
      return;
    }
    if (state.origin) ui.origin.value = state.origin;
    if (waiting) {
      showStatus(AWAITING_APPROVAL);
      connectionPoll = window.setTimeout(() => void refreshConnection(), 1_000);
    } else if (state.code) showError(state.code);
    else showStatus("");
  } catch (error) {
    showError(errorCode(error));
  }
}

async function connect(useBearer: boolean): Promise<void> {
  if (connectionAttempt) return;
  const origin = canonicalOrigin(ui.origin.value.trim());
  if (!origin) { showError("invalid_origin"); return; }
  const bearer = useBearer ? ui.bearer.value.trim() : undefined;
  if (useBearer && (!bearer || !/^[a-f0-9]{64}$/.test(bearer)
    || !["127.0.0.1", "[::1]"].includes(new URL(origin).hostname))) {
    showError("invalid_bearer");
    return;
  }
  connectionAttempt = true;
  try {
    if (!await chrome.permissions.request({ origins: [hostPermission(origin)] })) throw new ClipperError("permission_required");
    showStatus(useBearer ? "Checking the collector grant…" : AWAITING_APPROVAL);
    await send<ConnectionView>({ type: "connect", origin, bearer });
    if (useBearer) ui.bearer.value = "";
    await refreshConnection();
  } catch (error) {
    showError(errorCode(error));
  } finally {
    connectionAttempt = false;
  }
}

async function persist(snapshot: ClipDraft): Promise<void> {
  try {
    const saved = await send<boolean>({ type: "save_draft", draft: snapshot });
    if (!saved) throw new ClipperError("draft_storage");
    if (draft === snapshot) ui.draftStatus.hidden = true;
  } catch {
    if (draft !== snapshot) return;
    ui.draftStatus.textContent = instructions.draft_storage ?? "";
    ui.draftStatus.dataset.error = "true";
    ui.draftStatus.hidden = false;
  }
}

function save(changes: Partial<Pick<ClipDraft, "note" | "projectId" | "markdown" | "mode">>): void {
  if (!draft) return;
  draft = { ...draft, ...changes, revision: Math.max(Date.now(), draft.revision + 1) };
  void persist(draft);
  refreshLimits();
}

function changeMode(mode: ClipMode): void {
  if (!draft || draft.markdown[mode] === undefined || draft.mode === mode) return;
  save({ mode });
  refreshForm();
}

async function submit(): Promise<void> {
  if (!draft || ui.submit.disabled) return;
  const submitted = draft;
  submitting = true;
  refreshLimits();
  showStatus("Staging clip…");
  try {
    const receipt = await send<ClipReceipt>({ type: "stage_clip", draft: submitted });
    completedRevision = submitted.revision;
    showReceipt(receipt);
  } catch (error) {
    const code = errorCode(error);
    if (code === "reauth_required") {
      ui.connection.hidden = false;
      ui.origin.value = submitted.origin;
    }
    showError(code);
  } finally {
    submitting = false;
    refreshLimits();
  }
}

ui.connect.addEventListener("submit", (event) => { event.preventDefault(); void connect(false); });
ui.bearerForm.addEventListener("submit", (event) => { event.preventDefault(); void connect(true); });
ui.disconnect.addEventListener("click", async () => {
  try {
    await send({ type: "disconnect" });
    draft = undefined;
    await refreshConnection();
  } catch (error) {
    showError(errorCode(error));
  }
});
ui.markdown.addEventListener("input", () => {
  if (draft) save({ markdown: { ...draft.markdown, [draft.mode]: ui.markdown.value } });
});
ui.note.addEventListener("input", () => save({ note: ui.note.value }));
ui.project.addEventListener("change", () => {
  if (!draft) return;
  save({ projectId: ui.project.value });
  void send({ type: "remember_project", origin: draft.origin, projectId: ui.project.value }).catch(() => {});
});
ui.selection.addEventListener("click", () => changeMode("selection"));
ui.full.addEventListener("click", () => changeMode("full"));
ui.form.addEventListener("submit", (event) => { event.preventDefault(); void submit(); });
document.addEventListener("keydown", (event) => {
  if ((event.metaKey || event.ctrlKey) && event.key === "Enter" && !ui.form.hidden) {
    event.preventDefault();
    void submit();
  }
});

void refreshConnection();
