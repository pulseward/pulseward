// SPDX-License-Identifier: AGPL-3.0-only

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

const noMail = { enabled: false, env: false, host: "", port: 0, username: "", hasPassword: false, from: "", tls: "" };

const settings = { instanceName: { value: "Pulseward", updatedAt: null, updatedBy: null } };

const geo = { mode: "download", databases: [{ type: "DBIP-City-Lite", built: "2026-11-01T00:00:00Z" }], running: false };

const storage = { database: 0, modules: [], tables: [], days: [] };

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
      if (input.endsWith("/admin/mail")) return new Response(JSON.stringify(noMail), { status: 200 });
      if (input.endsWith("/admin/geoip")) return new Response(JSON.stringify(geo), { status: 200 });
      if (input.endsWith("/admin/settings")) return new Response(JSON.stringify(settings), { status: 200 });
      if (input.endsWith("/admin/storage")) return new Response(JSON.stringify(storage), { status: 200 });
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

  it("confirms the sign-in before it creates a reset link", async () => {
    let confirmed = false;
    vi.stubGlobal("fetch", async (input: string, init?: RequestInit) => {
      if (input.endsWith("/account/reauth")) {
        confirmed = true;
        return new Response(null, { status: 204 });
      }
      if (input.endsWith("/users/u2/reset-link"))
        return confirmed
          ? new Response(JSON.stringify({ url: "https://pw.example/reset?token=t" }), { status: 200 })
          : new Response(JSON.stringify({ error: { code: "reauth_required", message: "Confirm it is you." } }), { status: 403 });
      if (input.endsWith("/admin/mail")) return new Response(JSON.stringify(noMail), { status: 200 });
      if (input.endsWith("/admin/geoip")) return new Response(JSON.stringify(geo), { status: 200 });
      if (input.endsWith("/admin/settings")) return new Response(JSON.stringify(settings), { status: 200 });
      if (input.endsWith("/admin/storage")) return new Response(JSON.stringify(storage), { status: 200 });
      return new Response(JSON.stringify({ users: [u("u2", "Bob")], truncated: false, providers: [] }), { status: init?.method === "POST" ? 404 : 200 });
    });
    renderAs(me);
    const row = (await screen.findByText("Bob")).closest("tr")!;
    await userEvent.click(within(row).getByRole("button", { name: /reset link/i }));
    await userEvent.type(await screen.findByLabelText(/code/i), "123456");
    expect(screen.getAllByRole("dialog")).toHaveLength(1);
    await userEvent.click(screen.getByRole("button", { name: /^(Confirm|Continue)/ }));
    expect(await screen.findByDisplayValue("https://pw.example/reset?token=t")).toBeTruthy();
  });

  it("is closed to everyone else", () => {
    vi.stubGlobal("fetch", vi.fn());
    renderAs({ ...me, instanceAdmin: false });
    expect(screen.getByText(/Only instance administrators/)).toBeTruthy();
    expect(fetch).not.toHaveBeenCalled();
  });
});

describe("email settings", () => {
  const stub = (mail: object, calls: { method: string; url: string; body?: unknown }[] = []) =>
    vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
      calls.push({ method: init?.method ?? "GET", url, body: init?.body ? JSON.parse(init.body as string) : undefined });
      if (url.endsWith("/admin/mail")) return new Response(JSON.stringify(mail), { status: 200 });
      if (url.endsWith("/admin/geoip")) return new Response(JSON.stringify(geo), { status: 200 });
      if (url.endsWith("/admin/settings")) return new Response(JSON.stringify(settings), { status: 200 });
      if (url.endsWith("/admin/storage")) return new Response(JSON.stringify(storage), { status: 200 });
      return new Response(JSON.stringify({ users: [], truncated: false }), { status: 200 });
    });

  it("saves the instance name", async () => {
    const calls: { method: string; url: string; body?: unknown }[] = [];
    stub(noMail, calls);
    renderAs(me);
    const input = await screen.findByLabelText("Name");
    const save = within(input.closest("form")!).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true); // unchanged
    await userEvent.clear(input);
    await userEvent.type(input, "PW A31");
    await userEvent.click(save);
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")).toMatchObject({ url: "/api/v1/auth/admin/settings", body: { instanceName: "PW A31" } }));
  });

  it("saves an SMTP server", async () => {
    const calls: { method: string; url: string; body?: unknown }[] = [];
    stub(noMail, calls);
    renderAs(me);
    await userEvent.type(await screen.findByLabelText("SMTP server"), "smtp.example.com");
    await userEvent.type(screen.getByLabelText("Sender"), "pw@example.com");
    await userEvent.click(within(screen.getByLabelText("SMTP server").closest("form")!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toMatchObject({ host: "smtp.example.com", port: 587, from: "pw@example.com" }));
  });

  it("is read-only when set by the environment", async () => {
    stub({ enabled: true, env: true, host: "smtp.env.example.com", port: 587, username: "u", hasPassword: true, from: "pw@example.com", tls: "starttls" });
    renderAs(me);
    expect(await screen.findByText("Set by the environment")).toBeTruthy();
    expect((screen.getByLabelText("SMTP server") as HTMLInputElement).disabled).toBe(true);
    expect(within(screen.getByLabelText("SMTP server").closest("form")!).queryByRole("button", { name: "Save" })).toBeNull();
    expect(screen.getByRole("button", { name: /Send test email/ })).toBeTruthy();
    expect(await screen.findByText("DBIP-City-Lite")).toBeTruthy();
  });
});
