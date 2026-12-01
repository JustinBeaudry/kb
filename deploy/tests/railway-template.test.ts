import { expect, test } from "bun:test";
import { templateTopology } from "../railway/provision";

const digest = "a".repeat(64);
const images = {
  api: `ghcr.io/owner/api@sha256:${digest}`,
  worker: `ghcr.io/owner/worker@sha256:${digest}`,
  graph: `ghcr.io/owner/graph@sha256:${digest}`,
};

test("the Marketplace topology has three separate storage roles and exposes only the API", () => {
  const topology = templateTopology(images);
  expect(topology.buckets).toEqual(["evidence", "journal", "backups"]);
  expect(topology.services.filter((service) => service.publicPort)).toEqual([
    expect.objectContaining({ name: "api", publicPort: 8080 }),
  ]);
  const graph = topology.services.find((service) => service.name === "graph");
  expect(graph).toMatchObject({ volumeMount: "/data", image: images.graph });
  expect(graph?.variables.KB_INSTALLATION_ID).toBe("${{RAILWAY_PROJECT_ID}}");
  expect(JSON.stringify(topology)).not.toContain("beaudry.dev");
});

test("an app receives only its storage and signing roles", () => {
  const topology = templateTopology(images);
  for (const service of topology.services) {
    expect(service.variables.KB_S3_ACCESS_KEY_CONTENTS).toBe("${{evidence.ACCESS_KEY_ID}}");
    expect(service.variables.KB_JOURNAL_ACCESS_KEY_CONTENTS).toBe("${{journal.ACCESS_KEY_ID}}");
    expect("KB_BACKUP_ACCESS_KEY_CONTENTS" in service.variables).toBe(service.name === "graph");
    expect("KB_RETRIEVAL_HMAC_KEY_CONTENTS" in service.variables).toBe(service.name !== "worker");
    expect(Object.keys(service.variables).some((key) => /reviewer/i.test(key))).toBe(false);
  }
});

test("the Marketplace topology refuses moving image tags", () => {
  expect(() => templateTopology({ ...images, graph: "ghcr.io/owner/graph:latest" })).toThrow("digest");
});
