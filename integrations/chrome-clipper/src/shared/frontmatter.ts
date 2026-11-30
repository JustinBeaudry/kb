import { stringify } from "yaml";
import { normalizeText } from "./bytes";

export function withFrontmatter(
  metadata: { title: string; source: string; author?: string; published?: string; site?: string },
  markdown: string,
  clippedAt: Date,
): string {
  const properties = Object.fromEntries(Object.entries(metadata)
    .map(([key, value]) => [key, normalizeText(value)])
    .filter(([, value]) => value));
  return `---\n${stringify({ ...properties, clipped_at: clippedAt.toISOString() }, { lineWidth: 0 })}---\n\n${normalizeText(markdown).trim()}\n`;
}
