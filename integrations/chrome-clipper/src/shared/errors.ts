import { KBError } from "@beaudry/kb-client";

export class ClipperError extends Error {
  constructor(readonly code: string) {
    super(code);
  }
}

export function errorCode(error: unknown): string {
  if (error instanceof ClipperError) return error.code;
  if (error instanceof KBError) {
    if (error.status === 401) return "reauth_required";
    if (error.status === 413) return "too_large";
    if (error.status === 429) return "rate_limited";
    if (error.status === 503) return "unavailable";
    return error.code;
  }
  return "unavailable";
}
