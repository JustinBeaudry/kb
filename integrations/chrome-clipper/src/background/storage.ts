export type PendingLogin = {
  origin: string;
  generation: string;
  clientId: string;
  redirectUri: string;
  state: string;
  verifier: string;
  expiresAt: number;
};

export type Grant = {
  phase: "connected";
  generation: string;
  origin: string;
  projects: string[];
  access: string;
  oauth?: { clientId: string; refresh: string; expiresAt: number };
};

export type AuthState =
  | { phase: "disconnected"; generation: string }
  | { phase: "connecting" | "reauth_required"; generation: string; origin: string; code?: string }
  | Grant;

export type ClientRegistration = { clientId: string; expiresAt: number };

export interface AuthStorage {
  state(): Promise<AuthState>;
  setState(value: AuthState): Promise<void>;
  pending(): Promise<PendingLogin | undefined>;
  setPending(value?: PendingLogin): Promise<void>;
  client(origin: string, redirectUri: string): Promise<ClientRegistration | undefined>;
  setClient(origin: string, redirectUri: string, registration?: ClientRegistration): Promise<void>;
}
