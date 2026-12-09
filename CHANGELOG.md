# Changelog

Notable changes to kb, the CLI, the remote server and the integrations shipped
from this repository. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/). Each release's notes on GitHub are
taken from its entry here.

## [Unreleased]

## [0.8.1] - 2026-12-09

A patch release that ships Chrome web clipper 0.1.4.

### Changed

- **Chrome web clipper 0.1.4.** The sign-in screen now says what KB is and
  links to the KB homepage, the clipper's page, the setup guide and the
  Railway deploy guide. It lists the four sign-in steps, and while it waits
  for approval it tells you to run the `kb-admin` command from the approval
  page on your KB host. The clipper README now covers enrollment step by
  step, including running `kb-admin` on Railway's graph service and what to
  do when sign-in fails.

## [0.8.0] - 2026-12-04

The first release published to GitHub Releases. It covers everything since
0.6.1. The 0.7.0 tag was never published, so its change is listed here.

### Added

- **Prebuilt binaries.** Each release ships CLI binaries for Linux, macOS and
  Windows with SHA-256 checksums. `install.sh` installs the latest one. kb is
  no longer published to npm.
- **Chrome web clipper 0.1.3.** Save a page or a selection to a remote KB
  project as Markdown, with an optional note for the ingestion worker. It signs
  in with OAuth and is attached to the release as `kb-web-clipper_0.1.3.zip`.
  `kb remote ingest-clips` and an MCP tool turn queued clips into candidate
  claims. It carries the approved teal-and-lime KB branding and has a
  published privacy policy.
- **OAuth 2.1 for remote MCP and the HTTP API.** It supports dynamic client
  registration, client ID metadata documents and owner approval of grant
  requests (`kb-admin oauth-approve`). Tokens can be exchanged, rotated on
  refresh and revoked, and a grant can reach the HTTP API under `/v1`.
  `kb-admin list` shows grants. Protected resource metadata is served for
  `/mcp`.
- **`kb remote login`** signs in with OAuth. An OAuth grant can now stage an
  existing vault for import with `kb transfer`, and
  `kb-admin policy-share` turns candidate sharing on in one command.
- **Remote MCP over Streamable HTTP** at `/mcp`. Each memory tool says when to
  call it, and retrieved text is marked as data, not instructions.
- **Access audit trail.** It keeps daily rollups for each client, counts
  refused bearers and counts remote MCP calls by tool. Read it with
  `kb-admin access`, and filter it by capability.
- **Credential lifecycle.** Credentials can carry an expiry, including a TTL set
  at HTTP enrollment. Hosts can rotate them. `kb-admin owner-rotate` replaces a
  lost or stolen owner key, and `kb-admin` lists what each owner key signed.
- **Memory.** Memory decisions are adjudicated through Buzz. kb verifies
  checkable evidence, publishes lessons across projects and consolidates memory
  with budgeted background dreaming. Candidates are shared across apps and
  labeled unverified.
- **Search.** Notes are stored whole and searched by section. Front matter
  ranks below note bodies. Lookups are routed to scoped files and focused
  evidence, and they honor wiki scope.
- **Obsidian.** `kb transfer vault-sync` keeps a read-only Obsidian view of
  memory current on a schedule. An edited synced page can be submitted back as
  a candidate. `kb transfer` also imports selected vault pages and exports
  portable memory.
- **Capture adapters** for Codex, Claude and generic transcripts. Hermes Agent
  conversations connect to shared graph memory.
- **Integrations.** There are connection recipes for Claude, ChatGPT, Claude
  Code, Codex, Cursor, Gemini CLI and Hermes Agent. Function definitions are
  provided for OpenAI and Gemini, with typed TypeScript and Python clients.
- **Homepage.** The KB homepage is published on GitHub Pages. The README
  covers deploying to Railway.
- **Operations.** The production address is `kb.beaudry.dev`. Each scheduled
  backup logs recovery point evidence. The worker logs `worker_ready` when
  startup finishes. An uptime check opens an issue when the public API stays
  unready.

### Changed

- Each credential may use at most half of the public request guard.
- kb infers the project when a credential holds only one.
- While kb is closed for maintenance, refused API and MCP requests receive a
  maintenance Problem response (503), and the worker waits instead of failing.
- `kb-admin` and `kb-supervisor` run from a root shell without `setpriv`.
  A credential descriptor for `kb-admin setup`, `enroll` or `rotate` must
  still be opened as the runtime user with `setpriv`.
- Backups are encrypted with age 1.4.0. Keys stay X25519 until a planned move
  to post-quantum hybrid keys.
- Evidence retrieval costs less: page sizing is bounded, empty support lookups
  are skipped and OAuth refresh history is indexed by grant.

### Fixed

- **Chrome clipper:** the popup no longer collapses to a narrow column with one
  word per line.
- **OAuth:** authorize errors go only to the registered redirect URI. A
  reloaded authorize page stays on its request and works without script. The
  suggested approve command matches the request. kb accepts clients that list
  grant types it does not serve.
- **Worker and supervisor:** the worker survives graph restarts and logs which
  stage failed. A graph restart settles the operations it interrupted. A dead
  holder's permit is settled after its declared hold.
- **CLI:** vault files are created exclusively. Sync targets are read without
  following links. `kb get` accepts the `wiki/<page>.md` path that `kb map`
  reports. `invalid_input` errors name the failing option or field.
- Refused import requests are retried.
- Creating a preview manifest that already exists gives a clear error.
- Republishing a claim supersedes older verified revisions.
- Go and library patch releases no longer break restore.
- Release binaries include the native capture opener.

### Security

- Collector grants are enforced as they stand at each transaction boundary.
- HTTP caches no longer retain private KB responses.
- OAuth client metadata freshness is honored across requests, and OAuth cache
  durations are bounded.
- CodeQL code scanning and dependency vulnerability scanning run in CI. The
  four vulnerable dependencies found were patched.
- A threat model pairs each defense with the test behind it.

## [0.6.1] - 2026-07-06

Last release published to npm.

[Unreleased]: https://github.com/JustinBeaudry/kb/compare/0.8.1...HEAD
[0.8.1]: https://github.com/JustinBeaudry/kb/compare/0.8.0...0.8.1
[0.8.0]: https://github.com/JustinBeaudry/kb/compare/0.6.1...0.8.0
[0.6.1]: https://github.com/JustinBeaudry/kb/releases/tag/0.6.1
