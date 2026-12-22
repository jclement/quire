// The buffer is what read mode renders, so whether it follows the server is
// a user-visible correctness question, not an implementation detail. Two
// bugs have already lived here: a toggled checkbox that updated the file but
// not the view, and an edit made outside the app never reaching an open page.
//
// The rule under test: adopt the server's version when there is nothing
// unsaved, never when there is.
import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { api, ApiError } from "../api/client.ts";
import { useDocumentSave } from "./useDocumentSave.ts";
import type { Document } from "../api/types.ts";

function docWith(markdown: string, sha: string): Document {
  return {
    path: "notes/x.md",
    type: "note",
    title: "X",
    mtime: "2026-09-01T10:00:00Z",
    sha256: sha,
    tags: [],
    markdown,
    frontmatter: {},
    links: [],
    backlinks: [],
    tasks: [],
  } as unknown as Document;
}

function wrapper({ children }: { children: React.ReactNode }) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

describe("useDocumentSave buffer sync", () => {
  test("a clean buffer follows the server", () => {
    // The external-edit case: vim rewrites the file, SSE refetches it, and
    // the open page must show the new text.
    const { result, rerender } = renderHook(
      ({ doc }) => useDocumentSave("notes/x.md", doc),
      { wrapper, initialProps: { doc: docWith("original\n", "sha-1") } },
    );
    expect(result.current.text).toBe("original\n");

    rerender({ doc: docWith("rewritten by vim\n", "sha-2") });

    expect(result.current.text).toBe("rewritten by vim\n");
  });

  test("unsaved edits are never clobbered", () => {
    const { result, rerender } = renderHook(
      ({ doc }) => useDocumentSave("notes/x.md", doc),
      { wrapper, initialProps: { doc: docWith("original\n", "sha-1") } },
    );

    act(() => result.current.onEditorChange("my unsaved work\n"));
    // A server change arrives while the buffer is dirty.
    rerender({ doc: docWith("someone else's version\n", "sha-2") });

    expect(result.current.text).not.toBe("someone else's version\n");
    expect(result.current.currentText()).toBe("my unsaved work\n");
  });

  test("an unchanged sha is not treated as a server change", () => {
    const { result, rerender } = renderHook(
      ({ doc }) => useDocumentSave("notes/x.md", doc),
      { wrapper, initialProps: { doc: docWith("original\n", "sha-1") } },
    );
    rerender({ doc: docWith("original\n", "sha-1") });
    expect(result.current.text).toBe("original\n");
    expect(result.current.status).toBe("saved");
  });
});

// The strip rewrites the file on the server and hands back the result. Both
// halves have to spare what the owner has typed: a write made over a buffer
// that never reached the server used to replace it.
describe("useDocumentSave around a property edit", () => {
  const putDocument = spyOn(api, "putDocument");
  const getDocument = spyOn(api, "getDocument");
  afterEach(() => {
    putDocument.mockReset();
    getDocument.mockReset();
  });
  const open = () =>
    renderHook(() => useDocumentSave("notes/x.md", docWith("old\n", "sha-1")), {
      wrapper,
    }).result;
  const conflict = new ApiError("CONFLICT", "changed on disk", 409);

  test("a conflict refuses it, and keeps the draft", async () => {
    putDocument.mockRejectedValue(conflict);
    getDocument.mockResolvedValue(docWith("theirs\n", "sha-2"));
    const hook = open();
    act(() => hook.current.onEditorChange("my draft\n"));

    await act(() => expect(hook.current.flush()).rejects.toThrow("choose"));
    // Again, now that the conflict is already showing.
    await act(() => expect(hook.current.flush()).rejects.toThrow("choose"));

    expect(hook.current.status).toBe("conflict");
    expect(hook.current.currentText()).toBe("my draft\n");
  });

  test("a failed save refuses it", async () => {
    putDocument.mockRejectedValue(new Error("offline"));
    getDocument.mockRejectedValue(new Error("offline"));
    const hook = open();
    act(() => hook.current.onEditorChange("my draft\n"));
    await act(() =>
      expect(hook.current.flush()).rejects.toThrow("not be saved"),
    );
  });

  test("it waits for a save already on its way, and the typing since", async () => {
    let finish: (doc: Document) => void = () => {};
    putDocument.mockImplementationOnce(
      () => new Promise((resolve) => (finish = resolve)),
    );
    putDocument.mockResolvedValueOnce(docWith("two\n", "sha-3"));
    const hook = open();
    act(() => hook.current.onEditorChange("one\n"));
    act(() => void hook.current.save());
    act(() => hook.current.onEditorChange("two\n"));
    const flushed = hook.current.flush();
    await act(async () => {
      finish(docWith("one\n", "sha-2"));
      await flushed;
    });
    expect(putDocument.mock.calls.map((call) => call.slice(1))).toEqual([
      ["one\n", "sha-1"],
      ["two\n", "sha-2"],
    ]);
  });

  test("typing during it is kept, under the new frontmatter", async () => {
    const hook = open();
    await act(() => hook.current.flush());
    act(() => hook.current.onEditorChange("old\nand more\n"));
    let loads = true;
    act(() => {
      loads = hook.current.adopt(
        docWith("---\narea: work\n---\nold\n", "sha-2"),
      );
    });
    expect(loads).toBe(false);

    const merged = "---\narea: work\n---\nold\nand more\n";
    putDocument.mockResolvedValueOnce(docWith(merged, "sha-3"));
    await act(() => hook.current.save());
    expect(putDocument.mock.calls[0]).toEqual(["notes/x.md", merged, "sha-2"]);
    expect(hook.current.status).toBe("saved");
  });

  test("typing during it is left to conflict when the body changed too", async () => {
    const hook = open();
    act(() => hook.current.onEditorChange("old\nand more\n"));
    act(() => void hook.current.adopt(docWith("theirs\n", "sha-2")));
    expect(hook.current.currentText()).toBe("old\nand more\n");

    putDocument.mockRejectedValue(conflict);
    getDocument.mockResolvedValue(docWith("theirs\n", "sha-2"));
    await act(() => hook.current.save());
    expect(putDocument.mock.calls[0]).toEqual([
      "notes/x.md",
      "old\nand more\n",
      "sha-1",
    ]);
    expect(hook.current.status).toBe("conflict");
  });

  test("a block typed at the top of the body is not frontmatter", () => {
    const hook = open();
    const body = "---\nimportant\n---\nold\n";
    act(() => hook.current.onBodyChange(body));
    act(
      () =>
        void hook.current.adopt(
          docWith("---\narea: work\n---\nold\n", "sha-2"),
        ),
    );
    expect(hook.current.currentBody()).toBe(body);
    expect(hook.current.currentText()).toBe(`---\narea: work\n---\n${body}`);
    act(() => hook.current.onBodyChange(body + "more\n"));
    expect(hook.current.currentText()).toBe(
      `---\narea: work\n---\n${body}more\n`,
    );
  });

  test("a save that collides with it is sent again, not a conflict", async () => {
    const tagged = "---\narea: work\n---\nold\n";
    const merged = tagged + "more\n";
    let refuse = (_error: Error) => {};
    putDocument.mockImplementationOnce(
      () => new Promise((_, reject) => (refuse = reject)),
    );
    putDocument.mockResolvedValueOnce(docWith(merged, "sha-3"));
    getDocument.mockResolvedValue(docWith(tagged, "sha-2"));
    const hook = open();
    act(() => hook.current.onBodyChange("old\nmore\n"));
    act(() => void hook.current.save());
    act(() => void hook.current.adopt(docWith(tagged, "sha-2")));
    await act(async () => {
      refuse(conflict);
      await hook.current.flush();
    });
    expect(putDocument.mock.calls[1]).toEqual(["notes/x.md", merged, "sha-2"]);
    expect(hook.current.status).toBe("saved");
  });

  test("a refused save that is then sent again counts as saved", async () => {
    const tagged = "---\narea: work\n---\nold\n";
    let refuse = (_error: Error) => {};
    putDocument.mockImplementationOnce(
      () => new Promise((_, reject) => (refuse = reject)),
    );
    putDocument.mockResolvedValueOnce(docWith(tagged + "more\n", "sha-3"));
    getDocument.mockResolvedValue(docWith(tagged, "sha-2"));
    const hook = open();
    act(() => hook.current.onBodyChange("old\nmore\n"));
    const flushed = hook.current.flush();
    await act(async () => {});
    act(() => void hook.current.adopt(docWith(tagged, "sha-2")));
    await act(async () => {
      refuse(conflict);
      await flushed;
    });
    expect(hook.current.status).toBe("saved");
  });

  test("an undo while a save is on its way is saved too", async () => {
    let finish: (doc: Document) => void = () => {};
    putDocument.mockImplementationOnce(
      () => new Promise((resolve) => (finish = resolve)),
    );
    putDocument.mockResolvedValueOnce(docWith("old\n", "sha-3"));
    const hook = open();
    act(() => hook.current.onBodyChange("old\nmore\n"));
    act(() => void hook.current.save());
    act(() => hook.current.onBodyChange("old\n"));
    await act(async () => finish(docWith("old\nmore\n", "sha-2")));
    await act(() => new Promise((resolve) => setTimeout(resolve, 2_200)));
    expect(putDocument.mock.calls[1]).toEqual(["notes/x.md", "old\n", "sha-2"]);
  });

  test("a block that became frontmatter once saved leaves the editor", () => {
    const { result, rerender } = renderHook(
      ({ doc }) => useDocumentSave("notes/x.md", doc),
      { wrapper, initialProps: { doc: docWith("old\n", "sha-1") } },
    );
    rerender({ doc: docWith("---\narea: work\n---\nold\n", "sha-2") });
    expect(result.current.reloads).toBe(1);
    expect(result.current.currentBody()).toBe("old\n");
  });
});

test("undoing back to the saved text loads a version that arrived meanwhile", () => {
  const { result, rerender } = renderHook(
    ({ doc }) => useDocumentSave("notes/x.md", doc),
    { wrapper, initialProps: { doc: docWith("A\n", "sha-1") } },
  );
  act(() => result.current.onBodyChange("A!\n"));
  rerender({ doc: docWith("B\n", "sha-2") });
  expect(result.current.reloads).toBe(0);
  act(() => result.current.onBodyChange("A\n"));
  expect(result.current.reloads).toBe(1);
  expect(result.current.currentBody()).toBe("B\n");
});
