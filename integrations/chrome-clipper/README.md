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

[KB](https://justinbeaudry.com/kb/) is self-hosted memory for your AI tools.
The clipper sends pages to your own KB server, so you need one running
before you sign in. If you don't have one, [deploy KB on
Railway](../../README.md#deploy-on-railway).

Signing in creates an OAuth grant that lets the clipper read the capture
policy and server status, and stage clips in the projects you approve. You
approve the grant on the KB host, so you need shell access to it.

1. Open the clipper and enter your KB server's HTTPS origin, for example
   `https://kb.example.com`. Click **Sign in with OAuth**.
2. Chrome asks for access to that origin. Allow it.
3. A KB approval page opens. It shows the address it will return to, the
   capabilities requested, an eight-character approval code, and the
   command to approve it. Check that you started this request.
4. On the KB host, run the command from the page. The clipper doesn't ask
   for a project, so replace `PROJECT` with the project to clip into, or
   several separated by commas:

   ```sh
   kb-admin oauth-approve --code CODE --project PROJECT \
     --capabilities policy:read,status:read,artifacts:write --ttl 720h
   ```

   To see every pending request first, run `kb-admin oauth-requests`. It
   prints JSON with each request's code, return host and requested scope. To
   refuse one, run `kb-admin oauth-deny --code CODE`. A request expires
   after 10 minutes.
5. Within a few seconds, the sign-in window closes and the clipper is
   signed in. Open it from the toolbar to start clipping. The grant lasts
   `--ttl`: 30 days (`720h`) by default and `2160h` (90 days) at most.

The project also needs an active capture policy. Check it with
`kb-admin policy` and set it with `kb-admin policy-update`. See
[credentials](../../docs/runbooks/credentials.md#approving-an-app-over-oauth)
for more on OAuth grants.

### Run kb-admin on Railway

On a Railway deployment, `kb-admin` runs on the **graph** service, not the
api. Link the Railway CLI to your KB project with `railway link`, then run
each command over SSH. Run `kb-admin` directly, not through
`kb-runtime-entrypoint`; it switches to the runtime user by itself:

```sh
railway ssh --service graph -- kb-admin oauth-requests
railway ssh --service graph -- kb-admin oauth-approve --code CODE \
  --project PROJECT --capabilities policy:read,status:read,artifacts:write
```

On any other host, run `kb-admin` where the graph service runs. See
[deployment](../../docs/runbooks/deployment.md) for details.

### If sign-in fails

| The clipper says | What to do |
|------------------|------------|
| Allow access to this KB origin | Click **Sign in with OAuth** again and allow Chrome's permission prompt. |
| Approve a collector grant with policy:read, status:read, and artifacts:write | The grant is missing a capability. Sign in again and approve all three capabilities. |
| Ask the KB owner to approve at least one project | Sign in again and pass `--project` when you approve. |
| Ask the KB owner to initialize capture policy | Create one with `kb-admin policy-update`. |
| Could not reach KB | Check the origin, and check that `https://YOUR-ORIGIN/readyz` returns 200. |

If the approval page expired before you approved it, click **Sign in with
OAuth** again to get a new code.

### Local development

For a development server on `127.0.0.1` or `[::1]`, the connection form can
also accept an enrolled collector bearer under **Use enrolled bearer token**.
Use the minimum project grant and keep credentials out of the repository and
command line.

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
