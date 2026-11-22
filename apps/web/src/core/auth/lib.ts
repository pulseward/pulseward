import { useState } from "react";
import { ApiError } from "@/kernel/api";

/** Same rule as the server: only same-site relative paths, otherwise "/". */
export function safeRedirect(path: string | null): string {
  // eslint-disable-next-line no-control-regex
  if (!path || !path.startsWith("/") || path.startsWith("//") || path.includes("\\") || /[\u0000-\u001f\u007f]/.test(path)) {
    return "/";
  }
  return path;
}

export type User = {
  id: string;
  email: string;
  name: string;
  avatarUrl: string | null;
  instanceAdmin: boolean;
  twoFactorEnabled: boolean;
};

export type Provider = { id: string; label: string };

/** Runs a form action: tracks busy state and keeps the ApiError (fields + message) for display. */
export function useAction() {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<ApiError | null>(null);
  async function run(fn: () => Promise<void>) {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(e instanceof ApiError ? e : new ApiError(0, "network", "Could not reach the server."));
    } finally {
      setBusy(false);
    }
  }
  /** The form-level message, only when no field carries the error. */
  const message = error && Object.keys(error.fields).length === 0 ? error.message : undefined;
  return { busy, error, fields: error?.fields ?? {}, message, run, setError };
}

export const oauthStart = (provider: string, params: Record<string, string>) =>
  `/api/v1/auth/oauth/${encodeURIComponent(provider)}/start?${new URLSearchParams(params)}`;
