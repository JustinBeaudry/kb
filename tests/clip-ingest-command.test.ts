import { expect, test } from "bun:test";

test("ingest-clips checks the schedule bounds before resolving credentials or provider configuration", async () => {
  const cli = Bun.spawn([process.execPath, "run", "src/cli.ts", "remote", "ingest-clips", "--profile", "p", "--endpoint", "https://example.com", "--every", "4"], {
    stdout: "pipe", stderr: "pipe",
  });
  const [out, err, code] = await Promise.all([new Response(cli.stdout).text(), new Response(cli.stderr).text(), cli.exited]);
  expect(code).toBe(1);
  expect(out).toBe("");
  expect(JSON.parse(err).error).toMatchObject({ code: "invalid_input", detail: expect.stringContaining("--every") });
});

test("ingest-clips accepts the kebab-case flag through Citty's option normalization", async () => {
  const cli = Bun.spawn([process.execPath, "run", "src/cli.ts", "remote", "ingest-clips", "--profile", "p", "--endpoint", "https://example.com", "--retry-failed"], {
    env: { ...process.env, KB_INGEST_COMMAND: "" }, stdout: "pipe", stderr: "pipe",
  });
  const [err, code] = await Promise.all([new Response(cli.stderr).text(), cli.exited]);
  expect(code).toBe(1);
  expect(JSON.parse(err).error.code).toBe("invalid_config");
});
