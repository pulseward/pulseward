// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ToastProvider } from "@a31labs/rax/toast";
import { CopyForAI, MAX_AI_TEXT, md, oneLine, TRUNCATED, truncate, UNTRUSTED_NOTE } from "./copy-for-ai";
import { Copyable } from "./copy";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

function mockClipboard(fail = false) {
  const writeText = vi.fn(async (text: string) => {
    if (fail) throw new Error(`denied ${text.length}`);
  });
  // user-event installs its own clipboard on setup; ours replaces it afterwards.
  Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });
  return writeText;
}

describe("CopyForAI", () => {
  it("copies the text, capped, and confirms with a toast", async () => {
    const user = userEvent.setup();
    const writeText = mockClipboard();
    render(
      <ToastProvider>
        <CopyForAI getText={async () => "x".repeat(MAX_AI_TEXT + 500)} />
      </ToastProvider>,
    );
    await user.click(screen.getByRole("button", { name: /Copy for AI/ }));
    await waitFor(() => expect(writeText).toHaveBeenCalledOnce());
    const text = writeText.mock.calls[0]![0];
    expect(text.length).toBe(MAX_AI_TEXT);
    expect(text.startsWith(`${UNTRUSTED_NOTE}\n\nxxx`)).toBe(true);
    expect(text.endsWith(`\n${TRUNCATED}`)).toBe(true);
    expect(await screen.findByText("Copied for AI")).toBeTruthy();
  });

  it("copies our own prompts as they are: no note, no cap", async () => {
    const user = userEvent.setup();
    const writeText = mockClipboard();
    const long = "p".repeat(MAX_AI_TEXT + 500);
    render(
      <ToastProvider>
        <CopyForAI prompt label="Copy setup prompt" getText={() => long} />
      </ToastProvider>,
    );
    await user.click(screen.getByRole("button", { name: /Copy setup prompt/ }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(long));
  });

  it("falls back to execCommand when the clipboard API fails", async () => {
    const user = userEvent.setup();
    mockClipboard(true);
    const exec = vi.fn(() => true);
    document.execCommand = exec;
    render(
      <ToastProvider>
        <Copyable value="203.0.113.9" what="IP address" />
      </ToastProvider>,
    );
    await user.click(screen.getByRole("button", { name: "Copy IP address" }));
    expect(await screen.findByText("Copied IP address")).toBeTruthy();
    expect(exec).toHaveBeenCalledWith("copy");
  });
});

describe("md", () => {
  it("builds blocks", () => {
    expect(md.heading(2, "A\nB")).toBe("## A B");
    expect(md.kv([["A", "1"], ["B", ""], ["C", undefined], ["D", 0]])).toBe("- **A**: 1\n- **D**: 0");
    expect(md.code("a ``` b", "js")).toBe("````js\na ``` b\n````");
    expect(md.table(["K", "V"], [["a|b", "x\ny"]])).toBe("| K | V |\n| --- | --- |\n| a\\|b | x y |");
    expect(md.join("a", false, "", "b")).toBe("a\n\nb");
  });

  it("truncates visibly", () => {
    expect(truncate("short", 10)).toBe("short");
    const t = truncate("y".repeat(100), 50);
    expect(t.length).toBe(50);
    expect(t.endsWith(TRUNCATED)).toBe(true);
  });
});

it("keeps untrusted values on one line and inside their table cell", () => {
  expect(oneLine("a\r## b\u2028## c\u2029## d\r\n\n## e")).toBe("a ## b ## c ## d ## e");
  expect(md.kv([["k\n## key", "v\r## value"]])).toBe("- **k ## key**: v ## value");
  expect(md.table(["A"], [["x\\|y"], ["C:\\dir"]]).split("\n").slice(2)).toEqual(["| x\\\\\\|y |", "| C:\\dir |"]);
});
