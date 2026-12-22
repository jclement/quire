// Package mcp exposes quire to AI agents over the Model Context Protocol
// (Streamable HTTP at /mcp). Every tool is a thin wrapper over the same
// service layer the REST API uses, so an agent can never do anything the API
// couldn't (DESIGN.md decision 5). No tool deletes a document, on purpose:
// the most an agent can take out is a task's line or the lines it names.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"runtime/debug"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/jclement/quire/internal/auth"
	"github.com/jclement/quire/internal/service"
	"github.com/jclement/quire/internal/vault"
	"github.com/jclement/quire/internal/vision"
)

// Auditor records what a tool did. Nil disables auditing (tests).
type Auditor interface {
	RecordAudit(rec auth.AuditRecord) error
}

// HostPolicy is what the /mcp Host check needs to know about how this
// instance is reached.
type HostPolicy struct {
	// BaseURL is QUIRE_BASE_URL, the name clients use.
	BaseURL string
	// TrustedProxies are the peers whose X-Forwarded-Host is believed.
	TrustedProxies []netip.Prefix
}

// Handler returns the Streamable HTTP handler for /mcp. A server is built
// per request rather than once at startup so that guidance the owner edits
// in Settings reaches the next call, with no restart.
//
// The handler is stateless: no Mcp-Session-Id is issued or honoured, and
// every POST is served by a fresh server built for that request's own
// principal. quire never talks to the client first (no sampling,
// elicitation, roots or notifications), so sessions would buy nothing, and
// they cost three things: idle sessions never expired (the SDK's default
// timeout is none), a restart 404'd every connected client, and a request
// presenting another caller's session id ran on the server built for that
// caller — a read-only token borrowing a write token's tools.
//
// The SDK's DNS-rebinding check is replaced by validHost (see there): the
// SDK's refuses every non-loopback Host on a loopback listener, which is
// every request a reverse proxy, tunnel or Tailscale Serve forwards.
func Handler(svc *service.Service, version string, audit Auditor, hosts HostPolicy) http.Handler {
	inner := sdk.NewStreamableHTTPHandler(
		func(r *http.Request) *sdk.Server {
			principal, _ := auth.PrincipalFrom(r)
			return newServer(svc, version, scopesFor(r), principal, audit)
		}, &sdk.StreamableHTTPOptions{
			Stateless:                  true,
			DisableLocalhostProtection: true,
		})
	baseHost := hostOf(hosts.BaseURL)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !validHost(r, baseHost, hosts.TrustedProxies) {
			http.Error(w, fmt.Sprintf("Forbidden: Host %q is not this instance's QUIRE_BASE_URL host", r.Host), http.StatusForbidden)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

// hostOf returns rawURL's hostname in lower case, or "" when it has none.
func hostOf(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// validHost is the DNS-rebinding check, applied where rebinding is the
// threat: a request that arrived on a loopback listener. A hostile page
// whose name now resolves to 127.0.0.1 reaches that listener with its own
// name in Host; quire accepts only the QUIRE_BASE_URL host, a loopback
// name, or — from a trusted proxy — an X-Forwarded-Host naming the base URL
// host (a tunnel that rewrites Host to its target, as Gatecrash does by
// default and cloudflared can, still forwards the public name there).
//
// A non-loopback listener is not checked: proxies routinely rewrite Host
// to the target ("quire:8321"), and there authentication is the gate, as
// it is for every other route.
func validHost(r *http.Request, baseHost string, trusted []netip.Prefix) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil || !isLoopbackAddr(local.String()) {
		return true
	}
	if host := hostname(r.Host); host != "" && (host == baseHost || isLoopbackName(host)) {
		return true
	}
	if forwarded := r.Header.Get("X-Forwarded-Host"); forwarded != "" && auth.FromTrustedProxy(r, trusted) {
		// The proxy's own value is the last one if several were chained.
		parts := strings.Split(forwarded, ",")
		return hostname(strings.TrimSpace(parts[len(parts)-1])) == baseHost
	}
	return false
}

// hostname lower-cases a Host value and strips its port and IPv6 brackets.
func hostname(hostPort string) string {
	host := hostPort
	if h, _, err := net.SplitHostPort(hostPort); err == nil {
		host = h
	}
	return strings.ToLower(strings.Trim(host, "[]"))
}

// isLoopbackName reports whether host (no port) is localhost or a loopback IP.
func isLoopbackName(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isLoopbackAddr reports whether a listener address ("127.0.0.1:8321")
// is a loopback one.
func isLoopbackAddr(addr string) bool {
	return isLoopbackName(hostname(addr))
}

// scopesFor returns what the caller of r is allowed to do. A request that
// never passed the auth middleware carries no principal; that is a
// programming error rather than an anonymous caller (the middleware rejects
// those), so it yields no scopes at all — fail closed, never fail owner.
func scopesFor(r *http.Request) func(scope string) bool {
	principal, ok := auth.PrincipalFrom(r)
	if !ok {
		return func(string) bool { return false }
	}
	return principal.Allows
}

// baseInstructions are the cross-cutting rules every agent gets. The owner's
// own guidance (AGENTS.md in the vault, edited in Settings) is appended.
const baseInstructions = `quire is a personal knowledge and work vault: markdown files on disk with
first-class people, companies, projects, meetings, daily notes and tasks.

Working rules:
- Prefer append_to_document over update_document. update_document replaces the
  whole file, so it must carry the base_sha256 from a get_document you just
  made; a stale hash is rejected rather than clobbering concurrent edits.
  To take lines out of a note, use remove_lines rather than rewriting it.
- A project's status is planned, active, hold, complete or cancelled; set it
  with set_frontmatter (status), which also stamps the closing date.
- Relationships are wikilinks: [[Sarah Chen]] in prose, or frontmatter keys
  (company, people, project). Both are indexed, so either creates a backlink.
- Tasks are markdown checkboxes with an emoji grammar: 📅 due, 🛫 defer,
  ⏫/🔼/🔽 priority, ⏳ waiting (⏳ 2026-09-20 [[Dan Roe]] = waiting on Dan
  since then; without a link right after it, who is the first [[person]] or
  [[company]] linked on the line), 🔁 recurrence, ✅
  completion, and #someday to park one. Toggle them with complete_task rather
  than rewriting the line. A task that will not be done is cancel_task (it
  stays in the note as - [-] with a ❌ date, and leaves every view); one that
  should never have existed — a duplicate, a mistake — is delete_task.
- Start with today for "what should I work on" (it includes the day's
  calendar), and meeting_prep before a meeting (person_context for one
  person) — each answers in one call what would otherwise take several.
- Processing the inbox means every task leaves it: give it a due or defer
  date, delegate it (edit_task waiting_on), park it (#someday), complete it,
  cancel it (cancel_task), or — when it was never an action — task_to_note.
- Decisions are bullets under a "Decisions" heading (meeting notes have one),
  any line tagged #decision (the quick way to log one in today's note), or
  whole documents with decision in frontmatter tags; list_decisions reads
  them all. Check it before re-opening a settled question.
- Never invent a document path; find it with search first.`

// capabilities is what every server advertises. Tools is set to override the
// SDK's default of listChanged: true, a promise quire never keeps: clients
// answer it with a subscriptions/listen request that stays open until they
// disconnect, holding its whole server. Behind a tunnel that does not pass
// the disconnect on, that was forever, and quire grew to 13GB. Without the
// promise the SDK answers such a request at once.
var capabilities = &sdk.ServerCapabilities{
	Logging: &sdk.LoggingCapabilities{},
	Tools:   &sdk.ToolCapabilities{},
}

// schemas shares the tools' generated JSON schemas between requests, each of
// which builds its own server; generating them was most of a request's cost.
var schemas = sdk.NewSchemaCache()

// surviving turns a panic in a tool into that call's error. The SDK runs
// tools on goroutines of its own, out of reach of net/http's recover, so a
// panic there would end the process.
func surviving(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (res sdk.Result, err error) {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("panic in mcp call", "method", method, "panic", r, "stack", string(debug.Stack()))
				res, err = nil, errors.New("internal error")
			}
		}()
		return next(ctx, method, req)
	}
}

func newServer(svc *service.Service, version string, allows func(string) bool, principal auth.Principal, audit Auditor) *sdk.Server {
	instructions := baseInstructions + workItemInstructions(svc)
	if guidance := svc.AgentGuidance(); guidance != "" {
		instructions += "\n\n---\n\nThe vault owner's own guidance (authoritative where it conflicts\nwith the above):\n\n" + guidance
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "quire", Version: version},
		&sdk.ServerOptions{
			Instructions: instructions,
			Capabilities: capabilities,
			SchemaCache:  schemas,
		})
	s.AddReceivingMiddleware(surviving)
	// Tools act through a view that refuses owner-only paths (AGENTS.md)
	// unless the caller is the owner in person: the guidance is appended to
	// every agent's instructions, so an agent that could write it could
	// instruct every agent after it.
	toolSvc := svc
	if !principal.IsOwner() {
		toolSvc = svc.RestrictedToVault()
	}
	t := &tools{svc: toolSvc, principal: principal, audit: audit}

	// Tools are registered per request against the caller's scopes, so a
	// token sees exactly the tools it may use: tools/list is honest, and an
	// agent is never handed a tool that will refuse it mid-task. Before
	// this, passing the /mcp gate granted every tool — a token scoped only
	// to "tasks" could create and rewrite documents, which REST refused.

	// Reading the vault.
	if allows(auth.ScopeRead) {
		sdk.AddTool(s, &sdk.Tool{Name: "search", Annotations: readOnly,
			Description: "Search the vault. Bare words are full-text (title and body, ranked); filters combine with them: type:<note|person|company|project|meeting|daily>, tag:<tag>, area:<work|personal|none>, is:task (search tasks instead of documents), is:decision (search the decision log), due:today | due:overdue | due:week | due:YYYY-MM-DD. Returns paths — use get_document for content. Always search before guessing a path."},
			t.search)
		if svc.SemanticEnabled() {
			sdk.AddTool(s, &sdk.Tool{Name: "semantic_search", Annotations: readOnly,
				Description: "Search by meaning rather than exact words: the query and every note are compared as embeddings, so 'what did we decide about pricing' finds the note titled 'Rate card discussion'. Use it when the owner's wording is uncertain or the question is conceptual; use search for names, tags, exact phrases, task filters and dates (it is exact and free). Returns paths with a similarity score and the best-matching section heading — use get_document for content."},
				t.semanticSearch)
			sdk.AddTool(s, &sdk.Tool{Name: "related_documents", Annotations: readOnly,
				Description: "Documents closest in meaning to a given one, from stored embeddings (no external call). Good for 'what else touches this project' or surfacing an older note that covers the same ground before creating a duplicate."},
				t.relatedDocuments)
		}
		sdk.AddTool(s, &sdk.Tool{Name: "list_documents", Annotations: readOnly,
			Description: "Browse documents by type, most recently modified first, optionally filtered by a title substring. Use this to see what exists (all people, recent meetings, every project) when you have no search term; use search when you do."},
			t.listDocuments)
		sdk.AddTool(s, &sdk.Tool{Name: "get_document", Annotations: readOnly,
			Description: "Fetch a document by vault path: raw markdown plus parsed structure (frontmatter, links with resolution, backlinks, tasks with ids) and the sha256 that update_document needs. Use search or list_documents to find paths."},
			t.getDocument)
		sdk.AddTool(s, &sdk.Tool{Name: "read_attachment", Annotations: readOnly,
			Description: "Look at an image attachment — a pasted screenshot, a photo — returning the image itself so you can read what is in it. Take the path from a document's markdown: ![alt](attachments/2026/09/name.png). Check the alt text first; when the owner's vault has vision enabled it already describes the image, and reading the file is only worth it when the alt text does not answer the question. Images only (png, jpeg, gif, webp); other attachments are not readable this way."},
			t.readAttachment)
		sdk.AddTool(s, &sdk.Tool{Name: "get_daily", Annotations: readOnly,
			Description: "Today's daily note (or a given date's). The daily note is the capture spine: quick thoughts and captured tasks land here. Returns not-found rather than creating one; create_task or append_to_document will create it on write."},
			t.getDaily)
		sdk.AddTool(s, &sdk.Tool{Name: "list_tasks", Annotations: readOnly,
			Description: "List tasks by view: inbox (no date, unprocessed), today (due, overdue, or available now), upcoming (deferred or due later), waiting (delegated ⏳, oldest first, each with waiting_for: who it is owed by, since when, days, and stale once past a week), someday (parked with #someday), logbook (completed). Each task carries the id complete_task and edit_task take."},
			t.listTasks)
		sdk.AddTool(s, &sdk.Tool{Name: "list_areas", Annotations: readOnly,
			Description: "The areas documents are filed under (work, personal, and any the owner has added) with counts. Areas partition everything except daily notes; pass one to search, list_documents, list_tasks or today to narrow to it, and to create_document to file under it."},
			t.listAreas)
		sdk.AddTool(s, &sdk.Tool{Name: "list_unwritten", Annotations: readOnly,
			Description: "Names the vault links to that have no document yet — people, companies and projects mentioned in notes but never written up, most-referenced first, with the documents doing the referring. Each carries likely_matches: existing people or companies the name probably means (\"Frances\" → Frances Bagley, by first name, title prefix or dotted initials). A single clear match is settled with add_alias, not by creating a duplicate; several is an ambiguity for the owner. Use it to find what is worth creating, or before inventing a new page for something already being talked about."},
			t.listUnwritten)
		sdk.AddTool(s, &sdk.Tool{Name: "list_templates", Annotations: readOnly,
			Description: "The templates available to create_document, each with the document type it shapes and what it is for. Check here before creating a meeting, decision record, 1:1 or incident note — the right template gives the document the headings and frontmatter the owner expects, instead of a blank page."},
			t.listTemplates)
		sdk.AddTool(s, &sdk.Tool{Name: "list_daily", Annotations: readOnly,
			Description: "Recent daily notes, today's included, newest first, with their content — the capture spine as a readable run. Use it for 'what was I working on last week', or to gather loose captures for processing; get_daily fetches one specific day."},
			t.listDaily)
		sdk.AddTool(s, &sdk.Tool{Name: "get_weekly", Annotations: readOnly,
			Description: "One week's own note (weekly/2026-W36.md), the planning and retro tier above the daily notes. Returns not-found when the week is unwritten — ensure_weekly creates it. For what actually happened in a week, use week_review instead."},
			t.getWeekly)
		sdk.AddTool(s, &sdk.Tool{Name: "calendar", Annotations: readOnly,
			Description: "A month at a glance: which days have a daily note, which documents were touched, meetings held and tasks completed on each. Answers 'what happened in August', or finds the day something was written when no search term comes to mind."},
			t.calendar)
		sdk.AddTool(s, &sdk.Tool{Name: "list_tags", Annotations: readOnly,
			Description: "Every tag in the vault with how many documents carry it, most-used first. Use it to pick an existing tag rather than inventing a near-duplicate."},
			t.listTags)
		sdk.AddTool(s, &sdk.Tool{Name: "today", Annotations: readOnly,
			Description: "The composed 'what matters right now' payload: today's calendar events (from the subscribed feeds, each with note_path when a note exists), today's meeting notes, overdue and due tasks, available and waiting tasks, birthdays, recent documents, and the daily note. Start here for 'what should I work on' — it answers in one call what would take six."},
			t.today)
		sdk.AddTool(s, &sdk.Tool{Name: "week_review", Annotations: readOnly,
			Description: "The weekly review for an ISO week (omit for this one): what was completed inside it, what slipped and is still open, what is still delegated (and stale_waiting: waits past a week, the chase list), which active projects have no open task at all, the meetings held and the documents touched. This is the payload for a Friday retro or a status update — it answers 'what did I actually get done' from the index rather than from memory."},
			t.weekReview)
		sdk.AddTool(s, &sdk.Tool{Name: "person_context", Annotations: readOnly,
			Description: "Everything about a person, project or company in one call: the document, with its backlinks (every meeting and note that mentions it), open_tasks involving it, and waiting_on — what they owe you, oldest first with how many days each has waited — all inside `document`. The right first call before a meeting or a 1:1. Accepts a name or a vault path."},
			t.personContext)
	}

	// Creating and rewriting documents.
	if allows(auth.ScopeWrite) {
		sdk.AddTool(s, &sdk.Tool{Name: "create_document", Annotations: additive,
			Description: "Create a new document of a given type (note, person, company, project, meeting). The server picks the path from the title and seeds type-appropriate frontmatter. With no body, the type's default template (templates/<type>.md) applies if one exists, or name one with template; list_documents type=template shows what is available. Body is optional markdown; wikilinks like [[Sarah Chen]] create relationships. Search first — a duplicate title gets a numeric suffix, not an error."},
			t.createDocument)
		sdk.AddTool(s, &sdk.Tool{Name: "update_document", Annotations: destructive,
			Description: "Replace a document's full markdown. Requires base_sha256 from a get_document made just before; a stale hash is rejected so you can never clobber a concurrent edit — on that error, re-read and reapply. Prefer append_to_document for additions and set_frontmatter/link_entity for metadata; use this only for real rewrites."},
			t.updateDocument)
		sdk.AddTool(s, &sdk.Tool{Name: "append_to_document", Annotations: additive,
			Description: "Append markdown to the end of a document, or to the end of a named section (heading text). The safe way to add notes, decisions or action items without touching anything else. Creates the daily note if the path is today's and it does not exist."},
			t.appendToDocument)
		sdk.AddTool(s, &sdk.Tool{Name: "remove_lines", Annotations: destructive,
			Description: "Remove whole lines from a document's body, leaving every other line untouched — the way to drop a stale bullet, a wrong sentence or a finished section without rewriting the file. lines is a list; each entry is the exact text of one line as get_document shows it (indentation included, trailing whitespace ignored), or several consecutive lines joined by newlines to remove a block. Each entry must be found exactly once: a line that occurs more than once is refused, so pass it with a neighbouring line as one multi-line entry. All or nothing — if any entry is missing or ambiguous, nothing is removed. Frontmatter cannot be removed this way (set_frontmatter with a null value does that), and a task is better removed with delete_task or cancel_task."},
			t.removeLines)
		sdk.AddTool(s, &sdk.Tool{Name: "link_entity", Annotations: additive,
			Description: "Relate one document to another through frontmatter — company on a person, people or project on a meeting — without rewriting the body. key is the frontmatter field (company, people, project, attendees); target is a document name or path. Idempotent."},
			t.linkEntity)
		sdk.AddTool(s, &sdk.Tool{Name: "unlink_entity", Annotations: idempotent,
			Description: "Removes a wikilink from a relationship key — the inverse of link_entity. Removing one that is not there succeeds and changes nothing."},
			t.unlinkEntity)
		sdk.AddTool(s, &sdk.Tool{Name: "rename_document", Annotations: destructive,
			Description: "Move a document to a new vault path, rewriting every wikilink that would otherwise dangle and keeping the old name as a display alias so prose still reads naturally. This is how a note becomes a person page, or a typo'd title gets fixed — never rewrite links by hand. Changing the top-level directory (notes/ → people/) changes the document's type."},
			t.renameDocument)
		sdk.AddTool(s, &sdk.Tool{Name: "capture_note", Annotations: additive,
			Description: "File a line of prose in today's daily note, under its Captured section when the daily template has one. This is the half of capture that is not an action: a thought, a link with a comment, something someone said. Use it instead of create_task when there is nothing to do — a note forced into a checkbox sits in the task inbox pretending to be work."},
			t.captureNote)
		sdk.AddTool(s, &sdk.Tool{Name: "ensure_daily", Annotations: idempotent,
			Description: "Return a day's note, creating it from templates/daily.md when it does not exist yet (omit date for today). get_daily reads without creating; use this when you are about to write into the day."},
			t.ensureDaily)
		sdk.AddTool(s, &sdk.Tool{Name: "ensure_weekly", Annotations: idempotent,
			Description: "Return a week's note (ISO week like 2026-W36; omit for this one), creating it from templates/weekly.md when it does not exist yet."},
			t.ensureWeekly)
		sdk.AddTool(s, &sdk.Tool{Name: "task_to_note", Annotations: destructive,
			Description: "Turn a task that is really a note — feedback, an idea, something someone said — into a note document: the note is titled from title (default: the task's first eight words), its body is the task's text, it files under the source document's area, and the task's line becomes a plain bullet linking it. Use it when processing the inbox finds a checkbox with nothing to do; it is how that item leaves the inbox without being faked done."},
			t.taskToNote)
		sdk.AddTool(s, &sdk.Tool{Name: "set_frontmatter", Annotations: destructive,
			Description: "Set frontmatter fields on a document (status on a project, role or email on a person, tags on anything) surgically, leaving the body untouched. Pass a JSON object of key → value; a null value removes the key. A project's status is one of planned, active, hold, complete, cancelled (synonyms like done or waiting are written as the canonical word); closing one stamps completed: or cancelled: with today's date, reopening removes it, and rank orders it within its column on the Projects board."},
			t.setFrontmatter)
	}

	// Task management — the "agent runs my todos" token stops here.
	if allows(auth.ScopeTasks) {
		sdk.AddTool(s, &sdk.Tool{Name: "create_task", Annotations: additive,
			Description: "Create a task. With no path it lands in today's daily note (under its Captured section); pass a path to file it on a project, person or meeting page instead, optionally under a named section. due = deadline, defer = hide until then; both take YYYY-MM-DD or a natural form (today, tomorrow, fri, +3d) and are resolved server-side — an unparseable date is an error, never a guess. priority is 0 none / 1 high / 2 medium / 3 low, waiting marks it as delegated (stamped with today's date, so it ages), waiting_on names who it is owed by (a person or company by name, written right after ⏳ as the explicit who, which outranks any other link on the line; implies waiting), and recur repeats it (\"every month\", \"every 3 weeks when done\"). The text may carry #tags and [[wikilinks]]; a task also inherits whatever its document is about, so an action item on a meeting page belongs to that meeting's people without naming them again."},
			t.createTask)
		sdk.AddTool(s, &sdk.Tool{Name: "complete_task", Annotations: idempotent,
			Description: "Mark a task complete by id (from list_tasks, today, or get_document). Edits the source checkbox surgically; a recurring task mints its next occurrence. Completing an already-complete task succeeds and changes nothing — safe to retry."},
			t.completeTask)
		sdk.AddTool(s, &sdk.Tool{Name: "restore_recurrence", Annotations: additive,
			Description: "Write the missing next occurrence of a repeating task that was completed outside quire — in an editor, or by hand in the file — keeping the gap between its defer and due dates. week_review lists the ones needing it. Refuses anything that is not a completed repeating task, so it cannot duplicate live work."},
			t.restoreRecurrence)
		sdk.AddTool(s, &sdk.Tool{Name: "edit_task", Annotations: idempotent,
			Description: "Change a task by id, leaving every field you do not pass alone. due and defer take natural dates and an empty string clears them; priority is 0 none / 1 high / 2 medium / 3 low; waiting toggles the delegated marker (marking stamps today's date, clearing removes it); waiting_on names who it is waiting on — written right after ⏳, replacing any previous who, outranking other links on the line, and keeping the task's id and the wait's date; recur sets or clears the repeat (\"every month\"); text rewrites the task's words while keeping its markers — note that changing the text changes the task's id, which the response carries. This is how to snooze, delegate, or fix a typo."},
			t.editTask)
		sdk.AddTool(s, &sdk.Tool{Name: "cancel_task", Annotations: destructive,
			Description: "Mark an open task as cancelled — it will not be done — by id. Its checkbox becomes [-] and the line gains ❌ and today's date, so the note keeps the record of what was dropped and when, while the task leaves the inbox and every other view (it is not counted as completed). A repeating task mints no next occurrence: cancelling ends the repeat, so to skip one occurrence move its dates with edit_task instead. Use it when the owner decides against something; use complete_task when it was done, and delete_task when it should leave no trace. The id stops existing afterwards, so a retry reports not-found; a completed task is refused."},
			t.cancelTask)
		sdk.AddTool(s, &sdk.Tool{Name: "delete_task", Annotations: destructive,
			Description: "Delete a task by id, open or completed: its line is removed from the source document and nothing else changes (lines nested beneath it stay). For a duplicate, a capture made by mistake, or a task the owner wants gone without a trace — there is no undo short of the vault's own history, so prefer cancel_task when it was a real task that is simply not going to happen, and complete_task when it was done. Returns the task as it was; the id stops existing, so a retry reports not-found."},
			t.deleteTask)
	}

	registerAliasTools(s, t, allows)
	registerDecisionTools(s, t, allows)
	registerCalendarTools(s, t, allows)

	return s
}

// Annotation presets. Clients use these to decide what needs confirmation:
// a read-only tool can run freely, an additive one is safe to retry, a
// destructive one (full-document replace) deserves a look first.
var (
	readOnly    = &sdk.ToolAnnotations{ReadOnlyHint: true}
	additive    = &sdk.ToolAnnotations{DestructiveHint: boolPtr(false)}
	idempotent  = &sdk.ToolAnnotations{DestructiveHint: boolPtr(false), IdempotentHint: true}
	destructive = &sdk.ToolAnnotations{DestructiveHint: boolPtr(true)}
)

func boolPtr(b bool) *bool { return &b }

type tools struct {
	svc       *service.Service
	principal auth.Principal
	audit     Auditor
}

// record writes an audit row for a mutating tool. Never fails the call.
func (t *tools) record(tool, path, detail string, err error) {
	if t.audit == nil || t.principal.Name == "" || t.principal.IsOwner() {
		return
	}
	if len(detail) > 120 {
		detail = detail[:120] + "…"
	}
	if aerr := t.audit.RecordAudit(auth.AuditRecord{
		Principal: t.principal.Name, Action: "mcp:" + tool, Path: path, Detail: detail, OK: err == nil,
	}); aerr != nil {
		slog.Warn("audit", "tool", tool, "err", aerr)
	}
}

// ---- inputs ----

type searchIn struct {
	Query string `json:"query" jsonschema:"the search query, e.g. 'type:meeting acme' or 'reporting decisions'"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results (default 20, at most 100)"`
}

// searchLimit applies the search tool's documented default and ceiling: an
// agent asking for 500 gets 100, not the index's smaller fallback.
func searchLimit(requested int) int {
	if requested <= 0 {
		return defaultSearchLimit
	}
	return min(requested, maxSearchLimit)
}

type pathIn struct {
	Path string `json:"path" jsonschema:"vault-relative document path, e.g. people/sarah-chen.md"`
}

type createDocIn struct {
	Type     string `json:"type" jsonschema:"one of: note, person, company, project, meeting"`
	Title    string `json:"title" jsonschema:"document title, e.g. 'Sarah Chen'"`
	Body     string `json:"body,omitempty" jsonschema:"optional markdown body; defaults to a heading"`
	Area     string `json:"area,omitempty" jsonschema:"area to file it under (work, personal, …); omit for unclassified"`
	Template string `json:"template,omitempty" jsonschema:"template name to start from (see list_documents type=template); omit to use the type's default template if one exists"`
}

type updateDocIn struct {
	Path       string `json:"path" jsonschema:"vault-relative document path"`
	Markdown   string `json:"markdown" jsonschema:"the complete new markdown content"`
	BaseSHA256 string `json:"base_sha256" jsonschema:"sha256 from the get_document you based this edit on"`
}

type appendIn struct {
	Path     string `json:"path" jsonschema:"vault-relative document path"`
	Markdown string `json:"markdown" jsonschema:"markdown to append"`
	Section  string `json:"section,omitempty" jsonschema:"optional heading text — append at the end of this section instead of the file end"`
}

type listTasksIn struct {
	View string `json:"view" jsonschema:"one of: inbox, today, upcoming, waiting, someday, logbook"`
	Area string `json:"area,omitempty" jsonschema:"area to narrow to (e.g. work, personal), or none for unclassified; comma-separate several (work,personal); omit for all"`
}

type areasOut struct {
	Areas []service.AreaCount `json:"areas"`
}

type createTaskIn struct {
	Text      string `json:"text" jsonschema:"the task text; may include #tags and [[wikilinks]]"`
	Due       string `json:"due,omitempty" jsonschema:"due date: YYYY-MM-DD or today, tomorrow, fri, +3d"`
	Defer     string `json:"defer,omitempty" jsonschema:"defer/start date (hidden until then): YYYY-MM-DD or a natural form"`
	Path      string `json:"path,omitempty" jsonschema:"document to file it in; omit for today's daily note"`
	Section   string `json:"section,omitempty" jsonschema:"heading to append under within that document"`
	Priority  int    `json:"priority,omitempty" jsonschema:"0 none, 1 high, 2 medium, 3 low"`
	Waiting   bool   `json:"waiting,omitempty" jsonschema:"mark as delegated / waiting on someone else"`
	WaitingOn string `json:"waiting_on,omitempty" jsonschema:"who it is waiting on: a person or company name, e.g. 'Frances Bagley'; written after ⏳ as the explicit who; implies waiting"`
	Recur     string `json:"recur,omitempty" jsonschema:"repeat spec: every day|week|month|year, optionally 'every 3 months' or '... when done'"`
}

type editTaskIn struct {
	ID        string  `json:"id" jsonschema:"task id from list_tasks, today, or get_document"`
	Due       *string `json:"due,omitempty" jsonschema:"new due date (YYYY-MM-DD or natural); empty string clears; omit to leave unchanged"`
	Defer     *string `json:"defer,omitempty" jsonschema:"new defer date; empty string clears; omit to leave unchanged"`
	Priority  *int    `json:"priority,omitempty" jsonschema:"0 none, 1 high, 2 medium, 3 low; omit to leave unchanged"`
	Waiting   *bool   `json:"waiting,omitempty" jsonschema:"true marks it delegated, false clears; omit to leave unchanged"`
	WaitingOn *string `json:"waiting_on,omitempty" jsonschema:"who it is waiting on, by name; replaces the explicit who after ⏳ and marks it waiting"`
	Recur     *string `json:"recur,omitempty" jsonschema:"repeat spec, e.g. 'every month'; empty string stops it repeating; omit to leave unchanged"`
	Text      *string `json:"text,omitempty" jsonschema:"new task text, keeping its markers; changes the task's id"`
}

type renameIn struct {
	Path    string `json:"path" jsonschema:"current vault-relative path"`
	NewPath string `json:"new_path" jsonschema:"new vault-relative path, e.g. people/sarah-chen.md"`
}

type captureIn struct {
	Text string `json:"text" jsonschema:"the line of prose to file in today's note"`
}

type dateIn struct {
	Date string `json:"date,omitempty" jsonschema:"YYYY-MM-DD; omit for today"`
}

type monthIn struct {
	Month string `json:"month,omitempty" jsonschema:"YYYY-MM; omit for this month"`
}

type dailyListIn struct {
	Limit int `json:"limit,omitempty" jsonschema:"how many daily notes (default 14)"`
}

type templatesOut struct {
	Templates []service.TemplateInfo `json:"templates"`
}

type dailyListOut struct {
	Daily []service.Document `json:"daily"`
}

// areaDoc is the shared description of the area parameter.
const areaDoc = "area to narrow to (e.g. work, personal), or none for unclassified; omit for all"

type areaIn struct {
	Area string `json:"area,omitempty" jsonschema:"area to narrow to (e.g. work, personal), or none for unclassified; comma-separate several (work,personal); omit for all"`
}

type listDocsIn struct {
	Area  string `json:"area,omitempty" jsonschema:"area to narrow to (e.g. work, personal), or none for unclassified; comma-separate several (work,personal); omit for all"`
	Type  string `json:"type,omitempty" jsonschema:"filter by type: note, person, company, project, meeting, daily, template; omit for all (templates are only listed when asked for by type)"`
	Title string `json:"title,omitempty" jsonschema:"optional title substring, case-insensitive"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results (default 50)"`
}

type getDailyIn struct {
	Date string `json:"date,omitempty" jsonschema:"YYYY-MM-DD; omit for today"`
}

type linkEntityIn struct {
	Path   string `json:"path" jsonschema:"vault-relative path of the document to add the relationship to"`
	Key    string `json:"key" jsonschema:"frontmatter key: company, people, project, attendees, or any list/single field"`
	Target string `json:"target" jsonschema:"the related document, by name (Sarah Chen) or path (people/sarah-chen.md)"`
}

type setFrontmatterIn struct {
	Path   string         `json:"path" jsonschema:"vault-relative document path"`
	Values map[string]any `json:"values" jsonschema:"fields to set; a null value removes that key"`
}

type docListOut struct {
	Documents []service.DocMeta `json:"documents"`
}

type tagsOut struct {
	Tags []service.TagCount `json:"tags"`
}

type taskIDIn struct {
	ID string `json:"id" jsonschema:"task id from list_tasks or get_document"`
}

type removeLinesIn struct {
	Path  string   `json:"path" jsonschema:"vault-relative document path"`
	Lines []string `json:"lines" jsonschema:"lines to remove; each entry is one line's exact text, or consecutive lines joined by newlines, and must occur exactly once in the document body"`
}

// cancelledTaskOut is a task that has stopped being one.
type cancelledTaskOut struct {
	// Task is the task as it was just before.
	Task service.Task `json:"task"`
	// Line is its line in the document as it now reads.
	Line string `json:"line"`
}

type taskToNoteIn struct {
	ID    string `json:"id" jsonschema:"task id from list_tasks or get_document"`
	Title string `json:"title,omitempty" jsonschema:"the note's title; omit to use the task's first eight words"`
}

type personContextIn struct {
	Name string `json:"name" jsonschema:"person/project/company name or vault path, e.g. 'Sarah Chen'"`
}

// ---- outputs ----

type taskListOut struct {
	Tasks []service.Task `json:"tasks"`
}

type searchOut struct {
	Results []service.SearchResult `json:"results"`
}

// personContextOut is the document alone: it already carries the
// rollups (open_tasks, waiting_on — what this person or company owes,
// oldest first). They were once repeated at the top level as well, which
// sent every task to the agent twice.
type personContextOut struct {
	Document service.Document `json:"document"`
}

// ---- handlers ----

// Search result limits for agents: a page that fits comfortably in context
// by default, and never more than the index will return.
const (
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

func (t *tools) search(_ context.Context, _ *sdk.CallToolRequest, in searchIn) (*sdk.CallToolResult, searchOut, error) {
	hits, err := t.svc.Search(in.Query, searchLimit(in.Limit))
	if err != nil {
		return nil, searchOut{}, err
	}
	return nil, searchOut{Results: hits}, nil
}

type semanticIn struct {
	Query string `json:"query" jsonschema:"what you are looking for, in plain language"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results (default 20)"`
	Area  string `json:"area,omitempty" jsonschema:"restrict to an area (see list_areas); 'none' for unclassified; comma-separate several"`
}

type relatedIn struct {
	Path  string `json:"path" jsonschema:"vault path of the document"`
	Limit int    `json:"limit,omitempty" jsonschema:"max results (default 5)"`
}

func (t *tools) semanticSearch(ctx context.Context, _ *sdk.CallToolRequest, in semanticIn) (*sdk.CallToolResult, searchOut, error) {
	hits, err := t.svc.SemanticSearch(ctx, in.Query, in.Limit, in.Area)
	if err != nil {
		return nil, searchOut{}, err
	}
	return nil, searchOut{Results: hits}, nil
}

func (t *tools) relatedDocuments(_ context.Context, _ *sdk.CallToolRequest, in relatedIn) (*sdk.CallToolResult, searchOut, error) {
	hits, err := t.svc.RelatedDocuments(in.Path, in.Limit)
	if err != nil {
		return nil, searchOut{}, err
	}
	return nil, searchOut{Results: hits}, nil
}

type weekIn struct {
	Week string `json:"week,omitempty" jsonschema:"ISO week like 2026-W36; omit for the current week"`
	Area string `json:"area,omitempty" jsonschema:"area to narrow to; omit for all"`
}

func (t *tools) weekReview(_ context.Context, _ *sdk.CallToolRequest, in weekIn) (*sdk.CallToolResult, service.WeekPayload, error) {
	payload, err := t.svc.WeekReview(in.Week, in.Area)
	return nil, payload, err
}

type unwrittenOut struct {
	Unwritten []service.Unwritten `json:"unwritten"`
}

func (t *tools) listUnwritten(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, unwrittenOut, error) {
	links, err := t.svc.UnwrittenLinks(0)
	return nil, unwrittenOut{Unwritten: links}, err
}

func (t *tools) getDocument(_ context.Context, _ *sdk.CallToolRequest, in pathIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.GetDocument(in.Path)
	return nil, doc, err
}

// maxInlineAttachment bounds what may come back through a tool result. The
// bytes are base64'd into a JSON response an agent has to hold in context,
// so a 50MB vault file is not something to hand over inline.
const maxInlineAttachment = 8 << 20

// attachmentIn takes an attachment path, not a document path — the schema
// hint matters, because the two look alike and only one of them works here.
type attachmentIn struct {
	Path string `json:"path" jsonschema:"vault-relative attachment path as it appears in a document's markdown, e.g. attachments/2026/09/screen-a1b2.png"`
}

// attachmentOut is the structured half of read_attachment; the image itself
// rides in the result's Content.
type attachmentOut struct {
	Path     string `json:"path"`
	MIMEType string `json:"mime_type"`
	Bytes    int    `json:"bytes"`
}

func (t *tools) readAttachment(_ context.Context, _ *sdk.CallToolRequest, in attachmentIn) (*sdk.CallToolResult, attachmentOut, error) {
	mimeType := vision.MIMEType(path.Ext(in.Path))
	if mimeType == "" {
		return nil, attachmentOut{}, fmt.Errorf("%q is not a readable image (png, jpeg, gif and webp are)", in.Path)
	}
	raw, err := t.svc.ReadAttachment(in.Path)
	if err != nil {
		return nil, attachmentOut{}, err
	}
	if len(raw) > maxInlineAttachment {
		return nil, attachmentOut{}, fmt.Errorf("%q is %dMB, over the %dMB limit for reading inline",
			in.Path, len(raw)>>20, maxInlineAttachment>>20)
	}
	// Data is raw here: encoding/json base64s a []byte on the way out, which
	// is exactly what the wire format wants.
	return &sdk.CallToolResult{
		Content: []sdk.Content{&sdk.ImageContent{Data: raw, MIMEType: mimeType}},
	}, attachmentOut{Path: in.Path, MIMEType: mimeType, Bytes: len(raw)}, nil
}

func (t *tools) createDocument(_ context.Context, _ *sdk.CallToolRequest, in createDocIn) (*sdk.CallToolResult, service.Document, error) {
	docType := vault.DocType(in.Type)
	switch docType {
	case vault.TypeNote, vault.TypePerson, vault.TypeCompany, vault.TypeProject, vault.TypeMeeting:
	default:
		return nil, service.Document{}, fmt.Errorf("invalid type %q (want note|person|company|project|meeting)", in.Type)
	}
	doc, err := t.svc.CreateDocumentWith(docType, in.Title, in.Body, service.CreateOptions{Area: in.Area, Template: in.Template})
	t.record("create_document", doc.Path, in.Type+": "+in.Title, err)
	return nil, doc, err
}

func (t *tools) updateDocument(_ context.Context, _ *sdk.CallToolRequest, in updateDocIn) (*sdk.CallToolResult, service.Document, error) {
	if err := markdownDocumentPath(in.Path); err != nil {
		t.record("update_document", in.Path, "refused", err)
		return nil, service.Document{}, err
	}
	doc, err := t.svc.UpdateDocument(in.Path, in.Markdown, in.BaseSHA256)
	t.record("update_document", in.Path, fmt.Sprintf("%d bytes", len(in.Markdown)), err)
	return nil, doc, err
}

// markdownDocumentPath refuses update_document targets that are not
// markdown documents. With an empty base_sha256 the tool creates the file,
// so without this an agent could write any name anywhere — an .svg or .html
// under attachments/ that the files route then serves to the owner's
// browser. Documents are .md files outside attachments/; create_document is
// the way to make a new one.
func markdownDocumentPath(rel string) error {
	if !strings.HasSuffix(strings.ToLower(rel), ".md") {
		return fmt.Errorf("%w: update_document only writes markdown documents (.md); %q is not one", service.ErrValidation, rel)
	}
	if top, _, _ := strings.Cut(rel, "/"); strings.EqualFold(top, "attachments") {
		return fmt.Errorf("%w: %q is under attachments/, which holds uploaded files, not documents", service.ErrValidation, rel)
	}
	return nil
}

func (t *tools) appendToDocument(_ context.Context, _ *sdk.CallToolRequest, in appendIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.AppendToDocument(in.Path, in.Markdown, in.Section)
	t.record("append_to_document", in.Path, firstLine(in.Markdown), err)
	return nil, doc, err
}

func (t *tools) unlinkEntity(_ context.Context, _ *sdk.CallToolRequest, in linkEntityIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.UnlinkEntity(in.Path, in.Key, in.Target)
	t.record("unlink_entity", in.Path, in.Key+" ✕ "+in.Target, err)
	return nil, doc, err
}

func (t *tools) renameDocument(_ context.Context, _ *sdk.CallToolRequest, in renameIn) (*sdk.CallToolResult, service.RenameResult, error) {
	// Links are always rewritten: leaving them dangling is never what a
	// rename means, and the vault has no undo but git.
	out, err := t.svc.RenameDocument(in.Path, in.NewPath, true)
	t.record("rename_document", in.Path, "→ "+in.NewPath, err)
	return nil, out, err
}

func (t *tools) captureNote(_ context.Context, _ *sdk.CallToolRequest, in captureIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.CaptureNote(in.Text)
	t.record("capture_note", doc.Path, in.Text, err)
	return nil, doc, err
}

func (t *tools) ensureDaily(_ context.Context, _ *sdk.CallToolRequest, in dateIn) (*sdk.CallToolResult, service.Document, error) {
	date := in.Date
	if date == "" {
		date = t.svc.Today2006()
	}
	doc, err := t.svc.EnsureDaily(date)
	t.record("ensure_daily", doc.Path, "", err)
	return nil, doc, err
}

func (t *tools) ensureWeekly(_ context.Context, _ *sdk.CallToolRequest, in weekIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.EnsureWeekly(in.Week)
	t.record("ensure_weekly", doc.Path, "", err)
	return nil, doc, err
}

func (t *tools) getWeekly(_ context.Context, _ *sdk.CallToolRequest, in weekIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.GetWeekly(in.Week)
	return nil, doc, err
}

func (t *tools) listTemplates(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, templatesOut, error) {
	list, err := t.svc.Templates()
	return nil, templatesOut{Templates: list}, err
}

func (t *tools) listDaily(_ context.Context, _ *sdk.CallToolRequest, in dailyListIn) (*sdk.CallToolResult, dailyListOut, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 14
	}
	docs, err := t.svc.DailyNotesThrough(t.svc.Today2006(), limit)
	return nil, dailyListOut{Daily: docs}, err
}

func (t *tools) calendar(_ context.Context, _ *sdk.CallToolRequest, in monthIn) (*sdk.CallToolResult, service.CalendarMonth, error) {
	month, err := t.svc.Calendar(in.Month)
	return nil, month, err
}

func (t *tools) restoreRecurrence(_ context.Context, _ *sdk.CallToolRequest, in taskIDIn) (*sdk.CallToolResult, service.Task, error) {
	task, err := t.svc.RestoreRecurrence(in.ID)
	t.record("restore_recurrence", task.DocPath, task.Text, err)
	return nil, task, err
}

func (t *tools) linkEntity(_ context.Context, _ *sdk.CallToolRequest, in linkEntityIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.LinkEntity(in.Path, in.Key, in.Target)
	t.record("link_entity", in.Path, in.Key+" → "+in.Target, err)
	return nil, doc, err
}

func (t *tools) setFrontmatter(_ context.Context, _ *sdk.CallToolRequest, in setFrontmatterIn) (*sdk.CallToolResult, service.Document, error) {
	if len(in.Values) == 0 {
		return nil, service.Document{}, fmt.Errorf("values is required")
	}
	// Frontmatter edits are surgical and base themselves on the current
	// file, so there is no sha to pass: an edit that loses a race with
	// another write is re-applied to the new content.
	doc, err := t.svc.SetFrontmatter(in.Path, in.Values, "")
	keys := make([]string, 0, len(in.Values))
	for k := range in.Values {
		keys = append(keys, k)
	}
	t.record("set_frontmatter", in.Path, strings.Join(keys, ", "), err)
	return nil, doc, err
}

func (t *tools) listDocuments(_ context.Context, _ *sdk.CallToolRequest, in listDocsIn) (*sdk.CallToolResult, docListOut, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = 50
	}
	docs, err := t.svc.ListDocuments(in.Type, in.Title, in.Area, limit)
	if err != nil {
		return nil, docListOut{}, err
	}
	if docs == nil {
		docs = []service.DocMeta{}
	}
	return nil, docListOut{Documents: docs}, nil
}

func (t *tools) listAreas(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, areasOut, error) {
	areas, err := t.svc.Areas()
	if err != nil {
		return nil, areasOut{}, err
	}
	return nil, areasOut{Areas: areas}, nil
}

func (t *tools) listTags(_ context.Context, _ *sdk.CallToolRequest, _ struct{}) (*sdk.CallToolResult, tagsOut, error) {
	tags, err := t.svc.Tags()
	if err != nil {
		return nil, tagsOut{}, err
	}
	return nil, tagsOut{Tags: tags}, nil
}

func (t *tools) getDaily(_ context.Context, _ *sdk.CallToolRequest, in getDailyIn) (*sdk.CallToolResult, service.Document, error) {
	date := in.Date
	if date == "" {
		date = t.svc.Now().Format("2006-01-02")
	}
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return nil, service.Document{}, fmt.Errorf("date must be YYYY-MM-DD, got %q", in.Date)
	}
	doc, err := t.svc.GetDaily(date)
	return nil, doc, err
}

func (t *tools) editTask(_ context.Context, _ *sdk.CallToolRequest, in editTaskIn) (*sdk.CallToolResult, service.Task, error) {
	task, err := t.svc.EditTask(in.ID, service.TaskEdit{
		Due: in.Due, Defer: in.Defer, Priority: in.Priority,
		Waiting: in.Waiting, WaitingOn: in.WaitingOn, Recur: in.Recur, Text: in.Text,
	})
	t.record("edit_task", task.DocPath, task.Text, err)
	return nil, task, err
}

// firstLine is a short, human-readable summary for the audit row.
func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}

func (t *tools) listTasks(_ context.Context, _ *sdk.CallToolRequest, in listTasksIn) (*sdk.CallToolResult, taskListOut, error) {
	tasks, err := t.svc.TasksIn(in.View, in.Area)
	if err != nil {
		return nil, taskListOut{}, err
	}
	return nil, taskListOut{Tasks: tasks}, nil
}

func (t *tools) createTask(_ context.Context, _ *sdk.CallToolRequest, in createTaskIn) (*sdk.CallToolResult, service.Task, error) {
	task, err := t.svc.CreateTaskWith(service.TaskSpec{
		Path: in.Path, Text: in.Text, Due: in.Due, Defer: in.Defer,
		Priority: in.Priority, Waiting: in.Waiting, WaitingOn: in.WaitingOn,
		Recur: in.Recur, Section: in.Section,
	})
	t.record("create_task", task.DocPath, in.Text, err)
	return nil, task, err
}

func (t *tools) completeTask(_ context.Context, _ *sdk.CallToolRequest, in taskIDIn) (*sdk.CallToolResult, service.Task, error) {
	task, err := t.svc.CompleteTask(in.ID)
	if err != nil {
		return nil, service.Task{}, err
	}
	t.record("complete_task", task.DocPath, task.Text, nil)
	return nil, task, nil
}

func (t *tools) today(_ context.Context, _ *sdk.CallToolRequest, in areaIn) (*sdk.CallToolResult, service.TodayPayload, error) {
	payload, err := t.svc.TodayIn(in.Area)
	return nil, payload, err
}

func (t *tools) personContext(_ context.Context, _ *sdk.CallToolRequest, in personContextIn) (*sdk.CallToolResult, personContextOut, error) {
	path := in.Name
	if !strings.HasSuffix(path, ".md") {
		resolved := t.svc.Index.ResolveLink(in.Name)
		if resolved == "" {
			return nil, personContextOut{}, fmt.Errorf("no document found for %q — try search first", in.Name)
		}
		path = resolved
	}
	doc, err := t.svc.GetDocument(path)
	if err != nil {
		return nil, personContextOut{}, err
	}
	return nil, personContextOut{Document: doc}, nil
}

func (t *tools) taskToNote(_ context.Context, _ *sdk.CallToolRequest, in taskToNoteIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.TaskToNote(in.ID, in.Title, "")
	t.record("task_to_note", doc.Path, doc.Title, err)
	return nil, doc, err
}

func (t *tools) removeLines(_ context.Context, _ *sdk.CallToolRequest, in removeLinesIn) (*sdk.CallToolResult, service.Document, error) {
	doc, err := t.svc.RemoveLines(in.Path, in.Lines)
	t.record("remove_lines", in.Path, fmt.Sprintf("%d: %s", len(in.Lines), firstLine(strings.Join(in.Lines, "\n"))), err)
	return nil, doc, err
}

func (t *tools) cancelTask(_ context.Context, _ *sdk.CallToolRequest, in taskIDIn) (*sdk.CallToolResult, cancelledTaskOut, error) {
	task, line, err := t.svc.CancelTask(in.ID)
	t.record("cancel_task", task.DocPath, task.Text, err)
	return nil, cancelledTaskOut{Task: task, Line: line}, err
}

func (t *tools) deleteTask(_ context.Context, _ *sdk.CallToolRequest, in taskIDIn) (*sdk.CallToolResult, service.Task, error) {
	task, err := t.svc.DeleteTask(in.ID)
	t.record("delete_task", task.DocPath, task.Text, err)
	return nil, task, err
}
