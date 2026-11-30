import Defuddle, { createMarkdownContent } from "defuddle/full";
import { withFrontmatter } from "../shared/frontmatter";
import { MAX_SOURCE_URL_BYTES, MAX_TITLE_BYTES, normalizeText, utf8Size } from "../shared/bytes";
import type { CaptureResult } from "../shared/types";
import { canClipPage } from "../shared/draft";

function sanitizeMarkup(doc: Document, input: string | DocumentFragment, base: string): string {
  const template = doc.createElement("template");
  if (typeof input === "string") template.innerHTML = input;
  else template.content.append(input.cloneNode(true));

  for (const element of template.content.querySelectorAll("script, style, iframe, object, embed, form, svg, video, audio")) {
    element.remove();
  }
  // Markdown uses the validated fallback rather than browser-specific image candidates.
  for (const element of template.content.querySelectorAll("[srcset]")) {
    element.removeAttribute("srcset");
  }
  for (const element of template.content.querySelectorAll("a[href], img[src]")) {
    const attribute = element.tagName === "A" ? "href" : "src";
    const destination = element.getAttribute(attribute);
    let safe: string | undefined;
    try {
      if (destination?.trim()) {
        const url = new URL(destination, base);
        if (["http:", "https:"].includes(url.protocol)) safe = url.href;
      }
    } catch {
      // Invalid destinations are discarded with active and inline-data URLs.
    }
    if (safe) element.setAttribute(attribute, safe);
    else if (attribute === "href") element.removeAttribute(attribute);
    else element.remove();
  }
  return template.innerHTML;
}

function shortenTitle(value: string): string {
  const bytes = new TextEncoder().encode(normalizeText(value));
  if (bytes.length <= MAX_TITLE_BYTES) return normalizeText(value);
  // Streaming decode drops the incomplete final code point of this byte prefix.
  return new TextDecoder().decode(bytes.subarray(0, MAX_TITLE_BYTES), { stream: true }).trim();
}

export function extractFromDocument(
  doc: Document,
  url: string,
  selection?: DocumentFragment,
  time = new Date(),
): CaptureResult {
  if (!canClipPage(url) || utf8Size(url) > MAX_SOURCE_URL_BYTES) return { ok: false, code: "unclippable_page" };

  try {
    // Defuddle parses the live document synchronously, cloning it before cleanup.
    const article = new Defuddle(doc, { url, useAsync: false, removeSmallImages: false }).parse();
    const base = doc.baseURI || url;
    const full = createMarkdownContent(sanitizeMarkup(doc, article.content, base), base).trim();
    const excerpt = selection
      ? createMarkdownContent(sanitizeMarkup(doc, selection, base), base).trim()
      : "";
    if (!full && !excerpt) return { ok: false, code: "empty_extraction" };

    const title = shortenTitle(article.title.trim() || doc.title.trim() || new URL(url).hostname);
    const metadata = {
      title,
      source: url,
      author: article.author,
      published: article.published,
      site: article.site,
    };
    return {
      ok: true,
      title,
      url,
      defaultMode: excerpt ? "selection" : "full",
      selectionMarkdown: excerpt ? withFrontmatter(metadata, excerpt, time) : undefined,
      fullPageMarkdown: full ? withFrontmatter(metadata, full, time) : "",
    };
  } catch {
    return { ok: false, code: "empty_extraction" };
  }
}
