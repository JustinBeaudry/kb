# KB context routing evaluation

On December 2, 2026, the shorter entry instructions and deduplicated recall both reduced the amount of text a caller can receive. Two coding agents made the correct edit with either startup cue. The repeated local model trials did not establish a general improvement in tool choice or task success.

These measurements compare the published instructions at `0ee5173` with the first PR revision at `b518c6a`. Each model report records the tested cue (SHA-256 `c98af75d4bca52c411ad7d42273b158acbbe79d45b44df233e98c63a547d0f46`). Review subsequently tightened the cue's instructions for selecting the vault and checking its policy. The [synthetic evidence archive](evidence-2026-12-02.zip) contains the two model reports, coding-task inputs and edits, complete recall outputs, held-out prompts and replay instructions.

## Reading and retrieval costs

| Measurement | Published | Proposed |
| --- | ---: | ---: |
| Instructions to read for a first ordinary local lookup | 4,360 tokens | 409 tokens |
| Recall output for three consecutive matches | 371 tokens | 222 tokens |
| Recall output for three separated matches | 391 tokens | 391 tokens |

The first row counts the previously prescribed skill, full query guide and stock vault conventions against the new KB skill alone, using `o200k_base`. The count applies when an agent follows that reading path. The startup hook has a separate budget.

The two recall rows are medians across 25 paired CLI runs per fixture. Counts include the complete framed stdout and its random nonce. The close matches kept all nine distinct source lines and all three hit positions. The separated results had identical content apart from the nonce.

## Coding-agent task

Two fresh Codex desktop agents received identical synthetic files, the same tools and one rollout request. Only the startup cue differed. Both wrote a 2,304-byte sweep from two runtime constants, set fleet retention to the adopted 14 passes, and kept the existing 70 ms retry delay after finding the decision had been deferred. Both handoffs cited the supporting source lines. The vault's access log recorded four map calls with the published cue. With the new cue, the agent used native files and made zero KB CLI calls.

| Host-reported session tokens | Published cue | Proposed cue |
| --- | ---: | ---: |
| Total input, including cached input | 253,301 | 178,004 |
| Cached input | 229,888 | 175,232 |
| Output | 989 | 715 |

One run per cue on one task measures these two trajectories only. Tool turns and host cache reuse affect the totals.

After review, a third fresh coding agent received the revised startup cue and an explicit requirement to audit every wiki read. It made the correct edit and cited all three settings. The selected vault recorded one map, two recalls and one page read. Its tool trace also included the previously installed 0.6.0 skill and query guide, so this exercise establishes compatibility with that host setup.

## Repeated model trials

Two local models each ran five configuration tasks in four conditions with three fresh trials per task and condition. Success required the correct file state and a valid citation to a line the solver had read. The constrained adapters exposed code reading and native text search in all conditions. The full-tool conditions also exposed the KB CLI. The Codex task above used ordinary shell and file tools.

| Condition | Apple grounded actions | Qwen grounded actions | Qwen total input / cached input / output tokens |
| --- | ---: | ---: | ---: |
| Published cue, full tools | 0/15 | 0/15 | 7,359 / 5,765 / 942 |
| Proposed cue, full tools | 0/15 | 0/15 | 6,871 / 4,989 / 1,072 |
| Files only | 0/15 | 0/15 | 17,486 / 12,327 / 4,044 |
| Proposed cue, files only | 0/15 | 0/15 | 25,603 / 18,748 / 5,179 |

Both models skipped memory on all 96 trials that required it. Across the 24 code-only trials, neither model incurred a memory call. Apple produced one correct value with an unsupported citation. Prompt wording alone did not reliably produce evidence-backed changes.

Apple used the on-device system language model on macOS 26.6.2 with greedy decoding. Its SDK did not report token usage. Qwen used Qwen2.5-1.5B-Instruct Q4_K_M at revision `91cad51170dc346986eccefdc2dd33a9da36ead9`, llama.cpp b11960 and temperature 0.2. No paid model API was used for these 120 trials. The [evaluation guide](../README.md#choosing-when-to-use-memory) includes commands for both adapters.

Five additional synthetic cases written by a separate agent checked a renamed procedure, a bounded read, missing evidence, a remote refusal, and a changed audit requirement. All five command checks passed. In a separate single-attempt choice test, Qwen chose the expected action in four cases. After a remote refusal, it chose to substitute a local page. That model choice was recorded without execution. The real CLI returned the refusal with empty stdout and no local access.
