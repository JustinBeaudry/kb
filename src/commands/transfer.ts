import { defineCommand } from "citty";
import { closeSync, openSync, readFileSync, unlinkSync, writeFileSync } from "node:fs";
import type { CredentialStore } from "../capture/types";
import { HTTPTransferGateway } from "../gateways/memory.gateway";
import { RemoteCredentials } from "../gateways/remote-credentials";
import { FileSyncFolder } from "../repositories/vault-sync.repository";
import { FileBundleWriter, FileVaultRepository } from "../repositories/vault.repository";
import { onlyProject, profileAccount } from "../services/remote.service";
import { TransferService, type ImportManifest, type TransferError, type TransferGateway } from "../services/transfer.service";
import { abortableSleep, MAX_SYNC_INTERVAL_MINUTES, MIN_SYNC_INTERVAL_MINUTES, syncOnSchedule, VaultSyncService } from "../services/vault-sync.service";

const actions: Record<TransferError["code"], string> = {
  invalid_input: "Check the command arguments: explicit vault, project, task and selected file IDs (--select all needs 1 to 1000 eligible files). --project may be left out of export and vault-sync only when the profile's credential is authorized for exactly one project and can read its status.",
  approval_stale: "--approve must be the approval_digest that preview printed for this manifest. If it was, the manifest, selected sources or policy changed since; run preview again and approve the new digest.",
  policy_paused: "Capture policy is paused for this project; nothing was read or uploaded.",
  vault_unavailable: "The vault path is missing or unreadable.",
  output_exists: "preview never overwrites a manifest: delete the old one or choose a new --manifest path. For export, choose a new, empty output path, or pass --resume to continue an interrupted export. vault-sync only writes to a new or empty folder, or one it created, and never over a note it did not write; rename that note to continue.",
  sync_running: "Another vault-sync of this folder is running. Let it finish; a scheduled run tries again at its next interval.",
  credential_unavailable: "Sign both profiles in for this origin with kb remote login (the evidence profile asks for artifacts:write), or register a bearer with kb remote credential-set.",
  unauthorized: "Credential rejected or revoked; enroll and register a current client credential.",
  forbidden: "This client lacks the required capability or project grant.",
  stale: "Authorization or the export cursor changed; restart without --resume.",
  conflict: "Refresh state before retrying.",
  deleted: "The requested record was deleted.",
  incomplete: "Evidence is incomplete; retry later.",
  budget: "The response exceeded its bound.",
  unavailable: "Remote service or response unavailable; no local fallback was used. Retry to resume.",
};
function report(code: TransferError["code"]): void {
  process.stderr.write(JSON.stringify({ error: { code, action: actions[code] } }) + "\n");
  process.exitCode = 1;
}
function emit(value: unknown): void {
  process.stdout.write(JSON.stringify(value, null, 2) + "\n");
}

export type TransferDependencies = {
  credentials: CredentialStore;
  gateway: (origin: string, agentToken: string, evidenceToken: string | undefined) => TransferGateway;
  /** vault-sync --every waits with this; tests replace it. */
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>;
};

/** Parses --every: whole minutes within the schedule's bounds. */
function intervalMinutes(value: string): number | undefined {
  if (!/^[0-9]{1,4}$/.test(value)) return undefined;
  const minutes = Number(value);
  return minutes >= MIN_SYNC_INTERVAL_MINUTES && minutes <= MAX_SYNC_INTERVAL_MINUTES ? minutes : undefined;
}

/** The project to export or sync: --project, or else the agent credential's
 * only authorized project, read from the server's status through the gateway
 * that already holds this invocation's bearer, so one run uses one
 * credential. Several projects, none, or a credential that cannot read its
 * status need --project. */
async function resolveProject(named: string | undefined, gateway: () => TransferGateway | undefined): Promise<{ ok: true; value: string } | { ok: false; code: TransferError["code"] }> {
  if (named) return { ok: true, value: named };
  const holder = gateway();
  if (!holder) return { ok: false, code: "credential_unavailable" };
  if (!holder.authorizedProjects) return { ok: false, code: "invalid_input" };
  const projects = await holder.authorizedProjects();
  if (!projects.ok && projects.error.code !== "forbidden") return { ok: false, code: projects.error.code };
  const project = projects.ok ? onlyProject(projects.value) : null;
  return project ? { ok: true, value: project } : { ok: false, code: "invalid_input" };
}

async function token(credentials: CredentialStore, profile: string | undefined, endpoint: string): Promise<string | undefined> {
  if (!profile) return undefined;
  const account = profileAccount(profile, endpoint);
  if (!account) return undefined;
  const result = await credentials.get(account);
  return result.ok ? result.value : undefined;
}

export function createTransferCommand(dependencies: TransferDependencies = { credentials: new RemoteCredentials(), gateway: (o, a, e) => new HTTPTransferGateway(o, a, e) }) {
  return defineCommand({
    meta: { name: "transfer", description: "Selected import of local vault files as remote candidates, portable export, and a read-only Obsidian view (vault-sync). Never rewrites vault originals." },
    args: {
      action: { type: "positional", required: true, description: "inventory, preview, apply, export, or vault-sync" },
      vault: { type: "string", description: "inventory/preview: explicit vault path" },
      project: { type: "string", description: "Project binding; export and vault-sync default to the credential's only authorized project" },
      task: { type: "string", description: "Task binding (required for preview: imports are task-scoped candidates)" },
      session: { type: "string", description: "Optional session binding" },
      select: { type: "string", description: "preview: comma-separated vault file IDs from inventory, or all for every safe file except kb's generated pages and vault-sync copies (at most 1000)" },
      "include-raw": { type: "boolean", description: "preview: allow selected raw/ files (default off)" },
      "include-sessions": { type: "boolean", description: "preview: allow selected sessions/ files (default off)" },
      manifest: { type: "string", description: "preview: new manifest output file; apply: approved manifest" },
      approve: { type: "string", description: "apply: approval digest printed by preview" },
      out: { type: "string", description: "export: new output directory; vault-sync: folder inside an Obsidian vault that the sync owns" },
      resume: { type: "boolean", description: "export: continue an interrupted export in --out" },
      profile: { type: "string", description: "Agent profile (policy:read, candidate:write, evidence:read, memory:export)" },
      "evidence-profile": { type: "string", description: "apply: collector profile with artifacts:write" },
      endpoint: { type: "string", description: "Registered HTTPS origin" },
      every: { type: "string", description: `vault-sync: keep running and sync again every N minutes (${MIN_SYNC_INTERVAL_MINUTES}-${MAX_SYNC_INTERVAL_MINUTES}), one JSON line per run` },
    },
    async run({ args }) {
      try {
        const action = args.action;
        if (action === "inventory") {
          if (!args.vault) return report("invalid_input");
          const vault = FileVaultRepository.open(args.vault);
          if (!vault.ok) return report("vault_unavailable");
          const inventory = await vault.value.inventory();
          if (!inventory.ok) return report("vault_unavailable");
          return emit({ vault: vault.value.root, entries: inventory.value });
        }
        if (!["preview", "apply", "export", "vault-sync"].includes(action) || !args.profile || !args.endpoint) return report("invalid_input");
        if (action === "vault-sync") {
          if (!args.out) return report("invalid_input");
          const { profile, endpoint, out } = args;
          if (args.every !== undefined && intervalMinutes(args.every) === undefined) return report("invalid_input");
          // Inferring the project reads the bearer once; the first run reuses
          // that same bearer, so the project and the sync come from one
          // credential.
          let first = args.project ? undefined : await token(dependencies.credentials, profile, endpoint);
          const project = await resolveProject(args.project, () => (first ? dependencies.gateway(endpoint, first, undefined) : undefined));
          if (!project.ok) return report(project.code);
          const scope = { project_id: project.value, ...(args.task ? { task_id: args.task } : {}), ...(args.session ? { session_id: args.session } : {}) };
          // Later runs read the credential again, so a scheduled sync picks up
          // a rotated bearer without being restarted.
          const runOnce = async () => {
            const agent = first ?? (await token(dependencies.credentials, profile, endpoint));
            first = undefined;
            if (!agent) return { ok: false as const, error: { code: "credential_unavailable" as const } };
            return new VaultSyncService(dependencies.gateway(endpoint, agent, undefined), (d) => new FileSyncFolder(d)).sync(scope, out);
          };
          if (args.every === undefined) {
            const result = await runOnce();
            if (!result.ok) return report(result.error.code);
            emit(result.value);
            if (result.value.completeness !== "complete") process.exitCode = 2;
            return;
          }
          const minutes = intervalMinutes(args.every);
          if (minutes === undefined) return report("invalid_input");
          const stop = new AbortController();
          const abort = () => stop.abort();
          process.once("SIGINT", abort);
          process.once("SIGTERM", abort);
          try {
            const stopped = await syncOnSchedule(runOnce, {
              everyMs: minutes * 60_000,
              signal: stop.signal,
              sleep: dependencies.sleep ?? abortableSleep,
              onResult: (result) => {
                const at = new Date().toISOString();
                if (result.ok) process.stdout.write(JSON.stringify({ at, ...result.value }) + "\n");
                else process.stderr.write(JSON.stringify({ at, error: { code: result.error.code, action: actions[result.error.code] } }) + "\n");
              },
            });
            if (stopped) process.exitCode = 1;
          } finally {
            process.off("SIGINT", abort);
            process.off("SIGTERM", abort);
          }
          return;
        }
        const agent = await token(dependencies.credentials, args.profile, args.endpoint);
        const evidence = await token(dependencies.credentials, args["evidence-profile"], args.endpoint);
        if (!agent || (action === "apply" && !evidence)) return report("credential_unavailable");
        const gateway = dependencies.gateway(args.endpoint, agent, evidence);
        const service = new TransferService(gateway, (p) => FileVaultRepository.open(p), (d) => new FileBundleWriter(d));
        if (action === "preview") {
          if (!args.vault || !args.project || !args.task || !args.select || !args.manifest) return report("invalid_input");
          // Claim the manifest path before reading the vault or calling the server, so a
          // second preview to the same path stops with a clear error instead of doing the work.
          let fd: number;
          try {
            fd = openSync(args.manifest, "wx", 0o600);
          } catch (error) {
            if ((error as NodeJS.ErrnoException).code === "EEXIST") return report("output_exists");
            throw error;
          }
          let written = false;
          try {
            const result = await service.preview({ vaultPath: args.vault, scope: { project_id: args.project, task_id: args.task, ...(args.session ? { session_id: args.session } : {}) }, fileIds: args.select === "all" ? "all" : args.select.split(","), includeRaw: !!args["include-raw"], includeSessions: !!args["include-sessions"] });
            if (!result.ok) return report(result.error.code);
            writeFileSync(fd, JSON.stringify(result.value, null, 2) + "\n");
            written = true;
            return emit({ approval_digest: result.value.digest, items: result.value.items.map((i) => ({ file_id: i.file_id, kind: i.kind, digest: i.digest, bytes: i.bytes })), omissions: result.value.omissions });
          } finally {
            closeSync(fd);
            if (!written) unlinkSync(args.manifest);
          }
        }
        if (action === "apply") {
          if (!args.manifest || !args.approve) return report("invalid_input");
          // SAFETY: TransferService.apply validates shape and recomputes the digest.
          const manifest = JSON.parse(readFileSync(args.manifest, "utf8")) as ImportManifest;
          const result = await service.apply(manifest, args.approve);
          if (!result.ok) return report(result.error.code);
          emit(result.value);
          if (!result.value.complete) process.exitCode = 2;
          return;
        }
        if (!args.out) return report("invalid_input");
        const project = await resolveProject(args.project, () => gateway);
        if (!project.ok) return report(project.code);
        const result = await service.export({ project_id: project.value, ...(args.task ? { task_id: args.task } : {}), ...(args.session ? { session_id: args.session } : {}) }, args.out, { resume: !!args.resume });
        if (!result.ok) return report(result.error.code);
        emit(result.value);
      } catch {
        report("invalid_input");
      }
    },
  });
}

export default createTransferCommand();
