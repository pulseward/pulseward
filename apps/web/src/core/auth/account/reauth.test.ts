// SPDX-License-Identifier: AGPL-3.0-only

import { expect, it } from "vitest";
import { returnPath } from "./reauth";

it("returns from a new sign-in without the error that asked for it", () => {
  expect(returnPath({ pathname: "/account/linked", search: "?link=github&error=reauth_required" })).toBe("/account/linked?link=github");
  expect(returnPath({ pathname: "/account/tokens", search: "" })).toBe("/account/tokens");
});
