import { chmod, link, lstat, mkdtemp, open, readFile, rm } from "node:fs/promises";
import { dirname, isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const hostCredential = "/data/kb/bootstrap/credential";
const identifier = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$/;
const probeCredential = ["/bin/sh", "-s"];
const probeScript = new TextEncoder().encode(
  `if [ -f '${hostCredential}' ] && [ ! -L '${hostCredential}' ]; then printf present;
elif [ ! -e '${hostCredential}' ] && [ ! -L '${hostCredential}' ]; then printf absent;
else exit 2; fi\n`,
);

interface Common {
  installationID: string;
  apiOrigin: string;
  ownerID: string;
  ownerPublicKey: string;
  project: string;
  policyFile: string;
  credentialFile: string;
}

type InstallConfig = Common & (
  | { target: "compose"; context: string; composeFile: string; composeProject: string }
  | { target: "railway"; railwayProject: string; environment: string; graphService: string; graphInstance: string; sshIdentity?: string }
);

class InstallError extends Error {}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function loadConfig(input: unknown): InstallConfig {
  if (!isRecord(input)) throw new Error("Expected a deployment configuration object");
  const required = (key: string, valid: (value: string) => boolean): string => {
    const value = input[key];
    if (typeof value !== "string" || !valid(value)) throw new Error(`Invalid or missing ${key}`);
    return value;
  };
  const id = (key: string) => required(key, (value) => identifier.test(value));
  const path = (key: string) => required(key, isAbsolute);
  if (input.target !== "compose" && input.target !== "railway") throw new Error("Choose compose or railway");
  const origin = new URL(required("apiOrigin", (value) => value.length > 0));
  const loopback = input.target === "compose" && origin.protocol === "http:"
    && ["127.0.0.1", "[::1]"].includes(origin.hostname);
  if ((origin.protocol !== "https:" && !loopback) || origin.username || origin.password
      || origin.pathname !== "/" || origin.search || origin.hash) {
    throw new Error("Use an HTTPS API origin or a loopback Compose origin without credentials or a path");
  }
  const common: Common = {
    installationID: id("installationID"),
    apiOrigin: origin.origin,
    ownerID: id("ownerID"),
    ownerPublicKey: required("ownerPublicKey", (value) => /^[a-fA-F0-9]{64}$/.test(value)),
    project: id("project"),
    policyFile: path("policyFile"),
    credentialFile: path("credentialFile"),
  };
  if (input.target === "compose") {
    return { ...common, target: "compose", context: id("context"), composeFile: path("composeFile"), composeProject: id("composeProject") };
  }
  return {
    ...common, target: "railway", railwayProject: id("railwayProject"),
    environment: id("environment"), graphService: id("graphService"), graphInstance: id("graphInstance"),
    ...(input.sshIdentity === undefined ? {} : { sshIdentity: path("sshIdentity") }),
  };
}

export function installCommands(config: InstallConfig) {
  const bootstrap = [
    "/usr/local/bin/kb-runtime-entrypoint", "/usr/local/bin/kb-bootstrap", "--apply",
    "--installation-id", config.installationID, "--owner-id", config.ownerID,
    "--owner-public-key", config.ownerPublicKey, "--kb-project", config.project,
  ];
  if (config.target === "compose") {
    const compose = ["docker", "--context", config.context, "compose", "-f", config.composeFile, "-p", config.composeProject];
    return {
      start: [...compose, "up", "-d"],
      bootstrap: [...compose, "exec", "-T", "graph", ...bootstrap],
      copy: [...compose, "cp", `graph:${hostCredential}`],
      probe: [...compose, "exec", "-T", "graph", ...probeCredential],
      cleanup: [...compose, "exec", "-T", "graph", "rm", "-f", hostCredential],
    };
  }
  const identity = config.sshIdentity ? ["-i", config.sshIdentity] : [];
  const ssh = [
    "railway", "ssh", "-p", config.railwayProject, "-e", config.environment, "-s", config.graphService,
    "-d", config.graphInstance, ...identity, "--",
  ];
  return {
    bootstrap: [
      ...ssh, "/usr/bin/setpriv", "--reuid=7474", "--regid=7474", "--clear-groups", ...bootstrap,
    ],
    copy: ["scp", "-B", "-p", ...identity, `${config.graphInstance}@ssh.railway.com:${hostCredential}`],
    probe: [...ssh, ...probeCredential],
    cleanup: [...ssh, "/bin/rm", "-f", hostCredential],
  };
}

export function statusAllowsProject(status: unknown, project: string): boolean {
  if (!isRecord(status)) return false;
  const { authorized_project_ids: projects, authorized_capabilities: capabilities } = status;
  return status.schema_version === "3" && status.connection_state === "available"
    && Array.isArray(projects) && projects.length === 1 && projects[0] === project
    && Array.isArray(capabilities) && capabilities.includes("status:read");
}

async function run(command: string[], stage: string, stdin?: Uint8Array, capture = false): Promise<string> {
  const result = Bun.spawn(command, {
    stdin: stdin ?? "ignore", stdout: capture ? "pipe" : "ignore",
    stderr: stage === "Graph bootstrap" ? "pipe" : "ignore",
    timeout: 16 * 60 * 1000,
  });
  const [output, stderr, code] = await Promise.all([
    result.stdout ? new Response(result.stdout).text() : "",
    result.stderr ? new Response(result.stderr).text() : "",
    result.exited,
  ]);
  if (code !== 0) {
    const safeHint = bootstrapHint(stderr);
    throw new InstallError(safeHint ? `${stage}: ${safeHint}` : `${stage} failed or its outcome is unknown`);
  }
  return output.trim();
}

function bootstrapHint(stderr: string): string {
  const known = new Set([
    "installation identity or identifiers do not match the graph host",
    "invalid owner public key",
    "invalid bootstrap credential path",
    "bootstrap requires a valid initial policy for the configured project",
    "setup outcome unknown; inspect the owner and protected credential before retrying",
    "persisted owner differs from the configured bootstrap owner",
    "a journal already exists; bootstrap requires independent empty storage",
    "journal initialization reported existing storage; inspect the journal before retrying",
    "journal outcome unconfirmed; inspect the independent journal before retrying",
    "could not confirm that the initial journal is absent",
    "policy outcome unconfirmed or different; inspect the project policy before retrying",
  ]);
  for (const operation of ["setup", "owner-status", "journal-init", "policy-update"]) {
    known.add(`${operation}: timed out waiting for available graph host`);
    known.add(`${operation} failed or its outcome is unknown; bootstrap state was preserved`);
  }
  return stderr.split("\n").map((line) => line.trim()).find((line) => known.has(line)) ?? "";
}

export function composeGraphVolume(detail: unknown, project: string): string {
  if (!isRecord(detail) || !isRecord(detail.services) || !isRecord(detail.services.graph)
      || !Array.isArray(detail.services.graph.volumes) || !isRecord(detail.volumes)) {
    throw new InstallError("Compose configuration must define a project-owned graph volume");
  }
  const mounts: unknown[] = detail.services.graph.volumes;
  const volume = mounts.find((mount) => isRecord(mount) && mount.target === "/data");
  const source = isRecord(volume) && volume.type === "volume" && typeof volume.source === "string" ? volume.source : "";
  const entry = detail.volumes[source];
  if (!source || !isRecord(entry) || entry.external === true || entry.name !== `${project}_${source}`) {
    throw new InstallError("Compose configuration must use a project-owned graph volume");
  }
  return entry.name;
}

async function checkComposeTarget(config: Extract<InstallConfig, { target: "compose" }>): Promise<void> {
  const docker = ["docker", "--context", config.context];
  const compose = [...docker, "compose", "-f", config.composeFile, "-p", config.composeProject];
  const manifest = await run([...compose, "config", "--format", "json", "--no-env-resolution"], "Compose configuration check", undefined, true);
  const detail: unknown = JSON.parse(manifest);
  const volume = composeGraphVolume(detail, config.composeProject);
  if (!isRecord(detail) || !isRecord(detail.services) || !isRecord(detail.services.graph)
      || !isRecord(detail.services.graph.environment)
      || detail.services.graph.environment.KB_INSTALLATION_ID !== config.installationID) {
    throw new InstallError("Compose configuration does not declare the requested graph installation ID");
  }
  const labels = ["--filter", `label=com.docker.compose.project=${config.composeProject}`];
  const volumes = await run([...docker, "volume", "ls", "--format", "{{.Name}}"], "Compose volume check", undefined, true);
  const containers = await run([...docker, "ps", "-a", ...labels, "--format", "{{.ID}} {{.Label \"com.docker.compose.service\"}}"], "Compose container check", undefined, true);
  if (!containers && !volumes.split("\n").includes(volume)) return;
  const graphs = containers.split("\n").filter((row) => /^[a-f0-9]+ graph$/.test(row));
  if (graphs.length !== 1) throw new InstallError("Cannot verify the owner of the existing Compose resources");
  const graph = graphs[0]?.split(" ")[0] ?? "";
  const identity = '{{range .Config.Env}}{{if eq (index (split . "=") 0) "KB_INSTALLATION_ID"}}{{println .}}{{end}}{{end}}';
  const actual = await run([...docker, "inspect", "--format", identity, graph], "Existing Compose installation check", undefined, true);
  if (actual !== `KB_INSTALLATION_ID=${config.installationID}`) {
    throw new InstallError("Existing Compose installation ID differs from the requested installation");
  }
  const mount = '{{range .Mounts}}{{if eq .Destination "/data"}}{{println .Name}}{{end}}{{end}}';
  if (await run([...docker, "inspect", "--format", mount, graph], "Existing graph volume check", undefined, true) !== volume) {
    throw new InstallError("Existing Compose graph is attached to a different data volume");
  }
}

async function verifyCredential(path: string, config: InstallConfig): Promise<void> {
  const info = await lstat(path);
  if (!info.isFile() || (info.mode & 0o777) !== 0o600 || info.size !== 65 || info.uid !== process.getuid?.()) {
    throw new Error("Credential file must be an owner-only regular file");
  }
  const token = await readFile(path, "utf8");
  if (!/^[a-f0-9]{64}\n$/.test(token)) throw new Error("Bootstrap credential format is invalid");
  for (let attempt = 0; attempt < 45; attempt += 1) {
    const response = await fetch(new URL("/v1/status", config.apiOrigin), {
      headers: { Authorization: `Bearer ${token.trimEnd()}` },
      redirect: "error", signal: AbortSignal.timeout(5000),
    }).catch(() => undefined);
    if (response?.ok && statusAllowsProject(await response.json(), config.project)) return;
    if (response && ![200, 429, 503].includes(response.status)) break;
    await delay(2000);
  }
  throw new InstallError("Authenticated readiness did not confirm the configured project");
}

async function deliver(config: InstallConfig, copy: string[], hostCopy: string): Promise<void> {
  const exists = await Bun.file(config.credentialFile).exists();
  if (hostCopy === "absent" && exists) {
    await verifyCredential(config.credentialFile, config);
    return;
  }
  if (hostCopy !== "present") throw new InstallError("The expected graph credential could not be found");
  const parent = dirname(config.credentialFile);
  const info = await lstat(parent);
  if (!info.isDirectory() || (info.mode & 0o077) !== 0 || info.uid !== process.getuid?.()) {
    throw new Error("Credential destination directory must be private and owned by the operator");
  }
  const temporary = await mkdtemp(join(parent, ".kb-bootstrap-"));
  const path = join(temporary, "credential");
  try {
    await run([...copy, path], "Protected credential transfer");
    await chmod(path, 0o600);
    await verifyCredential(path, config);
    if (exists) {
      await verifyCredential(config.credentialFile, config);
      if (await readFile(path, "utf8") !== await readFile(config.credentialFile, "utf8")) {
        throw new InstallError("Local and graph credentials differ; both copies were preserved");
      }
    } else {
      await link(path, config.credentialFile);
    }
    for (const durable of [config.credentialFile, parent]) {
      const file = await open(durable, "r");
      try { await file.sync(); } finally { await file.close(); }
    }
  } finally {
    await rm(temporary, { recursive: true, force: true });
  }
}

async function main(args: string[]): Promise<void> {
  const [action, targetOption, target, configOption, path, ...rest] = args;
  if ((action !== "plan" && action !== "apply") || targetOption !== "--target" || configOption !== "--config"
      || !path || rest.length !== 0) {
    throw new Error("Usage: bun run deploy/install.ts plan|apply --target compose|railway --config FILE");
  }
  const config = loadConfig(await Bun.file(path).json());
  if (config.target !== target) throw new Error("The selected target does not match the configuration");
  if (config.target === "compose") await checkComposeTarget(config);
  const commands = installCommands(config);
  if (action === "plan") {
    const destination = config.target === "compose"
      ? { context: config.context, project: config.composeProject }
      : { project: config.railwayProject, environment: config.environment, graph: config.graphService, instance: config.graphInstance };
    console.log(JSON.stringify({ target, destination, installation: config.installationID, project: config.project, api: config.apiOrigin }, null, 2));
    return;
  }
  const policy = Bun.file(config.policyFile);
  if (policy.size > 64 * 1024 || !await policy.exists()) throw new Error("Provide an initial policy file up to 64 KiB");
  if (commands.start) await run(commands.start, "Compose startup");
  await run(commands.bootstrap, "Graph bootstrap", new Uint8Array(await policy.arrayBuffer()));
  await deliver(config, commands.copy, await run(commands.probe, "Graph credential check", probeScript, true));
  await run(commands.cleanup, "Cleanup of the verified host credential");
  console.log(`KB is ready at ${config.apiOrigin} for project ${config.project}`);
}

if (import.meta.main) {
  await main(process.argv.slice(2)).catch((error: unknown) => {
    // An error thrown by a remote tool or malformed JSON can contain secrets.
    console.error(error instanceof InstallError ? error.message : "Installation failed. Check the selected target and protected inputs.");
    process.exitCode = 1;
  });
}
