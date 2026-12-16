// The tab bar hides while the keyboard is up; these pin which focused
// elements count as "the keyboard is up", so a checkbox tap never makes the
// bar flicker and the editor always counts.
import { describe, expect, test } from "bun:test";
import { isTypingTarget } from "./typingFocus.ts";

function input(type: string, readOnly = false): HTMLInputElement {
  const element = document.createElement("input");
  element.type = type;
  element.readOnly = readOnly;
  return element;
}

describe("isTypingTarget", () => {
  test("text-like inputs and textareas raise the keyboard", () => {
    expect(isTypingTarget(input("text"))).toBe(true);
    expect(isTypingTarget(input("search"))).toBe(true);
    expect(isTypingTarget(input("date"))).toBe(true);
    expect(isTypingTarget(document.createElement("textarea"))).toBe(true);
  });

  test("toggles, buttons and file pickers do not", () => {
    expect(isTypingTarget(input("checkbox"))).toBe(false);
    expect(isTypingTarget(input("file"))).toBe(false);
    expect(isTypingTarget(document.createElement("button"))).toBe(false);
    expect(isTypingTarget(null)).toBe(false);
  });

  test("read-only fields do not", () => {
    expect(isTypingTarget(input("text", true))).toBe(false);
  });

  test("the editor's contenteditable surface does", () => {
    const editor = document.createElement("div");
    editor.contentEditable = "true";
    document.body.append(editor);
    expect(isTypingTarget(editor)).toBe(true);
    editor.remove();
  });
});
