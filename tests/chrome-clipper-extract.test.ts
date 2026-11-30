import { afterEach, beforeEach, expect, test } from "bun:test";
import { parse } from "yaml";
import { runInNewContext } from "node:vm";
import { extractFromDocument } from "../integrations/chrome-clipper/src/content/extract";
import { utf8Size } from "../integrations/chrome-clipper/src/shared/bytes";
import { mountFixtureDocument } from "../integrations/chrome-clipper/tests/dom";

const url = "https://example.com/docs/page";
const time = new Date("2026-11-30T12:00:00Z");
const html = `<!doctype html><html><head><title>Guide: "KB"</title><meta name="author" content="A # B"><base href="https://example.com/guides/"></head>
<body><main><article><h1>Field guide</h1><p>Open the <a href="intro">intro</a> for a complete explanation of safely collecting and storing useful web content.</p>
<p>Here is a practical example and the expected result. This content is long enough for the article extractor to recognize the article body.</p>
<pre><code class="language-typescript">const n = 1;</code></pre></article></main></body></html>`;

let releaseDocument: (() => void) | undefined;
beforeEach(() => { releaseDocument = mountFixtureDocument(html, url); });
afterEach(() => releaseDocument?.());

test("preserves article structure and emits parseable Obsidian metadata", () => {
  const result = extractFromDocument(document, url, undefined, time);
  if (!result.ok) throw new Error(result.code);
  const frontmatter = result.fullPageMarkdown.split("---\n")[1];
  expect(parse(frontmatter ?? "")).toMatchObject({
    title: 'Guide: "KB"',
    source: url,
    author: "A # B",
    clipped_at: time.toISOString(),
  });
  expect(result.fullPageMarkdown).toContain("[intro](https://example.com/guides/intro)");
  expect(result.fullPageMarkdown).toContain("```typescript");
});

test("defaults to short selection and keeps full-page metadata", () => {
  const doc = document;
  const selection = doc.createElement("template");
  selection.innerHTML = "<em>Short excerpt</em>";
  const result = extractFromDocument(doc, url, selection.content, time);
  if (!result.ok) throw new Error(result.code);
  expect(result.defaultMode).toBe("selection");
  expect(result.selectionMarkdown).toContain("*Short excerpt*");
  expect(result.selectionMarkdown).toContain(`source: ${url}`);
  expect(result.selectionMarkdown).not.toContain("practical example");
});

test("strips unsafe destinations and counts UTF-8 bytes", () => {
  const doc = document;
  const fragment = doc.createElement("template");
  fragment.innerHTML = '<p><a href="javascript:alert(1)">Bad</a><img src="data:image/png;base64,AA=="><img src="/image.png" alt="good">😀</p>';
  const result = extractFromDocument(doc, url, fragment.content, time);
  if (!result.ok) throw new Error(result.code);
  expect(result.selectionMarkdown).not.toContain("javascript:");
  expect(result.selectionMarkdown).not.toContain("data:image/");
  expect(result.selectionMarkdown).toContain("https://example.com/image.png");
  expect(utf8Size("😀")).toBe(4);
});

test("reports restricted browser pages without attempting extraction", () => {
  const doc = document;
  expect(extractFromDocument(doc, "chrome://extensions/")).toEqual({ ok: false, code: "unclippable_page" });
  expect(extractFromDocument(doc, "https://chromewebstore.google.com/detail/example")).toEqual({ ok: false, code: "unclippable_page" });
});

test("leaves Unicode noncharacters escaped for Chrome script injection", async () => {
  const root = new URL("../integrations/chrome-clipper/", import.meta.url);
  const build = Bun.spawn(["bun", "run", "build"], { cwd: root.pathname, stdout: "pipe", stderr: "pipe" });
  const [stderr, exitCode] = await Promise.all([new Response(build.stderr).text(), build.exited]);
  if (exitCode !== 0) throw new Error(stderr);
  const output = await Bun.file(new URL("dist/content-extract.js", root)).text();
  const isNoncharacter = (codePoint: number) => (codePoint >= 0xfdd0 && codePoint <= 0xfdef) || (codePoint & 0xffff) >= 0xfffe;
  expect(Array.from(output).some((value) => isNoncharacter(value.codePointAt(0) ?? 0))).toBe(false);
  const world = { window, document, location: document.location, DOMParser, URL, TextEncoder, TextDecoder };
  expect(runInNewContext(output, world)).toMatchObject({ ok: true, url, fullPageMarkdown: expect.stringContaining("Field guide") });
  expect(world).not.toHaveProperty("__kbClipperCapture");
});

test("uses the normalized fallback when a selected image offers a relative srcset", () => {
  const selection = document.createElement("template");
  selection.innerHTML = '<img src="/small.png" srcset="/large.png 1200w" alt="Diagram">';
  const result = extractFromDocument(document, url, selection.content, time);
  if (!result.ok) throw new Error(result.code);
  expect(result.selectionMarkdown).toContain("![Diagram](https://example.com/small.png)");
});
