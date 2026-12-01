import { describe, expect, test } from "bun:test";
import { composeGraphVolume, installCommands, loadConfig, statusAllowsProject } from "../install";

const common = {
  installationID: "fresh-kb",
  apiOrigin: "https://api.example.test",
  ownerID: "owner",
  ownerPublicKey: "a".repeat(64),
  project: "demo",
  policyFile: "/tmp/kb/policy.json",
  credentialFile: "/tmp/kb/credential",
};

describe("deployment targeting", () => {
  test("Compose selects only the configured Docker context and project", () => {
    const config = loadConfig({
      ...common, target: "compose", context: "local-dev",
      composeFile: "/tmp/kb/compose.yaml", composeProject: "fresh-kb",
    });
    const commands = installCommands(config);
    expect(commands.start).toEqual([
      "docker", "--context", "local-dev", "compose", "-f", "/tmp/kb/compose.yaml",
      "-p", "fresh-kb", "up", "-d",
    ]);
    expect(commands.bootstrap.slice(0, 11)).toEqual([
      "docker", "--context", "local-dev", "compose", "-f", "/tmp/kb/compose.yaml", "-p",
      "fresh-kb", "exec", "-T", "graph",
    ]);
    expect(commands.bootstrap).toContain("fresh-kb");
    expect(commands.cleanup).toEqual([
      "docker", "--context", "local-dev", "compose", "-f", "/tmp/kb/compose.yaml", "-p",
      "fresh-kb", "exec", "-T", "graph", "rm", "-f", "/data/kb/bootstrap/credential",
    ]);
  });

  test("Railway uses the same bootstrap with explicit project and instance IDs", () => {
    const config = loadConfig({
      ...common, target: "railway", railwayProject: "project-id",
      environment: "env-id", graphService: "graph-id", graphInstance: "instance-id",
    });
    const commands = installCommands(config);
    expect(commands.start).toBeUndefined();
    expect(commands.bootstrap.slice(0, 11)).toEqual([
      "railway", "ssh", "-p", "project-id", "-e", "env-id", "-s", "graph-id",
      "-d", "instance-id", "--",
    ]);
    expect(commands.bootstrap).toContain("/usr/local/bin/kb-bootstrap");
    expect(commands.bootstrap).toContain("fresh-kb");
    expect(commands.cleanup).toEqual([
      ...commands.bootstrap.slice(0, 11), "/bin/rm", "-f", "/data/kb/bootstrap/credential",
    ]);
  });

  test("requires encrypted transport except for explicit loopback Compose", () => {
    expect(() => loadConfig({ ...common, target: "railway", apiOrigin: "http://example.test" })).toThrow("HTTPS");
    expect(() => loadConfig({ ...common, target: "railway", apiOrigin: "https://u:p@example.test" })).toThrow("HTTPS");
  });

  test("accepts a usable credential only for its one configured project", () => {
    const status = {
      schema_version: "3", connection_state: "available",
      authorized_project_ids: ["demo"], authorized_capabilities: ["status:read"],
    };
    expect(statusAllowsProject(status, "demo")).toBe(true);
    expect(statusAllowsProject({ ...status, authorized_project_ids: ["demo", "personal"] }, "demo")).toBe(false);
    expect(statusAllowsProject({ ...status, connection_state: "degraded" }, "demo")).toBe(false);
  });

  test("refuses a Compose manifest that points graph storage at another installation", () => {
    const graph = { volumes: [{ type: "volume", source: "graph", target: "/data" }] };
    const config = { services: { graph }, volumes: { graph: { name: "fresh-kb_graph" } } };
    expect(composeGraphVolume(config, "fresh-kb")).toBe("fresh-kb_graph");
    expect(() => composeGraphVolume({ ...config, volumes: { graph: { name: "personal_graph" } } }, "fresh-kb"))
      .toThrow("project-owned graph volume");
    expect(() => composeGraphVolume({ ...config, volumes: { graph: { name: "fresh-kb_graph", external: true } } }, "fresh-kb"))
      .toThrow("project-owned graph volume");
  });
});
