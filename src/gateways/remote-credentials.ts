import { secrets } from "bun";
import { homedir } from "node:os";
import { join } from "node:path";
import { validBearer, validProfile } from "../capture/credentials";
import type { CaptureError, CredentialStore, Result } from "../capture/types";
import { withExclusiveLock } from "../lib/lockfile";
import { parseOAuthRecord, refreshRecord, type Fetch, type OAuthRecord } from "./remote-oauth";

type NativeStore = {
  get(options: { service: string; name: string }): Promise<string | null>;
  set(options: { service: string; name: string; value: string }): Promise<void>;
  delete?(options: { service: string; name: string }): Promise<boolean>;
};
const service = "com.beaudry.kb.remote";
const oauthService = "com.beaudry.kb.remote.oauth";
const unavailable = (): Result<never, CaptureError> => ({ ok: false, error: { code: "credential_unavailable" } });

/** An access token this close to expiry is refreshed before use. */
const refreshMargin = 120_000;

export type RemoteCredentialOptions = { fetch?: Fetch; now?: () => number; lockDir?: string };

/** Remote credentials never share capture's OS-service namespace.
 *
 * A profile holds either a static bearer (credential-set) or an OAuth grant
 * (login). get() returns the grant's access token when there is one,
 * refreshing it first when it is about to expire, so every caller keeps
 * passing a plain bearer. */
export class RemoteCredentials implements CredentialStore {
  private readonly fetcher: Fetch;
  private readonly now: () => number;
  private readonly lockDir: string;
  constructor(private readonly store: NativeStore = secrets, options: RemoteCredentialOptions = {}) {
    this.fetcher = options.fetch ?? ((input, init) => fetch(input, init));
    this.now = options.now ?? Date.now;
    this.lockDir = options.lockDir ?? join(homedir(), ".kb", "remote-oauth");
  }
  async get(account: string): Promise<Result<string, CaptureError>> {
    if (!validProfile(account)) return unavailable();
    try {
      const grant = parseOAuthRecord(await this.store.get({ service: oauthService, name: account }));
      if (grant) return await this.current(account, grant);
      const value = await this.store.get({ service, name: account });
      return value && validBearer(value) ? { ok: true, value } : unavailable();
    } catch { return unavailable(); }
  }
  /** Stores a static bearer. It replaces any OAuth grant on the profile. */
  async set(account: string, value: string): Promise<Result<void, CaptureError>> {
    if (!validProfile(account) || !validBearer(value)) return unavailable();
    try {
      await this.store.set({ service, name: account, value });
      await this.store.delete?.({ service: oauthService, name: account });
      return { ok: true, value: undefined };
    } catch { return unavailable(); }
  }
  /** Stores an OAuth grant from login. It replaces any static bearer. */
  async setGrant(account: string, record: OAuthRecord): Promise<Result<void, CaptureError>> {
    if (!validProfile(account) || !parseOAuthRecord(JSON.stringify(record))) return unavailable();
    try {
      await this.store.set({ service: oauthService, name: account, value: JSON.stringify(record) });
      await this.store.delete?.({ service, name: account });
      return { ok: true, value: undefined };
    } catch { return unavailable(); }
  }
  private async current(account: string, grant: OAuthRecord): Promise<Result<string, CaptureError>> {
    if (grant.expires_at - this.now() > refreshMargin) return { ok: true, value: grant.access };
    // kb ends a grant whose refresh token is presented twice, so only one
    // process refreshes at a time, and it re-reads the record under the lock
    // in case another process refreshed first.
    return withExclusiveLock(join(this.lockDir, account + ".lock"), async () => {
      const latest = parseOAuthRecord(await this.store.get({ service: oauthService, name: account }));
      if (!latest) return unavailable();
      if (latest.expires_at - this.now() > refreshMargin) return { ok: true, value: latest.access };
      const refreshed = await refreshRecord(this.fetcher, latest, this.now());
      if (!refreshed.ok) {
        // A refused refresh means the grant is over (expired, revoked, or
        // replayed); forget it so the next command says to sign in again.
        if (refreshed.error === "invalid_grant") {
          await this.store.delete?.({ service: oauthService, name: account });
          return unavailable();
        }
        // kb is unreachable: an access token that has not expired yet still works.
        return latest.expires_at > this.now() ? { ok: true, value: latest.access } : unavailable();
      }
      await this.store.set({ service: oauthService, name: account, value: JSON.stringify(refreshed.value) });
      return { ok: true, value: refreshed.value.access };
    }, { staleMs: 60_000, retries: 300 });
  }
}
