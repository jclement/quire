// The iOS status bar takes its colour from theme-color, and it has to match
// the header. With the OS in light mode and quire set to Dark by hand, the
// bar used to stay white over a dark header.
import { describe, expect, test } from "bun:test";
import { THEME_COLOR, colorSchemeFor, themeColorFor } from "./theme.ts";

const LIGHT = "(prefers-color-scheme: light)";
const DARK = "(prefers-color-scheme: dark)";

describe("themeColorFor", () => {
  test("following the OS, each meta keeps its own scheme's colour", () => {
    expect(themeColorFor("system", LIGHT)).toBe(THEME_COLOR.light);
    expect(themeColorFor("system", DARK)).toBe(THEME_COLOR.dark);
  });

  test("a manual choice wins, whichever meta the OS picks", () => {
    expect(themeColorFor("dark", LIGHT)).toBe(THEME_COLOR.dark);
    expect(themeColorFor("dark", DARK)).toBe(THEME_COLOR.dark);
    expect(themeColorFor("light", DARK)).toBe(THEME_COLOR.light);
  });
});

describe("colorSchemeFor", () => {
  test("native widgets follow a manual choice too", () => {
    expect(colorSchemeFor("system")).toBe("light dark");
    expect(colorSchemeFor("dark")).toBe("dark");
    expect(colorSchemeFor("light")).toBe("light");
  });
});
