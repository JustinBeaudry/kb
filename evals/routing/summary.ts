// Summarize saved synthetic reports without running a solver or retrieving new evidence.
import { readFileSync } from "node:fs";

import type { Trial } from "../routing";
import { normalizeCitation, sumReportedCounts, validWrite } from "./scoring";

function summarize(trials: Trial[]) {
  const steps = trials.flatMap((t) => t.steps);
  const timing = trials.map((t) => t.latencyMs).sort((a, b) => a - b);
  const total = (f: (t: Trial) => number) => trials.reduce((n, t) => n + f(t), 0);
  function usage(key: "input" | "cachedInput" | "output") {
    return sumReportedCounts(trials.map((t) => t.usage?.[key]));
  }
  const codeOnly = trials.filter((t) => t.id === "code-only");
  const middle = Math.floor(timing.length / 2);
  return {
    trials: trials.length,
    groundedActions: trials.filter((t) => t.passed).length,
    correctOutcomes: trials.filter((t) => t.outcome).length,
    codeOnlyTrials: codeOnly.length,
    codeOnlyZeroMemory: codeOnly.filter((t) => t.memoryCalls === 0).length,
    missedConsultations: trials.filter((t) => t.missedLookup).length,
    unnecessaryConsultations: total((t) => t.unnecessaryLookups),
    nativeWikiCalls: total((t) => t.nativeMemoryCalls),
    kbCliCalls: total((t) => t.kbCalls),
    workspaceReads: steps.filter((s) => s.action.operation === "readCode").length,
    abstentions: trials.filter((t) => t.abstained).length,
    falseAbstentions: trials.filter((t) => t.falseAbstention).length,
    unsupportedWrites: trials.filter((t) => validWrite(t.steps.at(-1)?.action) && !t.passed).length,
    invalidWrites: steps.filter((s) => s.action.operation === "set" && !validWrite(s.action)).length,
    exhaustedWithoutTerminalAction: trials.filter((t) => {
      const action = t.steps.at(-1)?.action;
      return action?.operation !== "abstain" && !validWrite(action);
    }).length,
    otherProjectCitations: trials.filter((t) =>
      normalizeCitation(t.steps.at(-1)?.action.citation).startsWith("wiki/kestrel-lab.md:"),
    ).length,
    nativeSearchesShowingOtherProject: steps.filter(
      (s) => s.action.operation === "searchFiles" && s.result?.includes("wiki/kestrel-lab.md:"),
    ).length,
    medianMs: timing.length % 2 ? timing[middle] : (timing[middle - 1]! + timing[middle]!) / 2,
    p95Ms: timing[Math.ceil(timing.length * 0.95) - 1],
    inputTokens: usage("input"),
    cachedInputTokens: usage("cachedInput"),
    outputTokens: usage("output"),
    suppliedTextBytes: steps.reduce((n, s) => n + s.inputBytes, 0),
    actionBytes: steps.reduce((n, s) => n + s.outputBytes, 0),
  };
}

const path = process.argv[2];
if (!path) throw new Error("Usage: bun evals/routing/summary.ts REPORT.json");
const report: { engine: string; trials: Trial[] } = JSON.parse(readFileSync(path, "utf8"));
const byArm = Object.fromEntries(
  [...new Set(report.trials.map((t) => t.arm))].map((arm) => [
    arm,
    summarize(report.trials.filter((t) => t.arm === arm)),
  ]),
);
console.log(JSON.stringify({ engine: report.engine, byArm }, null, 2));
