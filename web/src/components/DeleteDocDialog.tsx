// Delete confirmation for a document. Destructive and therefore always a
// two-step: the dialog names the file, says plainly that the markdown leaves
// the vault, and only then calls DELETE. On success: toast, drop the caches
// that referenced it, and leave the page (back if we came from somewhere in
// the app, else Today).
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Trash2 } from "lucide-react";
import { useState } from "react";
import { api, errorMessage, isConflictError } from "../api/client.ts";
import { queryKeys, useDocument, useHealth } from "../api/queries.ts";
import { useUi } from "../keys/UiContext.tsx";
import { Modal } from "./Modal.tsx";

export function DeleteDocDialog() {
  const { deleteDocPath, setDeleteDocPath } = useUi();
  const close = () => setDeleteDocPath(null);
  return (
    <Modal
      open={deleteDocPath !== null}
      onClose={close}
      variant="center"
      label="Delete document"
    >
      {deleteDocPath !== null ? (
        <DeleteConfirm path={deleteDocPath} close={close} />
      ) : null}
    </Modal>
  );
}

function DeleteConfirm({ path, close }: { path: string; close: () => void }) {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { toast } = useUi();
  // Git backing is the default; only its absence changes the warning.
  const gitBacked = useHealth().data?.git === true;
  // Cached when opened from the document page; the path is the fallback title.
  const doc = useDocument(path);
  const title = doc.data?.title ?? path;
  // The version this dialog opened on. A refetch may bring a newer one while
  // it is open, which the owner has not agreed to delete.
  const [baseSha, setBaseSha] = useState(doc.data?.sha256);
  if (!baseSha && doc.data) setBaseSha(doc.data.sha256);

  const remove = useMutation({
    meta: { inlineError: true },
    mutationFn: (sha: string) => api.deleteDocument(path, sha),
    onError: (error) => {
      if (!isConflictError(error)) return;
      void queryClient.invalidateQueries({
        queryKey: queryKeys.document(path),
      });
    },
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: queryKeys.document(path) });
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
      void queryClient.invalidateQueries({ queryKey: ["search"] });
      void queryClient.invalidateQueries({ queryKey: ["tasks"] });
      void queryClient.invalidateQueries({ queryKey: queryKeys.today });
      toast(`Deleted ${title}`);
      close();
      // history.length > 1 means we arrived from somewhere inside the app.
      if (window.history.length > 1) window.history.back();
      else void navigate({ to: "/today" });
    },
  });

  return (
    <div className="flex flex-col">
      <div className="flex items-start gap-2.5 border-b border-border px-3 py-3">
        <AlertTriangle
          className="mt-0.5 size-4 shrink-0 text-danger"
          aria-hidden="true"
        />
        <div className="min-w-0">
          <h2 className="text-sm font-semibold text-heading">
            Delete {title}?
          </h2>
          <p className="mt-1 text-xs text-muted">
            This removes <span className="font-mono text-body">{path}</span>{" "}
            from the vault. Tasks and backlinks in other notes will point at
            nothing.{" "}
            {gitBacked
              ? "The vault's git history keeps the file, so it can be recovered from there."
              : "This vault is not git-backed, so this is permanent."}
          </p>
        </div>
      </div>
      <div className="flex items-center gap-2 px-3 py-2">
        {remove.isError ? (
          <p className="text-xs text-danger">
            {isConflictError(remove.error)
              ? "Not deleted: this document has changed since you opened it. Close this and check the new version first."
              : errorMessage(remove.error)}
          </p>
        ) : !baseSha && doc.isError ? (
          <p className="text-xs text-danger">
            Couldn&rsquo;t load it to check — {errorMessage(doc.error)}
          </p>
        ) : null}
        <button
          type="button"
          onClick={close}
          className="ml-auto h-8 shrink-0 rounded border border-border px-2.5 text-xs text-body hover:bg-hover hover:text-heading"
        >
          Cancel
        </button>
        <button
          type="button"
          onClick={() => baseSha && remove.mutate(baseSha)}
          disabled={remove.isPending || !baseSha}
          className="flex h-8 shrink-0 items-center gap-1.5 rounded border border-danger bg-danger px-2.5 text-xs font-medium text-white hover:opacity-90 disabled:opacity-50"
        >
          <Trash2 className="size-3.5" aria-hidden="true" />
          {remove.isPending ? "Deleting…" : "Delete"}
        </button>
      </div>
    </div>
  );
}
