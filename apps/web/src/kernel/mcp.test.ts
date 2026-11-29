// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import requests from "../../../server/core/mcp/testdata/requests.json";
import guide from "../../../server/core/mcp/guide.md?raw";
import { MEET, STANDARDS } from "@/core/shell/setup-prompt";
import { mcpFixRequest, mcpSetupPrompt } from "./mcp";

// The server's MCP prompts and guide are mirrored here; these pin both sides to one text.
describe("MCP texts in step with the server", () => {
  it("copies the server's setup and fix requests", () => {
    for (const c of requests.setup) expect(mcpSetupPrompt(c.org || undefined, "project" in c ? c.project : undefined)).toBe(c.text);
    for (const c of requests.fix) expect(mcpFixRequest(c.target, c.org)).toBe(c.text);
  });

  it("shares the standards and where-parts-meet blocks with the MCP guide", () => {
    expect(guide).toContain(STANDARDS);
    expect(guide).toContain(MEET);
  });
});
