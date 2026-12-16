// Reactive media queries for behaviour CSS cannot express on its own: what a
// tap should do differs between a phone and a desktop, not just how it looks.
// Built on useSyncExternalStore so a rotation or an attached keyboard updates
// every reader in the same render.
import { useSyncExternalStore } from "react";

/** A primary pointer that cannot hover and is not precise: a finger. */
export const TOUCH_QUERY = "(hover: none) and (pointer: coarse)";

/** True while `query` matches; false where matchMedia is unavailable. */
export function useMediaQuery(query: string): boolean {
  return useSyncExternalStore(
    (onChange) => {
      if (typeof window.matchMedia !== "function") return () => {};
      const media = window.matchMedia(query);
      media.addEventListener("change", onChange);
      return () => media.removeEventListener("change", onChange);
    },
    () =>
      typeof window.matchMedia === "function" &&
      window.matchMedia(query).matches,
  );
}
