import { join } from "node:path";
import { byteLength } from "../bytes";
import { readWikiFileNoFollow } from "../wiki-read";

const POINTER_BUDGET = 500;
const MAX_CATEGORIES = 8;
const HEADING_RE = /^##\s+(.+?)\s*$/gm;

function extractCategories(indexMd: string): string[] {
  const out: string[] = [];
  const matches = indexMd.matchAll(HEADING_RE);
  for (const m of matches) {
    const name = m[1]?.trim();
    if (name) out.push(name);
  }
  return out;
}

export interface PointerInput {
  vaultPath: string;
  /** Optional one-line nudge, reserved inside POINTER_BUDGET before topic fitting. */
  nudge?: string | null;
}

export function buildPointerPayload({ vaultPath, nudge }: PointerInput): string {
  const categories = extractCategories(readWikiFileNoFollow(join(vaultPath, "index.md")) ?? "");

  const header =
    "## KB Vault\n" +
    "Use workspace files for current behavior. For saved decisions, search a literal or read a short passage only if " +
    "you know the selected vault's wiki/, the host confines native reads and symlink targets to it, " +
    "and vault policy explicitly permits unlogged reads. Otherwise use kb get or kb recall. " +
    "Use kb map for related headings. Cite source lines. Raw/session reads need approval through KB.";

  // The nudge is reserved before topic fitting: topics shrink to make room so
  // the payload keeps the POINTER_BUDGET invariant.
  const suffix = nudge ? `\n${nudge}` : "";

  if (categories.length === 0) return `${header}${suffix}`;

  let rendered = `${header}${suffix}`;
  for (let n = Math.min(categories.length, MAX_CATEGORIES); n >= 1; n--) {
    const topics = categories.slice(0, n).join(", ");
    const candidate = `${header}\n\nTopics: ${topics}.${suffix}`;
    if (byteLength(candidate) <= POINTER_BUDGET) {
      rendered = candidate;
      break;
    }
  }

  return rendered;
}
