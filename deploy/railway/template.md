# KB — Private Knowledge Base

Deploy a private knowledge base for your AI tools. Capture sources, retrieve cited context, and keep your data in your own deployment.

The template installs an HTTPS API, a private worker and a private Neo4j graph supervisor with a persistent volume. Configure dedicated S3-compatible evidence, deletion journal and backup storage. Use the immutable release images listed in the template and keep the graph and worker on the private network.

## First setup

1. Deploy into a fresh project and select your Railway workspace. Use the generated API HTTPS domain. Supply independent archive and journal credentials and keep a protected recovery copy outside the project. See the [credential formats](../../docs/runbooks/credentials.md).
2. Set `KB_INSTALLATION_ID` on the graph to the new Railway project ID and supply the installation's archive keyring. Keep the owner's private key local.
3. Create a mode-0700 directory for the deployment configuration, policy, and credential. Create a JSON policy with the initial project ID, an empty expected revision, and a new policy revision.
4. Use the project, environment, graph service and graph deployment instance IDs from the new installation. Populate a JSON configuration with `target`, `railwayProject`, `environment`, `graphService`, `graphInstance`, `installationID`, `apiOrigin`, `ownerID`, `ownerPublicKey`, `project`, `policyFile` and `credentialFile`. The graph instance ID is the SSH target. Use absolute paths for the two files.
5. From a KB source checkout, run the preview and apply.

```sh
bun run deploy/install.ts plan --target railway --config "$KB_INSTALL_CONFIG"
bun run deploy/install.ts apply --target railway --config "$KB_INSTALL_CONFIG"
```

The installer runs the shared bootstrap through noninteractive Railway SSH, retrieves the scoped credential over SCP, and verifies authenticated access for the initial project. Configure SSH access with Railway before starting. The API and worker do not need public graph access.

For self-hosting, use the same images with [Docker Compose](../compose.yaml) and `--target compose`. See the [deployment runbook](../../docs/runbooks/deployment.md) for storage, backup, and recovery requirements. For support, open a [GitHub issue](https://github.com/JustinBeaudry/kb/issues).

## Template maintainer

Generate the deployment variables without including the reference project's values.

```sh
bun run deploy/railway/provision.ts "$KB_API_IMAGE" "$KB_WORKER_IMAGE" "$KB_GRAPH_IMAGE"
```

Use an empty reference project in the publisher workspace. The generator emits bucket references and per-install secret expressions for the template composer. Verify that the clone creates distinct evidence, journal and backup buckets and resolves every reference. If it cannot, provision those buckets in the target project and wire the generated references before bootstrap. The backup keyring needs a fresh age identity and independent manifest key per installation. Keep the reviewer login out of the template.

Publish after a blank-project clone can complete authenticated setup, restart and repeat the same bootstrap without reinitializing. Verify the public image digests, support link, and actual template code before adding a deploy button.
