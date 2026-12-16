// A task ticked on one page must not stay unticked on another: every page
// that renders tasks has to be in the invalidation set.
import { describe, expect, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { invalidateTaskCaches } from "./queries.ts";

describe("invalidateTaskCaches", () => {
  test("reaches the weekly review and the journal", () => {
    const client = new QueryClient();
    const invalidated: unknown[] = [];
    client.invalidateQueries = ((filters: { queryKey: unknown }) => {
      invalidated.push(filters.queryKey);
      return Promise.resolve();
    }) as QueryClient["invalidateQueries"];
    invalidateTaskCaches(client);
    expect(invalidated).toContainEqual(["weekly"]);
    expect(invalidated).toContainEqual(["journal"]);
    expect(invalidated).toContainEqual(["tasks"]);
  });
});
