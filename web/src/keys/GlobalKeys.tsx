// The one global keydown listener. Single-key commands fire only when focus is
// outside inputs/contenteditable/CodeMirror; Cmd/Ctrl+K works everywhere.
// Renders nothing — mount once inside the router so navigation works.
import { useNavigate } from "@tanstack/react-router";
import { useEffect } from "react";
import { todayISO } from "../lib/dates.ts";
import { installPrintListeners, printPage } from "../lib/printing.ts";
import { listMovement } from "./listMovement.ts";
import { useUi } from "./UiContext.tsx";

/** How long a `g` chord waits for its second key. */
const CHORD_TIMEOUT_MS = 1_500;

/** Where each `g <key>` chord goes. */
const GO_CHORDS: Record<string, string> = {
  t: "/today",
  i: "/inbox",
  u: "/tasks/upcoming",
  n: "/browse/note",
  p: "/browse/project",
};

function isEditableTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  const tag = target.tagName;
  return (
    tag === "INPUT" ||
    tag === "TEXTAREA" ||
    tag === "SELECT" ||
    target.closest(".cm-editor") !== null
  );
}

export function GlobalKeys() {
  const navigate = useNavigate();
  const {
    overlays,
    setOverlay,
    newDocType,
    setNewDocType,
    shareDocPath,
    setShareDocPath,
    renameDocPath,
    setRenameDocPath,
    deleteDocPath,
    setDeleteDocPath,
    listNavRef,
    escapeStackRef,
    keyActionsRef,
  } = useUi();

  // A print started from the browser's own UI (File ▸ Print, iOS's share
  // sheet) never passes through ⌘P or the palette; the window events are the
  // backstop that at least gets read mode and the light palette.
  useEffect(() => installPrintListeners(), []);

  useEffect(() => {
    let chordPending = false;
    let chordTimer: ReturnType<typeof setTimeout> | undefined;

    const goTo = (path: string) => void navigate({ to: path });

    const handleChord = (key: string): boolean => {
      if (key in GO_CHORDS) goTo(GO_CHORDS[key]!);
      else if (key === "d") goTo(`/daily/${todayISO()}`);
      else return false;
      return true;
    };

    const handleSingleKey = (event: KeyboardEvent): boolean => {
      // The active list's own item keys first: the inbox rebinds `s`.
      const listKey = listNavRef.current?.keys?.[event.key];
      if (listKey) {
        listKey();
        return true;
      }
      const delta = listMovement(event.key, listNavRef.current);
      if (delta !== null) {
        listNavRef.current?.move(delta);
        return true;
      }
      switch (event.key) {
        case "g":
          chordPending = true;
          clearTimeout(chordTimer);
          chordTimer = setTimeout(
            () => (chordPending = false),
            CHORD_TIMEOUT_MS,
          );
          return true;
        case "?":
          setOverlay("keymap", true);
          return true;
        case "/":
          goTo("/search");
          // Focus after navigation renders; covers the already-on-/search case
          // (the input also autofocuses on mount).
          setTimeout(() => {
            document.getElementById("global-search-input")?.focus();
          }, 50);
          return true;
        case "c":
          setOverlay("capture", true);
          return true;
        case "Enter":
          if (!listNavRef.current) return false;
          listNavRef.current.open();
          return true;
        case "x":
          if (!listNavRef.current?.toggle) return false;
          listNavRef.current.toggle();
          return true;
        case "s":
          if (!listNavRef.current?.snooze) return false;
          listNavRef.current.snooze();
          return true;
        case "Escape": {
          const handler = escapeStackRef.current.at(-1);
          if (!handler) return false;
          handler();
          return true;
        }
        default: {
          const action = keyActionsRef.current.get(event.key);
          if (!action) return false;
          action();
          return true;
        }
      }
    };

    /** Cmd/Ctrl combos that work even while typing (palette excluded). */
    const handleModKey = (event: KeyboardEvent): boolean => {
      switch (event.key) {
        case "[":
          window.history.back();
          return true;
        case "]":
          window.history.forward();
          return true;
        case "p":
          // Taken over from the browser so the page can be prepared first —
          // dropped to read mode, diagrams re-rendered light. `beforeprint`
          // alone is too late for anything asynchronous (lib/printing.ts).
          void printPage();
          return true;
        default: {
          // Page-registered combos like "mod+e" (view cycling on documents).
          const action = keyActionsRef.current.get(
            `mod+${event.key.toLowerCase()}`,
          );
          if (!action) return false;
          action();
          return true;
        }
      }
    };

    const onKeyDown = (event: KeyboardEvent) => {
      const modified = event.metaKey || event.ctrlKey || event.altKey;
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        setOverlay("palette", !overlays.palette);
        return;
      }
      // Overlays own their keyboard handling while open. Escape here is the
      // fallback for overlays holding no focus (e.g. the keymap sheet) — when
      // focus IS inside a modal, its own handler stops propagation first.
      const overlayOpen =
        overlays.palette ||
        overlays.capture ||
        overlays.keymap ||
        overlays.markdownHelp ||
        newDocType !== null ||
        shareDocPath !== null ||
        renameDocPath !== null ||
        deleteDocPath !== null;
      if (overlayOpen) {
        if (event.key === "Escape") {
          setOverlay("palette", false);
          setOverlay("capture", false);
          setOverlay("keymap", false);
          setOverlay("markdownHelp", false);
          setNewDocType(null);
          setShareDocPath(null);
          setRenameDocPath(null);
          setDeleteDocPath(null);
        }
        return;
      }
      // Mod combos (history, Cmd+E) run even from inside the editor.
      if ((event.metaKey || event.ctrlKey) && !event.altKey) {
        if (handleModKey(event)) {
          event.preventDefault();
          return;
        }
      }
      if (modified || isEditableTarget(event.target)) return;

      if (chordPending && event.key !== "g") {
        chordPending = false;
        clearTimeout(chordTimer);
        if (handleChord(event.key)) event.preventDefault();
        return;
      }
      if (handleSingleKey(event)) event.preventDefault();
    };

    window.addEventListener("keydown", onKeyDown);
    return () => {
      clearTimeout(chordTimer);
      window.removeEventListener("keydown", onKeyDown);
    };
  }, [
    navigate,
    overlays,
    setOverlay,
    newDocType,
    setNewDocType,
    shareDocPath,
    setShareDocPath,
    renameDocPath,
    setRenameDocPath,
    deleteDocPath,
    setDeleteDocPath,
    listNavRef,
    escapeStackRef,
    keyActionsRef,
  ]);

  return null;
}
