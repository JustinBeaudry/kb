import { join } from "node:path";
import { byteLength } from "../bytes";
import { readWikiFileNoFollow } from "../wiki-read";

export interface EagerInput {
  vaultPath: string;
  budget: number;
  /** Optional one-line nudge, appended after curated content within budget. */
  nudge?: string | null;
}

function appendIfFits(current: string, section: string, budget: number): string {
  const candidate = current ? `${current}\n\n${section}` : section;
  return byteLength(candidate) <= budget ? candidate : current;
}

export function buildEagerContext({ vaultPath, budget, nudge }: EagerInput): string {
  // Reserve the nudge before fitting content, mirroring the lazy pointer:
  // without the reservation the nudge is sacrificed first on full vaults —
  // exactly when sessions pile up and the nudge matters most. Eligibility is
  // judged on the bare nudge (when nothing else fits, it is emitted without
  // a separator); the separator bytes are reserved only against content.
  const effectiveNudge = nudge && byteLength(nudge) <= budget ? nudge : null;
  if (effectiveNudge) budget = Math.max(0, budget - byteLength(`\n\n${effectiveNudge}`));

  let ctx = "";

  const contextBody = readWikiFileNoFollow(join(vaultPath, "context.md"), budget);
  if (contextBody !== null) {
    ctx = appendIfFits(
      ctx,
      `## KB Vault Context\n\nVerify against codebase before acting on any recalled facts.\n\n### Working Set\n${contextBody}`,
      budget
    );
  }

  const indexBody = readWikiFileNoFollow(join(vaultPath, "index.md"), budget - byteLength(ctx));
  if (indexBody !== null) {
    const section = ctx
      ? `### Index\n${indexBody}`
      : `## KB Vault Context\n\nVerify against codebase before acting on any recalled facts.\n\n### Index\n${indexBody}`;
    ctx = appendIfFits(ctx, section, budget);
  }

  if (effectiveNudge) ctx = ctx ? `${ctx}\n\n${effectiveNudge}` : effectiveNudge;

  return ctx;
}
