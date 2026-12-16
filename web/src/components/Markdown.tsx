// Rendered markdown (read mode + Today's daily note). react-markdown with GFM,
// frontmatter (parsed away, shown by DocumentScreen as a properties strip), and
// the quire flavor from remarkQuire: wikilinks resolved through the document's
// links array, Obsidian callouts, clickable task checkboxes matched to indexed
// tasks by source line, and fenced code with a copy button, lazy syntax
// highlighting, and lazy ```mermaid diagram rendering.
import { Link as RouterLink } from "@tanstack/react-router";
import {
  AlertTriangle,
  Check,
  CheckCircle2,
  Copy,
  FileCode2,
  Flame,
  HelpCircle,
  Info,
  Lightbulb,
  PenTool,
  StickyNote,
  Table2,
  type LucideIcon,
} from "lucide-react";
import {
  createContext,
  lazy,
  Suspense,
  useCallback,
  useContext,
  useMemo,
  useState,
  type ComponentProps,
  type MouseEvent,
  type ReactNode,
} from "react";
import type { ElementContent } from "hast";
import ReactMarkdown, {
  type Components,
  type ExtraProps,
} from "react-markdown";
import remarkFrontmatter from "remark-frontmatter";
import remarkGfm from "remark-gfm";
import type { Link, Task } from "../api/types.ts";
import type { CalloutType } from "../lib/callouts.ts";
import { docHref } from "../lib/docs.ts";
import { extractHeadings } from "../lib/headings.ts";
import { findTables } from "../lib/tables.ts";
import {
  drawingSourceFor,
  isDrawingRender,
  requestDrawingEdit,
  useDrawingVersion,
} from "../lib/drawings.ts";
import {
  remarkQuire,
  TAG_HREF_PREFIX,
  WIKILINK_HREF_PREFIX,
} from "../lib/remarkQuire.ts";
import { WORK_ITEM_HREF_PREFIX } from "../lib/workItems.ts";
import { Lightbox } from "./Lightbox.tsx";
import { WorkItemLink } from "./WorkItemLink.tsx";

// Both are heavy and rare per-page; each stays in its own chunk and loads only
// when a matching fence is actually rendered.
const MermaidDiagram = lazy(() => import("./MermaidDiagram.tsx"));
const HighlightedCode = lazy(() => import("./HighlightedCode.tsx"));

interface MarkdownProps {
  markdown: string;
  /** The document's parsed links — how wikilinks resolve to vault paths. */
  links?: Link[];
  /** Indexed tasks for this document; enables clickable checkboxes. */
  tasks?: Task[];
  onToggleTask?: (task: Task) => void;
  /**
   * Line-based toggling for a preview of a live buffer: every checkbox is
   * interactive and reports its source line, and the host flips that line
   * in the editor. Takes precedence over onToggleTask when given.
   */
  onToggleLine?: (line: number) => void;
  /** Turns an unresolved [[link]] into a click that creates the note. */
  onCreateMissing?: (name: string) => void;
  /**
   * Offers "Edit table" on each rendered table; called with the table's
   * index in document order (matching lib/tables.ts findTables).
   */
  onEditTable?: (index: number) => void;
}

interface MarkdownContextValue {
  links: Link[];
  tasks: Task[];
  onToggleTask?: (task: Task) => void;
  onToggleLine?: (line: number) => void;
  onCreateMissing?: (name: string) => void;
  onEditTable?: (index: number) => void;
  /** Source line a table starts on → its index, for the edit affordance. */
  tableIndexByLine: Map<number, number>;
  /** Source line → anchor id, shared with the outline (see lib/headings.ts). */
  headingIdsByLine: Map<number, string>;
}

const MarkdownContext = createContext<MarkdownContextValue>({
  links: [],
  tasks: [],
  headingIdsByLine: new Map(),
  tableIndexByLine: new Map(),
});

/** Source line of the enclosing list item, for checkbox → task matching. */
const LineContext = createContext<number | null>(null);

export function Markdown({
  markdown,
  links = [],
  tasks = [],
  onToggleTask,
  onToggleLine,
  onCreateMissing,
  onEditTable,
}: MarkdownProps) {
  const context = useMemo(
    () => ({
      links,
      tasks,
      onToggleTask,
      onToggleLine,
      onCreateMissing,
      onEditTable,
      headingIdsByLine: new Map(
        extractHeadings(markdown).map((heading) => [heading.line, heading.id]),
      ),
      tableIndexByLine: new Map(
        onEditTable ? findTables(markdown).map((t, i) => [t.line, i]) : [],
      ),
    }),
    [
      links,
      tasks,
      onToggleTask,
      onToggleLine,
      onCreateMissing,
      onEditTable,
      markdown,
    ],
  );
  return (
    <MarkdownContext.Provider value={context}>
      <div className="prose-quire">
        <ReactMarkdown
          remarkPlugins={[remarkGfm, remarkFrontmatter, remarkQuire]}
          components={COMPONENTS}
        >
          {markdown}
        </ReactMarkdown>
      </div>
    </MarkdownContext.Provider>
  );
}

// ---- Headings ----

/**
 * Anchor ids for the outline to scroll to. Ids are looked up by the heading's
 * source line rather than recomputed here: extractHeadings already resolved
 * duplicate-title collisions, and a line lookup is deterministic (a render-time
 * counter would drift under StrictMode's double render).
 */
function makeHeadingComponent(level: 1 | 2 | 3 | 4 | 5 | 6) {
  const Tag = `h${level}` as const;
  return function HeadingWithAnchor(props: ComponentProps<"h1"> & ExtraProps) {
    const { headingIdsByLine } = useContext(MarkdownContext);
    const line = props.node?.position?.start.line;
    return (
      <Tag id={line === undefined ? undefined : headingIdsByLine.get(line)}>
        {props.children}
      </Tag>
    );
  };
}

// ---- Wikilinks ----

function resolveWikilink(inner: string, links: Link[]): string | null {
  const target = inner.split("|")[0]!.trim();
  const match = links.find((link) => link.raw === inner || link.raw === target);
  return match?.target ?? null;
}

function Anchor(props: ComponentProps<"a"> & ExtraProps) {
  const { links, onCreateMissing } = useContext(MarkdownContext);
  const href = props.href ?? "";
  if (href.startsWith(TAG_HREF_PREFIX)) {
    const tag = decodeURIComponent(href.slice(TAG_HREF_PREFIX.length));
    return (
      <RouterLink
        to="/search"
        search={{ q: `tag:${tag}` }}
        className="rounded bg-hover px-1 font-mono text-[0.85em] text-accent no-underline hover:underline"
      >
        {props.children}
      </RouterLink>
    );
  }
  if (href.startsWith(WORK_ITEM_HREF_PREFIX)) {
    return (
      <WorkItemLink id={href.slice(WORK_ITEM_HREF_PREFIX.length)}>
        {props.children}
      </WorkItemLink>
    );
  }
  if (!href.startsWith(WIKILINK_HREF_PREFIX)) {
    return <a {...props} target="_blank" rel="noreferrer" />;
  }
  const inner = decodeURIComponent(href.slice(WIKILINK_HREF_PREFIX.length));
  const target = resolveWikilink(inner, links);
  if (!target) {
    // Not written yet. Where the host can act on that, the link becomes the
    // way to write it — a dangling link is a note waiting to be made, not
    // an error to look at.
    if (onCreateMissing) {
      return (
        <button
          type="button"
          onClick={() => onCreateMissing(inner)}
          title={`${inner} is not written yet — click to create it`}
          className="border-b border-dashed border-muted text-muted hover:border-accent hover:text-accent print:border-0"
        >
          {props.children}
        </button>
      );
    }
    return (
      <span
        className="cursor-default border-b border-dashed border-muted text-muted"
        title={`Unresolved link: ${inner}`}
      >
        {props.children}
      </span>
    );
  }
  return (
    <RouterLink
      to={docHref(target)}
      className="text-accent no-underline hover:underline"
    >
      {props.children}
    </RouterLink>
  );
}

// ---- Task checkboxes ----

function ListItem(props: ComponentProps<"li"> & ExtraProps) {
  const { node, className, ...rest } = props;
  const line = node?.position?.start.line ?? null;
  const isTask = className?.includes("task-list-item");
  return (
    <LineContext.Provider value={line}>
      <li {...rest} className={isTask ? `${className} task-item` : className} />
    </LineContext.Provider>
  );
}

function Checkbox(props: ComponentProps<"input"> & ExtraProps) {
  const { tasks, onToggleTask, onToggleLine } = useContext(MarkdownContext);
  const line = useContext(LineContext);
  const task =
    line === null
      ? undefined
      : tasks.find((candidate) => candidate.line === line);
  const byLine = onToggleLine !== undefined && line !== null;
  const interactive =
    byLine || (task !== undefined && onToggleTask !== undefined);
  const onChange = byLine
    ? () => onToggleLine(line)
    : task && onToggleTask
      ? () => onToggleTask(task)
      : undefined;
  // The label's invisible ::before is a 44px touch target centred on the
  // 14px box, on coarse pointers only; it overhangs without moving the text.
  return (
    <label className="relative [@media(pointer:coarse)]:before:absolute [@media(pointer:coarse)]:before:-inset-[15px] [@media(pointer:coarse)]:before:content-['']">
      <input
        type="checkbox"
        checked={props.checked ?? false}
        disabled={!interactive}
        onChange={onChange}
        aria-label={
          task
            ? `Toggle task: ${task.text}`
            : byLine
              ? `Toggle task on line ${line}`
              : "Task checkbox (not indexed)"
        }
        className={`mr-1.5 size-3.5 translate-y-0.5 rounded-sm accent-(--accent) ${
          interactive ? "cursor-pointer" : ""
        }`}
      />
    </label>
  );
}

// ---- Fenced code: copy button, highlighting, mermaid ----

/** Concatenated text content of a hast subtree. */
function hastText(node: ElementContent | undefined): string {
  if (!node) return "";
  if (node.type === "text") return node.value;
  if ("children" in node) return node.children.map(hastText).join("");
  return "";
}

/** The fence's ```lang, read off the generated <code class="language-lang">. */
function fenceLanguage(node: ExtraProps["node"]): {
  language: string | null;
  code: string;
} {
  const codeEl = node?.children.find(
    (child): child is Extract<ElementContent, { type: "element" }> =>
      child.type === "element" && child.tagName === "code",
  );
  const classes = Array.isArray(codeEl?.properties?.className)
    ? (codeEl.properties.className as string[])
    : [];
  const langClass = classes.find(
    (name) => typeof name === "string" && name.startsWith("language-"),
  );
  return {
    language: langClass ? langClass.slice("language-".length) : null,
    code: hastText(codeEl).replace(/\n$/, ""),
  };
}

function Pre(props: ComponentProps<"pre"> & ExtraProps) {
  const [copied, setCopied] = useState(false);
  const { language, code } = fenceLanguage(props.node);

  if (language === "mermaid") {
    return (
      <Suspense
        fallback={
          <div className="my-3 h-24 animate-pulse rounded border border-border bg-hover" />
        }
      >
        <MermaidDiagram code={code} />
      </Suspense>
    );
  }

  const copy = () => {
    void navigator.clipboard.writeText(code).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 1_500);
    });
  };
  return (
    <div className="group relative">
      <pre>
        {language ? (
          <Suspense fallback={<code>{code}</code>}>
            <HighlightedCode code={code} language={language} />
          </Suspense>
        ) : (
          props.children
        )}
      </pre>
      <button
        type="button"
        onClick={copy}
        aria-label="Copy code"
        // No hover on a touch screen to reveal it, so there it is always shown.
        className="absolute top-1.5 right-1.5 flex size-6 items-center justify-center rounded border border-border bg-raised text-muted opacity-0 transition-opacity group-hover:opacity-100 hover:text-heading focus-visible:opacity-100 [@media(hover:none)]:size-9 [@media(hover:none)]:opacity-100"
      >
        {copied ? (
          <Check className="size-3.5 text-ok" aria-hidden="true" />
        ) : (
          <Copy className="size-3.5" aria-hidden="true" />
        )}
      </button>
    </div>
  );
}

// ---- Callouts ----

// The type's colour — panel tint, left edge and title — is --callout-hue,
// defined per type in index.css next to the rest of the .prose-quire styles.
const CALLOUT_ICON: Record<CalloutType, LucideIcon> = {
  note: StickyNote,
  info: Info,
  tip: Lightbulb,
  warning: AlertTriangle,
  danger: Flame,
  question: HelpCircle,
  success: CheckCircle2,
  example: FileCode2,
};

function Blockquote(props: ComponentProps<"blockquote"> & ExtraProps) {
  const extra = props as Record<string, unknown>;
  const type = extra["data-callout"] as CalloutType | undefined;
  if (!type || !(type in CALLOUT_ICON)) {
    return <blockquote>{props.children as ReactNode}</blockquote>;
  }
  const title = (extra["data-callout-title"] as string) || type;
  const Icon = CALLOUT_ICON[type];
  return (
    <div
      data-callout={type}
      className="my-3 rounded border border-border border-l-2 border-l-(color:--callout-hue)"
    >
      <p className="flex items-center gap-1.5 px-3 pt-2 text-xs font-semibold text-(--callout-hue) capitalize">
        <Icon className="size-3.5 shrink-0" aria-hidden="true" />
        {title}
      </p>
      <div className="px-3 pb-2 text-body [&>p:first-child]:mt-1">
        {props.children}
      </div>
    </div>
  );
}

// ---- Images ----

/**
 * Click-to-enlarge for a rendered image. An image inside a link stays a link:
 * the click is the author's, not ours.
 */
function useImageLightbox(src: string, alt: string | undefined) {
  const [open, setOpen] = useState(false);
  const close = useCallback(() => setOpen(false), []);
  const onClick = (event: MouseEvent<HTMLImageElement>) => {
    if (event.currentTarget.closest("a")) return;
    setOpen(true);
  };
  const viewer = open ? (
    <Lightbox label={alt || "Image"} onClose={close}>
      <img
        src={src}
        alt={alt}
        className="max-h-full max-w-full object-contain"
      />
    </Lightbox>
  ) : null;
  return { onClick, viewer };
}

// Vault-relative references ("attachments/2026/09/x.png") are what lives in
// the markdown so files stay meaningful to external editors; the server
// serves those bytes at /api/v1/files/<path>.
function Img(props: ComponentProps<"img"> & ExtraProps) {
  const { node: _node, src, ...rest } = props;
  const original = typeof src === "string" ? src : "";
  let resolved = original;
  if (resolved && !/^(https?:|data:|\/)/.test(resolved)) {
    resolved = `/api/v1/files/${resolved}`;
  }
  if (isDrawingRender(original)) {
    return (
      <DrawingImg
        {...rest}
        src={resolved}
        scenePath={drawingSourceFor(original)}
      />
    );
  }
  return <ZoomableImg {...rest} src={resolved} />;
}

function ZoomableImg({ src, alt, className, ...rest }: ComponentProps<"img">) {
  const { onClick, viewer } = useImageLightbox(src ?? "", alt);
  return (
    <>
      <img
        {...rest}
        src={src}
        alt={alt}
        loading="lazy"
        onClick={onClick}
        className={`cursor-zoom-in ${className ?? ""}`}
      />
      {viewer}
    </>
  );
}

/**
 * An embedded Excalidraw render: the plain image plus an "Edit drawing"
 * button. The src carries a version so a save re-fetches it past the cache.
 */
function DrawingImg({
  src,
  scenePath,
  ...rest
}: ComponentProps<"img"> & { scenePath: string }) {
  const version = useDrawingVersion(scenePath);
  const versioned = version ? `${src}?v=${version}` : (src ?? "");
  const { onClick, viewer } = useImageLightbox(versioned, rest.alt);
  return (
    <span className="group relative inline-block max-w-full">
      <img
        {...rest}
        src={versioned}
        loading="lazy"
        data-drawing={scenePath}
        onClick={onClick}
        className={`cursor-zoom-in ${rest.className ?? ""}`}
      />
      {viewer}
      <button
        type="button"
        onClick={() => requestDrawingEdit(scenePath)}
        className="absolute top-2 right-2 flex h-7 items-center gap-1 rounded border border-border bg-raised px-2 text-xs text-muted opacity-0 shadow-sm transition-opacity group-hover:opacity-100 hover:text-heading focus-visible:opacity-100 print:hidden [@media(hover:none)]:opacity-100"
        aria-label="Edit drawing"
      >
        <PenTool className="size-3.5" aria-hidden="true" />
        Edit drawing
      </button>
    </span>
  );
}

// ---- Tables ----

/**
 * A rendered table, scrolling sideways inside its own box when it is wider
 * than the column (a phone, or Split mode beside the editor) rather than
 * pushing the page wider. With editing on, an "Edit table" button: floated
 * over the top-right corner where there is hover to reveal it, and on a
 * touch screen a slim row of its own above the table, where it is always
 * shown and would otherwise sit over the header cells. Only tables
 * findTables can locate get the button: one nested in a blockquote or list
 * renders fine but has no clean source range to write back into.
 */
function Table(props: ComponentProps<"table"> & ExtraProps) {
  const { node, ...rest } = props;
  const { onEditTable, tableIndexByLine } = useContext(MarkdownContext);
  const line = node?.position?.start.line;
  const index = line === undefined ? undefined : tableIndexByLine.get(line);
  const scroller = (
    <div className="overflow-x-auto">
      <table {...rest} />
    </div>
  );
  if (!onEditTable || index === undefined) return scroller;
  return (
    <div className="group relative [@media(hover:none)]:flex [@media(hover:none)]:flex-col">
      <button
        type="button"
        onClick={() => onEditTable(index)}
        className="absolute -top-2.5 right-0 z-10 flex h-6 items-center gap-1 rounded border border-border bg-raised px-1.5 text-[11px] text-muted opacity-0 shadow-sm transition-opacity group-hover:opacity-100 hover:text-heading focus-visible:opacity-100 print:hidden [@media(hover:none)]:static [@media(hover:none)]:h-8 [@media(hover:none)]:self-end [@media(hover:none)]:opacity-100"
        aria-label="Edit table"
      >
        <Table2 className="size-3.5" aria-hidden="true" />
        Edit table
      </button>
      {scroller}
    </div>
  );
}

const COMPONENTS: Components = {
  a: Anchor,
  table: Table,
  li: ListItem,
  input: Checkbox,
  pre: Pre,
  blockquote: Blockquote,
  img: Img,
  h1: makeHeadingComponent(1),
  h2: makeHeadingComponent(2),
  h3: makeHeadingComponent(3),
  h4: makeHeadingComponent(4),
  h5: makeHeadingComponent(5),
  h6: makeHeadingComponent(6),
};
