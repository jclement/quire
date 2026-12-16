// viewportShift keeps a popover on a phone's screen; these pin the edges.
import { describe, expect, test } from "bun:test";
import { viewportShift } from "./keepInViewport.ts";

describe("viewportShift", () => {
  test("a popover that fits stays put", () => {
    expect(viewportShift(20, 228, 390)).toBe(0);
  });

  test("one past the right edge moves left by the overflow", () => {
    // A 208px picker opening from a chip at x=300 on a 390px screen.
    expect(viewportShift(300, 508, 390)).toBe(-126);
  });

  test("one past the left edge moves right", () => {
    expect(viewportShift(-30, 162, 390)).toBe(38);
  });

  test("one wider than the screen is pinned to the left margin", () => {
    expect(viewportShift(100, 600, 390)).toBe(-92);
  });
});
