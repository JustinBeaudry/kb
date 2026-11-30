import { createHash } from "node:crypto";
import { expect, test } from "bun:test";
import { ClipIngestService, type ClipGateway, type ClipMetadata } from "../src/services/clip-ingest.service";

const markdown = "---\ntitle: Example\n---\n# Existing markdown\n";
const draft = { text: "A claim", kind: "finding" };
const clip: ClipMetadata = {
  clip_id: "clip-one", project_id: "project", task_id: "task", artifact_id: "artifact",
  revision: "revision", status: "pending", attempts: 0, title: "Example", source_url: "https://example.org/",
  ingestion_note: "Use just the header", bytes: Buffer.byteLength(markdown),
  digest: createHash("sha256").update(markdown).digest("hex"), created_at: "2026-11-30T12:00:00Z",
};
const ok = <T>(value: T) => ({ ok: true as const, value });

function fixtures() {
  const changes: Parameters<ClipGateway["completeClip"]>[1][] = [];
  let current = clip;
  const gateway: ClipGateway = {
    listClips: async () => ok({ clips: [current] }),
    fetchClip: async (_id, _project, metadataOnly) => ok({
      clip: current,
      ...(metadataOnly ? {} : { markdown_b64: Buffer.from(markdown).toString("base64") }),
    }),
    context: async () => ok("A previously filed fact"),
    completeClip: async (_id, input) => {
      changes.push(input);
      current = { ...current, status: "ingested" };
      return ok({ clip: current });
    },
  };
  return { gateway, changes };
}

test("ingests verified source bytes with the existing project context in one completion", async () => {
  const { gateway, changes } = fixtures();
  const inputs: unknown[] = [];
  const service = new ClipIngestService(gateway, { distill: async (input) => {
    inputs.push(input);
    return ok([draft]);
  } });
  const result = await service.run({ project: "project", limit: 10 }, new AbortController().signal);
  expect(result).toEqual(ok({ ingested: 1, failed: 0, skipped: 0 }));
  expect(inputs).toEqual([{ markdown, note: clip.ingestion_note, context: "A previously filed fact" }]);
  expect(changes).toEqual([{ project_id: "project", expected_revision: "revision", outcome: "ingested", drafts: [draft] }]);
});

test("replays the exact request after an ambiguous completion response", async () => {
  const { gateway, changes } = fixtures();
  const complete = gateway.completeClip;
  const requests: Parameters<ClipGateway["completeClip"]>[1][] = [];
  gateway.completeClip = async (...args) => {
    requests.push(args[1]);
    if (requests.length === 1) {
      await complete(...args);
      return { ok: false, error: { code: "unavailable", unknownOutcome: true } };
    }
    return ok({ clip: { ...clip, status: "ingested" } });
  };
  const service = new ClipIngestService(gateway, { distill: async () => ok([draft]) });
  expect(await service.run({ project: "project", limit: 10 }, new AbortController().signal)).toEqual(ok({ ingested: 1, failed: 0, skipped: 0 }));
  expect(changes).toHaveLength(1);
  expect(requests).toEqual([changes[0]!, changes[0]!]);
});

test("counts a competing completion as skipped after an ambiguous response", async () => {
  const { gateway } = fixtures();
  let attempts = 0;
  gateway.completeClip = async () => ++attempts === 1
    ? { ok: false, error: { code: "unavailable", unknownOutcome: true } }
    : { ok: false, error: { code: "conflict" } };
  const service = new ClipIngestService(gateway, { distill: async () => ok([draft]) });
  expect(await service.run({ project: "project", limit: 10 }, new AbortController().signal)).toEqual(ok({ ingested: 0, failed: 0, skipped: 1 }));
  expect(attempts).toBe(2);
});

test("does not replay a definite admission refusal", async () => {
  const { gateway } = fixtures();
  let attempts = 0;
  gateway.completeClip = async () => {
    attempts++;
    return { ok: false, error: { code: "unavailable" } };
  };
  const service = new ClipIngestService(gateway, { distill: async () => ok([draft]) });
  expect(await service.run({ project: "project", limit: 10 }, new AbortController().signal)).toEqual({ ok: false, error: { code: "unavailable" } });
  expect(attempts).toBe(1);
});

test("refuses corrupt bytes, records the source failure and continues to healthy clips", async () => {
  const { gateway, changes } = fixtures();
  const corrupt = { ...clip, clip_id: "corrupt-clip", revision: "corrupt-revision" };
  gateway.listClips = async () => ok({ clips: [corrupt, clip] });
  const fetch = gateway.fetchClip;
  gateway.fetchClip = async (id, project, metadataOnly, signal) => id === corrupt.clip_id
    ? ok({ clip: corrupt, markdown_b64: Buffer.from(markdown.replace("Existing", "Injected")).toString("base64") })
    : fetch(id, project, metadataOnly, signal);
  const complete = gateway.completeClip;
  gateway.completeClip = async (id, input, signal) => {
    if (id !== corrupt.clip_id) return complete(id, input, signal);
    changes.push(input);
    return ok({ clip: { ...corrupt, attempts: 1 } });
  };
  const inputs: string[] = [];
  const service = new ClipIngestService(gateway, { distill: async (input) => {
    inputs.push(input.markdown);
    return ok([draft]);
  } });
  expect(await service.run({ project: "project", limit: 10 }, new AbortController().signal)).toEqual(ok({ ingested: 1, failed: 1, skipped: 0 }));
  expect(inputs).toEqual([markdown]);
  expect(changes[0]).toEqual({ project_id: "project", expected_revision: "corrupt-revision", outcome: "failed", failure_code: "source_unavailable" });
});

test("missing provider login stops the batch without incrementing clip attempts", async () => {
  const { gateway, changes } = fixtures();
  const service = new ClipIngestService(gateway, { distill: async () => ({ ok: false, error: { code: "provider_auth" } }) });
  expect(await service.run({ project: "project", limit: 10 }, new AbortController().signal)).toEqual({ ok: false, error: { code: "provider_auth" } });
  expect(changes).toEqual([]);
});

test("an explicit retry resets a quarantined clip before normal ingestion", async () => {
  const { gateway, changes } = fixtures();
  const quarantined: ClipMetadata = { ...clip, revision: "quarantined", status: "failed", attempts: 3 };
  gateway.listClips = async (_project, status) => ok({ clips: [status === "failed" ? quarantined : clip] });
  const complete = gateway.completeClip;
  gateway.completeClip = async (id, input, signal) => {
    if (input.outcome !== "retry") return complete(id, input, signal);
    changes.push(input);
    return ok({ clip });
  };
  const service = new ClipIngestService(gateway, { distill: async () => ok([]) });
  const { signal } = new AbortController();
  expect(await service.resetFailed("project", 10, signal)).toEqual(ok(undefined));
  const result = await service.run({ project: "project", limit: 10 }, signal);
  expect(result).toEqual(ok({ ingested: 1, failed: 0, skipped: 0 }));
  expect(changes).toEqual([
    { project_id: "project", expected_revision: "quarantined", outcome: "retry" },
    { project_id: "project", expected_revision: "revision", outcome: "ingested", drafts: [] },
  ]);
});

test("a partial reset resumes on the remaining quarantined clip", async () => {
  const { gateway } = fixtures();
  const first: ClipMetadata = { ...clip, clip_id: "first", status: "failed" };
  const remaining = { ...first, clip_id: "remaining" };
  const failed = new Set([first, remaining]);
  const attempts: string[] = [];
  gateway.listClips = async () => ok({ clips: [...failed] });
  gateway.completeClip = async (id) => {
    attempts.push(id);
    if (id === remaining.clip_id && attempts.length === 2) {
      return { ok: false, error: { code: "unavailable" } };
    }
    for (const entry of failed) {
      if (entry.clip_id === id) failed.delete(entry);
    }
    return ok({ clip });
  };
  const service = new ClipIngestService(gateway, { distill: async () => ok([]) });
  const { signal } = new AbortController();
  expect(await service.resetFailed("project", 10, signal)).toEqual({ ok: false, error: { code: "unavailable" } });
  expect(await service.resetFailed("project", 10, signal)).toEqual(ok(undefined));
  expect(attempts).toEqual(["first", "remaining", "remaining"]);
});
