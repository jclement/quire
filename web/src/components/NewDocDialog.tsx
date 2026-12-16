// Palette-style create dialog: a title for a new document of a preset type
// (opened by palette "New X" commands or a browse page's New button — state
// lives in UiContext so it survives the palette closing). The server picks the
// path; on success we navigate straight into the new document. The form mounts
// fresh per open.
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { api } from "../api/client.ts";
import { useDefaultArea, useTemplates } from "../api/queries.ts";
import type { DocType } from "../api/types.ts";
import { docHref, DOC_TYPE_INFO } from "../lib/docs.ts";
import { noAutofill } from "../lib/noAutofill.ts";
import { useUi } from "../keys/UiContext.tsx";
import { Modal } from "./Modal.tsx";

export function NewDocDialog() {
  const { newDocType, setNewDocType } = useUi();
  const close = () => setNewDocType(null);
  return (
    <Modal
      open={newDocType !== null}
      onClose={close}
      variant="center"
      label={`New ${newDocType ? DOC_TYPE_INFO[newDocType].label : "document"}`}
    >
      {newDocType !== null ? (
        <NewDocForm type={newDocType} close={close} />
      ) : null}
    </Modal>
  );
}

function NewDocForm({ type, close }: { type: DocType; close: () => void }) {
  const navigate = useNavigate();
  const area = useDefaultArea();
  const queryClient = useQueryClient();
  const [title, setTitle] = useState("");
  // Named templates for this type. The type's default (templates/<type>.md)
  // needs no choosing — it applies on its own — so it is not listed.
  const templates = useTemplates();
  const choices = (templates.data ?? []).filter(
    (t) => t.for === type && !t.default,
  );
  const [template, setTemplate] = useState("");

  const create = useMutation({
    meta: { inlineError: true },
    // A document made while looking at Work is a Work document.
    mutationFn: (input: { title: string }) =>
      api.createDocument(
        type,
        input.title,
        undefined,
        area,
        template || undefined,
      ),
    onSuccess: (doc) => {
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
      close();
      // A brand-new document is there to be written: open it for editing,
      // in whichever of Edit / Split the person used last.
      void navigate({ to: docHref(doc.path), search: { edit: true } });
    },
  });

  const info = DOC_TYPE_INFO[type];
  // A form, so Enter submits from any field: picking a template moves focus
  // to the select, where the title input's own Enter handler used to be out
  // of reach and Enter did nothing.
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (title.trim() && !create.isPending)
      create.mutate({ title: title.trim() });
  };
  return (
    <form onSubmit={submit} aria-label={`New ${info.label}`}>
      <div className="flex items-center gap-2 border-b border-border px-3 focus-within:border-accent">
        <info.icon className="size-4 shrink-0 text-muted" aria-hidden="true" />
        <input
          autoFocus
          value={title}
          onChange={(event) => setTitle(event.target.value)}
          placeholder={`${info.label} title…`}
          aria-label={`New ${info.label} title`}
          {...noAutofill("new-doc-title")}
          className="field-bare h-11 w-full bg-transparent text-sm text-heading outline-none placeholder:text-muted"
        />
      </div>
      {choices.length > 0 ? (
        <label className="flex items-center gap-2 border-b border-border px-3 py-1.5 text-xs text-muted">
          Template
          <select
            aria-label="Template"
            value={template}
            onChange={(event) => setTemplate(event.target.value)}
            className="field-bare h-8 flex-1 rounded border border-border bg-raised px-1.5 text-sm text-heading outline-none focus:border-accent"
          >
            <option value="">Default</option>
            {choices.map((t) => (
              <option key={t.path} value={t.name} title={t.description}>
                {t.name}
                {t.description ? ` — ${t.description}` : ""}
              </option>
            ))}
          </select>
        </label>
      ) : null}
      <div className="flex items-center gap-2 px-3 py-2">
        <p className="flex-1 text-xs text-muted">
          {create.isError
            ? `Couldn't create — ${create.error.message}`
            : "↵ to create and open"}
        </p>
        <button
          type="submit"
          disabled={!title.trim() || create.isPending}
          className="flex h-7 items-center rounded border border-border px-2.5 text-xs text-body hover:bg-hover hover:text-heading disabled:opacity-50"
        >
          {create.isPending ? "Creating…" : "Create"}
        </button>
      </div>
    </form>
  );
}
