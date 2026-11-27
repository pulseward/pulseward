// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import { ToastProvider } from "@a31labs/rax/toast";
import { SetupOverlay, SetupSteps } from "./setup-guide";

afterEach(cleanup);

describe("SetupSteps", () => {
  it("marks done steps and makes the first open one current", () => {
    const { container } = render(<SetupSteps steps={[{ label: "A", done: true }, { label: "B" }, { label: "C", done: true }]} />);
    const items = [...container.querySelectorAll("li")];
    expect(items.map((li) => li.getAttribute("aria-current"))).toEqual([null, "step", null]);
    expect(items[0]!.querySelector("svg")).toBeTruthy(); // the check instead of the number
    expect(items[2]!.querySelector("svg")).toBeTruthy();
  });
});

describe("SetupOverlay", () => {
  it("greys out the empty view and offers setup while active", () => {
    render(
      <ToastProvider>
        <SetupOverlay active href="/acme/errors/connect" prompt={async () => "p"} title="No errors yet">
          <button>Behind</button>
        </SetupOverlay>
      </ToastProvider>,
    );
    expect(screen.queryByRole("button", { name: "Behind" })).toBeNull(); // aria-hidden and inert
    expect(screen.getByRole("link", { name: /Start setup/ }).getAttribute("href")).toBe("/acme/errors/connect");
    expect(screen.getByRole("button", { name: /Set up with AI/ })).toBeTruthy();
  });

  it("shows only the view once set up", () => {
    render(
      <SetupOverlay active={false} href="/x">
        <button>Behind</button>
      </SetupOverlay>,
    );
    expect(screen.getByRole("button", { name: "Behind" })).toBeTruthy();
    expect(screen.queryByRole("link", { name: /Start setup/ })).toBeNull();
  });
});
