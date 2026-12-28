// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/kernel/api";
import { createPasskey, getPasskey, passkeysAvailable } from "./passkeys";

afterEach(() => vi.unstubAllGlobals());

const cancelled = "The passkey request was cancelled or timed out. Try again.";
const registered = "This device already has a passkey for your account.";
const unusable = "Your browser or password manager could not use the passkey. Try again or use another one.";

const parsers = { parseCreationOptionsFromJSON: (o: unknown) => o, parseRequestOptionsFromJSON: (o: unknown) => o };
const domError = (name: string) => new DOMException("x", name);

/** Options route and navigator.credentials; `ceremony` answers create and get. */
function stub(ceremony: () => Promise<unknown>) {
  const fetch = vi.fn<typeof window.fetch>(async () => new Response(JSON.stringify({ challenge: "c" })));
  const credentials = { create: vi.fn(ceremony), get: vi.fn(ceremony) };
  vi.stubGlobal("fetch", fetch);
  vi.stubGlobal("PublicKeyCredential", parsers);
  vi.stubGlobal("navigator", { credentials });
  return { fetch, credentials };
}

describe("passkeysAvailable", () => {
  const origin = window.location.origin;

  it("needs the page's own origin and the browser API", () => {
    vi.stubGlobal("PublicKeyCredential", parsers);
    expect(passkeysAvailable(origin)).toBe(true);
    expect(passkeysAvailable("")).toBe(false);
    expect(passkeysAvailable(undefined)).toBe(false);
    expect(passkeysAvailable("https://other.example.com")).toBe(false);
  });

  it("is false without the JSON helpers", () => {
    vi.stubGlobal("PublicKeyCredential", undefined);
    expect(passkeysAvailable(origin)).toBe(false);
    vi.stubGlobal("PublicKeyCredential", { parseCreationOptionsFromJSON: parsers.parseCreationOptionsFromJSON });
    expect(passkeysAvailable(origin)).toBe(false);
  });
});

describe("createPasskey and getPasskey", () => {
  it("post the options route and return the credential's toJSON", async () => {
    const { fetch, credentials } = stub(async () => ({ toJSON: () => ({ id: "cred" }) }));
    expect(await createPasskey("/opts", { name: "Laptop" })).toEqual({ id: "cred" });
    expect(await getPasskey("/opts")).toEqual({ id: "cred" });
    expect(fetch.mock.calls[0]).toMatchObject(["/opts", { method: "POST", body: '{"name":"Laptop"}' }]);
    expect(credentials.create).toHaveBeenCalledWith({ publicKey: { challenge: "c" } });
    expect(credentials.get).toHaveBeenCalledWith({ publicKey: { challenge: "c" } });
  });

  it.each(["NotAllowedError", "AbortError"])("reports %s as cancelled", async (name) => {
    stub(() => Promise.reject(domError(name)));
    await expect(createPasskey("/opts")).rejects.toThrow(cancelled);
    await expect(getPasskey("/opts")).rejects.toThrow(cancelled);
  });

  it("reports an already registered device, on create only", async () => {
    stub(() => Promise.reject(domError("InvalidStateError")));
    await expect(createPasskey("/opts")).rejects.toThrow(registered);
    await expect(getPasskey("/opts")).rejects.toThrow(unusable);
  });

  it.each([
    ["no credential", async () => null],
    ["no toJSON", async () => ({})],
    ["a TypeError", () => Promise.reject(new TypeError("bad"))],
  ])("reports %s as unusable, never as a TypeError", async (_, ceremony) => {
    stub(ceremony);
    for (const run of [createPasskey, getPasskey]) {
      const error = await run("/opts").catch((e: unknown) => e);
      expect(error).not.toBeInstanceOf(TypeError);
      expect(error).toMatchObject({ message: unusable });
    }
  });

  it("passes an ApiError of the options route through", async () => {
    const { credentials } = stub(async () => null);
    vi.stubGlobal("fetch", async () => new Response(JSON.stringify({ error: { code: "passkeys_unavailable", message: "Not here." } }), { status: 404 }));
    const error = await getPasskey("/opts").catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ code: "passkeys_unavailable", message: "Not here." });
    expect(credentials.get).not.toHaveBeenCalled();
  });
});
