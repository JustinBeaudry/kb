import { expect, test } from "bun:test";
import { CollectorAuth } from "../integrations/chrome-clipper/src/background/oauth";
import type { AuthState, AuthStorage, PendingLogin } from "../integrations/chrome-clipper/src/background/storage";

const origin = "https://kb.example.com";
const redirect = "https://abcdefghijklmnopabcdefghijklmnop.chromiumapp.org/oauth2";
const access = "a".repeat(64);
const refresh = "b".repeat(64);
const nextAccess = "c".repeat(64);
const nextRefresh = "d".repeat(64);
const now = 1000;

function fixture() {
  let state: AuthState = { phase: "disconnected", generation: "start" };
  let pending: PendingLogin | undefined;
  let launches = 0;
  let refreshes = 0;
  let registrations = 0;
  let currentTime = now;
  let registration: Awaited<ReturnType<AuthStorage["client"]>>;
  const storage: AuthStorage = {
    state: async () => state,
    setState: async (value) => { state = value; },
    pending: async () => pending,
    setPending: async (value) => { pending = value; },
    client: async () => registration,
    setClient: async (_origin, _redirect, value) => { registration = value; },
  };
  const harness = {
    capabilities: ["policy:read", "status:read", "artifacts:write"],
    projects: ["demo"],
    nextState: undefined as string | undefined,
    guard: true,
    async network(input: Parameters<typeof fetch>[0], init?: RequestInit): Promise<Response> {
      const url = new URL(String(input));
      if (url.pathname === "/oauth/register") {
        registrations += 1;
        return Response.json({ client_id: "client-" + registrations });
      }
      if (url.pathname === "/oauth/token") {
        const form = new URLSearchParams(String(init?.body));
        if (form.get("grant_type") === "refresh_token") {
          refreshes += 1;
          return Response.json({ access_token: nextAccess, refresh_token: nextRefresh, expires_in: 3600 });
        }
        expect(form.get("code_verifier")).toEqual(pending?.verifier ?? null);
        expect(form.get("resource")).toBe(origin + "/v1");
        return Response.json({ access_token: access, refresh_token: refresh, expires_in: 60 });
      }
      return Response.json({ authorized_capabilities: harness.capabilities, authorized_project_ids: harness.projects });
    },
  };
  const auth = new CollectorAuth({
    storage,
    fetch: Object.assign((...args: Parameters<typeof fetch>) => harness.network(...args), { preconnect: fetch.preconnect }),
    permission: async () => harness.guard,
    redirect: () => redirect,
    launch: async (value) => {
      launches += 1;
      const url = new URL(value);
      expect(url.searchParams.get("code_challenge_method")).toBe("S256");
      expect(url.searchParams.get("state")).toBe(pending?.state ?? null);
      expect(url.searchParams.get("scope")).toBe("policy:read status:read artifacts:write");
      return redirect + "?code=fixture-code&state=" + (harness.nextState ?? url.searchParams.get("state"));
    },
    now: () => currentTime,
  });
  return {
    auth, storage, harness, launches: () => launches, refreshes: () => refreshes,
    registrations: () => registrations, advance: (ms: number) => { currentTime += ms; },
  };
}

test("persists PKCE state before OAuth launch and provides a credential-free view", async () => {
  const { auth, storage, launches } = fixture();
  await expect(auth.connect(origin)).resolves.toMatchObject({ phase: "connected", origin, projects: ["demo"] });
  expect(launches()).toBe(1);
  expect(await storage.pending()).toBeUndefined();
  expect(await auth.view()).not.toHaveProperty("access");
  expect(await auth.view()).not.toHaveProperty("refresh");
});

test("reuses a recent registration and refreshes an expired registration", async () => {
  const { auth, registrations, advance } = fixture();
  await auth.connect(origin);
  await auth.disconnect();
  await auth.connect(origin);
  expect(registrations()).toBe(1);
  advance(25 * 60 * 60 * 1000);
  await auth.disconnect();
  await auth.connect(origin);
  expect(registrations()).toBe(2);
});

test("rejects callback state mismatch and leaves no live grant", async () => {
  const { auth, harness, storage } = fixture();
  harness.nextState = "mismatch";
  await expect(auth.connect(origin)).rejects.toMatchObject({ code: "reauth_required" });
  expect(await storage.pending()).toBeUndefined();
  expect(await auth.view()).toMatchObject({ phase: "reauth_required" });
});

test("five concurrent token reads rotate the refresh token once", async () => {
  const { auth, refreshes } = fixture();
  await auth.connect(origin);
  const tokens = await Promise.all(Array.from({ length: 5 }, () => auth.credential()));
  expect(tokens.map((token) => token.access)).toEqual(Array(5).fill(nextAccess));
  expect(refreshes()).toBe(1);
});

test("a late failure from a rotated access token keeps the current credential", async () => {
  const { auth, storage } = fixture();
  await auth.connect(origin);
  const current = await auth.credential();
  await auth.invalidate({ ...current, access });
  expect(await storage.state()).toMatchObject({ phase: "connected", access: nextAccess });
});

test("refuses excessive enrollment privileges and invalid or unapproved origins", async () => {
  const { auth, harness, launches } = fixture();
  harness.capabilities.push("candidate:write");
  await expect(auth.connect(origin)).rejects.toMatchObject({ code: "missing_capability" });
  await expect(auth.connect("http://example.com")).rejects.toMatchObject({ code: "invalid_origin" });
  await expect(auth.connect(origin, access)).rejects.toMatchObject({ code: "invalid_bearer" });
  harness.guard = false;
  await expect(auth.connect(origin)).rejects.toMatchObject({ code: "permission_required" });
  expect(launches()).toBe(1);
});

import { ClipperStaging } from "../integrations/chrome-clipper/src/background/stage";
import type { ClipDraft } from "../integrations/chrome-clipper/src/shared/draft";

const submitted: ClipDraft = {
  origin, tabId: 1, url: "https://news.example/page", title: "A page", projectId: "demo",
  note: "One note", mode: "full", markdown: { full: "A 🦊" }, revision: 1,
};

test("stages exact persisted UTF-8 bytes and retries one bounded admission refusal", async () => {
  const { auth, harness } = fixture();
  const requested: unknown[] = [];
  const delay: number[] = [];
  let saved = false;
  const original = harness.network;
  harness.network = async (input, init) => {
    const url = new URL(String(input));
    if (url.pathname.startsWith("/v1/policies/")) {
      expect(saved).toBe(true);
      return Response.json({ policy: { revision: "rev", paused: false, spool_limit_bytes: 900 } });
    }
    if (url.pathname === "/v1/clips") {
      requested.push(JSON.parse(String(init?.body)));
      if (requested.length === 1) return Response.json({ code: "unavailable", retry_after_seconds: 1 }, { status: 429 });
      return Response.json({ clip_id: "clip-1", duplicate: true });
    }
    return original(input, init);
  };
  await auth.connect(origin);
  // The auth client is created with a stable fetch callback that dispatches to this fixture.
  const staging = new ClipperStaging(auth, {
    save: async () => { saved = true; return true; },
    completed: async () => {},
  }, async (ms) => { delay.push(ms); });
  expect(await staging.submit(submitted)).toEqual({ clipId: "clip-1", duplicate: true });
  expect(requested).toHaveLength(2);
  expect(requested[1]).toEqual(requested[0]);
  expect(requested[0]).toMatchObject({
    project_id: "demo", policy_revision: "rev", markdown_b64: Buffer.from("A 🦊").toString("base64"), ingestion_note: "One note",
  });
  expect(delay).toEqual([1000]);
});
