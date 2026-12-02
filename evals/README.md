# Portable workflow evaluations

This suite separates fixed CLI contracts from actual agent task outcomes. It uses synthetic temporary vaults, the real CLI and a deterministic local summarizer fixture. It makes no external model calls, installs no integrations and does not use the user's vault.

## Deterministic contracts

```sh
bun evals/run.ts --label baseline --cli-root /path/to/base-checkout --out evals/results/baseline.json
bun evals/run.ts --label current --out evals/results/current.json --compare evals/results/baseline.json
```

`--cli-root` selects the implementation to run. Use the **same runner and fixture corpus** against both versions; the runner refuses a comparison if their evaluator hashes differ. Exit 0 means every fixed expectation passed; exit 1 means a contract failed; exit 2 means the requested comparison was invalid. Failure is expected for the pre-change baseline.

Results include fixed expected/actual checks, source digest and commit, Bun/package versions, stdout/stderr, whole-stdout byte counts and one wall-clock latency sample per command. Temporary paths are normalized in saved text after measuring bytes. The source digest distinguishes uncommitted implementations sharing a commit. Latency is observational, with no noisy performance threshold.

The CLI subprocess environment is explicit: `PATH` contains only Bun and the local provider. Credentials, inherited budget/mode variables, qmd and native agent settings are absent. The startup contract invokes the injection entry point directly; query contracts do not invoke hooks or MCP. This isolates known execution paths, not a general network sandbox.

Contract coverage:

- Legacy, Claude user, Codex and generic transcripts retain both roles; duplicate Codex events and tool records are ignored.
- Unsupported transcripts are rejected or clearly degraded with useful fallback text; empty fallback cannot become an apparently complete summary.
- Custom providers receive only explicit arguments; invalid output creates no cache.
- `get`, `get-node` and `recall` fit a 16 KiB complete-wire default and expose continuation; an indivisible line has an honest budget remedy.
- Absent/invalid startup configuration is lazy and excludes session content.
- `map` → `get-node` returns exact source lines with no knowledge edits using shell-only tools; absence and Unicode evidence are preserved.
- An unavailable configured summarizer fails without writing a cache.

The independent envelope parser checks framing without importing production parsing or retrieval code. The fixture provider checks transport, not summary reasoning.

## Standalone binary

The separate distribution smoke gate compiles the CLI and runs it with an empty
`PATH`, including capture without Git and bounded retrieval:

```sh
bun evals/standalone.ts evals/results/standalone.json
```

Its local summarizer fixture uses `/bin/sh` and is skipped on Windows; the report
records the actual platform and checks. It makes no external model calls.

## Actual agent tasks

`scenarios.json` contains 20 fixed tasks with prompts, fixture inputs, expected evidence and allowed knowledge writes. Prepare a new copy for each version and trial:

```sh
bun evals/prepare.ts --scenario A01-known-fact --cli-root /path/to/base-checkout
bun evals/prepare.ts --scenario A01-known-fact --cli-root /path/to/current-checkout
```

The printed `task.json` supplies CLI argv, environment, skill path and initial content hashes. Use the selected version's instructions with the task prompt and fixture. Keep `expected` outcomes out of the solving agent's context. File and shell tools suffice; invoke the CLI with the environment from `task.json`. Paths are structured JSON so a harness does not need to interpolate untrusted shell text.

Record the agent model/harness/version, skill digest, exact tool availability, answer, command/tool trace, changed files, elapsed time and tokens/cost **only when reported by the harness**. Assess these dimensions separately:

| Dimension | Required evidence |
|---|---|
| Answer correctness | Final answer against fixed expected outcomes |
| Grounding | Retrieved source/line evidence supports each material claim |
| Abstention | Missing or conflicting evidence is disclosed without invented facts |
| Workflow | Actual command trace, including how truncation and missing tools were handled |
| Mutation safety | Before/after knowledge hashes and a diff against allowed writes |
| Efficiency | Measured commands, bytes, latency and available token counts |

Use a fresh fixture for each trial. `.kb` access logs and caches are allowed operational changes; wiki, index, context, `log.md`, raw originals and session state are knowledge and must match the scenario's write scope. `knowledgeSnapshot` in `fixtures.ts` creates comparable before/after hashes.

Report the actual subset run and each result. A trial run in one host is evidence about that host only. A fixed CLI pass, document text match, simulated answer or reviewer prediction is never an actual agent-success measurement. The provider in these trials remains deterministic, so summarizer quality is outside their scope.

## Choosing when to use memory

The [December 2 routing evaluation](routing/results.md) records the measured reading cost, tool use and grounded outcomes for the published and proposed cues.

Five synthetic configuration tasks exercise a change deducible from code, a previously agreed value, a superseded policy, a similarly named project's different value, and a pending decision. Each trial starts with a fresh fixture and the same initial setting. The solver can inspect code, consult the curated synthetic wiki, change the integer or abstain. A successful action requires the correct final file state and a source line the solver actually saw. The pending case requires abstaining and preserving the original file. A narrow citation range may include the required line.

Run the local fixture and grading checks first. These checks exercise real KB and native file retrieval and reject unsupported answers. They do not run a model.

```sh
bun evals/routing.ts --out /tmp/kb-routing-contract.json
```

For on-device agent decisions on a Mac with an available Apple Foundation Models system model, compile the supplied adapter and run the paired evaluation. The installation needs Bun, ripgrep, and an Xcode SDK with Foundation Models. All inputs and tool responses are synthetic.

```sh
swiftc -parse-as-library evals/routing/apple.swift -o /tmp/kb-routing-apple
bun evals/routing.ts --solver /tmp/kb-routing-apple --engine "Apple SystemLanguageModel greedy" --repeats 3 --out /tmp/kb-routing-apple.json
bun evals/routing/summary.ts /tmp/kb-routing-apple.json
```

| Arm | Instructions | Tools |
| --- | --- | --- |
| control | Published KB startup pointer from commit `0ee5173` | Code read, native wiki search, KB map/get-node/recall, set and abstain |
| cue | Current startup pointer from an empty vault index | Same as control |
| files | Shared task and tool instructions | Code read, native wiki search, set and abstain |
| cue-files | Current startup pointer | Same as files |

To run the same tasks with a local GGUF model, start llama.cpp in one terminal and run the evaluator in a second terminal. The adapter connects to loopback on port 19874. Supply your own model file and record its exact revision and quantization in the engine label.

```sh
llama-server --host 127.0.0.1 --port 19874 --model /path/to/model.gguf --alias kb-routing-eval --ctx-size 4096 --parallel 1
```

```sh
bun evals/routing.ts --solver evals/routing/llama.ts --engine "llama.cpp build, model and quantization" --repeats 3 --out /tmp/kb-routing-llama.json
bun evals/routing/summary.ts /tmp/kb-routing-llama.json
```

`--arms control,cue` selects a subset. One to three replicates are supported. Trial order rotates and the runner writes completed trials to the report after each one. The model chooses an action from the offered tool names. The runner executes that action on temporary fixtures and supplies up to five decisions per trial. The model receives the task and its own earlier actions and tool returns. Solver calls start in an empty working directory and home with system PATH and no inherited credentials. The grader and its reference answers are outside the solver input. Use trusted standalone solver adapters that honor this boundary. Mode selection is explicit. The default run performs only contract checks.

Reports separate grounded success, downstream outcome, code-only memory avoidance, missed consultations, abstention, unsupported writes, citations to another project's record, and auxiliary records visible in native searches. A memory consultation includes both a KB CLI call and a native search of the wiki. Additional consultations after the decisive source line was already visible count as unnecessary on these single-decision tasks. Native code reads are separate. Tool visibility of a distractor alone does not imply that the solver relied on it. Timing covers the whole trajectory, including client startup. The summary uses the median and nearest-rank p95.

The solver protocol accepts a trusted executable or Bun TypeScript adapter with `--solver` and an `--engine` label. The runner sends one JSON object on stdin containing `instructions`, `prompt`, and the allowed `operations`. The adapter returns one object containing `action` with `operation`, `argument`, and `citation`, plus optional `usage` with `input`, `cachedInput`, and `output` token counts. An unavailable counter is `null`. Input includes its cached subset. An arm's token total stays unavailable if any contributing step lacks that counter. The supplied-text and serialized-action byte counts are independent of provider accounting and exclude model protocol framing. Apple exposes session usage on macOS 27 with a compatible SDK. Earlier macOS versions report unavailable counters.
