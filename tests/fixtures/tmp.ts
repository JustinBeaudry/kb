import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir as systemTmpdir } from "node:os";
import { join } from "node:path";

let root: string | undefined;

/**
 * A temporary directory private to this test run: created once with mkdtemp
 * (mode 0700, unpredictable name). Tests build their scratch paths under it
 * instead of the shared system temp directory, so another local user can
 * neither predict nor pre-create them. tests/fixtures/tmp-cleanup.ts removes it
 * after the last test.
 */
export function tmpdir(): string {
  root ??= mkdtempSync(join(systemTmpdir(), "kb-test-"));
  return root;
}

export function removeTmpdir(): void {
  if (root !== undefined) rmSync(root, { recursive: true, force: true });
  root = undefined;
}
