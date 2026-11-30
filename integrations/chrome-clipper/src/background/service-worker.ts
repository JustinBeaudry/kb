import { errorCode } from "../shared/errors";
import { record, validDraft, validPageKey } from "../shared/draft";
import type { WorkerReply } from "../shared/messages";
import { DraftStore } from "./drafts";
import { CollectorAuth, hostPermission } from "./oauth";
import { ClipperStaging } from "./stage";
import { chromeAuthStorage } from "./chrome-storage";

const auth = new CollectorAuth({
  storage: chromeAuthStorage(),
  fetch: fetch.bind(globalThis),
  permission: (origin) => chrome.permissions.contains({ origins: [hostPermission(origin)] }),
  redirect: () => chrome.identity.getRedirectURL("oauth2"),
  launch: (url) => chrome.identity.launchWebAuthFlow({ url, interactive: true }),
  now: Date.now,
});
const drafts = new DraftStore(indexedDB);
const clipping = new ClipperStaging(auth, drafts, (delay) => new Promise((resolve) => setTimeout(resolve, delay)));
const projectKey = (origin: string) => `project:${origin}`;

async function handle(input: unknown): Promise<WorkerReply> {
  const message = record(input);
  switch (message?.type) {
    case "connection":
      return { ok: true, value: await auth.view() };
    case "disconnect":
      return { ok: true, value: await auth.disconnect() };
    case "connect":
      if (typeof message.origin === "string" && (message.bearer === undefined || typeof message.bearer === "string")) {
        return { ok: true, value: await auth.connect(message.origin, message.bearer) };
      }
      break;
    case "load_draft":
      if (validPageKey(message.key) && (await auth.view()).origin === message.key.origin) {
        const key = projectKey(message.key.origin);
        const project = (await chrome.storage.local.get(key))[key];
        return { ok: true, value: { ...(await drafts.read(message.key)), projectId: typeof project === "string" ? project : undefined } };
      }
      break;
    case "save_draft":
      if (validDraft(message.draft) && (await auth.view()).origin === message.draft.origin) {
        return { ok: true, value: await drafts.save(message.draft) };
      }
      break;
    case "stage_clip":
      if (validDraft(message.draft) && (await auth.view()).origin === message.draft.origin) {
        return { ok: true, value: await clipping.submit(message.draft) };
      }
      break;
    case "remember_project": {
      const connection = await auth.view();
      if (typeof message.origin === "string" && connection.origin === message.origin
        && typeof message.projectId === "string" && connection.projects?.includes(message.projectId)) {
        await chrome.storage.local.set({ [projectKey(message.origin)]: message.projectId });
        return { ok: true, value: undefined };
      }
      break;
    }
  }
  return { ok: false, code: "invalid_input" };
}

chrome.runtime.onMessage.addListener((input: unknown, sender, respond: (value: WorkerReply) => void) => {
  if (sender.id !== chrome.runtime.id || sender.url !== chrome.runtime.getURL("popup.html")) return;
  void handle(input).then(respond, (error: unknown) => respond({ ok: false, code: errorCode(error) }));
  return true;
});
