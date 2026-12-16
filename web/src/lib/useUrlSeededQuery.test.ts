import { describe, expect, test } from "bun:test";
import { act, renderHook } from "@testing-library/react";
import { useUrlSeededQuery } from "./useUrlSeededQuery.ts";

describe("useUrlSeededQuery", () => {
  test("its own echo from the URL does not reset what is being typed", () => {
    const hook = renderHook(({ q }) => useUrlSeededQuery(q), {
      initialProps: { q: "" },
    });
    act(() => hook.result.current.setQuery("sar"));
    // The page writes ?q=sar after the debounce…
    act(() => hook.result.current.markSynced("sar"));
    // …the user keeps typing while the route echoes it back.
    act(() => hook.result.current.setQuery("sarah"));
    hook.rerender({ q: "sar" });
    expect(hook.result.current.query).toBe("sarah");
  });

  test("an outside navigation to a new ?q= reseeds the field", () => {
    const hook = renderHook(({ q }) => useUrlSeededQuery(q), {
      initialProps: { q: "first" },
    });
    act(() => hook.result.current.setQuery("first draft"));
    hook.rerender({ q: "tag:urgent" });
    expect(hook.result.current.query).toBe("tag:urgent");
  });
});
