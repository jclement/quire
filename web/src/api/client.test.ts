// The client's handling of a connection that never answers: a phone on a
// weak signal used to leave a save or a capture spinning forever, because
// fetch has no time limit of its own.
import { afterEach, describe, expect, test } from "bun:test";
import {
  ApiError,
  REQUEST_TIMEOUT_MS,
  UPLOAD_TIMEOUT_MS,
  request,
  timeoutFor,
} from "./client.ts";

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

describe("timeoutFor", () => {
  test("an ordinary call gets the ordinary limit", () => {
    expect(timeoutFor({ method: "GET" })).toBe(REQUEST_TIMEOUT_MS);
    expect(timeoutFor(undefined)).toBe(REQUEST_TIMEOUT_MS);
  });

  test("an upload gets longer", () => {
    expect(timeoutFor({ method: "POST", body: new FormData() })).toBe(
      UPLOAD_TIMEOUT_MS,
    );
  });
});

describe("request", () => {
  test("every call carries an abort signal", async () => {
    let signal: AbortSignal | null | undefined;
    globalThis.fetch = (async (_path: string, init?: RequestInit) => {
      signal = init?.signal;
      return new Response(JSON.stringify({ data: 1 }), { status: 200 });
    }) as typeof fetch;
    await request("/api/v1/health");
    expect(signal).toBeInstanceOf(AbortSignal);
  });

  test("a call that times out is a TIMEOUT error, not 'unreachable'", async () => {
    globalThis.fetch = (async () => {
      throw new DOMException("timed out", "TimeoutError");
    }) as unknown as typeof fetch;
    const error = await request("/api/v1/health").catch((e: unknown) => e);
    expect(error).toBeInstanceOf(ApiError);
    expect((error as ApiError).code).toBe("TIMEOUT");
  });

  test("a network failure is UNREACHABLE with status 0", async () => {
    globalThis.fetch = (async () => {
      throw new TypeError("Load failed");
    }) as unknown as typeof fetch;
    const error = await request("/api/v1/health").catch((e: unknown) => e);
    expect((error as ApiError).code).toBe("UNREACHABLE");
    expect((error as ApiError).status).toBe(0);
  });
});
