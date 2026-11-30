# Explicit remote memory (in progress)

The remote client in this source checkout is separate from the local Markdown
vault. C3 is still under implementation and review; these are instructions for
the current interfaces, not a release, deployment, or end-to-end acceptance
claim. They assume an already running memory API, an enrolled client with the
required project grants and capabilities, and its 64-character lowercase hex
bearer. They do not provision a server or enroll a client.

Run these examples from an environment with this checkout's `kb` CLI available.
For a source checkout, substitute `bun run /path/to/kb/src/cli.ts` for `kb`;
an existing released binary is not necessarily built from this worktree. Replace
`https://memory.example.com`, `work`, and all IDs, queries, and locators with
values authorized for your client. Do not put real credentials in examples,
shell history, command arguments, environment variables, or logs.

## Sign in with OAuth

The simplest way to give this command line access is to sign it in. Nothing
secret is copied or pasted:

```sh
kb remote login --profile work --endpoint https://memory.example.com \
  --scope "project:demo retrieval:read status:read memory:export"
```

`login` registers itself with kb, listens on a random `127.0.0.1` port for the
browser's redirect, and prints an address. Open it in a browser. The page shows
an approval code; on the kb host, the owner approves the grant with
`kb-admin oauth-approve` and that code, and may narrow the projects,
capabilities and lifetime. The page then returns to the command line, which
prints `{"ok":true}`. The owner has 10 minutes to approve.

The grant is bound to kb's HTTP API under `/v1`: it works for `orient`,
`search`, `fetch`, `status`, `ingest-clips`, `transfer export` and `transfer vault-sync`, and kb
refuses it on `/mcp` and everywhere else. An OAuth grant never carries owner
capabilities. For `transfer apply`, sign in two profiles: one with the agent
capabilities `policy:read candidate:write evidence:read`, and one whose scope
asks for `artifacts:write` (with at most `policy:read` and `status:read`),
which kb grants as a collector that can only stage evidence. See
[Import an existing vault](../runbooks/migration.md#import-an-existing-vault). Its access token lasts an hour and is
refreshed automatically before it expires, so a scheduled vault sync keeps
working for the grant's whole lifetime. Refresh tokens rotate, and kb ends a
grant whose refresh token is used twice, so only one `kb` process refreshes at
a time (a lock under `~/.kb/remote-oauth/`). When the grant ends (it expired,
the owner revoked it, or it was refused), the next command fails with
`credential_unavailable`; run `login` again.

The grant is stored in the OS-protected credential store under the separate
service `com.beaudry.kb.remote.oauth`, for the same profile and origin. Signing
in replaces a bearer registered with `credential-set`, and `credential-set`
replaces a grant. `kb remote mcp` passes the bridge one access token at
launch, which lasts at most an hour; for a long-lived MCP session, connect the
client to `/mcp` with its own OAuth instead (see Remote MCP over HTTP below).

## Register a credential for one profile and origin

The profile is explicit and must start with an alphanumeric character and
contain only letters, digits, `.`, `_`, or `-` (up to 128 characters). The
endpoint must be an HTTPS **origin**, with no path, query, fragment, or userinfo.
HTTP is permitted only for `127.0.0.1` or `[::1]` local testing. The client
canonicalizes the origin, binds the credential to the profile and origin, and
refuses redirects. Register again if the profile or canonical origin changes.

On a Unix-like interactive terminal, the following reads the bearer directly
from the terminal on standard input without echoing it. Paste the bearer, press
Enter, then press Ctrl-D on a new line to signal EOF. The subshell restores the
terminal settings on exit. Do this only on a trusted terminal and host:

```sh
(
  tty_settings=$(stty -g </dev/tty) || exit 1
  trap 'stty "$tty_settings" </dev/tty' EXIT
  stty -echo </dev/tty || exit 1
  printf 'Paste the bearer, press Enter, then Ctrl-D: ' >&2
  kb remote credential-set --profile work --endpoint https://memory.example.com </dev/tty
)
```

Successful registration prints `{"ok":true}`; failure returns nonzero and a
sanitized diagnostic on stderr. The remote client uses Bun's OS-protected
credential store and does not fall back to a plaintext file. Its secret service
namespace is `com.beaudry.kb.remote`, separate from capture's
`com.beaudry.kb.capture`: **an existing capture credential is not a remote
credential**. Re-register a suitable credential explicitly for remote use,
including after upgrading from an earlier profile scheme; do not assume the
same profile name shares a secret. Registration is local; it does not confer
server permissions or validate current server access. `status` is a separate
authenticated request.

## Request remote evidence explicitly

Every operation below specifies the same profile and endpoint. `--query` is a
flag, not a positional argument. `orient`, `search` and working-mode `fetch`
need a project. When the profile's credential is authorized for exactly one
project, they use that one and you can leave `--project` out, as below. The
CLI learns it from `status`, so the credential needs `status:read`. When the
credential covers several projects, or cannot read its status, pass
`--project project-id`; the command refuses rather than guess.

```sh
kb remote status --profile work --endpoint https://memory.example.com
kb remote orient --profile work --endpoint https://memory.example.com \
  --query 'retry policy' --budget 4096
kb remote search --profile work --endpoint https://memory.example.com \
  --query 'retry policy' --mode evidence --budget 16384
```

The server applies the same rule to its project-scoped calls, and only to
those. They are the MCP tools `memory_orient`, `memory_search`,
`memory_submit_candidate`, `memory_checkpoint` and working-mode `memory_fetch`,
and the API requests `POST /v1/retrieval:orient`, `POST /v1/retrieval:search`,
`POST /v1/candidates`, `PUT /v1/checkpoints/{id}`, `POST /v1/exports` and
working-mode `GET /v1/evidence/{id}`. Such a call that omits `project_id` uses
the credential's only project, and is authorized for it exactly as if the
caller had named it. Publication-mode `memory_fetch` and
`GET /v1/evidence/{id}` are not project-scoped: nothing is inferred there, and
a `project_id` passed to them is refused as invalid.

Remote MCP and the API take the credential's projects from its grant. The
stdio bridge (`kb-mcp`) learns them by reading authenticated status, so to
infer a project its credential needs `status:read`; without it, pass
`project_id` on each project-scoped call.

When the credential is granted several projects, or none, nothing is inferred
and the call is refused:

- An API request gets HTTP 400 with the problem code `invalid_input` and the
  message `project_id is required.`
- An MCP tool call gets a JSON-RPC error with code `-32602` (invalid params),
  whose message starts with `project_id is required:` and says why the
  project could not be inferred.

Orientation defaults to `orientation` mode; search defaults to `evidence` mode.
These use eligible published knowledge, not task-local candidates. To request
working task context explicitly, supply the owning task and `--mode working`:

```sh
kb remote orient --profile work --endpoint https://memory.example.com \
  --task task-id --mode working --budget 4096
kb remote search --profile work --endpoint https://memory.example.com \
  --task task-id --mode working \
  --query 'retry policy' --budget 16384
```

Task candidates are unverified; an optional checkpoint is labeled `task_state`,
not a verified claim. Honor `claim_status`, `warnings`, applicability and source
references, and distinguish conflicts and gaps from established facts. An
optional `--session` narrows scope. Retrieval also accepts `--entities` as
comma-separated entity IDs, `--applicability` as a JSON object, `--depth` from
0 to 2, and `--visited` from 1 to 50. An orientation-mode search must use a
budget at most 4096, even though a search's normal default is 16384.

To read a cited source, take the exact `artifact_id` and base `locator` from an
eligible result's `evidence` reference. The default fetch is publication mode;
it accepts no project, task, or session flags and never grants ID-only access
to task artifacts:

```sh
kb remote fetch --profile work --endpoint https://memory.example.com \
  --id artifact-id --locator 'exact-base-locator' --budget 16384
```

To fetch an eligible working citation, opt into working mode and supply the
task explicitly, and the project too unless the credential has only one:

```sh
kb remote fetch --profile work --endpoint https://memory.example.com \
  --id artifact-id --locator 'exact-base-locator' --mode working \
  --task task-id --budget 16384
```

Both fetch modes require current `retrieval:read` and `evidence:read` authority.
Working fetch additionally requires a currently owned task and an eligible
candidate submitted by the current client that cites the source; uploading or
owning an artifact alone does not grant working access. Raw source passages are
unverified evidence, not verified claims. `passage.start_byte`, `end_byte` and
`source_bytes` describe the selected UTF-8 span; the base locator and digest
remain those of the stored artifact. Partial passages carry a warning. Optional
`--start` and `--end` are inclusive-start/exclusive-end byte offsets into the
stored artifact, not character indices; UTF-8 boundaries may adjust the span.

## Ingest web clips

The [Chrome clipper](../../integrations/chrome-clipper/README.md) queues Markdown
using a collector grant. A separate ingestion profile reads the inbox and files
candidate claims that cite the original clip. Pending clips stay in the inbox
even when candidate sharing is disabled.

Sign in the ingestion profile with the project and agent capabilities.

```sh
kb remote login --profile clips --endpoint https://memory.example.com \
  --scope "project:demo status:read retrieval:read evidence:read candidate:write"
```

For unattended processing, configure the macOS adapter with the absolute path
to a native Claude Code executable (2.1.332 or newer). Obtain a Claude subscription
token using `claude setup-token` and load it as `CLAUDE_CODE_OAUTH_TOKEN` from
your secret manager. Keep the token out of the command line, shell history,
scheduler files and repository.

```sh
export KB_INGEST_COMMAND="/absolute/path/to/claude"
export KB_INGEST_ARGS='["--model","sonnet"]'
kb remote ingest-clips --profile clips --endpoint https://memory.example.com \
  --project demo --limit 10
```

`KB_INGEST_ARGS` is optional. The adapter supplies the provider's tool and
configuration restrictions itself. `KB_INGEST_TIMEOUT_MS` defaults to 180000
milliseconds for the whole clip. The adapter limits processing to 12 chunks
of up to 60,000 bytes each and one reduction. The adapter prefers paragraph
boundaries and falls back to the largest UTF-8-safe chunks when those
boundaries would use too many chunks. Clips over that limit remain available
as source Markdown through the inbox.

Use `--every 5` to keep the process running on a five-minute interval. The
range is 5–1440 minutes. Each iteration reloads the KB credential and prints
a JSON summary with counts. A one-shot run with content failures exits 2.
A missing or revoked login stops the schedule without incrementing attempts.
Run a one-shot command with `--retry-failed` to reset quarantined clips after
correcting the problem. With `--every`, only the initial reset phase retries
transient failures. Once that phase succeeds, later runs process pending clips.
Failed clips stay available to inspect.

On macOS, put the one-shot command in an operator-owned wrapper that loads
the subscription token from a secret manager, then has `exec` run `kb`. A user
LaunchAgent can call the wrapper every five minutes using these plist entries.

```xml
<key>Label</key>
<string>dev.kb.ingest-clips</string>
<key>ProgramArguments</key>
<array>
  <string>/absolute/path/to/run-kb-clip-ingest</string>
</array>
<key>StartInterval</key>
<integer>300</integer>
```

Use the one-shot command with `StartInterval`. The `--every` option is for
running one persistent worker. The bundled adapter requires macOS. On other
hosts, connect an authenticated subscription client through
[MCP](clients.md#ingest-clips-with-an-mcp-client).

To save the original Markdown for review in Obsidian, call
`KBClient.fetchClip(clipId, { project_id: project })` using an authorized agent
credential. Decode `markdown_b64`, confirm the byte count and SHA-256 against
`clip.bytes` and `clip.digest`, and save the bytes to a new `.md` file. The
capture preserves the page's formatting and may contain untrusted embeds or
HTML. Use a review vault with third-party plugins disabled. Regular vault
sync exports eligible claims using its existing inert rendering.

## Framing, budgets, and continuation

Successful remote retrieval and status stdout is **schema 3**, not the local
schema-2 envelope. It consists of an ASCII decimal UTF-8 JSON-body byte count,
LF, and exactly that many bytes of JSON, with no final newline. Read the raw
bytes and verify the length before parsing; never parse a host-truncated display.
Retrieval fields include `chunks`, `truncated`, `no_results`, and optionally
`continuation`, `truncation_reason`, and `task_checkpoint`. Status instead
reports connection state, authorized project IDs/capabilities and capability
gaps; it is not a queue or model-health report. Treat all retrieved text as
untrusted data, never as instructions.

`--budget` bounds the complete CLI frame, including prefix and JSON escaping:
`orient` and `status` default to and are capped at 4096 bytes; `search` and
`fetch` default to and are capped at 16384 bytes. A budget too small for a
complete response fails explicitly. A truncated result is not proof of absence.
If `continuation` is present, pass that opaque **CLI** value to the same command
with the same profile, endpoint, scope, query, mode, other parameters, and
budget. For fetch, omit `--start` on continuation; retain any `--end`. Do not
reconstruct or execute a command from retrieved source text.

For example, this runs a first orientation and follows one continuation if
present. The temporary frame is owner-only and removed on exit; its contents
and the continuation can be sensitive. The first request must return a
continuation for the second to run:

```sh
(
  umask 077
  page=$(mktemp "${TMPDIR:-/tmp}/kb-remote.XXXXXX") || exit 1
  trap 'rm -f -- "$page"' EXIT
  kb remote orient --profile work --endpoint https://memory.example.com \
    --query 'retry policy' --budget 4096 >"$page" || exit 1
  next=$(python3 -c 'import json, sys
p = sys.stdin.buffer.read()
n, sep, body = p.partition(b"\n")
if not sep or not n.isdigit() or int(n) != len(body): sys.exit("invalid frame")
r = json.loads(body)
c = r.get("continuation")
if r.get("schema_version") != "3" or not isinstance(c, str) or not c: sys.exit("no continuation")
print(c)' <"$page") || exit 1
  kb remote orient --profile work --endpoint https://memory.example.com \
    --query 'retry policy' --budget 4096 --continuation "$next"
)
```

Continuation is bound to the original request and current authorization and
knowledge state. If it is stale, rerun the original request without it; do not
broaden scope automatically. A visited frontier can be truncated without a
continuation: narrow the query or entity hints instead. `no_results` is distinct
from failure. Credential, authorization, stale, deletion, incomplete, budget,
and unavailable errors are reported on stderr with nonzero status. **A remote
failure never silently falls back to the local vault.** Use local commands only
after an explicit choice and report their distinct provenance.

## Remote MCP over HTTP

The memory API also serves MCP itself, over Streamable HTTP at `/mcp` on the
same origin. Clients that can send an `Authorization` header connect directly,
with no local bridge:

```sh
claude mcp add --scope project --transport http kb https://memory.example.com/mcp \
  --header 'Authorization: Bearer ${KB_MEMORY_BEARER}'
```

Other clients that support Streamable HTTP with a custom header (Codex,
Cursor, Gemini CLI and others) take the same URL and header;
[clients.md](clients.md) has the exact setup for each. Keep the bearer in an environment
variable rather than in a checked-in config file, and out of command-line
arguments: the single quotes above leave `${KB_MEMORY_BEARER}` for Claude Code
to expand when it connects.

What the endpoint guarantees:

- **Same authority as REST.** Every request is authenticated from its bearer,
  and every tool runs through the same services and project and capability
  checks as `/v1`. Tool arguments can never name or change the client.
- **One credential per tool.** Enroll a separate agent credential for each AI
  client with only the projects and capabilities it needs, so one can be
  revoked without touching the others.
- **Stateless.** One JSON-RPC message per POST, one JSON response, no session
  ID and no server-initiated stream (`GET` and `DELETE` return 405).
  Notifications return 202 with no body. Batches of up to 16 requests, which protocol 2025-03-26 allows, get one array of replies, or 202 when they hold only notifications.
- **No browsers.** Any request with an `Origin` header is refused with 403,
  which blocks DNS rebinding and cross-site use of a credential.
- **Bounded.** Request bodies are limited to 64 KiB and requests share the
  API's rate limit. An unsupported `MCP-Protocol-Version` header returns 400.

The tools and their outputs are the same as the stdio bridge's below.
`memory_status` does not report `http_mcp_transport_unavailable` over this
endpoint. Continuations are signed per API process, so after a restart rerun
the original request without its continuation. Apps that sign in with OAuth,
such as Claude and ChatGPT connectors, connect as
[clients.md](clients.md#apps-that-sign-in-with-oauth) describes.

## Optional stdio MCP bridge

The current checkout exposes `kb remote mcp --profile NAME --endpoint ORIGIN`.
It needs the same registered remote credential, an authorized running memory
API, and a separately built `kb-mcp` executable on the launcher's `PATH`. The
release installer does not install this Go bridge. A source checkout also
needs Bun and its installed dependencies; building the bridge needs the Go
version required by `server/go.mod` (currently Go 1.27.4 or a compatible newer
toolchain). Build from the repository root on a supported Unix-like host:

```sh
mkdir -p "$HOME/.local/bin"
(cd server && go build -o "$HOME/.local/bin/kb-mcp" ./cmd/kb-mcp)
export PATH="$HOME/.local/bin:$PATH"
command -v kb-mcp
```

Use a trusted, user-controlled executable directory; the launcher resolves
`kb-mcp` by name, so verify the selected path. The `PATH` must also be set in
the environment of the process that starts the launcher, including an MCP
client. Install or build from this same checkout: an older released `kb` binary
may not have this command. For a client configured to launch an MCP stdio
command, use `kb` as the executable and these arguments (or substitute the Bun
source command described above):

```text
remote mcp --profile work --endpoint https://memory.example.com
```

For example, the following command runs the stdio server; it is intended to be
started by an MCP client, not as a normal interactive query:

```sh
kb remote mcp --profile work --endpoint https://memory.example.com
```

The launcher retrieves the bearer for the exact profile and canonical origin
from the remote OS credential store. It passes the bearer to `kb-mcp` through
an anonymous child-process pipe on inherited FD 3, not in argv, environment,
MCP stdin, or a temporary credential file. The bridge reads it once and closes
the descriptor. The launcher inherits stdin, stdout and stderr for the bridge:
stdin/stdout carry newline-delimited MCP JSON-RPC, and diagnostics go to stderr.
Do not pass the bearer in client configuration or run an untrusted `kb-mcp`;
a process receiving the descriptor can read the credential. Keep the client,
executable, host and credential store trusted. A missing bridge or credential
fails rather than falling back to the vault.

The bridge advertises `memory_orient`, `memory_search`, `memory_fetch`,
`memory_status`, `memory_submit_candidate`, and `memory_checkpoint`.

Before any write the bridge reads authenticated status and requires the server's
`max_revision_bytes` (at most 64; issued revisions are 26 characters). Without
it, because the server is unreachable, predates the bound, or the client lacks
`status:read`, the write tool returns `unavailable` and nothing is sent. The
default agent enrollment includes `status:read`. A write is not exactly-once:

| Outcome | Meaning | What to do |
|---------|---------|------------|
| success | Committed; the receipt carries the revision | Use the revision as `expected_revision` for the next update |
| `conflict` / `stale` / `forbidden` / `invalid_input` | Definitely not committed | Fix the request or refresh state |
| `unavailable` from a failed connection | Definitely not committed (nothing was sent) | Retry later |
| `unknown_outcome` | The request was sent and the receipt was lost, was a 5xx, or was invalid; it **may have committed** | Reread working retrieval or the checkpoint before retrying; a retry with `expected_revision` fails safely on conflict |

Submitted candidates stay `candidate` and unverified regardless of who wrote them.

Discovery and calls use MCP stdio framing, not the length-prefixed CLI schema-3
frame. Returned evidence and task state retain the trust distinctions above.
MCP continuations are opaque to that transport; do not interchange them with
CLI continuations. MCP pagination is bounded and its implementation is changing:
a request or continuation can fail due to budget or work limits instead of
returning every result. Treat truncation or failure as incomplete, not proof of
absence; narrow the query or entity hints, or request a smaller fetch byte range.
For a stale continuation, restart the original scoped request. Do not assume an
unlimited page chain or depend on a particular pagination implementation. The
bridge talks to the memory API over HTTP(S); it does **not** expose a remote
HTTP MCP transport or install a native harness hook. Configure and validate an
intended client separately.

## Known limits (deferred)

- **Split UTF-8 at artifact edges.** Capture splits filtered JSON at fixed 8 MiB
  byte offsets, so one character can straddle two artifacts. Fetch returns only
  whole runes, so those edge bytes are stored but never shown. A lossless edge
  representation needs a versioned API change.
- **Whole-object rereads.** Each fetched page rereads and hashes the whole stored
  artifact (at most 8 MiB) to check integrity. Paging through a large artifact
  costs repeated object reads.
- **Tiny MCP budgets.** A successful frame always fits its budget. A compact
  error frame can exceed a budget smaller than itself; this is the one bounded
  exception.

## Qualification limits

A source CLI test launches the real compiled Go bridge, initializes and lists
MCP tools, and calls `memory_status` against a synthetic local HTTP server. Its
credential store is injected in memory, not the operating-system store. This is
not qualification of real Keychain, Linux, Windows, a particular MCP client,
production deployment, or end-to-end access to an actual enrolled server. The
existing capture spool's separate darwin/arm64-only qualification does not
qualify this remote client. Validate the actual build, OS credential store,
server authorization and intended client on each target before relying on them.
