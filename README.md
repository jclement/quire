# quire

The best damn notes app: a self-hosted personal knowledge & work hub in one Go binary.
Markdown on disk is the source of truth; quire adds first-class People, Companies,
Projects, Meetings, Daily Notes and real task management on top — fast, keyboard-first,
beautiful on mobile, and operable by AI agents over MCP.

> Markdown owns the knowledge. The application owns the experience.

See [DESIGN.md](DESIGN.md) for architecture and decisions; [idea.md](idea.md) is the
original product spec.

## Quick start (dev)

```sh
git clone https://github.com/jclement/quire
cd quire
mise install
mise run setup
mise run dev        # single-user, no auth, http://localhost:5173 (Vite → Go on :8321)
```

The dev instance runs with `QUIRE_AUTH_MODE=none` against a scratch vault in
`tmp/data/`. `mise run dev:reset` wipes local state.

## Installing the CLI

The same binary is both the server and the terminal client, so on a laptop
you usually just want the client, pointed at a quire running elsewhere:

```sh
brew install jclement/tap/quire
export QUIRE_URL=https://quire.example.com QUIRE_TOKEN=sk_…
quire today
```

Or grab a binary from [releases](https://github.com/jclement/quire/releases).

## Running for real

Three complete, copy-and-run deployments live in [deploy/](deploy/) — pick the one
that matches how you want to reach it, `cp .env.sample .env`, fill in a few values,
`docker compose up -d`:

| Sample | Reachable from |
|---|---|
| [`deploy/tailscale`](deploy/tailscale/) | your tailnet only |
| [`deploy/tailscale-funnel`](deploy/tailscale-funnel/) | your tailnet + the public internet |
| [`deploy/cloudflare-tunnel`](deploy/cloudflare-tunnel/) | the public internet, on your own domain |

Images are published to ghcr:

| Tag | What it is |
|---|---|
| `:edge` | Every push to `main` — what to run if you want today's work |
| `:main-<sha>` | One specific commit, to pin or roll back to |
| `:latest`, `:x.y.z` | Tagged releases (also published as signed binaries) |

Create API tokens in **Settings → API tokens**, or from the CLI:

```sh
docker compose exec quire quire token create claude read write tasks
```

Point Claude Code (or any MCP client) at `https://<host>/mcp` with that bearer token.
Settings also lists every connected OAuth app and every live share link, each with a
one-click revoke — that page is the answer to "what can currently reach my notes?"

A complete backup is `data/vault/` + `data/.quire/auth.db` + `data/.quire/config.yaml`
+ `data/.quire/settings.json` + `data/.quire/calendar-feeds.json`.
The index is disposable: `quire reindex` rebuilds it from markdown. `quire doctor`
lists dangling wikilinks.

### Getting to it from outside

quire speaks plain HTTP on one port and does not terminate TLS. Put it behind
something that does. It has no opinion about which, and needs to know only one
thing: **`QUIRE_BASE_URL` must be the URL you actually reach it at** — share
links, passkey RP ID, and OAuth discovery are all built from it.

Three shapes that work, cheapest first:

**Tailscale sidecar** — private, no public exposure at all; the tailnet supplies
HTTPS and MagicDNS. Add Funnel to the same serve config when you want share links
and claude.ai connectors to work from the internet.

**Cloudflare Tunnel** — a public hostname on your own domain with no inbound ports.

**Your own reverse proxy** — Caddy, nginx, Traefik. Nothing special required; just
forward to `:8321` and set `QUIRE_BASE_URL`.

Whichever you pick, **quire's own auth is what protects it** — the proxy is transport,
not a security boundary. Every `/api/*` and `/mcp` request is authenticated in-process,
so exposing the whole app is a supported deployment, not a workaround. Run it in
`passkey` mode if a human uses it.

### Sharing

Any document can get a revocable share link (`/s/<token>`): optional expiry, view
counts, referenced attachments included, rendered as a clean standalone page. Share
pages are the one route that is deliberately readable without credentials — anyone
holding the link can read that document, so the link is the secret. Revoking kills it
instantly.

### Auth modes

- `none` — loopback only (enforced at startup). Dev and "just run it on my laptop".
- `token-only` — bearer tokens (`quire token create`). Headless/agents.
- `passkey` — WebAuthn: the first registration claims the instance and issues 8
  single-use recovery codes; sessions are server-side cookies; more passkeys
  manageable once logged in. That first registration always needs the
  **enrollment code** printed in the server log at startup, so a
  publicly-reachable instance cannot be claimed by whoever finds it first —
  even one listening on loopback behind a proxy or tunnel. `QUIRE_BASE_URL`'s hostname is the RP ID — passkeys only work at that
  exact hostname — and it must be a **hostname, not an IP**: WebAuthn binds
  credentials to a domain, so quire refuses to start in passkey mode with an
  IP in `QUIRE_BASE_URL`. This is the mode to use for anything a human logs
  into, and the only mode in which OAuth consent can be approved.

### Bringing an existing vault

Point `QUIRE_DATA_DIR` at a directory whose `vault/` is your existing markdown
and run `quire reindex`. Nothing is rewritten: frontmatter, directory
structure, attachments and wikilinks are preserved as they are.

Type inference reads the top-level directory case-insensitively, so `People/`,
`Projects/`, `Meetings/`, `Companies/` and `Daily/` are recognised alongside
their lowercase forms. A directory named something else — `Meeting Notes/` —
stays a plain note; add `type: meeting` to a document's frontmatter to type it
explicitly, which always wins over the directory.

`[[Page]]`, `[[Page|alias]]` and `[[Page#Heading]]` all resolve to Page.
`quire doctor` lists anything that does not.

### Git-backed vault

The vault is a local git repository by default: auto-initialized, with debounced
auto-commits after edits settle and a flush on shutdown. quire never pushes or merges
— add your own remote and push whenever you like. Your `.gitignore` is honoured and
never edited; quire's own `.quire-write-*` temp files are left out of commits without
it. `QUIRE_GIT=false` opts out.

### Life admin

Tasks recur with real semantics: `- [ ] Renew registration 🔁 every year 🛫 2026-08-10
📅 2026-08-31` — completing it mints next year's line, and the 🛫→📅 gap (your lead
time) carries forward. `🔁 every 3 months when done` repeats from the completion day
instead. Person pages with a `birthday:` field feed a birthdays section on Today.
Mobile capture is one gesture: photo → dated task with the image attached
(`POST /api/v1/capture`).

### Relationships

Entities relate through wikilinks, either in prose (`met [[Sarah Chen]] about
[[Project Apollo]]`) or in frontmatter (`company: "[[Acme]]"`,
`people: ["[[Sarah Chen]]"]`). Both are indexed, so either produces a backlink
on the target, and person/company/project pages assemble themselves from them.

**Unwritten** (in the sidebar) lists names your notes link to that have no page. When
one is probably someone you already have — `[[Frances]]` and a `Frances Bagley` person
page — the row says so and **Add alias** adds "Frances" to her `aliases:`, after which
every such link resolves. Several plausible matches (two Davids) are all shown; you
pick. Otherwise, **Create** writes the page as whichever type it should be.

### Editing

A new document opens straight into the editor, in whichever of Edit or Split
you used last (remembered per device, like the theme). `e` edits, ⌘E cycles
read → edit → split, and Escape or Read flushes the save. Double-clicking the
rendered note — or long-pressing it on a touch screen — edits it too, in
whichever of the two you used last; links, checkboxes and images keep their
own click. A note changing
underneath you — an agent through MCP, vim, a `git pull`, another tab —
shows up live: read mode follows the file, and the editor takes the change
too whenever you have not typed anything. Once you have unsaved work the
buffer is left alone and saving raises the conflict banner instead, where
you choose. In Split, the
preview's checkboxes flip the task in the editor buffer, so they save with
whatever else you are typing.

A toolbar of icons sits above the editor (hover for what each does):
Heading (H1–H3 or plain), Task (prose becomes a task and its details open;
a task opens its details — due, defer, priority, waiting, repeat, the emoji
grammar written for you), Callout, Reformat table and Edit as grid (lit
while the cursor is in a table), and Drawing. Everything acts on the cursor
line.
The properties strip — area, tags, people, companies — stays while editing:
a change flushes the buffer, rewrites the file, and loads the result back
into the editor, so nothing typed is lost. The editor shows the body only:
frontmatter is the app's, edited through the strip (or vim — the file is
still the file), and rides along untouched on every save. The toolbar
sticks to the top of the page while you scroll.

### Areas

Optional, Nirvana-style **work / personal / unclassified**, as a frontmatter key:

```yaml
area: work
```

Define areas in **Settings → Areas**, each with a colour. Nothing area-shaped
appears until you have two or more; then a switcher at the top of the sidebar
narrows Browse, Search, Tasks and Today to one area, remembers your choice per
device, and files new documents under it. Every document page gets an area chip
to re-file it in place, and its colour shows as a dot wherever the area does.
Daily notes never have an area — they belong to every one. `area:work` works in
search too, and the CLI/MCP accept an area on listing and creation.

A new document files under the area you are looking at, when that is
exactly one — the switcher's area, or the area of the document you created
it from. Several areas selected, or none, means nothing is guessed.

A document without an area of its own inherits one through its links: a
person files under their company, a project under its company (else its
first person), a note or meeting under its first person (else company, then
project). Explicit always wins, the chain follows (note → person →
company), and nothing is written to the inheriting files — the badge shows
"inherited" with a dashed border, and picking an area there overrides it.

The switcher is a badge in the sidebar — "Area: all", or the coloured dots
and names of what is selected — and its picker takes several areas at once,
so Work and Personal can be on together (the API and MCP take the same thing
as a comma-separated list: `area=work,personal`). A document shows its own
badge, "Area: unassigned" or its area in colour, and clicking it re-files
the document.

### Templates

Templates are ordinary markdown under `templates/`. `templates/meeting.md` shapes
every new meeting (likewise `person`, `project`, `daily`); any other file with
`for: note` in its frontmatter is offered by name in the New dialog. `{{title}}`,
`{{date}}`, `{{time}}` and `{{datetime}}` expand; the template's remaining
frontmatter (say `tags: [decision]`) is copied into the new document.

**Settings → Install starter templates** writes a working set for someone who
runs engineering — meeting, 1:1, decision record, project brief, incident
review, weekly review, and a daily-note shape — without touching any template
you already have.

### Capture

`c` (or the button on mobile) opens quick capture. It takes a **task** or a
plain **note** — not every thought is an action, and one forced into a
checkbox sits in the task inbox pretending to be one. Tasks take Today,
Tomorrow, Weekend, or an exact date without a second visit. Both land in the
day's `## Captured` section when the daily template has one, rather than at
the end of whatever the file has become by mid-afternoon. A photo attached
to a task uploads and embeds inline.

### Weekly

`/weekly` is the tier above the daily note: planning and retro rather than
capture. Everything above the note is composed from the index — what landed
inside the week, what slipped (already late) and what is still due this week,
what is still delegated, which active projects have no open task at all, the meetings held and the documents touched — so a
Friday review is a reading rather than a remembering. The week's own note
(`weekly/2026-W36.md`) is created on demand from `templates/weekly.md`.
It also lists **recurrences that stopped**: a `🔁` task completed anywhere
other than quire (vim, Obsidian, a hand edit) never spawns its successor,
and a `🔁` spec the grammar cannot read never repeated at all. Both used to
fail in silence. "Restore" writes the occurrence the toggle would have
written, lead time kept. Agents get the same payload through the
`week_review` tool.

### Journal

`/journal` is every daily note on one scrolling page, today first, history
loading as you scroll. Checkboxes toggle in place; each day's heading opens it
for editing. The Daily page has a Journal toggle and the sidebar links both.

### Tables

Hover a rendered table and click **Edit table** to work on it as a grid: type
into cells, add or remove rows and columns, click a column header to cycle its
alignment, and save. Pipes and line breaks typed into a cell are escaped for
you. In the editor, a "Table" panel appears while the cursor is inside one,
with **Reformat table** (⌘⌥T, pads every column to its widest cell), **Edit as
grid**, and Tab moving between cells. Tables inside fenced code are left alone.

### Entity pages

A person, company or project page assembles itself: the rail carries
**Waiting on them** (people and companies: what they owe you, with how many
days each has waited), **Open tasks** (every open task anywhere in the vault
that names it — "what am I still owed about Acme"), **Linked from**
(backlinks), and **Similar** when semantic search is on. Agents get the same
rollup in one call through the `person_context` tool.

### Projects

A project is **planned**, **active**, **on hold**, **complete** or
**cancelled** — the `status:` chip on its page sets it. Closing one writes
`completed:` or `cancelled:` with the date, the way a task gets ✅ or ❌, and
reopening it takes that away. Older words (`someday`, `waiting`, `completed`,
`archived`, `done`…) are read as the nearest status; the file is only rewritten
the next time you set one.

Projects can be a list or a **board** (the toggle is remembered per device):
a column per status, a card per project with its company, due date (red when
past) and tags. Drag a card across columns to change its status, or up and
down to order the column — the order is a `rank:` in the project's
frontmatter, so it travels with the file. Complete and Cancelled show what
closed in the last 15 days, with the rest behind an "N older" row; any column
folds to a thin strip that still takes drops (Cancelled starts folded). On a
phone, rest a finger on a card to pick it up; with a keyboard, Space picks up
and drops and the arrows move.

### Tasks: waiting, someday, triage

`⏳ 2026-09-20` means waiting since the 20th; a bare `⏳` still works, with no
age. Who you are waiting on is usually the first person or company the line
already links — `Get SOC evidence from [[Frances Bagley]] ⏳ 2026-09-20` is
Frances's — so there is nothing new to type. When the line mentions someone
else, name the who explicitly right after the marker:
`Ask [[Frances Bagley]] for the CFO intro ⏳ 2026-09-20 [[Dan Roe]]` is Dan's.
Marking a task waiting from the app or an agent stamps today; unmarking
removes the date and the explicit who too. A repeating wait (`🔁`) starts its
next occurrence's clock on the day the last one was done. **Waiting** groups by who,
oldest first, with each wait's age; anything past a week is red. The weekly
review and the morning digest lead with those stale waits.

Tag a task `#someday` to park it: it leaves the Inbox and Today and waits in a
folded **Someday** section at the bottom of Upcoming.

The **Inbox** is processed from the keyboard. Select a task with `j`/`k`, then
`t` due today, `m` tomorrow, `w` next Monday, `d` pick a date, `f` defer, `p`
waiting, `s` someday, `n` make it a note, `x` done — or use the row's buttons.
"Make it a note" is for the checkbox that was really a thought: it becomes a
note (title proposed from its first words, editable), and a link to it
replaces the task line. The sidebar's Inbox link shows how many are left.

### Drawings

Run **Insert drawing** from the palette or the document's ⋯ menu to drop an [Excalidraw](https://excalidraw.com)
sketch into the note at the cursor (or onto the end, from read mode) and start
drawing full-screen. Saving writes two files under `attachments/`: the
`.excalidraw` scene and a `.excalidraw.svg` render. The note embeds the
render as an ordinary image, so share pages, print, PDF export, vim and every
other markdown viewer show the picture; the app also knows the SVG has a
source next to it, so hovering it offers **Edit drawing**. Excalidraw's fonts
are served from the binary — nothing is loaded from a CDN. The CJK face is
left out to save 12MB; CJK text in a drawing falls back to a system font.

### Tags

`#tags` in prose and `tags:` in frontmatter are the same thing. The `tags:`
list is editable as chips under the title: each links to its search and
removes with ×, and "+" offers the vault's existing tags or takes a new one.
`/tags` lists
every tag sized by use; tags in prose, in Browse rows and on the tags page all
link to the `tag:x` search. Purely numeric `#123` is not a tag — it is a work item.

### Work items

Set **Settings → Work items** to your tracker's URL with `{id}` where the number goes
(`https://dev.azure.com/org/project/_workitems/edit/{id}`) and `AB#2433` and `#2433`
become links in rendered notes and in task rows on Today and the task views, e.g.
`- [ ] #2433 Auto-update of environments`. Empty turns it off. The editor colours them
either way, and agents are told the convention. quire only links; it does not fetch
an item's status.

### Decisions

`/decisions` is the decision log, newest first: every bullet under a heading named
**Decisions** (plural, any level — the starter meeting template has one between Notes
and Action items), every bullet or line tagged `#decision` anywhere — `- #decision go
with Postgres` in today's note is the quickest way to log one — plus every document
with `decision` in its frontmatter `tags:` (the decision template). Each
row shows its date — the note's `date:`, a daily note's day, else when the file last
changed — the decision, where it was made, and the people, companies and projects it
is about (linked in the bullet, or in the note's `people:`/`project:`/`company:`).
Filter by text there or by the area switcher; search takes `is:decision` too.
Person, company and project pages list their decisions in the rail.

### Calendar

`/calendar` shows the month at a glance: which days have a daily note, what
documents you touched, meetings held, tasks completed — and, with a calendar
feed, a dot counting each day's events.

**Your real calendar** comes in read-only from its secret ICS link: add one or
more in **Settings → Calendar** (Fastmail: Settings → Calendars → Share →
secret link; `webcal://` works too). The link is a password to the whole
calendar, so quire keeps it in `.quire/calendar-feeds.json` (mode 0600, apart
from `settings.json`), never logs it, and shows it back only masked. Feeds are
fetched every ten minutes (a failing feed backs off to hourly and keeps its
last good copy; Settings shows the last fetch and any error) and **Refresh**
fetches now. Recurring events, exceptions, moved occurrences and time zones
are expanded properly, and every time is shown in your Settings time zone.

Today gets an **Agenda**: the day's events with time, location, join link and
attendees — all-day events on a line of their own. Attendees are matched to
person pages by `email:` (one address or a list), then by name.
**Create meeting note** makes the meeting from your meeting template, dated at
the event's start, with matched attendees in `people:` and everyone else on
the Attendees line; `event_uid:` in its frontmatter ties it to that
occurrence, so the button becomes **Open note** and pressing it twice never
makes two. **Prep** opens meeting prep for the event.

**Meeting prep** — also in the rail of every meeting note — is, for each
attendee with a page: the last meeting you had together, open tasks that
mention them, what you are waiting on them for (⏳), their company, and
recent notes about them.

### Search

One grammar everywhere (UI, API, MCP, CLI): full-text terms, `type:meeting`,
`tag:x`, task search with `is:task`, `due:today`, `due:overdue`, `due:week`,
`due:2026-09-15`, and the decision log with `is:decision` (which takes `after:` /
`before:` against the decision's date).

**Semantic search** is opt-in: set `QUIRE_OPENAI_API_KEY` and a **Semantic**
toggle appears on the search page (and `?mode=semantic` on the API, plus
`semantic_search` / `related_documents` tools for agents). Notes are chunked
by heading, embedded with `text-embedding-3-small` (512 dimensions, a few
cents per thousand notes), kept up to date as you edit, and ranked by cosine
similarity; each document's rail also lists the notes nearest to it in
meaning under "Similar" (as distinct from "Linked from", which is real
backlinks) — only ones that stand clearly above the note's similarity to
the vault at large, and never for a note with no body yet (hover an entry
for its score). Re-embedding happens per heading section, only for
sections whose text changed, and only after a note has been quiet for 30
seconds, so a writing session costs one pass, not one per autosave. Be clear about what this means: **note text is sent to that
embeddings endpoint.** Nothing is sent with the key unset. Any
OpenAI-compatible server works via `QUIRE_OPENAI_BASE_URL` (Ollama, LiteLLM),
which keeps the text on your own machine. Embeddings live in `index.db` and
are rebuilt after a `quire reindex`.

## CLI

The same binary talks to a running quire (`QUIRE_URL`, `QUIRE_TOKEN` env):

```sh
quire task add "Send Sarah the diagram" --due fri
quire search "type:meeting acme"
quire today
```

## Configuration

| Env var | Default | Meaning |
|---|---|---|
| `QUIRE_DATA_DIR` | `./data` | Data directory (vault + app state) |
| `QUIRE_ADDR` | `127.0.0.1:8321` | Listen address |
| `QUIRE_BASE_URL` | `http://localhost:8321` | External URL (WebAuthn RP ID binds to its hostname) |
| `QUIRE_AUTH_MODE` | `none` | `none` (loopback only, enforced) \| `token-only` \| `passkey` |
| `QUIRE_LOG_LEVEL` | `info` | `debug` \| `info` \| `warn` \| `error` |
| `QUIRE_GIT` | `true` | Git-backed vault (auto-init + debounced auto-commit) |
| `QUIRE_UPDATE_CHECK` | `true` | Ask GitHub once a day whether a newer release exists |
| `QUIRE_MEMORY_PROFILE_MB` | `500` | Past this much memory, save heap and goroutine profiles to `.quire/profiles` (newest 10; `0` = off). `SIGUSR1` saves one at any time. They hold function names and sizes, never note text |
| `QUIRE_TRUSTED_PROXIES` | _(none)_ | Proxy IPs/CIDRs (or `any`) whose `X-Forwarded-For` may be believed — **set this behind a tunnel**, or rate limiting sees one client |
| `QUIRE_SMTP_HOST/PORT/USER/PASS/FROM` | | SMTP relay (any provider's SMTP endpoint) |
| `QUIRE_OPENAI_API_KEY` | _(none)_ | Turns on semantic search — **sends note text to the embeddings endpoint** |
| `QUIRE_OPENAI_BASE_URL` | `https://api.openai.com/v1` | Any OpenAI-compatible embeddings API |
| `QUIRE_EMBEDDING_MODEL` | `text-embedding-3-small` | Embeddings model |
| `QUIRE_VISION_MODEL` | _(none)_ | Turns on screenshot descriptions — **sends pasted images to this endpoint**. Needs `QUIRE_OPENAI_API_KEY`; separate because many OpenAI-compatible servers do embeddings but not vision |
| `QUIRE_VISION_BACKFILL` | `true` | With vision on: after startup, describe images already in notes whose alt text is still a filename. Rewrites only that alt text and keeps modified times; one call per image, once — later starts find nothing to do |
| _(Settings → Calendar)_ | none | Secret ICS feed URLs for Today's agenda — stored 0600 in `.quire/calendar-feeds.json`, fetched every 10 minutes, included in `quire backup` |
| _(Settings → Time zone)_ | first browser's zone | Every date — today's note, due:today, ✅ stamps, the digest hour — is reckoned in it; set it in Settings, not the environment |
| _(see `quire doctor`)_ | | Reports dangling links, ambiguous names, stopped recurrences and unreferenced attachments |
| `QUIRE_EMBEDDING_COOLDOWN` | `30s` | How long a note sits unchanged before its changed sections are re-embedded |
| `QUIRE_DIGEST_TO` / `QUIRE_DIGEST_TIME` | | Daily digest recipient and local HH:MM |
| `QUIRE_URL` / `QUIRE_TOKEN` | | CLI verbs: which quire to talk to, and as whom |

## Agents (MCP)

quire tells every connecting agent how to behave: built-in working rules
(prefer appends over whole-file writes, how relationships and the task grammar
work, which composed tools to reach for) plus **your own guidance**, written in
Settings and stored as an ordinary vault document (`AGENTS.md`). Edit it in the
app or in vim; the next agent session gets it, no restart.

quire is agent-operable by design: a Streamable-HTTP MCP server at `/mcp` exposes the
same service layer as the UI. Thirty-nine tools (forty-one with an embeddings
key), each annotated read-only / additive / destructive so clients know what
deserves a confirmation. Anything the app can do, an agent can do:

| Scope | Tools |
|---|---|
| read | **Find** `search` (full-text + `type:` `tag:` `area:` `is:task` `is:done` `is:decision` `due:` `after:` `before:`), `semantic_search` and `related_documents` (with an embeddings key), `list_documents`, `list_unwritten`, `list_decisions`, `list_tags`, `list_areas`, `list_templates` · **Read** `get_document`, `get_daily`, `get_weekly`, `list_daily`, `read_attachment` (see a pasted screenshot) · **Compose** `today`, `week_review`, `calendar`, `person_context`, `list_tasks` · **Calendar** `calendar_events` (your feeds' events, attendees matched), `meeting_prep` (per-attendee context for a meeting note or an event) |
| write | **Documents** `create_document`, `append_to_document`, `remove_lines` (drops exactly the lines named), `update_document` (hash-guarded), `rename_document` (rewrites links) · **Metadata** `set_frontmatter`, `link_entity`, `unlink_entity`, `add_alias` · **Journal** `capture_note` (prose into today's note), `ensure_daily`, `ensure_weekly` · **Triage** `task_to_note` (a task that is really a note becomes one) · **Calendar** `create_meeting_from_event` (idempotent per occurrence) |
| tasks | `create_task` (any document, any marker: due, defer, priority, waiting — with `waiting_on` a name — repeat), `complete_task`, `edit_task` (reschedule, delegate to someone, repeat, rename), `restore_recurrence`, `cancel_task` (won't do: the line becomes `- [-] … ❌ date` and leaves every view), `delete_task` (removes the task's line) |

The tool list is the agent's documentation, so each description says when to
reach for it rather than restating its name — and a test pins the whole
surface, refusing a tool that arrives without a description, an annotation or
a scope.

There is deliberately no tool that deletes a document: the most an agent can
take out is a task's line (`delete_task`) or the lines it names exactly
(`remove_lines`). **Every mutating tool call and every REST
write by a token or connected app is recorded** — Settings → Agent activity shows
who did what, where, and whether it succeeded. Your own edits in the browser are
not logged; the question the log answers is "what did the agents do?".

Two credential paths, per the house pattern:

- **Named bearer tokens** (Claude Code, scripts):

  ```sh
  claude mcp add quire --transport http http://localhost:8321/mcp   # dev, no auth
  claude mcp add quire --transport http https://<host>/mcp --header "Authorization: Bearer sk_…"
  ```

  **Scopes decide which tools the agent sees.** A `read` token gets `search`,
  `get_document`, `list_tasks`, `today` and `person_context`; `tasks` adds
  `create_task`/`complete_task`; `write` adds the document-writing tools. The
  toolset is built per request, so `tools/list` is honest and an agent is never
  offered a tool it cannot use.

- **OAuth 2.1 + dynamic client registration** (claude.ai connectors, Claude Desktop):
  paste `https://<host>/mcp` into Settings → Connectors and quire handles the rest —
  RFC 8414 metadata, DCR, PKCE-only code flow, rotating refresh tokens. Consent is
  approved in the browser with your passkey session, so **this path needs
  `QUIRE_AUTH_MODE=passkey`** — in `token-only` mode there is no browser login and
  the consent page cannot be approved by anyone.

**No token or connected app can manage access, whatever its scope.** Minting,
listing or revoking tokens, disconnecting apps, share links, passkeys, the agent
activity log, and settings writes (timezone, areas, agent guidance, email,
work-item links, calendar feeds) answer only to you signed in with a passkey (or
the loopback `none` mode); an agent gets a 403 saying so, and the attempt is logged. In `token-only` mode, manage tokens with
`quire token` on the host.

## Tasks

| Task | Does |
|---|---|
| `mise run setup` | Zero → runnable: Go deps, frontend deps, dev vault |
| `mise run test:e2e` | Browser end-to-end tests (Playwright) against a real built binary |
| `mise run dev` | Dev instance with HMR (no auth, localhost) — copy `mise.local.toml.sample` to `mise.local.toml` to point it at real data and your tailnet |
| `mise run test` | Go (`-race`) + frontend tests |
| `mise run lint` | vet + format-check + typecheck (never mutates) |
| `mise run fmt` | Format everything |
| `mise run check` | lint + test — the done gate |
| `mise run build` | Frontend build → embedded → `bin/quire` |
| `mise run dev:reset` | Wipe local dev state |

`quire backup [file]` writes a tar.gz of the vault + auth.db (snapshotted safely) +
config, settings and calendar feeds, readable only by you (0600: it holds credentials);
restore by extracting into an empty data dir and running `quire reindex`.

### Measuring performance

`internal/perfvault` generates a deterministic synthetic vault (4,680 documents
and 20k tasks at scale 1; scale 2 is DESIGN's 10k-document budget) and a report
that times every main endpoint, each page's requests fired together, and a write,
idle and while a writer re-indexes in the background:

```sh
QUIRE_PERF=1 go test ./internal/perfvault -run TestPerfReport -v              # scale 1
QUIRE_PERF=1 QUIRE_PERF_SCALE=2 go test ./internal/perfvault -run TestPerfReport -v
QUIRE_PERF=1 QUIRE_PERF_ONLY='/api/v1/documents/{person}' QUIRE_PERF_N=100 \
  go test ./internal/perfvault -run TestPerfReport -cpuprofile cpu.out       # one endpoint, profiled
```

The vault and its index are cached under `$TMPDIR/quire-perf-x<scale>`
(`QUIRE_PERF_DIR` overrides); delete it to time a cold full scan. Without
`QUIRE_PERF` the test skips, so `mise run test` never pays for it.

### Email

Settings shows what is configured and has **Send test email**: it sends
today's digest, or a sample day when there is nothing to report, so a bad
relay is found there rather than by a morning that goes quiet.

Mail goes out over SMTP — every provider (Mailgun, SES, Postmark, Resend) exposes an
SMTP endpoint, so switching providers is four env vars. With `QUIRE_DIGEST_TO` and
`QUIRE_DIGEST_TIME=06:30` set, the server emails a morning digest (meetings,
birthdays, overdue, due today, waits gone stale, waiting); quiet days send nothing. `quire digest`
sends one on demand (cron-able).

## License

MIT © 2026 Jeff Clement

Bundles [Excalidraw](https://github.com/excalidraw/excalidraw) (MIT) for
drawings.
