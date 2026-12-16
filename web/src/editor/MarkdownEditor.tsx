// The CodeMirror 6 markdown editor. Uncontrolled: the view is created once
// from initialValue and pushes changes out through onChange; the parent
// (DocumentScreen) owns saving. setValue on the ref exists solely for the
// conflict banner's "take disk" action.
import { autocompletion } from "@codemirror/autocomplete";
import { search, searchKeymap } from "@codemirror/search";
import { history, historyKeymap, defaultKeymap } from "@codemirror/commands";
import { markdown, markdownLanguage } from "@codemirror/lang-markdown";
import { languages } from "@codemirror/language-data";
import { EditorState } from "@codemirror/state";
import { EditorView, keymap, placeholder } from "@codemirror/view";
import {
  useEffect,
  useImperativeHandle,
  useRef,
  type Ref,
  type RefObject,
} from "react";
import { makeTagSource, makeWikilinkSource } from "./completions.ts";
import { highlightMark } from "./highlightMark.ts";
import { workItemMark } from "./workItemMark.ts";
import {
  cursorBreathingRoom,
  editorHighlighting,
  editorKeymap,
  editorTheme,
  toggleCheckboxOnLine,
  toggleLineCheckbox,
} from "./extensions.ts";
import { imagePasteHandler } from "./imagePaste.ts";
import { tableKeymap } from "./tables.ts";
import { editorContext, type EditorContext } from "./commands.ts";
import { onInsertTextRequest } from "../lib/insertText.ts";

export interface MarkdownEditorHandle {
  /** Replaces the whole buffer (conflict resolution: "take disk"). */
  setValue: (text: string) => void;
  getValue: () => string;
  focus: () => void;
  /** Scrolls a 1-based source line into view — the outline's click target. */
  scrollToLine: (line: number) => void;
  /** Flips the checkbox on a 1-based line — the split preview's click. */
  toggleTaskOnLine: (line: number) => void;
  /** Runs a toolbar command against the live view, then refocuses it. */
  run: (command: (view: EditorView) => void) => void;
  /**
   * Replaces the buffer with the server's version after an out-of-band
   * edit (the properties strip writing frontmatter), keeping the cursor
   * where it was as far as the new text allows.
   */
  adopt: (text: string) => void;
}

interface MarkdownEditorProps {
  ref?: Ref<MarkdownEditorHandle>;
  initialValue: string;
  onChange: (value: string) => void;
  /** Cmd/Ctrl+S and the 2s idle debounce land here via the parent. */
  onSave: () => void;
  /** Cmd/Ctrl+Enter: save then return to read mode. */
  onSaveAndExit: () => void;
  onBlur: () => void;
  /** Tag pool for `#` autocomplete (recent/loaded docs; a stub is fine). */
  getTags: () => string[];
  /** Area a note created from `[[` completion files under; undefined for none. */
  getArea?: () => string | undefined;
  /** 1-based top visible line, on scroll — drives the outline's highlight. */
  onTopLineChange?: (line: number) => void;
  /** What the cursor is on, after every selection or document change. */
  onContextChange?: (context: EditorContext) => void;
}

export function MarkdownEditor({
  ref,
  initialValue,
  onChange,
  onSave,
  onSaveAndExit,
  onBlur,
  getTags,
  getArea,
  onTopLineChange,
  onContextChange,
}: MarkdownEditorProps) {
  const hostRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  // Callbacks live in a ref so the view (created once) never sees stale ones.
  const callbacksRef = useRef({
    onChange,
    onSave,
    onSaveAndExit,
    onBlur,
    getTags,
    getArea,
    onTopLineChange,
    onContextChange,
  });
  callbacksRef.current = {
    onChange,
    onSave,
    onSaveAndExit,
    onBlur,
    getTags,
    getArea,
    onTopLineChange,
    onContextChange,
  };

  useEffect(() => {
    if (!hostRef.current) return;
    const view = new EditorView({
      parent: hostRef.current,
      state: EditorState.create({
        doc: initialValue,
        extensions: buildExtensions(callbacksRef),
      }),
    });
    viewRef.current = view;
    view.focus();
    callbacksRef.current.onContextChange?.(editorContext(view.state));
    // Text pushed in from outside (the palette's "Insert drawing") lands on
    // its own line at the cursor.
    const stopInserts = onInsertTextRequest((request) => {
      if (request.handled) return;
      const { head } = view.state.selection.main;
      const line = view.state.doc.lineAt(head);
      const before = line.text.trim() === "" ? "" : "\n";
      const insert = `${before}${request.text}\n`;
      view.dispatch({
        changes: { from: line.to, insert },
        selection: { anchor: line.to + insert.length },
        scrollIntoView: true,
      });
      request.handled = true;
    });
    return () => {
      stopInserts();
      viewRef.current = null;
      view.destroy();
    };
    // The editor is intentionally created once; later initialValue changes are
    // the parent's business via ref.setValue.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useImperativeHandle(ref, () => ({
    setValue: (text: string) => {
      const view = viewRef.current;
      if (!view) return;
      view.dispatch({
        changes: { from: 0, to: view.state.doc.length, insert: text },
      });
    },
    getValue: () => viewRef.current?.state.doc.toString() ?? "",
    focus: () => viewRef.current?.focus(),
    scrollToLine: (line: number) => {
      const view = viewRef.current;
      if (!view) return;
      const clamped = Math.min(Math.max(line, 1), view.state.doc.lines);
      const position = view.state.doc.line(clamped).from;
      view.dispatch({
        effects: EditorView.scrollIntoView(position, { y: "start" }),
      });
    },
    run: (command) => {
      const view = viewRef.current;
      if (!view) return;
      command(view);
      view.focus();
    },
    adopt: (text: string) => {
      const view = viewRef.current;
      if (!view || view.state.doc.toString() === text) return;
      const head = Math.min(view.state.selection.main.head, text.length);
      view.dispatch({
        changes: { from: 0, to: view.state.doc.length, insert: text },
        selection: { anchor: head },
      });
    },
    toggleTaskOnLine: (line: number) => {
      const view = viewRef.current;
      if (!view || line < 1 || line > view.state.doc.lines) return;
      const target = view.state.doc.line(line);
      const replaced = toggleLineCheckbox(target.text);
      // The preview trails the buffer by a debounce, so the line may have
      // moved on; only a line that still holds a list item is touched.
      if (replaced === null) return;
      view.dispatch(
        { changes: { from: target.from, to: target.to, insert: replaced } },
        { userEvent: "input" },
      );
    },
  }));

  // `isolate`: CodeMirror's sticky table panel sits at z-index 300, which
  // without its own stacking context paints over every modal in the app.
  return (
    <div ref={hostRef} className="isolate min-h-64 flex-1 overflow-y-auto" />
  );
}

type CallbacksRef = RefObject<{
  onChange: (value: string) => void;
  onSave: () => void;
  onSaveAndExit: () => void;
  onBlur: () => void;
  getTags: () => string[];
  getArea?: () => string | undefined;
  onTopLineChange?: (line: number) => void;
  onContextChange?: (context: EditorContext) => void;
}>;

function buildExtensions(callbacks: CallbacksRef) {
  return [
    history(),
    // GFM base so `- [ ]` task lists parse and Enter continues them; the
    // bundled markdown keymap provides continuation / empty-item exit.
    // codeLanguages gives fenced blocks real per-language highlighting;
    // each grammar is a lazily-imported chunk, so it costs nothing until a
    // note actually contains that language.
    markdown({
      base: markdownLanguage,
      codeLanguages: languages,
      extensions: [highlightMark, workItemMark],
    }),
    editorTheme,
    editorHighlighting,
    cursorBreathingRoom,
    EditorView.lineWrapping,
    // No smart quotes / autocap on mobile keyboards; spellcheck stays on for prose.
    EditorView.contentAttributes.of({
      autocorrect: "off",
      autocapitalize: "off",
      spellcheck: "true",
    }),
    autocompletion({
      override: [
        makeWikilinkSource(() => callbacks.current.getArea?.()),
        makeTagSource(() => callbacks.current.getTags()),
      ],
    }),
    imagePasteHandler,
    // Find & replace (Mod-f). The browser's own find cannot do this job:
    // CodeMirror only renders the lines near the viewport, so in a long
    // note most of the text is not in the page to be found.
    search({ top: true }),
    EditorView.domEventHandlers({
      blur: () => {
        callbacks.current.onBlur();
        return false;
      },
      // Report the top visible line so the outline can highlight the section
      // being edited (lineBlockAtHeight takes scroller-relative coordinates).
      scroll: (_event, view) => {
        const report = callbacks.current.onTopLineChange;
        if (!report) return false;
        const block = view.lineBlockAtHeight(view.scrollDOM.scrollTop);
        report(view.state.doc.lineAt(block.from).number);
        return false;
      },
    }),
    editorKeymap([
      ...tableKeymap,
      {
        key: "Mod-Enter",
        run: () => (callbacks.current.onSaveAndExit(), true),
      },
      {
        key: "Mod-s",
        run: () => (callbacks.current.onSave(), true),
        preventDefault: true,
      },
      { key: "Mod-l", run: toggleCheckboxOnLine },
    ]),
    keymap.of([...defaultKeymap, ...historyKeymap, ...searchKeymap]),
    placeholder("Write…"),
    EditorView.updateListener.of((update) => {
      if (update.docChanged) {
        callbacks.current.onChange(update.state.doc.toString());
      }
      if (update.docChanged || update.selectionSet) {
        callbacks.current.onContextChange?.(editorContext(update.state));
      }
    }),
  ];
}
