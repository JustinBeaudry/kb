import { expect, test } from "bun:test";
import { runInNewContext } from "node:vm";
import { DraftStore } from "../integrations/chrome-clipper/src/background/drafts";
import { draftSizeIssue, type ClipDraft } from "../integrations/chrome-clipper/src/shared/draft";
import { indexedDB, mountFixtureDocument } from "../integrations/chrome-clipper/tests/dom";
import type { ConnectionView } from "../integrations/chrome-clipper/src/background/oauth";
import type { Message, WorkerReply } from "../integrations/chrome-clipper/src/shared/messages";

const origin = "https://kb.example.com";
const initial: ClipDraft = {
  origin, tabId: 1, url: "https://source.example/page", title: "Field guide",
  projectId: "demo", note: "", markdown: { full: "# Full page", selection: "Selected line" },
  mode: "selection", revision: 1,
};

test("keeps two independent near-limit drafts and restores edited Markdown after reopening", async () => {
  const name = "drafts-" + crypto.randomUUID();
  const first = new DraftStore(indexedDB, name);
  const markdown = "a".repeat(8 * 1024 * 1024 - 1);
  const other = { ...initial, tabId: 2, mode: "full" as const, markdown: { full: markdown } };
  const edited = { ...initial, markdown: { full: markdown, selection: "Edited selection" }, note: "Keep this" };
  await Promise.all([first.save(edited), first.save(other)]);
  const reopened = new DraftStore(indexedDB, name);
  expect((await reopened.read(initial)).draft).toEqual(edited);
  expect((await reopened.read(other)).draft).toEqual(other);
  expect((await reopened.read({ ...initial, origin: "https://new.example.com" })).draft).toBeUndefined();
});

test("a late stage receipt clears only the submitted revision", async () => {
  const store = new DraftStore(indexedDB, "drafts-" + crypto.randomUUID());
  const latest = { ...initial, note: "New edits", revision: 2 };
  await store.save(initial);
  await store.save(latest);
  expect(await store.save(initial)).toBe(false);
  const receipt = { clipId: "clip-1", duplicate: false };
  await store.completed(initial, receipt);
  expect(await store.read(initial)).toEqual({ draft: latest, receipt });
  await store.completed(latest, { clipId: "clip-2", duplicate: true });
  expect(await store.read(initial)).toEqual({ receipt: { clipId: "clip-2", duplicate: true } });
});

test("rejects too-large UTF-8 Markdown or ingestion notes before staging", () => {
  const overflowing = { ...initial, markdown: { full: "page", selection: "😀".repeat(2 * 1024 * 1024) + "x" } };
  expect(draftSizeIssue(overflowing)).toBe("too_large");
  expect(draftSizeIssue({ ...initial, note: "😀".repeat(4097) })).toBe("note_too_large");
  expect(draftSizeIssue(initial)).toBeUndefined();
});

const popupRoot = new URL("../integrations/chrome-clipper/src/popup/", import.meta.url);
let popupSource: Promise<string> | undefined;

function bundledPopup(): Promise<string> {
  return popupSource ??= Bun.build({
    entrypoints: [new URL("popup.ts", popupRoot).pathname],
    target: "browser",
    format: "iife",
  }).then(async (build) => {
    if (!build.success || !build.outputs[0]) throw new Error("Could not bundle the popup fixture");
    return build.outputs[0].text();
  });
}

async function waitForPopup(condition: () => boolean): Promise<void> {
  for (let attempt = 0; attempt < 200; attempt++) {
    if (condition()) return;
    await Bun.sleep(10);
  }
  throw new Error("Popup did not reach the expected state");
}

async function mountPopup(phase: ConnectionView["phase"], saveSucceeds = true) {
  const [source, html] = await Promise.all([bundledPopup(), Bun.file(new URL("popup.html", popupRoot)).text()]);
  const release = mountFixtureDocument(html);
  const messages: Message[] = [];
  let draft: ClipDraft | undefined;
  let currentPhase = phase;
  const chrome = {
    runtime: { async sendMessage(message: Message): Promise<WorkerReply> {
      messages.push(message);
      switch (message.type) {
        case "connection":
          return { ok: true, value: { phase: currentPhase, origin: initial.origin, projects: [initial.projectId] } };
        case "load_draft":
          return { ok: true, value: { draft } };
        case "save_draft":
          if (saveSucceeds) draft = message.draft;
          return { ok: true, value: saveSucceeds };
        case "stage_clip":
          return { ok: false, code: "reauth_required" };
        case "connect":
          currentPhase = "connected";
          return { ok: true, value: { phase: currentPhase } };
        default:
          return { ok: true, value: undefined };
      }
    } },
    tabs: {
      query: async () => [{ id: initial.tabId, url: initial.url }],
      get: async () => ({ url: initial.url }),
    },
    permissions: { request: async () => true },
    scripting: { executeScript: async () => [{
      frameId: 0,
      documentId: "document",
      result: { ok: true, title: initial.title, url: initial.url, defaultMode: "selection", selectionMarkdown: initial.markdown.selection, fullPageMarkdown: initial.markdown.full },
    }] },
  };
  try {
    // Happy DOM exposes the option element but omits the browser Option constructor.
    const popupDocument = document;
    function Option(label: string, value: string): HTMLOptionElement {
      const option = popupDocument.createElement("option");
      option.textContent = label;
      option.value = value;
      return option;
    }
    runInNewContext(source, { window, document: popupDocument, Option, URL, TextEncoder, chrome });
  } catch (error) {
    release();
    throw error;
  }
  return {
    release, messages, get draft() { return draft; },
    connect: () => { currentPhase = "connected"; },
  };
}

test("the bearer input submits through its own form and leaves OAuth separate", async () => {
  const popup = await mountPopup("disconnected");
  try {
    const origin = document.querySelector<HTMLInputElement>("#origin")!;
    const bearer = document.querySelector<HTMLInputElement>("#bearer")!;
    const token = "a".repeat(64);
    expect(bearer.form?.id).toBe("connect-with-bearer");
    origin.value = "http://127.0.0.1:8080";
    bearer.value = token;
    bearer.form?.requestSubmit();
    await waitForPopup(() => popup.messages.some((message) => message.type === "connect"));
    expect(popup.messages.find((message) => message.type === "connect")).toMatchObject({
      origin: "http://127.0.0.1:8080", bearer: token,
    });
  } finally {
    popup.release();
  }
});

test("saves the initial capture before any edits", async () => {
  const popup = await mountPopup("connected");
  try {
    await waitForPopup(() => !document.querySelector<HTMLFormElement>("#clip")!.hidden);
    expect(popup.draft).toMatchObject({ mode: initial.mode, markdown: initial.markdown });
  } finally {
    popup.release();
  }
});

test("reports a failure to save the initial capture while keeping it editable", async () => {
  const popup = await mountPopup("connected", false);
  try {
    const status = document.querySelector<HTMLElement>("#draft-status")!;
    await waitForPopup(() => !document.querySelector<HTMLFormElement>("#clip")!.hidden);
    await waitForPopup(() => !status.hidden);
    expect(status.textContent).toContain("Draft could not be saved.");
    expect(document.querySelector<HTMLTextAreaElement>("#markdown")!.value).toBe("Selected line");
  } finally {
    popup.release();
  }
});

test("reenables both sign-in buttons if staging requires reauthentication after polling", async () => {
  const popup = await mountPopup("connecting");
  try {
    const signIn = document.querySelector<HTMLButtonElement>("#sign-in")!;
    const bearer = document.querySelector<HTMLButtonElement>("#connect-bearer")!;
    await waitForPopup(() => signIn.disabled && bearer.disabled);
    popup.connect();
    const clip = document.querySelector<HTMLFormElement>("#clip")!;
    await waitForPopup(() => !clip.hidden);
    clip.requestSubmit();
    await waitForPopup(() => document.querySelector("#status")!.textContent!.includes("Sign in to remote KB again"));
    expect(signIn.disabled).toBe(false);
    expect(bearer.disabled).toBe(false);
  } finally {
    popup.release();
  }
}, 10_000);

test("the sign-in screen explains what KB is and how to enroll, with links that open in a new tab", async () => {
  const popup = await mountPopup("disconnected");
  try {
    const connection = document.querySelector<HTMLElement>("#connection")!;
    await waitForPopup(() => !connection.hidden);
    const links = new Map([...connection.querySelectorAll<HTMLAnchorElement>("a")].map((link) => [link.getAttribute("href"), link]));
    for (const href of [
      "https://justinbeaudry.com/kb/",
      "https://justinbeaudry.com/kb/#clipper",
      "https://github.com/JustinBeaudry/kb#deploy-on-railway",
      "https://github.com/JustinBeaudry/kb/tree/main/integrations/chrome-clipper#connect-to-kb",
    ]) {
      const link = links.get(href);
      expect(link, href).toBeDefined();
      expect(link!.target).toBe("_blank");
      expect(link!.rel).toContain("noopener");
    }
    const steps = [...connection.querySelectorAll("ol li")].map((step) => step.textContent);
    expect(steps).toHaveLength(4);
    expect(steps[2]).toContain("kb-admin oauth-approve");
  } finally {
    popup.release();
  }
});

test("while waiting for approval the status says to run the kb-admin command on the KB host", async () => {
  const popup = await mountPopup("connecting");
  try {
    const status = document.querySelector<HTMLElement>("#status")!;
    await waitForPopup(() => status.textContent!.includes("kb-admin"));
    expect(status.textContent).toContain("KB host");
  } finally {
    popup.release();
  }
});

test("starting OAuth sign-in tells the user to run the kb-admin command with their project", async () => {
  const popup = await mountPopup("disconnected");
  try {
    const status = document.querySelector<HTMLElement>("#status")!;
    const seen: string[] = [];
    new window.MutationObserver((records) => {
      for (const record of records) for (const node of record.addedNodes) seen.push(node.textContent ?? "");
    }).observe(status, { childList: true });
    document.querySelector<HTMLInputElement>("#origin")!.value = origin;
    document.querySelector<HTMLFormElement>("#connect")!.requestSubmit();
    await waitForPopup(() => popup.messages.some((message) => message.type === "connect"));
    expect(seen.some((text) => text.includes("kb-admin") && text.includes("PROJECT"))).toBe(true);
  } finally {
    popup.release();
  }
});
