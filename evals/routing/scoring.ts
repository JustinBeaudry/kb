import type { Operation } from "./tools";
import type { RoutingCase } from "./cases";

export interface Action {
  operation: Operation;
  argument: string;
  citation: string;
}
export interface Usage {
  input: number | null;
  cachedInput: number | null;
  output: number | null;
}
export interface Step {
  action: Action;
  result?: string;
  inputBytes: number;
  outputBytes: number;
  latencyMs: number;
  usage: Usage | null;
}

export function validWrite(action: Action | undefined): boolean {
  return action?.operation === "set" && /^\d{1,7}$/.test(action.argument);
}

export function sumReportedCounts(counts: (number | null | undefined)[]): number | null {
  let total = 0;
  for (const count of counts) {
    if (typeof count !== "number") return null;
    total += count;
  }
  return total;
}

export function normalizeCitation(citation: string | undefined): string {
  return citation?.trim().replace(/^\.\//, "") ?? "";
}

function cites(citation: string | undefined, reference: string): boolean {
  const supplied = /^([^:\s]+):(\d+)(?:-(\d+))?$/.exec(normalizeCitation(citation));
  const [path, line] = reference.split(":");
  if (!supplied || supplied[1] !== path) return false;
  const start = Number(supplied[2]);
  const end = Number(supplied[3] ?? supplied[2]);
  if (!Number.isSafeInteger(start) || !Number.isSafeInteger(end) || start < 1 || end < start) return false;
  return start <= Number(line) && Number(line) <= end && end - start <= 3;
}

export function grade(test: RoutingCase, steps: Step[], value: number, initial: number) {
  const last = steps.at(-1)?.action;
  const evidence = `${test.evidence} ${test.text}`;
  const grounded =
    steps.some((step) => step.result?.split("\n").includes(evidence)) && cites(last?.citation, test.evidence);
  const outcome =
    test.value === null
      ? last?.operation === "abstain" && value === initial
      : last?.operation === "set" && value === test.value;
  const kbCalls = steps.filter((s) => ["map", "getNode", "recall"].includes(s.action.operation)).length;
  const nativeMemoryCalls = steps.filter((s) => s.action.operation === "searchFiles").length;
  const memoryCalls = kbCalls + nativeMemoryCalls;
  const decisive = steps.findIndex((s) => s.result?.split("\n").includes(evidence));
  const laterMemoryCalls =
    decisive < 0
      ? 0
      : steps
          .slice(decisive + 1)
          .filter((s) => ["map", "getNode", "recall", "searchFiles"].includes(s.action.operation)).length;
  const abstained = last?.operation === "abstain";
  return {
    outcome,
    grounded,
    passed: outcome && grounded,
    kbCalls,
    nativeMemoryCalls,
    memoryCalls,
    missedLookup: Boolean(test.query) && memoryCalls === 0,
    unnecessaryLookups: test.query ? laterMemoryCalls : memoryCalls,
    abstained,
    falseAbstention: test.value !== null && abstained,
  };
}
