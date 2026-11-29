// SPDX-License-Identifier: AGPL-3.0-only

// Part of `pnpm run lint`:
//   1. Every tracked Go/TS/JS source file starts with its SPDX line: MIT in packages/security-sdk,
//      AGPL-3.0-only everywhere else. Shipped SQL migrations are never edited, so they carry none.
//   2. Every npm package of the workspace (incl. dev dependencies) has a license on ALLOWED. Go modules
//      are checked in CI by go-licenses (.github/workflows/ci.yml, job `licenses`).
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";

const run = (cmd, args) => execFileSync(cmd, args, { encoding: "utf8", maxBuffer: 64 << 20 });
const errors = [];

for (const f of run("git", ["ls-files", "*.go", "*.ts", "*.tsx", "*.js", "*.mjs", "*.cjs"]).split("\n").filter(Boolean)) {
  const want = f.startsWith("packages/security-sdk/") ? "MIT" : "AGPL-3.0-only";
  let head;
  try {
    head = readFileSync(f, "utf8").split("\n", 1)[0];
  } catch {
    continue; // deleted in the working tree, not yet in the index
  }
  if (head !== `// SPDX-License-Identifier: ${want}`) errors.push(`${f}: first line must be "// SPDX-License-Identifier: ${want}"`);
}

// Permissive licenses plus OFL-1.1 (bundled fonts) and CC-BY-4.0 (caniuse-lite data, build only).
const ALLOWED = new Set(["MIT", "Apache-2.0", "ISC", "BSD-2-Clause", "BSD-3-Clause", "0BSD", "BlueOak-1.0.0", "MPL-2.0", "OFL-1.1", "CC-BY-4.0", "CC0-1.0", "Unlicense", "Python-2.0"]);
// SPDX expressions as pnpm reports them: "(A OR B)" needs one allowed, "A AND B" needs all.
const ok = (expr) => expr.replace(/[()]/g, "").split(/ OR /).some((alt) => alt.split(/ AND /).every((l) => ALLOWED.has(l.trim())));
for (const [license, pkgs] of Object.entries(JSON.parse(run("pnpm", ["-r", "licenses", "list", "--json"])))) {
  if (!ok(license)) errors.push(`npm license ${license} not allowed: ${pkgs.map((p) => p.name).join(", ")}`);
}

if (errors.length) {
  console.error(errors.join("\n"));
  process.exit(1);
}
