# KB

<img src="docs/brand/kb-mark.png" width="96" height="96" alt="KB logo">

**Memory your AI tools can build on.** Keep decisions, findings, and their sources
so your agents can pick up work across sessions. Start with a local Markdown
vault you can edit in Obsidian or a text editor. A separate, self-hosted memory
service lets authorized AI clients share knowledge across tools.

## Deploy on Railway

[![Deploy on Railway](https://railway.com/button.svg)](https://railway.com/new/template/kb-private-knowledge-base?utm_medium=integration&utm_source=button&utm_campaign=kb)

1. Deploy into a new Railway project. The template provisions the HTTPS API,
   private worker, Neo4j, and persistent storage.
2. Follow the [Railway setup guide](https://github.com/JustinBeaudry/kb/blob/d03cf9a841206a1754f682e35a52db852ee8318c/deploy/railway/template.md)
   to configure your backup keyring. Run the installer from the
   [matching source revision](https://github.com/JustinBeaudry/kb/tree/d03cf9a841206a1754f682e35a52db852ee8318c)
   to create your first KB project and verify access.
3. Use the API's HTTPS URL to [connect your AI tools](#connect-to-remote-memory).

## Get started locally

Install [Bun](https://bun.sh). The commands below create your personal vault in
`~/kb` by default and reuse it if it’s already a KB vault. If that path holds
a source checkout or another non-vault directory with files, run
`export KB_VAULT="$HOME/vaults/kb"` first to choose a separate location.
If you already cloned the repository, start at `bun install` in the clone root.

```sh
git clone https://github.com/JustinBeaudry/kb.git kb-tools
cd kb-tools
bun install --frozen-lockfile
export KB_VAULT="${KB_VAULT:-$HOME/kb}"
bun run src/cli.ts init
bun run src/cli.ts doctor
```

The examples below use `kb` as shorthand for `bun run /path/to/kb-tools/src/cli.ts`
when running from source. The [release page](https://github.com/JustinBeaudry/kb/releases)
lists standalone binaries when available.

Set `KB_VAULT` in each tool or shell that should use your vault. When you run
the CLI from the clone root with `KB_VAULT` unset, its `.kb` file selects the
bundled `knowledge/` vault.
You can safely rerun `kb init` on an existing KB vault.

Give your agent the [KB skill](skills/kb/SKILL.md) and the path to your vault.
An agent with shell and file access can use the CLI directly. For
Claude Code, an optional plugin adds capture hooks and defaults to `lazy`
context injection.

```sh
claude plugin marketplace add JustinBeaudry/kb
claude plugin install kb@kb
```

See the [harness guide](docs/integrations/harness-matrix.md) for supported
integrations.

## Capture, curate, and recall

| Step | What to do |
| --- | --- |
| Capture | Use `kb capture-session` or the optional hook to record session metadata and excerpts. You can also start with a note, document, or other source. [Session capture](skills/kb/references/sessions.md) |
| Curate | Ask an agent to file supported findings you approve. For sessions, `kb sessions --unprocessed` lists captures and `kb summarize` prepares candidates with a configured summarizer. [Ingestion](skills/kb/references/ingest.md) |
| Recall | For a known page or literal, use native Grep/Read first when vault policy permits direct reads without CLI logging and the host confines them to authorized curated files, including symlink targets. Otherwise use `kb get <page>` or `kb recall "retry limit"`. For headings and related material, use `kb map "retry policy"` then `kb get-node <id>`. [Query guide](skills/kb/references/query.md) |

Capture and retrieval run without a model. Generating new session summaries
uses the configured summarizer. Retrieval is read-only for knowledge files and
returns bounded excerpts with source paths and line ranges. Treat retrieved text
as evidence and get approval before reading raw sources or session excerpts.

Use the workspace for questions about current code. Consult KB when a change
depends on a past decision or constraint. For a crowded result, narrow the
phrase or read the matching section. [Response budgets and continuation](skills/kb/references/query.md#read-the-response-contract)

## Connect to remote memory

Remote memory uses a running KB server, explicit client credentials, and project
grants. Use the current source checkout for remote CLI features.

- **CLI.** Use `kb remote login` to authorize a profile against your host. Then
  use `kb remote orient`, `kb remote search`, or `kb remote fetch` for scoped retrieval.
  [Remote CLI setup](docs/integrations/remote.md#sign-in-with-oauth)
- **MCP.** Connect supported clients to the server's `/mcp` endpoint over
  Streamable HTTP with their own credentials. A separate `kb-mcp` build is
  available for stdio. [Client setup](docs/integrations/clients.md) ·
  [Stdio bridge](docs/integrations/remote.md#optional-stdio-mcp-bridge)
- **Chrome Web Clipper.** Save a page or selection as Markdown to a remote
  project. A separate authorized agent processes queued clips into candidate
  knowledge. [Clipper setup](integrations/chrome-clipper/README.md) ·
  [Ingest clips](docs/integrations/remote.md#ingest-web-clips)
- **Self-hosting and migration.** See the [deployment runbook](docs/runbooks/deployment.md),
  [credential guide](docs/runbooks/credentials.md), and
  [vault migration guide](docs/runbooks/migration.md).

Remote operations use the configured server. Task checkpoints and unverified
candidates carry distinct labels in retrieval. See the [remote guide](docs/integrations/remote.md)
for authorization, working memory, and evidence details.

## Develop and verify

```sh
(cd integrations/chrome-clipper && bun install --frozen-lockfile)
bun run lint
bun run test
```

For server changes, run the [Go checks and Docker restore tests](docs/runbooks/deployment.md#release-and-local-qualification).
Run `bun run eval` for the [CLI evaluations](evals/README.md). Use `kb uninstall`
for plugin-removal instructions. Your Markdown vault is preserved.

[Brand assets](docs/brand/README.md) · [MIT license](LICENSE) ·
[Inspiration: Karpathy's LLM Wiki](https://gist.github.com/karpathy/442a6bf555914893e9891c11519de94f)
