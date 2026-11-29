// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { bodyText, rawRequest, RequestPanel } from "./request";
import type { ErrorEvent } from "./types";

afterEach(cleanup);

const req: NonNullable<ErrorEvent["request"]> = {
  method: "POST",
  url: "https://shop.example.com/cart",
  queryString: "id=7&ref=mail",
  headers: [
    ["Content-Type", "application/json"],
    ["Cookie", "[Filtered]"],
  ],
  data: { qty: 2 },
};

const show = (r = req) =>
  render(
    <ToastProvider>
      <RequestPanel r={r} />
    </ToastProvider>,
  );

describe("RequestPanel", () => {
  it("builds the raw HTTP message from what the event holds", () => {
    expect(rawRequest(req)).toBe(
      'POST https://shop.example.com/cart?id=7&ref=mail\nContent-Type: application/json\nCookie: [Filtered]\n\n{\n  "qty": 2\n}',
    );
    expect(rawRequest({ url: "https://a.example/?x=1", queryString: "x=1" })).toBe("https://a.example/?x=1");
  });

  it("pretty-prints JSON bodies, also sent as strings", () => {
    expect(bodyText('{"a":1}')).toEqual({ text: '{\n  "a": 1\n}', json: true });
    expect(bodyText("a=1&b=2")).toEqual({ text: "a=1&b=2", json: false });
  });

  it("links an http URL, shows sections with counts, and switches to raw", async () => {
    show();
    const link = screen.getByRole("link", { name: req.url });
    expect(link.getAttribute("target")).toBe("_blank");
    expect(link.getAttribute("rel")).toBe("noopener noreferrer");
    expect(screen.getByRole("button", { name: "Copy URL" })).toBeTruthy();
    // Headers start collapsed with a summary of their names.
    expect(screen.getByText("Content-Type, Cookie")).toBeTruthy();
    expect(screen.getByText("ref")).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Raw" }));
    expect(screen.getByText(/Cookie: \[Filtered\]/)).toBeTruthy();
  });

  it("never links a non-http URL", () => {
    show({ url: "javascript:alert(1)" });
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText("javascript:alert(1)")).toBeTruthy();
  });
});
