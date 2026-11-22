// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { SessionCtx } from "@/kernel/context";
import { InstanceAdminPage, type AdminUser } from "./admin";

const me = { id: "u1", email: "ada@example.com", name: "Ada", avatarUrl: null, instanceAdmin: true, twoFactorEnabled: true };
const u = (id: string, name: string, extra: Partial<AdminUser> = {}): AdminUser => ({
  id,
  email: `${id}@example.com`,
  name,
  avatarUrl: null,
  instanceAdmin: false,
  twoFactorEnabled: false,
  hasPassword: true,
  createdAt: "2026-01-01T00:00:00Z",
  lastSeenAt: null,
  disabledAt: null,
  ...extra,
});

function renderAs(user: typeof me) {
  render(
    <ToastProvider>
      <SessionCtx value={{ user, needsSetup: false, refresh: async () => {} }}>
        <InstanceAdminPage />
      </SessionCtx>
    </ToastProvider>,
  );
}

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe("instance users", () => {
  it("lists users and disables one", async () => {
    const calls: string[] = [];
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      calls.push(`${init?.method ?? "GET"} ${input}`);
      if (init?.method === "POST") return new Response(null, { status: 204 });
      return new Response(JSON.stringify({ users: [u("u1", "Ada", { instanceAdmin: true }), u("u2", "Bob")], truncated: false }), { status: 200 });
    });
    renderAs(me);
    const row = (await screen.findByText("Bob")).closest("tr")!;
    // Nobody can disable themselves.
    expect(within(screen.getByText("Ada (you)").closest("tr")!).queryByRole("button", { name: "Disable" })).toBeNull();
    await userEvent.click(within(row).getByRole("button", { name: "Disable" }));
    await userEvent.click(await screen.findByRole("button", { name: "Disable user" }));
    await waitFor(() => expect(calls).toContain("POST /api/v1/auth/admin/users/u2/disable"));
  });

  it("is closed to everyone else", () => {
    vi.stubGlobal("fetch", vi.fn());
    renderAs({ ...me, instanceAdmin: false });
    expect(screen.getByText(/Only instance administrators/)).toBeTruthy();
    expect(fetch).not.toHaveBeenCalled();
  });
});
