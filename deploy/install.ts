import { chmod, link, lstat, mkdtemp, readFile, rm } from "node:fs/promises";
import { dirname, isAbsolute, join } from "node:path";
import { setTimeout as delay } from "node:timers/promises";

const hostCredential = "/data/kb/bootstrap/credential";
const identifier = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,95}$/;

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

async function run(command: string[], stage: string, stdin?: Uint8Array): Promise<void> {
  const result = Bun.spawn(command, {
    stdin: stdin ?? "ignore", stdout: "ignore", stderr: "ignore",
    timeout: 16 * 60 * 1000,
  });
  if (await result.exited !== 0) throw new InstallError(`${stage} failed or its outcome is unknown`);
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

async function deliver(config: InstallConfig, copy: string[]): Promise<void> {
  if (await Bun.file(config.credentialFile).exists()) {
    await verifyCredential(config.credentialFile, config);
    return;
  }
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
    await link(path, config.credentialFile);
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
  await deliver(config, commands.copy);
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
