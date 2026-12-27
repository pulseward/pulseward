// SPDX-License-Identifier: AGPL-3.0-only

/** The instance's name, set by an instance admin: the server writes it into index.html (httpserver `spa`). */
export const instanceName = document.querySelector<HTMLMetaElement>('meta[name="application-name"]')?.content || "Pulseward";
