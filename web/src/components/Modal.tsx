// Shared overlay chrome for the palette, quick capture, dialogs, and the keymap
// sheet. Handles backdrop click + Escape, scroll locking, and the house
// responsive behavior: full-screen/bottom-sheet on mobile, centered (or
// top-anchored) panel on desktop.
import { useEffect, type ReactNode } from "react";
import { useKeyboardInset } from "../lib/keyboard.ts";

export type ModalVariant = "center" | "sheet" | "palette" | "help";

interface ModalProps {
  open: boolean;
  onClose: () => void;
  variant: ModalVariant;
  label: string;
  children: ReactNode;
}

/** A bottom sheet on a phone, a centred panel from md: up. The sheet rides
 * on top of the iOS keyboard (--keyboard-inset, from lib/keyboard.ts):
 * iOS leaves bottom: 0 behind the keyboard, which would hide the very input
 * the sheet opened for. It never grows past the space above the keyboard. */
const SHEET =
  "absolute inset-x-0 bottom-[var(--keyboard-inset,0px)] overflow-y-auto overscroll-contain rounded-t-lg pb-[env(safe-area-inset-bottom)] " +
  "md:relative md:inset-auto md:mx-auto md:w-full md:overflow-visible md:rounded-lg md:pb-0";

/** The tallest a sheet may be on a phone: what is left above the keyboard,
 * below the status bar. */
const SHEET_MAX_HEIGHT =
  "max-h-[calc(100dvh-var(--keyboard-inset,0px)-env(safe-area-inset-top))] md:max-h-none";

/** Panel geometry per variant: mobile-first, desktop refinements behind md:.
 * Panels stay *positioned* at every size (md:relative, never md:static) so
 * they paint above the absolutely-positioned backdrop — a static panel would
 * sit underneath it and never receive clicks. */
const PANEL_CLASSES: Record<ModalVariant, string> = {
  center: `${SHEET} ${SHEET_MAX_HEIGHT} md:mt-[20vh] md:max-w-md`,
  sheet: `${SHEET} ${SHEET_MAX_HEIGHT} md:mt-[20vh] md:max-w-md`,
  // Full screen on a phone, so it clears the status bar and the home
  // indicator itself.
  palette:
    "absolute inset-0 flex flex-col pt-[env(safe-area-inset-top)] pb-[max(var(--keyboard-inset,0px),env(safe-area-inset-bottom))] " +
    "md:relative md:inset-auto md:mx-auto md:mt-[12vh] md:h-auto md:max-h-[60vh] md:w-full md:max-w-xl md:rounded-lg md:p-0",
  // Reference content: a tall sheet on mobile, a wide two-column panel on
  // desktop where the syntax/meaning pairs can sit side by side.
  help: `${SHEET} max-h-[min(90vh,calc(100dvh-var(--keyboard-inset,0px)-env(safe-area-inset-top)))] md:mt-[8vh] md:max-w-3xl`,
};

export function Modal({ open, onClose, variant, label, children }: ModalProps) {
  // Subscribing starts the keyboard measurement that --keyboard-inset needs.
  useKeyboardInset();
  // Lock page scroll while any overlay is up.
  useEffect(() => {
    if (!open) return;
    const previous = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    return () => {
      document.body.style.overflow = previous;
    };
  }, [open]);

  if (!open) return null;

  return (
    <div
      // Overlays never print: an open palette or dialog would otherwise cover
      // the first page (the palette closes on pick, but not before the print
      // it just triggered starts preparing).
      className="fixed inset-0 z-50 print:hidden"
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <div
        className="absolute inset-0 bg-black/40"
        aria-hidden="true"
        onClick={onClose}
      />
      <div
        role="dialog"
        aria-modal="true"
        aria-label={label}
        className={`border border-border bg-raised shadow-xl ${PANEL_CLASSES[variant]}`}
      >
        {children}
      </div>
    </div>
  );
}
