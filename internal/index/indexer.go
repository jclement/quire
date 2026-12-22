// The indexer: parse one file → replace its rows, plus the full-scan and
// removal paths. All writes to index.db funnel through these functions on
// whatever goroutine calls them; the watcher serializes its calls, and the
// single-connection pool serializes the rest.
package index

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"sort"
	"strings"

	"github.com/jclement/quire/internal/markdown"
	"github.com/jclement/quire/internal/vault"
)

// Event describes an index change, published to the UI over SSE.
type Event struct {
	Path   string `json:"path"`
	Action string `json:"action"` // "upsert" | "delete"
}

// Index owns index.db and knows how to (re)build it from a Vault.
type Index struct {
	// DB is the one connection everything that writes goes through: the
	// indexer, area propagation, embeddings, and any read that must sit
	// inside a write transaction.
	DB *sql.DB
	// Read, when set, is a pool of read-only connections (OpenReader) that
	// the query methods use, so requests read in parallel — with each
	// other, and with a write in progress (WAL) — instead of queueing on
	// DB. Nil means read through DB.
	Read  *sql.DB
	Vault *vault.Vault
	// Notify, when set, receives an Event after each applied change.
	Notify func(Event)
	// batching suppresses per-file area propagation during FullScan, which
	// runs it once at the end instead.
	batching bool
}

// reader is the pool the query methods read through.
func (ix *Index) reader() *sql.DB {
	if ix.Read != nil {
		return ix.Read
	}
	return ix.DB
}

func (ix *Index) notify(ev Event) {
	if ix.Notify != nil {
		ix.Notify(ev)
	}
}

// IndexFile parses the file at rel and replaces all of its index rows.
// Returns false when the file was already indexed at the same content hash
// (the mechanism that makes the watcher ignore quire's own writes).
func (ix *Index) IndexFile(rel string) (bool, error) {
	f, err := ix.Vault.Read(rel)
	if err != nil {
		return false, err
	}

	var existing string
	err = ix.DB.QueryRow("SELECT sha256 FROM documents WHERE path = ?", rel).Scan(&existing)
	if err == nil && existing == f.SHA256 {
		return false, nil
	}
	if err != nil && err != sql.ErrNoRows {
		return false, fmt.Errorf("checking %s: %w", rel, err)
	}

	doc := markdown.Scan(rel, f.Raw)
	fm := vault.ParseFrontmatter(f.Raw)
	docType := effectiveType(rel, fm)
	title := effectiveTitle(rel, doc.Title, fm)
	area := areaOf(docType, fm)

	fmJSON, err := json.Marshal(orEmptyMap(fm))
	if err != nil {
		// Frontmatter values that don't marshal (shouldn't happen with YAML
		// input) must not block indexing the document itself.
		fmJSON = []byte("{}")
	}

	tx, err := ix.DB.Begin()
	if err != nil {
		return false, fmt.Errorf("indexing %s: %w", rel, err)
	}
	defer tx.Rollback()

	names := docNames(rel, title, fm)
	inputs := areaInputs(docType, area, string(fmJSON), names)

	// Inside the transaction, so a concurrent index of the same path cannot
	// slip between the check and the inserts.
	prev, known, err := previousAreaRow(tx, rel)
	if err != nil {
		return false, err
	}
	if known {
		if err := deleteDocRows(tx, rel); err != nil {
			return false, err
		}
	}

	// When nothing area propagation reads has changed — the usual case: a
	// task ticked, a line appended — every effective area is what it was,
	// this document's included, so carry its row's over and skip the
	// whole-vault recompute (tens of milliseconds at a few thousand
	// documents, holding the connection every reader is waiting for).
	effective, from := area, ""
	propagate := !known || prev.inputs != inputs
	if !propagate {
		effective, from = prev.area, prev.from
	}

	_, err = tx.Exec(`INSERT INTO documents (path, type, title, mtime, size, sha256, frontmatter_json, area, area_explicit, area_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rel, string(docType), title, f.ModTime.Unix(), len(f.Raw), f.SHA256, string(fmJSON), effective, area, from)
	if err != nil {
		return false, fmt.Errorf("inserting document %s: %w", rel, err)
	}

	if err := insertDocNames(tx, rel, names); err != nil {
		return false, err
	}
	for _, l := range doc.Links {
		target := linkTarget(l.Raw)
		if target == "" {
			continue // a same-page heading link points at no document
		}
		if _, err := tx.Exec(`INSERT INTO links (src_path, target_norm, target_raw, display, line) VALUES (?, ?, ?, ?, ?)`,
			rel, target, l.Raw, l.Display, l.Line); err != nil {
			return false, fmt.Errorf("inserting link in %s: %w", rel, err)
		}
	}
	// Body #tags plus frontmatter `tags:` — the schemas in DESIGN.md put tags
	// in frontmatter, so indexing only the body would silently drop them.
	tags := map[string]struct{}{}
	for _, tag := range doc.Tags {
		tags[tag] = struct{}{}
	}
	for _, tag := range stringList(fm["tags"]) {
		if trimmed := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(tag), "#")); trimmed != "" {
			tags[trimmed] = struct{}{}
		}
	}
	allTags := make([]string, 0, len(tags))
	for tag := range tags {
		allTags = append(allTags, tag)
		if _, err := tx.Exec(`INSERT INTO tags (path, tag) VALUES (?, ?)`, rel, tag); err != nil {
			return false, fmt.Errorf("inserting tag in %s: %w", rel, err)
		}
	}
	if err := insertTasks(tx, rel, fm, doc.Tasks); err != nil {
		return false, err
	}
	if err := insertDecisions(tx, decisionSource{
		path: rel, title: title, docType: docType, fm: fm,
		links: doc.Links, raw: f.Raw, modified: f.ModTime,
	}); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO fts (path, title, body, tags) VALUES (?, ?, ?, ?)`,
		rel, title, doc.Body, strings.Join(allTags, " ")); err != nil {
		return false, fmt.Errorf("inserting fts row for %s: %w", rel, err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("committing index of %s: %w", rel, err)
	}
	if !ix.batching && propagate {
		if err := ix.PropagateAreas(); err != nil {
			return false, err
		}
	}
	ix.notify(Event{Path: rel, Action: "upsert"})
	return true, nil
}

// Remove drops all index rows for rel (the file is gone from disk).
func (ix *Index) Remove(rel string) error {
	tx, err := ix.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteDocRows(tx, rel); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM documents WHERE path = ?", rel); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if !ix.batching {
		if err := ix.PropagateAreas(); err != nil {
			return err
		}
	}
	ix.notify(Event{Path: rel, Action: "delete"})
	return nil
}

// Count returns how many documents are indexed.
func (ix *Index) Count() (int, error) {
	var n int
	err := ix.reader().QueryRow("SELECT COUNT(*) FROM documents").Scan(&n)
	return n, err
}

// FullScan walks the vault, indexing new/changed files and removing rows for
// files that no longer exist. Cheap when nothing changed: it compares
// (mtime, size) before re-reading content.
func (ix *Index) FullScan() error {
	ix.batching = true
	defer func() { ix.batching = false }()
	if err := ix.fullScan(); err != nil {
		return err
	}
	return ix.PropagateAreas()
}

func (ix *Index) fullScan() error {
	known := map[string][2]int64{} // path → (mtime, size)
	rows, err := ix.DB.Query("SELECT path, mtime, size FROM documents")
	if err != nil {
		return fmt.Errorf("full scan: %w", err)
	}
	for rows.Next() {
		var p string
		var mtime, size int64
		if err := rows.Scan(&p, &mtime, &size); err != nil {
			return err
		}
		known[p] = [2]int64{mtime, size}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	seen := map[string]bool{}
	err = ix.Vault.WalkMarkdown(func(rel string, info fs.FileInfo) error {
		seen[rel] = true
		if k, ok := known[rel]; ok && k[0] == info.ModTime().Unix() && k[1] == info.Size() {
			return nil
		}
		if _, err := ix.IndexFile(rel); err != nil {
			// One broken file must not abort the scan.
			slog.Warn("indexing failed", "path", rel, "err", err)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walking vault: %w", err)
	}

	for p := range known {
		if !seen[p] {
			if err := ix.Remove(p); err != nil {
				slog.Warn("removing stale index rows", "path", p, "err", err)
			}
		}
	}
	return nil
}

// ---- row helpers ----

// deleteDocRows clears every row derived from rel. IndexFile skips it for a
// path with no documents row: all of these are written in the same
// transaction as that row, so there is nothing to clear, and the fts delete
// is not cheap — path is UNINDEXED, so "DELETE FROM fts WHERE path = ?"
// reads the whole table. Run for every file of a fresh index, that was most
// of a full scan (28s of a 4,680-document rebuild).
func deleteDocRows(tx *sql.Tx, rel string) error {
	stmts := []string{
		"DELETE FROM docnames WHERE path = ?",
		"DELETE FROM links WHERE src_path = ?",
		"DELETE FROM tags WHERE path = ?",
		"DELETE FROM task_links WHERE task_id IN (SELECT id FROM tasks WHERE doc_path = ?)",
		"DELETE FROM tasks WHERE doc_path = ?",
		"DELETE FROM decision_links WHERE decision_id IN (SELECT id FROM decisions WHERE doc_path = ?)",
		"DELETE FROM decisions WHERE doc_path = ?",
		"DELETE FROM fts WHERE path = ?",
		"DELETE FROM documents WHERE path = ?",
	}
	for _, s := range stmts {
		if _, err := tx.Exec(s, rel); err != nil {
			return fmt.Errorf("clearing rows for %s: %w", rel, err)
		}
	}
	return nil
}

// insertDocNames records every name this document answers to for wikilink
// resolution: path, path-sans-extension, filename stem, lowered title, slug
// of title, and any frontmatter aliases.
func insertDocNames(tx *sql.Tx, rel string, names []string) error {
	for _, n := range names {
		if _, err := tx.Exec("INSERT INTO docnames (path, name) VALUES (?, ?)", rel, n); err != nil {
			return fmt.Errorf("inserting docname for %s: %w", rel, err)
		}
	}
	return nil
}

// docNames is every name the document answers to, sorted.
func docNames(rel, title string, fm map[string]any) []string {
	stem := strings.TrimSuffix(path.Base(rel), ".md")
	names := map[string]struct{}{
		normalizeName(rel): {},
		normalizeName(strings.TrimSuffix(rel, ".md")): {},
		normalizeName(stem):                           {},
		normalizeName(title):                          {},
		vault.Slugify(title):                          {},
	}
	for _, a := range stringList(fm["aliases"]) {
		names[normalizeName(a)] = struct{}{}
	}
	delete(names, "")
	out := make([]string, 0, len(names))
	for n := range names {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// areaInputs is everything of one document that PropagateAreas reads: its
// type, explicit area, the names it answers to (what other documents'
// links resolve to), and its inherit keys' values. Two equal fingerprints
// mean the same propagation. fmJSON rather than the parsed YAML, so the
// stored row and a fresh parse compare alike.
func areaInputs(docType vault.DocType, explicit, fmJSON string, names []string) string {
	var fm map[string]any
	_ = json.Unmarshal([]byte(fmJSON), &fm)
	parts := []string{string(docType), explicit, strings.Join(names, "\x00")}
	for _, key := range inheritKeys[docType] {
		parts = append(parts, strings.Join(stringList(fm[key]), "\x00"))
	}
	return strings.Join(parts, "\x01")
}

type areaRow struct{ inputs, area, from string }

// previousAreaRow is rel's current area inputs and effective area; known is
// false when the index has no row for it.
func previousAreaRow(tx *sql.Tx, rel string) (row areaRow, known bool, err error) {
	var typ, explicit, fmJSON string
	err = tx.QueryRow("SELECT type, area_explicit, frontmatter_json, area, area_from FROM documents WHERE path = ?", rel).
		Scan(&typ, &explicit, &fmJSON, &row.area, &row.from)
	if err == sql.ErrNoRows {
		return areaRow{}, false, nil
	}
	if err != nil {
		return areaRow{}, false, fmt.Errorf("checking %s: %w", rel, err)
	}
	var names []string
	rows, err := tx.Query("SELECT name FROM docnames WHERE path = ? ORDER BY name", rel)
	if err != nil {
		return areaRow{}, false, fmt.Errorf("checking %s: %w", rel, err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return areaRow{}, false, err
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		return areaRow{}, false, err
	}
	row.inputs = areaInputs(vault.DocType(typ), explicit, fmJSON, names)
	return row, true, nil
}

// entityKeys are the frontmatter keys whose links a task inherits from the
// document it sits in.
var entityKeys = []string{"people", "company", "project", "owner"}

// docEntities is every entity the document is about, as link targets. A
// meeting's action items are about the people in that room whether or not
// the line repeats their names — which it never does, because the templates
// put the names in frontmatter and the items under a heading.
func docEntities(fm map[string]any) []string {
	var out []string
	seen := map[string]bool{}
	for _, key := range entityKeys {
		for _, raw := range stringList(fm[key]) {
			target := linkTarget(stripWikilink(raw))
			if target == "" || seen[target] {
				continue
			}
			seen[target] = true
			out = append(out, target)
		}
	}
	return out
}

func insertTasks(tx *sql.Tx, rel string, fm map[string]any, tasks []markdown.Task) error {
	// The document's own project association is the fallback for tasks that
	// don't name one: a `project:` frontmatter link, or the document itself
	// when it *is* a project.
	docProject := normalizeName(stripWikilink(stringValue(fm["project"])))
	if vault.InferType(rel) == vault.TypeProject {
		docProject = normalizeName(strings.TrimSuffix(rel, ".md"))
	}
	inherited := docEntities(fm)

	seen := map[string]int{}
	for _, t := range tasks {
		id := t.ID
		// Identical text twice in one file: suffix with the occurrence
		// ordinal (accepted edge; see DESIGN.md).
		if n := seen[t.ID]; n > 0 {
			id = fmt.Sprintf("%s-%d", t.ID, n)
		}
		seen[t.ID]++

		tagsJSON, _ := json.Marshal(orEmptyList(t.Tags))
		_, err := tx.Exec(`INSERT INTO tasks
			(id, doc_path, line, text, raw_text, done, due, defer_date, completed_on, priority, waiting, waiting_since, waiting_on_raw, recur, project_norm, tags_json)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, rel, t.Line, t.Text, t.RawText, t.Done, t.Due, t.Defer, t.CompletedOn,
			t.Priority, t.Waiting, t.WaitingSince, t.WaitingOn, t.Recur, docProject, string(tagsJSON))
		if err != nil {
			return fmt.Errorf("inserting task in %s: %w", rel, err)
		}
		linked := map[string]bool{}
		for _, l := range t.Links {
			target := linkTarget(l.Raw)
			if target == "" || linked[target] {
				continue
			}
			if _, err := tx.Exec("INSERT INTO task_links (task_id, target_norm, target_raw, ord) VALUES (?, ?, ?, ?)",
				id, target, strings.TrimSpace(stripHeading(l.Raw)), len(linked)); err != nil {
				return fmt.Errorf("inserting task link in %s: %w", rel, err)
			}
			linked[target] = true
		}
		// Then whatever the document itself is about, minus what the line
		// already names — so "what am I still owed about Acme" sees the
		// action items from every meeting with Acme in its frontmatter.
		for _, target := range inherited {
			if linked[target] {
				continue
			}
			linked[target] = true
			if _, err := tx.Exec("INSERT INTO task_links (task_id, target_norm) VALUES (?, ?)", id, target); err != nil {
				return fmt.Errorf("inserting inherited task link in %s: %w", rel, err)
			}
		}
	}
	return nil
}

// ---- small conversions ----

// normalizeName is the one canonicalization used on both sides of the
// docnames join.
func normalizeName(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// linkTarget reduces a wikilink target to the page it names. Obsidian's
// "[[Page#Heading]]" and "[[Page^block]]" both point at Page, and without
// this they resolved to nothing: `quire doctor` reported them dangling and
// the target grew no backlink, which quietly breaks the relationship model
// on any imported vault that uses heading links.
//
// Deliberately not folded into normalizeName, which also names documents: a
// page titled "C# Notes" must keep its "#".
func linkTarget(raw string) string {
	s := strings.TrimSpace(raw)
	if i := strings.IndexAny(s, "#^"); i >= 0 {
		s = s[:i]
	}
	// "[[#Heading]]" is a jump within the current page and names no other
	// document; the empty result is skipped by the caller.
	return normalizeName(s)
}

// stripHeading drops a "#Heading" or "^block" suffix from a link target
// while keeping its written case — the name to show, where linkTarget is the
// name to join on.
func stripHeading(raw string) string {
	if i := strings.IndexAny(raw, "#^"); i >= 0 {
		return raw[:i]
	}
	return raw
}

// stripWikilink unwraps "[[Target|Alias]]" → "Target"; plain strings pass
// through.
func stripWikilink(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[[")
	s = strings.TrimSuffix(s, "]]")
	if target, _, found := strings.Cut(s, "|"); found {
		return target
	}
	return s
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

// stringList coerces a frontmatter value (string or []any) to []string.
func stringList(v any) []string {
	switch vv := v.(type) {
	case string:
		return []string{vv}
	case []any:
		var out []string
		for _, item := range vv {
			if s, ok := item.(string); ok {
				out = append(out, stripWikilink(s))
			}
		}
		return out
	}
	return nil
}

func orEmptyMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func orEmptyList(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// areaOf reads the document's area from frontmatter, normalized. Daily notes
// are the capture spine for every area and never carry one.
func areaOf(docType vault.DocType, fm map[string]any) string {
	if docType == vault.TypeDaily {
		return ""
	}
	return NormalizeArea(stringValue(fm["area"]))
}

// NormalizeArea is the one spelling an area has: trimmed and lowercased, so
// "Work" and "work" are the same area and a switcher can match either.
func NormalizeArea(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

func effectiveType(rel string, fm map[string]any) vault.DocType {
	if t := stringValue(fm["type"]); t != "" {
		switch vault.DocType(t) {
		case vault.TypeNote, vault.TypePerson, vault.TypeCompany, vault.TypeProject, vault.TypeMeeting, vault.TypeDaily:
			return vault.DocType(t)
		}
	}
	return vault.InferType(rel)
}

func effectiveTitle(rel, scannedTitle string, fm map[string]any) string {
	if t := stringValue(fm["title"]); t != "" {
		return t
	}
	// A template's H1 is usually "# {{title}}" — a placeholder, not a name.
	// Listing it as "{{title}}" helps nobody; the filename is the name.
	if scannedTitle != "" && !strings.Contains(scannedTitle, "{{") {
		return scannedTitle
	}
	// Filename fallback: "sarah-chen" → "Sarah Chen" is too presumptuous;
	// just use the stem verbatim.
	return strings.TrimSuffix(path.Base(rel), ".md")
}
