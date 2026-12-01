# Repeatable KB Deployment Implementation Plan

> **For agentic workers:** Use superpowers:executing-plans to implement and verify each task.

**Goal** — Deploy and initialize a fresh KB from the operator's terminal without opening a graph console. Use this workflow first for a separate Chrome Web Store review instance.

**Architecture** — One deployment command takes a target configuration and supports Docker Compose on a Linux host or Railway. Both run the same API, worker and graph images and invoke the same protected bootstrap on the running graph host. The review instance adds a password-gated way to approve an existing browser OAuth request for a single test project.

**Stack** — Go, Bun, OCI images, the existing Neo4j graph supervisor, and S3-compatible storage. Docker Compose and Railway are the first deployment targets.

## Design choices

- Keep provisioning and bootstrap as separate operations under one operator workflow. Provider configuration supplies the execution target, HTTPS origin, and storage references. The bootstrap takes an installation ID, initial project policy, and owner public key. Provider APIs and credentials stay outside the images and the bootstrap.
- Support **Docker Compose** for a local development machine or an existing Linux host running Docker, and **Railway** for operators who want managed application hosting. A Compose deployment uses an explicit Docker context and project name. A Railway deployment uses explicit workspace, project, environment and service IDs. An operator can bootstrap infrastructure they provisioned themselves. Publish a **Railway Marketplace template** as a second entry point to the same Railway target and shared bootstrap.
- Package the same bootstrap runner with the graph image. Compose invokes it with `docker compose exec -T`. Railway invokes it with noninteractive SSH. Use the running supervisor and its local socket, with credential transfer through the selected target's protected file transport.
- Create an isolated deployment for review with its own graph volume, evidence, journal and backup storage, keys and roles. Expose the API over HTTPS. Keep graph, worker, admin socket and credentials private. Populate the instance with synthetic data only.
- Document the requirements an additional target needs to meet: run the three images, mount persistent graph storage, wire a private control plane, expose an HTTPS API, and execute the bootstrap on the graph host. Kubernetes or another cloud can use that contract once its deployment configuration is implemented and tested.
- Use a protected, per-instance reviewer password for OAuth. Limit its authority to the existing PKCE-bound request, the exact Chrome Web Store extension redirect, the `chrome-store-review` project, and the existing collector capabilities. Disable reviewer login by default and keep it disabled on the existing deployment. Keep the current manual approval path available for normal installs.
- Preserve the owner's private key locally. Keep generated credentials out of command arguments, terminal output and repository files. Use a protected file descriptor on the host and a verified private transfer to the operator.

## 1. Automate protected bootstrap

**Files** — Graph-host Go command and tests in `server/cmd/kb-bootstrap/`. Package the runner with `deploy/Dockerfile.graph`, reuse the fixture contract in `deploy/compose-smoke.sh`, and update `docs/runbooks/deployment.md`.

- [ ] Define the graph-host interface as `kb-bootstrap --apply --installation-id ID --owner-id ID --owner-public-key HEX --kb-project ID --policy-file FILE`. The policy can also be read from stdin. Validate the installation ID against the selected graph host before mutation and place the credential in a protected file.
- [ ] Test fresh setup, an existing owner or journal, a wrong target, a known admission refusal, a dropped SSH result, and a failed credential transfer. Require a nonzero exit for an unknown mutation outcome and preservation of any already issued credential.
- [ ] Wait for supervisor/schema readiness, enroll the owner and first scoped client, initialize and check the journal, and apply the initial policy. Leave the scoped credential in the protected host file until the operator command verifies private transfer and authenticates to the chosen API origin.
- [ ] On rerun, inspect durable state before any mutation. Skip only stages whose expected result can be confirmed. Stop on owner, journal or policy mismatch and report the exact stage that needs reconciliation.
- [ ] Run the local Compose acceptance path and verify recovery after an interruption between stages. Verify logs and process arguments contain no generated bearer.

## 2. Ship both deployment targets

**Files** — New `deploy/install.ts`, `deploy/compose.yaml`, `deploy/railway/provision.ts`, and `deploy/tests/install.test.ts`. Use `deploy/resource-manifest.json` as topology evidence and keep its existing deployment IDs out of the new target configuration.

- [ ] Define `bun run deploy/install.ts plan|apply --target compose|railway --config FILE`. Plan prints the selected target, proposed resources, isolation boundaries, API origin and change summary without writing. Read secrets through protected files or provider secret storage.
- [ ] Test repeated apply, a collision with an existing project, a missing storage role, and selection of an existing production resource. Require stable resource IDs after a successful rerun and fail closed on ambiguous resource creation.
- [ ] Implement Compose on an existing Docker host using pinned API, worker and graph images, a private network, a fresh named graph volume, and dedicated S3-compatible storage. For a public install, document and verify TLS termination at the operator's chosen ingress. Keep the test fixture and its optional proxy out of this configuration.
- [ ] Implement Railway through a pre-provisioned project or the Marketplace template using the same pinned images and equivalent isolated resources. Keep Railway-specific provisioning, service targeting and SSH transport inside the Railway path. Record resource IDs locally before running bootstrap.
- [ ] Run common acceptance on both targets. Require authenticated readiness, successful rerun, private credential transfer, and no changes in a second plan. Confirm each isolated instance references none of the existing KB's resources. Exercise restore on Compose before treating its deployment path as production-ready.

## 3. Give reviewers a self-service login

**Files** — Extend the existing OAuth authorization flow in `server/internal/handler/oauth_grant.handler.go` and `server/internal/service/oauth_request.service.go`, with corresponding service and handler tests. Wire configuration at the existing server composition root. Keep the extension on its normal OAuth flow.

- [ ] Write tests for an enabled reviewer login and for rejection when disabled, expired, rate-limited, given a wrong password, missing the OAuth browser cookie, using another redirect, or requesting another project or additional capabilities.
- [ ] Implement a reviewer-only form on the existing OAuth approval page. Bind its submission to the live browser request, validate the configured store redirect and collector scope, and use the existing transactional authorization decision. Only the server-configured test project and collector capabilities may be granted. Audit decision and client identifiers without recording the password.
- [ ] Make the grant time-bound and revocable. Use the store item ID supplied by Google to configure the exact redirect before testing.
- [ ] Run the Go gate and any affected Bun gate. Verify a real Chrome session through OAuth and **Clip to KB**, confirm the clip is present in the isolated project, and verify the reviewer grant is refused for another project. Add the stable test origin, test login, sample page and expected result to the Chrome Web Store's private Test instructions.
- [ ] After review, revoke reviewer grants and disable reviewer login.

## 4. Ship the Railway Marketplace template

**Files** — `deploy/railway/template.md` for marketplace copy and `deploy/railway/provision.ts` for reproducible service configuration. Use `.github/workflows/deployment-images.yml` to publish the same three OCI images used by Compose. Add the marketplace deploy link to `README.md` after a real marketplace publication is verified.

- [ ] Publish public, immutable releases of the API, worker and graph images. Verify access with an anonymous pull and pin the release digests in the template.
- [ ] Define the template in a new, sanitized Railway reference project. Package the HTTPS API, private worker, private graph and its persistent `/data` volume. Use Railway-generated per-install service secrets and private service references. Use public images so operators can run the documented noninteractive graph bootstrap.
- [ ] Deploy the unpublished template into a second, blank project. Verify fresh volume and bucket identities, private service networking, asset pulls, and working service references. Railway bucket references are documented, but whether the required bucket topology survives template cloning is a test result. If it does not, have the existing Railway provisioning step create or wire dedicated evidence, journal and backup storage before invoking bootstrap. Document that step in the listing.
- [ ] Have the operator supply their own public owner key and use the same deploy command to finish setup. Verify authenticated status and a synthetic write after a fresh clone, first restart, and repeated bootstrap. Confirm the setup requires neither graph-console input nor the publisher's credentials.
- [ ] Inspect the generated template definition and deploy form for leaked values, old resource references, reviewer login, or personal data before publication. Keep both the review deployment and the reference project separate from the existing KB.
- [ ] Publish under the owner-controlled workspace as **KB — Private Knowledge Base** in **AI/ML**. Proposed description: “Deploy a private knowledge base for your AI tools. Capture sources, retrieve cited context, and keep your data in your own deployment.” Document hosting and storage requirements and GitHub Issues for support. Verify the public listing and deployed template code before adding the deploy button.

The marketplace template uses Railway's usage-based kickbacks. Keep the same images and bootstrap available for self-hosting. Railway's [kickbacks documentation](https://docs.railway.com/templates/kickbacks) covers eligibility, rates, support and payout options.

## Acceptance

A fresh installation reaches authenticated readiness through each target without console input. Re-running the same bootstrap preserves initialized state, and an ambiguous write stops with its credential file intact. The review instance can run on either target and uses independent resources. A fresh Chrome profile can sign in and submit a clip end to end, and the grant is refused for all other projects. A customer can deploy the published template into their own Railway project and complete setup using the same instructions tested on a blank clone.
