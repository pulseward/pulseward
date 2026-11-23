export { useAction } from "@/kernel/data";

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
  hasPassword: boolean;
};

export type Provider = { id: string; label: string };

export const oauthStart = (provider: string, params: Record<string, string>) =>
  `/api/v1/auth/oauth/${encodeURIComponent(provider)}/start?${new URLSearchParams(params)}`;
