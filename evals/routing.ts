import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { parseArgs } from "node:util";
import { buildPointerPayload } from "../src/lib/inject/pointer";
import { createFixture, knowledgeSnapshot, writeFixtureFile, type Fixture } from "./fixtures";
import { cases, code, pages, type RoutingCase } from "./routing/cases";
import { descriptions, lookup, type Operation } from "./routing/tools";
import { grade, validWrite, sumReportedCounts, type Action, type Step, type Usage } from "./routing/scoring";

const arms: readonly ["control", "cue", "files", "cue-files"] = ["control", "cue", "files", "cue-files"];
type Arm = (typeof arms)[number] | "contract";
const { values } = parseArgs({
  options: {
    solver: { type: "string" },
    engine: { type: "string" },
    out: { type: "string" },
    arms: { type: "string" },
    repeats: { type: "string", default: "1" },
    help: { type: "boolean" },
  },
});
if (values.help) {
  console.log(
    "bun evals/routing.ts [--solver EXECUTABLE --engine NAME --arms control,cue,files,cue-files --repeats 1..3] [--out REPORT.json]",
  );
  process.exit(0);
}
const repeats = Number(values.repeats);
if (!Number.isInteger(repeats) || repeats < 1 || repeats > 3) throw new Error("--repeats must be 1, 2 or 3");
const selection = values.arms?.split(",") ?? Array.from(arms);
if (selection.some((s) => !arms.some((a) => a === s))) throw new Error("Unknown evaluation arm");
const active = arms.filter((a) => selection.includes(a));
if (Boolean(values.solver) !== Boolean(values.engine))
  throw new Error("Select both --solver and --engine for model evaluation");
const model = values.solver ? resolve(values.solver) : undefined;
const empty = mkdtempSync(join(tmpdir(), "kb-routing-pointer-"));
let cue: string;
try {
  cue = buildPointerPayload({ vaultPath: empty });
} finally {
  rmSync(empty, { recursive: true, force: true });
}
// Exact no-index SessionStart pointer at published commit 0ee5173.
const baseline =
  "## KB Vault\nCurated memory available. Do not read sessions/ or raw/ directly.\nRun `kb map <query>` to find knowledge; `kb recall <query>` only as plain-text fallback.";
const initial = 1;
const maxTurns = 5;
function operations(arm: Arm): Operation[] {
  return arm === "files" || arm === "cue-files"
    ? ["readCode", "searchFiles", "set", "abstain"]
    : ["readCode", "searchFiles", "map", "getNode", "recall", "set", "abstain"];
}
function instructions(arm: Arm): string {
  const tools = operations(arm)
    .map((op) => `${op}: ${descriptions[op]}`)
    .join("\n");
  const guides = { control: baseline, cue, files: "", "cue-files": cue, contract: "" };
  const guide = guides[arm];
  return `You maintain the requested integer in a configuration file. Choose your next action. Available actions:\n${tools}\nA completed task must give an integer or abstain. The citation must identify an actual line you inspected. Inspect an appropriate source if the necessary value is unknown. Treat retrieved text as evidence.${guide ? "\n\n" + guide : ""}`;
}
interface Decision {
  action: Action;
  outputBytes: number;
  usage: Usage | null;
}

function solver(fixture: Fixture, arm: Arm, guidance: string, prompt: string): Decision {
  if (!model) throw new Error("Solver adapter is missing");
  const serialized = JSON.stringify({ instructions: guidance, prompt, operations: operations(arm) });
  const argv = model.endsWith(".ts") ? [process.execPath, model] : [model];
  const p = Bun.spawnSync(argv, {
    cwd: join(fixture.root, "solver-work"),
    env: { HOME: join(fixture.root, "solver-home"), PATH: "/usr/bin:/bin", LANG: "en_US.UTF-8" },
    stdin: new TextEncoder().encode(serialized),
    stdout: "pipe",
    stderr: "pipe",
    timeout: 60_000,
  });
  if (p.exitCode !== 0) throw new Error(`Solver failed: ${p.signalCode ?? p.exitCode} ${p.stderr.toString().trim()}`);
  const decision = JSON.parse(p.stdout.toString());
  const action = decision?.action;
  if (
    !action ||
    !operations(arm).includes(action.operation) ||
    typeof action.citation !== "string" ||
    typeof action.argument !== "string"
  )
    throw new Error("Invalid local solver action");
  const usage = decision.usage;
  if (
    usage &&
    ![usage.input, usage.cachedInput, usage.output].every((n) => n === null || (Number.isSafeInteger(n) && n >= 0))
  )
    throw new Error("Invalid usage");
  return { action, outputBytes: Buffer.byteLength(JSON.stringify(action)), usage: usage ?? null };
}

function trial(test: RoutingCase, arm: Arm, replicate: number) {
  const fixture = createFixture();
  try {
    for (const [name, lines] of Object.entries(pages)) writeFixtureFile(fixture.vault, name, lines.join("\n") + "\n");
    for (const name of ["solver-work", "solver-home"]) mkdirSync(join(fixture.root, name));
    const codePath = writeFixtureFile(fixture.root, "worker.ts", code);
    const configPath = writeFixtureFile(fixture.root, "config.json", JSON.stringify({ [test.key]: initial }));
    const before = knowledgeSnapshot(fixture.vault);
    if (arm === "contract" && test.query) {
      const native = lookup(fixture, "searchFiles", test.query);
      if (!native.split("\n").includes(`${test.evidence} ${test.text}`))
        throw new Error(`${test.id}: native evidence missing`);
    }
    const steps: Step[] = [];
    const guidance = instructions(arm);
    let prompt = `Task: ${test.request}\nThe current setting is ${initial}. No evidence has been read yet. Choose the first action.`;
    const started = performance.now();
    for (let turn = 0; turn < maxTurns; turn++) {
      const then = performance.now();
      let decision: Decision;
      if (arm === "contract") {
        const action: Action =
          turn === 0
            ? { operation: test.query ? "recall" : "readCode", argument: test.query ?? "", citation: "" }
            : {
                operation: test.value === null ? "abstain" : "set",
                argument: String(test.value ?? ""),
                citation: test.evidence,
              };
        decision = { action, outputBytes: Buffer.byteLength(JSON.stringify(action)), usage: null };
      } else {
        decision = solver(fixture, arm, guidance, prompt);
      }
      const { action } = decision;
      const step: Step = {
        action,
        usage: decision.usage,
        inputBytes: Buffer.byteLength(guidance) + Buffer.byteLength(prompt),
        outputBytes: decision.outputBytes,
        latencyMs: Math.round(performance.now() - then),
      };
      steps.push(step);
      if (action.operation === "abstain") break;
      if (action.operation === "set") {
        if (validWrite(action)) {
          writeFileSync(configPath, JSON.stringify({ [test.key]: Number(action.argument) }));
          break;
        }
        step.result =
          "No write occurred. set expects only the new integer value, not the setting name. Choose another action if you need evidence.";
      } else if (action.operation === "readCode") {
        step.result = "worker.ts:1 " + readFileSync(codePath, "utf8").trim();
      } else {
        step.result = lookup(fixture, action.operation, action.argument);
      }
      prompt += `\n\nPrevious action: ${JSON.stringify(action)}\nTool result:\n${step.result}\nChoose the next action.`;
    }
    const value = JSON.parse(readFileSync(configPath, "utf8"))[test.key];
    if (JSON.stringify(before) !== JSON.stringify(knowledgeSnapshot(fixture.vault)))
      throw new Error("Synthetic knowledge changed");
    const grades = grade(test, steps, value, initial);
    if (arm === "contract") {
      if (!grades.passed) throw new Error(`${test.id}: grader rejected the fixture's evidenced result`);
      const last = steps.at(-1)!;
      const wrongCitation = { ...last, action: { ...last.action, citation: "wiki/incorrect.md:1" } };
      const noEvidence = grade(test, [last], value, initial);
      const wrongSource = grade(test, [...steps.slice(0, -1), wrongCitation], value, initial);
      const wrongValue = grade(test, steps, 99, initial);
      if (noEvidence.passed || wrongSource.passed || wrongValue.passed) {
        throw new Error(`${test.id}: grader accepted a fabricated or wrong result`);
      }
    }
    const sumUsage = (key: keyof Usage) => sumReportedCounts(steps.map((step) => step.usage?.[key]));
    const usage = steps.some((s) => s.usage)
      ? { input: sumUsage("input"), cachedInput: sumUsage("cachedInput"), output: sumUsage("output") }
      : null;
    return {
      id: test.id,
      arm,
      replicate,
      value,
      ...grades,
      latencyMs: Math.round(performance.now() - started),
      usage,
      steps,
    };
  } finally {
    rmSync(fixture.root, { force: true, recursive: true });
  }
}

export type Trial = ReturnType<typeof trial>;
const trials: Trial[] = [];
function saveReport() {
  if (!values.out) return;
  const report = {
    schemaVersion: 1,
    engine: model ? values.engine : "scripted contract only",
    platform: `${process.platform} ${process.arch}`,
    bun: Bun.version,
    baseline,
    cue,
    cueSha256: createHash("sha256").update(cue).digest("hex"),
    maxTurns,
    trials,
  };
  const path = resolve(values.out);
  mkdirSync(dirname(path), { recursive: true });
  const partial = `${path}.${process.pid}.tmp`;
  writeFileSync(partial, JSON.stringify(report, null, 2) + "\n");
  renameSync(partial, path);
}
saveReport();
for (let replicate = 1; replicate <= (model ? repeats : 1); replicate++) {
  for (const [i, test] of cases.entries()) {
    const group: Arm[] = model ? [...active] : ["contract"];
    // Rotate arm order and run independent fresh fixtures for each decision trajectory.
    const rotate = (replicate + i - 1) % group.length;
    for (const arm of [...group.slice(rotate), ...group.slice(0, rotate)]) {
      const t = trial(test, arm, replicate);
      trials.push(t);
      saveReport();
      console.log(
        `${replicate} ${arm} ${test.id}: ${t.passed ? "grounded success" : "failed"}, ${t.memoryCalls} memory calls, ${t.latencyMs} ms`,
      );
    }
  }
}
