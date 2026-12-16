// Autocomplete sources for the editor: `[[` completes against the document
// index (with a create-if-missing entry that POSTs a new note before linking),
// and `#` completes tags from whatever the caller has seen recently.
import {
  insertCompletionText,
  pickedCompletion,
  type Completion,
  type CompletionContext,
  type CompletionResult,
} from "@codemirror/autocomplete";
import type { EditorView } from "@codemirror/view";
import { api } from "../api/client.ts";

const WIKILINK_LIMIT = 10;

/** Inserts "Title]]" over the typed query (the "[[" is already in the doc). */
function wikilinkCompletion(title: string, detail: string): Completion {
  return { label: title, detail, apply: `${title}]]` };
}

/** Links the typed name at once and creates the note in the background.
 * The link goes in synchronously because `from`/`to` describe the document
 * as it was when the row was picked: applying them after the request came
 * back — as this once did — wrote into whatever had been typed meanwhile,
 * or threw on a shorter document or a closed editor. When the server
 * settles on a different title, the link is found again by its text and
 * corrected; if the request fails it stays as typed and dangles until the
 * note exists. */
export function createNoteCompletion(
  query: string,
  area: string | undefined,
): Completion {
  return {
    label: `Create "${query}"`,
    detail: "new note",
    apply: (view: EditorView, completion, from: number, to: number) => {
      view.dispatch({
        ...insertCompletionText(view.state, `${query}]]`, from, to),
        annotations: pickedCompletion.of(completion),
      });
      void api
        .createDocument("note", query, undefined, area)
        .then((doc) => {
          if (doc.title !== query) relink(view, query, doc.title, from);
        })
        .catch(() => {
          // Offline: the link stays as typed.
        });
    },
  };
}

/** Rewrites the [[name]] just inserted near `near` to [[title]], if it is
 * still there and the editor is still open. */
function relink(view: EditorView, name: string, title: string, near: number) {
  if (!view.dom.isConnected) return;
  const at = findLinkNear(view.state.doc.toString(), name, near);
  if (at === -1) return; // the owner already changed or removed it
  view.dispatch({
    changes: { from: at, to: at + name.length, insert: title },
  });
}

/**
 * Where the name inside the `[[name]]` occurrence closest to `near` starts,
 * or -1 when there is none. The closest, because the same link may appear
 * elsewhere in the note and only the one just typed should change.
 */
export function findLinkNear(text: string, name: string, near: number): number {
  const link = `[[${name}]]`;
  let best = -1;
  for (
    let at = text.indexOf(link);
    at !== -1;
    at = text.indexOf(link, at + 1)
  ) {
    if (best === -1 || Math.abs(at + 2 - near) < Math.abs(best - near)) {
      best = at + 2;
    }
  }
  return best;
}

/**
 * `[[` completion bound to the area new notes should file under (the one
 * being looked at, when there is exactly one).
 */
export function makeWikilinkSource(getArea: () => string | undefined) {
  return (context: CompletionContext) => wikilinkSource(context, getArea());
}

async function wikilinkSource(
  context: CompletionContext,
  area: string | undefined,
): Promise<CompletionResult | null> {
  const match = context.matchBefore(/\[\[([^\][]*)$/);
  if (!match) return null;
  const query = match.text.slice(2);
  const from = match.from + 2;

  let options: Completion[] = [];
  try {
    const docs = await api.listDocuments({ q: query, limit: WIKILINK_LIMIT });
    // Two documents with the same title would otherwise be two identical
    // rows that insert the same text and resolve to the same one. Show the
    // path on those, so the choice is at least visible.
    const seen = new Map<string, number>();
    for (const doc of docs) {
      seen.set(doc.title, (seen.get(doc.title) ?? 0) + 1);
    }
    options = docs.map((doc) =>
      wikilinkCompletion(
        doc.title,
        (seen.get(doc.title) ?? 0) > 1 ? doc.path : doc.type,
      ),
    );
  } catch {
    // Backend down: still offer the raw-text entry below.
  }
  const exactExists = options.some(
    (option) => option.label.toLowerCase() === query.toLowerCase(),
  );
  if (query.trim() && !exactExists)
    options.push(createNoteCompletion(query.trim(), area));
  if (options.length === 0) return null;
  // filter:false — the server already matched; keep its (and our) order.
  return { from, options, filter: false };
}

/** `#` tag completion over an app-provided tag list (recent docs). */
export function makeTagSource(getTags: () => string[]) {
  return (context: CompletionContext): CompletionResult | null => {
    const match = context.matchBefore(/(?:^|[\s(])#[\w/-]*$/);
    if (!match) return null;
    const hashAt = match.text.indexOf("#");
    const tags = [...new Set(getTags())];
    if (tags.length === 0) return null;
    return {
      from: match.from + hashAt + 1,
      options: tags.map((tag) => ({ label: tag, type: "keyword" })),
      validFor: /^[\w/-]*$/,
    };
  };
}
