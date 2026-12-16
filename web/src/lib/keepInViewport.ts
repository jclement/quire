// Popovers hang off their trigger (absolute, left- or right-aligned), which
// on a 390px phone can put half of one past the screen edge when the
// trigger sits on the far side. useKeepInViewport nudges a popover back
// sideways after it lays out, by exactly the overflow.
import { useLayoutEffect, type RefObject } from "react";

/** Clearance kept between a popover and the screen edge, in px. */
const EDGE_MARGIN_PX = 8;

/**
 * How far to move a box sideways so it sits inside [margin, width - margin]:
 * negative to the left, positive to the right, 0 when it already fits. A
 * box wider than the screen is pinned to the left edge.
 */
export function viewportShift(
  left: number,
  right: number,
  viewportWidth: number,
  margin = EDGE_MARGIN_PX,
): number {
  if (left < margin) return margin - left;
  const over = right - (viewportWidth - margin);
  if (over <= 0) return 0;
  return -Math.min(over, left - margin);
}

/** Shifts the element by viewportShift once it has laid out. */
export function useKeepInViewport(ref: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    const element = ref.current;
    if (!element) return;
    const rect = element.getBoundingClientRect();
    const shift = viewportShift(rect.left, rect.right, window.innerWidth);
    if (shift !== 0) element.style.translate = `${shift}px 0`;
  }, [ref]);
}
