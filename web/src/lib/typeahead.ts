// Keyboard choice in a typeahead popover: the rows are the matches, then a
// "Create …" row when the typed text names nothing yet. Enter takes the
// highlighted row, which starts on the first — so an existing match wins
// over creating a near-duplicate ("pro" picks the tag "project"); the
// arrows reach Create when that is what was meant. The highlight returns to
// the top whenever the typed text changes, since the rows under it did.
import { useState } from "react";

/** One row of a typeahead: an existing item, or the create row. */
export type TypeaheadRow<T> = { kind: "match"; item: T } | { kind: "create" };

/** The rows in display order: matches first, create last. */
export function typeaheadRows<T>(
  matches: T[],
  canCreate: boolean,
): TypeaheadRow<T>[] {
  const rows: TypeaheadRow<T>[] = matches.map((item) => ({
    kind: "match",
    item,
  }));
  if (canCreate) rows.push({ kind: "create" });
  return rows;
}

/** The highlight after an arrow press, clamped to the rows. */
export function moveHighlight(
  current: number,
  delta: number,
  count: number,
): number {
  if (count === 0) return 0;
  return Math.min(count - 1, Math.max(0, current + delta));
}

export interface Typeahead {
  /** Index of the highlighted row. */
  active: number;
  /** Handles ArrowUp/ArrowDown; returns true when it did. */
  handleArrow: (key: string) => boolean;
}

/** Highlight state for `count` rows, reset whenever `typed` changes. */
export function useTypeahead(typed: string, count: number): Typeahead {
  const [highlight, setHighlight] = useState({ typed, index: 0 });
  const current = highlight.typed === typed ? highlight.index : 0;
  const active = moveHighlight(current, 0, count);
  const handleArrow = (key: string): boolean => {
    const delta = key === "ArrowDown" ? 1 : key === "ArrowUp" ? -1 : 0;
    if (delta === 0) return false;
    setHighlight({ typed, index: moveHighlight(active, delta, count) });
    return true;
  };
  return { active, handleArrow };
}
