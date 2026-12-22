// Autosave state machine for the editor, and the buffer both editor and read
// mode render. One PUT per burst: every change arms a 2s idle timer; Cmd+S /
// Cmd+Enter / blur flush immediately; concurrent requests are single-flighted
// with a queued re-save. Every write carries base_sha256 — a 409 freezes
// autosave and surfaces the conflict for an explicit keep-mine / take-disk
// decision (no auto-merge, per DESIGN.md).
import { useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, isConflictError } from "../api/client.ts";
import { queryKeys } from "../api/queries.ts";
import type { Document } from "../api/types.ts";
import { splitFrontmatter } from "../lib/frontmatter.ts";

const IDLE_SAVE_MS = 2_000;

export type SaveStatus = "saved" | "dirty" | "saving" | "conflict" | "error";

export interface DocumentSave {
  status: SaveStatus;
  /** The server's version of the file when a 409 hit; null otherwise. */
  conflictDoc: Document | null;
  errorMessage: string | null;
  /** Replaces the whole buffer, frontmatter included. */
  onEditorChange: (text: string) => void;
  /** Wire to the editor's onChange: it holds the body, never the frontmatter. */
  onBodyChange: (body: string) => void;
  /** What the editor holds, or should load. */
  currentBody: () => string;
  /** Goes up when an open editor must load the server's version. */
  reloads: number;
  /** Flush now (Cmd+S, blur, exiting edit mode). */
  save: () => Promise<void>;
  /**
   * save, for a caller about to have the server rewrite the file: waits for
   * the buffer to be on the server, and rejects when it cannot be.
   */
  flush: () => Promise<void>;
  /** Conflict: overwrite the disk version with the editor's text. */
  keepMine: () => Promise<void>;
  /** Conflict: adopt the disk version; returns its text for the editor. */
  takeDisk: () => string | null;
  /**
   * The current buffer: what read mode renders and what the next save sends.
   * While nothing is unsaved this IS the server's version, so a file changed
   * underneath — a task toggle, or vim in another window — shows up without
   * any syncing step.
   */
  text: string;
  /** Latest buffer text, readable from callbacks without a stale closure. */
  currentText: () => string;
  /**
   * Takes the server's version as the saved state — after a write made
   * outside the editor buffer (the properties strip) that the editor is
   * about to load. False when the buffer holds typing the write did not
   * include: that is kept, still to be saved, and the editor must not load.
   */
  adopt: (doc: Document) => boolean;
}

export function useDocumentSave(path: string, doc: Document): DocumentSave {
  const queryClient = useQueryClient();
  const [status, setStatus] = useState<SaveStatus>("saved");
  const [conflictDoc, setConflictDoc] = useState<Document | null>(null);
  const [errorMessage, setErrorMessage] = useState<string | null>(null);
  // publishedText only matters while the buffer is dirty; see `text` below.
  const [publishedText, setPublishedText] = useState(doc.markdown);

  const [reloads, setReloads] = useState(0);
  const docRef = useRef(doc);
  docRef.current = doc;

  const textRef = useRef(doc.markdown);
  // The frontmatter that was split off when the editor last loaded. Splitting
  // the buffer afresh would take a "---" block typed at the top of the body
  // for frontmatter, and drop or double it.
  const headRef = useRef(splitFrontmatter(doc.markdown).head);
  const savedTextRef = useRef(doc.markdown);
  const baseShaRef = useRef(doc.sha256);
  const inFlightRef = useRef<Promise<boolean> | null>(null);
  const queuedRef = useRef(false);
  const conflictRef = useRef(false);
  const idleTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(
    undefined,
  );

  // "saved" is precisely the state where the buffer matches the last write
  // with nothing in flight or conflicted.
  const clean = status === "saved";

  // While the buffer is clean it *is* the server's version — derived, not a
  // copy kept in sync. The previous design stored a copy and refreshed it
  // with a render-phase setState; that update was silently lost on a later
  // render, so an edit made outside the app (or a task toggle) refetched
  // correctly and still showed the old text on screen. Deriving makes the
  // invariant structural: there is no second copy to go stale.
  const text = clean ? doc.markdown : publishedText;

  // The save machinery works from refs so typing does not re-render. Point
  // them at the server's version whenever the buffer is clean, so the next
  // write carries the right base sha.
  useEffect(() => {
    if (!clean) return;
    textRef.current = doc.markdown;
    const { head } = splitFrontmatter(doc.markdown);
    // An open editor holds everything after the old one, so it has to load
    // the body again, or its next change would write the difference twice.
    if (head !== headRef.current) setReloads((count) => count + 1);
    headRef.current = head;
    savedTextRef.current = doc.markdown;
    baseShaRef.current = doc.sha256;
    setPublishedText(doc.markdown);
  }, [clean, doc.markdown, doc.sha256]);

  useEffect(() => () => clearTimeout(idleTimerRef.current), []);

  // The buffer is back to what was last saved. If the server has moved on
  // since, the editor skipped that version while it had unsaved text, and
  // must load it now or its next save would replace it unseen.
  const settle = useCallback(() => {
    setStatus("saved");
    if (docRef.current.sha256 !== baseShaRef.current) {
      setReloads((count) => count + 1);
    }
  }, []);

  // Resolves true once the buffer, as it was at the call, is on the server.
  const doSave = useCallback(
    async (overrideSha?: string): Promise<boolean> => {
      if (inFlightRef.current) {
        queuedRef.current = true;
        return false;
      }
      // A 409 freezes saving until the user chooses. onEditorChange already
      // respects that, but blur and Cmd+S reach here directly — and clicking
      // "Keep mine" blurs the editor, so without this the resolution was
      // immediately preceded by an ordinary save carrying the same stale
      // base sha, which conflicted again and swallowed the choice. Only an
      // explicit override (keepMine/takeDisk) may write during a conflict.
      if (conflictRef.current && !overrideSha) return false;
      const text = textRef.current;
      if (text === savedTextRef.current && !overrideSha) {
        settle();
        return true;
      }
      let finish: (landed: boolean) => void = () => {};
      inFlightRef.current = new Promise((resolve) => {
        finish = resolve;
      });
      let landed = false;
      let resend = false;
      const base = overrideSha ?? baseShaRef.current;
      setStatus("saving");
      try {
        const saved = await api.putDocument(path, text, base);
        landed = true;
        baseShaRef.current = saved.sha256;
        savedTextRef.current = text;
        conflictRef.current = false;
        setConflictDoc(null);
        queryClient.setQueryData(queryKeys.document(path), saved);
        setStatus(textRef.current === text ? "saved" : "dirty");
      } catch (error) {
        // Before believing a failure, ask the server what it holds. A
        // response lost in transit (a tunnel hiccup) leaves the write
        // applied with the client none the wiser; its retry then carries
        // the old base sha and "conflicts" with its own save. Left there,
        // read mode keeps showing this buffer and ignores every refetch —
        // task toggles hit the disk and never appear. If the server has
        // exactly this text, the save landed and nothing is wrong.
        const server = await api.getDocument(path).catch(() => null);
        if (server && server.markdown === text) {
          landed = true;
          baseShaRef.current = server.sha256;
          savedTextRef.current = text;
          conflictRef.current = false;
          setConflictDoc(null);
          setErrorMessage(null);
          queryClient.setQueryData(queryKeys.document(path), server);
          setStatus(textRef.current === text ? "saved" : "dirty");
        } else if (
          isConflictError(error) &&
          base !== baseShaRef.current &&
          server?.sha256 === baseShaRef.current
        ) {
          // What it collided with was adopted while it was on its way.
          resend = true;
          setStatus("dirty");
        } else if (isConflictError(error)) {
          conflictRef.current = true;
          queuedRef.current = false;
          setConflictDoc(server);
          setStatus("conflict");
        } else {
          setErrorMessage(
            error instanceof Error ? error.message : "Save failed",
          );
          setStatus("error");
        }
      } finally {
        inFlightRef.current = null;
        if (queuedRef.current && !conflictRef.current) {
          queuedRef.current = false;
          void doSave();
        }
        finish(landed);
      }
      return resend ? doSave() : landed;
    },
    [path, queryClient, settle],
  );

  const onEditorChange = useCallback(
    (text: string) => {
      textRef.current = text;
      if (conflictRef.current) return; // Frozen until the user resolves.
      // Typed back to exactly what is saved (or adopted from the server):
      // nothing to write, and the label should say so.
      // With a save on its way that is about to stop being true.
      if (text === savedTextRef.current && !inFlightRef.current) {
        clearTimeout(idleTimerRef.current);
        settle();
        return;
      }
      setStatus((current) => (current === "saving" ? current : "dirty"));
      clearTimeout(idleTimerRef.current);
      idleTimerRef.current = setTimeout(() => void doSave(), IDLE_SAVE_MS);
    },
    [doSave, settle],
  );

  const onBodyChange = useCallback(
    (body: string) => onEditorChange(headRef.current + body),
    [onEditorChange],
  );
  const currentBody = useCallback(
    () => textRef.current.slice(headRef.current.length),
    [],
  );

  const save = useCallback(async () => {
    clearTimeout(idleTimerRef.current);
    // Publish the buffer for read mode now rather than after the round-trip;
    // per-keystroke setState would re-render the whole page for nothing.
    setPublishedText(textRef.current);
    await doSave();
  }, [doSave]);

  const flush = useCallback(async () => {
    clearTimeout(idleTimerRef.current);
    setPublishedText(textRef.current);
    do {
      while (inFlightRef.current) await inFlightRef.current;
      if (await doSave()) return;
      // Not saved, but being sent again.
    } while (inFlightRef.current);
    throw new Error(
      conflictRef.current
        ? "This file changed on disk — choose which version to keep, then try again."
        : "Your latest edits could not be saved, so nothing else was changed.",
    );
  }, [doSave]);

  const keepMine = useCallback(async () => {
    const server =
      conflictDoc ?? (await api.getDocument(path).catch(() => null));
    if (!server) return;
    conflictRef.current = false;
    await doSave(server.sha256);
  }, [conflictDoc, doSave, path]);

  const takeDisk = useCallback((): string | null => {
    if (!conflictDoc) return null;
    textRef.current = conflictDoc.markdown;
    headRef.current = splitFrontmatter(conflictDoc.markdown).head;
    savedTextRef.current = conflictDoc.markdown;
    baseShaRef.current = conflictDoc.sha256;
    conflictRef.current = false;
    queryClient.setQueryData(queryKeys.document(path), conflictDoc);
    setConflictDoc(null);
    setPublishedText(conflictDoc.markdown);
    setStatus("saved");
    return conflictDoc.markdown;
  }, [conflictDoc, path, queryClient]);

  const currentText = useCallback(() => textRef.current, []);

  const adopt = useCallback(
    (next: Document): boolean => {
      if (textRef.current !== savedTextRef.current) {
        // Typed while the write was on its way. The strip changes only
        // frontmatter, so the typing goes under the new frontmatter; if the
        // body changed as well, leave the buffer alone and let its next save
        // conflict, so the owner decides.
        const server = splitFrontmatter(next.markdown);
        const head = headRef.current.length;
        if (server.body !== savedTextRef.current.slice(head)) return false;
        const body = textRef.current.slice(head);
        headRef.current = server.head;
        savedTextRef.current = next.markdown;
        baseShaRef.current = next.sha256;
        conflictRef.current = false;
        setConflictDoc(null);
        setErrorMessage(null);
        queryClient.setQueryData(queryKeys.document(path), next);
        onEditorChange(server.head + body);
        setPublishedText(textRef.current);
        return false;
      }
      clearTimeout(idleTimerRef.current);
      textRef.current = next.markdown;
      headRef.current = splitFrontmatter(next.markdown).head;
      savedTextRef.current = next.markdown;
      baseShaRef.current = next.sha256;
      conflictRef.current = false;
      queuedRef.current = false;
      setConflictDoc(null);
      setErrorMessage(null);
      setPublishedText(next.markdown);
      queryClient.setQueryData(queryKeys.document(path), next);
      setStatus("saved");
      return true;
    },
    [onEditorChange, path, queryClient],
  );

  return {
    status,
    conflictDoc,
    errorMessage,
    onEditorChange,
    onBodyChange,
    currentBody,
    reloads,
    save,
    flush,
    keepMine,
    takeDisk,
    text,
    currentText,
    adopt,
  };
}
