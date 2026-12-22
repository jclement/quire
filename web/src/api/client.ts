// Typed fetch client for /api/v1. All responses use the house envelope
// ({"data":…} / {"error":{code,message}}); every non-2xx becomes a thrown
// ApiError carrying the server's code so callers can branch on e.g. CONFLICT
// without string-matching messages.
import type {
  AgentGuidanceResponse,
  AreaCount,
  AreaDef,
  AttachmentUpload,
  AuditEntry,
  AuthStatus,
  CalendarMonth,
  ConnectedApp,
  Decision,
  DocMeta,
  DocType,
  Document,
  Health,
  PasskeyInfo,
  RecoverResult,
  RegisterFinishResult,
  RenameResult,
  NewToken,
  SearchResult,
  ShareInfo,
  TagCount,
  Task,
  TemplateInfo,
  TaskEdit,
  TaskView,
  TodayPayload,
  TokenInfo,
  WaitingGroup,
  Drawing,
  SemanticStatus,
  SearchMode,
  EmailStatus,
  TimezoneInfo,
  Unwritten,
  WeekPayload,
  WorkItemSettings,
} from "./types.ts";

export class ApiError extends Error {
  readonly code: string;
  readonly status: number;

  constructor(code: string, message: string, status: number) {
    super(message);
    this.name = "ApiError";
    this.code = code;
    this.status = status;
  }
}

/** True when an ApiError is the document-write 409 the editor must handle. */
export function isConflictError(error: unknown): error is ApiError {
  return error instanceof ApiError && error.code === "CONFLICT";
}

/** True when GET /auth/status failed because the server runs without auth
 *  (every /auth/* route 404s in mode "none"); any other failure — offline,
 *  a timeout, the server down — is not an answer about auth at all. */
export function isAuthDisabled(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

/** User-facing message for a failed call; rate limits get a retry-later note. */
export function errorMessage(error: unknown): string {
  if (error instanceof ApiError && error.status === 429) {
    return `${error.message} — wait a minute and try again.`;
  }
  if (error instanceof Error) return error.message;
  return "Something went wrong.";
}

/** How long a call may take before it is given up on. A phone on a weak
 *  signal can hold a socket open forever with nothing arriving, which left
 *  saves and captures spinning (and an in-flight save blocking the next). */
export const REQUEST_TIMEOUT_MS = 30_000;
/** Uploads (photos from a phone's camera, over cellular) get longer. */
export const UPLOAD_TIMEOUT_MS = 120_000;

/** The time limit for one call: longer when it carries a file. */
export function timeoutFor(init?: RequestInit): number {
  return init?.body instanceof FormData
    ? UPLOAD_TIMEOUT_MS
    : REQUEST_TIMEOUT_MS;
}

/** The caller's own abort signal, if any, joined with the time limit. */
function signalFor(init?: RequestInit): AbortSignal {
  const timeout = AbortSignal.timeout(timeoutFor(init));
  return init?.signal ? AbortSignal.any([init.signal, timeout]) : timeout;
}

export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(path, { ...init, signal: signalFor(init) });
  } catch (error) {
    if (error instanceof DOMException && error.name === "TimeoutError") {
      throw new ApiError(
        "TIMEOUT",
        "The quire server took too long to answer — check the connection and try again.",
        0,
      );
    }
    // A caller's own abort is theirs to handle, not a server problem.
    if (error instanceof DOMException && error.name === "AbortError") {
      throw error;
    }
    // Backend down (dev without the Go server) surfaces as a typed error too.
    throw new ApiError("UNREACHABLE", "The quire server is not reachable.", 0);
  }
  if (response.status === 204) return undefined as T;

  const body = await response.json().catch(() => null);
  if (!response.ok) {
    // In passkey mode an expired session turns every call into a 401; the
    // AuthGate listens for this event and re-checks auth status.
    if (response.status === 401) {
      window.dispatchEvent(new Event("quire:unauthorized"));
    }
    const code = body?.error?.code ?? "UNKNOWN";
    const message =
      body?.error?.message ?? `Request failed (${response.status})`;
    throw new ApiError(code, message, response.status);
  }
  return body.data as T;
}

// enrollHeaders carries the optional bootstrap enrollment code. It travels
// in a header, never the URL, so it stays out of proxy and access logs.
function enrollHeaders(code?: string): Record<string, string> {
  const trimmed = code?.trim();
  return trimmed ? { "X-Quire-Enroll-Code": trimmed } : {};
}

export function jsonInit(method: string, payload: unknown): RequestInit {
  return {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(payload),
  };
}

/** Encodes a vault path for use in a URL, keeping its slashes literal. */
function encodeVaultPath(path: string): string {
  return path.split("/").map(encodeURIComponent).join("/");
}

/** Filters for the decision log (GET /api/v1/decisions). */
export interface DecisionParams {
  /** Every word must appear in the decision or its source's title. */
  q?: string;
  /** A vault path (or name): decisions about it, or made in its page. */
  entity?: string;
  area?: string;
}

export interface ListDocumentsParams {
  type?: DocType;
  q?: string;
  limit?: number;
  /** "" = every area, "none" = unclassified, else an area name. */
  area?: string;
}

export const api = {
  health: () => request<Health>("/api/v1/health"),

  listDocuments: (params: ListDocumentsParams = {}) => {
    const query = new URLSearchParams();
    if (params.type) query.set("type", params.type);
    if (params.q) query.set("q", params.q);
    if (params.limit) query.set("limit", String(params.limit));
    if (params.area) query.set("area", params.area);
    const suffix = query.size > 0 ? `?${query}` : "";
    return request<DocMeta[]>(`/api/v1/documents${suffix}`);
  },

  getDocument: (path: string) =>
    request<Document>(`/api/v1/documents/${encodeVaultPath(path)}`),

  putDocument: (path: string, markdown: string, baseSha256: string) =>
    request<Document>(
      `/api/v1/documents/${encodeVaultPath(path)}`,
      jsonInit("PUT", { markdown, base_sha256: baseSha256 }),
    ),

  createDocument: (
    type: DocType,
    title: string,
    markdown?: string,
    area?: string,
    template?: string,
  ) =>
    request<Document>(
      "/api/v1/documents",
      jsonInit("POST", {
        type,
        title,
        ...(markdown ? { markdown } : {}),
        ...(area ? { area } : {}),
        ...(template ? { template } : {}),
      }),
    ),

  listTemplates: () => request<TemplateInfo[]>("/api/v1/templates"),

  installStarterTemplates: () =>
    request<{ written: string[] }>("/api/v1/templates/starter", {
      method: "POST",
    }),

  /** Sets frontmatter keys surgically; a null value removes the key. */
  setFrontmatter: (path: string, values: Record<string, unknown>) =>
    request<Document>(
      `/api/v1/documents/${encodeVaultPath(path)}`,
      jsonInit("PATCH", { set: values }),
    ),

  listAreas: () => request<AreaCount[]>("/api/v1/areas"),

  setAreas: (areas: AreaDef[]) =>
    request<AreaCount[]>("/api/v1/areas", jsonInit("PUT", { areas })),

  /** Deletes the version with this sha; a newer one on disk is a conflict. */
  deleteDocument: (path: string, baseSha: string | undefined) => {
    const query = baseSha ? `?base_sha256=${baseSha}` : "";
    return request<void>(`/api/v1/documents/${encodeVaultPath(path)}${query}`, {
      method: "DELETE",
    });
  },

  /**
   * Adds or removes one entity link in a frontmatter key ("put this person on
   * that meeting"). Idempotent, and the server decides whether the key holds a
   * scalar or a list; `target` is a document title or a `[[wikilink]]`.
   */
  link: (path: string, key: string, target: string, remove = false) =>
    request<Document>(
      "/api/v1/link",
      jsonInit("POST", { path, key, target, ...(remove ? { remove } : {}) }),
    ),

  search: (q: string, mode: SearchMode = "text", area = "") =>
    request<SearchResult[]>(
      `/api/v1/search?q=${encodeURIComponent(q)}` +
        (mode === "semantic" ? "&mode=semantic" : "") +
        (area ? `&area=${encodeURIComponent(area)}` : ""),
    ),

  /** Nearest documents by meaning; 400 unless semantic search is on. */
  related: (path: string) =>
    request<SearchResult[]>(`/api/v1/related?path=${encodeURIComponent(path)}`),

  semanticStatus: () => request<SemanticStatus>("/api/v1/semantic/status"),

  timezone: () => request<TimezoneInfo>("/api/v1/timezone"),
  setTimezone: (timezone: string) =>
    request<TimezoneInfo>("/api/v1/timezone", jsonInit("PUT", { timezone })),

  /** Where AB#2433 / #2433 link; "" url_template = links off. */
  workItems: () => request<WorkItemSettings>("/api/v1/work-items"),
  setWorkItems: (urlTemplate: string) =>
    request<WorkItemSettings>(
      "/api/v1/work-items",
      jsonInit("PUT", { url_template: urlTemplate }),
    ),

  emailStatus: () => request<EmailStatus>("/api/v1/email"),
  sendTestEmail: () =>
    request<{ sent: boolean }>("/api/v1/email/test", jsonInit("POST", {})),

  listTasks: (view: TaskView, area = "") =>
    request<Task[]>(
      `/api/v1/tasks?view=${view}${area ? `&area=${encodeURIComponent(area)}` : ""}`,
    ),

  createTask: (text: string, due?: string, defer?: string) =>
    request<Task>(
      "/api/v1/tasks",
      jsonInit("POST", {
        text,
        ...(due ? { due } : {}),
        ...(defer ? { defer } : {}),
      }),
    ),

  /** Sets done (the opposite of what the checkbox showed when clicked), so
   * a click that lands after another is a no-op rather than an undo. */
  toggleTask: (id: string, done: boolean) =>
    request<Task>(
      `/api/v1/tasks/${encodeURIComponent(id)}/toggle`,
      jsonInit("POST", { done }),
    ),

  editTask: (id: string, edit: TaskEdit) =>
    request<Task>(
      `/api/v1/tasks/${encodeURIComponent(id)}`,
      jsonInit("PATCH", edit),
    ),

  /** The Waiting view: open waits grouped by who owes them, oldest first. */
  waitingGroups: (area = "") =>
    request<WaitingGroup[]>(
      `/api/v1/waiting${area ? `?area=${encodeURIComponent(area)}` : ""}`,
    ),

  /** Files a task as a note, leaving a bullet linking it; returns the note. */
  taskToNote: (id: string, title: string, area?: string) =>
    request<Document>(
      "/api/v1/notes/from-task",
      jsonInit("POST", { id, title, ...(area ? { area } : {}) }),
    ),

  getDaily: (date: string) => request<Document>(`/api/v1/daily/${date}`),

  /** The journal's page of history: daily notes before `before`, newest first. */
  listDaily: (before: string, limit = 10) =>
    request<Document[]>(
      `/api/v1/daily?before=${encodeURIComponent(before)}&limit=${limit}`,
    ),

  listTags: () => request<TagCount[]>("/api/v1/tags"),

  /** Names linked to that have no document yet. */
  unwritten: () => request<Unwritten[]>("/api/v1/unwritten"),

  /** The decision log, newest first; every filter is optional. */
  listDecisions: (params: DecisionParams = {}) => {
    const search = new URLSearchParams();
    if (params.q) search.set("q", params.q);
    if (params.entity) search.set("entity", params.entity);
    if (params.area) search.set("area", params.area);
    const qs = search.toString();
    return request<Decision[]>(`/api/v1/decisions${qs ? `?${qs}` : ""}`);
  },

  /** Adds a name the document answers to, keeping its existing aliases. */
  addAlias: (path: string, alias: string) =>
    request<Document>("/api/v1/aliases", jsonInit("POST", { path, alias })),

  /** Writes the missing next occurrence of a stopped repeating task. */
  restoreRecurrence: (id: string) =>
    request<Task>(
      `/api/v1/tasks/${encodeURIComponent(id)}/restore-recurrence`,
      jsonInit("POST", {}),
    ),

  /** The weekly review; "this" (or "") is the current ISO week. */
  weekReview: (week: string, area = "") =>
    request<WeekPayload>(
      `/api/v1/weekly/${encodeURIComponent(week || "this")}` +
        (area ? `?area=${encodeURIComponent(area)}` : ""),
    ),
  createWeekly: (week: string) =>
    request<Document>(
      `/api/v1/weekly/${encodeURIComponent(week || "this")}`,
      jsonInit("POST", {}),
    ),

  listAudit: (limit = 100) =>
    request<AuditEntry[]>(`/api/v1/audit?limit=${limit}`),

  createDaily: (date: string) =>
    request<Document>(`/api/v1/daily/${date}`, { method: "POST" }),

  today: (area = "") =>
    request<TodayPayload>(
      `/api/v1/today${area ? `?area=${encodeURIComponent(area)}` : ""}`,
    ),

  /** One month of days ("YYYY-MM"), each with its notes, meetings and tasks. */
  calendar: (month: string) =>
    request<CalendarMonth>(
      `/api/v1/calendar?month=${encodeURIComponent(month)}`,
    ),

  agentGuidance: () => request<AgentGuidanceResponse>("/api/v1/agent-guidance"),

  /** Empty text deletes the guidance document. */
  setAgentGuidance: (text: string) =>
    request<AgentGuidanceResponse>(
      "/api/v1/agent-guidance",
      jsonInit("PUT", { text }),
    ),

  listShares: () => request<ShareInfo[]>("/api/v1/shares"),

  createShare: (path: string, expiresInDays?: number) =>
    request<ShareInfo>(
      "/api/v1/shares",
      jsonInit("POST", {
        path,
        ...(expiresInDays ? { expires_in_days: expiresInDays } : {}),
      }),
    ),

  revokeShare: (token: string) =>
    request<void>(`/api/v1/shares/${encodeURIComponent(token)}`, {
      method: "DELETE",
    }),

  // ---- credentials ----

  listTokens: () => request<TokenInfo[]>("/api/v1/tokens"),

  createToken: (name: string, scopes: string[], expiresInDays?: number) =>
    request<NewToken>(
      "/api/v1/tokens",
      jsonInit("POST", {
        name,
        scopes,
        ...(expiresInDays ? { expires_in_days: expiresInDays } : {}),
      }),
    ),

  revokeToken: (prefix: string) =>
    request<void>(`/api/v1/tokens/${encodeURIComponent(prefix)}`, {
      method: "DELETE",
    }),

  listConnectedApps: () => request<ConnectedApp[]>("/api/v1/connected-apps"),

  disconnectApp: (clientId: string) =>
    request<void>(`/api/v1/connected-apps/${encodeURIComponent(clientId)}`, {
      method: "DELETE",
    }),

  rename: (path: string, newPath: string, rewriteLinks: boolean) =>
    request<RenameResult>(
      "/api/v1/rename",
      jsonInit("POST", {
        path,
        new_path: newPath,
        rewrite_links: rewriteLinks,
      }),
    ),

  uploadAttachment: (file: File) => {
    const form = new FormData();
    form.append("file", file);
    return request<AttachmentUpload>("/api/v1/attachments", {
      method: "POST",
      body: form,
    });
  },

  /** A fresh, empty drawing; the server picks the path. */
  createDrawing: (title?: string) =>
    request<Drawing>(
      "/api/v1/drawings",
      jsonInit("POST", { title: title ?? "" }),
    ),

  /** Replaces a drawing's scene and SVG render. */
  saveDrawing: (path: string, scene: Record<string, unknown>, svg: string) =>
    request<Drawing>(
      `/api/v1/drawings/${encodeVaultPath(path)}`,
      jsonInit("PUT", { scene, svg }),
    ),

  /** Files a line of prose in today's note — capture that is not an action. */
  captureNote: (text: string) =>
    request<Document>("/api/v1/capture/note", jsonInit("POST", { text })),

  /** Photo→task capture: any of file/text/due, at least one of file/text. */
  capture: (input: { file?: File; text?: string; due?: string }) => {
    const form = new FormData();
    if (input.file) form.append("file", input.file);
    if (input.text) form.append("text", input.text);
    if (input.due) form.append("due", input.due);
    return request<Task>("/api/v1/capture", { method: "POST", body: form });
  },

  // ---- Auth (404s wholesale when the server runs auth mode "none") ----

  authStatus: () => request<AuthStatus>("/api/v1/auth/status"),

  /** WebAuthn creation options in JSON form; api/auth.ts decodes and calls. */
  authRegisterBegin: (enrollCode?: string) =>
    request<Record<string, unknown>>("/api/v1/auth/register/begin", {
      method: "POST",
      headers: enrollHeaders(enrollCode),
    }),

  authRegisterFinish: (
    name: string,
    credential: unknown,
    enrollCode?: string,
  ) =>
    request<RegisterFinishResult>(
      `/api/v1/auth/register/finish?name=${encodeURIComponent(name)}`,
      {
        ...jsonInit("POST", credential),
        headers: {
          "Content-Type": "application/json",
          ...enrollHeaders(enrollCode),
        },
      },
    ),

  authLoginBegin: () =>
    request<Record<string, unknown>>("/api/v1/auth/login/begin", {
      method: "POST",
    }),

  authLoginFinish: (assertion: unknown) =>
    request<void>("/api/v1/auth/login/finish", jsonInit("POST", assertion)),

  authRecover: (code: string) =>
    request<RecoverResult>("/api/v1/auth/recover", jsonInit("POST", { code })),

  authLogout: () => request<void>("/api/v1/auth/logout", { method: "POST" }),

  listPasskeys: () => request<PasskeyInfo[]>("/api/v1/auth/passkeys"),

  deletePasskey: (id: string) =>
    request<void>(`/api/v1/auth/passkeys/${encodeURIComponent(id)}`, {
      method: "DELETE",
    }),
};
