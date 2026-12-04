# Chrome clipper for remote KB

Capture the current page or browser selection as Obsidian-compatible Markdown
and queue it in a remote KB project. Open the clipper, review the Markdown,
choose a project, and click **Clip to KB**. Use the optional note to tell the
ingestion worker what information you want to keep.

## Install

Use Chrome 116 or later. Each [kb release](https://github.com/JustinBeaudry/kb/releases)
attaches a built clipper as `kb-web-clipper_<version>.zip`. Unzip it, then
skip to loading it below.

To build from source instead, run this from the repository root.

```sh
cd integrations/chrome-clipper
bun install --frozen-lockfile
bun run build
```

Open `chrome://extensions`, enable **Developer mode**, and choose **Load
unpacked**. Select the unzipped folder, or `integrations/chrome-clipper/dist`
if you built it, and pin the extension to the toolbar. To update, replace the
folder's contents and click the reload icon on the extension's card.

## Connect to KB

Enter your remote KB HTTPS origin and click **Sign in with OAuth**. Chrome
asks for access to that origin. On the KB host, review the pending request
and approve the code and project shown in the browser.

```sh
kb-admin oauth-approve --code CODE --project PROJECT \
  --capabilities policy:read,status:read,artifacts:write
```

The project needs an active capture policy. Inspect it with `kb-admin policy`
and configure it with `kb-admin policy-update` if needed.

For a development server on `127.0.0.1` or `[::1]`, the connection form can
also accept an enrolled collector bearer. Use the minimum project grant and
keep credentials out of the repository and command line.

## Capture and process

Open the popup from the toolbar or with **Cmd/Ctrl+Shift+Y**. When text is
selected, Chrome starts with the selection. Switch to **Full Page** as
needed. Edit the Markdown, then click **Clip to KB** or press
**Cmd/Ctrl+Enter**. Reopen the popup on that tab to recover saved edits after
an interruption.

The success receipt means the source is queued. Use a separate agent login
to [process the inbox](../../docs/integrations/remote.md#ingest-web-clips) or
ask an [MCP client](../../docs/integrations/clients.md#ingest-clips-with-an-mcp-client)
to ingest it. The ingestion step creates candidate claims citing the clip.
