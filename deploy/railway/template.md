# Deploy and Host KB — Private Knowledge Base

Deploy a private knowledge base for your AI tools. Capture sources, retrieve cited context, and keep your data in your own deployment.

## About Hosting KB

The template installs an HTTPS API, a private worker and a private Neo4j graph supervisor with a persistent volume. Configure dedicated S3-compatible evidence, deletion journal and backup storage. Use the immutable release images listed in the template and keep the graph and worker on the private network.

## Why Deploy KB on Railway

Railway can provision the KB services, volume, and object buckets together and give the API an HTTPS origin. You manage access from your own project. The same images also run on an operator-managed Docker host.

## Common Use Cases

- Save web articles and other sources for later retrieval.
- Give agents a project-scoped knowledge base with cited answers.
- Maintain independent installations for different teams or experiments.

## Dependencies for KB

### Deployment Dependencies

Use a Railway plan with at least one persistent volume and three private buckets, an authenticated Railway CLI with SSH configured, Bun for the bootstrap client, and a per-installation archive keyring. Keep an independent recovery copy of the keyring.

## First setup

1. Deploy into a fresh project and select your Railway workspace. Use one installation per Railway project. Use the generated API HTTPS domain. Supply independent archive and journal credentials and keep a protected recovery copy outside the project. See the [credential formats](../../docs/runbooks/credentials.md).
2. Verify that `KB_INSTALLATION_ID` on the graph resolves to the new Railway project ID. Supply the installation's archive keyring through the protected `KB_BACKUP_KEYRING_CONTENTS` variable. Keep the owner's private key local.
3. Create a mode-0700 directory for the deployment configuration, policy, and credential. Save this initial policy as JSON, replacing the example project ID with your own. The positive spool limit allows clips and other artifacts to be staged.

   ```json
   {"ProjectID":"demo","ExpectedRevision":"","Policy":{"Revision":"initial","SpoolLimitBytes":268435456}}
   ```
4. Use the project, environment, graph service and graph deployment instance IDs from the new installation. Populate a JSON configuration with `target`, `railwayProject`, `environment`, `graphService`, `graphInstance`, `installationID`, `apiOrigin`, `ownerID`, `ownerPublicKey`, `project`, `policyFile` and `credentialFile`. The graph instance ID is the SSH target. Use absolute paths for the two files and for the optional `sshIdentity` key path.
5. From a KB source checkout, run the preview and apply.

```sh
bun run deploy/install.ts plan --target railway --config "$KB_INSTALL_CONFIG"
bun run deploy/install.ts apply --target railway --config "$KB_INSTALL_CONFIG"
```

The installer runs the shared bootstrap through noninteractive Railway SSH, retrieves the scoped credential over SCP, and verifies authenticated access for the initial project. Configure SSH access with Railway before starting. The API and worker do not need public graph access.

For self-hosting, use the same images with [Docker Compose](../compose.yaml) and `--target compose`. See the [deployment runbook](../../docs/runbooks/deployment.md) for storage, backup, and recovery requirements. For support, open a [GitHub issue](https://github.com/JustinBeaudry/kb/issues).

## Template maintainer

Set the Marketplace card image in the Railway template editor using the [approved transparent KB mark](https://raw.githubusercontent.com/JustinBeaudry/kb/490400e82a6f54ec4b25209d693ec47020c52016/docs/brand/kb-mark.png).

Generate the deployment variables without including the reference project's values.

```sh
bun run deploy/railway/provision.ts "$KB_API_IMAGE" "$KB_WORKER_IMAGE" "$KB_GRAPH_IMAGE"
```

Use an empty reference project in the publisher workspace. The generator emits bucket references and per-install secret expressions for the template composer. Verify that the clone creates distinct evidence, journal and backup buckets and resolves every reference. If it cannot, provision those buckets in the target project and wire the generated references before bootstrap. The backup keyring needs a fresh age identity and independent manifest key per installation. Keep the reviewer login out of the template.

Railway's project-to-template generator preserves references and secret expressions. It leaves literal values as required inputs. In the editor, set those input defaults to the matching public values in the generated topology. For private CLI qualification, use `bun run deploy/railway/provision.ts overrides CODE SERIALIZED_CONFIG API_IMAGE WORKER_IMAGE GRAPH_IMAGE` to generate the `railway deploy` argv for an explicitly linked, empty test project. The helper rejects missing credentials and emits only public overrides.

Publish after a blank-project clone can complete authenticated setup, restart and repeat the same bootstrap without reinitializing. Verify the public image digests, support link, and actual template code before adding a deploy button.
