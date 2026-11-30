import { describe, expect, test } from "bun:test";
import { execFileSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { tmpdir } from "node:os";
import { createClipDistiller, type ClipDistillUsage } from "../src/gateways/claude.gateway";

test("refuses a provider configuration that can override the isolation flags", () => {
  expect(createClipDistiller({
    KB_INGEST_COMMAND: "/bin/sh",
    KB_INGEST_ARGS: '["--tools","Bash"]',
    CLAUDE_CODE_OAUTH_TOKEN: "test-only",
  })).toEqual({ ok: false, error: { code: "invalid_config" } });
});

const fixture = String.raw`
#include <errno.h>
#include <spawn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

extern char **environ;

void result(const char *kind, const char *text) {
  printf("{\"type\":\"result\",\"is_error\":false,\"result\":\"{\\\"claims\\\":[{\\\"kind\\\":\\\"%s\\\",\\\"text\\\":\\\"%s\\\"}]}\",\"total_cost_usd\":0.01,\"usage\":{\"input_tokens\":23,\"output_tokens\":12,\"cache_creation_input_tokens\":3,\"cache_read_input_tokens\":5}}\n", kind, text);
}

int main(int argc, char **argv) {
  if (argc == 2 && strcmp(argv[1], "--version") == 0) {
    puts("2.1.332 (Claude Code)");
    return 0;
  }
  char buf[524288];
  size_t len = fread(buf, 1, sizeof(buf)-1, stdin);
  buf[len] = 0;

  char *child[] = { "/bin/sh", "-c", "exit 0", NULL };
  pid_t pid;
  if (getenv("KB_BEARER") || getenv("ANTHROPIC_API_KEY") || !getenv("CLAUDE_CODE_OAUTH_TOKEN") || !getenv("CLAUDE_CODE_TMPDIR") ||
      posix_spawn(&pid, "/bin/sh", NULL, NULL, child, environ) == 0 ||
      access(argv[0], R_OK) != 0 || access("/private/etc/passwd", R_OK) == 0) {
    return 5;
  }
  int found_tools = 0, found_mcp = 0, found_safe = 0, found_no_persistence = 0;
  const char *model = "";
  for (int i = 1; i < argc; i++) {
    if (i + 1 < argc && strcmp(argv[i], "--tools") == 0 && strcmp(argv[i+1], "") == 0) found_tools = 1;
    if (strcmp(argv[i], "--strict-mcp-config") == 0) found_mcp = 1;
    if (strcmp(argv[i], "--safe-mode") == 0) found_safe = 1;
    if (strcmp(argv[i], "--no-session-persistence") == 0) found_no_persistence = 1;
    if (i + 1 < argc && strcmp(argv[i], "--model") == 0) model = argv[i+1];
  }
  if (!found_tools || !found_mcp || !found_safe || !found_no_persistence) return 6;
  if (strcmp(model, "timeout-fixture") == 0) {
    sleep(12);
    return 7;
  }
  if (strcmp(model, "bad-fixture") == 0) {
    puts("{\"type\":\"result\",\"is_error\":false,\"result\":\"{\\\"claims\\\":[{\\\"kind\\\":\\\"fact\\\",\\\"text\\\":\\\"Nope\\\",\\\"scope\\\":\\\"other\\\"}]}\"}");
    return 0;
  }
  if (strcmp(model, "invalid-utf8-fixture") == 0) {
    result("fact", "invalid \xff text");
    return 0;
  }
  if (strcmp(model, "budget-fixture") == 0) {
    puts("{\"type\":\"result\",\"is_error\":false,\"result\":\"{\\\"claims\\\":[]}\",\"usage\":{}}");
    return 0;
  }
  if (strcmp(model, "auth-fixture") == 0) {
    fputs("Not logged in. Run /login.", stderr);
    return 1;
  }
  if (!strstr(buf, "a note") || !strstr(buf, "other context")) return 8;
  if (strstr(buf, "\"mode\":\"reduce\"") &&
      (!strstr(buf, "first-pass") || !strstr(buf, "second-pass") || !strstr(buf, "third-pass"))) return 9;
  if (strstr(buf, "\"mode\":\"map\"")) {
    if (strstr(buf, "first section")) result("fact", "first-pass");
    else if (strstr(buf, "second section")) result("fact", "second-pass");
    else if (strstr(buf, "third section")) result("fact", "third-pass");
    else return 10;
    return 0;
  }
  result("fact", "retry uses backoff");
  return 0;
}
`;

describe.skipIf(process.platform !== "darwin" || !Bun.which("cc"))("isolated Claude adapter", () => {
  async function run(
    model: string,
    markdown: string,
    options: { signal?: AbortSignal; timeout?: string; logUsage?: (usage: ClipDistillUsage) => void } = {},
  ) {
    const dir = mkdtempSync(join(tmpdir(), "kb-clip-fixture-"));
    try {
      const source = join(dir, "fixture.c");
      const command = join(dir, "claude");
      writeFileSync(source, fixture);
      execFileSync("cc", [source, "-o", command]);
      const configured = createClipDistiller({
        KB_INGEST_COMMAND: command,
        KB_INGEST_ARGS: JSON.stringify(["--model", model]),
        KB_INGEST_TIMEOUT_MS: options.timeout,
        CLAUDE_CODE_OAUTH_TOKEN: "test-only",
        KB_BEARER: "must-not-be-forwarded",
        ANTHROPIC_API_KEY: "must-not-be-forwarded",
      }, options.logUsage ?? (() => undefined));
      expect(configured.ok).toBe(true);
      if (!configured.ok) throw new Error("could not configure fixture");
      return await configured.value.distill({ markdown, note: "a note", context: "other context" }, options.signal);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }

  test("runs a native CLI under filesystem and executable restrictions with tools disabled", async () => {
    expect(await run("good-fixture", "a clip")).toEqual({
      ok: true, value: [{ kind: "fact", text: "retry uses backoff" }],
    });
  });

  test("records only approved usage fields for a model invocation", async () => {
    const logs: ClipDistillUsage[] = [];
    await run("good-fixture", "a clip", { logUsage: (usage) => logs.push(usage) });
    expect(logs).toEqual([{
      event: "clip_distill_usage",
      provider: "claude_code",
      input_tokens: 23,
      output_tokens: 12,
      cache_creation_input_tokens: 3,
      cache_read_input_tokens: 5,
      provider_estimated_cost_usd: 0.01,
    }]);
  });

  test("maps three bounded chunks and reduces the drafts", async () => {
    const sections = ["first section", "second section", "third section"].map(
      (title) => title.padEnd(59_998, "x") + "\n\n",
    );
    expect(await run("good-fixture", sections.join(""))).toEqual({
      ok: true, value: [{ kind: "fact", text: "retry uses backoff" }],
    });
  });

  test("keeps long paragraphs within the available chunk budget", async () => {
    const markdown = ("x".repeat(45_000) + "\n").repeat(13);
    const usage: ClipDistillUsage[] = [];
    const result = await run("budget-fixture", markdown, { logUsage: (record) => usage.push(record) });
    expect(result).toEqual({ ok: true, value: [] });
    expect(usage.length).toBeGreaterThanOrEqual(Math.ceil(Buffer.byteLength(markdown) / 60_000));
    expect(usage.length).toBeLessThanOrEqual(12);
  });

  test("rejects malformed UTF-8 in provider stdout", async () => {
    expect(await run("invalid-utf8-fixture", "a clip")).toEqual({ ok: false, error: { code: "invalid_output" } });
  });

  test("rejects authority-bearing draft fields", async () => {
    expect(await run("bad-fixture", "a clip")).toEqual({ ok: false, error: { code: "invalid_output" } });
  });

  test("separates a subscription authentication failure from malformed content", async () => {
    expect(await run("auth-fixture", "a clip")).toEqual({ ok: false, error: { code: "provider_auth" } });
  });

  test("terminates a blocked native process at the clip deadline", async () => {
    expect(await run("timeout-fixture", "a clip", { timeout: "500" })).toEqual({
      ok: false, error: { code: "timeout" },
    });
  });
});
