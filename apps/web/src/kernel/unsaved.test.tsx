// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { useState } from "react";
import { afterEach, expect, it } from "vitest";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createMemoryRouter, Link, RouterProvider, useNavigate } from "react-router";
import { useLeaveGuard, useUnsaved } from "./unsaved";

afterEach(cleanup);

function Form() {
  const [name, setName] = useState("");
  const [saves, setSaves] = useState(0);
  const navigate = useNavigate();
  const guard = useLeaveGuard(useUnsaved({ name }, saves));
  return (
    <>
      <input aria-label="Name" value={name} onChange={(e) => setName(e.target.value)} />
      <button onClick={() => setSaves(saves + 1)}>Save</button>
      <button onClick={() => guard.leave(() => navigate("/other"))}>Save and close</button>
      <Link to="/other">Leave</Link>
      {guard.dialog}
    </>
  );
}

const open = () => {
  const router = createMemoryRouter([{ path: "/", element: <Form /> }, { path: "/other", element: <p>Other page</p> }]);
  render(<RouterProvider router={router} />);
  return userEvent.setup();
};

it("asks before unsaved input is lost, and leaves on Discard", async () => {
  const user = open();
  await user.type(screen.getByLabelText("Name"), "x");
  await user.click(screen.getByText("Leave"));
  expect(screen.queryByText("Other page")).toBeNull();
  await user.click(await screen.findByRole("button", { name: "Discard" }));
  expect(await screen.findByText("Other page")).toBeTruthy();
});

it("does not ask when nothing changed, after a save, or for the save's own navigation", async () => {
  let user = open();
  await user.type(screen.getByLabelText("Name"), "x");
  await user.click(screen.getByText("Save"));
  await user.click(screen.getByText("Leave"));
  expect(await screen.findByText("Other page")).toBeTruthy();
  cleanup();
  user = open();
  await user.type(screen.getByLabelText("Name"), "x");
  await user.click(screen.getByText("Save and close"));
  expect(await screen.findByText("Other page")).toBeTruthy();
});
