// SPDX-License-Identifier: AGPL-3.0-only

// Usage, quotas and retention per organization (core/usage on the server).

export type Product = "errors" | "observe" | "security" | "uptime";

export type Limit = { quota: number | null; retentionDays: number | null };
export type Limits = Record<Product, Limit> & { "errors.sourcemaps"?: Limit };

/** Errors' source map storage per project (bytes, no retention); unset = Errors' default. */
export const SOURCE_MAPS = "errors.sourcemaps";
export const SOURCE_MAPS_DEFAULT_MIB = 1024;
const MiB = 1024 ** 2;
export const mibToBytes = (mib: number) => Math.round(mib * MiB);
export const bytesToMib = (b: number) => b / MiB;

/** The products with limits, in display order, with what their quota counts. */
export const PRODUCTS: { id: Product; label: string; quota: string }[] = [
  { id: "errors", label: "Errors", quota: "Error events per month" },
  { id: "observe", label: "Observe", quota: "Logs, traces and metrics per month (GB)" },
  { id: "security", label: "Security", quota: "Security events per month" },
  { id: "uptime", label: "Uptime", quota: "Monitors" },
];

export type UsageRow = { month: string; module: string; unit: string; projectId: string; value: number };

/** One kind of a project's stored data (core/usage's GET /usage/projects/{project}); `bytes` is an estimate. */
export type StoredKind = { kind: string; label: string; note?: string; rows: number; bytes: number };
export type ProjectData = {
  project: { id: string; slug: string; name: string };
  modules: { id: string; label: string; kinds: StoredKind[] }[];
};

export type OrgUsage = {
  month: string;
  rows: UsageRow[];
  gauges: UsageRow[];
  used: Record<Product, number>;
  limits: Limits;
  projects: { id: string; slug: string; name: string }[];
};

const GB = 1e9;
/** Observe quotas are entered in GB (decimal, like the pricing) and stored in bytes. */
export const gbToBytes = (gb: number) => Math.round(gb * GB);
export const bytesToGb = (b: number) => b / GB;

export function fmtBytes(n: number) {
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1000 && i < units.length - 1) {
    n /= 1000;
    i++;
  }
  return `${i === 0 ? n : n.toFixed(n < 10 ? 2 : 1)} ${units[i]}`;
}

/** An estimated size: "≈ 1.23 GB". */
export const fmtApprox = (n: number) => (n === 0 ? fmtBytes(0) : `≈ ${fmtBytes(n)}`);

/** A product's amount as people read it: bytes for Observe, a count for the rest. */
export const fmtAmount = (p: Product, n: number) => (p === "observe" ? fmtBytes(n) : n.toLocaleString());

/** Share of the quota used, or null without a quota. */
export const share = (used: number, l: Limit) => (l.quota === null ? null : l.quota === 0 ? 1 : used / l.quota);

/** Progress tone of a share: warn from 80 %, danger once the quota is reached. */
export const shareTone = (s: number) => (s >= 1 ? "danger" : s >= 0.8 ? "warn" : "accent");

/** "2026-11-01" -> "November 2026" (the month is UTC). */
export const fmtMonth = (iso: string) => new Date(`${iso}T00:00:00Z`).toLocaleDateString(undefined, { month: "long", year: "numeric", timeZone: "UTC" });
