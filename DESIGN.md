# quire — design

A self-hosted personal knowledge & work hub: one Go binary, markdown on disk as the
canonical store, an opinionated web UI, and an agent-operable API/MCP surface.

> Markdown owns the knowledge. The application owns the experience.

Positioning (one breath): quire is for the person who runs their day — and their life —
through notes, meetings, commitments, and people; who wants Obsidian's files, Things'
task discipline, and a personal CRM's memory in one self-hosted app that an AI agent can
operate through the same API a human uses. Built for N=1 (Jeff) with conviction.

This document synthesizes four design reviews (CTO, PM, power-user developer, single-dad
life-admin) done 2026-09-01; the full briefs' conclusions are folded in below.

## The three bets

1. **Fidelity earns trust.** The app never reformats a file it didn't semantically
   change. Byte-identical round-trips, surgical frontmatter edits, atomic writes,
   conflicts never silently lost. One violation and the user retreats to plain files.
2. **Keyboard + capture earn daily use.** Linear-style single-key commands on desktop,
   sub-8-second capture on mobile. Capture never requires filing; filing is a
   later-me problem (the Inbox).
3. **The join is the moat.** Meetings mint real tasks with provenance; person pages
   assemble themselves from your writing; an agent answers "what am I waiting for from
   Acme?" over MCP. Nobody else combines your-files + entity-aware + agent-operable.

## Architecture

Single Go binary (`quire`) serving: REST API under `/api/v1/`, MCP (Streamable HTTP) at
`/mcp`, share pages at `/s/*` (server-rendered, later), and the embedded React SPA for
everything else. Modular monolith:

```
main.go                    # cmd dispatch: serve | reindex | doctor | version
internal/
  config/    # env + yaml config, mode selection
  vault/     # filesystem: read/write/rename markdown + attachments, atomic writes,
             # frontmatter round-trip. The ONLY package that writes user files.
  markdown/  # goldmark parsing: wikilinks, tags, tasks, callouts — one grammar for
             # indexer, renderer, and API
  index/     # SQLite index.db: schema, indexer pipeline, fsnotify watcher, FTS5
  task/      # task extraction, views (inbox/today/upcoming), write-back
  service/   # the one service layer under REST + MCP; enforces scopes
  api/       # HTTP handlers, envelope, SSE events — no SQL, no fs
  mcp/       # MCP tools — thin wrappers over service
  auth/      # auth.db: modes, sessions, passkeys, bearer tokens
  webui/     # go:embed of web/dist + SPA fallback; dev-mode proxy behind build tag
web/         # Vite + React 19 + TS + Tailwind v4 SPA
```

## Storage

Data dir (`QUIRE_DATA_DIR`, Docker `/data`): user content under `vault/`, app state
under `.quire/` — never inside the vault. Zero droppings among the user's files.

```
data/
  vault/
    notes/  people/  companies/  projects/  meetings/  daily/  attachments/
  .quire/
    index.db   # rebuildable, always. `quire reindex` empties every table the
               # schema declares (Index.Clear, so a new table is never missed)
               # and rebuilds; deleting it must never lose anything.
    auth.db    # NOT rebuildable: passkeys, sessions, tokens, recovery codes
    config.yaml
    calendar-feeds.json  # secret ICS URLs, 0600 — see "Calendar feeds"
```

**Identity is the vault-relative path** (`people/sarah-chen.md`). No UUIDs in
frontmatter — they're metadata churn and die on external renames. `type` is inferred
from the directory; frontmatter may override. Wikilinks resolve Obsidian-style: exact
path → filename → alias, case-insensitive. Rename in the UI rewrites inbound links
(showing the affected files first); external renames leave dangling backlinks that
`quire doctor` lists.

**Unwritten names get likely matches, never silent ones.** People are written as
`[[Frances]]` far more often than `[[Frances Bagley]]`, so the most-referenced
"unwritten" page is usually someone who already has one. Resolution stays exact —
guessing that Frances means Frances Bagley would be wrong the day a second Frances
arrives — but the Unwritten list (and MCP `list_unwritten`) ranks existing people and
companies per dangling name (`internal/index/matches.go`): the name equals the title's
first word, else the title starts with it (≥3 characters), else it is written in
dotted initials of the title (`F.B.` — bare `FB` is not, because `[[AI]]` and `[[PR]]` are acronyms, not Alice Ingram). Only the strongest tier is kept, people
before companies, at most five. The fix is one click — **Add alias** appends the name
to that document's `aliases:` (keeping the ones there) and every such link resolves;
two Davids means two buttons, and the owner picks.

**Frontmatter schemas** (all fields optional; only non-defaults written):

- person: `aliases, company, email, phone, title, birthday, role, tags`
- company: `domain, website, tags`
- project: `status (planned|active|hold|complete|cancelled), completed / cancelled (the
  date it closed, stamped when the status is set), rank (its place in a board column),
  due, company, people, tags`. Older words (someday, waiting, completed, archived, done,
  …) are read as the nearest status and only rewritten when a status is next set
  (`internal/service/projects.go`).
- meeting: `date, people, project, company, tags`
- daily: none (identity is `daily/YYYY-MM-DD.md`)
- note: `title (defaults to H1/filename), tags`

Dates are ISO 8601 local time (a personal tool; UTC in frontmatter is hostile to grep).

### Fidelity rules (sacred)

- Round-trip guarantee: open + save with no edits = byte-identical. CI-tested.
- Frontmatter edited **by key**, preserving key order, comments, quoting, and unknown
  keys. Never parse-and-dump through a re-serializing YAML writer. A key's span is its
  line plus any indented / `- ` lines under it, so a hand-written block list
  (`aliases:` then `  - Fran`) is replaced whole rather than left orphaned.
- Task toggle touches exactly one line: `[ ]` → `[x]` (plus optional `✅ YYYY-MM-DD`).
- No app-maintained `updated:` timestamps or other volatile churn. mtime and git know.
- Line endings preserved — LF stays LF and CRLF stays CRLF: frontmatter is split and
  rejoined in the file's own ending, and task edits put their markers before a line's
  `\r`. Trailing-newline presence preserved, atomic writes
  (same-dir temp + fsync + rename).
- Every file operation goes through an `os.Root` on the vault, so neither a `../` in a
  path nor a symlink pointing outside (from a git pull or an unpacked archive) can
  read, write or delete anything beyond it. Symlinks within the vault still work.
- Files quire can't parse (broken YAML, unknown extensions) are indexed best-effort or
  skipped — never "fixed", renamed, or quarantined.
- Git test: after a week of use, `git diff` on the vault shows only lines the user
  semantically changed.

## Index pipeline

`modernc.org/sqlite` (pure Go, ships FTS5, keeps `CGO_ENABLED=0`), WAL mode.
Everything in index.db is derivable from a full parse of `vault/`.

Schema (core): `documents(path PK, type, title, mtime, size, sha256, frontmatter_json)`,
`links(src_path, target_path, target_raw, display, position)`, `tags(path, tag)`,
`tasks(...)`, `decisions(...)` / `decision_links(...)` (see Decisions), `fts` (FTS5,
porter unicode61), `attachments(...)`.

Watcher: fsnotify over `vault/`, 300ms debounce keyed by path, one indexer goroutine
(serialized, no lock games). Startup full-scan diffs `(mtime, size)` and re-hashes on
mismatch, catching changes made while quire was down. `git pull` bursts are absorbed by
the debounce + rescan, not per-event thrash. The app's own writes are ignored via a
recently-written `(path, sha256)` set. Each index update publishes an SSE event on
`/api/v1/events` so open tabs refresh live.

## Decisions

A decision is either a **record** — a document with `decision` in its *frontmatter*
`tags:`, one row whose text is its title — or **inline**: a top-level bullet under a
heading named `Decisions` (plural, any level, case-insensitive, trailing colon allowed)
in any document, running to the next heading of the same or higher level, or any bullet
or line carrying the tag `#decision` (exactly — not `#decisions`), with the tag removed
from its text. A body `#decision` deliberately does *not* make a record: it merges into
the document's tags, and treating it as one turned a daily note into a "decision"
titled with its date and linked to everyone that day mentioned. Plural is the whole disambiguation: the
decision template's singular `## Decision` section *is* the record, and reading it
again would count every record twice. Empty template bullets, checkboxes (tasks),
indented sub-bullets (elaboration) and fenced blocks are not decisions; templates never
contribute.

Both are extracted at index time (`markdown.ScanDecisions`, `index/decisions.go`) into
`decisions(id, doc_path, kind, line, text, date)` and `decision_links(decision_id,
target_norm)`, the latter joined through `docnames` exactly like `task_links`. A
decision is linked to the wikilinks in its bullet plus the source's entity frontmatter
(`people`, `company`, `project`, `owner`) — a meeting's decisions are about the people
in the room whether or not the bullet names them; a record is about everything it
links to. The date is the source's `date:` frontmatter, else a daily note's day, else
the file's mtime day (UTC, as search's `after:` uses) — the last drifts with edits,
which is why the decision template now puts `date:` in frontmatter. Entity filters
match decisions linked to the entity *or made on its own page*. The log is `GET
/api/v1/decisions`, `/decisions`, `is:decision` in search, the entity rail, and MCP
`list_decisions`.

Schema v6 added the two tables in place (`migrateV5ToV6`, one transaction like every
step, after v4→v5 when coming from older): the tables are created and every document's
`(size, sha256)` fingerprint invalidated, so the startup scan re-reads every file while
the embeddings — keyed on content, not those columns — survive.

## Tasks

Tasks are markdown checkboxes that are also real tasks — bidirectional sync that never
lies is behavior #1. Inline grammar (Obsidian Tasks-compatible):

```markdown
- [ ] Send Sarah the diagram 📅 2026-09-02 🛫 2026-09-01 ⏫ #apollo @[[Sarah Chen]]
```

`📅` due, `🛫` start/defer, `⏫`/`🔼`/`🔽` priority, `⏳` waiting, `✅` completion date.
`⏳` optionally carries the date the wait began and then an explicit who
(`⏳ 2026-09-20 [[Dan Roe]]`); like every marker's value they are outside the task's
text and so outside its ID, which is why stamping the date or re-assigning who never
orphans a task. The who link still counts as a link (backlinks, task rollups).
Task ID = `sha256(doc_path + normalized_text)[:16]` — content-derived, line numbers are
hints. Rewording a task recreates it; accepted trade-off (revisit if recurrence needs
stable IDs). Provenance is free: every task knows its source document.

Defer dates actually hide things: Today shows only *available* tasks. Views: Inbox
(no date, no project, not `#someday`), Today (due/overdue/available), Upcoming (with
Someday folded in last), Waiting, Logbook.

**Waiting-for has a who and an age.** Who is the explicit link right after `⏳` and its
date when there is one — it wins outright, and is what `waiting_on` writes (replacing
a previous one, keeping the date). Otherwise it is the first `[[link]]` on the line
that resolves to a person or company, else the line's first link, else the
person/company page the task sits on; frontmatter people do not count
("waiting on" means a name on the line, not everyone in the meeting). The rule runs at
read time over `task_links`, which records each link's position and written name —
never a stored resolved path, for the same reason wikilinks resolve through
`docnames`: a person page written after the task must still claim it. Marking a task
waiting (UI, REST, MCP) stamps today in the configured zone; clearing removes marker
and date; re-marking keeps the original date. The service ages each wait against its
own "today" and flags it stale past `StaleWaitingDays` (7, one constant). The Waiting
view groups by who — people and companies, then other names, then unassigned —
oldest first throughout. A future date ages as 0 days, never negative. Completing a
repeating wait re-stamps the next occurrence's `⏳` date to the completion day, keeping
its who, so a monthly invoice is not born stale. Person pages, `person_context`, the
weekly review's
`stale_waiting` and the digest's "Waiting too long" all read the same ages.

**Someday is a tag, `#someday`,** so it stays plain markdown any editor can write. It
takes a task out of the inbox and Today and into a collapsed Someday section at the
end of Upcoming — reviewed now and then, never worked from, so a section rather than
a sixth tab. A due date outranks the tag; a defer date alone does not bring it back.

**Inbox triage is one key per decision** on the selected row: `t` today, `m`
tomorrow, `w` next Monday, `d` pick a due date, `f` defer, `p` waiting, `s` someday,
`n` make it a note, `x` done — also as row buttons. One table (`web/src/lib/triage.ts`)
drives keys, buttons and the cheat sheet. On the inbox `s` parks; everywhere else it
still snoozes. "Make it a note" (`TaskToNote`, `task_to_note`) is the exit for a
checkbox that was never an action: a note titled from the first eight words (editable
first), body = the task's text, area inherited from the source, and the line replaced
by a plain bullet linking it — keeping indentation and list marker, and linking by
path when the title is shared. It is `POST /api/v1/notes/from-task`, deliberately not
under `/tasks`: it creates a document, so it needs `write`, and every `/tasks` route
is open to the narrower `tasks` scope.
Recurrence (v0.2) must support lead time ("surface 3 weeks before due") and
repeat-after-completion — that's the life-admin (renewals) requirement, and it's the
reason `due` and `defer` are separate fields from day one.

## API

House envelope: `{"data":…}` / `{"error":{"code","message"}}`; `/api/v1/` path
versioning; session cookie or `Authorization: Bearer sk_…`. `GET /api/v1/health` is
unauthenticated: `{status, version, update_available}`.

Core resources: `documents` (CRUD by path; read returns raw markdown + parsed structure:
frontmatter JSON, links, tasks), `search` (one filter grammar shared with the UI:
`type:meeting company:acme tag:x is:task due:today after:2026-08-01`), `tasks`
(views + toggle by task ID), `today` (the composed Today payload), `attachments`
(upload → collision-resistant path), `render` (server-side markdown → HTML so previews
and share pages agree), `events` (SSE).

**Every document write carries `base_sha256`**; mismatch → `409 CONFLICT` with current
content. The editor autosaves on idle with the same check, so conflict windows are
seconds wide. Conflicts surface a reload/overwrite/copy-mine dialog — no auto-merge.
The check and the rename happen under a per-path lock, so two writers holding the same
base can never both win.

That rule is for writes whose content *is* someone's view of the file. Edits
re-derivable from whatever the file says now — append, create/toggle/edit a task, set
a frontmatter key without naming a base, rewrite links on rename — queue per path and,
on a conflict with an outside write, re-read and re-apply (at most three times). An
agent's `create_task` landing during an autosave is ordinary, and failing it would
only make the agent retry the same thing. A task whose indexed line is stale and
which has an identical twin in the file is a conflict, never a guess.

Scopes are coarse: `read`, `write`, `tasks`, `share`. Tokens: `sk_` + 32 random bytes,
SHA-256 stored, 8-char prefix displayed, expiry/revocation/`last_used_at`.

Settings is where access is audited and withdrawn: passkeys, API tokens, connected
OAuth apps and live share links, each revocable. Disconnecting an app deletes the
client record *and* revokes its outstanding tokens and codes, so a reconnect must
pass consent again. Revoked tokens stay listed — an audit trail, like shares.

**Administration is owner-only, and scopes do not reach it.** Credentials (tokens,
connected apps, passkeys), share links, the audit log and settings writes (timezone,
areas, agent guidance, email, work-item links, calendar feeds and their refresh)
refuse every API token and OAuth access token with a 403, whatever its scope; only the owner in person — a passkey session, or the
loopback auth-none listener — gets through. Scopes say how much of the *vault* a
caller may touch, and `write` is exactly what an agent needs, so while these routes
were "just writes" a write-scoped connector could mint itself a fresh token, revoke
the owner's others, publish any document to the internet through a share, or
rewrite the guidance every future agent is handed. Sharing is included because MCP
has no sharing tool — the web UI is its only caller — and a public link is
exfiltration with a URL. The audit log is included because agents are its subject,
not its readers. `ownerOnlyRoutes` in internal/auth is the one declarative list
(checked in the middleware, before scopes); internal/api's route inventory test
fails on any registered route it has not classified, and refused attempts are
themselves audited. The consequence for `token-only` mode is that credentials are
managed with `quire token` on the host.

## MCP

Official `modelcontextprotocol/go-sdk`, Streamable HTTP at `/mcp`, authenticated by
bearer token or an OAuth access token — same middleware, same scopes. The handler is
**stateless**: no `Mcp-Session-Id` is issued or honoured and each POST gets a server
built for its own principal. quire never calls the client (no sampling, elicitation
or notifications), so sessions bought nothing and cost an unbounded session table, a
404 for every client after a restart, and a way for one token to run on another's
session. For the same reason quire does not advertise `tools.listChanged`: clients that
see it hold a `subscriptions/listen` request open, and its server with it, for as long
as the proxy in front keeps the connection. The SDK's DNS-rebinding check is replaced by quire's own (the SDK's refused
every request a proxy forwards to a loopback listener). It applies only on a loopback
listener, where rebinding is the threat: there `Host` must be `QUIRE_BASE_URL`'s host
or a loopback name, or a trusted proxy (`QUIRE_TRUSTED_PROXIES`) must forward the base
host in `X-Forwarded-Host`. A non-loopback listener does not check `Host` at all —
tunnels such as Gatecrash rewrite it to their target (`quire:8321`) — and auth is the
gate there, as on every other route. Tools are thin
wrappers over the same service layer as REST, so permissions cannot drift:

`search`, `get_document`, `create_note`, `update_document` (with `base_sha256`
precondition), `append_to_document` (targeted section append — agents must not rewrite
whole files; appending to today's daily note creates it first, and the section
scan shares quick capture's rule that a fenced `# line` is code and `#tag` is a
tag), `create_person/project/meeting`, `list_tasks`, `create_task` (natural
dates parsed server-side, resolved ISO echoed back — `edit_task` takes the same
expressions; ambiguous name resolution returns
candidates, never guesses), `complete_task`, `today` (the flagship composed call), `person_context`
(the rollup a person page shows, as JSON — the document with its rollups, each
task sent once), and `meeting_prep` (that rollup for
every attendee of a meeting at once), plus `calendar_events` and
`create_meeting_from_event` over the owner's real calendar.

The surface is deliberately complete: an agent can do anything the app can,
because a gap is a thing the owner has to do by hand at exactly the moment
they asked an agent to handle it. Tests pin it — the tool list, the scope
each tool sits behind, that every tool carries an annotation and a
description long enough to teach when to use it, and that nothing that
deletes a document ever appears.

Taking things out is line-sized, never document-sized. `delete_task` removes a
task's one line; `cancel_task` rewrites its checkbox to `[-]` and stamps `❌ date` —
a `[-]` line is not a task to the scanner, so it leaves every view (and is not
counted as completed) while the note keeps the record, and a repeating task mints
no next occurrence; `remove_lines` drops whole lines named by their exact text,
each of which must occur exactly once in the body (a multi-line entry pins down a
repeated line), all or nothing, never frontmatter. Text rather than line numbers,
because numbers go stale under a concurrent edit and text is re-derivable: all
three go through the same reapply-on-conflict path as every other line edit.

Agent guardrails: read-only tokens are the default posture; no tool deletes a
document; every
API/MCP write is audit-logged (principal, tool, path, when) — `audit_log` in auth.db,
surfaced in Settings. The owner's own browser session is not audited on purpose: the
log answers "what did the agents do", and the human's autosaves would drown it. This
claim was in this document for two releases before anything recorded a row; it is
true now, with tests for the middleware path and the MCP path.

Every tool carries MCP annotations (`readOnlyHint`, `destructiveHint`,
`idempotentHint`) so a client can run reads freely, retry additive writes, and ask
before a full-document replace. Descriptions are written as onboarding — when to
reach for this tool rather than that one — because the description *is* the
integration.

**Tools are registered per request against the caller's scopes.** The auth
middleware attaches the principal to the request context and internal/mcp builds
that request's server from it: read scope yields the five read tools, tasks yields
the task tools, write yields the document writers. This replaced a single blanket
scope check on /mcp, which was a real privilege escalation — a token scoped only to
`tasks` was refused a document write over REST (403) and could make the identical
write through `create_document`. Registering rather than rejecting also means
`tools/list` tells the truth, so an agent never picks a tool that will refuse it.

## Getting to it from outside

quire listens on one plain-HTTP port and terminates no TLS. Exposure is somebody
else's job: a Tailscale sidecar, a Cloudflare Tunnel, or an ordinary reverse proxy.
The app is told one thing about the outside world — `base_url` — and every URL it
hands out (share links, the WebAuthn RP ID, OAuth issuer and endpoint metadata) is
built from it. It is never inferred from the `Host` header, which an attacker
controls.

**The whole app is designed to be safely exposed**, which is why there is no
split-surface gate any more. `deploy/` carries three working compose samples
(tailnet-only, tailnet+funnel, Cloudflare Tunnel);
`internal/auth/exposure_test.go` is the fail-closed inventory asserting that
claim route by route. Every `/api/*` and `/mcp` request is authenticated
in-process by `auth.Middleware`; the only routes readable without a credential are
`/s/*` share pages (that is their purpose — the link is the secret), the SPA shell
(which holds no data; its API calls are checked), `/api/v1/health`, and the auth
endpoints that gate their own flows.

**This replaced tsnet, and the reason is worth recording.** v0.1.0 embedded
`tailscale.com/tsnet`, authenticated requests by tailnet identity (WhoIs), and used
Funnel to publish share pages while keeping everything else private. That split — one
listener serving two populations with different rights — was the entire source of a
critical vulnerability: Funnel proxies connections through Tailscale's ingress, so
public requests arrive carrying a *tailnet* source address that WhoIs resolves
happily, and the gate served the whole vault to anonymous callers. The fix
(`ipn.FunnelConn` + an address-range check, failing closed) worked, but the lesson
was that a per-request trust decision derived from network topology is a hard thing
to get right and an easy thing to get wrong silently. App-level auth on every route
is one decision, testable without a network.

Removing tsnet also dropped 318 of 819 Go packages (196 of them Tailscale's) and 23 MB
of binary — 65.5 MB to 41.7 MB, a third of the artifact. A sidecar gives back the same
TLS and MagicDNS, with the trust boundary at the proxy where it can be reasoned about.

## Importing an existing vault

quire indexes whatever markdown it is pointed at; there is no import step and
nothing is rewritten on the way in. Two rules make an existing library work
rather than merely survive:

- **Type inference is case-insensitive on the top-level directory**, because
  vaults that predate quire commonly use `People/` and `Projects/`. Matching
  only the lowercase form typed everything as a plain note and the entity
  model silently did nothing. A directory named differently (`Meeting Notes/`)
  stays a note — guessing at intent is worse than honouring an explicit
  frontmatter `type:`, which always wins.
- **A wikilink resolves to the page it names**, so `[[Page#Heading]]` and
  `[[Page^block]]` reach Page. Anchors used to resolve to nothing: `doctor`
  called them dangling and the target grew no backlink. The anchor is stripped
  for link resolution only — document *names* keep their `#`, or a page titled
  "C# Notes" would become unlinkable.

## The editor buffer

Read mode and the editor render one buffer, and while nothing is unsaved that
buffer *is* the server's version — `text = clean ? doc.markdown : publishedText`,
derived rather than stored. That matters more than it looks: the file changes
underneath the app routinely (a rendered task checkbox rewrites one line; vim
or Obsidian rewrites the whole thing and the watcher pushes an SSE event), and
a second copy of the text is a second thing that can go stale.

It previously *was* a stored copy, refreshed by a setState during render. The
helper deciding whether to refresh had unit tests and they passed; the update
was nonetheless dropped on a subsequent render, so an external edit refetched
correctly and still showed the old text on screen. Deriving removes the class
of bug rather than the instance — there is no copy left to lose.

Unsaved edits are never overwritten: while the buffer is dirty it holds the
user's text, and a genuine divergence surfaces as a 409 on the next save with
an explicit keep-mine / take-disk choice.

**A conflict freezes writing**, and that has to include blur and Cmd+S, not
just the idle autosave. Clicking "Keep mine" blurs the editor; before the
freeze covered that path, the blur fired an ordinary save carrying the same
stale base sha, which conflicted again and swallowed the user's choice — so
the button appeared to do nothing and the other version won. Only an explicit
override (keepMine, takeDisk) may write while a conflict is unresolved.

The properties strip works in edit mode too, without a second source of
truth: each of its writes flushes the buffer first (so the server rewrites
what is on screen), then the editor adopts the server's file — `adopt` on
both the save hook and the editor — which also resets the base sha. The
toolbar is stateless: it is handed an `EditorContext` (line, in-table,
heading level, parsed task, callout) after every selection change and runs
commands from editor/commands.ts against the live view.

Live reload: the watcher notices an outside change, the index publishes it
on `/api/v1/events`, and every open tab invalidates the queries that could
be showing it. The stream pings every 15s, because a tunnel or a sleeping
laptop can kill it without an error reaching either end: a tab that hears
nothing for 45s drops the stream, opens another and re-reads everything on
screen, and does the same check the moment it becomes visible again. Read
mode follows for free because its text is derived from
the query rather than copied. The editor is the hard case — it owns a
buffer CodeMirror mutates — and it now takes the change whenever the buffer
is untouched, which is both a freshness fix and a data-loss fix: the clean
path refreshes its base sha, so a stale buffer used to save straight over
the other process with no conflict at all. A dirty buffer is never touched
from underneath and still conflicts on save, where the owner chooses. Events
are not replayed, so a reconnect re-reads everything: the stream drops, and
what changed while it was down was announced to nobody.

A failed save is not believed until the server is asked. A response lost
in transit (the tunnel dropping it) leaves the write applied; the client's
retry then carries the old base sha, gets a 409, and would show a conflict
with its own save — after which read mode renders the buffer snapshot and
ignores every refetch, so task toggles hit the disk and never appear. So on
any save error the client fetches the document first: if the server holds
exactly the text it tried to save, that save landed and state is "saved".

## Testing

Three layers, each for what only it can see:

- **Go unit and integration tests** — the service layer, the index, the
  markdown scanner, and every authorization decision. `internal/auth/exposure_test.go`
  is the fail-closed route inventory: anything touching the vault must be
  Protected(), and a new route that is not listed fails the suite rather than
  being assumed safe.
- **Frontend unit tests** (bun) — pure logic in `web/src/lib`.
- **Browser end-to-end** (Playwright, `mise run test:e2e`) — runs against
  real built binaries serving the embedded SPA. Two instances, because they
  need incompatible configurations: one with auth off, so every spec is one
  navigation from the thing it tests, and one in passkey mode on a
  non-loopback address for the WebAuthn ceremonies and the bootstrap
  enrollment gate. The ceremonies use Chromium's virtual authenticator, so
  they need no test-only bypass in the product. This layer
  exists for the seam between browser, SPA and Go, which is where several of
  this project's real bugs have lived: a document rendering two frontmatter
  blocks, a checkbox that updated the file but not the view, a CSP that
  silently blocked the bundled fonts, and `due: "today"` reaching the
  markdown as the literal word.

The last of those is the pattern worth naming: **the browser has repeatedly
found what a green Go suite could not.** Unit tests assert the behaviour you
thought about; the browser asserts the behaviour the user gets.

## Areas

An area is `area:` in frontmatter, lowercased on read. **Areas are opt-in**: they
are defined in Settings (`.quire/settings.json`, precious, next to auth.db), each
with a colour from a nine-hue palette whose light and dark values are CSS tokens,
and nothing area-shaped renders until two or more exist. An area found only in
frontmatter is still listed, in neutral, so a typo'd filing stays findable and can
be defined with one click. `documents.area` is a column (schema v3)
so every listing, the task views (through their existing documents join) and
Today narrow with one `AND d.area = ?`. "Unclassified" is `area = '' AND type !=
'daily'`: daily notes are the capture spine and belong to every area, never to
none. The switcher is a per-device preference like the theme, and a typed
`area:` in the search grammar outranks it so a URL stays a whole query.

Chosen over fixed areas (a third one would need a code change) and over
directory-based areas (`work/people/` collides with the type directories and
breaks the imported-vault story). Decision made with the owner, 2026-09-02.

A named area filter also matches daily notes. They carry no area because
they belong to all of them, and they are where quick capture writes — a
"personal" view that hid the morning's captures would quietly break the one
promise capture makes. `areaClause` (index/queries.go) ORs `d.type = 'daily'`
into the named branch; `none` still excludes them, since belonging to every
area is not the same as being unclassified.

Inheritance is derived, never written: `documents.area` is the effective
area, `area_explicit` the file's own, `area_from` the path it came through.
`PropagateAreas` (index/areas.go) recomputes all three from every file's
frontmatter links after each index change — a few thousand rows of JSON and
a map lookup per link, milliseconds — so there is no dependency tracking to
get wrong. The v3→v4, v4→v5 and v5→v6 schema changes are in place (`ALTER`s, and v6's
new decision tables), since
dropping index.db would also drop the embeddings. Each migration step runs in
one transaction with `user_version` set inside it; a failure rolls back to the
old version intact and is reported at startup rather than answered with a
rebuild (delete index.db to force one).

The filter value is a comma-separated list ("work,personal", "none,work"):
`areaClause` ORs the members, so the switcher can show several areas at
once and the API/MCP take the same string. A document still has one area.

## Templates

`templates/` is a document type of its own, kept out of everyday listings and
search unless asked for by type. Two conventions and nothing else:
`templates/<type>.md` is that type's default and applies to any body-less
creation of that type (so `templates/daily.md` shapes every new day, with
`{{date}}` bound to the note's own day rather than to now); any other file
declares `for: <type>` and is offered by name. A template's remaining
frontmatter is copied in order into the new document, so a decision template
can carry `tags: [decision]` — which is how PM/dev/CTO document kinds (decision
records, incident reviews, 1:1s) exist without a new first-class type each.

The starter set is installed only from Settings, never automatically, and never
over an existing file: quire does not drop files into a vault unasked, and a
user's edited template must survive a re-install.

## The weekly tier

Daily notes are for capture; the week is for planning and looking back.
`weekly/YYYY-Www.md` is a document type like any other, so it indexes,
searches, links and templates for free. The review around it
(`service/weekly.go`) is composed, never stored: completions inside the
week, still-open work split into *slipped* (due before today, and no later
than the week's end) and *due this week* (today through Sunday — on time,
not late), outstanding delegations, active projects that no open task
points at, meetings held, documents touched. "Active" is the board's status
read through its aliases (`NormalizeProjectStatus`), filtered in the
service rather than in SQL: the index once carried its own list of words
and named the wrong ones, so complete projects showed up as stalled. ISO weeks run Monday to Sunday and belong to the year holding their
Thursday, which is why 2026-W01 starts on 29 December 2025 — `service/weeks.go`
is pure so that arithmetic is testable without a clock.

Two failures were silent and now are not. A repeating task only ever spawns
its successor through quire's own toggle, and the vault is deliberately
editable everywhere else, so a renewal ticked off in vim vanished; and a
`🔁` spec outside the grammar was stored as no recurrence at all, so the
marker sat in the task's own name doing nothing. `RecurrenceProblems`
finds both — completed-and-repeating with no open sibling of the same text
in the same document, and a `🔁` in the raw line with an empty parsed spec
— and `RestoreRecurrence` writes the missing occurrence from the completed
line, so the repair is the same code path as the toggle.

Names shared by several documents are the other silent one: link
resolution takes the lowest path deterministically, so the second Sarah
Chen cannot be linked by name at all. `quire doctor` reports them, and the
`[[` completion shows paths instead of types when titles collide.

## Journal and tags

The journal (`/journal`) is a paged, newest-first read of daily notes, driven by
`GET /api/v1/daily?before=`. Daily paths sort lexically as dates, so "the ten notes
before this date" is one indexed query with no date parsing. Each day renders
through the same Markdown component as a document page, so task toggles work in
place — which exposed that a toggle resolves its task id through the *index* while
the page reads the *file*: after an external edit there is a debounce-wide window
where the file is ahead of the index and a toggle 404s. It self-heals in under a
second and is not worth a fallback scan, but the E2E test waits for the index
rather than the DOM for exactly that reason.

Tags are one concept with two spellings — `#tag` in prose, `tags:` in frontmatter —
merged at index time. `#tag` in prose renders as a link to the tag search; a purely
numeric `#123` is not a tag, matching Obsidian.

## Work items

`AB#2433` (Azure Boards' spelling) and a purely numeric `#2433` are work-item
references; the numeric form is exactly the one that is never a tag (a tag needs a
letter, in the index's `tagRe` and the renderer's `TAG_RE` alike, as in Obsidian), so
the two never compete. A reference starts at a line start, space or `(`/`[` and ends
before any word character — `page#12`, `#12abc` and `#1-2` stay text. The rule lives
in `web/src/lib/workItems.ts`, mirrored by the editor's `workItemMark.ts`.

Where they link is one setting, `work_item_url` in settings.json (`GET/PUT
/api/v1/work-items`), an http(s) URL with `{id}`. remarkQuire always emits work-item
link nodes and the renderer decides — a link when the template is set, the text as
written when not — so toggling the setting needs no re-parse. Task rows run task text
through the same split. When set, MCP instructions tell agents the convention.
Share pages deliberately do not link them: they are public and the tracker is not.

**Follow-up, not built:** showing an item's state (title, status, assignee) inline.
That means calling the Azure DevOps REST API with a PAT — a stored secret with its own
lifecycle, caching and rate limits — and is a feature of its own.

## Semantic search

Opt-in, keyed on `QUIRE_OPENAI_API_KEY`, because it sends note text off the
machine; with the key unset the pipeline, its routes' useful behaviour, the
MCP tools and the UI toggle all vanish rather than degrade. `internal/semantic`
owns it: an OpenAI-compatible `/embeddings` client, a chunker (one passage
per heading section, long sections split at paragraphs, each prefixed with
"Title › Heading" so the vector knows its context), and an embedder that
hangs off the index's `Notify` hook.

Vectors are `text-embedding-3-small` truncated to 512 dimensions (Matryoshka;
the model is trained for it) and stored in index.db's `embeddings` table —
derived data, so it is rebuilt after a reindex, at a cost of cents. Every
chunk is fingerprinted by (model, text), so a warm start or an edit to one
section re-embeds nothing it doesn't have to. Search is a brute-force dot
product over an in-memory copy: 20k chunks is 40MB and a few milliseconds,
and an ANN index would be complexity a personal vault doesn't need. Related
documents reuse the document's own stored vectors (its centroid), so the
rail costs no API call. Related has two gates, because notes from one
person share vocabulary and structure and an absolute bar alone lets the
whole vault through for a short note: a floor of 0.4 cosine, plus (once
the vault has 20+ documents) mean + 1.5σ of the note's similarity to
everything; and a note with under ~80 characters of body relates to
nothing, since every title is a little like every other.

Failures degrade to full-text: a 429 or 5xx re-queues the batch after a
pause, a permanent error is logged and shown in Settings, and the document
stays findable the ordinary way. Tests never touch OpenAI —
`semantictest.Server` (Go) and `e2e/fake-openai.ts` (Playwright) serve a
bag-of-words fake with the real request/response shape.

## Screenshot descriptions

Opt-in, keyed on `QUIRE_VISION_MODEL` rather than on the API key alone:
`QUIRE_OPENAI_BASE_URL` is documented as any compatible server, and plenty of
them serve embeddings without serving vision, so keying this off the key
would turn "semantic search works" into "every paste 404s". With it unset
nothing changes — an attachment keeps being labelled with its filename.

`internal/vision` is one `/chat/completions` client. The image goes as a
base64 data URL, because the vault is private and there is no address the API
could fetch. The description lands in the alt slot that `![...](path)`
already had, which is the whole trick: it is markdown on disk, so it is
backed up, diffed, read by any other editor, and indexed by both full-text
and embeddings for free — no sidecar table, no new format, and screenshots
become searchable.

Describing happens synchronously in `SaveAttachment`, which sounds wrong and
is not: the editor already inserts a placeholder on paste and swaps it for
the server's markdown when the upload returns, so the cost is a slightly
longer swap rather than a blocked editor. It is bounded by a 25s timeout and
fails soft in every direction — vision off, a format no API accepts (`.svg`
is markup and `.heic`/`.avif` are rejected, so the gate is narrower than the
app's own `isImageExt`), an oversized image, a slow or failing call — because
an image labelled with its filename is a small loss and a paste that fails
because a third party had a bad minute is a large one.

Alt text is sanitised before it is written: a `]` would close the reference
early and a newline would break it outright.

Images pasted before vision was on are caught up by a backfill that starts
30s after boot (`internal/service/backfill.go`, off with
`QUIRE_VISION_BACKFILL=false`). It describes only references whose alt text is
empty or a bare filename — a heuristic, but prose someone typed rarely ends in
`.png` — and skips fenced blocks and inline code, using the same fence rule as
the scanner so the two agree about what is code. It rewrites just the alt
bytes, re-reading each note right before its hash-guarded write, and keeps the
note's modified time: `mtime` orders recent documents and fills the weekly
review's "touched", and a maintenance pass must not make fifty old notes look
like this week's work. Each distinct image is described once however many
notes embed it, rate limits are retried with backoff, and a described alt is
no longer filename-shaped — so the run is idempotent, and every start after
the vault is caught up costs nothing.

Agents get `read_attachment`, which returns the image itself as MCP image
content — better than OCR, since the model reads the screenshot rather than
just its glyphs. The tool points at the alt text first, so the common case
costs no image transfer at all.

## Drawings

An Excalidraw drawing is two vault files with one stem: `x.excalidraw` (the
scene JSON, what the editor reopens) and `x.excalidraw.svg` (a render). The
note embeds only the render, as a plain `![](…svg)`, which is the whole
point: every consumer that isn't quire — share pages, print, vim, Obsidian,
GitHub — sees an image and needs no plugin, and the app recognises the
suffix and offers an editor. Fidelity holds: the markdown is exactly what a
person would have written by hand.

`POST /api/v1/drawings` creates the pair (the server picks the path, like an
upload) and `PUT /api/v1/drawings/{path}` replaces both. Saves are last-writer-
wins; the scene has no mergeable structure and is edited in one modal at a
time. The render is validated as a script-free SVG and served — by the files
API and by shares alike — under a CSP that allows inline styles and data:
fonts/images and nothing that can reach the network.

The Excalidraw package is a lazy chunk, loaded on first use; its fonts are
copied into the bundle by a small Vite plugin (all families but the 12MB
CJK one) and pointed at via `EXCALIDRAW_ASSET_PATH`, so the app-level CSP
stays `default-src 'self'`. The editor is a full-screen dialog rather than a
`Modal`: Excalidraw owns Escape and single-key tools, so keys are stopped at
the dialog root instead of reaching the global keymap.

## Sharing

Shares live in auth.db (grants, not derivable from the vault): 16-char random token →
one document, optional expiry, soft revocation, view counts. `/s/<token>` renders a
standalone server-side page (goldmark, raw HTML escaped, wikilinks flattened to styled
text — their targets are private, callout markers become bold titles) under a strict
CSP (`default-src 'none'`; the page carries no JavaScript). Attachments are served
through the share only if the shared document **references** them — membership in the
goldmark AST's link/image set, not a substring scan of the markdown, which used to mean
that merely naming a file in prose published it. Markdown never serves through the file
route. Revoked/expired/nonexistent are indistinguishable 404s.
A share belongs to the document, not to the name it had: a rename in quire takes its
links along, and a document that leaves the vault (deleted, or moved by something else)
has its links revoked, so that a new document at the old path is never published by them.
Documents that went while quire was down are caught after the startup scan, unless the
vault is entirely empty, which looks more like a missing mount than an emptied vault.
Revocation is final, even if the file comes back a moment later (a git branch switch): a
link that is dead by mistake can be made again, one that shows the wrong note cannot be
taken back. The limit is a file replaced in place from outside: that looks exactly like an
editor saving, so the link shows the new content.
Share URLs are built from `base_url`, so they are only correct if it is.

## OAuth 2.1 for remote MCP

A built-in authorization server (internal/oauth) lets hosted clients (claude.ai
connectors, Claude Desktop) connect by URL alone: RFC 8414 metadata, RFC 7591 dynamic
client registration (capped unconsented registrations), PKCE-S256-only code flow,
1h access tokens + 30d rotating refresh tokens with reuse detection, RFC 7009
revocation. Public clients only. A 401 from /mcp carries the WWW-Authenticate
resource-metadata challenge — that header is the whole discovery mechanism.

Consent is the owner's, proved by a passkey session (or the loopback-only auth-none
listener, which nobody remote can reach by construction). Anyone else who lands on
/oauth/authorize is told to sign in rather than shown a form they could approve.
The consequence is worth stating plainly: **`token-only` mode cannot complete an
OAuth flow**, because it has no browser-shaped credential — quire warns about this
at startup. Run `passkey` if you want claude.ai connectors.

## Email

The provider abstraction is SMTP itself (every transactional provider exposes it);
internal/mail wraps wneessen/go-mail behind a Sender interface so an API transport
can slot in later. One consumer today: the morning digest (meetings, birthdays,
overdue, due, waits gone stale, waiting) at QUIRE_DIGEST_TIME — quiet days send
nothing.

## Calendar feeds

The owner's calendar comes in read-only from secret ICS URLs (Fastmail,
Google and iCloud all publish one), because that needs no OAuth app, no
CalDAV client and no provider-specific code — and quire never writes to a
calendar, so read-only loses nothing. `internal/calendar` owns it.

**Public addresses only.** The server does the fetching, so a feed URL could
point it at its own loopback services, the cloud metadata endpoint or the LAN.
The fetch client's dialer refuses loopback, private (RFC 1918, ULA), link-local,
multicast and unspecified addresses — checked on the address actually dialled,
after DNS, so a public name resolving inward and every redirect hop are covered —
and uses no proxy (through one, the check would vet the proxy). Auth mode `none`
lifts the guard: its listener is loopback-only, so whoever can add a feed is
already on the machine, and the e2e suite's fake provider lives on loopback.

**Library.** `emersion/go-ical` parses (line folding, escaping, parameters)
and `teambition/rrule-go` expands recurrence. rrule-go is a port of
python-dateutil's rrule, the implementation most calendar software is
checked against. `apognu/gocal`, the usual one-package alternative, expands
recurrence itself from FREQ, INTERVAL, COUNT, UNTIL, BYDAY and BYMONTH only
(v0.9.1), ignoring BYMONTHDAY, BYSETPOS and the rest — and recurrence is
exactly where calendar code goes wrong. go-ical's own `RecurrenceSet` helper
is not used: it fails a whole event on a TZID Go does not know (Outlook
writes "Pacific Standard Time") and on comma-separated EXDATE lists, both
common in real feeds. quire resolves TZIDs itself — IANA, then a table of
common Windows names, then the owner's zone — and applies RECURRENCE-ID
overrides: a moved occurrence appears at its new time (even when its
original slot is outside the window) and a cancelled one disappears. Rules are anchored in the
event's own zone, so a weekly 10:00 stays 10:00 across daylight saving.

**Cache, not store.** The fetcher keeps each feed's *parsed* calendars in
memory and expands on every query, for exactly the window and zone asked
for. Changing the time zone therefore needs no re-fetch, any range can be
asked for (`calendar_events` caps it at 92 days), and nothing about events
touches index.db or the vault. A restart costs one fetch. Feeds poll every
ten minutes; a failing feed backs off from a minute to an hour and keeps
serving its last good copy, since an hour-old agenda beats an empty one.

**The URL is a password.** It lives in `.quire/calendar-feeds.json`, 0600,
rather than in `settings.json` (0644 and meant to be read by hand). The API
takes it once and only ever returns a masked form; there is no MCP tool for
managing feeds, since that would invite pasting a credential into a chat.
Go's HTTP errors quote the URL they failed on, so every fetch error is
stripped of it before it is logged or shown in Settings — the tests assert
the secret appears in neither.

**Event → note is frontmatter.** "Create meeting note" writes an ordinary
meeting from the meeting template, dated at the event's start, and records
`event_uid:`. The occurrence key is (event_uid, the note's own date), so a
recurring 1:1 gets one note per occurrence, the button is idempotent, and a
note survives its feed being removed. Attendees are matched to people by
`email:` (a string or a list), then by name through ordinary link
resolution; matched ones become `people:` wikilinks, the rest are named on
the template's Attendees line.

**Meeting prep** composes, per attendee with a page, the most recent other
meeting linking them that started before this one, open and ⏳ waiting tasks
that mention them, their company and recent non-meeting notes — from
`Backlinks` and `TasksMentioning`, the queries `person_context` and the
person page already use, so the three cannot disagree.

## Printing / PDF

PDF export is the browser's, not the server's. Anything that renders Mermaid
needs a browser engine: embedding headless Chrome would add hundreds of
megabytes and a browser's attack surface to a distroless image, and pure-Go
PDF libraries cannot execute Mermaid's JavaScript at all. Printing the page
we already render gets diagrams, images, highlighted code, callouts and
tables for free, because it *is* the rendered DOM.

Three things make that produce a good PDF rather than a screenshot of an app:
print CSS hides the chrome and controls fragmentation (nothing breaks inside
a code block, callout, table row or image; headings never end a page; external
link targets are spelled out since paper has no hrefs); the light palette is
restated under `@media print` so a dark-mode session doesn't print white on
black; and Mermaid diagrams are re-rendered in their light theme first.
Cmd/Ctrl+P is intercepted so that last step can finish — `beforeprint` cannot
be awaited, so the diagram swap has to happen before the dialog opens. Share
pages carry their own copy of the same rules, since a recipient prints too.

Callout panels are tinted across their whole background rather than marked
with a left edge alone. That forces all eight types to have distinct hues
(note/info, tip/success and warning/question would otherwise be identical
panels), derived from the existing semantic tokens.

## Agent guidance

The MCP server's `instructions` are composed at session start from built-in
working rules plus the owner's own guidance, stored as `AGENTS.md` in the
vault. Vault-as-storage (rather than a settings row) is deliberate and follows
the product's premise: it is editable in the app *and* in vim, greppable, and
versioned by the vault's git repo. The server is constructed per request,
so edited guidance reaches the next call without a restart.

Because every agent is handed it, only the owner in person may change it —
through any route, not just `PUT /api/v1/agent-guidance`. The service layer
enforces this once (`internal/service/guard.go`): REST handlers and MCP tools
acting for a delegated principal get a per-request view of the service whose
every vault write and delete refuses `AGENTS.md` (case-insensitively, since
APFS is), so document saves, renames onto or off it, frontmatter edits, task
toggles and line removals are all covered, and a new route cannot reopen it.

## Frontend types are generated

`internal/service/apitypes.go` holds every wire shape, and `mise run gen`
(tygo) derives `web/src/api/generated.ts` from that file alone; `types.ts`
re-exports it. `mise run lint` fails when the checked-in output is stale, so a
renamed Go field breaks the build instead of surfacing as a runtime bug.
Pointers generate as `T | null` because Go marshals nil as `null`, not as an
absent key — getting that backwards is exactly the drift this prevents. Request
bodies (TaskEdit) stay hand-written: "key omitted = leave unchanged" is not a
shape generation can express.

## Auth modes

```yaml
auth:
  mode: passkey   # passkey | none | token-only
```

- `none` — local/dev mode. Singleton user, all scopes. **Refuses to start unless bound
  to loopback**; no override. That invariant is the whole safety story — the
  magic-cookie-URL idea is rejected (no real boundary on a single-user machine; URL
  secrets leak into history/screenshots). `mise run dev` and bare `quire serve` with no
  config default to this, print the URL.
- `passkey` — the mode for any human-facing install. `go-webauthn/webauthn`; server-side sessions
  (32-byte token, HttpOnly, SameSite=Lax, Secure off-localhost, 30-day sliding).
  Bootstrap: first visit registers the first passkey and prints 8 single-use recovery
  codes (argon2id-hashed). Recovery login forces new passkey registration and burns the
  code. **Claiming is gated**: the first registration requires an 80-bit
  enrollment code minted at startup and printed to the log, because an
  unclaimed instance on a reachable address otherwise belongs to whoever loads
  it first — and `/api/v1/auth/status` advertises that it is unclaimed. The
  gate applies on every listener: the usual deployment binds loopback behind
  a proxy or tunnel, so the listen address says nothing about who can reach
  it. The code travels in the `X-Quire-Enroll-Code` header (never the URL,
  which proxies log), and `register/begin` is rate limited on its own budget.
  RP ID binds to `base_url`'s hostname — passkeys registered at one hostname do
  not work at another, so changing how you expose quire means re-registering.
- `token-only` — headless boxes: bearer tokens only, no browser login.

## Frontend

React 19 + TS + Tailwind v4 (`@theme` tokens, no config file), TanStack Router + Query,
CodeMirror 6, Lucide, Inter + JetBrains Mono. Dense-technical house style; calm, not
enterprise. Light/dark/system with pre-paint class script. Bundle budget ~500KB gz on
the critical path — Mermaid, syntax highlighter, lightbox lazy-loaded.

**Keyboard model: Linear/Gmail-style single keys, not modal vim.** Outside text inputs,
single keys are commands; inside editors, commands need modifiers. Focus is never
nowhere; `Escape` always goes one level out. Day-one keys: `Cmd+K` palette (`>`
commands, `#` tags, `@` people), `j/k` list movement (the arrows too, once
a row has focus — until then they scroll the page, which on a document or
the prose half of Today is what they are for; `keys/listMovement.ts`), `Enter` open, `x` toggle task,
`e` edit, `Cmd+Enter` save+exit, `c` capture, `g` chords (`g t` Today, `g i` Inbox,
`g d` daily…), `/` search, `Cmd+[`/`Cmd+]` history, `s` snooze (typed natural dates),
`?` cheat sheet. A list may add its own per-item keys (`useListNav` `itemKeys`),
checked before the built-ins — the inbox's triage keys, which take `s` for someday.

**No write fails silently.** The QueryClient's MutationCache toasts every failed
mutation (`web/src/api/queryClient.ts`). A component that renders the error itself —
a dialog's "Couldn't create — …" line — opts out with `meta: { inlineError: true }`
rather than showing it twice; a 401 is left to the auth gate.

**Editor details that matter:** complete list continuation (Enter continues, empty item
exits, Tab indents), `[[` autocomplete <50ms with create-if-missing, `#` tag
autocomplete, paste-image inserts placeholder immediately and resolves in place (no
dialog ever), `Cmd+L` checkbox toggle, live-preview decorations that reveal raw source
when the cursor enters, frontmatter folded to a strip, no smart quotes, no autosave
churn (idle-debounced single write per burst).

**Views:** Today (home, not customizable: daily note + calendar agenda + meetings +
overdue/due/available tasks + waiting + recent), Inbox, task views, per-type lists, document page
(read/edit; split view desktop-later), person/project/company/meeting pages with
SQL-driven rollups (backlinks, open tasks, recent meetings, last-interaction).

**Mobile is capture + glance + read**, and says so proudly: Today, quick capture
(≤3 taps, keyboard up, no required fields, no type-picker — everything lands in Inbox),
task list (check/snooze one-thumbed), and gorgeous read view. Bottom nav, FAB, 44px
targets, PWA-installable. Serious editing is a desktop activity.

Life-admin requirements folded in: person pages carry `role`/`birthday` and surface
last-interaction staleness; birthdays feed Today; capture-photo→task is the flagship
mobile gesture (v0.2); hard-dated tasks visually distinct from soft-recurring ones so
overdue-soft never screams.

## Build & release

`mise` implements the house contract (`setup/dev/test/lint/fmt/check/build`). Dev:
Go on `127.0.0.1:8321`, Vite on `:5173` proxying `/api` + `/mcp`. Prod: `web/dist`
embedded via `go:embed` (a `dev` build tag swaps in a proxy so the binary runs without
a frontend build). CI (GitHub Actions) runs `mise run check` on push/PR. Release on
tag: frontend build → GoReleaser → linux/darwin × amd64/arm64 binaries
(`CGO_ENABLED=0`), multi-arch `ghcr.io/jclement/quire` Docker image, Homebrew tap,
cosign signing — per the house `shipping` pattern.

## Key decisions

1. **Path as identity, no UUIDs** — grep-able vault, no metadata churn; rename is a UI
   operation that rewrites links with consent.
2. **Two databases** — index.db is disposable by construction (`quire reindex` proves
   it); auth.db holds the only state that can't be rebuilt. Backup = vault + auth.db
   + config.
3. **Git-backed vault, commit-only** — the vault is a local git repository (go-git;
   auto-init, debounced 60s auto-commit, flush on shutdown, `QUIRE_GIT=false` opts
   out). quire never merges, never pushes, never touches remotes: it is the vault's
   time machine, not a sync system. Add a remote yourself and push whenever; quire
   won't interfere. Staying in go-git's commit-only subset keeps git out of the
   Docker image.
4. **`auth: none` bound to loopback instead of a magic cookie** — a real invariant
   beats a decorative secret.
5. **One service layer under REST and MCP** — transports cannot drift on permissions.
6. **Coarse scopes (4)** — a single-user instance doesn't need a 14-scope matrix
   nobody configures correctly.
7. **modernc sqlite over CGO** — trivial cross-compilation and distroless images are
   worth ~2× query cost at personal-vault scale; escape hatch is a build tag.
8. **Content-hash task IDs** — no `🆔` churn in files; rewording recreates a task,
   accepted.
9. **Daily note is a first-class type** — it's the capture spine and Today anchor, with
   behavior no other note has (auto-create, date nav, template).
10. **People/companies/projects capture full metadata from day one but render as
    rollup pages** — the aggregation views deepen over releases; the data (links in
    frontmatter) is right from the first meeting note, so richer pages light up
    retroactively.
11. **Exposure is a sidecar's job, not the app's** — quire embedded tsnet through
    v0.1.1 and split its own surface between tailnet and Funnel visitors. That split
    caused a critical vulnerability (see "Getting to it from outside"), pulled in 196
    Tailscale packages, and bought something a five-line sidecar container gives back.
    The app authenticates every route itself and is safe to expose whole; the tunnel
    is transport.

## v0.1 — in / out

**In:** serve/reindex/doctor/token; vault CRUD + watcher + FTS5 search; notes, daily
notes, meetings, tasks fully; person/project/company as typed stubs with backlink+task
rollups; editor (edit/read/split) with the details above; palette; Today; Inbox; quick
capture; image paste; Mermaid + callouts + highlighting; MCP over bearer tokens;
Docker + compose; responsive mobile; **sharing
links** (the "sitter link"); **recurrence with lead time** (`🔁 every N unit [when
done]`; the due−defer gap is the lead time and carries forward);
**rename-with-link-rewriting** (only links that stop resolving get rewritten; the old
name becomes the alias so prose reads unchanged); **task edit/snooze** (surgical
marker rewrites); **CLI verbs** (`quire task add/search/today` over the HTTP API);
**passkeys + recovery codes** (bootstrap-claimable, then session-gated).

**Out (v0.2+):** import wizard (mostly moot — point the data dir at an existing
vault and reindex), offline service worker, in-app vault history browser (the git
history exists; browsing/restoring is UI work), multi-user (indefinitely deferred).

## Performance budgets (10k docs / 50k tasks)

Cold start <1s; full reindex <10s, never blocks serving; search <50ms server-side;
palette open <100ms; page nav <200ms; editor open (1MB file) <300ms; task toggle and
capture optimistic (0ms perceived).

## Known limitations

- Rewording a task in markdown resets its identity (completion history survives via
  `✅` stamps in the file).
- External renames dangle backlinks until fixed (`quire doctor` lists them).
- No merge on conflict — the user picks; the losing version is preserved as a
  `*.conflict-<timestamp>.md` file, surfaced in the UI.
- `auth: none` trusts the machine boundary entirely (by design; loopback-only).
- Single vault per instance.
