import { describe, it, expect, afterEach } from "bun:test";
import { join } from "node:path";
import { tmpdir } from "./fixtures/tmp";
import { chmodSync, existsSync, mkdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { parseEnvelope } from "../src/lib/envelope";

const vaults: string[] = [];
afterEach(() => {
  for (const v of vaults.splice(0)) {
    try {
      rmSync(v, { recursive: true, force: true });
    } catch {}
  }
});

function makeVault(): string {
  const dir = join(tmpdir(), `kb-mapcmd-${Date.now()}-${Math.random().toString(36).slice(2)}`);
  mkdirSync(join(dir, "wiki"), { recursive: true });
  mkdirSync(join(dir, ".kb"), { recursive: true });
  writeFileSync(
    join(dir, "wiki", "auth.md"),
    "---\ntitle: Auth\naliases: [Login]\n---\n# Auth\n\n## Overview\nOAuth2, see [[deploy]].\n\n## Setup\nsteps\n"
  );
  writeFileSync(join(dir, "wiki", "deploy.md"), "# Deploy\n\n## Steps\ncanary\n");
  vaults.push(dir);
  return dir;
}

async function run(
  vault: string,
  argv: string[],
  env: Record<string, string> = {}
): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  const proc = Bun.spawn([process.execPath, "src/cli.ts", "map", ...argv], {
    stdout: "pipe",
    stderr: "pipe",
    env: { ...process.env, KB_VAULT: vault, ...env },
  });
  const stdout = await new Response(proc.stdout).text();
  const stderr = await new Response(proc.stderr).text();
  const exitCode = await proc.exited;
  return { stdout, stderr, exitCode };
}

describe("map command", () => {
  it("no query: returns page and section node summaries with tree_root", async () => {
    const vault = makeVault();
    const { stdout, exitCode } = await run(vault, []);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.tree_root).toBe("wiki/");
    expect(env.policy.trust).toBe("curated");
    expect(env.chunks.length).toBeGreaterThan(2);
    for (const chunk of env.chunks) {
      expect(typeof chunk.node_id).toBe("string");
      expect(Array.isArray(chunk.heading_path)).toBe(true);
      expect(["page", "section"]).toContain(chunk.node_kind!);
    }
    const kinds = new Set(env.chunks.map((c) => c.node_kind));
    expect(kinds.has("page")).toBe(true);
    expect(kinds.has("section")).toBe(true);
  });

  it("query: surfaces the matching cluster first", async () => {
    const vault = makeVault();
    const { stdout } = await run(vault, ["Auth"]);
    const env = parseEnvelope(stdout);
    expect(env.chunks[0]!.node_id).toBe("wiki/auth.md");
    // neighborhood pulls in deploy via [[deploy]]
    expect(env.chunks.map((c) => c.node_id)).toContain("wiki/deploy.md");
  });

  it("exact alias query resolves to its page first", async () => {
    const vault = makeVault();
    const { stdout } = await run(vault, ["Login"]);
    const env = parseEnvelope(stdout);
    expect(env.chunks[0]!.node_id).toBe("wiki/auth.md");
  });

  it("zero-result query sets no_results with a recall fallback hint", async () => {
    const vault = makeVault();
    const { stdout, exitCode } = await run(vault, ["zzzNOMATCHzzz"]);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.chunks).toEqual([]);
    expect(env.policy.no_results).toBe(true);
    expect(JSON.stringify(env.policy.suggestions)).toContain("kb recall");
  });

  it("empty wiki returns no_results", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    const { stdout, exitCode } = await run(vault, []);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.no_results).toBe(true);
  });

  it("degrades tier-by-tier under a tight budget and stays within it", async () => {
    const vault = makeVault();
    for (let i = 0; i < 20; i++) {
      writeFileSync(
        join(vault, "wiki", `bulk-${String(i).padStart(2, "0")}.md`),
        `# Bulk ${i}\n\n## One\ntext\n\n## Two\ntext\n`
      );
    }
    const { stdout, exitCode } = await run(makeVault(), ["--budget", "1024", "-p", vault]);
    expect(exitCode).toBe(0);
    expect(new TextEncoder().encode(stdout).length).toBeLessThanOrEqual(1024);
    const env = parseEnvelope(stdout);
    expect(env.policy.map_tier).toBe(3);
    expect(JSON.stringify(env.policy.suggestions ?? [])).toContain("kb map");
    expect(env.policy.suggestions?.join(" ")).toContain("--vault-path");
  });

  it("section-only candidates under tight budget fall back to parent pages, never a silent empty envelope", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    for (let i = 0; i < 35; i++) {
      writeFileSync(
        join(vault, "wiki", `widget-${String(i).padStart(2, "0")}.md`),
        `# Page ${i}\n\n## Match zzz-heading ${i}\nbody text\n`
      );
    }
    const { stdout, exitCode } = await run(vault, ["zzz-heading", "--budget", "1024"]);
    expect(exitCode).toBe(0);
    expect(new TextEncoder().encode(stdout).length).toBeLessThanOrEqual(1024);
    const env = parseEnvelope(stdout);
    // The fix: parent pages stand in for section candidates under pressure.
    expect(env.chunks.length).toBeGreaterThan(0);
    for (const c of env.chunks) expect(c.node_kind).toBe("page");
    expect(env.policy.map_tier === 2 || env.policy.map_tier === 3).toBe(true);
  });

  it("section-only candidates whose parent pages fit return an exact tier-2 envelope", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    for (let i = 0; i < 5; i++) {
      writeFileSync(
        join(vault, "wiki", `widget-${i}.md`),
        `# Page ${i}\n\n## Match zzz-heading ${i}\nbody text\n`
      );
    }
    const { stdout, exitCode } = await run(vault, ["zzz-heading", "--budget", "1500"]);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.map_tier).toBe(2);
    expect(env.chunks.length).toBe(5);
    for (const c of env.chunks) expect(c.node_kind).toBe("page");
  });

  it("mixed candidate set under tight budget represents section pages alongside the page chunk", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    // One page matches by exact title (-> page chunk). 40 zone pages match
    // only by heading (-> section chunks). The candidate cap (30) truncates
    // the lexical bucket, so most zone parents never become page candidates
    // on their own. Pre-fix, the single hub page tripped the
    // `pages.length === 0` gate and every orphan section page was dropped at
    // tier-2; post-fix their parents are derived unconditionally.
    writeFileSync(join(vault, "wiki", "hub.md"), "# match-me\n\nthe hub page\n");
    for (let i = 0; i < 40; i++) {
      writeFileSync(
        join(vault, "wiki", `zone-${String(i).padStart(2, "0")}.md`),
        `# Zone ${i}\n\n## match-me area ${i}\nbody text here\n`
      );
    }
    // Budget sized so the derived page tier (hub + ~28 orphan zone parents)
    // fits at tier-2; the bug pre-fix was that those parents never appeared.
    const { stdout, exitCode } = await run(vault, ["match-me", "--budget", "6000"]);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.map_tier).toBe(2);
    for (const c of env.chunks) expect(c.node_kind).toBe("page");
    const ids = env.chunks.map((c) => c.node_id);
    expect(ids).toContain("wiki/hub.md");
    // Many orphan zone parents (section candidates, not their own page candidates).
    expect(ids.filter((id) => id?.startsWith("wiki/zone-")).length).toBeGreaterThan(1);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it("does not double-add a page that is both a page candidate and a section candidate's parent", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    // hub matches by title (page chunk) AND has a matching section heading
    // (section chunk for the same page) — exercises the seen.has() dedup guard.
    writeFileSync(join(vault, "wiki", "hub.md"), "# match-me\n\n## match-me subsection\nbody\n");
    for (let i = 0; i < 40; i++) {
      writeFileSync(
        join(vault, "wiki", `zone-${String(i).padStart(2, "0")}.md`),
        `# Zone ${i}\n\n## match-me area ${i}\nbody text here\n`
      );
    }
    const { stdout, exitCode } = await run(vault, ["match-me", "--budget", "6000"]);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    const ids = env.chunks.map((c) => c.node_id);
    // hub.md present exactly once despite matching as both page and section.
    expect(ids.filter((id) => id === "wiki/hub.md").length).toBe(1);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it("when fitting drops every chunk the envelope still signals truncation and suggestions", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    for (let i = 0; i < 35; i++) {
      writeFileSync(
        join(vault, "wiki", `widget-${String(i).padStart(2, "0")}.md`),
        `# Page ${i}\n\n## Match zzz-heading ${i}\nbody text\n`
      );
    }
    const { stdout, exitCode } = await run(vault, ["zzz-heading", "--budget", "420"]);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.truncated).toBe(true);
    expect((env.policy.suggestions ?? []).length).toBeGreaterThan(0);
  });

  it("a 50-page/150-section vault fits tier 1-2 within the 16 KiB default", async () => {
    const vault = makeVault();
    rmSync(join(vault, "wiki", "auth.md"));
    rmSync(join(vault, "wiki", "deploy.md"));
    for (let i = 0; i < 50; i++) {
      writeFileSync(
        join(vault, "wiki", `page-${String(i).padStart(2, "0")}.md`),
        `# Page ${i}\n\n## Alpha\ntext\n\n## Beta\ntext\n\n## Gamma\ntext\n`
      );
    }
    const { stdout, exitCode } = await run(vault, []);
    expect(exitCode).toBe(0);
    const env = parseEnvelope(stdout);
    expect(env.policy.map_tier === 1 || env.policy.map_tier === 2).toBe(true);
    expect(env.chunks.length).toBeGreaterThanOrEqual(50);
  });

  it("--budget flag overrides the KB_MAP_BUDGET env var", async () => {
    const vault = makeVault();
    const { stdout } = await run(vault, ["--budget", "100000"], { KB_MAP_BUDGET: "600" });
    const env = parseEnvelope(stdout);
    expect(env.policy.map_tier).toBe(1);
  });

  it("degenerate KB_MAP_BUDGET values fall back to the default", async () => {
    const vault = makeVault();
    for (const bad of ["0", "-5", "notanumber"]) {
      const { stdout, exitCode } = await run(vault, [], { KB_MAP_BUDGET: bad });
      expect(exitCode).toBe(0);
      const env = parseEnvelope(stdout);
      expect(env.policy.map_tier).toBe(1);
      expect(env.chunks.length).toBeGreaterThan(2);
    }
  });

  it("logs one hashed access-log line per invocation", async () => {
    const vault = makeVault();
    await run(vault, ["Auth"]);
    const log = readFileSync(join(vault, ".kb", "access-log.jsonl"), "utf-8").trim().split("\n");
    expect(log.length).toBe(1);
    const entry = JSON.parse(log[0]!);
    expect(entry.command).toBe("map");
    expect(entry.query_hash).toMatch(/^[0-9a-f]{32}$/);
    expect(JSON.stringify(entry)).not.toContain("Auth");
  });

  it("second call reuses the warm cache without rewriting tree.json", async () => {
    const vault = makeVault();
    await run(vault, []);
    const treePath = join(vault, ".kb", "index", "tree.json");
    expect(existsSync(treePath)).toBe(true);
    const before = statSync(treePath).mtimeMs;
    await run(vault, []);
    expect(statSync(treePath).mtimeMs).toBe(before);
  });

  it("missing vault exits non-zero with empty stdout", async () => {
    const { exitCode, stdout } = await run("/tmp/kb-map-missing-" + Date.now(), []);
    expect(exitCode).not.toBe(0);
    expect(stdout).toBe("");
  });
});

function fakeQmd(vault: string, registeredRoot: string) {
  const bin = join(vault, "bin");
  const log = join(bin, "calls");
  mkdirSync(bin);
  const shim = join(bin, "qmd");
  writeFileSync(shim, `#!/bin/sh
printf '%s\\n' "$*" >> "$QMD_TEST_LOG"
case "$1 $2" in
  "collection list") echo "my-notes (qmd://my-notes/)" ;;
  "collection show") echo "  Path:     $QMD_TEST_ROOT" ;;
  *) printf '%s\\n' '[{"file":"qmd://elsewhere/auth.md"},{"file":"qmd://my-notes/deploy.md","snippet":"wiki/auth.md"},{"file":"qmd://my-notes/missing.md"}]' ;;
esac
`);
  chmodSync(shim, 0o755);
  return { env: { PATH: bin + ":/usr/bin:/bin", QMD_TEST_ROOT: registeredRoot, QMD_TEST_LOG: log }, log };
}

describe("map optional QMD fallback", () => {
  it("returns a deterministic body match without starting QMD", async () => {
    const vault = makeVault();
    const qmd = fakeQmd(vault, join(vault, "wiki"));
    const { stdout, exitCode } = await run(vault, ["canary"], qmd.env);
    expect(exitCode).toBe(0);
    expect(parseEnvelope(stdout).chunks.map((c) => c.node_id)).toEqual(["wiki/deploy.md"]);
    expect(existsSync(qmd.log)).toBe(false);
  });

  it("uses only the registered wiki collection and resolves file fields against the tree", async () => {
    const vault = makeVault();
    const qmd = fakeQmd(vault, join(vault, "wiki"));
    const { stdout, exitCode } = await run(vault, ["rollout strategy"], qmd.env);
    expect(exitCode).toBe(0);
    expect(parseEnvelope(stdout).chunks.map((c) => c.node_id)).toEqual(["wiki/deploy.md"]);
    const calls = readFileSync(qmd.log, "utf8").split("\n");
    const searches = calls.filter((c) => c.startsWith("search "));
    expect(searches).toHaveLength(1);
    expect(searches[0]).toContain("--collection=my-notes");
    expect(searches[0]).toContain("--json");
    expect(searches[0]).toContain("rollout strategy");
  });

  it("never sends a query to a whole-vault or unrelated collection", async () => {
    for (const broad of [true, false]) {
      const vault = makeVault();
      const qmd = fakeQmd(vault, broad ? vault : makeVault());
      const { stdout, exitCode } = await run(vault, ["rollout strategy"], qmd.env);
      expect(exitCode).toBe(0);
      expect(parseEnvelope(stdout).policy.no_results).toBe(true);
      expect(readFileSync(qmd.log, "utf8")).not.toContain("rollout strategy");
    }
  });
});
