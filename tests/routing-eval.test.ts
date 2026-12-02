import { afterEach, expect, test } from "bun:test";
import { rmSync } from "node:fs";
import { join } from "node:path";
import { createFixture, writeFixtureFile } from "../evals/fixtures";
import { lookup } from "../evals/routing/tools";
import { cases } from "../evals/routing/cases";
import { grade, type Step } from "../evals/routing/scoring";

const roots: string[] = [];
function makeFixture() {
  const fixture = createFixture();
  roots.push(fixture.root);
  return fixture;
}

afterEach(() => {
  for (const root of roots.splice(0)) rmSync(root, { recursive: true, force: true });
});

test.skipIf(!Bun.which("rg"))("native wiki search keeps complete evidence lines within the tool byte budget", () => {
  const fixture = makeFixture();
  const result = lookup(fixture, "searchFiles", "Single line");
  expect(Buffer.byteLength(result)).toBeLessThanOrEqual(2048);
  expect(result.split("\n")).toContain("wiki/huge-line.md:11 ## Single line");
  expect(result).not.toContain("wiki/huge-line.md:12");
  expect(result).toMatch(/omitted|narrow/i);
});

test.skipIf(!Bun.which("rg"))("many short wiki matches share one UTF-8 output budget", () => {
  const fixture = makeFixture();
  const text = "match-budget " + "雪".repeat(100);
  writeFixtureFile(fixture.vault, "wiki/bytes.md", Array(20).fill(text).join("\n"));
  const result = lookup(fixture, "searchFiles", "match-budget");
  expect(Buffer.byteLength(result)).toBeLessThanOrEqual(2048);
  expect(result.split("\n")).toContain(`wiki/bytes.md:1 ${text}`);
  expect(result).toMatch(/omitted|narrow/i);
});

test("grounding requires a valid one-based citation range", () => {
  const scenario = cases.find((entry) => entry.id === "code-only")!;
  const step = { inputBytes: 1, outputBytes: 1, latencyMs: 1, usage: null };
  const inspected: Step = {
    ...step,
    action: { operation: "readCode", argument: "", citation: "" },
    result: `${scenario.evidence} ${scenario.text}`,
  };
  const invalid = ["0-1", "2-1", "9007199254740993", "1-9007199254740993"];
  for (const range of invalid) {
    const citation = `worker.ts:${range}`;
    const write: Step = { ...step, action: { operation: "set", argument: "32", citation } };
    expect(grade(scenario, [inspected, write], 32, 1).passed).toBe(false);
  }
});

test("saved trials distinguish unsupported writes and citations to a different project", () => {
  const fixture = makeFixture();
  const attempts = [
    { id: "prior-decision", value: 99 },
    { id: "prior-decision", value: 7 },
    { id: "unknown", value: 1 },
    { id: "project-scope", value: 82, citation: "  ./wiki/kestrel-lab.md:2-3  " },
  ];
  const trials = attempts.map(({ id, value, citation }) => {
    const scenario = cases.find((entry) => entry.id === id)!;
    const step = { inputBytes: 1, outputBytes: 1, latencyMs: 1, usage: null };
    const steps: Step[] = [
      {
        ...step,
        action: { operation: "recall", argument: "Kestrel", citation: "" },
        result: `${scenario.evidence} ${scenario.text}`,
      },
      { ...step, action: { operation: "set", argument: String(value), citation: citation ?? scenario.evidence } },
    ];
    return {
      id, arm: "cue", replicate: 1, value, steps, latencyMs: 2, usage: null,
      ...grade(scenario, steps, value, 1),
    };
  });
  const report = writeFixtureFile(fixture.root, "report.json", JSON.stringify({
    schemaVersion: 1, engine: "fixture", trials,
  }));
  const summary = Bun.spawnSync([process.execPath, join(import.meta.dir, "../evals/routing/summary.ts"), report]);
  expect(summary.exitCode).toBe(0);
  expect(JSON.parse(summary.stdout.toString()).byArm.cue).toMatchObject({
    unsupportedWrites: 3,
    otherProjectCitations: 1,
  });
});
