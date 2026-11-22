/** Error format of every JSON endpoint (kernel.APIError on the server). */
export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    /** Per-field validation messages: show them next to the field. */
    readonly fields: Record<string, string> = {},
  ) {
    super(message);
  }
}

/**
 * The only way the dashboard calls the API. Sends JSON, the CSRF header the server requires on
 * unsafe methods, and turns error responses into ApiError. Returns undefined for 204.
 */
export async function api<T>(path: string, init: { method?: string; body?: unknown; signal?: AbortSignal } = {}): Promise<T> {
  const res = await fetch(path, {
    method: init.method ?? "GET",
    signal: init.signal,
    credentials: "same-origin",
    headers: {
      "X-Requested-With": "pulseward",
      ...(init.body !== undefined && { "Content-Type": "application/json" }),
    },
    body: init.body === undefined ? undefined : JSON.stringify(init.body),
  });
  if (res.status === 204) return undefined as T;
  const data = await res.json().catch(() => null);
  if (!res.ok) {
    const e = data?.error;
    throw new ApiError(res.status, e?.code ?? "http_error", e?.message ?? res.statusText, e?.fields);
  }
  return data as T;
}

/** API paths for the current tenant. */
export const orgPath = (org: string) => `/api/v1/orgs/${encodeURIComponent(org)}`;
export const projectPath = (org: string, project: string) => `${orgPath(org)}/projects/${encodeURIComponent(project)}`;
