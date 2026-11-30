import { expect, test } from "bun:test";
import { HTTPClipGateway } from "../src/gateways/clip.gateway";

const clip = {
  clip_id: "clip/a", project_id: "p", task_id: "task", artifact_id: "artifact",
  revision: "revision", status: "pending", attempts: 0, title: "Page", source_url: "https://example.org/",
  bytes: 3, digest: "a".repeat(64), created_at: "2026-11-30T12:00:00Z",
};

test("retryable admission refusal uses the exact same encoded completion request", async () => {
  const seen: { url: string; body: BodyInit | null | undefined }[] = [];
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async (input: string | URL | Request, init?: RequestInit) => {
      seen.push({ url: String(input), body: init?.body });
      if (seen.length === 1) return Response.json({ code: "unavailable" }, { status: 503, headers: { "Retry-After": "1" } });
      return Response.json({ clip: { ...clip, status: "ingested" }, candidates: [] });
    }, { preconnect: fetch.preconnect },
  ), async () => {});
  const request = { project_id: "p", expected_revision: "revision", outcome: "ingested", drafts: [] } as const;
  const result = await gateway.completeClip(clip.clip_id, { ...request, drafts: [] }, new AbortController().signal);
  expect(result.ok).toBe(true);
  expect(seen).toEqual(Array.from({ length: 2 }, () => ({
    url: "https://kb.example.org/v1/clips/clip%2Fa:complete", body: JSON.stringify(request),
  })));
});

test("clip listing rejects records scoped to a different project", async () => {
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async () => Response.json({ clips: [{ ...clip, project_id: "different" }] }), { preconnect: fetch.preconnect },
  ));
  expect(await gateway.listClips("p", "pending", 10, new AbortController().signal)).toEqual({ ok: false, error: { code: "unavailable" } });
});

test("retries admission refusals while gathering project context", async () => {
  const requests: string[] = [];
  const waits: number[] = [];
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async (input: string | URL | Request) => {
      requests.push(String(input));
      if (requests.length === 1) return Response.json({ code: "unavailable" }, { status: 429, headers: { "Retry-After": "2" } });
      return Response.json({ schema_version: "3", chunks: [], truncated: false, visited: 0, no_results: true });
    }, { preconnect: fetch.preconnect },
  ), async (ms) => { waits.push(ms); });
  expect(await gateway.context({ ...clip, status: "pending" }, new AbortController().signal)).toEqual({ ok: true, value: "[]" });
  expect(requests).toEqual([
    "https://kb.example.org/v1/retrieval:orient",
    "https://kb.example.org/v1/retrieval:orient",
    "https://kb.example.org/v1/retrieval:search",
  ]);
  expect(waits).toEqual([2000]);
});

test.each(["60", "Wed, 21 Oct 2099 07:28:00 GMT"])("does not resend a completion with an unsupported Retry-After delay (%s)", async (retryAfter) => {
  const requests: string[] = [];
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async (input: string | URL | Request) => {
      requests.push(String(input));
      return Response.json({ code: "unavailable" }, { status: 429, headers: { "Retry-After": retryAfter } });
    }, { preconnect: fetch.preconnect },
  ), async () => {});
  const signal = new AbortController().signal;
  const result = await gateway.completeClip(clip.clip_id, { project_id: "p", expected_revision: "revision", outcome: "ingested", drafts: [] }, signal);
  expect(result).toEqual({ ok: false, error: { code: "unavailable" } });
  expect(requests).toEqual(["https://kb.example.org/v1/clips/clip%2Fa:complete"]);
});

test("does not resend context retrieval before a long Retry-After", async () => {
  const requests: string[] = [];
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async (input: string | URL | Request) => {
      requests.push(String(input));
      return Response.json({ code: "unavailable" }, { status: 429, headers: { "Retry-After": "60" } });
    }, { preconnect: fetch.preconnect },
  ), async () => {});
  expect(await gateway.context({ ...clip, status: "pending" }, new AbortController().signal)).toEqual({ ok: false, error: { code: "unavailable" } });
  expect(requests).toEqual(["https://kb.example.org/v1/retrieval:orient"]);
});

test("marks a lost completion response as an unknown outcome", async () => {
  const gateway = new HTTPClipGateway("https://kb.example.org", "1".repeat(64), Object.assign(
    async () => { throw new Error("connection dropped"); },
    { preconnect: fetch.preconnect },
  ));
  const signal = new AbortController().signal;
  const result = await gateway.completeClip(clip.clip_id, { project_id: "p", expected_revision: "revision", outcome: "ingested", drafts: [] }, signal);
  expect(result).toEqual({ ok: false, error: { code: "unavailable", unknownOutcome: true } });
});
