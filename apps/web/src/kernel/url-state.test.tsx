// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { afterEach, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter, useLocation } from "react-router";
import { useDebouncedParam, useParam } from "./url-state";

afterEach(cleanup);

function Page() {
  const [text, setText] = useDebouncedParam("q", 50);
  const { set } = useParam();
  return (
    <>
      <input aria-label="Search" value={text} onChange={(e) => setText(e.target.value)} />
      <button onClick={() => set({ level: "error" })}>Errors only</button>
      <output>{useLocation().search}</output>
    </>
  );
}

it("keeps a filter picked while the search box still waits", async () => {
  render(
    <MemoryRouter>
      <Page />
    </MemoryRouter>,
  );
  fireEvent.change(screen.getByLabelText("Search"), { target: { value: "abc" } });
  fireEvent.click(screen.getByText("Errors only"));
  await waitFor(() => expect(screen.getByRole("status").textContent).toContain("q=abc"));
  expect(screen.getByRole("status").textContent).toBe("?level=error&q=abc");
});
