---
title: "feat: Add remote KB Chrome web clipper and subscription ingestion"
type: feat
status: active
date: 2026-11-30
origin: docs/brainstorms/2026-11-30-remote-kb-web-clipper-requirements.md
---

# feat: Add remote KB Chrome web clipper and subscription ingestion

> Execute these units with Superpowers after plan approval. Start service, domain, and handler work with a failing test. Finish each unit with its verification gate.

## Overview

Add a lean Chrome Manifest V3 extension (`integrations/chrome-clipper/`) powered by Obsidian Web Clipper's standalone `defuddle` extraction engine, a role-separated `/v1/clips` inbox on the `kb` server, and an asynchronous subscription-backed ingestion worker (`kb remote ingest-clips`, plus `/mcp` tool parity). Together, these replace manual "clip in Obsidian -> copy -> paste into LLM" steps with a two-click browser capture that reuses the owner's flat-rate AI subscription (an isolated local CLI or an authenticated `/mcp` client) without provider API keys or weakened trust boundaries.

---

## Problem Frame

Capturing web pages into remote `kb` currently requires clipping locally into Obsidian, copying the Markdown, and pasting it into an LLM chat to reconcile and file (see the [clipper requirements](../brainstorms/2026-11-30-remote-kb-web-clipper-requirements.md)). Browser-embedded LLM clippers require separate pay-per-token API keys, whereas the owner already authenticates flat-rate subscriptions via local CLIs (`claude`, `codex`) and remote `/mcp` connectors (`docs/integrations/clients.md`).

Inspecting `server/internal/service/` also showed that `kb`'s existing `candidate` and `artifact` records enforce strict per-`ClientID` isolation: a second client cannot `fetch` another client's unverified task artifact, update another client's candidate revision, or discover another client's candidates without `ShareCandidates: true` (which exposes raw un-distilled text in normal `orient`/`search` results and caps discovery at 50 seed records). Adding a dedicated `/v1/clips` inbox backed by encrypted `:Artifact` storage preserves `kb`'s collector-vs-agent separation while giving both the CLI worker and `/mcp` agents clean queue semantics.

---

## Requirements Trace

- R1. Extract clean Obsidian-compatible Markdown (headings, links, code blocks, callouts, math, tables, footnotes) with YAML frontmatter (`title`, `source`, optional `author`/`published`, `clipped_at`).
- R2. Default extraction to active text selection when non-empty (retaining page frontmatter), with a one-click toggle in the popup to switch to the full page.
- R3. Extract from the active tab's live rendered DOM so authenticated, paywalled, and dynamic SPA pages convert accurately without unauthenticated re-fetches.
- R4. Present a compact three-part popup: remembered target `kb` project selector, optional free-text ingestion note ("what matters here"), and editable Markdown preview.
- R5. Authenticate against a configured remote `kb` HTTPS origin (`http://127.0.0.1` / `[::1]` allowed for local testing) using scoped, revocable credentials with zero owner authority and zero checked-in secrets.
- R6. Provide immediate staging success or actionable error feedback without losing unsent popup edits, and handle duplicate submissions idempotently.
- R7. Stage captured Markdown and metadata to remote `kb` immediately without a browser LLM wait. Measure the sub-second target with the AE1 selection fixture on a configured remote.
- R8. Preserve the exact source Markdown as submitted artifact evidence in the inbox. File all distilled claims as candidates with submitted evidence trust. This interprets the requirements’ “candidate” wording for the raw source as unverified evidence, with a candidate claim created when the source is distilled.
- R9. Enforce remote `kb` byte/size bounds and project capture policy (`paused`, `excluded_paths`, `spool_limit_bytes`) with clear UI feedback.
- R10. Reuse the owner's flat-rate AI subscription via a configurable local CLI executable (following `src/lib/summarizer.ts`) and/or an interactive `/mcp`-connected client, requiring zero pay-per-token API keys.
- R11. Reconcile clips against existing project memory (`orient`/`search`) before filing, honor the optional ingestion note, and cite the staged web-clip `:Artifact` as provenance evidence.
- R12. Track processed clips durably and idempotently across repeated/scheduled runs while keeping failed clips visible/retryable and preserving the staged Markdown artifact.

**Origin actors:** A1 (Owner / Browser User), A2 (Chrome Clipper Extension — collector role), A3 (Subscription Ingestion Worker / `/mcp` Agent — agent role)
**Origin flows:** F1 (Connect extension to remote `kb`), F2 (Clip web page or selection to remote `kb`), F3 (Asynchronous subscription ingestion)
**Origin acceptance examples:** AE1 (covers R2, R4, R7 — selection clip + remembered project + sub-second stage), AE2 (covers R4, R10, R11 — ingestion note steers subscription CLI distillation with memory dedup + artifact citation), AE3 (covers R8 — prompt-injection page cannot escalate trust or hijack local CLI tools)

---

## Scope Boundaries

- No fork of the `obsidianmd/obsidian-clipper` repository UI, template language, CSS selector builder, or multi-browser Xcode/Firefox build tree (see the [clipper requirements](../brainstorms/2026-11-30-remote-kb-web-clipper-requirements.md)).
- No on-page multi-highlighter mode in v1 (standard selection `R2` + editable preview `R4` only).
- No in-browser LLM calls or pay-per-token provider API key configuration.
- No unofficial scraping or replay of `claude.ai` / `chatgpt.com` browser session cookies.
- No Firefox or Safari builds in v1 (Chromium Manifest V3 only).
- No automatic promotion of web-sourced claims to `verified`.

### Deferred to Follow-Up Work

- Chrome Web Store publishing automation: v1 ships reproducible unpacked/zipped extension build artifacts (`integrations/chrome-clipper/dist/`) with a pinned dev manifest key; store listing automation can follow once daily usage settles.

---

## Context & Research

### Relevant Code and Patterns

- `sdk/typescript/src/runtime.ts` and `sdk/typescript/src/kb.ts`: Zero-dependency `fetch` client (`KBClient`, `KBError`) generated from `server/api/openapi.yaml` via `scripts/generate-sdk.ts`. Already 100% browser/MV3-compatible (`canonicalOrigin`, `redirect: "error"`, 16 MiB response cap).
- `server/internal/domain/oauth.go`, `server/internal/service/oauth_request.service.go`, and `server/internal/handler/oauth_grant.handler.go`: Dynamic client registration (`POST /oauth/register`) accepts `https://<ext-id>.chromiumapp.org/...` from `chrome.identity.getRedirectURL()`. `OAuthCollectorCapabilities` (`policy:read`, `status:read`, `artifacts:write`) is already enforced on `resource = <origin>/v1`.
- `server/internal/service/capture.service.go` and `server/internal/repository/evidence.repository.go`: Encrypted `:Artifact` staging (`<= 8 MiB`), `CapturePolicy` checks (`paused`, `excluded_paths`, `spool_limit_bytes`), and tombstone checks (`Tombstone`, `SourceTombstone`, `TaskTombstone`).
- `server/internal/service/memory.service.go` and `server/internal/repository/memory.repository.go`: `SubmitCandidate` requires `artifact.Scope == candidate.Scope` (`{ProjectID, TaskID, SessionID}`) and atomically assigns `TaskCheckpointOwner` to the first *agent* that writes a candidate on `{ProjectID, TaskID}` (`// The owning client is the task's atomic owner, not an evidence uploader`).
- `server/migrations/migrations.go`, `server/internal/platform/graph/connect.go`, and `server/cmd/kb-supervisor/runtime.go`: Both `connect.go` and `kb-supervisor/runtime.go` concatenate embedded `.cypher` migrations so runtime schema initialization and backup schema digests stay identical.
- `src/lib/summarizer.ts`: Pattern for spawning external subscription CLIs (`Bun.spawn` with `detached: true` POSIX process group, prompt over `stdin`, deadline race, `process.kill(-pid, "SIGKILL")` cleanup, untrusted-input preamble, strict output validation).
- `src/commands/remote.ts`, `src/commands/transfer.ts`, and `src/services/vault-sync.service.ts`: `citty` command factory pattern (`createRemoteCommand(deps)`), `--every <minutes>` (`5..1440`) scheduled loop with `AbortController` (`SIGINT`/`SIGTERM`), per-iteration Keychain credential reload, and sanitized JSON stderr diagnostics.
- `deploy/tsconfig.json` and `.github/workflows/memory-ci.yml`: Pattern for typechecking a non-Bun subproject (`bunx tsc --project ... --noEmit`) alongside root `bun run lint` and `bun run test`.

### Institutional Learnings

- **Prompt injection via untrusted inputs (`docs/threat-model.md`, `src/lib/summarizer.ts`):** Agentic CLIs (`claude -p`, `codex exec`) enable shell/file/MCP tools by default unless explicitly restricted. The configured CLI adapter must enforce tool and process isolation. The server assigns clip scope, candidate status, and evidence references.
- **Closed log vocabulary (`docs/runbooks/observability.md`, `docs/threat-model.md`):** Server logs drop any attribute or message outside the allowlist; URLs, titles, ingestion notes, Markdown bodies, and bearers must never enter `slog` lines.
- **Single-use refresh rotation (`server/internal/service/oauth_token.service.go`):** Presenting a rotated refresh token twice revokes the entire OAuth grant immediately; MV3 token refreshes must be serialized through a single background lock (`navigator.locks`).
- **CORS vs `Origin` on `/v1` and `/mcp` (`server/internal/handler/mcp_http.handler.go`, `public_guard.go`):** `/mcp` rejects any `Origin` header (`403`), whereas `/v1/*` allows extension `Origin` headers and relies on MV3 `optional_host_permissions` to bypass browser CORS preflights.
- **Tombstone permanence (`docs/runbooks/migration.md`, `docs/runbooks/privacy.md`):** `410 deleted` responses (tombstoned source digest or task) must never be retried under a newly minted ID.

### External References

- `kepano/defuddle` (`defuddle/full` entry point): Browser TypeScript bundle providing live-DOM clutter removal, MathML-to-LaTeX, code-block language normalization, callouts, footnotes, structured metadata (`title`, `author`, `published`, `site`, `description`), and direct Markdown serialization (`markdown: true`).
- Chrome 116+ keeps the service worker alive during `launchWebAuthFlow`. Keep PKCE state in session storage. An interrupted browser auth interaction requires a fresh login.

---

## Key Technical Decisions

| Decision | Chosen Path | Why It Won Over Alternatives |
|---|---|---|
| Queue & role boundary | Add `/v1/clips` server inbox (`stageClip`, `listClips`, `fetchClip`, `completeClip`) + MCP read/complete parity | The browser uses a collector grant. The inbox remains available with candidate sharing off, preserves 8 MiB of encrypted source Markdown, and exposes source reads only to authorized ingestion agents. |
| Artifact-to-candidate scope alignment | Stage each clip's `:Artifact` under deterministic `Scope { ProjectID, TaskID: "clip-" + clipID, SessionID: "" }` | Satisfies `MemoryService.Submit`'s `artifact.Scope == candidate.Scope` invariant (`server/internal/service/memory.service.go`) without relaxing cross-task isolation: the collector uploads the artifact without claiming `TaskCheckpointOwner`, and the winning completion claims `TaskCheckpointOwner` when filing distilled candidates. |
| Extraction engine & placement | Run `defuddle/full` inside an isolated-world MV3 content script on the live tab DOM (`see origin`) | Preserves logged-in/paywalled DOM state and `getComputedStyle` visibility heuristics (`R3`), avoids page CSP `eval` restrictions, and outputs Obsidian-compatible Markdown (`R1`) without maintaining a 25k-LOC `obsidian-clipper` fork. |
| Browser auth & MV3 lifecycle | Background-SW-owned OAuth 2.1 + PKCE (`chrome.identity.launchWebAuthFlow`) with `chrome.storage.session` state + masked bearer fallback | Uses the Chrome 116+ OAuth keepalive during the 10-minute host approval window, prevents refresh-token double-use revocations via `navigator.locks`, and supports local `127.0.0.1` testing when `KB_PUBLIC_URL` is unset. |
| Subscription ingestion | Use an explicitly configured, isolated CLI adapter or an authenticated MCP subscription client | The CLI receives bounded data and emits draft text. The server controls scope, evidence, and trust. |

---

## Open Questions

### Resolved During Planning

- **Collector vs agent credential topology (`origin` Deferred #1):** Resolved by `/v1/clips`. Chrome holds one collector grant (`artifacts:write policy:read status:read` on `<origin>/v1`); the CLI worker (or `/mcp` client) holds one standard agent grant (`policy:read status:read retrieval:read evidence:read candidate:write`).
- **Chrome OAuth redirect & unpacked dev ergonomics (`origin` Deferred #2):** Use `chrome.identity.getRedirectURL("oauth2")` (`https://<ext-id>.chromiumapp.org/oauth2`) with `POST /oauth/register`, pin a deterministic development `"key"` in `manifest.json` so unpacked dev builds keep a stable `<ext-id>`, and provide an optional masked 64-hex bearer mode in extension settings for local `127.0.0.1` servers running without `KB_PUBLIC_URL`.
- **Queue state & idempotency (`origin` Deferred #3):** `:Clip` graph nodes track `status` (`pending` | `ingested` | `failed`), `revision`, `attempts`, and `artifactID`, ordered by `(createdAt, id)` with cursor pagination (`limit <= 50`)—eliminating the 50-seed retrieval cap. `POST /v1/clips/{id}:complete` uses `expected_revision` compare-and-set.
- **CLI configuration** Ship `kb remote ingest-clips` in one-shot and scheduled modes. Require an explicitly configured isolated adapter through `KB_INGEST_COMMAND` and `KB_INGEST_ARGS`. Keep summarizer settings independent.
- **`defuddle` bundle entry point (`origin` Deferred #5):** Use `defuddle/full` bundled via `Bun.build({ target: "browser" })` into an isolated-world content script so Markdown + MathML-to-LaTeX work offline in-tab without external CDN requests or page-CSP conflicts.

### Deferred to Implementation

- **Provider acceptance** Verify one authenticated subscription CLI in an enforced isolation profile before advertising CLI support. Document the validated environment. MCP is the interactive path on hosts without a validated adapter.
- **Exact CSS layout sizing of the popup (`integrations/chrome-clipper/src/popup/`):** Tune textarea/preview height and dark/light CSS variables against Chrome's `800x600` popup viewport ceiling during implementation.

---

## Output Structure

```text
integrations/chrome-clipper/
  manifest.json
  package.json
  tsconfig.json
  README.md
  scripts/
    build.ts
  public/
    icons/
      icon-16.png
      icon-32.png
      icon-48.png
      icon-128.png
  src/
    shared/
      types.ts
      frontmatter.ts
      bytes.ts
    content/
      extract.ts
    background/
      oauth.ts
      storage.ts
      service-worker.ts
    popup/
      popup.html
      popup.css
      popup.ts
server/
  migrations/
    018_clips.cypher
  internal/
    domain/
      clip.go
    repository/
      clip.repository.go
      clip_integration_test.go
    service/
      clip.service.go
      clip.service_test.go
    handler/
      clip.handler.go
      clip.handler_test.go
src/
  services/
    clip-ingest.service.ts
  gateways/
    claude.gateway.ts
    clip.gateway.ts
tests/
  chrome-clipper-extract.test.ts
  chrome-clipper-auth.test.ts
  clip-ingest.test.ts
```

---

## High-Level Technical Design

> *This illustrates the intended approach and is directional guidance for review, not implementation specification. The implementing agent should treat it as context, not code to reproduce.*

```mermaid
sequenceDiagram
    actor A1 as A1 Owner (Chrome)
    participant CS as Content Script (defuddle/full)
    participant SW as Extension Popup + SW (A2)
    participant API as Remote KB Server (/v1 + /mcp)
    participant A3 as Subscription Worker / MCP Agent (A3)

    A1->>CS: Open clipper (optional text selection)
    CS-->>SW: Obsidian Markdown + YAML frontmatter + metadata
    A1->>SW: Confirm project, optional note, edited preview -> Clip
    SW->>API: POST /v1/clips (collector bearer: artifacts:write)
    Note over API: Encrypt & store Artifact (<= 8 MiB)<br/>Scope {project_id, task_id: "clip-"+id}<br/>Create :Clip {status: "pending"}
    API-->>SW: 201 {clip_id, artifact_id, status: "pending"}

    A3->>API: GET /v1/clips?project_id=...&status=pending (agent bearer)
    API-->>A3: Pending clip page + cursor
    A3->>API: Read staged Markdown (bounded REST download or MCP passages)
    A3->>API: POST /v1/retrieval:orient + :search (existing project memory)
    Note over A3: Isolated subscription CLI or authenticated MCP client<br/>Untrusted Markdown and collector-provided note<br/>Host validates JSON claim drafts
    A3->>API: POST /v1/clips/{id}:complete (expected revision and draft batch)
    Note over API: Commit candidates and clip receipt together
```

### `/v1/clips` Wire & State Sketch (Directional)

- Derive clip identity from the project, normalized source URL, ingestion note, and a Markdown fingerprint that excludes only the generated top-level `clipped_at` value. Hash the exact submitted bytes separately for artifact integrity and preserve the first accepted Markdown verbatim. Do not normalize ambiguous or invalid edited frontmatter for deduplication. Keep the deterministic task ID and bounded source locator.
- **State machine on `:Clip`:**
  - `pending` -> `ingested` commits a bounded candidate batch and the completion receipt in one transaction. Replay of the same completion request returns the receipt. A different batch for a completed revision returns a conflict.
  - `pending` -> `pending` (recoverable failure increments `attempts` and records closed-set `last_error_code` up to `MAX_CLIP_ATTEMPTS = 3`)
  - `pending` -> `failed` on the third recorded content failure. `outcome: "retry"` resets a failed clip to pending using its current revision. Operator cancellation, maintenance, and credential or provider configuration failures leave attempts unchanged.
  - Any state -> hidden/`410 deleted` when project, task, artifact, or `SourceTombstone` exists.

---

## Implementation Units

- [x] U1. Establish and verify the server inbox contract.
- [x] U2. Build and verify the extraction bundle.
- [x] U3. Connect and stage clips from the extension service worker.
- [x] U4. Verify the popup and draft recovery in unpacked Chrome.
- [ ] U5. Verify subscription ingestion and replay behavior.
- [ ] U6. Verify the full workflow and document setup.

```mermaid
flowchart TB
    U1["U1: Server /v1/clips Inbox, MCP Parity & SDK Codegen"]
    U2["U2: Chrome MV3 Scaffold & defuddle Extraction"]
    U3["U3: MV3 Background OAuth/Bearer & Staging Transport"]
    U4["U4: Compact Clipper Popup & Draft Persistence"]
    U5["U5: Sandboxed CLI Subscription Worker (ingest-clips)"]
    U6["U6: Documentation, Runbooks & Contract Gates"]

    U1 --> U3
    U2 --> U3
    U2 --> U4
    U3 --> U4
    U1 --> U5
    U1 --> U6
    U4 --> U6
    U5 --> U6
```

- U1. **Server `/v1/clips` Inbox Contract, Graph Storage, MCP Tools & SDK Codegen**

**Goal:** Add the first-class project clip inbox on the Go server so collector credentials can stage up to 8 MiB of Markdown + metadata without memory-read or claim-write authority, and agent credentials (REST or `/mcp`) can list, read in bounded byte ranges, and complete clips while citing the staged `:Artifact`.

**Requirements:** R5, R6, R7, R8, R9, R10, R11, R12 (supports F2, F3, AE3)

**Dependencies:** None

**Files:**
- Create: `server/migrations/018_clips.cypher`
- Create: `server/internal/domain/clip.go`
- Create: `server/internal/repository/clip.repository.go`
- Create: `server/internal/repository/clip_integration_test.go`
- Create: `server/internal/service/clip.service.go`
- Create: `server/internal/service/clip.service_test.go`
- Create: `server/internal/handler/clip.handler.go`
- Create: `server/internal/handler/clip.handler_test.go`
- Modify: `server/migrations/migrations.go`
- Modify: `server/migrations/migrations_test.go`
- Modify: `server/internal/platform/graph/connect.go`
- Modify: `server/cmd/kb-supervisor/runtime.go`
- Modify: `server/internal/repository/lifecycle.repository.go`
- Modify: `server/api/openapi.yaml`
- Modify: `server/internal/handler/api.gen.go`
- Modify: `server/internal/gateway/memoryapi/client.gen.go`
- Modify: `server/internal/service/memory.service.go` and its tests
- Modify: `server/internal/handler/identity.handler.go` and `server/internal/handler/mcp_http.handler.go`
- Modify: `server/internal/handler/mcp.handler.go`
- Modify: `server/internal/handler/mcp.handler_test.go`
- Modify: `server/cmd/server/main.go`
- Modify: `src/generated/memory-api.ts`
- Modify: `sdk/typescript/src/kb.ts`
- Modify: `sdk/python/src/kb_client/client.py`
- Modify: `integrations/function-tools/openai.json`
- Modify: `integrations/function-tools/gemini.json`
- Test: `tests/sdk.test.ts`

**Approach:**
- Define the route contract in `server/api/openapi.yaml`. Stage uses a bounded Base64 JSON field with an 8 MiB decoded Markdown limit and a 12 MiB wire limit in `identity.handler.go`. Test exact limits and the `413` response before decoding. List keeps cursor pagination. REST reads return clip metadata plus the bounded, digest-verified Markdown as Base64 for the CLI. Keep the metadata-only read available for reconciliation after an ambiguous completion. MCP reads keep UTF-8 passage pagination and budget the complete JSON-RPC frame.
- Completion takes `expected_revision` and an outcome of `ingested`, `failed`, or `retry`. An ingestion request accepts up to 16 drafts with a 64 KiB total text limit and a 512 KiB complete wire envelope for both REST and MCP requests. Each draft contains text, kind, and optional entity IDs. Validate the entire batch before opening the final transaction. The server derives candidate IDs, scope, evidence, and submitted trust from the clip record and reuses MemoryService’s transaction-scoped authorization and write invariants.
- Acquire a write lock on the clip before checking its revision. Write all candidates and the completion receipt in the same graph transaction, so a rollback leaves the clip pending with zero candidate writes. A request fingerprint binds an exact replay to its original principal, revision, outcome, and normalized batch. A replay returns the prior receipt after reauthorization and deletion checks. Competing requests cannot both commit, and a generic `409` remains an error. Reserve clip tasks for this write path so ordinary candidate submissions cannot claim them while a clip is pending. Cover rejection of out-of-band candidate writes against a reserved clip task in U1.
- Add the REST principal routes and MCP principal adapter, capability checks, audit allowlist, and frame-size tests in the same unit.
- Enforce capability boundaries in `ClipService`:
  - `StageClip` requires `artifacts:write` on the resolved `project_id` (inferring the credential's sole project when `project_id` is omitted, matching `default_project` semantics across `/v1`). Validates `digest` == SHA-256 of UTF-8 `markdown` (`1..8,388,608` bytes), `title` (`<= 1024` bytes), `source_url` (`<= 8192` bytes, `http:`/`https:` scheme only), optional `ingestion_note` (`<= 16,384` bytes), and `CapturePolicy` (`!paused`, `policy.Revision != ""`, `excluded_paths` against `clips/<clip_id>.md`, `spool_limit_bytes`). Reserve the logical clip ID first using the existing artifact upload lease and reconciliation. Publish the ready artifact link and visible queue entry in one graph transaction after external object I/O. Recheck authorization, policy revision, and tombstones before publication. Concurrent collectors and retries converge on one published artifact. Reconcile abandoned reservations through capture cleanup.
  - `ListClips`, `ReadClip`, and `CompleteClip` require `evidence:read` and `candidate:write` on the project (never accessible to a collector credential), re-checking authorization and tombstones both before and after object-store reads (mirroring `FetchEvidence`).
- Wire `018_clips.cypher` (`:Clip` uniqueness constraint on `id` and composite index on `(projectID, status, createdAt, id)`) identically in `migrations.go`, `connect.go`, and `kb-supervisor/runtime.go`, and include `:Clip` in `lifecycle.repository.go` project/task deletion and empty-store checks.
- Expose `memory_list_clips`, `memory_read_clip`, and `memory_complete_clip` on `MCPServer` (with data-not-instructions safety descriptions matching existing tools) and regenerate all OpenAPI + function-tool artifacts in lockstep.
- Keep server `slog` calls strictly within the closed log schema (no URLs, titles, notes, or Markdown in log attributes).

Define the consumer-owned service interface and OpenAPI contract first. Write and run a failing service or handler test before each implementation slice. Regenerate the SDKs from the verified contract.

**Patterns to follow:**
- `server/internal/service/capture.service.go` (artifact staging, `CapturePolicy` validation, tombstone checks)
- `server/internal/service/retrieval.service.go` (UTF-8 boundary-safe byte-range slicing and pre/post-read reauthorization)
- `server/internal/handler/mcp.handler.go` and `tests/sdk.test.ts` (MCP tool descriptions, function-tool parity, and SDK drift checks)

**Test scenarios:**
- Happy path: Collector client stages a Markdown clip via `POST /v1/clips` -> returns `201` with `clip_id`, `task_id`, `artifact_id`, `status: "pending"`; agent client lists pending clips, verifies the exact full bytes in one REST read, and submits one candidate draft via `POST /v1/clips/{id}:complete`. The server simultaneously files the candidate citing the staged artifact under the clip task and marks the clip ingested -> clip no longer appears in `status=pending`.
- Happy path: Single-project collector and agent credentials omit `project_id` on `POST /v1/clips` and `GET /v1/clips` -> server infers their sole granted project; multi-project credentials omitting `project_id` receive `400 invalid_input`.
- Edge case: Re-staging unchanged content, even with a fresh generated `clipped_at`, returns idempotent success with the existing `clip_id` and `artifact_id` without creating duplicate `:Clip` or `:Artifact` nodes; re-staging the same URL with edited Markdown or a different `ingestion_note` produces a distinct `clip_id`.
- Edge case: Multi-byte UTF-8 characters (emoji, CJK, math symbols) straddling a `budget_bytes` / `end_byte` boundary in MCP reads adjust cleanly to valid UTF-8 codepoint boundaries without corrupting bytes, and pagination >50 pending clips returns deterministic non-overlapping pages via `after` cursor.
- Error path: Covers AE3. Collector credential calling `GET /v1/clips`, `GET /v1/clips/{id}`, or `POST /v1/candidates` receives `403 forbidden`; agent credential without `artifacts:write` calling `POST /v1/clips` receives `403 forbidden`; client granted only project A requesting clips for project B receives `403 forbidden` recorded under `*` in access audit.
- Error path: Staging when project `CapturePolicy` is `paused` or uninitialized returns `403`/`409 stale` with actionable problem code; staging content matching a `SourceTombstone` returns `410 deleted`; concurrent `POST /v1/clips/{id}:complete` with a stale `expected_revision` returns `409 conflict`.
- Integration: Inject a failure during a two-draft completion and assert zero candidate writes and a pending clip. Race a CLI and MCP completion with different drafts and assert only one batch becomes visible.
- Integration: Real-graph Neo4j + object-store test verifies `StageClip` -> `CompleteClip` (claiming `TaskCheckpointOwner` on `"clip-" + clip_id`) -> owner adjudication (`Verify`) succeeds end-to-end, backup inventory includes the clip's `:Artifact`, and project, task, and source deletion or artifact expiry prevent clip reads and completion. Cover cross-collector staging races, policy rollover during upload, and lost stage responses.

**Verification:**
- `go generate` and all Go unit/integration/contract tests pass, `migrations` list matches between `connect.go` and `kb-supervisor/runtime.go`, and `tests/sdk.test.ts` + `tests/remote-envelope.test.ts` pass with zero uncommitted generator drift.

---

- U2. **Chrome MV3 Extension Scaffolding, Build Pipeline & `defuddle` Extraction Engine**

**Goal:** Create `integrations/chrome-clipper/` with isolated browser/Chrome TypeScript typechecking, a reproducible `Bun.build` bundler, custom `kb` icons, and the live-DOM `defuddle/full` extraction + YAML frontmatter module.

**Requirements:** R1, R2, R3, R9 (supports F2, AE1)

**Dependencies:** None

**Files:**
- Create: `integrations/chrome-clipper/package.json` and `integrations/chrome-clipper/bun.lock`
- Create: `integrations/chrome-clipper/tsconfig.json`
- Create: `integrations/chrome-clipper/manifest.json`
- Create: `integrations/chrome-clipper/scripts/build.ts`
- Create: `integrations/chrome-clipper/public/icons/icon-16.png`
- Create: `integrations/chrome-clipper/public/icons/icon-32.png`
- Create: `integrations/chrome-clipper/public/icons/icon-48.png`
- Create: `integrations/chrome-clipper/public/icons/icon-128.png`
- Create: `integrations/chrome-clipper/src/shared/types.ts`
- Create: `integrations/chrome-clipper/src/shared/bytes.ts`
- Create: `integrations/chrome-clipper/src/shared/frontmatter.ts`
- Create: `integrations/chrome-clipper/src/content/extract.ts`
- Modify: `package.json`
- Modify: `.gitignore`
- Modify: `.github/workflows/memory-ci.yml`
- Test: `tests/chrome-clipper-extract.test.ts`

**Approach:**
- Pin Defuddle and Chrome types in the extension package. Use a local `file:../../sdk/typescript` dependency for the private SDK and commit the extension lockfile. Verify a frozen install and browser build in CI. Include the extension’s isolated DOM/Chrome TypeScript configuration in lint.
- Configure `manifest.json` (MV3) with `minimum_chrome_version: "116"` and minimal permissions (`activeTab`, `scripting`, `storage`, `identity`), `optional_host_permissions: ["https://*/*", "http://127.0.0.1/*", "http://[::1]/*"]` (requested dynamically only for the user's configured `kb` origin!), keyboard command (`_execute_action`), and a pinned development `"key"` for stable unpacked `<ext-id>` redirect URIs.
- Implement `extractFromDocument(doc, url, selectionHtml?)`:
  - Clone/sanitize a working DOM fragment so live page DOM is never mutated, resolve relative `<a href>` and `<img src>` against `doc.baseURI`, strip `javascript:`/`vbscript:` URLs, and omit/collapse inline `data:` base64 image URIs so embedded data blobs cannot blow past byte budgets.
  - Run synchronous Defuddle parsing on the full rendered document and use its Markdown serializer on sanitized cloned selection ranges. Retain full-page metadata for both modes. Inject the bundled isolated-world entry script via the active-tab grant and bind output to the expected top-level document. Test short selections and no extraction network requests against a local strict-CSP SPA in unpacked Chrome.
  - Serialize Obsidian-compatible YAML frontmatter (`title`, `source`, optional `author`, optional `published`, optional `site`, `clipped_at`) using `yaml` (`yamlStringify`), normalizing unpaired UTF-16 surrogates (`toWellFormed()`) and stripping NUL bytes.
  - Compute exact UTF-8 byte counts via `TextEncoder` (`bytes.ts`) against the `8 MiB` clip artifact bound (`R9`).

**Patterns to follow:**
- `deploy/tsconfig.json` and `.github/workflows/memory-ci.yml` (subproject `tsc --noEmit` gate)
- `src/services/transfer.service.ts` (`yaml` frontmatter serialization and SHA-256 / UTF-8 handling)

**Test scenarios:**
- Happy path: Article HTML with headings, fenced TypeScript code blocks, callouts, footnotes, MathML/LaTeX, relative links, and author/published meta tags produces clean Obsidian Markdown with valid YAML frontmatter and resolved absolute `https://` links.
- Happy path: Covers AE1. Passing both a full article DOM and a non-empty selection fragment returns `defaultMode: "selection"` with the selected passage under the page's YAML frontmatter alongside `fullPageMarkdown` for one-click switching.
- Edge case: Page `<title>` or `author` containing colons, quotes, newlines, `#`, or `---` delimiters serializes into valid parseable YAML frontmatter without breaking the `---` fence.
- Edge case: Inline `data:image/png;base64,...` images and `javascript:` links are stripped/neutralized while normal `https://` image links remain intact; UTF-8 byte counter reports exact `TextEncoder` bytes (e.g., 4 bytes per emoji, not `.length === 2`).
- Error path: Restricted URLs (`chrome://extensions`, `about:blank`, Chrome Web Store) or PDF embed documents where `defuddle` yields empty body return a structured `unclippable_page` / `empty_extraction` result rather than throwing or emitting an empty clip.
- Integration: Build `dist/content-extract.js` as a self-contained browser script with zero `eval` or external script URLs. U4 verifies the full unpacked bundle.

**Verification:**
- `bun run lint`, `bunx tsc --project integrations/chrome-clipper/tsconfig.json --noEmit`, `integrations/chrome-clipper/scripts/build.ts`, and `tests/chrome-clipper-extract.test.ts` all succeed cleanly.

---

- U3. **Chrome Background Service Worker Auth (PKCE OAuth + Bearer Fallback) & Staging Transport**

**Goal:** Implement the MV3 background service worker managing origin host permissions, dynamic OAuth 2.1 + PKCE collector login, single-flight token refresh rotation, local-dev bearer fallback, and resilient `stageClip` submission via `@beaudry/kb-client`.

**Requirements:** R5, R6, R7, R8, R9 (supports F1, F2, AE1, AE3)

**Dependencies:** U1, U2

**Files:**
- Create: `integrations/chrome-clipper/src/background/storage.ts`
- Create: `integrations/chrome-clipper/src/background/oauth.ts`
- Create: `integrations/chrome-clipper/src/background/service-worker.ts`
- Test: `tests/chrome-clipper-auth.test.ts`

**Approach:**
- Await `chrome.storage.local.setAccessLevel({ accessLevel: "TRUSTED_CONTEXTS" })` before saving connection state and credentials. Keep PKCE state in `chrome.storage.session`. Accept control messages only from the trusted extension popup. Treat extraction results as untrusted page data. Scope credentials and callbacks to the configured origin and connection generation.
- Validate the origin and request host permission directly from the popup Connect click. The service worker independently validates the origin and confirms the permission before making network calls.
- Implement OAuth collector login (`oauth.ts`):
  1. Reuse cached `client_id` for `(origin, redirect_uri)` if still accepted, else `POST /oauth/register` with `redirect_uris: [chrome.identity.getRedirectURL("oauth2")]`, `grant_types: ["authorization_code", "refresh_token"]`, `response_types: ["code"]`, `token_endpoint_auth_method: "none"`.
  2. Persist PKCE state to `chrome.storage.session`, then call `chrome.identity.launchWebAuthFlow({ url: authorizeUrl, interactive: true })` requesting `resource = <origin>/v1` and `scope = "policy:read status:read artifacts:write"` (plus optional `project:<id>` filter if user specified one).
  3. Validate returned `state`, exchange `code` at `POST /oauth/token` (form-urlencoded, no `Authorization` header), then immediately call `KBClient.getStatus()` to verify `artifacts:write` and non-empty `authorized_project_ids` were actually granted by `kb-admin oauth-approve`.
- Serialize all token reads/refreshes through `navigator.locks.request("kb-clipper-oauth-refresh", ...)` (with an in-process promise mutex fallback for test environments), refreshing when `expiresAt - now <= 120_000` and clearing dead grants on `invalid_grant` / `401` only if the failed credential generation is still current.
- Limit manual 64-character hex bearer enrollment to loopback. Require collector-only capabilities, including `artifacts:write` and `policy:read`, and at least one enrolled project for both OAuth and bearer enrollment.
- Execute `STAGE_CLIP` messages inside the service worker (fetching `getPolicy(projectId)` -> SHA-256 digest -> `KBClient.stageClip(...)` with `redirect: "error"` and `Retry-After` backoff on `429`), so staging can continue after popup closure. Use the persisted submitted snapshot for recovery if the service worker is interrupted.

**Patterns to follow:**
- `src/services/remote-login.service.ts` and `src/gateways/remote-oauth.ts` (PKCE S256 generation, `/oauth/register` + `/oauth/token` form semantics)
- `src/gateways/remote-credentials.ts` (120s refresh window, single-flight lock, `invalid_grant` cleanup)
- `sdk/typescript/src/runtime.ts` (`canonicalOrigin`, `KBClient`, `KBError` handling)

**Test scenarios:**
- Happy path: OAuth login flow registers client, persists PKCE verifier to `session` storage, closes the popup while approval is pending, completes `launchWebAuthFlow` in the worker, exchanges code, verifies `getStatus()` capabilities (`artifacts:write`, `authorized_project_ids: ["demo"]`), and persists grant to `local` storage.
- Happy path: Staging a clip fetches project `policy_revision`, calls `stageClip` via `KBClient`, and returns `{ ok: true, clipId, duplicate }` in a single round-trip once policy is cached.
- Edge case: Five concurrent background calls arrive when access token expires in 60s -> `navigator.locks` mutex performs exactly **one** `POST /oauth/token` refresh call, updates rotated `refresh_token`, and all five callers use the new access token without triggering reuse revocation.
- Error path: Owner approves OAuth request without `artifacts:write` (or with 0 projects) -> post-login `getStatus()` check rejects setup with a clear `missing_capability` / `no_projects_granted` message explaining the `kb-admin oauth-approve` flags needed.
- Error path: `stageClip` receiving `401 unauthorized` or refresh receiving `invalid_grant` marks connection `reauth_required` without deleting the user's unsent draft in IndexedDB; `410 deleted` surfaces permanent tombstone refusal without retrying; non-HTTPS non-loopback origin (`http://example.com`) is rejected before any network call.

**Verification:**
- `tests/chrome-clipper-auth.test.ts` passes all PKCE continuity, interrupted-login recovery, single-flight refresh rotation, capability-narrowing, and error-mapping scenarios.

---

- U4. **Compact Clipper Popup UI & Draft State Persistence**

**Goal:** Build the compact three-control popup UI (`project` selector, optional `"what matters here"` note, editable Markdown preview) plus first-run/re-auth connection settings and recoverable draft storage.

**Requirements:** R2, R4, R5, R6, R7, R9 (supports F1, F2, AE1, AE2)

**Dependencies:** U2, U3

**Files:**
- Create: `integrations/chrome-clipper/src/popup/popup.html`
- Create: `integrations/chrome-clipper/src/popup/popup.css`
- Create: `integrations/chrome-clipper/src/popup/popup.ts`
- Modify: `integrations/chrome-clipper/scripts/build.ts`
- Test: `tests/chrome-clipper-popup.test.ts`

**Approach:**
- Render two clean view states in `popup.html` / `popup.ts`:
  1. **Connect / Re-auth view** (shown on first run or `reauth_required`): remote `kb` origin input, primary **Sign in with OAuth** button (triggers `START_OAUTH` in background SW so closing the popup when the approval tab/popup opens is expected and safe), collapsible **Use enrolled bearer token** fallback for local dev, and connection status/disconnect controls.
  2. **Clipper view** (default when authenticated):
     - Header bar with page title, connection indicator, and Selection <-> Full Page pill toggle (`R2`, shown whenever `selectionMarkdown` was captured; preserves the edited snapshot when the user switches mode).
     - **Target project `<select>`** populated from `authorized_project_ids` and defaulting to last-used `projectId` (remembered in `chrome.storage.local`).
     - **Optional ingestion note `<input>` / compact `<textarea>`** (`placeholder="What matters here? (optional)"`).
     - **Editable Markdown `<textarea>`** pre-filled with the extracted YAML frontmatter + Markdown, paired with a live UTF-8 byte counter (`X KB / 8 MB`, turning into a blocking warning if > `8 MiB` or `16 KiB` note limit, `R9`).
     - Primary **Clip to KB** button (`Cmd/Ctrl+Enter` shortcut) showing instant completion (`Clipped` / `Already queued`) or inline error banner (`paused`, `forbidden`, `deleted`, `offline`, `reauth_required`).
- Send draft changes to the service worker on input. Write the project, note, Markdown, mode, and revision to extension-origin IndexedDB, keyed by KB origin, tab, and page. Restore the last committed revision on reopen. Surface storage failures while preserving visible edits. Keep the edited snapshot across mode switches and clear only the revision acknowledged by a successful stage. Commit the exact submitted snapshot before sending the request.
- Test two simultaneous near-limit drafts, a late staging receipt arriving after newer edits, and interrupted login with the draft still recoverable.

**Patterns to follow:**
- Minimal semantic HTML + CSS custom properties (`prefers-color-scheme: dark` / `light`), zero UI framework runtime bloat.

**Test scenarios:**
- Happy path: Covers AE1, AE2. Opening popup on a tab with selected text pre-selects the remembered `projectId`, fills the preview with `selectionMarkdown`, accepts an ingestion note (`"Only care about the retry backoff constants"`), sends `STAGE_CLIP` on click, displays `Clipped`, and updates remembered `projectId` when changed.
- Edge case: User edits the Markdown preview, accidentally closes/reopens the popup on the same tab + URL -> edited Markdown and ingestion note are restored from IndexedDB rather than overwritten by a fresh extraction; switching back to Selection restores the saved edits.
- Edge case: User pastes content pushing Markdown past `8,388,608` UTF-8 bytes -> live byte indicator flags overflow and disables `Clip to KB` with a clear trim message before making a network call.
- Error path: Background `STAGE_CLIP` returns `reauth_required` (`401`) or `unavailable` (`503`) -> popup displays actionable banner while keeping the user's edited Markdown and note intact in both the DOM and IndexedDB.
- Error path: Opening popup on `chrome://settings` displays a concise "This browser page cannot be clipped" state without script injection errors.

**Verification:**
- `tests/chrome-clipper-popup.test.ts` passes, `scripts/build.ts` produces a complete loadable unpacked extension in `integrations/chrome-clipper/dist/`, and popup bundle contains zero inline scripts (satisfying MV3 CSP `script-src 'self'`).

---

- U5. **Sandboxed Subscription Ingestion Worker (`kb remote ingest-clips`)**

**Goal:** Add `kb remote ingest-clips` (one-shot and `--every <minutes>` scheduled modes) so an isolated, logged-in subscription CLI distills queued `/v1/clips` entries into reconciled `candidate` claims citing each clip's staged `:Artifact`.

**Requirements:** R8, R10, R11, R12 (supports F3, AE2, AE3)

**Dependencies:** U1

**Files:**
- Create: `src/gateways/claude.gateway.ts`
- Create: `src/services/clip-ingest.service.ts`
- Modify: `src/gateways/memory.gateway.ts`
- Modify: `src/commands/remote.ts`
- Test: `tests/clip-ingest.test.ts`

**Approach:**
- Extend the remote gateway with list, bounded bulk read, orient, search, and atomic complete. Follow the existing `Retry-After` admission behavior. Verify the assembled byte count and digest before invoking the provider.
- Implement the Claude gateway using the existing process-group management patterns in `src/lib/summarizer.ts`.
  - Use the native Claude Code adapter on macOS with a fixed Seatbelt profile and explicit subscription token. Disable tools and unmanaged configuration, keep KB credentials outside the subprocess, and keep MCP available for other host setups.
  - Use a private temporary directory, a minimal environment that supports only the selected subscription login, and stdin for clip data. Bound output, total invocations, and wall-clock time per clip. Kill the owned process group on timeout or cancellation. An empty directory and prompt delimiters support hygiene and structure. The adapter’s enforced process isolation is the security boundary.
  - Treat the clip, collector-provided note, and retrieved memory as untrusted inputs. Keep the note distinct as extraction guidance. Bound map/reduce work and surface an explicit content failure if the provider budget is exceeded.
  - Validate strict draft JSON and the completion API’s count, byte, and field limits before submission. An empty draft batch represents an already-covered clip and can be completed with zero candidate writes.
- Implement `ClipIngestService` + `kb remote ingest-clips --profile <p> --endpoint <origin> [--project <id>] [--limit <n>] [--every <minutes>] [--retry-failed]`:
  - Acquire a local per-profile/project lockfile under `~/.kb/clip-ingest/` (mirroring `vault-sync`'s lock) to prevent overlapping timer + manual runs.
  - For each pending clip:
    1. Download the bounded Markdown body and verify its exact bytes against the clip metadata.
    2. Gather existing project context (`orient` + `search` bounded to 4 KiB–16 KiB).
    3. Run `distillClip()` in the sandboxed subscription subprocess.
    4. Send the validated draft batch with the clip revision to the completion endpoint. The server constructs all authority-bearing fields and commits candidates with the clip state.
    5. On a lost receipt, replay the exact request while it is available or read current clip metadata before attempting new work. On restart, list pending clips. Stop on unauthorized or missing credentials. Count content failures only and use revision-checked retry for failed clips.

**Patterns to follow:**
- `src/lib/summarizer.ts` (`Bun.spawn` detached process group, timeout/signal race, `SIGKILL` tree cleanup, map-reduce chunking)
- `src/commands/remote.ts` and `src/services/vault-sync.service.ts` (`citty` DI command factory, `--every` `5..1440` loop, per-iteration credential refresh, JSONL progress output, sanitized JSON stderr)
- `server/internal/service/memory.service.go` for candidate evidence and scoped writes.

**Test scenarios:**
- Happy path: Covers AE2. Pending RFC clip with `ingestion_note: "Only care about the retry backoff constants"` queries existing memory, supplies the collector note separately from the Markdown to the isolated distiller, and commits two candidate claims citing `clip.artifact_id` under `scope.task_id = clip.task_id` together with the `ingested` state.
- Happy path: Clip whose facts already exist in `search` results returns `{"claims": [], "skip_reason": "already_covered"}` -> submits 0 duplicate candidates and marks the clip `ingested`.
- Edge case: Large `180 KB` Markdown clip splits across 3 chunks (`<= 60 KB` each), includes the collector note in every chunk, reduces to a bounded draft batch, and honors `429 Retry-After` on a throttled completion.
- Edge case: Drop a success response after commit and verify the worker reconciles the durable receipt without refiling.
- Error path: Covers AE3. Verify the isolated provider cannot invoke tools or access KB credentials, the worker rejects malformed or authority-bearing output, and server-created claims retain clip scope, candidate status, and submitted evidence trust.
- Error path: A hung subprocess is terminated with owned-process cleanup. Missing subscription login, invalid configuration, cancellation, and maintenance leave attempts unchanged. A reproducible content failure increments attempts through the completion route and permits explicit retry after quarantine.
- Integration: `--every 5` loop reloads rotated OAuth credentials on each tick, emits one JSONL summary line per run, and exits cleanly on `SIGINT`.

**Verification:**
- `tests/clip-ingest.test.ts` passes all distillation, provider isolation, transactional replay, chunking, timeout tree-kill, and `--every` schedule tests; `bun run lint` and `bun run test` pass.

---

- U6. **Documentation, Runbooks & Contract Gate Alignment**

**Goal:** Document Chrome clipper installation/sign-in, scheduled `kb remote ingest-clips` setup (`launchd` / `systemd`), `/mcp` interactive clip processing, threat-model defenses, and backup baseline guidance while keeping all doc-contract tests green.

**Requirements:** R5, R8, R10, R12 (supports F1, F2, F3)

**Dependencies:** U1, U4, U5

**Files:**
- Create: `integrations/chrome-clipper/README.md`
- Modify: `README.md`
- Modify: `docs/integrations/remote.md`
- Modify: `docs/integrations/clients.md`
- Modify: `docs/integrations/function-calling.md`
- Modify: `docs/runbooks/migration.md`
- Modify: `docs/threat-model.md`
- Test: `tests/docs-contract.test.ts`

**Approach:**
- Write `integrations/chrome-clipper/README.md` covering building `dist/`, loading unpacked in `chrome://extensions`, signing in with `kb-admin oauth-approve --code CODE --capabilities policy:read,status:read,artifacts:write` (noting that `CapturePolicy` must exist on the target project, e.g., via `kb-admin policy-update`), and local `127.0.0.1` bearer mode.
- Update `docs/integrations/remote.md` and `README.md` (`kb remote` command list) with `kb remote ingest-clips` flags, `KB_INGEST_COMMAND` / `KB_INGEST_ARGS` the verified isolated subscription adapter setup, and `launchd`/`systemd` background timer examples matching `vault-sync --every`.
- Update `docs/integrations/clients.md` and `docs/integrations/function-calling.md` for the three new clip MCP/function tools (`memory_list_clips`, `memory_read_clip`, `memory_complete_clip`).
- Update `docs/threat-model.md` with the web-clipper trust boundary (collector-only browser credential, untrusted external web content, tool-less sandboxed CLI distillation) and note in `docs/runbooks/migration.md` / operational docs that deploying `018_clips.cypher` establishes a new backup schema-digest baseline.

**Patterns to follow:**
- `docs/integrations/remote.md` and `docs/runbooks/migration.md` (concise copy-pasteable commands, explicit capability scopes, zero secret echo)
- `tests/docs-contract.test.ts` (preserve all pinned phrases in `README.md`, `skills/kb/`, and `templates/KB.md`)

**Test scenarios:**
- Happy path: `tests/docs-contract.test.ts` passes with all existing retrieval/budget/summarizer invariants preserved and new assertions verifying `ingest-clips` and collector-scope documentation stay aligned with `src/commands/remote.ts` and `integrations/function-tools/`.

**Verification:**
- Run `bun run lint && bun run test`. From `server/`, run `go vet ./...`, `go test -race ./...`, and `go tool golangci-lint run ./...`, plus the real graph/object-store verification and coverage jobs in CI. Run the Python SDK Ruff, mypy, and pytest gates for the generated SDK changes. Check generator drift.
- Record an authenticated acceptance run against a configured remote. Verify selection and full-page capture, elapsed staging time for AE1, one real subscription ingestion with cited candidate claims, and the same clip through the MCP workflow in an independent fixture. Export exact staged Markdown through the authenticated read, verify the digest, and open the file in Obsidian to check frontmatter and formatting.

---

## System-Wide Impact

- **Interaction graph:**
  - `POST /v1/clips` touches `GuardPublicAPI` (`4 req/s`, burst `8` per credential) -> `IdentityService` -> `ClipService` -> `EvidenceRepository` / encrypted S3 artifact bucket + `:Clip` Neo4j node.
  - `kb remote ingest-clips` reads clip data and existing memory, runs the isolated subscription adapter, then calls the atomic completion endpoint.
  - Existing vault sync exports eligible distilled candidates under its current rules. Document a deliberate exact Markdown download through the authenticated REST SDK read. Use inert rendering for normal KB views and verify raw export in an Obsidian fixture vault.
- **Error propagation:**
  - Server problems return structured schema-v3 `Problem` JSON (`unauthorized`, `forbidden`, `stale`, `conflict`, `deleted`, `invalid_input`, `unavailable` + `Retry-After`) mapped to `KBError` in `sdk/typescript` and sanitized stderr codes in `src/commands/remote.ts`.
  - Unsent popup edits remain stored in extension-origin IndexedDB across all transport/auth failures.
- **State lifecycle risks:**
  - *Orphaned artifacts if graph tx fails:* Reuse `CaptureService`'s existing two-step stage/complete lease pattern so uncommitted uploads are reaped cleanly by lifecycle cleanup.
  - A failed completion transaction persists neither claims nor completion. A lost acknowledgment resolves through exact replay or the durable clip state.
  - *Backup schema digest:* Adding `018_clips.cypher` updates the schema digest in both `connect.go` and `kb-supervisor/runtime.go`; trigger a fresh backup immediately after deploying `018_clips.cypher` per `docs/roadmap.md` Tier 0 #2.
- **API surface parity:**
  - OpenAPI (`server/api/openapi.yaml`), Go handlers/client (`api.gen.go`, `client.gen.go`), TS wire types (`src/generated/memory-api.ts`), TS SDK (`sdk/typescript/src/kb.ts`), Python SDK (`sdk/python/`), MCP tools (`mcp.handler.go`), and OpenAI/Gemini function schemas (`integrations/function-tools/*.json`) all update together in `U1`.
- **Unchanged invariants:**
  - Local vault commands (`kb init`, `kb map`, `kb get`, `kb summarize`) remain untouched and never silently mix with remote operations.
  - `MemoryService.Submit`, `DecisionService`, and `VerificationService` keep `artifact.Scope == candidate.Scope` and owner-only Nostr-signed verification completely unchanged.
  - `/mcp` continues to reject browser `Origin` headers (`403`) and never grants `artifacts:write`.

---

## Risks & Dependencies

| Risk | Mitigation |
|---|---|
| Untrusted clip or retrieved memory reaches a subscription adapter | Require the tested isolated adapter, keep KB credentials in the parent, and validate the data-only draft batch. The server assigns scope, evidence, and trust. |
| OAuth interaction is interrupted or refresh races | Require Chrome 116+ for auth keepalive, restart interrupted interactions, and serialize token refreshes with `navigator.locks`. |
| Brand-new `kb` project has no `CapturePolicy` initialized yet (`policy.Revision == ""`), causing first clip to fail with `403`/`stale` | Surface explicit remedy in extension UI and `integrations/chrome-clipper/README.md` (`kb-admin policy-update`) and check policy readiness right after project selection (`U1`, `U4`, `U6`). |
|Burst of distilled claims exceeds per-credential public guard (`4 req/s`, burst `8`) | Honor `429` `Retry-After` backoff in `ClipIngestService` and pace sequential candidate submissions (`U5`). |
| Adding `018_clips.cypher` starts a new backup restore-format boundary | Wire `migrations.Clips` identically in `connect.go` and `kb-supervisor/runtime.go` (`U1`) and document taking a post-deploy baseline backup (`U6`). |

---

## Documentation / Operational Notes

- After merging and deploying `018_clips.cypher` to Railway (`kb-memory`), run an immediate backup so the new schema digest becomes the active restore baseline (`docs/roadmap.md`).
- When enrolling the Chrome extension over OAuth on a target project, ensure the project has an active `CapturePolicy` (`kb-admin policy-update`) so collector artifact staging has an active `policy_revision` and evidence budget.

---

## Implementation verification

- The focused race test used Neo4j and S3 to verify stage, recapture deduplication, byte-identical read, rollback and concurrent completion, exact replay, host owner adjudication, backup inventory, deletion and failed-source quarantine. Handler tests exercised REST routing, request limits and bounded MCP passages.
- Unpacked Chromium through Playwright MCP verified strict-CSP live-DOM selection, full-page toggle, draft recovery between modes and staging to a loopback fixture with a collector grant. The fixture granted loopback host access and used a seeded credential. Live browser OAuth approval and timings against a configured remote remain pending.
- The macOS Claude gateway passed isolation, output bounds, malformed draft, timeout and usage-reporting tests. The installed provider reached its unauthenticated response inside the sandbox. An authenticated subscription run needs a configured subscription token. The live Obsidian round trip and production backup acceptance also remain pending.

## Sources & References

- **Origin document:** [docs/brainstorms/2026-11-30-remote-kb-web-clipper-requirements.md](../brainstorms/2026-11-30-remote-kb-web-clipper-requirements.md)
- Related code: `server/api/openapi.yaml`, `server/internal/service/capture.service.go`, `server/internal/service/memory.service.go`, `server/internal/domain/oauth.go`, `sdk/typescript/src/runtime.ts`, `src/lib/summarizer.ts`, `src/commands/remote.ts`, `src/services/vault-sync.service.ts`
- Security & ops references: `docs/threat-model.md`, `docs/integrations/remote.md`, `docs/integrations/clients.md`, `docs/runbooks/migration.md`, `docs/roadmap.md`
- [Defuddle browser entry point](https://github.com/kepano/defuddle/blob/main/src/index.full.ts), [Chrome extension service worker lifecycle](https://developer.chrome.com/docs/extensions/develop/concepts/service-workers/lifecycle), [Chrome extension storage](https://developer.chrome.com/docs/extensions/reference/api/storage), and [Claude CLI controls](https://code.claude.com/docs/en/cli-reference).
