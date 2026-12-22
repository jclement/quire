// TanStack Query bindings for the API: query keys, hooks, and the optimistic
// task-toggle mutation. All cache keys are defined here so the SSE hook and
// mutations invalidate the same names the views read.
import { useEffect } from "react";
import {
  useMutation,
  useQuery,
  useQueryClient,
  type QueryClient,
} from "@tanstack/react-query";
import {
  api,
  type DecisionParams,
  type ListDocumentsParams,
} from "./client.ts";
import { primaryArea } from "../lib/area.ts";
import type {
  Task,
  TaskEdit,
  TaskView,
  SearchMode,
  Document,
} from "./types.ts";
import { useUi } from "../keys/UiContext.tsx";

export const queryKeys = {
  health: ["health"] as const,
  documents: (params: ListDocumentsParams) => ["documents", params] as const,
  document: (path: string) => ["document", path] as const,
  search: (q: string, mode: SearchMode = "text") =>
    ["search", mode, q] as const,
  related: (path: string) => ["related", path] as const,
  semanticStatus: ["semantic-status"] as const,
  tasks: (view: TaskView, area = "") => ["tasks", view, area] as const,
  // Under "tasks" so every task mutation's invalidation reaches it.
  waitingGroups: (area = "") => ["tasks", "waiting-groups", area] as const,
  today: ["today"] as const,
  todayIn: (area: string) => ["today", area] as const,
  areas: ["areas"] as const,
  calendar: (month: string) => ["calendar", month] as const,
  shares: ["shares"] as const,
  workItems: ["work-items"] as const,
};

/** Fetched once for the footer version — never polled (per the API contract). */
export function useHealth() {
  return useQuery({
    queryKey: queryKeys.health,
    queryFn: api.health,
    staleTime: Infinity,
    retry: false,
  });
}

/** Lists within the current area unless the caller sets one explicitly. */
export function useDocumentList(params: ListDocumentsParams, enabled = true) {
  const area = useEffectiveArea();
  const scoped = { ...params, area: params.area ?? area };
  return useQuery({
    queryKey: queryKeys.documents(scoped),
    queryFn: () => api.listDocuments(scoped),
    enabled,
  });
}

export function useTemplates() {
  return useQuery({ queryKey: ["templates"], queryFn: api.listTemplates });
}

export function useAreas() {
  return useQuery({ queryKey: queryKeys.areas, queryFn: api.listAreas });
}

/**
 * Areas are opt-in: nothing area-shaped shows until two or more are defined
 * in Settings. With fewer, the switcher's stored value is ignored so a
 * choice made before areas were removed cannot keep silently filtering.
 */
export function useAreasEnabled(): boolean {
  const areas = useAreas();
  return (areas.data ?? []).filter((a) => a.defined).length >= 2;
}

/** The area every list should be narrowed to right now ("" = all). */
export function useEffectiveArea(): string {
  const { area } = useUi();
  return useAreasEnabled() ? area : "";
}

/**
 * The area a newly created document should file under: the one being
 * looked at, when that is exactly one real area. Several areas selected,
 * "All areas", or areas switched off all mean "let it inherit or stay
 * unfiled" — guessing between two areas would be worse than not guessing.
 */
export function useDefaultArea(): string | undefined {
  const area = primaryArea(useEffectiveArea());
  return area === "" ? undefined : area;
}

export function useDocument(path: string) {
  return useQuery({
    queryKey: queryKeys.document(path),
    queryFn: () => api.getDocument(path),
  });
}

export function useSearch(q: string, mode: SearchMode = "text") {
  const area = useEffectiveArea();
  // The search grammar carries the area itself, so a typed area: wins over
  // the switcher and the URL stays the whole query. Semantic mode has no
  // grammar; the area rides along as a query parameter instead.
  const scoped =
    mode === "text" && area && !/\barea:/.test(q) ? `${q} area:${area}` : q;
  return useQuery({
    queryKey: queryKeys.search(
      mode === "semantic" ? `${scoped}|${area}` : scoped,
      mode,
    ),
    queryFn: () => api.search(scoped, mode, mode === "semantic" ? area : ""),
    enabled: q.trim().length > 0,
  });
}

/** The app's time zone. Unset on a fresh install, so the first browser to
 * open the app hands over its own — the container's clock is UTC, and
 * "today's note" in UTC is yesterday's or tomorrow's for most people. */
export function useTimezone() {
  return useQuery({
    queryKey: ["timezone"],
    queryFn: api.timezone,
    staleTime: 60_000,
  });
}

export function useTimezoneSync(): void {
  const queryClient = useQueryClient();
  const tz = useTimezone();
  useEffect(() => {
    if (!tz.data || tz.data.timezone !== "") return;
    let browser = "";
    try {
      browser = Intl.DateTimeFormat().resolvedOptions().timeZone ?? "";
    } catch {
      return;
    }
    if (!browser) return;
    // Best effort and retried on every load while the setting is empty, so
    // a failure is logged rather than toasted — a server that rejects this
    // browser's zone name would otherwise raise the same toast forever.
    void api
      .setTimezone(browser)
      .then((info) => queryClient.setQueryData(["timezone"], info))
      .catch((error: unknown) =>
        console.warn("could not adopt the browser's time zone", browser, error),
      );
  }, [tz.data, queryClient]);
}

/** The work-item link template (Settings); rarely changes, so cached. */
export function useWorkItems() {
  return useQuery({
    queryKey: queryKeys.workItems,
    queryFn: api.workItems,
    staleTime: 60_000,
  });
}

/** The template alone: "" while loading, on error, or when links are off. */
export function useWorkItemTemplate(): string {
  return useWorkItems().data?.url_template ?? "";
}

/** Every tag in the vault with its count; feeds the tag chip typeahead. */
export function useTags() {
  return useQuery({
    queryKey: ["tags"],
    queryFn: api.listTags,
    staleTime: 30_000,
  });
}

/** Whether the server has an embeddings key — gates every semantic UI. */
export function useSemanticEnabled(): boolean {
  return useHealth().data?.semantic_search === true;
}

/** Whether a vision model is configured — gates the screenshot-description UI. */
export function useVisionEnabled(): boolean {
  return useHealth().data?.vision === true;
}

export function useRelated(path: string, enabled: boolean) {
  return useQuery({
    queryKey: queryKeys.related(path),
    queryFn: () => api.related(path),
    enabled,
    staleTime: 60_000,
  });
}

export function useSemanticStatus(enabled: boolean) {
  return useQuery({
    queryKey: queryKeys.semanticStatus,
    queryFn: api.semanticStatus,
    enabled,
    refetchInterval: (query) => (query.state.data?.pending ? 2_000 : false),
  });
}

export function useTasks(view: TaskView, enabled = true) {
  const area = useEffectiveArea();
  return useQuery({
    queryKey: queryKeys.tasks(view, area),
    queryFn: () => api.listTasks(view, area),
    enabled,
  });
}

/** The Waiting view's groups: who owes what, oldest first. */
export function useWaitingGroups() {
  const area = useEffectiveArea();
  return useQuery({
    queryKey: queryKeys.waitingGroups(area),
    queryFn: () => api.waitingGroups(area),
  });
}

export function useToday() {
  const area = useEffectiveArea();
  return useQuery({
    queryKey: queryKeys.todayIn(area),
    queryFn: () => api.today(area),
  });
}

/** One month of the calendar; the month key ("YYYY-MM") is the cache key. */
export function useCalendar(month: string) {
  return useQuery({
    queryKey: queryKeys.calendar(month),
    queryFn: () => api.calendar(month),
  });
}

/** The decision log, narrowed to the current area unless one is given. */
export function useDecisions(params: DecisionParams, enabled = true) {
  const area = useEffectiveArea();
  const scoped = { ...params, area: params.area ?? area };
  return useQuery({
    queryKey: ["decisions", scoped],
    queryFn: () => api.listDecisions(scoped),
    enabled,
  });
}

/** Invalidates every cache a task state change can affect. The weekly
 * review and the journal render tasks too; leaving them out left a task
 * ticked on either page showing unticked. */
export function invalidateTaskCaches(queryClient: QueryClient): void {
  void queryClient.invalidateQueries({ queryKey: ["tasks"] });
  void queryClient.invalidateQueries({ queryKey: queryKeys.today });
  void queryClient.invalidateQueries({ queryKey: ["document"] });
  void queryClient.invalidateQueries({ queryKey: ["weekly"] });
  void queryClient.invalidateQueries({ queryKey: ["journal"] });
}

/**
 * Task toggle with optimistic flip: the checkbox changes instantly, reconciles
 * with the server response, and rolls back if the write fails.
 */
export function useToggleTask() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (task: Task) => api.toggleTask(task.id, !task.done),
    onMutate: async (task) => {
      await queryClient.cancelQueries({ queryKey: ["tasks"] });
      const snapshots = queryClient.getQueriesData<Task[]>({
        queryKey: ["tasks"],
      });
      for (const [key, tasks] of snapshots) {
        if (!tasks) continue;
        queryClient.setQueryData(
          key,
          tasks.map((candidate) =>
            candidate.id === task.id
              ? { ...candidate, done: !candidate.done }
              : candidate,
          ),
        );
      }
      return { snapshots };
    },
    onError: (_error, _task, context) => {
      for (const [key, tasks] of context?.snapshots ?? []) {
        queryClient.setQueryData(key, tasks);
      }
    },
    onSettled: () => invalidateTaskCaches(queryClient),
  });
}

/**
 * Task field edits (snooze, priority). Not optimistic: an edit can change the
 * content-derived task id, so we adopt the server's answer via invalidation
 * rather than patching caches under a stale id.
 */
export function useEditTask() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: { id: string; edit: TaskEdit }) =>
      api.editTask(input.id, input.edit),
    onSettled: () => invalidateTaskCaches(queryClient),
  });
}

/**
 * Task → note. The source document and the new note both change, and the
 * task leaves every list, so everything task- or document-shaped refetches.
 */
export function useTaskToNote() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: { id: string; title: string; area?: string }) =>
      api.taskToNote(input.id, input.title, input.area),
    // The dialog shows the failure beside its button.
    meta: { inlineError: true },
    onSettled: () => {
      invalidateTaskCaches(queryClient);
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
    },
  });
}

export function useShares() {
  return useQuery({ queryKey: queryKeys.shares, queryFn: api.listShares });
}

/**
 * Entity linking from the properties strip (add or remove one wikilink in a
 * frontmatter key). The response is the rewritten document, so it seeds the
 * cache directly; invalidation then reconciles the lists it can appear in.
 */
/**
 * Hooks around a frontmatter write made from the properties strip while
 * the editor is open: flush the buffer first (so the server rewrites what
 * is on screen), then load the server's file back into the editor. before
 * rejects when the buffer could not be saved, and the write is then not made.
 */
export interface StripSync {
  before: () => Promise<void>;
  after: (doc: Document) => void;
}

export function useLinkEntity(path: string, sync?: StripSync) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (input: {
      key: string;
      target: string;
      remove?: boolean;
    }) => {
      await sync?.before();
      return api.link(path, input.key, input.target, input.remove ?? false);
    },
    onSuccess: (doc) => {
      queryClient.setQueryData(queryKeys.document(path), doc);
      sync?.after(doc);
    },
    onSettled: () => {
      void queryClient.invalidateQueries({
        queryKey: queryKeys.document(path),
      });
      void queryClient.invalidateQueries({ queryKey: ["documents"] });
    },
  });
}

/** Quick capture: new task into today's daily note. */
export function useCreateTask() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (input: { text: string; due?: string }) =>
      api.createTask(input.text, input.due),
    onSuccess: () => invalidateTaskCaches(queryClient),
  });
}
