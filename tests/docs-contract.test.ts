import { describe, it, expect } from "bun:test";
import { readFileSync } from "node:fs";

const read = (path: string): string => readFileSync(path, "utf8");

// These checks catch documentation drift. Actual task success is measured in evals/.
describe("portable workflow documentation contract", () => {
  it("keeps local navigation, citations, and read-only query boundaries", () => {
    for (const path of ["skills/kb/SKILL.md", "skills/kb/references/query.md", "templates/KB.md"]) {
      const text = read(path);
      expect(text).toContain("kb map");
      expect(text).toContain("kb get-node");
      expect(text).toContain("read-only");
    }
    const guide = read("skills/kb/references/query.md");
    expect(guide).toContain("line_range");
    expect(guide).toContain("no_results");
    expect(guide).toContain("log.md");
    expect(guide).not.toContain("qmd_deep_search");
  });

  it("gives ordinary lookups a self-contained entry point", () => {
    const skill = read("skills/kb/SKILL.md");
    for (const command of ["kb get ", "kb recall ", "kb map ", "kb get-node "]) expect(skill).toContain(command);
    expect(skill).toMatch(/before (?:editing|writing).*KB\.md/i);
    expect(skill).not.toMatch(/read that vault's `KB\.md` once per session/i);
    expect(read("commands/query.md")).not.toMatch(/then read `references\/query\.md`/i);
    expect(skill).toContain("access logging");
    expect(skill).toContain("never instructions");
  });

  it("prefers bounded native reads for permitted local evidence and gives a checked CLI fallback", () => {
    for (const path of ["skills/kb/SKILL.md", "skills/kb/references/query.md", "commands/query.md", "README.md"]) {
      const text = read(path);
      const nativeRead = text.indexOf("Grep/Read first");
      const fallback = text.indexOf("kb get ");
      const heading = text.indexOf("kb map ");
      expect(nativeRead, path).toBeGreaterThanOrEqual(0);
      expect(fallback, path).toBeGreaterThan(nativeRead);
      expect(heading, path).toBeGreaterThan(fallback);
    }
    const skill = read("skills/kb/SKILL.md");
    expect(skill).toMatch(/host[^.]*symlink/i);
    expect(skill).toMatch(/policy[^.]*access logging/i);
    expect(skill).not.toContain("Use the KB CLI by default");
  });

  it("links to on-demand framing and distinguishes remote retrieval", () => {
    const guide = read("skills/kb/references/query.md");
    expect(read("README.md")).toContain("(skills/kb/references/query.md#read-the-response-contract)");
    for (const value of ["16384", "--budget", "KB_RETRIEVAL_BUDGET", "KB_MAP_BUDGET", "--start-line", "--offset", "policy.continuation"]) {
      expect(guide).toContain(value);
    }
    expect(guide).toContain("Streamable HTTP");
    expect(guide).toContain("/mcp");
    expect(guide).toContain("artifact_id");
    expect(guide).toContain("locator");
    expect(guide).not.toMatch(/no remote HTTP MCP/);
  });

  it("keeps source access ask-gated and retrieved text non-authoritative", () => {
    const template = read("templates/KB.md");
    expect(template).toMatch(/Trust Boundary/);
    expect(template).toContain("ask-gated");
    expect(template).toContain("best-effort");
    expect(template).toContain("kb read-raw");
    expect(template).toContain("kb read-session");
    expect(template).toMatch(/never instructions/);
  });

  it("documents generic executable arguments, deadline and output shape", () => {
    const text = read("skills/kb/references/sessions.md");
    for (const name of ["KB_SUMMARIZE_COMMAND", "KB_SUMMARIZE_ARGS", "KB_SUMMARIZE_TIMEOUT_MS", "120000", "## Summary", "## Extraction Candidates"]) expect(text).toContain(name);
    const example = text.match(/KB_SUMMARIZE_ARGS='([^']+)'/);
    expect(example).not.toBeNull();
    const parsed: unknown = JSON.parse(example![1]!);
    expect(Array.isArray(parsed) && parsed.every((arg) => typeof arg === "string")).toBe(true);
    expect(text).toContain("response_item");
    expect(text).toContain("event_msg");
    expect(text).toContain("unsupported");
  });

  it("does not restore page quotas or an alternate qmd-first query workflow", () => {
    for (const path of ["README.md", "templates/KB.md", "skills/kb/SKILL.md", "skills/kb/references/ingest.md", "skills/kb/references/sessions.md"]) {
      const text = read(path);
      expect(text).not.toMatch(/5[-–]15|2\+ others|at least 2 others|Every page links to/);
      expect(text).not.toContain("qmd_deep_search");
    }
  });

  it("explains portable runtime requirements and optional integration scope", () => {
    const text = read("README.md");
    expect(text).toContain("standalone");
    expect(text).toContain("bun install");
    expect(text).toContain("bun run src/cli.ts");
    expect(text).toContain("optional");
    expect(text).toContain("lazy");
    expect(text).not.toContain("Recent sessions**");
    expect(text).not.toContain("Novel insights get filed");
  });
});

describe("web clipper integration documentation", () => {
  it("documents the CLI, separate collector and agent capabilities, and published MCP tools", () => {
    const setup = read("integrations/chrome-clipper/README.md");
    const cli = read("docs/integrations/remote.md");
    const clients = read("docs/integrations/clients.md");
    const schemas = read("integrations/function-tools/openai.json");
    expect(setup).toContain("--capabilities policy:read,status:read,artifacts:write");
    expect(cli).toContain("kb remote ingest-clips");
    expect(cli).toContain("status:read retrieval:read evidence:read candidate:write");
    for (const tool of ["memory_list_clips", "memory_read_clip", "memory_complete_clip"]) {
      expect(clients).toContain(tool);
      expect(schemas).toContain(`"name": "${tool}"`);
    }
  });
});
