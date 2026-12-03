// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
// ?raw: typed as a string without resolving the file, so the Docker web stage (no apps/server) still typechecks.
import requestsJSON from "../../../server/core/mcp/testdata/requests.json?raw";
import guide from "../../../server/core/mcp/guide.md?raw";
import { MEET, STANDARDS } from "@/core/shell/setup-prompt";
import { mcpAnalyzeRequest, mcpCheckRequest, mcpFixRequest, mcpSetupPrompt, mcpTarget } from "./mcp";

// The server's MCP prompts and guide are mirrored here; these pin both sides to one text.
type Setup = { org: string; project?: string; text: string };
type Fix = { org: string; target: string; text: string };
const requests = JSON.parse(requestsJSON) as { setup: Setup[]; fix: Fix[]; analyze: Fix[]; check: Setup[] };
// The server's targetRe, for the cases the server accepts.
const TARGET_RE = /^[A-Za-z0-9][A-Za-z0-9:/._?=&%#+*,@~!()-]*$/;

describe("MCP texts in step with the server", () => {
  it("copies the server's setup and fix requests", () => {
    for (const c of requests.setup) expect(mcpSetupPrompt(c.org || undefined, c.project)).toBe(c.text);
    for (const c of requests.fix) expect(mcpFixRequest(c.target, c.org)).toBe(c.text);
    for (const c of requests.analyze.filter((c) => TARGET_RE.test(c.target))) expect(mcpAnalyzeRequest(c.target, c.org)).toBe(c.text);
    for (const c of requests.check) expect(mcpCheckRequest(c.org, c.project)).toBe(c.text);
  });

  it("encodes a dashboard URL into a target the server accepts", () => {
    const t = mcpTarget("https://p.example/acme/user/a b@x.io?q=\"it's\" ü&type=auth.*,x");
    expect(t).toBe("https://p.example/acme/user/a%20b@x.io?q=%22it%27s%22%20%C3%BC&type=auth.*,x");
    expect(TARGET_RE.test(t)).toBe(true);
  });

  it("shares the standards and where-parts-meet blocks with the MCP guide", () => {
    expect(guide).toContain(STANDARDS);
    expect(guide).toContain(MEET);
  });
});
