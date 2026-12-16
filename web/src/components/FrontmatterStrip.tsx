import { AreaDot } from "./AreaDot.tsx";
import { AreaPicker } from "./AreaPicker.tsx";
import { areaColorVar } from "../lib/area.ts";
import { useQueryClient } from "@tanstack/react-query";
import { queryKeys, useAreas, useAreasEnabled } from "../api/queries.ts";
// The properties strip under a document's title: frontmatter as dense
// key:value chips, never rendered as markdown. The relationship keys for this
// document's type (a meeting's people/project/company, a person's company)
// are editable in place — each stored link is a chip that opens the document
// and removes with ×, and "+" opens a typeahead over documents of the
// matching type that can also create the one you were looking for.
//
// Writes go through POST /link, which is idempotent and owns the rules about
// which keys hold a scalar and which hold a list; the response is the
// rewritten document, so the page updates from the server's own answer.
//
// This stays a strip, not a form: the controls are chip-scale at every width.
// Editing frontmatter on a phone is possible but the editor is the better
// place for it, per DESIGN.md's "serious editing is a desktop activity".
import { Link as RouterLink } from "@tanstack/react-router";
import { useMutation } from "@tanstack/react-query";
import { Hash, Plus, X } from "lucide-react";
import { useState } from "react";
import { api, errorMessage } from "../api/client.ts";
import {
  useDocumentList,
  useLinkEntity,
  useTags,
  type StripSync,
  useDefaultArea,
} from "../api/queries.ts";
import type { DocMeta, Document, ProjectStatus } from "../api/types.ts";
import {
  typeaheadRows,
  useTypeahead,
  type TypeaheadRow,
} from "../lib/typeahead.ts";
import { PROJECT_STATUSES, STATUS_INFO } from "../lib/projects.ts";
import { docHref, DOC_TYPE_INFO } from "../lib/docs.ts";
import {
  linkKeysFor,
  linkTargets,
  resolvedTargets,
  type LinkKey,
} from "../lib/entityLinks.ts";
import { formatShortDate, todayISO } from "../lib/dates.ts";
import { noAutofill } from "../lib/noAutofill.ts";
import { useDebouncedValue } from "../lib/useDebouncedValue.ts";

const TYPEAHEAD_LIMIT = 8;
const TYPEAHEAD_DEBOUNCE_MS = 150;

export function FrontmatterStrip({
  doc,
  sync,
}: {
  doc: Document;
  /** Present while the editor is open: flush before, adopt after. */
  sync?: StripSync;
}) {
  const defaultArea = useDefaultArea();
  const linkEntity = useLinkEntity(doc.path, sync);
  const [addingKey, setAddingKey] = useState<string | null>(null);

  const linkKeys = linkKeysFor(doc.type);
  const editable = new Set(linkKeys.map((linkKey) => linkKey.key));
  // Everything else stays read-only: title is the heading, and a key this
  // type doesn't declare (a tag list, a due date) isn't a relationship.
  // Tags have their own chips; the area has its badge.
  // A project's status has its own chip, which also shows the date it
  // closed; its board rank is the board's business.
  const projectKeys = doc.project ? PROJECT_KEYS : NO_KEYS;
  const entries = Object.entries(doc.frontmatter).filter(
    ([key]) =>
      key !== "title" &&
      key !== "tags" &&
      key !== "area" &&
      !editable.has(key) &&
      !projectKeys.has(key),
  );
  const areasEnabled = useAreasEnabled();
  const showArea = areasEnabled && doc.type !== "daily";

  // A person or company created from here files where this document is —
  // its own area when it has one, else the area being looked at.
  const newDocArea = doc.area || defaultArea;
  const resolved = resolvedTargets(doc.links);
  const apply = (key: string, target: string, remove = false) => {
    setAddingKey(null);
    linkEntity.mutate({ key, target, remove });
  };

  return (
    <div className="mb-3 flex flex-wrap items-start gap-1.5 border-b border-border pb-3">
      {doc.project ? <StatusChip doc={doc} sync={sync} /> : null}
      {showArea ? <AreaChip doc={doc} sync={sync} /> : null}
      <TagChips
        doc={doc}
        sync={sync}
        adding={addingKey === "tags"}
        onAdding={(open) => setAddingKey(open ? "tags" : null)}
      />
      {linkKeys.map((linkKey) => (
        <LinkKeyChips
          key={linkKey.key}
          linkKey={linkKey}
          targets={linkTargets(doc.frontmatter[linkKey.key])}
          resolved={resolved}
          adding={addingKey === linkKey.key}
          onAdding={(open) => setAddingKey(open ? linkKey.key : null)}
          area={newDocArea}
          onLink={(target) => apply(linkKey.key, target)}
          onUnlink={(target) => apply(linkKey.key, target, true)}
        />
      ))}
      {entries.map(([key, value]) => (
        <span key={key} className={`${CHIP_CLASSES} max-w-full`}>
          <span className="text-muted">{key}:</span>
          <span className="truncate text-body">
            {formatFrontmatterValue(value)}
          </span>
        </span>
      ))}
    </div>
  );
}

const PROJECT_KEYS = new Set(["status", "completed", "cancelled", "rank"]);
const NO_KEYS = new Set<string>();

/** The shell every property shares — one dense bordered pill. On paper the
 * pill dissolves: the values are worth printing, the chrome around them is
 * not. min-h is the height of a chip with a button in it, so a read-only
 * value (status, due) lines up with tags and links beside it. */
const CHIP_CLASSES =
  "inline-flex min-h-[22px] items-center gap-1 rounded border border-border bg-raised px-1.5 py-0.5 font-mono text-[10px] print:rounded-none print:border-0 print:bg-transparent print:px-0";

function formatFrontmatterValue(value: unknown): string {
  if (Array.isArray(value)) return value.map(String).join(", ");
  if (value === null || value === undefined) return "—";
  if (typeof value === "object") return JSON.stringify(value);
  return String(value);
}

function LinkKeyChips({
  linkKey,
  targets,
  resolved,
  adding,
  onAdding,
  area,
  onLink,
  onUnlink,
}: {
  linkKey: LinkKey;
  targets: string[];
  resolved: Map<string, string>;
  adding: boolean;
  onAdding: (open: boolean) => void;
  /** Files a document created from the typeahead; undefined for none. */
  area: string | undefined;
  onLink: (target: string) => void;
  onUnlink: (target: string) => void;
}) {
  // A scalar key holds one link, so it only offers "+" while it is empty —
  // changing it is remove-then-add rather than a silent overwrite.
  const canAdd = !linkKey.singular || targets.length === 0;
  // A div, not a span: the popover below it is block content.
  return (
    <div
      // A key with nothing linked is an invitation to link something, which is
      // an edit affordance — on paper it would print as a bare "people:".
      className={`${CHIP_CLASSES} relative max-w-full ${
        targets.length === 0 ? "print:hidden" : ""
      }`}
    >
      <span className="text-muted">{linkKey.key}:</span>
      {targets.map((target) => (
        <LinkChip
          key={target}
          target={target}
          path={resolved.get(target.toLowerCase())}
          onRemove={() => onUnlink(target)}
        />
      ))}
      {canAdd ? (
        <button
          type="button"
          onClick={() => onAdding(!adding)}
          aria-label={`Add ${linkKey.key} to this document`}
          aria-expanded={adding}
          className="-my-0.5 flex items-center rounded p-1 text-muted hover:bg-hover hover:text-heading print:hidden"
        >
          <Plus className="size-3" aria-hidden="true" />
        </button>
      ) : null}
      {adding ? (
        <AddLinkPopover
          linkKey={linkKey}
          area={area}
          onClose={() => onAdding(false)}
          onPick={onLink}
        />
      ) : null}
    </div>
  );
}

function LinkChip({
  target,
  path,
  onRemove,
}: {
  target: string;
  path: string | undefined;
  onRemove: () => void;
}) {
  return (
    <span className="inline-flex min-w-0 items-center gap-0.5 rounded-sm bg-hover px-1 print:bg-transparent print:px-0">
      {path ? (
        <RouterLink
          to={docHref(path)}
          className="truncate text-body hover:text-accent"
        >
          {target}
        </RouterLink>
      ) : (
        <span
          className="truncate text-muted"
          title="No document links here yet"
        >
          {target}
        </span>
      )}
      <button
        type="button"
        onClick={onRemove}
        aria-label={`Unlink ${target}`}
        className="-my-0.5 flex shrink-0 items-center rounded p-1 text-muted hover:text-danger print:hidden"
      >
        <X className="size-2.5" aria-hidden="true" />
      </button>
    </span>
  );
}

/**
 * Typeahead over documents of one type, with a create-if-missing row so a
 * person who doesn't have a page yet isn't a dead end. Picking hands the
 * title back — the server resolves it to a wikilink.
 */
function AddLinkPopover({
  linkKey,
  area,
  onClose,
  onPick,
}: {
  linkKey: LinkKey;
  area: string | undefined;
  onClose: () => void;
  onPick: (target: string) => void;
}) {
  const [text, setText] = useState("");
  const typed = text.trim();
  const query = useDebouncedValue(typed, TYPEAHEAD_DEBOUNCE_MS);
  const matches = useDocumentList({
    type: linkKey.type,
    q: query,
    limit: TYPEAHEAD_LIMIT,
  });
  const info = DOC_TYPE_INFO[linkKey.type];

  const create = useMutation({
    meta: { inlineError: true },
    mutationFn: (title: string) =>
      api.createDocument(linkKey.type, title, undefined, area),
    onSuccess: (created) => onPick(created.title),
  });

  const found = matches.data ?? [];
  const exact = found.some(
    (match) => match.title.toLowerCase() === typed.toLowerCase(),
  );
  const canCreate = typed.length > 0 && !exact && !create.isPending;
  const rows = typeaheadRows(found, canCreate);
  const typeahead = useTypeahead(typed, rows.length);
  // Until the debounced query catches up, the rows on screen were found
  // for older text: Enter then would link whoever matched a moment ago.
  const stale = typed !== query;

  const choose = (row: TypeaheadRow<DocMeta> | undefined) => {
    if (!row) return;
    if (row.kind === "match") onPick(row.item.title);
    else create.mutate(typed);
  };

  return (
    <>
      {/* Click-away layer under the popover. */}
      <div
        className="fixed inset-0 z-10"
        aria-hidden="true"
        onClick={onClose}
      />
      <div
        role="dialog"
        aria-label={`Add ${linkKey.key}`}
        onKeyDown={(event) => {
          if (event.key === "Escape") {
            event.stopPropagation();
            onClose();
          }
          if (typeahead.handleArrow(event.key)) event.preventDefault();
          if (event.key === "Enter") {
            event.preventDefault();
            if (!stale) choose(rows[typeahead.active]);
          }
        }}
        className="absolute top-full left-0 z-20 mt-1 w-56 rounded border border-border bg-raised py-1 font-sans shadow-lg"
      >
        <div className="border-b border-border px-2 pb-1 focus-within:border-accent">
          <input
            autoFocus
            value={text}
            onChange={(event) => setText(event.target.value)}
            placeholder={`${info.label} name…`}
            aria-label={`Search ${info.plural.toLowerCase()}`}
            {...noAutofill(`link-${linkKey.key}`)}
            className="field-bare h-7 w-full bg-transparent text-xs text-heading outline-none placeholder:text-muted"
          />
        </div>
        <ul className="max-h-48 overflow-y-auto">
          {found.map((match, index) => (
            <li key={match.path}>
              <button
                type="button"
                onClick={() => onPick(match.title)}
                aria-current={index === typeahead.active ? "true" : undefined}
                className={`flex h-8 w-full items-center gap-2 px-2 text-left text-xs hover:bg-hover hover:text-heading ${index === typeahead.active ? "bg-hover text-heading" : "text-body"}`}
              >
                <info.icon
                  className="size-3.5 shrink-0 text-muted"
                  aria-hidden="true"
                />
                <span className="truncate">{match.title}</span>
              </button>
            </li>
          ))}
        </ul>
        {canCreate ? (
          <button
            type="button"
            onClick={() => create.mutate(typed)}
            aria-current={
              typeahead.active === found.length ? "true" : undefined
            }
            className={`flex h-8 w-full items-center gap-2 border-t border-border px-2 text-left text-xs hover:bg-hover hover:text-heading ${typeahead.active === found.length ? "bg-hover text-heading" : "text-body"}`}
          >
            <Plus className="size-3.5 shrink-0 text-muted" aria-hidden="true" />
            <span className="truncate">
              Create {info.label.toLowerCase()} “{typed}”
            </span>
          </button>
        ) : null}
        {found.length === 0 && !canCreate ? (
          <p className="px-2 py-2 text-xs text-muted">
            {create.isPending
              ? "Creating…"
              : create.isError
                ? errorMessage(create.error)
                : `No ${info.plural.toLowerCase()} yet — type a name to create one.`}
          </p>
        ) : null}
      </div>
    </>
  );
}

/**
 * Which area the document files under, as a badge: "Area: unassigned", or
 * the area's dot and name in its colour. Clicking opens the picker.
 */
function AreaChip({ doc, sync }: { doc: Document; sync?: StripSync }) {
  const queryClient = useQueryClient();
  const areas = useAreas();
  const [open, setOpen] = useState(false);
  const setArea = useMutation({
    mutationFn: async (area: string) => {
      await sync?.before();
      return api.setFrontmatter(doc.path, { area: area || null });
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(queryKeys.document(doc.path), updated);
      sync?.after(updated);
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
      void queryClient.invalidateQueries({ queryKey: ["areas"] });
    },
  });
  const list = areas.data ?? [];
  // A value the document carries that Settings doesn't know is still offered,
  // so re-filing away from it is one click and it never silently vanishes.
  const choices =
    doc.area && !list.some((a) => a.area === doc.area)
      ? [...list, { area: doc.area, count: 1, color: "slate", defined: false }]
      : list;
  const current = list.find((a) => a.area === doc.area);
  // An inherited area comes through the document's links (a person's
  // company, a note's first person); the badge shows it dashed, and the
  // picker's "no explicit area" row keeps inheriting rather than clearing.
  const inherited = doc.area !== "" && doc.area_from !== "";
  const inheritedFrom = doc.area_from.replace(/^.*\//, "").replace(/\.md$/, "");
  // A flex wrapper (not a block around an inline button) so no baseline gap
  // pushes the badge below its neighbours; h-[22px] is the chips' height.
  return (
    <div className="relative flex">
      <button
        type="button"
        aria-label="Document area"
        aria-expanded={open}
        aria-haspopup="listbox"
        data-inherited={inherited ? "true" : undefined}
        title={
          inherited
            ? `Inherited from ${inheritedFrom} — pick one to override`
            : "Change which area this document files under"
        }
        disabled={setArea.isPending}
        onClick={() => setOpen(!open)}
        className={`${CHIP_CLASSES} h-[22px] cursor-pointer hover:bg-hover disabled:opacity-60 print:hidden ${
          inherited ? "border-dashed" : ""
        }`}
        style={{
          borderColor: doc.area ? areaColorVar(current?.color) : undefined,
        }}
      >
        <span className="text-muted">Area:</span>
        {doc.area ? (
          <>
            <AreaDot color={current?.color} />
            <span className={inherited ? "text-body" : "text-heading"}>
              {doc.area}
            </span>
            {inherited ? <span className="text-muted">· inherited</span> : null}
          </>
        ) : (
          <span className="text-body">unassigned</span>
        )}
      </button>
      {open ? (
        <AreaPicker
          label="Choose area"
          areas={choices}
          selected={inherited ? [] : doc.area ? [doc.area] : []}
          multi={false}
          noneLabel={inherited ? `Inherit (${doc.area})` : "Unassigned"}
          onToggle={(area) => {
            if (area !== doc.area) setArea.mutate(area);
          }}
          onClear={() => {
            if (doc.area && !inherited) setArea.mutate("");
          }}
          onClose={() => setOpen(false)}
        />
      ) : null}
    </div>
  );
}

/**
 * A project's status, as a badge in its colour with the date it closed;
 * clicking opens the five statuses. Setting one goes through the same
 * frontmatter write as everything else here, which is where the server
 * stamps or clears completed:/cancelled:.
 */
function StatusChip({ doc, sync }: { doc: Document; sync?: StripSync }) {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const status = doc.project?.status ?? "active";
  const info = STATUS_INFO[status];
  const setStatus = useMutation({
    mutationFn: async (next: ProjectStatus) => {
      await sync?.before();
      return api.setFrontmatter(doc.path, { status: next });
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(queryKeys.document(doc.path), updated);
      sync?.after(updated);
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
    },
  });
  const closed = doc.project?.closed;
  return (
    <div className="relative flex">
      <button
        type="button"
        aria-label="Project status"
        aria-expanded={open}
        aria-haspopup="listbox"
        title="Change this project's status"
        disabled={setStatus.isPending}
        onClick={() => setOpen(!open)}
        className={`${CHIP_CLASSES} h-[22px] cursor-pointer hover:bg-hover disabled:opacity-60`}
        style={{ borderColor: areaColorVar(info.color) }}
      >
        <span className="text-muted">status:</span>
        <AreaDot color={info.color} />
        <span className="text-heading">{info.label.toLowerCase()}</span>
        {closed ? (
          <span className="text-muted">
            · {formatShortDate(closed, todayISO())}
          </span>
        ) : null}
      </button>
      {open ? (
        <>
          <div
            className="fixed inset-0 z-10"
            aria-hidden="true"
            onClick={() => setOpen(false)}
          />
          <ul
            role="listbox"
            aria-label="Choose status"
            onKeyDown={(event) => {
              if (event.key === "Escape") {
                event.stopPropagation();
                setOpen(false);
              }
            }}
            className="absolute top-full left-0 z-20 mt-1 w-40 rounded border border-border bg-raised py-1 font-sans shadow-lg"
          >
            {PROJECT_STATUSES.map((option) => (
              <li key={option.status}>
                <button
                  type="button"
                  role="option"
                  aria-selected={option.status === status}
                  autoFocus={option.status === status}
                  onClick={() => {
                    setOpen(false);
                    if (option.status !== status) {
                      setStatus.mutate(option.status);
                    }
                  }}
                  className={`flex h-8 w-full items-center gap-2 px-2.5 text-left text-xs hover:bg-hover hover:text-heading ${
                    option.status === status
                      ? "bg-selected text-heading"
                      : "text-body"
                  }`}
                >
                  <AreaDot color={option.color} />
                  {option.label}
                </button>
              </li>
            ))}
          </ul>
        </>
      ) : null}
    </div>
  );
}

/** The frontmatter `tags:` value as a clean list, whatever shape it is in. */
function frontmatterTags(value: unknown): string[] {
  const raw = Array.isArray(value)
    ? value.map(String)
    : typeof value === "string"
      ? value.split(",")
      : [];
  const out: string[] = [];
  for (const item of raw) {
    const tag = item.trim().replace(/^#/, "").toLowerCase();
    if (tag && !out.includes(tag)) out.push(tag);
  }
  return out;
}

/**
 * The document's frontmatter tags as chips — each opens the tag's search and
 * removes with ×, and "+" adds one from the vault's existing tags or as
 * typed. Tags written inline as #tag in the body render there and are not
 * editable here; this is the `tags:` key only.
 */
function TagChips({
  doc,
  sync,
  adding,
  onAdding,
}: {
  doc: Document;
  sync?: StripSync;
  adding: boolean;
  onAdding: (open: boolean) => void;
}) {
  const queryClient = useQueryClient();
  const tags = frontmatterTags(doc.frontmatter.tags);
  const save = useMutation({
    mutationFn: async (next: string[]) => {
      await sync?.before();
      return api.setFrontmatter(doc.path, {
        tags: next.length > 0 ? next : null,
      });
    },
    onSuccess: (updated) => {
      queryClient.setQueryData(queryKeys.document(doc.path), updated);
      sync?.after(updated);
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
      void queryClient.invalidateQueries({ queryKey: ["tags"] });
    },
  });
  const add = (tag: string) => {
    onAdding(false);
    const clean = tag.trim().replace(/^#/, "").toLowerCase();
    if (!clean || tags.includes(clean)) return;
    save.mutate([...tags, clean]);
  };
  return (
    <div
      className={`${CHIP_CLASSES} relative max-w-full ${
        tags.length === 0 ? "print:hidden" : ""
      }`}
    >
      <span className="text-muted">tags:</span>
      {tags.map((tag) => (
        <span
          key={tag}
          className="inline-flex min-w-0 items-center gap-0.5 rounded-sm bg-hover px-1 print:bg-transparent print:px-0"
        >
          <RouterLink
            to="/search"
            search={{ q: `tag:${tag}` }}
            className="truncate text-body hover:text-accent"
          >
            {tag}
          </RouterLink>
          <button
            type="button"
            onClick={() => save.mutate(tags.filter((t) => t !== tag))}
            aria-label={`Remove tag ${tag}`}
            className="-my-0.5 flex shrink-0 items-center rounded p-1 text-muted hover:text-danger print:hidden"
          >
            <X className="size-2.5" aria-hidden="true" />
          </button>
        </span>
      ))}
      <button
        type="button"
        onClick={() => onAdding(!adding)}
        aria-label="Add tag to this document"
        aria-expanded={adding}
        className="-my-0.5 flex items-center rounded p-1 text-muted hover:bg-hover hover:text-heading print:hidden"
      >
        <Plus className="size-3" aria-hidden="true" />
      </button>
      {adding ? (
        <AddTagPopover
          existing={tags}
          onClose={() => onAdding(false)}
          onPick={add}
        />
      ) : null}
    </div>
  );
}

function AddTagPopover({
  existing,
  onClose,
  onPick,
}: {
  existing: string[];
  onClose: () => void;
  onPick: (tag: string) => void;
}) {
  const [text, setText] = useState("");
  const typed = text.trim().replace(/^#/, "").toLowerCase();
  const all = useTags();
  const found = (all.data ?? [])
    .map((t) => t.tag)
    .filter(
      (tag) => !existing.includes(tag) && (typed === "" || tag.includes(typed)),
    )
    .slice(0, TYPEAHEAD_LIMIT);
  const exact = found.includes(typed) || existing.includes(typed);
  const canCreate = typed.length > 0 && !exact;
  const rows = typeaheadRows(found, canCreate);
  const typeahead = useTypeahead(typed, rows.length);
  return (
    <>
      <div
        className="fixed inset-0 z-10"
        aria-hidden="true"
        onClick={onClose}
      />
      <div
        role="dialog"
        aria-label="Add tag"
        onKeyDown={(event) => {
          if (event.key === "Escape") {
            event.stopPropagation();
            onClose();
          }
          if (typeahead.handleArrow(event.key)) event.preventDefault();
          if (event.key === "Enter") {
            event.preventDefault();
            // The highlighted row, which starts on the first match: typing
            // "pro" meaning the existing "project" used to create "pro".
            const row = rows[typeahead.active];
            if (row) onPick(row.kind === "match" ? row.item : typed);
          }
        }}
        className="absolute top-full left-0 z-20 mt-1 w-56 rounded border border-border bg-raised py-1 font-sans shadow-lg"
      >
        <div className="border-b border-border px-2 pb-1 focus-within:border-accent">
          <input
            autoFocus
            value={text}
            onChange={(event) => setText(event.target.value)}
            placeholder="tag…"
            aria-label="Search tags"
            {...noAutofill("tag")}
            className="field-bare h-7 w-full bg-transparent text-xs text-heading outline-none placeholder:text-muted"
          />
        </div>
        <ul className="max-h-48 overflow-y-auto">
          {found.map((tag, index) => (
            <li key={tag}>
              <button
                type="button"
                onClick={() => onPick(tag)}
                aria-current={index === typeahead.active ? "true" : undefined}
                className={`flex h-8 w-full items-center gap-2 px-2 text-left text-xs hover:bg-hover hover:text-heading ${index === typeahead.active ? "bg-hover text-heading" : "text-body"}`}
              >
                <Hash
                  className="size-3.5 shrink-0 text-muted"
                  aria-hidden="true"
                />
                <span className="truncate">{tag}</span>
              </button>
            </li>
          ))}
        </ul>
        {canCreate ? (
          <button
            type="button"
            onClick={() => onPick(typed)}
            aria-current={
              typeahead.active === found.length ? "true" : undefined
            }
            className={`flex h-8 w-full items-center gap-2 border-t border-border px-2 text-left text-xs hover:bg-hover hover:text-heading ${typeahead.active === found.length ? "bg-hover text-heading" : "text-body"}`}
          >
            <Plus className="size-3.5 shrink-0 text-muted" aria-hidden="true" />
            <span className="truncate">Add tag “{typed}”</span>
          </button>
        ) : null}
        {found.length === 0 && !canCreate ? (
          <p className="px-2 py-2 text-xs text-muted">
            No tags yet — type one to add it.
          </p>
        ) : null}
      </div>
    </>
  );
}
