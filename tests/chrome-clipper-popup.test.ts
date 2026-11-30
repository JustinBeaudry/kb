import { expect, test } from "bun:test";
import { DraftStore } from "../integrations/chrome-clipper/src/background/drafts";
import { draftSizeIssue, type ClipDraft } from "../integrations/chrome-clipper/src/shared/draft";
import { indexedDB } from "../integrations/chrome-clipper/tests/dom";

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
