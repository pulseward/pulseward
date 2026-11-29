// SPDX-License-Identifier: AGPL-3.0-only

// @vitest-environment jsdom
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { DurationField, fmtDuration, parseDuration } from "./duration-field";

describe("duration field", () => {
  it("reads seconds and units", () => {
    expect(parseDuration("")).toBeNull();
    expect(parseDuration("90000")).toBe(90000);
    expect(parseDuration("1d")).toBe(86400);
    expect(parseDuration("1h 30m")).toBe(5400);
    expect(parseDuration("2D3s")).toBe(172803);
    expect(parseDuration("1x")).toBeUndefined();
    expect(parseDuration("h")).toBeUndefined();
    expect(fmtDuration(90000)).toBe("1 day 1 hour");
    expect(fmtDuration(61)).toBe("1 minute 1 second");
  });

  it("shows the reading live and keeps the last value on invalid text", async () => {
    let seen: number | null = null;
    function Form() {
      const [v, setV] = useState<number | null>(60);
      seen = v;
      return <DurationField label="Interval" value={v} onValueChange={setV} />;
    }
    render(<Form />);
    const input = screen.getByLabelText("Interval");
    expect(screen.getByText("1 minute")).toBeTruthy();
    await userEvent.clear(input);
    await userEvent.type(input, "90000");
    expect(screen.getByText("1 day 1 hour")).toBeTruthy();
    expect(seen).toBe(90000);
    await userEvent.clear(input);
    await userEvent.type(input, "1d");
    expect(seen).toBe(86400);
    await userEvent.type(input, "x");
    expect(screen.getByText("Enter seconds, or units like 1d 2h 30m 10s")).toBeTruthy();
    expect(seen).toBe(86400);
    await userEvent.tab();
    expect((input as HTMLInputElement).value).toBe("86400");
  });
});
