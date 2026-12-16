// Package index maintains index.db — the rebuildable SQLite index over the
// vault. Nothing in here is ever a source of truth: schema changes just bump
// schemaVersion, which nukes and rebuilds the whole database on next start
// (that's why index.db needs no migration files, unlike auth.db).
package index

import (
	"database/sql"
	"fmt"
	"regexp"
	"runtime"

	"github.com/jclement/quire/internal/vault"
	_ "modernc.org/sqlite"
)

// schemaVersion is stored in PRAGMA user_version. Bump on any schema change.
const schemaVersion = 6 // v6: decisions / decision_links

const schema = `
CREATE TABLE documents (
	path             TEXT PRIMARY KEY,
	type             TEXT NOT NULL,
	title            TEXT NOT NULL,
	mtime            INTEGER NOT NULL,
	size             INTEGER NOT NULL,
	sha256           TEXT NOT NULL,
	frontmatter_json TEXT NOT NULL DEFAULT '{}',
	-- area is the effective area the document files under: its own
	-- frontmatter area: value (lowercased) when set, otherwise the one it
	-- inherits through its entity links (see areas.go); '' when neither,
	-- and always '' for daily notes, which belong to every area.
	area             TEXT NOT NULL DEFAULT '',
	-- area_explicit is the frontmatter value alone; area_from is the path
	-- of the document the effective area was inherited from ('' when the
	-- area is explicit or absent).
	area_explicit    TEXT NOT NULL DEFAULT '',
	area_from        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX documents_area ON documents(area);

-- One row per name a document answers to: lowered title, filename stem,
-- slug, aliases, and the path itself. Wikilink resolution is a join through
-- this table at query time, so links resolve correctly the moment their
-- target appears — no stale resolved-path columns.
CREATE TABLE docnames (
	path TEXT NOT NULL,
	name TEXT NOT NULL
);
CREATE INDEX docnames_name ON docnames(name);
CREATE INDEX docnames_path ON docnames(path);

CREATE TABLE links (
	src_path    TEXT NOT NULL,
	target_norm TEXT NOT NULL, -- lowered raw target, joins docnames.name
	target_raw  TEXT NOT NULL,
	display     TEXT NOT NULL DEFAULT '',
	line        INTEGER NOT NULL
);
CREATE INDEX links_src ON links(src_path);
CREATE INDEX links_target ON links(target_norm);

CREATE TABLE tags (
	path TEXT NOT NULL,
	tag  TEXT NOT NULL
);
CREATE INDEX tags_tag ON tags(tag);
CREATE INDEX tags_path ON tags(path);

CREATE TABLE tasks (
	id           TEXT PRIMARY KEY,
	doc_path     TEXT NOT NULL,
	line         INTEGER NOT NULL,
	text         TEXT NOT NULL,
	raw_text     TEXT NOT NULL,
	done         INTEGER NOT NULL,
	due          TEXT NOT NULL DEFAULT '',
	defer_date   TEXT NOT NULL DEFAULT '',
	completed_on TEXT NOT NULL DEFAULT '',
	priority     INTEGER NOT NULL DEFAULT 0,
	waiting      INTEGER NOT NULL DEFAULT 0,
	-- waiting_since is the date after ⏳, '' for a bare marker.
	-- waiting_on_raw is the explicit who written right after it
	-- ("⏳ 2026-09-20 [[Dan Roe]]"), as written. Either way the who is
	-- resolved at read time (through docnames, or task_links for the
	-- heuristic), so a person page written after the task still claims it.
	waiting_since  TEXT NOT NULL DEFAULT '',
	waiting_on_raw TEXT NOT NULL DEFAULT '',
	recur        TEXT NOT NULL DEFAULT '',
	project_norm TEXT NOT NULL DEFAULT '', -- joins docnames for the project
	tags_json    TEXT NOT NULL DEFAULT '[]'
);
CREATE INDEX tasks_doc ON tasks(doc_path);
CREATE INDEX tasks_done_due ON tasks(done, due);
CREATE INDEX tasks_done_completed ON tasks(done, completed_on DESC, doc_path, line);

-- Wikilinks inside task text ("Chase [[Dan Roe]]"), used to roll tasks up
-- onto person/project pages via the docnames join. ord is the link's
-- position in the line (0 first); links inherited from the document's
-- frontmatter carry -1, because "who am I waiting on" means a name written
-- on the line, not everyone in the meeting.
CREATE TABLE task_links (
	task_id     TEXT NOT NULL,
	target_norm TEXT NOT NULL,
	target_raw  TEXT NOT NULL DEFAULT '',
	ord         INTEGER NOT NULL DEFAULT -1
);
CREATE INDEX task_links_target ON task_links(target_norm);
CREATE INDEX task_links_task ON task_links(task_id);

CREATE VIRTUAL TABLE fts USING fts5(
	path UNINDEXED, title, body, tags,
	tokenize = 'porter unicode61'
);
` + decisionsSchema

// decisionsSchema is separate so the v5 → v6 upgrade can create exactly
// these tables in place.
const decisionsSchema = `
-- Decisions: bullets under a "Decisions" heading in any document (kind
-- 'inline', the meeting-note case) and documents tagged decision (kind
-- 'record', line 0, text = title). date is the source's own date — its
-- frontmatter date:, a daily note's day, else the file's mtime day.
CREATE TABLE decisions (
	id       INTEGER PRIMARY KEY,
	doc_path TEXT NOT NULL,
	kind     TEXT NOT NULL,
	line     INTEGER NOT NULL,
	text     TEXT NOT NULL,
	date     TEXT NOT NULL
);
CREATE INDEX decisions_doc ON decisions(doc_path);
CREATE INDEX decisions_date ON decisions(date);

-- What a decision is about: wikilinks in the bullet plus the source
-- document's entity frontmatter, joined through docnames like task_links.
CREATE TABLE decision_links (
	decision_id INTEGER NOT NULL,
	target_norm TEXT NOT NULL
);
CREATE INDEX decision_links_decision ON decision_links(decision_id);
CREATE INDEX decision_links_target ON decision_links(target_norm);
`

// Open opens (or creates) index.db at path, recreating the schema from
// scratch whenever the stored version doesn't match. Returns needsReindex
// when the caller must run a full vault scan to repopulate.
func Open(path string) (db *sql.DB, needsReindex bool, err error) {
	// A single writing connection avoids SQLITE_BUSY between writers: the
	// indexer goroutine, request handlers' writes and the embedder share it.
	// Reads go through OpenReader's pool instead.
	db, err = sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=mmap_size(268435456)")
	if err != nil {
		return nil, false, fmt.Errorf("opening index db: %w", err)
	}
	db.SetMaxOpenConns(1)

	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return nil, false, fmt.Errorf("reading schema version: %w", err)
	}
	if version == schemaVersion {
		return db, false, ensureIndexes(db)
	}
	// v3 → v4 → v5 → v6 are additive; everything else in the file
	// (embeddings above all, which cost money to rebuild) stays. Each step
	// is one transaction, so a failure leaves the file exactly as it was —
	// and is reported, never answered with a rebuild that would discard the
	// embeddings the migration exists to keep.
	if version == 3 {
		if err := migrateV3ToV4(db); err != nil {
			return nil, false, err
		}
		version = 4
	}
	if version == 4 {
		if err := migrateV4ToV5(db); err != nil {
			return nil, false, err
		}
		version = 5
	}
	if version == 5 {
		if err := migrateV5ToV6(db); err != nil {
			return nil, false, err
		}
		return db, false, ensureIndexes(db)
	}

	// Wrong or zero version: drop everything and rebuild. index.db is
	// disposable by design (DESIGN.md decision 2).
	if err := recreate(db); err != nil {
		return nil, false, err
	}
	return db, true, nil
}

// OpenIndex opens index.db at path (Open) together with its read pool
// (OpenReader) as one Index over v.
func OpenIndex(path string, v *vault.Vault) (ix *Index, needsReindex bool, err error) {
	db, needsReindex, err := Open(path)
	if err != nil {
		return nil, false, err
	}
	read, err := OpenReader(path, ReaderConns())
	if err != nil {
		db.Close()
		return nil, false, err
	}
	return &Index{DB: db, Read: read, Vault: v}, needsReindex, nil
}

// Close closes the read pool and the writer.
func (ix *Index) Close() error {
	if ix.Read != nil {
		ix.Read.Close()
	}
	return ix.DB.Close()
}

// OpenReader opens a pool of read-only connections to the index.db that
// Open created. WAL lets them all read while the one writer commits; each
// statement reads the last committed state as it starts, so a read issued
// after a write returns sees that write. query_only makes any write through
// the pool an error rather than a second writer racing the first.
//
// mmap_size (here and on the writer): in WAL mode each commit resets every
// other connection's page cache, and re-reading pages through pread is slow
// under modernc; through a mapping it is a memory read (~15% off the
// heaviest pages).
func OpenReader(path string, conns int) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=mmap_size(268435456)")
	if err != nil {
		return nil, fmt.Errorf("opening index db for reading: %w", err)
	}
	db.SetMaxOpenConns(conns)
	// Keep them all: a closed connection takes its page cache with it.
	db.SetMaxIdleConns(conns)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("opening index db for reading: %w", err)
	}
	return db, nil
}

// ReaderConns is the read pool's size: enough for a page's requests at once
// on a small machine, bounded so a big one does not hold dozens of caches.
func ReaderConns() int { return min(max(runtime.GOMAXPROCS(0), 4), 8) }

// lateIndexes are indexes added after the tables they cover. An index holds
// no information of its own, so adding one needs neither a schema version
// bump nor a reindex: an existing index.db just gains it on the next open.
var lateIndexes = []string{
	// Every task read resolves its project through its own links, and every
	// reindex deletes a file's links by task: both are a full scan of
	// task_links without this.
	"CREATE INDEX IF NOT EXISTS task_links_task ON task_links(task_id)",
	// Done tasks in the logbook's own order (newest first, then by file and
	// line), so it reads its 200 rows straight off the index and stops, and
	// the week review and calendar read one range of days, instead of each
	// sorting every completed task.
	"CREATE INDEX IF NOT EXISTS tasks_done_completed ON tasks(done, completed_on DESC, doc_path, line)",
}

func ensureIndexes(db *sql.DB) error {
	for _, stmt := range lateIndexes {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("adding index: %w", err)
		}
	}
	return nil
}

func migrateV3ToV4(db *sql.DB) error {
	return migrate(db, 4,
		"ALTER TABLE documents ADD COLUMN area_explicit TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE documents ADD COLUMN area_from TEXT NOT NULL DEFAULT ''",
		"UPDATE documents SET area_explicit = area",
	)
}

// migrate runs stmts and sets user_version to version in one transaction.
// SQLite's ALTER TABLE and user_version are both transactional, so a
// failure part-way rolls every statement back.
func migrate(db *sql.DB, version int, stmts ...string) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("migrating index to v%d: %w", version, err)
	}
	defer tx.Rollback()
	for _, stmt := range append(stmts, fmt.Sprintf("PRAGMA user_version = %d", version)) {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("migrating index to v%d (delete index.db to rebuild it from the vault; embeddings will be recomputed): %w", version, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("migrating index to v%d: %w", version, err)
	}
	return nil
}

// migrateV4ToV5 adds the waiting columns, then marks every document stale
// so the startup FullScan re-reads them: the new columns can only be filled
// by parsing the files again, and a (mtime, size) that cannot match is the
// scan's own signal for "read this one".
func migrateV4ToV5(db *sql.DB) error {
	return migrate(db, 5,
		"ALTER TABLE tasks ADD COLUMN waiting_since TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE tasks ADD COLUMN waiting_on_raw TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE task_links ADD COLUMN target_raw TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE task_links ADD COLUMN ord INTEGER NOT NULL DEFAULT -1",
		"UPDATE documents SET size = -1, sha256 = ''",
	)
}

// migrateV5ToV6 adds the decision tables, which only reading every file
// again can fill — so, like v5, every document is marked stale for the
// startup scan, while the embeddings (keyed on content) are left alone.
func migrateV5ToV6(db *sql.DB) error {
	return migrate(db, 6, decisionsSchema, "UPDATE documents SET size = -1, sha256 = ''")
}

func recreate(db *sql.DB) error {
	rows, err := db.Query(`SELECT name, type FROM sqlite_master WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return fmt.Errorf("listing tables: %w", err)
	}
	var drops []string
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return err
		}
		drops = append(drops, fmt.Sprintf("DROP %s IF EXISTS %q", typ, name))
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, stmt := range drops {
		if _, err := db.Exec(stmt); err != nil {
			return fmt.Errorf("dropping old schema: %w", err)
		}
	}
	if _, err := db.Exec(schema); err != nil {
		return fmt.Errorf("creating schema: %w", err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", schemaVersion)); err != nil {
		return fmt.Errorf("setting schema version: %w", err)
	}
	return nil
}

// derivedTableRe finds every table the schema creates, so Clear's list is
// read from the same text that creates them and cannot fall behind it.
var derivedTableRe = regexp.MustCompile(`(?m)^CREATE (?:VIRTUAL )?TABLE (\w+)`)

// derivedTables lists the tables in schema: everything in index.db that a
// full scan of the vault rebuilds. The embeddings table is deliberately not
// among them — it is created by internal/semantic, keyed on content, and
// survives a rebuild so a reindex does not pay to re-embed the vault.
func derivedTables() []string {
	var tables []string
	for _, match := range derivedTableRe.FindAllStringSubmatch(schema, -1) {
		tables = append(tables, match[1])
	}
	return tables
}

// Clear empties every table a full scan fills, in one transaction, so a
// following FullScan rebuilds the index from markdown alone. `quire
// reindex` once listed the tables by hand and missed the decision tables
// added later, so every reindex doubled the decision log; reading the list
// from the schema makes a new table impossible to forget.
func (ix *Index) Clear() error {
	tx, err := ix.DB.Begin()
	if err != nil {
		return fmt.Errorf("clearing index: %w", err)
	}
	defer tx.Rollback()
	for _, table := range derivedTables() {
		if _, err := tx.Exec("DELETE FROM " + table); err != nil {
			return fmt.Errorf("clearing index table %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("clearing index: %w", err)
	}
	return nil
}
