import { createHash } from "node:crypto";
import { homedir } from "node:os";
import { join } from "node:path";
import { validBearer } from "../capture/credentials";
import type { CredentialStore } from "../capture/types";
import { HTTPClipGateway } from "../gateways/clip.gateway";
import { canonicalOrigin, HTTPMemoryGateway } from "../gateways/memory.gateway";
import { createClipDistiller } from "../gateways/claude.gateway";
import { FileSyncFolder } from "../repositories/vault-sync.repository";
import { ClipIngestService } from "../services/clip-ingest.service";
import { onlyProject, profileAccount } from "../services/remote.service";
import { abortableSleep } from "../services/vault-sync.service";

type Options = {
  profile: string;
  endpoint: string;
  project?: string;
  limit: number;
  every?: number;
  retryFailed?: boolean;
};

const transient: ReadonlySet<string> = new Set(["sync_running", "unavailable", "conflict", "stale", "incomplete"]);
const actions: Readonly<Record<string, string>> = {
  invalid_config: "Configure the isolated subscription adapter before running ingestion.",
  adapter_unavailable: "Run on a host with the documented provider isolation or use the remote MCP clip workflow.",
  provider_auth: "Renew the subscription adapter login or token before retrying.",
  credential_unavailable: "Sign in this profile at the specified endpoint with kb remote login.",
  unauthorized: "The KB credential is expired or revoked. Sign in again.",
  forbidden: "Check project access and the agent capabilities required for clip ingestion.",
  project_required: "Provide --project, or use a credential with exactly one authorized project and status:read.",
  sync_running: "Another ingestion run holds this profile and project lock.",
};

export async function runClipIngest(options: Options, credentials: CredentialStore): Promise<number> {
  const { profile, endpoint, limit, every } = options;
  let retryFailed = options.retryFailed;
  const origin = canonicalOrigin(endpoint);
  const account = profileAccount(profile, endpoint);
  const report = (code: string) => process.stderr.write(JSON.stringify({
    error: { code, action: actions[code] ?? "Check remote KB availability before retrying." },
  }) + "\n");
  if (!account || !origin) {
    report("invalid_input");
    return 1;
  }
  const distiller = createClipDistiller();
  if (!distiller.ok) {
    report(distiller.error.code);
    return 1;
  }
  const stop = new AbortController();
  const abort = () => stop.abort();
  const { signal } = stop;
  process.once("SIGINT", abort);
  process.once("SIGTERM", abort);
  const runOnce = async () => {
    const credential = await credentials.get(account);
    if (!credential.ok || !validBearer(credential.value)) return { ok: false as const, error: { code: "credential_unavailable" } };
    const token = credential.value;
    let project = options.project;
    if (project === undefined) {
      const status = await new HTTPMemoryGateway(origin, token, fetch, { signal }).status();
      if (!status.ok) return status.error.code === "forbidden" ? { ok: false as const, error: { code: "project_required" } } : status;
      project = onlyProject(status.value.authorized_project_ids) ?? undefined;
    }
    if (!project) return { ok: false as const, error: { code: "project_required" } };
    const lockId = createHash("sha256").update(JSON.stringify([account, project])).digest("hex");
    const lock = new FileSyncFolder(join(homedir(), ".kb", "clip-ingest", lockId));
    const service = new ClipIngestService(new HTTPClipGateway(origin, token), distiller.value);
    const outcome = await lock.exclusive(async () => {
      if (retryFailed) {
        const reset = await service.resetFailed(project, limit, signal);
        if (!reset.ok) return reset;
        retryFailed = false;
      }
      return service.run({ project, limit }, signal);
    });
    return outcome.ok ? outcome.value : { ok: false as const, error: { code: outcome.error.code === "busy" ? "sync_running" : "unavailable" } };
  };
  try {
    do {
      const result = await runOnce();
      if (signal.aborted) return 130;
      if (result.ok) {
        process.stdout.write(JSON.stringify({ at: new Date().toISOString(), ...result.value }) + "\n");
        if (every === undefined) return result.value.failed ? 2 : 0;
      } else {
        report(result.error.code);
        if (every === undefined || !transient.has(result.error.code)) return 1;
      }
      await abortableSleep(every * 60_000, signal);
    } while (!signal.aborted);
    return 130;
  } finally {
    process.off("SIGINT", abort);
    process.off("SIGTERM", abort);
  }
}
