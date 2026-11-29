import { existsSync, readFileSync, readdirSync, mkdirSync } from "node:fs";
import { join } from "node:path";
import { DEFAULT_VAULT_PATH, VAULT_DIRS, VAULT_FILES, VERSION } from "./constants";
import { createFileExclusive } from "./atomic-write";
import { getKbMdTemplate, INDEX_MD_STUB, LOG_MD_STUB, CONTEXT_MD_STUB } from "./templates";

export type VaultState = "empty" | "kb" | "obsidian" | "occupied";

export function resolveVaultPath(projectDir?: string): string {
  const envPath = process.env.KB_VAULT;
  if (envPath) return envPath;

  if (projectDir) {
    const dotKb = join(projectDir, ".kb");
    if (existsSync(dotKb)) {
      try {
        const content = readFileSync(dotKb, "utf-8").trim();
        if (content) return content;
      } catch {
        // Fall through to default
      }
    }
  }

  return DEFAULT_VAULT_PATH;
}

export function checkVaultState(vaultPath: string): VaultState {
  if (!existsSync(vaultPath)) return "empty";
  if (existsSync(join(vaultPath, ".kb", "state.json"))) return "kb";
  if (existsSync(join(vaultPath, ".obsidian"))) return "obsidian";
  const entries = readdirSync(vaultPath);
  if (entries.length === 0) return "empty";
  return "occupied";
}

interface ScaffoldResult {
  created: string[];
  skipped: string[];
}

const FILE_CONTENT: Record<string, string> = {
  "KB.md": getKbMdTemplate(),
  "index.md": INDEX_MD_STUB,
  "log.md": LOG_MD_STUB,
  "context.md": CONTEXT_MD_STUB,
};

export function scaffoldVault(vaultPath: string): ScaffoldResult {
  const created: string[] = [];
  const skipped: string[] = [];

  if (!existsSync(vaultPath)) {
    mkdirSync(vaultPath, { recursive: true });
    created.push(vaultPath);
  }

  for (const dir of VAULT_DIRS) {
    const dirPath = join(vaultPath, dir);
    if (existsSync(dirPath)) {
      skipped.push(dir + "/");
    } else {
      mkdirSync(dirPath, { recursive: true });
      created.push(dir + "/");
    }
  }

  for (const file of VAULT_FILES) {
    if (createFileExclusive(join(vaultPath, file), FILE_CONTENT[file]!)) {
      created.push(file);
    } else {
      skipped.push(file);
    }
  }

  const statePath = join(vaultPath, ".kb", "state.json");
  mkdirSync(join(vaultPath, ".kb"), { recursive: true });
  const state = JSON.stringify({ version: VERSION, vaultPath, createdAt: new Date().toISOString() }, null, 2);
  if (createFileExclusive(statePath, state)) {
    created.push(".kb/state.json");
  } else {
    skipped.push(".kb/state.json");
  }

  // Fresh installs default to lazy inject mode so SessionStart stays
  // under the pointer-payload budget. Existing vaults (with a state
  // file already present above) are left alone to preserve behavior.
  const configPath = join(vaultPath, ".kb", "config.json");
  if (createFileExclusive(configPath, JSON.stringify({ inject_mode: "lazy" }, null, 2) + "\n")) {
    created.push(".kb/config.json");
  } else {
    skipped.push(".kb/config.json");
  }

  return { created, skipped };
}
