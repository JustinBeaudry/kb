import { describe, it, expect, afterEach } from "bun:test";
import { join } from "node:path";
import { tmpdir } from "./fixtures/tmp";
import { chmodSync, mkdtempSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import {
  parseQmdCollectionList,
  parseQmdCollectionShow,
  parseQmdOutput,
} from "../src/lib/qmd";

const dirs: string[] = [];
afterEach(() => {
  for (const d of dirs.splice(0)) {
    try {
      rmSync(d, { recursive: true, force: true });
    } catch {}
  }
});

function installFakeQmd(script: string): string {
  const dir = join(tmpdir(), `kb-fake-qmd-${Date.now()}-${Math.random().toString(36).slice(2)}`);
  mkdirSync(dir, { recursive: true });
  const bin = join(dir, "qmd");
  writeFileSync(bin, `#!/bin/sh\n${script}\n`);
  chmodSync(bin, 0o755);
  dirs.push(dir);
  return dir;
}

// Bun.spawn's binary lookup does not reliably honor in-process PATH
// mutations, so hints are exercised in a child process whose PATH is fully
// controlled (shim dir + system bins only — never the host's real qmd).
// The child deliberately does NOT call process.exit: every test here also
// proves the CLI process exits naturally after qmdSearchHints returns, even
// when a timed-out qmd (or its orphaned children) holds the stdout pipe.
async function runHints(pathDirs: string): Promise<string[] | null> {
  mkdirSync(join(pathDirs, "wiki"), { recursive: true });
  const proc = Bun.spawn(
    [process.execPath, "-e", 'const { qmdSearchHints } = await import("./src/lib/qmd"); process.stdout.write(JSON.stringify(await qmdSearchHints(process.env.FIXTURE_VAULT, "query")));'],
    {
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, FIXTURE_VAULT: pathDirs, PATH: `${pathDirs}:/usr/bin:/bin` },
    }
  );
  const stdout = await new Response(proc.stdout).text();
  const exitCode = await proc.exited;
  if (exitCode !== 0) throw new Error(`runHints child exited ${exitCode}: ${stdout}`);
  return JSON.parse(stdout);
}

describe("parseQmdOutput", () => {
  it("reads file fields from the selected collection, preserves nested paths and deduplicates", () => {
    const rows = [
      { file: "qmd://kb/notes/Field Notes.md" }, { file: "qmd://kb/notes/Field Notes.md" },
      { file: "qmd://kb/b.md" }, { file: "qmd://kb/c.md" },
    ];
    expect(parseQmdOutput(JSON.stringify(rows), ["kb"], 2)).toEqual(["wiki/notes/Field Notes.md", "wiki/b.md"]);
  });

  it("ignores foreign, malformed, absolute or escaping file identifiers and paths embedded in a snippet", () => {
    const rows = [null, {}, { snippet: "qmd://kb/a.md" },
      ...["qmd://kb-other/a.md", "../escape.md", "/root/wiki/a.md", "qmd://kb/../a.md",
        "qmd://kb//root/a.md", "qmd://kb/page.md#heading", "kb", "./a.md"].map((file) => ({ file })),
    ];
    expect(parseQmdOutput(JSON.stringify(rows), ["kb"])).toEqual([]);
  });

  it("returns empty for missing, malformed or unstructured output", () => {
    for (const output of ["", "qmd://kb/a.md", "{}", "null"]) {
      expect(parseQmdOutput(output, ["kb"])).toEqual([]);
    }
  });
});

describe("parseQmdCollectionList", () => {
  it("recognizes a spaced collection name in its matching QMD URI", () => {
    expect(parseQmdCollectionList("Team Wiki (qmd://Team Wiki/)\n"))
      .toEqual([{ name: "Team Wiki" }]);
  });

  it("extracts names from the block format and skips the header and detail lines", () => {
    const output = [
      "Collections (3):",
      "",
      "wiki (qmd://wiki/)",
      "  Pattern:  **/*.md",
      "  Files:    0",
      "  Updated:  0s ago",
      "",
      "cairn (qmd://cairn/)",
      "  Pattern:  **/*.md",
      "  Files:    70",
      "  Updated:  81d ago",
      "",
      "kb (qmd://kb/)",
      "  Pattern:  **/*.md",
      "  Files:    22",
      "  Updated:  20m ago",
      "",
    ].join("\n");
    expect(parseQmdCollectionList(output).map((c) => c.name)).toEqual(["wiki", "cairn", "kb"]);
  });

  it("extracts names from a flat 'name path' format", () => {
    expect(parseQmdCollectionList("kb /some/vault\nwiki /other\n").map((c) => c.name)).toEqual([
      "kb",
      "wiki",
    ]);
  });

  it("returns empty for empty or comment-only output", () => {
    expect(parseQmdCollectionList("")).toEqual([]);
    expect(parseQmdCollectionList("# nothing here\n")).toEqual([]);
    expect(parseQmdCollectionList("No collections found. Run 'qmd collection add .' to create one.")).toEqual([]);
  });
});

describe("parseQmdCollectionShow", () => {
  it("extracts the filesystem path from the Path: line", () => {
    const output = [
      "Collection: kb",
      "  Path:     /Users/someone/Projects/thing/kb",
      "  Pattern:  **/*.md",
      "  Include:  yes (default)",
    ].join("\n");
    expect(parseQmdCollectionShow(output)).toBe("/Users/someone/Projects/thing/kb");
  });

  it("returns null when no Path line is present", () => {
    expect(parseQmdCollectionShow("Collection: kb\n  Pattern: **/*.md\n")).toBeNull();
    expect(parseQmdCollectionShow("")).toBeNull();
  });
});

// isVaultRegistered is exercised in a child process for the same PATH-control
// reason as runHints below.
async function runIsVaultRegistered(pathDirs: string, vaultPath: string): Promise<boolean> {
  const proc = Bun.spawn(
    [
      process.execPath,
      "-e",
      `const { isVaultRegistered } = await import("./src/lib/qmd"); process.stdout.write(JSON.stringify(await isVaultRegistered(${JSON.stringify(vaultPath)})));`,
    ],
    {
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, PATH: `${pathDirs}:/usr/bin:/bin` },
    }
  );
  const stdout = await new Response(proc.stdout).text();
  const exitCode = await proc.exited;
  if (exitCode !== 0) throw new Error(`runIsVaultRegistered child exited ${exitCode}: ${stdout}`);
  return JSON.parse(stdout);
}

function installFakeQmdWithCollections(collectionPath: string): string {
  return installFakeQmd(
    [
      'if [ "$1" = "collection" ] && [ "$2" = "list" ]; then',
      '  echo "Collections (1):"',
      '  echo ""',
      '  echo "kb (qmd://kb/)"',
      '  echo "  Pattern:  **/*.md"',
      '  echo "  Files:    22"',
      'elif [ "$1" = "collection" ] && [ "$2" = "show" ] && [ "$4" = "kb" ]; then',
      '  echo "Collection: kb"',
      `  echo "  Path:     ${collectionPath}"`,
      "else",
      "  exit 1",
      "fi",
    ].join("\n")
  );
}

describe("isVaultRegistered", () => {
  it("rejects a linked wiki even if its destination is a registered collection", async () => {
    const root = mkdtempSync(join(tmpdir(), "kb-qmd-link-"));
    dirs.push(root);
    const vault = join(root, "vault");
    const other = join(root, "other-wiki");
    mkdirSync(vault);
    mkdirSync(other);
    symlinkSync(other, join(vault, "wiki"), "dir");
    const shim = installFakeQmdWithCollections(other);

    expect(await runIsVaultRegistered(shim, vault)).toBe(false);
  });

  it("matches the curated wiki path reported by qmd collection show", async () => {
    const vault = join(tmpdir(), `kb-vault-${Date.now()}-${Math.random().toString(36).slice(2)}`);
    mkdirSync(vault, { recursive: true });
    dirs.push(vault);
    mkdirSync(join(vault, "wiki"));
    const shim = installFakeQmdWithCollections(join(vault, "wiki"));
    expect(await runIsVaultRegistered(shim, vault)).toBe(true);
  });

  it("does not match a collection registered over a different path, even with the expected name", async () => {
    const shim = installFakeQmdWithCollections("/somewhere/else/entirely");
    const vault = join(tmpdir(), `kb-vault-${Date.now()}-${Math.random().toString(36).slice(2)}`);
    mkdirSync(vault, { recursive: true });
    dirs.push(vault);
    mkdirSync(join(vault, "wiki"));
    expect(await runIsVaultRegistered(shim, vault)).toBe(false);
  });

  it("returns false when qmd is absent from PATH", async () => {
    const empty = join(tmpdir(), `kb-empty-path-${Date.now()}`);
    mkdirSync(empty, { recursive: true });
    dirs.push(empty);
    expect(await runIsVaultRegistered(empty, "/any/vault")).toBe(false);
  });
});

function installSearchQmd(search: string): string {
  return installFakeQmd(`
case "$1 $2" in
  "collection list") echo "kb (qmd://kb/)" ;;
  "collection show") echo "Path: $FIXTURE_VAULT/wiki" ;;
  *) ${search} ;;
esac`);
}

describe("qmdSearchHints", () => {
  it("searches matching registrations with distinct masks and excludes other roots", async () => {
    const shim = installFakeQmd(`
case "$1 $2" in
  "collection list") printf '%s\\n' 'a-partial (qmd://a-partial/)' '  Pattern:  alpha.md' 'Team Wiki (qmd://Team Wiki/)' '  Pattern:  beta.md' 'elsewhere (qmd://elsewhere/)' ;;
  "collection show")
    case "$4" in
      a-partial|"Team Wiki") echo "Path: $FIXTURE_VAULT/wiki" ;;
      elsewhere) echo "Path: $FIXTURE_VAULT" ;;
    esac ;;
  *)
    partial=no; team=no
    for arg in "$@"; do
      case "$arg" in
        --collection=a-partial) partial=yes ;;
        "--collection=Team Wiki") team=yes ;;
        --collection=*) exit 5 ;;
      esac
    done
    [ "$partial $team" = "yes yes" ] || exit 6
    echo '[{"file":"qmd://Team Wiki/beta.md"},{"file":"qmd://elsewhere/foreign.md"},{"file":"qmd://a-partial/alpha.md"},{"file":"qmd://Team Wiki/alpha.md"}]' ;;
esac`);
    expect(await runHints(shim)).toEqual(["wiki/beta.md", "wiki/alpha.md"]);
  });

  it("parses hints from a fast fake qmd", async () => {
    const shim = installSearchQmd('echo \'[{"file":"qmd://kb/hit.md"}]\'');
    expect(await runHints(shim)).toEqual(["wiki/hit.md"]);
  });

  it("a fast qmd success does not leave the deadline timer pending (process exits promptly)", async () => {
    // runHints awaits natural child exit. A leaked 2.5s deadline timer would
    // keep the child's event loop alive ~2.5s after the call returns; a
    // cleared timer lets it exit in well under that.
    const shim = installSearchQmd('echo \'[{"file":"qmd://kb/hit.md"}]\'');
    const start = Date.now();
    expect(await runHints(shim)).toEqual(["wiki/hit.md"]);
    expect(Date.now() - start).toBeLessThan(2000);
  });

  it("discards oversized optional output", async () => {
    const shim = installSearchQmd('cat "$FIXTURE_VAULT/hits.json"');
    const hits = [{ file: "qmd://kb/hit.md", snippet: "x".repeat(1024 * 1024) }];
    writeFileSync(join(shim, "hits.json"), JSON.stringify(hits));
    expect(await runHints(shim)).toBeNull();
  });

  it("bounds collection discovery as well as search", async () => {
    const shim = installFakeQmd("sleep 30");
    const start = Date.now();
    expect(await runHints(shim)).toBeNull();
    expect(Date.now() - start).toBeLessThan(10_000);
  });

  it("still searches a verified root if a later collection inspection stalls", async () => {
    const shim = installFakeQmd(`
case "$1 $2" in
  "collection list") printf '%s\\n' 'kb (qmd://kb/)' 'slow (qmd://slow/)' ;;
  "collection show")
    if [ "$4" = kb ]; then echo "Path: $FIXTURE_VAULT/wiki"; else exec sleep 30; fi ;;
  "search --collection=kb") echo '[{"file":"qmd://kb/hit.md"}]' ;;
  *) exit 1 ;;
esac`);
    expect(await runHints(shim)).toEqual(["wiki/hit.md"]);
  });

  it("returns null when qmd hangs past the deadline", async () => {
    const shim = installSearchQmd("sleep 30");
    const start = Date.now();
    expect(await runHints(shim)).toBeNull();
    expect(Date.now() - start).toBeLessThan(10_000);
  });

  it("returns null when qmd emits large output then hangs (pipe backpressure)", async () => {
    // Output exceeding the pipe buffer must not deadlock the deadline race.
    const shim = installSearchQmd(
      'i=0; while [ $i -lt 5000 ]; do echo "no markdown paths padding line $i"; i=$((i+1)); done; sleep 30'
    );
    const start = Date.now();
    expect(await runHints(shim)).toBeNull();
    expect(Date.now() - start).toBeLessThan(10_000);
  });

  it("a qmd that traps SIGTERM cannot keep the CLI alive past the deadline", async () => {
    const shim = installSearchQmd('trap "" TERM\nsleep 30');
    const start = Date.now();
    expect(await runHints(shim)).toBeNull();
    // runHints awaits natural child exit — this bounds the whole lifecycle,
    // not just the qmdSearchHints return value.
    expect(Date.now() - start).toBeLessThan(10_000);
  });

  it("returns null when qmd exits non-zero", async () => {
    const shim = installSearchQmd("exit 3");
    expect(await runHints(shim)).toBeNull();
  });

  it("returns null when qmd is absent from PATH", async () => {
    const empty = join(tmpdir(), `kb-empty-path-${Date.now()}`);
    mkdirSync(empty, { recursive: true });
    dirs.push(empty);
    expect(await runHints(empty)).toBeNull();
  });
});
