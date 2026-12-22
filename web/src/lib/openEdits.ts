// The documents open in an editor, and how to get their unsaved text to the
// server. A dialog that is about to move a document away from under its
// editor asks here first, because leaving the page would drop that text.
const open = new Map<string, () => Promise<void>>();

/** Registers the editor open on path; returns the unregister function. */
export function registerOpenEdits(
  path: string,
  flush: () => Promise<void>,
): () => void {
  open.set(path, flush);
  return () => {
    if (open.get(path) === flush) open.delete(path);
  };
}

/** Saves what is unsaved in path's editor, if one is open; rejects if it cannot be. */
export async function flushOpenEdits(path: string): Promise<void> {
  await open.get(path)?.();
}
