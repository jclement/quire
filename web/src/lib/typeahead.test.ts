import { describe, expect, test } from "bun:test";
import { moveHighlight, typeaheadRows } from "./typeahead.ts";

describe("typeaheadRows", () => {
  test("matches come before the create row, so Enter prefers a match", () => {
    const rows = typeaheadRows(["project"], true);
    expect(rows[0]).toEqual({ kind: "match", item: "project" });
    expect(rows[1]).toEqual({ kind: "create" });
  });

  test("with nothing matching, create is the first row", () => {
    expect(typeaheadRows([], true)).toEqual([{ kind: "create" }]);
    expect(typeaheadRows([], false)).toEqual([]);
  });
});

describe("moveHighlight", () => {
  test("clamps to the rows", () => {
    expect(moveHighlight(0, -1, 3)).toBe(0);
    expect(moveHighlight(1, 1, 3)).toBe(2);
    expect(moveHighlight(2, 1, 3)).toBe(2);
    expect(moveHighlight(5, 0, 2)).toBe(1);
    expect(moveHighlight(0, 1, 0)).toBe(0);
  });
});
