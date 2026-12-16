// The quiet margin column beside a document on lg+: the heading outline,
// meeting prep on a meeting, then the document's backlinks. Both are margin notes, not a sidebar — dense,
// hairline-ruled, and a sibling column rather than an overlay, so it shortens
// the content instead of floating over it and the page can never scroll
// sideways. With neither section worth showing it renders nothing at all and
// the content column takes the width back. Below lg, where the rail is
// hidden, DocumentRailCompact puts prep, waiting, open tasks and decisions
// under the note as sections that fold (the page lists backlinks itself).
//
// The outline follows the reader: in read mode via IntersectionObserver over
// the rendered headings, in edit/split via the editor's top visible line
// (where clicking scrolls the editor instead of the page).
import { ChevronRight, Gavel, Hourglass, Square } from "lucide-react";
import { Link as RouterLink } from "@tanstack/react-router";
import { useEffect, useState, type ReactNode } from "react";
import type { Decision, DocMeta, SearchResult, Task } from "../api/types.ts";
import { DOC_TYPE_INFO, docHref, isDocType } from "../lib/docs.ts";
import { MeetingPrepView } from "./MeetingPrep.tsx";
import type { Heading } from "../lib/headings.ts";
import { MIN_OUTLINE_HEADINGS } from "../lib/headings.ts";
import { splitWikilinks } from "../lib/wikilinks.ts";

interface DocumentRailProps {
  headings: Heading[];
  /** Read mode observes the DOM; edit/split is driven by `activeLine`. */
  mode: "rendered" | "source";
  /** Editor's top visible line, when mode is "source". */
  activeLine?: number;
  /** Called with the heading's source line in "source" mode. */
  onScrollToLine?: (line: number) => void;
  /** Documents linking here; the page repeats these below lg. */
  backlinks: DocMeta[];
  /** Nearest documents by meaning (semantic search on); empty otherwise. */
  related?: SearchResult[];
  /** Open tasks elsewhere that name this entity; empty for non-entities. */
  openTasks?: Task[];
  /** What this person or company owes, oldest first; people and companies
   * only. */
  waitingOn?: Task[];
  /** Decisions about this entity, newest first; empty for non-entities. */
  decisions?: Decision[];
  /** A meeting's own path, to show its attendees' prep; unset otherwise. */
  prepPath?: string;
}

/** A margin column, not the log: the rest is one click away. */
const MAX_RAIL_DECISIONS = 8;

/** A decision as rail text: [[Target|shown]] reads as "shown". */
function plainDecisionText(text: string): string {
  return splitWikilinks(text)
    .map((segment) =>
      segment.kind === "link" ? segment.display : segment.text,
    )
    .join("");
}

/** Left padding per heading level — H1 flush, deeper levels stepped in. */
const INDENT = ["pl-0", "pl-0", "pl-2", "pl-4", "pl-6", "pl-8", "pl-8"];

export function DocumentRail({
  headings,
  mode,
  activeLine,
  onScrollToLine,
  backlinks,
  related = [],
  openTasks = [],
  waitingOn = [],
  decisions = [],
  prepPath,
}: DocumentRailProps) {
  // Defensive: a payload from before this field existed has no key at all.
  const owed = waitingOn ?? [];
  // A wait is listed once, under what they owe, not again as a mention.
  const owedIds = new Set(owed.map((task) => task.id));
  const tasks = (openTasks ?? []).filter((task) => !owedIds.has(task.id));
  const activeId = useActiveHeading(headings, mode, activeLine);

  const showOutline = headings.length >= MIN_OUTLINE_HEADINGS;
  if (
    !showOutline &&
    !prepPath &&
    backlinks.length === 0 &&
    related.length === 0 &&
    tasks.length === 0 &&
    owed.length === 0 &&
    decisions.length === 0
  ) {
    return null;
  }

  const go = (heading: Heading) => {
    if (mode === "source") {
      onScrollToLine?.(heading.line);
      return;
    }
    document
      .getElementById(heading.id)
      ?.scrollIntoView({ behavior: "smooth", block: "start" });
  };

  return (
    <div className="sticky top-4 hidden w-44 shrink-0 flex-col gap-5 self-start lg:flex print:hidden">
      {showOutline ? (
        <nav aria-label="Document outline">
          <RailHeading>On this page</RailHeading>
          <ul className="border-l border-border">
            {headings.map((heading) => (
              <li key={heading.id}>
                <button
                  type="button"
                  onClick={() => go(heading)}
                  title={heading.text}
                  className={`-ml-px block w-full border-l py-0.5 pr-1 text-left text-xs leading-snug ${
                    INDENT[heading.level]
                  } ${
                    heading.id === activeId
                      ? "border-accent text-accent"
                      : "border-transparent text-muted hover:border-border hover:text-body"
                  }`}
                >
                  <span className="line-clamp-2">{heading.text}</span>
                </button>
              </li>
            ))}
          </ul>
        </nav>
      ) : null}

      {/* Who is in the room and what is open with each of them — the
          thing to read in the minute before a meeting starts. */}
      {prepPath ? (
        <section aria-label="Meeting prep">
          <RailHeading>Prep</RailHeading>
          <MeetingPrepView target={{ path: prepPath }} variant="rail" />
        </section>
      ) : null}

      {/* What this person or company owes you, with how long each has
          waited — the question a 1:1 opens with, so it leads the rail. */}
      {owed.length > 0 ? (
        <nav aria-label="Waiting on them">
          <RailHeading>Waiting on them</RailHeading>
          <OwedList owed={owed} />
        </nav>
      ) : null}

      {/* What is still owed about this person, company or project —
          open tasks anywhere in the vault that name it. First in the rail
          because it is the thing you act on. */}
      {tasks.length > 0 ? (
        <nav aria-label="Open tasks">
          <RailHeading>Open tasks</RailHeading>
          <OpenTaskList tasks={tasks} />
        </nav>
      ) : null}

      {/* What has been settled about it, newest first — before the
          backlinks because it is the part of those meetings worth keeping. */}
      {decisions.length > 0 ? (
        <nav aria-label="Decisions">
          <RailHeading>Decisions</RailHeading>
          <DecisionList decisions={decisions} />
        </nav>
      ) : null}

      {backlinks.length > 0 ? (
        <nav aria-label="Backlinks">
          <RailHeading>Linked from</RailHeading>
          <ul className="border-l border-border">
            {backlinks.map((backlink) => {
              // Lead with the document type, the way the nav and every list in
              // the app does — a column of bare titles gives no clue whether
              // you are looking at a person, a meeting or a note.
              const Icon = isDocType(backlink.type)
                ? DOC_TYPE_INFO[backlink.type].icon
                : undefined;
              return (
                // A busy person is linked from thousands of documents: rows
                // off-screen skip style and layout (content-visibility).
                <li
                  key={backlink.path}
                  className="[contain-intrinsic-size:auto_1.25rem] [content-visibility:auto]"
                >
                  <RouterLink
                    to={docHref(backlink.path)}
                    title={`${backlink.title} (${backlink.type})`}
                    className="-ml-px flex items-start gap-1.5 border-l border-transparent py-0.5 pr-1 pl-2 text-xs leading-snug text-muted hover:border-border hover:text-body"
                  >
                    {Icon ? (
                      <Icon
                        className="mt-0.5 size-3 shrink-0"
                        aria-hidden="true"
                      />
                    ) : null}
                    <span className="line-clamp-2">{backlink.title}</span>
                  </RouterLink>
                </li>
              );
            })}
          </ul>
        </nav>
      ) : null}

      {related.length > 0 ? (
        <nav aria-label="Similar documents">
          {/* "Similar", not "Related": these come from embeddings, not from
              links — the links are the "Linked from" list above. */}
          <RailHeading>Similar</RailHeading>
          <ul className="border-l border-border">
            {related.map((hit) => {
              const Icon = isDocType(hit.type)
                ? DOC_TYPE_INFO[hit.type].icon
                : undefined;
              return (
                <li key={hit.path}>
                  <RouterLink
                    to={docHref(hit.path)}
                    title={`${hit.title} (${hit.type}) — similarity ${hit.score ? hit.score.toFixed(2) : "?"}`}
                    className="-ml-px flex items-start gap-1.5 border-l border-transparent py-0.5 pr-1 pl-2 text-xs leading-snug text-muted hover:border-border hover:text-body"
                  >
                    {Icon ? (
                      <Icon
                        className="mt-0.5 size-3 shrink-0"
                        aria-hidden="true"
                      />
                    ) : null}
                    <span className="line-clamp-2">{hit.title}</span>
                  </RouterLink>
                </li>
              );
            })}
          </ul>
        </nav>
      ) : null}
    </div>
  );
}

function RailHeading({ children }: { children: string }) {
  return (
    <h2 className="mb-1.5 text-[10px] font-semibold tracking-wider text-muted uppercase">
      {children}
    </h2>
  );
}

/** The heading currently being read, by whichever signal the mode provides. */
function useActiveHeading(
  headings: Heading[],
  mode: "rendered" | "source",
  activeLine: number | undefined,
): string | null {
  const [visibleId, setVisibleId] = useState<string | null>(null);

  useEffect(() => {
    if (mode !== "rendered" || headings.length === 0) return;
    const elements = headings
      .map((heading) => document.getElementById(heading.id))
      .filter((element): element is HTMLElement => element !== null);
    if (elements.length === 0) return;

    // Headings are "current" from the moment they reach the top band of the
    // viewport; the bottom margin keeps later ones from stealing the highlight.
    const observer = new IntersectionObserver(
      (entries) => {
        const onScreen = entries.filter((entry) => entry.isIntersecting);
        if (onScreen.length === 0) return;
        const topmost = onScreen.reduce((best, entry) =>
          entry.boundingClientRect.top < best.boundingClientRect.top
            ? entry
            : best,
        );
        setVisibleId(topmost.target.id);
      },
      { rootMargin: "0px 0px -70% 0px", threshold: 0 },
    );
    for (const element of elements) observer.observe(element);
    return () => observer.disconnect();
  }, [headings, mode]);

  if (mode === "source") {
    if (activeLine === undefined) return null;
    // The last heading at or above the editor's top visible line.
    let current: string | null = null;
    for (const heading of headings) {
      if (heading.line <= activeLine) current = heading.id;
      else break;
    }
    return current ?? headings[0]?.id ?? null;
  }
  return visibleId ?? headings[0]?.id ?? null;
}

// ---- Below lg: the same sections under the note ----

interface DocumentRailCompactProps {
  openTasks?: Task[];
  waitingOn?: Task[];
  decisions?: Decision[];
  prepPath?: string;
}

/**
 * The rail's entity sections for a screen too narrow for the rail: folded
 * sections under the note, each headed with its count. Prep starts open on
 * a meeting (it is what the page is for in the minute before); the rest
 * start closed so a long list never buries the note's own end.
 */
export function DocumentRailCompact({
  openTasks = [],
  waitingOn = [],
  decisions = [],
  prepPath,
}: DocumentRailCompactProps) {
  const owed = waitingOn ?? [];
  const owedIds = new Set(owed.map((task) => task.id));
  const tasks = (openTasks ?? []).filter((task) => !owedIds.has(task.id));
  if (!prepPath && owed.length === 0 && tasks.length === 0 && decisions.length === 0) {
    return null;
  }
  return (
    <div className="mt-8 flex flex-col border-t border-border lg:hidden print:hidden">
      {prepPath ? (
        <Fold title="Prep" open>
          <MeetingPrepView target={{ path: prepPath }} variant="rail" />
        </Fold>
      ) : null}
      {owed.length > 0 ? (
        <Fold title="Waiting on them" count={owed.length}>
          <OwedList owed={owed} />
        </Fold>
      ) : null}
      {tasks.length > 0 ? (
        <Fold title="Open tasks" count={tasks.length}>
          <OpenTaskList tasks={tasks} />
        </Fold>
      ) : null}
      {decisions.length > 0 ? (
        <Fold title="Decisions" count={decisions.length}>
          <DecisionList decisions={decisions} />
        </Fold>
      ) : null}
    </div>
  );
}

/** One folding section: a thumb-sized summary row over its list. */
function Fold({
  title,
  count,
  open = false,
  children,
}: {
  title: string;
  count?: number;
  open?: boolean;
  children: ReactNode;
}) {
  return (
    <details open={open} className="group border-b border-border">
      <summary className="flex h-11 cursor-pointer list-none items-center gap-1.5 text-[10px] font-semibold uppercase tracking-wider text-muted [&::-webkit-details-marker]:hidden">
        <ChevronRight
          className="size-3 transition-transform group-open:rotate-90"
          aria-hidden="true"
        />
        {title}
        {count !== undefined ? (
          <span className="font-mono font-normal">{count}</span>
        ) : null}
      </summary>
      <div className="pb-3">{children}</div>
    </details>
  );
}

// ---- Lists shared by the rail and its small-screen form ----

/** What a person or company owes, with how long each has waited. */
function OwedList({ owed }: { owed: Task[] }) {
  return (
    <ul className="border-l border-border">
      {owed.map((task) => {
        const wait = task.waiting_for;
        return (
          <li
            key={task.id}
            className="[contain-intrinsic-size:auto_1.25rem] [content-visibility:auto]"
          >
            <RouterLink
              to={docHref(task.doc_path)}
              title={`${task.text} — in ${task.doc_title}${wait?.since ? `, waiting since ${wait.since}` : ""}`}
              className="-ml-px flex items-start gap-1.5 border-l border-transparent py-0.5 pr-1 pl-2 text-xs leading-snug text-muted hover:border-border hover:text-body"
            >
              <Hourglass
                className="mt-0.5 size-3 shrink-0"
                aria-hidden="true"
              />
              <span className="line-clamp-2">
                {task.text}
                {wait?.days != null ? (
                  <span
                    className={`ml-1 font-mono whitespace-nowrap ${wait.stale ? "text-danger" : "text-muted"}`}
                  >
                    {wait.days}d
                  </span>
                ) : null}
              </span>
            </RouterLink>
          </li>
        );
      })}
    </ul>
  );
}

/** Open tasks elsewhere in the vault that name this entity. */
function OpenTaskList({ tasks }: { tasks: Task[] }) {
  return (
    <ul className="border-l border-border">
      {tasks.map((task) => (
        <li
          key={task.id}
          className="[contain-intrinsic-size:auto_1.25rem] [content-visibility:auto]"
        >
          <RouterLink
            to={docHref(task.doc_path)}
            title={`${task.text} — in ${task.doc_title}${task.due ? `, due ${task.due}` : ""}`}
            className="-ml-px flex items-start gap-1.5 border-l border-transparent py-0.5 pr-1 pl-2 text-xs leading-snug text-muted hover:border-border hover:text-body"
          >
            <Square
              className="mt-0.5 size-3 shrink-0"
              aria-hidden="true"
            />
            <span className="line-clamp-2">
              {task.text}
              {task.due ? (
                <span className="ml-1 whitespace-nowrap text-muted">
                  {task.due.slice(5)}
                </span>
              ) : null}
            </span>
          </RouterLink>
        </li>
      ))}
    </ul>
  );
}

/** Decisions about this entity, newest first, capped with a way to the log. */
function DecisionList({ decisions }: { decisions: Decision[] }) {
  return (
    <>
      <ul className="border-l border-border">
        {decisions.slice(0, MAX_RAIL_DECISIONS).map((decision) => (
          <li key={`${decision.path}:${decision.line}`}>
            <RouterLink
              to={docHref(decision.path)}
              title={`${decision.text} — ${decision.date}, in ${decision.title}`}
              className="-ml-px flex items-start gap-1.5 border-l border-transparent py-0.5 pr-1 pl-2 text-xs leading-snug text-muted hover:border-border hover:text-body"
            >
              <Gavel
                className="mt-0.5 size-3 shrink-0"
                aria-hidden="true"
              />
              <span className="line-clamp-2">
                {plainDecisionText(decision.text)}
                <span className="ml-1 whitespace-nowrap font-mono text-[10px]">
                  {decision.date}
                </span>
              </span>
            </RouterLink>
          </li>
        ))}
      </ul>
      {decisions.length > MAX_RAIL_DECISIONS ? (
        <RouterLink
          to="/decisions"
          className="mt-1 block pl-2 text-[11px] text-muted hover:text-accent"
        >
          All decisions ({decisions.length})
        </RouterLink>
      ) : null}
    </>
  );
}
