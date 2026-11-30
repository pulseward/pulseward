// SPDX-License-Identifier: AGPL-3.0-only

import { describe, expect, it } from "vitest";
import { searchQuery } from "./searches";

describe("saved searches", () => {
  it("keeps only the issue list's filter parameters", () => {
    expect(searchQuery(new URLSearchParams("q=is%3Aregressed&status=all&trend=14d&project=web&project=api&event=x&order=asc"))).toBe(
      "q=is%3Aregressed&status=all&order=asc&project=web&project=api",
    );
  });
});
