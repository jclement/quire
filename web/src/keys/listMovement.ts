// Which movement keys belong to the active list, and which to the page.
//
// j/k are the list's whenever there is one: they mean nothing else outside
// a text field. The arrows also scroll the page, which is what they must do
// on a document, the journal, or the prose half of Today — so they move the
// list only once the list is in use (a row has focus, because j/k or a click
// put it there). Before this rule the arrows were swallowed on every page,
// list or not, and keyboard scrolling was dead everywhere.
import type { ListNavHandlers } from "./UiContext.tsx";

/** The movement delta the active list should take for `key`, or null when
 * the key is not the list's and must reach the browser untouched. */
export function listMovement(
  key: string,
  list: ListNavHandlers | null,
): number | null {
  if (!list) return null;
  switch (key) {
    case "j":
      return 1;
    case "k":
      return -1;
    case "ArrowDown":
      return list.isActive() ? 1 : null;
    case "ArrowUp":
      return list.isActive() ? -1 : null;
    default:
      return null;
  }
}
