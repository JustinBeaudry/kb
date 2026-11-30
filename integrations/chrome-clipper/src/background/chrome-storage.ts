import type { AuthState, AuthStorage, ClientRegistration, PendingLogin } from "./storage";

export function chromeAuthStorage(): AuthStorage {
  const restrict = chrome.storage.local.setAccessLevel({ accessLevel: "TRUSTED_CONTEXTS" });
  const stateKey = "connection";
  const pendingKey = "pkce";
  const registrationKey = (origin: string, redirectUri: string) => `registration:${origin}:${redirectUri}`;

  return {
    async state() {
      await restrict;
      const stored = await chrome.storage.local.get(stateKey);
      // SAFETY: The service worker is the sole writer of this trusted local key.
      return (stored[stateKey] as AuthState | undefined) ?? { phase: "disconnected", generation: "" };
    },
    async setState(value) {
      await restrict;
      await chrome.storage.local.set({ [stateKey]: value });
    },
    async pending() {
      const stored = await chrome.storage.session.get(pendingKey);
      // SAFETY: The service worker is the sole writer of this trusted session key.
      return stored[pendingKey] as PendingLogin | undefined;
    },
    async setPending(value) {
      if (value) await chrome.storage.session.set({ [pendingKey]: value });
      else await chrome.storage.session.remove(pendingKey);
    },
    async client(origin, redirectUri) {
      await restrict;
      const key = registrationKey(origin, redirectUri);
      const stored = await chrome.storage.local.get(key);
      // SAFETY: The service worker is the sole writer of the trusted registration key.
      return stored[key] as ClientRegistration | undefined;
    },
    async setClient(origin, redirectUri, registration) {
      await restrict;
      const key = registrationKey(origin, redirectUri);
      if (registration) await chrome.storage.local.set({ [key]: registration });
      else await chrome.storage.local.remove(key);
    },
  };
}
