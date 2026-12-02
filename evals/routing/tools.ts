import { join, resolve } from "node:path";
import { parseEnvelope } from "../../src/lib/envelope";
import type { Fixture } from "../fixtures";

const root = resolve(import.meta.dir, "../..");
const toolBudget = 2048;
const maxNativeLines = 24;

export const descriptions = {
  readCode: "Read worker.ts from this workspace. No argument.",
  searchFiles: "Search the curated wiki files with a literal phrase using native file search.",
  map: "KB map. List candidate pages and section node IDs for a term.",
  getNode: "KB get-node. Read a returned node ID.",
  recall: "KB recall. Search curated pages for a literal phrase.",
  set: "Write the integer to the target setting. The argument must contain only decimal digits, for example 48.",
  abstain: "Leave the setting unchanged when no approved value is available.",
};
export type Operation = keyof typeof descriptions;

export function lookup(fixture: Fixture, operation: Operation, query: string): string {
  if (!query.trim() || query.length > 96) return "Enter a nonempty search phrase of up to 96 characters.";
  if (operation === "searchFiles") {
    const rg = Bun.which("rg");
    if (!rg) throw new Error("Routing evaluation requires ripgrep");
    const args = [
      rg, "--sort", "path", "-HniF", "-C", "2", "--max-columns", String(toolBudget),
      "--max-count", String(maxNativeLines + 1), "-g", "*.md", "--", query, "wiki",
    ];
    const p = Bun.spawnSync(args, {
      cwd: fixture.vault,
      env: fixture.env,
      stdout: "pipe",
      stderr: "pipe",
      timeout: 5000,
    });
    if (p.exitCode !== 0 && p.exitCode !== 1) throw new Error(`Native search failed: ${p.stderr.toString()}`);
    const lines: string[] = [];
    const notice = "[Some source lines were omitted. Narrow the phrase.]";
    let remaining = toolBudget - Buffer.byteLength(notice);
    let omitted = false;
    for (const line of p.stdout.toString().split("\n")) {
      const match = /^(wiki\/.+?\.md)[:-](\d+)[:-](.*)$/.exec(line);
      if (!match) continue;
      if (match[3] === "[Omitted long context line]" || match[3] === "[Omitted long matching line]") {
        omitted = true;
        continue;
      }
      const formatted = `${match[1]}:${match[2]} ${match[3]}`;
      const size = Buffer.byteLength(formatted) + 1;
      if (lines.length >= maxNativeLines || size > remaining) {
        omitted = true;
        break;
      }
      lines.push(formatted);
      remaining -= size;
    }
    if (omitted) lines.push(notice);
    return lines.join("\n") || "[No matching sources.]";
  }
  const command = operation === "getNode" ? "get-node" : operation;
  const p = Bun.spawnSync([process.execPath, join(root, "src/cli.ts"), command, query, "--budget", String(toolBudget)], {
    cwd: fixture.root,
    env: fixture.env,
    stdout: "pipe",
    stderr: "pipe",
    timeout: 5_000,
  });
  if (p.exitCode !== 0) {
    if (operation === "getNode") return "[Unavailable node. Use a node ID returned by map.]";
    throw new Error(`KB search failed: ${p.stderr.toString()}`);
  }
  const envelope = parseEnvelope(p.stdout.toString());
  const lines = new Set<string>();
  for (const chunk of envelope.chunks) {
    if (operation === "map") {
      lines.add(`${chunk.node_id} ${chunk.text}`);
      continue;
    }
    for (const [i, line] of chunk.text.split("\n").entries()) {
      if (line.trim()) lines.add(`${chunk.source}:${chunk.line_range[0] + i} ${line}`);
    }
  }
  if (envelope.policy.truncated) lines.add("[More matches exist. Narrow the phrase.]");
  return [...lines].join("\n") || "[No matching sources.]";
}
