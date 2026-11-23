// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { SetupSteps } from "./setup-guide";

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
