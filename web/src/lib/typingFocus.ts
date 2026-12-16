// Whether the user is typing: a text field, a textarea or the CodeMirror
// editor (contenteditable) has focus. On a phone that means the soft
// keyboard is up, and chrome pinned to the bottom of the layout viewport
// (the tab bar) would float over the text being typed, so the shell hides it.
import { useEffect, useState } from "react";

/** Input types that raise a keyboard; checkboxes, buttons and the file
 *  picker do not, and hiding the tab bar for them would only flicker. */
const NON_TEXT_INPUTS = new Set([
  "button",
  "checkbox",
  "color",
  "file",
  "hidden",
  "image",
  "radio",
  "range",
  "reset",
  "submit",
]);

/** True when focus on `element` brings up a soft keyboard. */
export function isTypingTarget(element: Element | null): boolean {
  if (!(element instanceof HTMLElement)) return false;
  if (element instanceof HTMLTextAreaElement) return !element.readOnly;
  if (element instanceof HTMLInputElement) {
    return !element.readOnly && !NON_TEXT_INPUTS.has(element.type);
  }
  return element.isContentEditable;
}

/** Tracks isTypingTarget(document.activeElement) as focus moves. */
export function useTypingFocus(): boolean {
  const [typing, setTyping] = useState(() =>
    isTypingTarget(document.activeElement),
  );
  useEffect(() => {
    // focusout fires before the next element takes focus, so read
    // activeElement once the move has settled rather than on the event.
    const update = () =>
      queueMicrotask(() => setTyping(isTypingTarget(document.activeElement)));
    document.addEventListener("focusin", update);
    document.addEventListener("focusout", update);
    return () => {
      document.removeEventListener("focusin", update);
      document.removeEventListener("focusout", update);
    };
  }, []);
  return typing;
}
