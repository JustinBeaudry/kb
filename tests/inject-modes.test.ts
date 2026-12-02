import { describe, it, expect, afterEach } from "bun:test";
import { join } from "node:path";
import { tmpdir } from "./fixtures/tmp";
import { mkdirSync, writeFileSync, rmSync, existsSync, readFileSync, symlinkSync } from "node:fs";
import { MAX_FILE_BYTES } from "../src/lib/wiki-read";

function makeVault(): string {
  const dir = join(tmpdir(), `kb-inject-modes-${Date.now()}-${Math.random().toString(36).slice(2)}`);
  mkdirSync(join(dir, "sessions"), { recursive: true });
  mkdirSync(join(dir, "wiki"), { recursive: true });
  writeFileSync(
    join(dir, "context.md"),
    "# Working Set\n\n## Active\n- [[Auth Flow]] — rebuilding auth this sprint\n"
  );
  writeFileSync(
    join(dir, "index.md"),
    [
      "# Vault Index",
      "",
      "## Architecture",
      "- [[Auth Flow]]",
      "",
      "## Operations",
      "- [[Deploy Runbook]]",
      "",
      "## People",
      "- [[Team]]",
      "",
      "## Security",
      "- [[Threat Model]]",
      "",
      "## Finance",
      "- [[Budget]]",
      "",
      "## Hiring",
      "- [[Pipeline]]",
      "",
    ].join("\n")
  );
  writeFileSync(
    join(dir, "sessions", "2026-04-14T09-00-00.md"),
    "---\nsession_id: '2026-04-14T09:00:00'\nstatus: completed\n---\nImplemented auth flow.\n"
  );
  return dir;
}

const vaults: string[] = [];
function track(dir: string): string {
  vaults.push(dir);
  return dir;
}

afterEach(() => {
  for (const v of vaults.splice(0)) {
    try {
      rmSync(v, { recursive: true, force: true });
    } catch {}
  }
});

async function runHook(
  vault: string,
  env: Record<string, string> = {},
  stdin?: string
): Promise<{ output: string; exitCode: number }> {
  const proc = Bun.spawn(["bash", "hooks/inject", vault], {
    stdout: "pipe",
    stderr: "pipe",
    stdin: stdin === undefined ? "ignore" : new TextEncoder().encode(stdin),
    env: { ...process.env, ...env },
  });
  const output = await new Response(proc.stdout).text();
  const exitCode = await proc.exited;
  return { output, exitCode };
}

describe("inject hook — mode: off", () => {
  it("produces empty additionalContext when KB_INJECT_MODE=off", async () => {
    const vault = track(makeVault());
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "off" });
    expect(exitCode).toBe(0);
    const json = JSON.parse(output);
    expect(json.hookSpecificOutput.additionalContext).toBe("");
  });
});

describe("inject hook — mode: lazy (pointer payload)", () => {
  it("produces a pointer payload under 500 bytes", async () => {
    const vault = track(makeVault());
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const json = JSON.parse(output);
    const ctx: string = json.hookSpecificOutput.additionalContext;
    expect(ctx.length).toBeGreaterThan(0);
    expect(new TextEncoder().encode(ctx).length).toBeLessThan(500);
  });

  it("includes a recall hint in the pointer payload", async () => {
    const vault = track(makeVault());
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toMatch(/kb recall/);
  });

  it("uses checked CLI reads unless the selected wiki, host confinement and unlogged access are established", async () => {
    const vault = track(makeVault());
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toMatch(/kb map/);
    expect(ctx).toMatch(/workspace files/i);
    expect(ctx).toMatch(/saved decisions/i);
    expect(ctx).toMatch(/know the selected vault's wiki\//i);
    expect(ctx).toMatch(/host confines native reads and symlink targets to it/i);
    expect(ctx).toMatch(/vault policy explicitly permits unlogged reads/i);
    expect(ctx).toMatch(/otherwise use kb get or kb recall/i);
    expect(ctx).not.toContain(vault);
  });

  it("advertises top-N index headings when index.md present", async () => {
    const vault = track(makeVault());
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("Architecture");
  });

  it("omits topics when the index exceeds the curated file size limit", async () => {
    const vault = track(makeVault());
    writeFileSync(join(vault, "index.md"), "## Large index\n" + "x".repeat(MAX_FILE_BYTES));
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("kb recall");
    expect(ctx).not.toContain("Topics:");
  });

  it("produces a pointer payload with no categories when index.md missing", async () => {
    const vault = track(makeVault());
    rmSync(join(vault, "index.md"));
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx.length).toBeGreaterThan(0);
    expect(ctx).toMatch(/kb recall/);
  });

  it("stays under budget even with many index headings", async () => {
    const vault = track(makeVault());
    const headings: string[] = ["# Vault Index", ""];
    for (let i = 0; i < 100; i++) headings.push(`## Category${i}`, `- [[Page${i}]]`, "");
    writeFileSync(join(vault, "index.md"), headings.join("\n"));
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(new TextEncoder().encode(ctx).length).toBeLessThan(500);
  });

  it("does not embed raw session or wiki contents", async () => {
    const vault = track(makeVault());
    writeFileSync(join(vault, "sessions", "2026-04-14T09-00-00.md"), "SECRET_SESSION_MARKER\n");
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).not.toContain("SECRET_SESSION_MARKER");
    expect(ctx).not.toContain("Implemented auth flow");
  });
});

describe("inject hook — default and explicit eager", () => {
  for (const mode of ["lazy", "eager"]) {
    it(`skips linked startup Markdown in ${mode} mode`, async () => {
      const vault = track(makeVault());
      writeFileSync(join(vault, "note.md"), "## Linked heading\n");
      for (const file of ["index.md", "context.md"]) {
        rmSync(join(vault, file));
        symlinkSync("note.md", join(vault, file));
      }
      const { output, exitCode } = await runHook(vault, { KB_INJECT_MODE: mode });
      const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
      expect(exitCode).toBe(0);
      expect(ctx).not.toContain("Linked heading");
    });
  }

  it("loads a large regular working set when an explicit eager budget covers it", async () => {
    const vault = track(makeVault());
    const content = "x".repeat(MAX_FILE_BYTES + 1) + "\nEnd of working set";
    writeFileSync(join(vault, "context.md"), content);
    const { output } = await runHook(vault, { KB_INJECT_MODE: "eager", KB_BUDGET: String(content.length + 1024) });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("End of working set");
  });
  it("uses a lazy pointer when no mode is set", async () => {
    const vault = track(makeVault());
    const { exitCode, output } = await runHook(vault);
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("kb map");
    expect(ctx).not.toContain("Working Set");
    expect(ctx).toContain("Architecture");
  });

  it("respects KB_INJECT_MODE=eager explicitly", async () => {
    const vault = track(makeVault());
    const { output } = await runHook(vault, { KB_INJECT_MODE: "eager" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("Working Set");
  });
});

describe("inject hook — mode precedence", () => {
  it("env overrides config.json", async () => {
    const vault = track(makeVault());
    mkdirSync(join(vault, ".kb"), { recursive: true });
    writeFileSync(join(vault, ".kb", "config.json"), JSON.stringify({ inject_mode: "eager" }));
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(new TextEncoder().encode(ctx).length).toBeLessThan(500);
    expect(ctx).toMatch(/kb recall/);
  });

  it("config.json used when env not set", async () => {
    const vault = track(makeVault());
    mkdirSync(join(vault, ".kb"), { recursive: true });
    writeFileSync(join(vault, ".kb", "config.json"), JSON.stringify({ inject_mode: "lazy" }));
    const { output } = await runHook(vault);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(new TextEncoder().encode(ctx).length).toBeLessThan(500);
    expect(ctx).toMatch(/kb recall/);
  });

  it("invalid config.json falls through to default (lazy)", async () => {
    const vault = track(makeVault());
    mkdirSync(join(vault, ".kb"), { recursive: true });
    writeFileSync(join(vault, ".kb", "config.json"), "{ not valid json");
    const { output } = await runHook(vault);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("kb map");
    expect(ctx).not.toContain("Working Set");
  });
});

describe("inject hook — logging", () => {
  it("appends a minimized JSONL line to inject-log.jsonl", async () => {
    const vault = track(makeVault());
    await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const logPath = join(vault, ".kb", "inject-log.jsonl");
    expect(existsSync(logPath)).toBe(true);
    const lines = readFileSync(logPath, "utf-8").trim().split("\n").filter(Boolean);
    expect(lines.length).toBe(1);
    const entry = JSON.parse(lines[0]!);
    expect(entry).toHaveProperty("timestamp");
    expect(entry).toHaveProperty("event", "inject");
    expect(entry).toHaveProperty("mode", "lazy");
    expect(entry).toHaveProperty("bytes");
    expect(typeof entry.bytes).toBe("number");
  });

  it("does not embed query or content strings in log entries", async () => {
    const vault = track(makeVault());
    writeFileSync(join(vault, "index.md"), "# Vault Index\n\n## SECRET_HEADING_MARKER\n");
    await runHook(vault, { KB_INJECT_MODE: "eager" });
    const logPath = join(vault, ".kb", "inject-log.jsonl");
    const raw = readFileSync(logPath, "utf-8");
    expect(raw).not.toContain("SECRET_HEADING_MARKER");
  });

  it("multiple inject calls append, do not overwrite", async () => {
    const vault = track(makeVault());
    await runHook(vault, { KB_INJECT_MODE: "lazy" });
    await runHook(vault, { KB_INJECT_MODE: "off" });
    await runHook(vault, { KB_INJECT_MODE: "eager" });
    const logPath = join(vault, ".kb", "inject-log.jsonl");
    const lines = readFileSync(logPath, "utf-8").trim().split("\n").filter(Boolean);
    expect(lines.length).toBe(3);
    const modes = lines.map((l) => JSON.parse(l).mode);
    expect(modes).toEqual(["lazy", "off", "eager"]);
  });
});

describe("inject hook — event name", () => {
  it("reports the event name supplied on stdin", async () => {
    const vault = track(makeVault());
    const { exitCode, output } = await runHook(
      vault,
      { KB_INJECT_MODE: "lazy" },
      JSON.stringify({ hook_event_name: "PostCompact", session_id: "x" })
    );
    expect(exitCode).toBe(0);
    expect(JSON.parse(output).hookSpecificOutput.hookEventName).toBe("PostCompact");
  });

  it("falls back to SessionStart on garbled or absent stdin", async () => {
    const vault = track(makeVault());
    const garbled = await runHook(vault, { KB_INJECT_MODE: "lazy" }, "{ not json");
    expect(garbled.exitCode).toBe(0);
    expect(JSON.parse(garbled.output).hookSpecificOutput.hookEventName).toBe("SessionStart");
    const absent = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(absent.exitCode).toBe(0);
    expect(JSON.parse(absent.output).hookSpecificOutput.hookEventName).toBe("SessionStart");
  });

  it("bash fallback echoes the stdin event name when bun is unavailable", async () => {
    const vault = track(makeVault());
    // Build a PATH that has the tools the script needs but is guaranteed to
    // lack bun — hardcoding /usr/bin:/bin would silently stop covering the
    // fallback on machines where bun is installed there.
    const { symlinkSync } = await import("node:fs");
    const shim = join(vault, ".shim-bin");
    mkdirSync(shim, { recursive: true });
    for (const tool of ["bash", "cat", "sed", "dirname"]) {
      const real = Bun.which(tool);
      if (real) symlinkSync(real, join(shim, tool));
    }
    const { exitCode, output } = await runHook(
      vault,
      { PATH: shim },
      JSON.stringify({ hook_event_name: "PostCompact" })
    );
    expect(exitCode).toBe(0);
    expect(JSON.parse(output).hookSpecificOutput.hookEventName).toBe("PostCompact");
    expect(JSON.parse(output).hookSpecificOutput.additionalContext).toBe("");
  });
});

describe("inject hook — autoExtractNudge", () => {
  function enableNudge(vault: string): void {
    mkdirSync(join(vault, ".kb"), { recursive: true });
    writeFileSync(join(vault, ".kb", "state.json"), JSON.stringify({ autoExtractNudge: true }));
  }

  function writeManifest(vault: string, name: string, frontmatter: string): void {
    writeFileSync(join(vault, "sessions", name), `---\n${frontmatter}\n---\n`);
  }

  it("lazy mode surfaces the unprocessed count when enabled", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    writeManifest(vault, "u1.md", "extracted: false");
    // makeVault's manifest has no extracted field -> also unprocessed
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("2 unprocessed session manifest");
    expect(ctx).toContain("/kb:extract");
  });

  it("lazy mode stays under the pointer budget with the nudge present", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    const headings: string[] = ["# Vault Index", ""];
    for (let i = 0; i < 100; i++) headings.push(`## Category${i}`, `- [[Page${i}]]`, "");
    writeFileSync(join(vault, "index.md"), headings.join("\n"));
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(new TextEncoder().encode(ctx).length).toBeLessThan(500);
    expect(ctx).toContain("unprocessed session manifest");
  });

  it("eager mode appends the nudge after content", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    const { output } = await runHook(vault, { KB_INJECT_MODE: "eager" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("Working Set");
    expect(ctx).toContain("unprocessed session manifest");
  });

  it("eager mode reserves the nudge when the budget is nearly full", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    writeFileSync(join(vault, "context.md"), `# Working Set\n${"x".repeat(2000)}\n`);
    const { output } = await runHook(vault, {
      KB_INJECT_MODE: "eager",
      KB_BUDGET: "600", // smaller than context.md alone — nudge must still fit
    });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toContain("unprocessed session manifest");
    expect(new TextEncoder().encode(ctx).length).toBeLessThanOrEqual(600);
  });

  it("no nudge when all manifests are extracted", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    writeFileSync(
      join(vault, "sessions", "2026-04-14T09-00-00.md"),
      "---\nsession_id: 'x'\nextracted: true\n---\n"
    );
    const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).not.toContain("unprocessed");
  });

  it("no nudge when the flag is false or not a strict boolean", async () => {
    for (const value of [false, "yes", 1] as const) {
      const vault = track(makeVault());
      mkdirSync(join(vault, ".kb"), { recursive: true });
      writeFileSync(join(vault, ".kb", "state.json"), JSON.stringify({ autoExtractNudge: value }));
      const { output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
      const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
      expect(ctx).not.toContain("unprocessed");
    }
  });

  it("corrupt state.json silently skips the nudge", async () => {
    const vault = track(makeVault());
    mkdirSync(join(vault, ".kb"), { recursive: true });
    writeFileSync(join(vault, ".kb", "state.json"), "{ not valid json");
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).toMatch(/kb recall/);
    expect(ctx).not.toContain("unprocessed");
  });

  it("malformed manifest frontmatter does not crash the scan; nudge stays one line", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    writeManifest(vault, "bad.md", "broken: [unclosed");
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    const nudgeLines = ctx.split("\n").filter((l) => l.includes("unprocessed"));
    expect(nudgeLines.length).toBe(1);
  });

  it("symlinked sessions dir skips the nudge and exits 0", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    const outside = track(join(tmpdir(), `kb-nudge-out-${Date.now()}`));
    mkdirSync(outside, { recursive: true });
    rmSync(join(vault, "sessions"), { recursive: true, force: true });
    const { symlinkSync } = await import("node:fs");
    symlinkSync(outside, join(vault, "sessions"));
    const { exitCode, output } = await runHook(vault, { KB_INJECT_MODE: "lazy" });
    expect(exitCode).toBe(0);
    const ctx: string = JSON.parse(output).hookSpecificOutput.additionalContext;
    expect(ctx).not.toContain("unprocessed");
  });

  it("mode off emits nothing even with the nudge enabled", async () => {
    const vault = track(makeVault());
    enableNudge(vault);
    const { output } = await runHook(vault, { KB_INJECT_MODE: "off" });
    expect(JSON.parse(output).hookSpecificOutput.additionalContext).toBe("");
  });
});

describe("inject hook — concurrency", () => {
  it("concurrent invocations produce valid JSONL (one entry per call)", async () => {
    const vault = track(makeVault());
    await Promise.all(
      Array.from({ length: 5 }).map(() => runHook(vault, { KB_INJECT_MODE: "lazy" }))
    );
    const logPath = join(vault, ".kb", "inject-log.jsonl");
    const raw = readFileSync(logPath, "utf-8");
    const lines = raw.trim().split("\n").filter(Boolean);
    expect(lines.length).toBe(5);
    for (const line of lines) {
      expect(() => JSON.parse(line)).not.toThrow();
    }
  });
});
