// SPDX-License-Identifier: AGPL-3.0-only

import { api } from "@/kernel/api";

const unusable = "Your browser or password manager could not use the passkey. Try again or use another one.";

/** `origin` is the server's passkeyOrigin: passkeys work only on that origin. */
export function passkeysAvailable(origin?: string): boolean {
  return (
    !!origin &&
    origin === window.location.origin &&
    typeof window.PublicKeyCredential?.parseCreationOptionsFromJSON === "function" &&
    typeof window.PublicKeyCredential?.parseRequestOptionsFromJSON === "function"
  );
}

/** Runs the browser part of a ceremony and words its failures: a TypeError would read as a network error. */
async function ceremony(run: () => Promise<Credential | null>, creating: boolean) {
  try {
    const credential = (await run()) as PublicKeyCredential;
    return credential.toJSON();
  } catch (e) {
    const name = (e as { name?: string } | null)?.name;
    if (name === "NotAllowedError" || name === "AbortError") throw new Error("The passkey request was cancelled or timed out. Try again.", { cause: e });
    if (creating && name === "InvalidStateError") throw new Error("This device already has a passkey for your account.", { cause: e });
    throw new Error(unusable, { cause: e });
  }
}

export async function createPasskey(optionsPath: string, body?: unknown) {
  const options = await api<PublicKeyCredentialCreationOptionsJSON>(optionsPath, { method: "POST", body });
  return ceremony(() => navigator.credentials.create({ publicKey: PublicKeyCredential.parseCreationOptionsFromJSON(options) }), true);
}

export async function getPasskey(optionsPath: string) {
  const options = await api<PublicKeyCredentialRequestOptionsJSON>(optionsPath, { method: "POST" });
  return ceremony(() => navigator.credentials.get({ publicKey: PublicKeyCredential.parseRequestOptionsFromJSON(options) }), false);
}
