import { describe, expect, test } from "bun:test";
import { listMovement } from "./listMovement.ts";
import type { ListNavHandlers } from "./UiContext.tsx";

function list(active: boolean): ListNavHandlers {
  return { move: () => {}, open: () => {}, isActive: () => active };
}

describe("listMovement", () => {
  test("no list: every key reaches the browser (arrows scroll)", () => {
    for (const key of ["j", "k", "ArrowDown", "ArrowUp"]) {
      expect(listMovement(key, null)).toBeNull();
    }
  });

  test("j/k move any list", () => {
    expect(listMovement("j", list(false))).toBe(1);
    expect(listMovement("k", list(false))).toBe(-1);
  });

  test("arrows scroll until the list is in use, then move it", () => {
    expect(listMovement("ArrowDown", list(false))).toBeNull();
    expect(listMovement("ArrowUp", list(false))).toBeNull();
    expect(listMovement("ArrowDown", list(true))).toBe(1);
    expect(listMovement("ArrowUp", list(true))).toBe(-1);
  });

  test("other keys are not movement", () => {
    expect(listMovement("x", list(true))).toBeNull();
  });
});
