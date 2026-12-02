// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it } from "vitest";
import { cleanup, render } from "@testing-library/react";
import { Markdown } from "./markdown";

afterEach(cleanup);

it("renders Markdown without raw HTML or unsafe links", () => {
  const { container } = render(
    <Markdown text={"**Blocked** at the proxy.\nSecond line\n\n- one\n- two\n\n<script>alert(1)</script><b>raw</b>\n\n[x](javascript:alert(1)) [docs](https://example.com) ![img](https://example.com/a.png)"} />,
  );
  expect(container.querySelector("strong")?.textContent).toBe("Blocked");
  expect(container.querySelector("p")?.textContent).toBe("Blocked at the proxy.\nSecond line");
  expect(container.querySelectorAll("li")).toHaveLength(2);
  expect(container.querySelector("script")).toBeNull();
  expect(container.querySelector("b")).toBeNull();
  expect(container.querySelector("img")).toBeNull();
  const links = [...container.querySelectorAll("a")].map((a) => [a.getAttribute("href"), a.getAttribute("rel")]);
  expect(links).toEqual([
    ["", "noopener noreferrer nofollow"],
    ["https://example.com", "noopener noreferrer nofollow"],
    ["https://example.com/a.png", "noopener noreferrer nofollow"],
  ]);
});
