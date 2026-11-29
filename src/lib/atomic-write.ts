import { copyFileSync, renameSync, unlinkSync, writeFileSync } from "node:fs";

/**
 * Write a file atomically: tmp + rename, with a copy fallback when the tmp
 * lands on a different filesystem (EXDEV).
 */
export function writeTextAtomic(path: string, content: string): void {
  const tmp = `${path}.tmp-${process.pid}-${Date.now()}`;
  writeFileSync(tmp, content);
  try {
    renameSync(tmp, path);
  } catch (err) {
    // On any failure the tmp file must not be left littering the directory.
    try {
      if ((err as NodeJS.ErrnoException).code !== "EXDEV") throw err;
      copyFileSync(tmp, path);
    } finally {
      try {
        unlinkSync(tmp);
      } catch {
        // best-effort cleanup
      }
    }
  }
}

/** Move a file with the same EXDEV copy fallback. */
export function moveFileAtomic(from: string, to: string): void {
  try {
    renameSync(from, to);
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code !== "EXDEV") throw err;
    copyFileSync(from, to);
    unlinkSync(from);
  }
}

/**
 * Create a file only if nothing exists at path, in one step (O_CREAT|O_EXCL),
 * so a file or symlink that appears after a check is never written through.
 * Returns false when something is already there.
 */
export function createFileExclusive(path: string, content: string): boolean {
  try {
    writeFileSync(path, content, { flag: "wx" });
    return true;
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "EEXIST") return false;
    throw err;
  }
}
