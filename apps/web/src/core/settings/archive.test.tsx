// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";
import { ToastProvider } from "@a31labs/rax/toast";
import { TenantCtx } from "@/kernel/context";
import { ArchivePage, type Archive, type ArchiveFile } from "./archive";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const kinds = [
  { key: "audit.log", label: "Audit log", daily: true },
  { key: "observe.logs", label: "Logs", daily: false },
];
const file: ArchiveFile = { id: "f1", day: "2026-12-26", kind: "observe.logs", project: "web", status: "pending", key: "", rows: 0, bytes: 0, error: "the bucket does not exist", nextTry: "2026-12-27T10:00:00Z", running: false, finishedAt: null };

function show(archive: Omit<Archive, "directory"> & { directory?: boolean }, files: ArchiveFile[]) {
  const calls: { url: string; method: string; body?: Record<string, unknown> }[] = [];
  vi.stubGlobal("fetch", async (url: string, init?: RequestInit) => {
    const method = init?.method ?? "GET";
    calls.push({ url, method, body: init?.body ? JSON.parse(String(init.body)) : undefined });
    if (method === "PUT") return new Response(JSON.stringify({ error: { code: "invalid", message: "Check the fields.", fields: { bucket: "must be the name of a bucket" } } }), { status: 422 });
    if (url.endsWith("/retry")) return new Response(null, { status: 204 });
    const body = url.endsWith("/files") ? { files, truncated: false } : url.endsWith("/test") ? { ok: false, key: "acme/connection-test.txt", error: "the secret key is wrong" } : { directory: false, ...archive };
    return new Response(JSON.stringify(body), { status: 200, headers: { "Content-Type": "application/json" } });
  });
  render(
    <MemoryRouter>
      <ToastProvider>
        <TenantCtx value={{ org: { id: "o1", slug: "acme", name: "Acme", role: "admin" }, project: null, environment: null, can: () => true, refresh: () => {} }}>
          <ArchivePage />
        </TenantCtx>
      </ToastProvider>
    </MemoryRouter>,
  );
  return calls;
}
const stats = { files: 0, bytes: 0, pending: 0, missed: 0, last: null };

it("tests and saves a new bucket, with errors at the field", async () => {
  const calls = show({ target: null, kinds, stats }, []);
  await userEvent.type(await screen.findByLabelText("Endpoint"), "https://s3.example.com");
  await userEvent.type(screen.getByLabelText("Secret key"), "s3cret");
  await userEvent.click(screen.getByRole("checkbox", { name: /^Logs/ }));
  await userEvent.click(screen.getByRole("button", { name: "Test connection" }));
  await screen.findByText("the secret key is wrong");
  await userEvent.click(screen.getByRole("button", { name: "Start archiving" }));
  await screen.findByText("must be the name of a bucket");
  expect(calls.find((c) => c.method === "PUT")?.body).toMatchObject({ endpoint: "https://s3.example.com", secretKey: "s3cret", kinds: ["audit.log"] });
  expect(screen.queryByText("Archived files")).toBeNull();
  expect(screen.queryByText("Server directory")).toBeNull();
});

it("offers the server's directory, without the fields of a bucket", async () => {
  const calls = show({ target: null, directory: true, kinds, stats }, []);
  await userEvent.click(await screen.findByText("Server directory"));
  expect(screen.queryByLabelText("Endpoint")).toBeNull();
  await userEvent.click(screen.getByRole("button", { name: "Start archiving" }));
  await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toMatchObject({ storage: "directory" }));
});

it("shows failures and tries again", async () => {
  const target = { storage: "s3" as const, endpoint: "https://s3.example.com", region: "eu", bucket: "logs", prefix: "", accessKey: "AK", kinds: ["observe.logs"], failingSince: "2026-12-26T00:00:00Z" };
  const calls = show({ target, kinds, stats: { ...stats, pending: 1 } }, [file]);
  await screen.findByText("Uploads fail");
  await screen.findByText(/the bucket does not exist/);
  await userEvent.click(screen.getByRole("button", { name: "Try again now" }));
  await waitFor(() => expect(calls.some((c) => c.url.endsWith("/archive/retry") && c.method === "POST")).toBe(true));
});
