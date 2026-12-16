// keyboardInset decides when the tab bar hides and how far bottom sheets
// lift; a wrong zero leaves a sheet's input under the iOS keyboard, a wrong
// non-zero hides the tab bar for no reason.
import { describe, expect, test } from "bun:test";
import { keyboardInset } from "./keyboard.ts";

describe("keyboardInset", () => {
  test("no keyboard: the visual viewport fills the layout viewport", () => {
    expect(keyboardInset(844, { height: 844, offsetTop: 0, scale: 1 })).toBe(
      0,
    );
  });

  test("keyboard up: the hidden strip at the bottom", () => {
    expect(keyboardInset(844, { height: 508, offsetTop: 0, scale: 1 })).toBe(
      336,
    );
  });

  test("a visual viewport scrolled down hides less of the bottom", () => {
    expect(keyboardInset(844, { height: 508, offsetTop: 100, scale: 1 })).toBe(
      236,
    );
  });

  test("a pinch-zoom is not a keyboard", () => {
    expect(keyboardInset(844, { height: 422, offsetTop: 0, scale: 2 })).toBe(
      0,
    );
  });

  test("browser chrome settling by a few pixels is not a keyboard", () => {
    expect(keyboardInset(844, { height: 800, offsetTop: 0, scale: 1 })).toBe(
      0,
    );
  });
});
