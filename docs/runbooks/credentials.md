# Memory credential custody

No credential value belongs in source, Docker build arguments, TOML, logs, screenshots, command-line arguments or backup archives. Scoped client credentials are distinct from graph/S3 credentials, maintenance infrastructure authority and owner host administration. There is no remote owner bearer.

## Protected runtime files

Files must be absolute, regular, owned by the runtime UID7474, bounded in size and unreadable by group/others. `/run/kb` is owner-only. Configuration rejects a value and its `_FILE` alternative supplied together. Journal keyring and maintenance control authority require protected files.

| Role | Runtime configuration | Custody |
|---|---|---|
| Retrieval cursor authentication | `KB_RETRIEVAL_HMAC_KEY_FILE` | API and graph supervisor; bind digest and require rotation during restore |
| Graph authentication | `KB_GRAPH_SECRET_FILE` | API/worker/graph only; not clients |
| Evidence storage | `KB_S3_ACCESS_KEY_FILE`, `KB_S3_SECRET_KEY_FILE` | Evidence bucket only; no lifecycle expiry or physical deletion of permanent fences |
| Independent journal storage | `KB_JOURNAL_ACCESS_KEY_FILE`, `KB_JOURNAL_SECRET_KEY_FILE` | Separate bucket/namespace and credentials, outside graph/evidence restore |
| Journal authentication | `KB_JOURNAL_KEYRING_FILE`, active `KB_JOURNAL_KEY_ID` | Separately recoverable old and current 32-byte authentication keys |
| Maintenance authority | `KB_MAINTENANCE_SECRET_FILE` | Infrastructure admit/finish/state only; cannot administer owners |
| Backup storage | `KB_BACKUP_ACCESS_KEY_FILE`, `KB_BACKUP_SECRET_KEY_FILE` | Separate backup namespace and credentials |
| Archive recipients, decryption and manifest authority | `KB_BACKUP_KEYRING_FILE` | Retained age identities plus independent authenticated-writer authority; never archived |

The packaging entrypoint can materialize a fixed list of sealed Railway `*_CONTENTS` variables into mode0600 files, export the corresponding `_FILE` path and unset those contents in the child environment. It never sources, evaluates or prints input. The names are `KB_GRAPH_SECRET_CONTENTS`, `KB_RETRIEVAL_HMAC_KEY_CONTENTS`, `KB_MAINTENANCE_SECRET_CONTENTS`, `KB_JOURNAL_KEYRING_CONTENTS`, evidence/journal/backup access and secret key names with `_CONTENTS`, and `KB_BACKUP_KEYRING_CONTENTS`. Supply each role only to services that need it. Sealed variables remain accessible to the provider/control-plane operator; file materialization does not protect against that trusted operator.

Journal keyring is a strict map of opaque key IDs to base64 32-byte keys. Backup keyring contains `authority_key_id`, `authority_keys` (base64 32-byte keys), `recipients` (key ID to age public recipient) and `identities` (key ID to age private identity). Generate actual values through a protected local process or secret manager; this runbook deliberately contains none. Keep a separately encrypted recovery copy outside the graph/evidence/backup restore lifecycle and test access after host loss.

Neo4j initial authentication uses a small helper compiled against the exact pinned Neo4j libraries. It reads the password from stdin into memory and invokes the vendor command in-process. The password never enters OS argv; helper output is suppressed. Never replace this with `neo4j-admin ... PASSWORD`, authentication disabled or secret-bearing shell tracing.

## Enrollment and rotation

The host Unix path is owner-only and validates the peer UID and fixed child execution handshake. `kb-admin setup` or `enroll` writes a scoped bearer to an already-open owner-only file/pipe descriptor. Import through the client credential adapter; never copy it through terminal stdout. If a host-exec channel cannot preserve a pipe descriptor, use an owner-only host file, protected transfer/import and cleanup. Qualify that channel before claiming live enrollment.

Client bearers can expire and be rotated:

- `kb-admin setup`, `enroll` and `rotate` take `--ttl DURATION`, a Go duration between `1h` and `8784h` (366 days). The bearer stops authenticating at that instant; the next request gets `401`. Without `--ttl` the bearer does not expire, which is the previous behavior. Prefer `--ttl 2160h` (90 days) for agents.
- Over HTTP, `POST /v1/clients` takes the same bound as `ttl_seconds` (3600 to 31622400). The response's `client.expires_at` says when the bearer stops authenticating, and is absent for a bearer without expiry. A value outside the bound is rejected with `400` before anything is enrolled.
- `kb-admin rotate --client-id ID --credential-fd 3 [--ttl DURATION]` issues a fresh bearer for an active client and writes it to the descriptor, like `enroll`. Grants are unchanged. The old bearer stops working in the same transaction, and the auth epoch advances, so export cursors and other state bound to it are stale. A revoked client cannot be rotated; enroll a new one.
- `kb-admin list` shows `ExpiresAt` for each client. Rotate before that time, then import the new bearer on the client with `kb remote credential-set`. A command line signed in with `kb remote login` needs none of this: its OAuth grant refreshes itself until the grant's own lifetime ends.

## Owner key loss or theft

The owner's Nostr key is the only signer of verified knowledge. kb holds only its public half. If the private key is lost, decisions can no longer be approved by signature. If it is stolen, whoever holds it can approve decisions as the owner. Replace it on the host:

1. Generate a new key on a device you control, in your Nostr signer or Buzz. Never move a private key to the service host.
2. On the service host, run `kb-admin owner-rotate --owner-public-key NEW_64_HEX`. It prints the owner ID, the retired key, the new key and the time, and nothing secret.
3. From that moment, every signature by the old key fails: pending decision challenges and Buzz replies signed with it are refused, and the old key is kept as retired so it can never be enrolled again. Client bearers and grants are unchanged.
4. If the key was stolen, review what was approved while it was out of your hands. Run `kb-admin judgments --signer OLD_64_HEX`, with the retired key that step 2 printed, to list everything that key signed, oldest first: when, approve or reject, the project, the decision and the candidate revision. Add `--since YYYY-MM-DD` to start from the day you think the key was lost, and pass `next` as `--after` to page. Without `--signer` it lists every judgment, and `current_key` is false for any key that is no longer enrolled. Use `kb-admin invalidate` on any verified claim you did not mean to approve, and `kb-admin decisions` for decisions still open.
5. Re-run `kb-admin decision-challenge` for anything that was waiting on your signature and sign it with the new key.

Drill it once on a test instance: rotate to a new key, confirm a challenge signed with the old key is refused and one signed with the new key is accepted, then confirm that rotating back to the old key fails.

Host access is a separate authority. Anyone who can run `kb-admin` on the host can already enroll clients and adjudicate, so `owner-rotate` adds no power the host did not have. Protect host access as you would the key itself.

## Approving an app over OAuth

An app that connects by URL (a hosted MCP connector) opens kb's approval page in your browser. The page shows the host it will send you back to, the name the app gives itself, what it asks for, and an eight-character approval code. Nothing is granted from the page. An app that registered itself is marked "not verified". An app that identifies itself with a published client ID metadata document, as Claude does with **Use Claude's published identity**, is shown with the site that published it, because kb read its description from there; `kb-admin oauth-requests` shows that URL as its client ID.

1. Make sure you started this connection yourself, and that the host on the page is the app you expect. If not, close the page.
2. On the service host, `kb-admin oauth-requests` lists pending requests as JSON, with their codes, hosts and requested scope.
3. Approve with `kb-admin oauth-approve --code CODE --capabilities LIST [--project LIST] [--ttl 720h]`. Without `--project`, the grant is the one project the request asked for; a request that asked for several projects, or none, needs `--project`. You may grant fewer projects or capabilities than the app asked for, never more, and only agent capabilities. The grant lasts `--ttl`, 30 days by default and 90 at most.
4. Or refuse with `kb-admin oauth-deny --code CODE`. The page returns the browser to the app with `access_denied`.
5. The page notices your decision within a few seconds and returns you to the app. A request you leave alone expires after 10 minutes.

The app then holds the client `oauth-<grant id>`, with exactly the projects and capabilities you granted. A client granted one project can leave `project_id` out of its project-scoped MCP tool calls; kb uses that project and authorizes it as if it were named. Its access token works only at `/mcp`, lasts an hour and is refreshed by the app until the grant expires.

The `/v1` API applies the same rule for the credentials that can call it, such as an enrolled agent client: a project-scoped request (orient, search, candidates, checkpoints, exports, or working-mode evidence) that leaves `project_id` out uses the credential's only granted project, authorized as if it were named. A credential granted several projects, or none, must still name one and otherwise gets `invalid_input`.

- `kb-admin list` shows each app as `oauth-<grant id>`, with the host its sign-in returns to and when its grant ends (`OAuth.GrantExpiresAt`). Its own `ExpiresAt` is only the current access token.
- `kb-admin access --client-id oauth-<grant id>` shows what the app touched, including any use of its token outside `/mcp`.
- `kb-admin revoke --client-id oauth-<grant id>` stops the app at once. Its next refresh fails and removes the grant. To connect it again, start a new approval.
- A refresh token used twice revokes the grant by itself, because one copy is in someone else's hands. If an app reports it was disconnected, look at its access before approving it again.

## Access audit trail

The api counts every authorization decision an authenticated client causes: one row per client, project, capability and UTC day, with allowed and denied counts and the first and last time seen. It records counts and times only, never request content, queries, bearers or source addresses. Rows are buffered in memory and written to the graph every 30 seconds and on clean shutdown, and rows older than 400 days are pruned.

- `kb-admin access [--client-id ID] [--project PROJECT] [--capability CAP] [--since YYYY-MM-DD] [--limit 100] [--after CURSOR]` prints the trail as JSON, newest day first. The default window is the last 30 days. Pass the returned `next` as `--after` for the next page. `--capability` matches one capability exactly, or, when it ends in `:`, every capability under that prefix: `--capability mcp:` shows only remote MCP tool use, and `--capability auth:` only refused bearers.
- A project of `*` means the client asked for a project it was never granted. Denials there are the first thing to look at after a suspected credential leak; then revoke or rotate the client.
- A project of `""` means a request that names no project, such as `status:read`.
- Remote MCP tool use is also counted under `mcp:` and the tool's name, such as `mcp:memory_search`, with the project its arguments name, or the one kb inferred when they name none. `memory_orient`, `memory_search` and `memory_fetch` all authorize as `retrieval:read`, so these rows show which tools an agent actually calls. A call counts as allowed when it answered with a result, and as denied when it answered with any error: invalid arguments, a stale continuation, a refused project or capability, or a failure such as `unavailable`. Like every row, a tool counts once per request, so a batch that calls the same tool twice for one project counts once, denied if either call was. Calls of a name kb does not serve are not counted. Read them with `kb-admin access --capability mcp:`.
- Refused bearers are counted too, with no project. A bearer that names a revoked client is counted under that client as `auth:revoked`, and one past its expiry as `auth:expired`: either means a copy of that credential is still in use somewhere, so find it. A well-formed bearer that names no client is counted under client `*` as `auth:unknown`; a steady rise there means someone is guessing. Requests with no bearer, or one that is not 64 characters, are refused by the public guard before authentication and appear only as `401` counts in the request logs.
- If the api is shut down abruptly, up to 30 seconds of counts can be lost. If more than 10,000 distinct rows build up between flushes, new rows are dropped and the api logs `access_audit_dropped`.

Rotate keys by adding new named keys while explicitly retaining old journal authentication keys, backup authority keys and age identities needed by retained evidence/backups. Verify both old and new archive reads, then verify that an old archive fails closed without its retained identity. Removing keys is deliberate data loss after retention, not routine rotation. Do not change journal namespace or reset sequence to recover capacity. A 9000 warning requires extension planning; sequence10000 closes admission.

## Provider guarantees to measure

Use isolated keys to test conditional-create races for evidence and independent conditional head updates/readback for journal. Verify anonymous denial and cross-bucket scoped credential denial. Railway bucket HTTPS is publicly reachable authenticated storage; it has no private-network endpoint, object locks/versioning or automatic bucket backups. Provider/operator rollback or deletion of independent storage remains a trusted-party risk. An encrypted hash chain cannot detect a malicious provider returning an old internally consistent head without an external freshness authority.
