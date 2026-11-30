import { afterEach, describe, expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { runCommand } from "citty";
import { tmpdir } from "./fixtures/tmp";
import type { CaptureError, CredentialStore, Result } from "../src/capture/types";
import { createRemoteCommand } from "../src/commands/remote";
import { createTransferCommand } from "../src/commands/transfer";
import type { RemoteStatus } from "../src/lib/remote-envelope";
import { onlyProject, profileAccount, type FetchInput, type MemoryGateway, type RemoteError, type RemoteResult, type RetrievalInput } from "../src/services/remote.service";
import type { ExportPage, ExportScope, GatewayError, TransferGateway } from "../src/services/transfer.service";

const endpoint = "http://127.0.0.1:9";
const bearer = "a".repeat(64);
const dirs: string[] = [];
afterEach(() => { for (const d of dirs.splice(0)) rmSync(d, { recursive: true, force: true }); });
function temp(): string {
  const d = mkdtempSync(join(tmpdir(), "kb-default-project-"));
  dirs.push(d);
  return d;
}

function credentials(profile: string): CredentialStore {
  return {
    async get(account: string): Promise<Result<string, CaptureError>> {
      return account === profileAccount(profile, endpoint) ? { ok: true, value: bearer } : { ok: false, error: { code: "credential_unavailable" } };
    },
    async set(): Promise<Result<void, CaptureError>> { return { ok: true, value: undefined }; },
  };
}

async function captured(fn: () => Promise<unknown>): Promise<{ stdout: string; stderr: string; exitCode: number }> {
  let stdout = "", stderr = "";
  const originalOut = process.stdout.write, originalErr = process.stderr.write, previousExit = process.exitCode;
  // SAFETY: test-only capture of CLI output streams.
  process.stdout.write = ((c: string) => { stdout += c; return true; }) as typeof process.stdout.write;
  // SAFETY: test-only capture of CLI output streams.
  process.stderr.write = ((c: string) => { stderr += c; return true; }) as typeof process.stderr.write;
  try {
    process.exitCode = 0;
    await fn();
    return { stdout, stderr, exitCode: Number(process.exitCode ?? 0) };
  } finally {
    process.stdout.write = originalOut; process.stderr.write = originalErr; process.exitCode = previousExit ?? 0;
  }
}

/** Records what the CLI asks for; every retrieval answers unavailable, since
 * only the project it was asked with matters here. */
class RecordingGateway implements MemoryGateway {
  statusCalls = 0;
  retrievals: RetrievalInput[] = [];
  fetches: FetchInput[] = [];
  constructor(private readonly status_: RemoteResult<string[]>) {}
  async orient(input: RetrievalInput): Promise<RemoteResult<never>> { this.retrievals.push(input); return { ok: false, error: { code: "unavailable" } }; }
  async search(input: RetrievalInput): Promise<RemoteResult<never>> { this.retrievals.push(input); return { ok: false, error: { code: "unavailable" } }; }
  async fetch(input: FetchInput): Promise<RemoteResult<never>> { this.fetches.push(input); return { ok: false, error: { code: "unavailable" } }; }
  async status(): Promise<RemoteResult<RemoteStatus>> {
    this.statusCalls++;
    if (!this.status_.ok) return this.status_;
    return { ok: true, value: { schema_version: "3", connection_state: "available", authorized_project_ids: this.status_.value, authorized_capabilities: ["status:read", "retrieval:read"], capability_gaps: [] } };
  }
}

const projects = (...ids: string[]): RemoteResult<string[]> => ({ ok: true, value: ids });
const failure = (code: RemoteError["code"]): RemoteResult<string[]> => ({ ok: false, error: { code } });

async function remote(gateway: RecordingGateway, args: string[]) {
  const command = createRemoteCommand({ credentials: credentials("demo"), readCredential: async () => bearer, gateway: () => gateway });
  return captured(() => runCommand(command, { rawArgs: [...args, "--profile", "demo", "--endpoint", endpoint] }));
}

describe("kb remote without --project", () => {
  test("uses the credential's only authorized project", async () => {
    const gateway = new RecordingGateway(projects("demo"));
    await remote(gateway, ["orient"]);
    await remote(gateway, ["search", "--query", "deploy"]);
    await remote(gateway, ["fetch", "--id", "a", "--locator", "l", "--mode", "working", "--task", "t"]);
    expect(gateway.retrievals.map((r) => r.scope.project_id)).toEqual(["demo", "demo"]);
    expect(gateway.fetches.map((f) => [f.project_id, f.task_id])).toEqual([["demo", "t"]]);
    expect(gateway.statusCalls).toBe(3);
  });

  for (const [name, status] of [["several projects", projects("demo", "notes")], ["no project", projects()], ["no status:read", failure("forbidden")]] as const) {
    test(`keeps the usage error with ${name}`, async () => {
      const gateway = new RecordingGateway(status);
      for (const args of [["orient"], ["search"], ["fetch", "--id", "a", "--locator", "l", "--mode", "working", "--task", "t"]]) {
        const { stdout, stderr, exitCode } = await remote(gateway, args);
        expect(exitCode).toBe(1);
        expect(stdout).toBe("");
        const error = JSON.parse(stderr).error;
        expect(error.code).toBe("invalid_input");
        expect(error.detail).toMatch(/--project is required/);
      }
      expect(gateway.retrievals).toEqual([]);
      expect(gateway.fetches).toEqual([]);
    });
  }

  test("reports a status failure as itself", async () => {
    const gateway = new RecordingGateway(failure("unauthorized"));
    const { stderr } = await remote(gateway, ["orient"]);
    expect(JSON.parse(stderr).error.code).toBe("unauthorized");
    expect(gateway.retrievals).toEqual([]);
  });

  test("a named project is used as given, and publication fetch needs none", async () => {
    const gateway = new RecordingGateway(projects("demo"));
    await remote(gateway, ["search", "--project", "other"]);
    await remote(gateway, ["fetch", "--id", "a", "--locator", "l"]);
    expect(gateway.retrievals.map((r) => r.scope.project_id)).toEqual(["other"]);
    expect(gateway.fetches.map((f) => f.project_id)).toEqual([undefined]);
    expect(gateway.statusCalls).toBe(0);
  });

  test("working fetch still requires --task before anything is read", async () => {
    const gateway = new RecordingGateway(projects("demo"));
    const { stderr } = await remote(gateway, ["fetch", "--id", "a", "--locator", "l", "--mode", "working"]);
    expect(JSON.parse(stderr).error.detail).toMatch(/--task/);
    expect(gateway.statusCalls).toBe(0);
  });
});

/** An export gateway that knows its agent credential's projects. */
class ProjectExports implements TransferGateway {
  scopes: ExportScope[] = [];
  constructor(private readonly projects: Result<string[], GatewayError> | undefined) {
    if (projects === undefined) this.authorizedProjects = undefined;
  }
  async policy(): Promise<never> { throw new Error("unused"); }
  async stageEvidence(): Promise<never> { throw new Error("unused"); }
  async submitCandidate(): Promise<never> { throw new Error("unused"); }
  async exportPage(input: { scope: ExportScope }): Promise<Result<ExportPage, GatewayError>> {
    this.scopes.push(input.scope);
    return { ok: true, value: { claims: [], omitted: 0, completeness: "complete" } };
  }
  authorizedProjects?: () => Promise<Result<string[], GatewayError>> = async () => this.projects!;
}

async function transfer(gateway: ProjectExports, args: string[]) {
  const command = createTransferCommand({ credentials: credentials("agent"), gateway: () => gateway });
  return captured(() => runCommand(command, { rawArgs: [...args, "--out", join(temp(), "out"), "--profile", "agent", "--endpoint", endpoint] }));
}

describe("kb transfer export and vault-sync without --project", () => {
  test("use the credential's only authorized project", async () => {
    for (const action of ["export", "vault-sync"]) {
      const gateway = new ProjectExports({ ok: true, value: ["demo"] });
      const { exitCode, stderr } = await transfer(gateway, [action]);
      expect(stderr).toBe("");
      expect(exitCode).toBe(0);
      expect(gateway.scopes.map((s) => s.project_id)).toEqual(["demo"]);
    }
  });

  const refusals: [string, Result<string[], GatewayError> | undefined, string][] = [
    ["several projects", { ok: true, value: ["demo", "notes"] }, "invalid_input"],
    ["no project", { ok: true, value: [] }, "invalid_input"],
    ["no status:read", { ok: false, error: { code: "forbidden" } }, "invalid_input"],
    ["an unreachable server", { ok: false, error: { code: "unavailable" } }, "unavailable"],
    ["a gateway that cannot say", undefined, "invalid_input"],
  ];
  for (const [name, projects, code] of refusals) {
    test(`refuse with ${name}`, async () => {
      for (const action of ["export", "vault-sync"]) {
        const gateway = new ProjectExports(projects);
        const { exitCode, stderr } = await transfer(gateway, [action]);
        expect(exitCode).toBe(1);
        expect(JSON.parse(stderr).error.code).toBe(code);
        expect(gateway.scopes).toEqual([]);
      }
    });
  }

  test("a named project is used as given", async () => {
    const gateway = new ProjectExports({ ok: true, value: ["demo"] });
    await transfer(gateway, ["export", "--project", "other"]);
    expect(gateway.scopes.map((s) => s.project_id)).toEqual(["other"]);
  });

  test("infer the project with the same bearer the export or sync uses", async () => {
    for (const [action, named] of [["export", false], ["vault-sync", false], ["export", true], ["vault-sync", true]] as const) {
      // Every read of the profile returns a new bearer, as if it were rotated
      // mid-run, so a second read would show up as a second bearer.
      let reads = 0;
      const rotating: CredentialStore = {
        async get(account: string): Promise<Result<string, CaptureError>> {
          if (account !== profileAccount("agent", endpoint)) return { ok: false, error: { code: "credential_unavailable" } };
          reads++;
          return { ok: true, value: String(reads).repeat(64) };
        },
        async set(): Promise<Result<void, CaptureError>> { return { ok: true, value: undefined }; },
      };
      const bearers: string[] = [];
      const gateway = new ProjectExports({ ok: true, value: ["demo"] });
      const command = createTransferCommand({ credentials: rotating, gateway: (_origin, agent) => { bearers.push(agent); return gateway; } });
      const rawArgs = [action, ...(named ? ["--project", "other"] : []), "--out", join(temp(), "out"), "--profile", "agent", "--endpoint", endpoint];
      const { exitCode, stderr } = await captured(() => runCommand(command, { rawArgs }));
      expect(stderr).toBe("");
      expect(exitCode).toBe(0);
      expect(reads).toBe(1);
      expect(new Set(bearers)).toEqual(new Set(["1".repeat(64)]));
      expect(gateway.scopes.map((s) => s.project_id)).toEqual([named ? "other" : "demo"]);
    }
  });
});

test("onlyProject picks a single project and nothing else", () => {
  expect(onlyProject(["demo"])).toBe("demo");
  expect(onlyProject(["demo", "notes"])).toBeNull();
  expect(onlyProject([])).toBeNull();
  expect(onlyProject(undefined)).toBeNull();
  expect(onlyProject([" "])).toBeNull();
});

describe("kb transfer preview with an existing manifest", () => {
  test("refuses with output_exists before reading the vault or the server", async () => {
    const dir = temp();
    const manifest = join(dir, "import.json");
    writeFileSync(manifest, "{}\n");
    const gateway = new ProjectExports({ ok: true, value: ["demo"] });
    const { exitCode, stderr } = await transfer(gateway, ["preview", "--vault", join(dir, "vault"), "--project", "demo", "--task", "import", "--select", "all", "--manifest", manifest]);
    expect(exitCode).toBe(1);
    const error = JSON.parse(stderr).error;
    expect(error.code).toBe("output_exists");
    expect(error.action).toMatch(/--manifest/);
    expect(readFileSync(manifest, "utf8")).toBe("{}\n");
  });

  test("a preview that fails leaves no manifest behind", async () => {
    const dir = temp();
    const manifest = join(dir, "import.json");
    const gateway = new ProjectExports({ ok: true, value: ["demo"] });
    const { exitCode } = await transfer(gateway, ["preview", "--vault", join(dir, "missing-vault"), "--project", "demo", "--task", "import", "--select", "all", "--manifest", manifest]);
    expect(exitCode).toBe(1);
    expect(existsSync(manifest)).toBe(false);
  });
});
