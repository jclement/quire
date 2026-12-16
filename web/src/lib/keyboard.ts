// The iOS soft keyboard, measured. iOS does not shrink the layout viewport
// when the keyboard opens: fixed elements anchored to bottom: 0 stay where
// they were, behind the keyboard, and only window.visualViewport shrinks.
// This publishes how much of the layout viewport the keyboard covers, as
// state for React and as the --keyboard-inset CSS variable for anything
// pinned to the bottom (bottom sheets lift by it).
import { useSyncExternalStore } from "react";

/** Below this the difference is browser chrome settling, not a keyboard. */
const KEYBOARD_MIN_PX = 80;

/** Zoom shrinks the visual viewport too; past this scale it is a pinch. */
const ZOOMED_SCALE = 1.01;

/**
 * How many pixels at the bottom of the layout viewport the keyboard hides:
 * the layout height less the bottom edge of the visual viewport. Zero while
 * zoomed (that shrinkage is the user's pinch) or for small differences.
 */
export function keyboardInset(
  layoutHeight: number,
  visual: { height: number; offsetTop: number; scale: number },
): number {
  if (visual.scale > ZOOMED_SCALE) return 0;
  const hidden = Math.round(layoutHeight - visual.offsetTop - visual.height);
  return hidden >= KEYBOARD_MIN_PX ? hidden : 0;
}

let current = 0;
const listeners = new Set<() => void>();

function measure() {
  const visual = window.visualViewport;
  const next = visual ? keyboardInset(window.innerHeight, visual) : 0;
  if (next === current) return;
  current = next;
  document.documentElement.style.setProperty("--keyboard-inset", `${next}px`);
  for (const listener of listeners) listener();
}

let watching = false;

/** Starts measuring, once per page; safe to call from every reader. */
function watch() {
  if (watching || !window.visualViewport) return;
  watching = true;
  window.visualViewport.addEventListener("resize", measure);
  window.visualViewport.addEventListener("scroll", measure);
  measure();
}

/** The keyboard's height over the layout viewport in px; 0 when closed. */
export function useKeyboardInset(): number {
  return useSyncExternalStore(
    (onChange) => {
      watch();
      listeners.add(onChange);
      return () => listeners.delete(onChange);
    },
    () => current,
  );
}
