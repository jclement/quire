import { afterEach, describe, expect, spyOn, test } from "bun:test";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { api } from "../api/client.ts";
import type { Document } from "../api/types.ts";
import { createNoteCompletion, findLinkNear } from "./completions.ts";

describe("findLinkNear", () => {
  test("picks the occurrence closest to where it was typed", () => {
    const text = "[[Fo]] early, then [[Fo]] here";
    expect(findLinkNear(text, "Fo", 21)).toBe(21);
    expect(findLinkNear(text, "Fo", 0)).toBe(2);
    expect(findLinkNear(text, "Bar", 0)).toBe(-1);
  });
});

describe("Create note completion", () => {
  const views: EditorView[] = [];
  afterEach(() => {
    for (const view of views.splice(0)) view.destroy();
  });

  test("links at once, and survives typing while the note is created", async () => {
    // The offsets used to be applied after the request returned, writing
    // into whatever the owner had typed in the meantime.
    let finish: (doc: Document) => void = () => {};
    const created = new Promise<Document>((resolve) => (finish = resolve));
    const createSpy = spyOn(api, "createDocument").mockReturnValue(created);

    const parent = document.createElement("div");
    document.body.append(parent);
    const doc = "See [[Fo";
    const view = new EditorView({
      state: EditorState.create({ doc, selection: { anchor: doc.length } }),
      parent,
    });
    views.push(view);

    const completion = createNoteCompletion("Fo", undefined);
    const apply = completion.apply as (
      view: EditorView,
      completion: unknown,
      from: number,
      to: number,
    ) => void;
    apply(view, completion, 6, 8);
    expect(view.state.doc.toString()).toBe("See [[Fo]]");

    // Typing continues before the server answers.
    view.dispatch({ changes: { from: 0, insert: "Note: " } });
    finish({ title: "Fo Bar" } as Document);
    await created;
    await Promise.resolve();
    expect(view.state.doc.toString()).toBe("Note: See [[Fo Bar]]");
    createSpy.mockRestore();
  });
});
