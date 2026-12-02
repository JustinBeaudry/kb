import { realpathSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import { isValidNodeId } from "./map/node-id";
import { assertGenuineScopeDir } from "./path-safety";

export function isQmdOnPath(): boolean {
  return !!Bun.which("qmd");
}

export interface QmdCollection {
  name: string;
}

/**
 * Parse `qmd collection list` output into collection names. Handles the
 * block format (`kb (qmd://kb/)` followed by indented detail lines) and a
 * flat `name path` format. Headers like `Collections (3):`, indented lines,
 * and comments are skipped. Verify each root with `qmd collection show`.
 */
export function parseQmdCollectionList(output: string): QmdCollection[] {
  const collections: QmdCollection[] = [];
  for (const line of output.split("\n")) {
    const block = /^([^\s/][^/]*?)\s+\(qmd:\/\/\1\/\)(?:\s+\[excluded\])?\s*$/u.exec(line);
    if (block?.[1]) {
      collections.push({ name: block[1] });
      continue;
    }
    const flat = /^([A-Za-z0-9_.-]+)\s+(.+)$/.exec(line);
    if (flat?.[1] && flat[2] && isAbsolute(flat[2])) collections.push({ name: flat[1] });
  }
  return collections;
}

/**
 * Extract the filesystem path from `qmd collection show <name>` output
 * (the `Path:` line). Returns null when absent.
 */
export function parseQmdCollectionShow(output: string): string | null {
  const m = output.match(/^\s*Path:\s*(.+)$/m);
  return m ? m[1]!.trim() : null;
}

const QMD_SEARCH_TIMEOUT_MS = 2500;
const QMD_MAX_OUTPUT_BYTES = 1024 * 1024;

// Collection discovery and search share one deadline so an optional helper
// cannot hold up a miss for a full timeout per registered collection.
async function runQmd(args: string[], deadline: number): Promise<string | null> {
  const remaining = deadline - performance.now();
  if (remaining <= 0) return null;
  try {
    const proc = Bun.spawn(["qmd", ...args], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "ignore",
    });
    const reader = proc.stdout.getReader();
    const readOutput = async (): Promise<string | null> => {
      const decoder = new TextDecoder();
      let bytes = 0;
      let output = "";
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        bytes += value.byteLength;
        if (bytes > QMD_MAX_OUTPUT_BYTES) return null;
        output += decoder.decode(value, { stream: true });
      }
      return (await proc.exited) === 0 ? output + decoder.decode() : null;
    };
    let timer: ReturnType<typeof setTimeout> | undefined;
    const timeout = new Promise<null>((resolve) => {
      timer = setTimeout(() => resolve(null), remaining);
    });
    try {
      return await Promise.race([readOutput(), timeout]);
    } finally {
      clearTimeout(timer);
      // Close our pipe even if a grandchild inherited it after QMD exited.
      if (proc.exitCode === null) proc.kill("SIGKILL");
      await reader.cancel().catch(() => {});
      proc.unref();
    }
  } catch {
    return null;
  }
}

// The canonical root prevents a collection for another vault, or one covering
// raw files and sessions as well as wiki pages, from receiving a search query.
async function wikiCollections(vaultPath: string, deadline: number, firstOnly = false): Promise<string[]> {
  if (!isQmdOnPath()) return [];
  let wikiRoot: string;
  try {
    const wiki = join(vaultPath, "wiki");
    assertGenuineScopeDir(wiki, vaultPath);
    wikiRoot = realpathSync(wiki);
  } catch {
    return [];
  }
  const listing = await runQmd(["collection", "list"], deadline);
  if (listing === null) return [];
  const matches: string[] = [];
  let discoveryDeadline = deadline;
  for (const { name } of parseQmdCollectionList(listing)) {
    if (performance.now() >= discoveryDeadline) break;
    const details = await runQmd(["collection", "show", "--", name], discoveryDeadline);
    if (!details) continue;
    const root = parseQmdCollectionShow(details);
    if (!root || !isAbsolute(root)) continue;
    try {
      if (realpathSync(root) !== wikiRoot) continue;
    } catch {
      // The collection directory may have moved since it was registered.
      continue;
    }
    matches.push(name);
    if (firstOnly) break;
    if (matches.length === 1) {
      // Other registrations can cover different masks under this root. Give
      // the search half the remaining time even if a later lookup stalls.
      discoveryDeadline = (performance.now() + deadline) / 2;
    }
  }
  return matches;
}

/** Whether the active vault’s wiki directory has its own QMD collection. */
export async function isVaultRegistered(vaultPath: string): Promise<boolean> {
  return (await wikiCollections(vaultPath, performance.now() + QMD_SEARCH_TIMEOUT_MS, true)).length > 0;
}

/** Only structured file identifiers from the requested collection become hints. */
export function parseQmdOutput(output: string, collections: readonly string[], topK = 5): string[] {
  let rows: unknown;
  try {
    rows = JSON.parse(output);
  } catch {
    return [];
  }
  if (!Array.isArray(rows)) return [];
  const allowed = new Set(collections);
  const pages = new Set<string>();
  for (const row of rows) {
    if (typeof row?.file !== "string") continue;
    const file = /^qmd:\/\/([^/]+)\/(.+)$/.exec(row.file);
    if (!file?.[1] || !allowed.has(file[1])) continue;
    const id = `wiki/${file[2]}`;
    if (!id.endsWith(".md") || !isValidNodeId(id)) continue;
    pages.add(id);
    if (pages.size >= topK) break;
  }
  return [...pages];
}

export async function qmdSearchHints(vaultPath: string, query: string, topK = 5): Promise<string[] | null> {
  const deadline = performance.now() + QMD_SEARCH_TIMEOUT_MS;
  const names = await wikiCollections(vaultPath, deadline);
  if (names.length === 0) return null;
  const selectors = names.map(name => `--collection=${name}`);
  const output = await runQmd(["search", ...selectors, "-n", String(topK), "--json", "--", query], deadline);
  return output === null ? null : parseQmdOutput(output, names, topK);
}

export const QMD_INSTALL_HINT = `Optional ranked keyword search for a curated wiki:

  npm install -g @tobilu/qmd
  qmd collection add "<vault-path>/wiki" --name kb-wiki --mask "**/*.md"

Choose a distinct collection name for each vault. See https://github.com/tobi/qmd.`;
