import { cp, mkdir } from "node:fs/promises";
import { resolve } from "node:path";

const root = resolve(import.meta.dir, "..");
const dist = resolve(root, "dist");
await mkdir(dist, { recursive: true });

const content = await Bun.build({
  entrypoints: [resolve(root, "src/content/capture.ts")],
  target: "browser",
  format: "iife",
  minify: true,
});
if (!content.success || content.outputs.length !== 1 || !content.outputs[0]) {
  throw new AggregateError(content.logs, "Unable to build clip extraction");
}
// Bun writes the noncharacter in Defuddle's generated regex as a literal.
// Chrome requires an escaped code unit in injected scripts.
const script = (await content.outputs[0].text()).replaceAll("\uFFFF", "\\uFFFF");
// executeScript returns the value of the last expression in the file.
await Bun.write(resolve(dist, "content-extract.js"), script + "\n(() => { const result = globalThis.__kbClipperCapture; delete globalThis.__kbClipperCapture; return result; })();\n");

const ui = await Bun.build({
  entrypoints: [resolve(root, "src/background/service-worker.ts"), resolve(root, "src/popup/popup.ts")],
  target: "browser",
  format: "esm",
  naming: "[name].js",
  outdir: dist,
  minify: true,
});
if (!ui.success) throw new AggregateError(ui.logs, "Unable to build clipper UI");

await Promise.all([
  cp(resolve(root, "manifest.json"), resolve(dist, "manifest.json")),
  cp(resolve(root, "public/icons"), resolve(dist, "icons"), { recursive: true }),
  cp(resolve(root, "src/popup/popup.html"), resolve(dist, "popup.html")),
  cp(resolve(root, "src/popup/popup.css"), resolve(dist, "popup.css")),
]);
