// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { SetupOverlay, SetupSteps } from "./setup-guide";

afterEach(cleanup);

const steps = [{ label: "Create a key" }, { label: "Send data" }];

describe("SetupSteps", () => {
  it("offers the prompt for an AI assistant (copied whole) and the steps by hand", async () => {
    const user = userEvent.setup();
    const writeText = vi.fn(async () => {});
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
    const prompt = "p".repeat(60_000); // above the Copy for AI cap: an integration prompt is never cut
    render(
      <ToastProvider>
        <SetupSteps steps={steps} prompt={async () => prompt} />
      </ToastProvider>,
    );
    expect(screen.getByRole("heading", { name: "With your AI assistant" })).toBeTruthy();
    expect(screen.getByRole("heading", { name: "Or by hand" })).toBeTruthy();
    expect(screen.getByText("Create a key")).toBeTruthy();
    await user.click(screen.getByRole("button", { name: /Copy setup prompt/ }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(prompt));
  });

  it("shows only the steps without a prompt", () => {
    render(<SetupSteps steps={steps} />);
    expect(screen.queryByRole("heading", { name: "Or by hand" })).toBeNull();
    expect(screen.getByText("Send data")).toBeTruthy();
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
