// Read-side queries over index.db: document lists, backlinks, task views,
// search, and the Today rollup inputs. The service layer shapes these rows
// into API responses; no HTTP or JSON-envelope concerns live here.
package index

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// DocRow is a document's indexed metadata.
type DocRow struct {
	Path        string
	Type        string
	Title       string
	Mtime       time.Time
	SHA256      string
	Tags        []string
	Frontmatter json.RawMessage
	// Area is the effective area; AreaFrom is the path it was inherited
	// from, "" when explicit or absent.
	Area     string
	AreaFrom string
}

// AreaUnclassified is the filter value meaning "documents with no area".
// Daily notes are excluded from it: they belong to every area, not none.
const AreaUnclassified = "none"

// areaClause restricts documents alias `d` to one or more areas — a
// comma-separated list ("work,personal", "none,work") matches any of them.
// "" is no filter.
func areaClause(area string) (string, []any) {
	areas := SplitAreas(area)
	if len(areas) == 0 {
		return "", nil
	}
	var parts []string
	var args []any
	var named []string
	for _, a := range areas {
		if a == AreaUnclassified {
			parts = append(parts, "(d.area = '' AND d.type != 'daily')")
			continue
		}
		named = append(named, a)
	}
	if len(named) > 0 {
		marks := strings.TrimSuffix(strings.Repeat("?,", len(named)), ",")
		// Daily notes ride along with every named area: they carry no area
		// of their own because they belong to all of them, and they are the
		// capture spine — narrowing to "personal" used to hide every task
		// quick capture had just filed, which is how a system loses trust.
		parts = append(parts, "(d.area IN ("+marks+") OR d.type = 'daily')")
		for _, a := range named {
			args = append(args, a)
		}
	}
	return " AND (" + strings.Join(parts, " OR ") + ")", args
}

// SplitAreas parses a filter value into normalised, de-duplicated areas.
// A daily-note-friendly "" or a lone "all" means no filter.
func SplitAreas(area string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(area, ",") {
		a := NormalizeArea(part)
		if a == "" || a == "all" || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}

// AreaCount is one area with how many documents are filed under it.
type AreaCount struct {
	Area  string
	Count int
}

// Areas returns every area in use with its document count, most-used first.
func (ix *Index) Areas() ([]AreaCount, error) {
	rows, err := ix.reader().Query(`SELECT area, COUNT(*) FROM documents WHERE area != '' GROUP BY area ORDER BY 2 DESC, area`)
	if err != nil {
		return nil, fmt.Errorf("listing areas: %w", err)
	}
	defer rows.Close()
	var out []AreaCount
	for rows.Next() {
		var a AreaCount
		if err := rows.Scan(&a.Area, &a.Count); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// TaskRow is a task with its rollup joins resolved.
type TaskRow struct {
	ID          string
	DocPath     string
	DocTitle    string
	DocType     string
	Line        int
	Text        string
	Done        bool
	Due         string
	Defer       string
	CompletedOn string
	Priority    int
	Waiting     bool
	// WaitingSince is the date after ⏳ ("" when bare or not waiting).
	WaitingSince string
	// WaitingOnRaw is the explicit who written after ⏳, "" when none.
	WaitingOnRaw string
	// WaitingOn is who a waiting task is owed by: the explicit who after
	// ⏳ when there is one, else the first link on the line that names a
	// person or company, else the first link at all.
	// Empty when the task is not waiting or links nothing.
	WaitingOn   WaitingOn
	Recur       string
	RawText     string
	ProjectPath string
	Tags        []string
}

// WaitingOn is the resolved "who" of a waiting task.
type WaitingOn struct {
	// Name is the target as written on the line, or the document's title
	// when it resolves.
	Name string
	// Path and Type are the resolved document; both "" when the link is
	// dangling.
	Path string
	Type string
}

// SearchHit is one FTS result.
type SearchHit struct {
	Path    string
	Type    string
	Title   string
	Snippet string
}

const docSelect = `
	SELECT d.path, d.type, d.title, d.mtime, d.sha256, d.frontmatter_json,
	       COALESCE((SELECT group_concat(t.tag) FROM tags t WHERE t.path = d.path), ''),
	       d.area, d.area_from
	FROM documents d`

func scanDocRow(rows interface{ Scan(...any) error }) (DocRow, error) {
	var d DocRow
	var mtime int64
	var fm, tags string
	if err := rows.Scan(&d.Path, &d.Type, &d.Title, &mtime, &d.SHA256, &fm, &tags, &d.Area, &d.AreaFrom); err != nil {
		return DocRow{}, err
	}
	d.Mtime = time.Unix(mtime, 0)
	d.Frontmatter = json.RawMessage(fm)
	if tags != "" {
		d.Tags = strings.Split(tags, ",")
	} else {
		d.Tags = []string{}
	}
	return d, nil
}

// ListDocuments returns documents, optionally filtered by type and a
// case-insensitive title substring, newest first.
func (ix *Index) ListDocuments(docType, titleQuery, area string, limit int) ([]DocRow, error) {
	where := "WHERE 1=1"
	args := []any{}
	if docType == "" {
		where += " AND d.type != 'template'" // templates are asked for by type, never browsed into
	}
	if clause, a := areaClause(area); clause != "" {
		where += clause
		args = append(args, a...)
	}
	if docType != "" {
		where += " AND d.type = ?"
		args = append(args, docType)
	}
	if titleQuery != "" {
		where += " AND d.title LIKE ? COLLATE NOCASE"
		args = append(args, "%"+titleQuery+"%")
	}
	if limit <= 0 || limit > 500 {
		limit = 500
	}
	args = append(args, limit)

	rows, err := ix.reader().Query(docSelect+" "+where+" ORDER BY d.mtime DESC LIMIT ?", args...)
	if err != nil {
		return nil, fmt.Errorf("listing documents: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// GetDocMeta returns one document's indexed row, or sql.ErrNoRows.
func (ix *Index) GetDocMeta(path string) (DocRow, error) {
	row := ix.reader().QueryRow(docSelect+" WHERE d.path = ?", path)
	return scanDocRow(row)
}

// Backlinks lists documents that link to the document at path, by any of the
// names it answers to.
func (ix *Index) Backlinks(path string) ([]DocRow, error) {
	rows, err := ix.reader().Query(docSelect+`
		WHERE d.path IN (
			SELECT DISTINCT l.src_path FROM links l
			JOIN docnames n ON n.name = l.target_norm
			WHERE n.path = ? AND l.src_path != ?
		) ORDER BY d.mtime DESC`, path, path)
	if err != nil {
		return nil, fmt.Errorf("backlinks of %s: %w", path, err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// ResolveLink maps a raw wikilink target to a document path ("" when
// dangling). Ties break lexicographically for determinism.
func (ix *Index) ResolveLink(raw string) string {
	var path string
	err := ix.reader().QueryRow("SELECT MIN(path) FROM docnames WHERE name = ?", normalizeName(raw)).Scan(&path)
	if err != nil {
		return ""
	}
	return path
}

// MeetingsOn returns meeting documents whose frontmatter date falls on day
// (YYYY-MM-DD), ordered by that date (so times sort naturally).
func (ix *Index) MeetingsOn(day, area string) ([]DocRow, error) {
	areaWhere, areaArgs := areaClause(area)
	rows, err := ix.reader().Query(docSelect+`
		WHERE d.type = 'meeting'
		  AND json_extract(d.frontmatter_json, '$.date') LIKE ?`+areaWhere+`
		ORDER BY json_extract(d.frontmatter_json, '$.date')`, append([]any{day + "%"}, areaArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("meetings on %s: %w", day, err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// PeopleWithBirthdays returns person documents that declare a birthday in
// frontmatter (any of YYYY-MM-DD or MM-DD; the service does the date math).
func (ix *Index) PeopleWithBirthdays() ([]DocRow, error) {
	rows, err := ix.reader().Query(docSelect + `
		WHERE d.type = 'person'
		  AND json_extract(d.frontmatter_json, '$.birthday') IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("people with birthdays: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// DocsModifiedBetween returns documents whose mtime falls in [from, to),
// oldest first — the input to the calendar month view.
func (ix *Index) DocsModifiedBetween(from, to time.Time) ([]DocRow, error) {
	rows, err := ix.reader().Query(docSelect+" WHERE d.mtime >= ? AND d.mtime < ? ORDER BY d.mtime",
		from.Unix(), to.Unix())
	if err != nil {
		return nil, fmt.Errorf("documents modified between: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// MeetingsBetween returns meetings whose frontmatter date falls on a day in
// [fromDay, toDay] (inclusive, YYYY-MM-DD strings).
func (ix *Index) MeetingsBetween(fromDay, toDay string) ([]DocRow, error) {
	rows, err := ix.reader().Query(docSelect+`
		WHERE d.type = 'meeting'
		  AND substr(COALESCE(json_extract(d.frontmatter_json, '$.date'), ''), 1, 10) BETWEEN ? AND ?
		ORDER BY json_extract(d.frontmatter_json, '$.date')`, fromDay, toDay)
	if err != nil {
		return nil, fmt.Errorf("meetings between: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// TasksCompletedBetween counts completed tasks per day (YYYY-MM-DD → count)
// across the given inclusive day range.
func (ix *Index) TasksCompletedBetween(fromDay, toDay string) (map[string]int, error) {
	rows, err := ix.reader().Query(`SELECT completed_on, COUNT(*) FROM tasks
		WHERE done = 1 AND completed_on BETWEEN ? AND ? GROUP BY completed_on`, fromDay, toDay)
	if err != nil {
		return nil, fmt.Errorf("tasks completed between: %w", err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var day string
		var n int
		if err := rows.Scan(&day, &n); err != nil {
			return nil, err
		}
		counts[day] = n
	}
	return counts, rows.Err()
}

// ---- tasks ----

// taskSelect is every task read. The project column is filled afterwards by
// collectTasks (resolveProjects), in one query per result rather than a
// correlated subquery per row: the logbook's ORDER BY ... LIMIT 200 used to
// resolve all 17k completed tasks' projects to keep 200 of them.
const taskSelect = `
	SELECT t.id, t.doc_path, COALESCE(d.title, t.doc_path), COALESCE(d.type, ''), t.line, t.text, t.done,
	       t.due, t.defer_date, t.completed_on, t.priority, t.waiting, t.waiting_since, t.waiting_on_raw, t.recur, t.raw_text, t.tags_json, t.project_norm
	FROM tasks t LEFT JOIN documents d ON d.path = t.doc_path`

// TaskView is a named task list. Semantics per DESIGN.md "Tasks".
type TaskView string

const (
	ViewInbox    TaskView = "inbox"    // open, undated, unfiled — needs processing
	ViewToday    TaskView = "today"    // open, overdue / due today / deferred-to-now
	ViewUpcoming TaskView = "upcoming" // open, dated in the future
	ViewWaiting  TaskView = "waiting"  // open, delegated, oldest wait first
	ViewSomeday  TaskView = "someday"  // open, #someday, not dated or deferred ahead
	ViewLogbook  TaskView = "logbook"  // completed, newest first
)

// SomedayTag parks a task: it leaves the inbox and today and waits in the
// Someday list. A tag rather than a marker, so it stays plain markdown any
// editor can write.
const SomedayTag = "someday"

// notSomeday is the SQL predicate for "task t is not parked".
const notSomeday = ` AND NOT EXISTS (SELECT 1 FROM json_each(t.tags_json) WHERE json_each.value = '` + SomedayTag + `')`

// Tasks returns the tasks for a view; today is the local YYYY-MM-DD used for
// all date comparisons (passed in for testability).
func (ix *Index) Tasks(view TaskView, today, area string) ([]TaskRow, error) {
	var where, order string
	args := []any{}
	areaWhere, areaArgs := areaClause(area)
	switch view {
	case ViewInbox:
		where = "t.done = 0 AND t.due = '' AND t.defer_date = '' AND t.waiting = 0 AND t.project_norm = ''" + notSomeday
		order = "t.doc_path, t.line"
	case ViewToday:
		// A parked task that comes due still shows — a deadline outranks
		// the tag — but its defer date alone does not bring it back.
		where = `t.done = 0 AND t.waiting = 0 AND (
			(t.due != '' AND t.due <= ?) OR
			(t.defer_date != '' AND t.defer_date <= ? AND (t.due = '' OR t.due <= ?)` + notSomeday + `))`
		args = append(args, today, today, today)
		order = "t.due != '', t.due, t.priority = 0, t.priority"
	case ViewUpcoming:
		where = "t.done = 0 AND ((t.due > ?) OR (t.due = '' AND t.defer_date > ?))"
		args = append(args, today, today)
		order = "CASE WHEN t.due != '' THEN t.due ELSE t.defer_date END"
	case ViewWaiting:
		where = "t.done = 0 AND t.waiting = 1"
		// Oldest wait first; a bare ⏳ has no age and trails.
		order = "t.waiting_since = '', t.waiting_since, t.doc_path, t.line"
	case ViewSomeday:
		where = "t.done = 0 AND t.waiting = 0 AND t.due = '' AND (t.defer_date = '' OR t.defer_date <= ?)" +
			strings.Replace(notSomeday, "NOT EXISTS", "EXISTS", 1)
		args = append(args, today)
		order = "t.doc_path, t.line"
	case ViewLogbook:
		where = "t.done = 1"
		order = "t.completed_on DESC, t.doc_path, t.line LIMIT 200"
	default:
		return nil, fmt.Errorf("unknown task view %q", view)
	}
	tasks, err := ix.queryTasks(taskSelect+" WHERE "+where+areaWhere+" ORDER BY "+order, append(args, areaArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("task view %s: %w", view, err)
	}
	return tasks, nil
}

// DeferredAvailable is the today view without its dated rows: open, not
// waiting, no due date, deferred to today or earlier, not parked. Today
// shows the dated ones from OpenTasksDue already, and asking the today
// view for all of them again only to drop them doubled its biggest query.
func (ix *Index) DeferredAvailable(today, area string) ([]TaskRow, error) {
	areaWhere, areaArgs := areaClause(area)
	tasks, err := ix.queryTasks(taskSelect+" WHERE t.done = 0 AND t.waiting = 0 AND t.due = '' AND t.defer_date != '' AND t.defer_date <= ?"+
		notSomeday+areaWhere+" ORDER BY t.priority = 0, t.priority", append([]any{today}, areaArgs...)...)
	if err != nil {
		return nil, fmt.Errorf("deferred tasks: %w", err)
	}
	return tasks, nil
}

// TasksByID fetches the rows for ids in one read, keyed by id; ids the
// index does not have are simply absent.
func (ix *Index) TasksByID(ids []string) (map[string]TaskRow, error) {
	out := make(map[string]TaskRow, len(ids))
	for start := 0; start < len(ids); start += resolveChunk {
		chunk := ids[start:min(start+resolveChunk, len(ids))]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		tasks, err := ix.queryTasks(taskSelect+" WHERE t.id IN ("+marks+")", args...)
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			out[t.ID] = t
		}
	}
	return out, nil
}

// TaskByID fetches a single task row.
func (ix *Index) TaskByID(id string) (TaskRow, error) {
	tasks, err := ix.queryTasks(taskSelect+" WHERE t.id = ?", id)
	if err != nil {
		return TaskRow{}, err
	}
	if len(tasks) == 0 {
		return TaskRow{}, sql.ErrNoRows
	}
	return tasks[0], nil
}

// TasksMentioning returns open tasks whose text links the document at path
// (by any name it answers to) — the person/project page rollup.
// TasksMentioning returns open tasks *elsewhere* that name this document —
// its own are already on the page, and listing them twice is noise.
func (ix *Index) TasksMentioning(path string) ([]TaskRow, error) {
	tasks, err := ix.queryTasks(taskSelect+`
		WHERE t.done = 0 AND t.doc_path != ? AND t.id IN (
			SELECT tl.task_id FROM task_links tl
			JOIN docnames n ON n.name = tl.target_norm
			WHERE n.path = ?
		) ORDER BY t.due = '', t.due`, path, path)
	if err != nil {
		return nil, fmt.Errorf("tasks mentioning %s: %w", path, err)
	}
	return tasks, nil
}

// WaitingOnDoc returns open waiting tasks owed by the document at path —
// "what am I waiting on Frances for". Candidates are the tasks that link it
// or sit on it; the who-rule then keeps only those it actually names, so a
// task waiting on [[Dan]] that merely mentions Frances stays Dan's.
func (ix *Index) WaitingOnDoc(path string) ([]TaskRow, error) {
	all, err := ix.queryTasks(taskSelect+`
		WHERE t.done = 0 AND t.waiting = 1 AND (t.doc_path = ? OR t.id IN (
			SELECT tl.task_id FROM task_links tl
			JOIN docnames n ON n.name = tl.target_norm
			WHERE n.path = ? AND tl.ord >= 0
		)) ORDER BY t.waiting_since = '', t.waiting_since, t.doc_path, t.line`, path, path)
	if err != nil {
		return nil, fmt.Errorf("tasks waiting on %s: %w", path, err)
	}
	var out []TaskRow
	for _, t := range all {
		if t.WaitingOn.Path == path {
			out = append(out, t)
		}
	}
	return out, nil
}

// TasksCompletedIn returns tasks completed in [from, to] (inclusive,
// YYYY-MM-DD), newest first — "what did I actually finish this week".
func (ix *Index) TasksCompletedIn(from, to, area string) ([]TaskRow, error) {
	areaWhere, areaArgs := areaClause(area)
	args := append([]any{from, to}, areaArgs...)
	tasks, err := ix.queryTasks(taskSelect+
		" WHERE t.done = 1 AND t.completed_on != '' AND t.completed_on >= ? AND t.completed_on <= ?"+
		areaWhere+" ORDER BY t.completed_on DESC, t.doc_path, t.line", args...)
	if err != nil {
		return nil, fmt.Errorf("tasks completed in %s..%s: %w", from, to, err)
	}
	return tasks, nil
}

// OpenTasksDue returns open tasks with due <= day (the Today screen's
// overdue + due-today sections split by the caller).
func (ix *Index) OpenTasksDue(day, area string) ([]TaskRow, error) {
	areaWhere, areaArgs := areaClause(area)
	return ix.queryTasks(taskSelect+" WHERE t.done = 0 AND t.due != '' AND t.due <= ?"+areaWhere+" ORDER BY t.due, t.priority = 0, t.priority", append([]any{day}, areaArgs...)...)
}

// OpenTasksDueBetween returns open tasks due in [from, to], soonest first.
func (ix *Index) OpenTasksDueBetween(from, to, area string) ([]TaskRow, error) {
	areaWhere, areaArgs := areaClause(area)
	return ix.queryTasks(taskSelect+" WHERE t.done = 0 AND t.due != '' AND t.due >= ? AND t.due <= ?"+areaWhere+" ORDER BY t.due, t.priority = 0, t.priority", append([]any{from, to}, areaArgs...)...)
}

// TaskAt returns the task on one line of one document. Needed where a task
// cannot be found by id: two occurrences of a repeating task share their
// text, so they share a content hash and only the ordinal suffix separates
// them — the line is the only unambiguous handle.
func (ix *Index) TaskAt(docPath string, line int) (TaskRow, error) {
	tasks, err := ix.queryTasks(taskSelect+" WHERE t.doc_path = ? AND t.line = ?", docPath, line)
	if err != nil {
		return TaskRow{}, err
	}
	if len(tasks) == 0 {
		return TaskRow{}, fmt.Errorf("no task at %s:%d", docPath, line)
	}
	return tasks[0], nil
}

// RecurrenceProblem is a repeating task that has quietly stopped repeating.
type RecurrenceProblem struct {
	Task TaskRow
	// Reason is "stopped" (completed with no next occurrence) or "unparsed"
	// (a 🔁 marker the grammar does not understand, so it never repeated).
	Reason string
}

// RecurrenceProblems finds repeating tasks that are no longer repeating.
// The next occurrence is only ever spawned by quire's own toggle, and the
// vault is deliberately editable everywhere else — so a renewal ticked off
// in vim, or written with a spec the grammar does not know, disappears with
// nothing said. This is the query that says it.
func (ix *Index) RecurrenceProblems() ([]RecurrenceProblem, error) {
	// Stopped: completed, repeating, and no open task with the same text
	// remains in the same document to carry it forward.
	rows, err := ix.queryTasks(taskSelect + `
		WHERE t.done = 1 AND t.recur != '' AND NOT EXISTS (
			SELECT 1 FROM tasks o
			WHERE o.done = 0 AND o.doc_path = t.doc_path AND o.text = t.text
		)
		ORDER BY t.completed_on DESC`)
	if err != nil {
		return nil, fmt.Errorf("stopped recurrences: %w", err)
	}
	var out []RecurrenceProblem
	seen := map[string]bool{}
	for _, r := range rows {
		key := r.DocPath + "\x00" + r.Text
		if seen[key] {
			continue // one report per task, not one per past occurrence
		}
		seen[key] = true
		out = append(out, RecurrenceProblem{Task: r, Reason: "stopped"})
	}

	// Unparsed: the line carries 🔁 but the grammar matched nothing, so it
	// has never repeated and never will.
	badRows, err := ix.queryTasks(taskSelect + `
		WHERE t.recur = '' AND t.raw_text LIKE '%🔁%'
		ORDER BY t.doc_path`)
	if err != nil {
		return nil, fmt.Errorf("unparsed recurrences: %w", err)
	}
	for _, r := range badRows {
		out = append(out, RecurrenceProblem{Task: r, Reason: "unparsed"})
	}
	return out, nil
}

// DuplicateName is one name that answers to more than one document, which
// makes every link to it resolve to whichever path sorts first.
type DuplicateName struct {
	Name  string
	Paths []string
}

// DuplicateNames finds names shared by several documents. ResolveLink picks
// the lowest path deterministically and silently, so the others cannot be
// linked by that name at all.
func (ix *Index) DuplicateNames() ([]DuplicateName, error) {
	rows, err := ix.reader().Query(`
		SELECT name, group_concat(path, char(10)) FROM (
			SELECT DISTINCT name, path FROM docnames ORDER BY path
		) GROUP BY name HAVING COUNT(*) > 1 ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("duplicate names: %w", err)
	}
	defer rows.Close()
	var out []DuplicateName
	for rows.Next() {
		var name, paths string
		if err := rows.Scan(&name, &paths); err != nil {
			return nil, err
		}
		out = append(out, DuplicateName{Name: name, Paths: strings.Split(paths, "\n")})
	}
	return out, rows.Err()
}

// ProjectsWithoutNextAction returns project documents that no open task
// belongs to, whatever their status. GTD's most useful single question, and
// the one a vault of markdown cannot answer by looking. Which statuses count
// as stalled is the caller's: the status vocabulary and its aliases live in
// the service (projects.go), and a hand-copied list here once named the
// wrong words and reported finished projects as stalled.
//
// A task belongs to a project by sitting in it, by naming it as its
// project, or by linking to it. Those three are gathered once into the set
// of projects with something open; asked per project instead, as a
// correlated NOT EXISTS, the OR between them scanned every open task for
// every project (3.5 s on a 150-project vault).
func (ix *Index) ProjectsWithoutNextAction(area string) ([]DocRow, error) {
	areaWhere, areaArgs := areaClause(area)
	rows, err := ix.reader().Query(docSelect+`
		WHERE d.type = 'project'
		  AND d.path NOT IN (
		    SELECT t.doc_path FROM tasks t WHERE t.done = 0
		    UNION
		    SELECT n.path FROM tasks t JOIN docnames n ON n.name = t.project_norm
		    WHERE t.done = 0 AND t.project_norm != ''
		    UNION
		    SELECT n.path FROM tasks t
		    JOIN task_links tl ON tl.task_id = t.id
		    JOIN docnames n ON n.name = tl.target_norm
		    WHERE t.done = 0
		  )`+areaWhere+`
		ORDER BY d.mtime DESC`, areaArgs...)
	if err != nil {
		return nil, fmt.Errorf("projects without a next action: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}

// Unwritten is a name referred to by wikilinks that names no document —
// "people I keep mentioning but have never written up".
type Unwritten struct {
	// Name is the link text as it was most often written.
	Name string
	// Refs is how many links point at it.
	Refs int
	// Sources are the documents doing the referring, newest first.
	Sources []DocRow
}

// UnwrittenLinks lists dangling link targets, most-referenced first. This is
// the same set `quire doctor` reports, as a working list rather than a
// one-shot printout.
func (ix *Index) UnwrittenLinks(limit int) ([]Unwritten, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := ix.reader().Query(`
		SELECT l.target_norm, COUNT(*) AS refs,
		       (SELECT l2.target_raw FROM links l2 WHERE l2.target_norm = l.target_norm LIMIT 1)
		FROM links l
		WHERE NOT EXISTS (SELECT 1 FROM docnames n WHERE n.name = l.target_norm)
		GROUP BY l.target_norm
		ORDER BY refs DESC, l.target_norm
		LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing unwritten links: %w", err)
	}
	defer rows.Close()
	var out []Unwritten
	for rows.Next() {
		var norm, raw string
		var refs int
		if err := rows.Scan(&norm, &refs, &raw); err != nil {
			return nil, err
		}
		name := strings.TrimSpace(raw)
		if name == "" {
			name = norm
		}
		out = append(out, Unwritten{Name: name, Refs: refs})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The referring documents, per name. One small query each: this list is
	// short by construction and only read when someone opens the page.
	for i := range out {
		srcRows, err := ix.reader().Query(docSelect+`
			JOIN links l ON l.src_path = d.path
			WHERE l.target_norm = ?
			GROUP BY d.path ORDER BY d.mtime DESC LIMIT 5`, normalizeName(out[i].Name))
		if err != nil {
			return nil, err
		}
		docs, err := collectDocs(srcRows)
		srcRows.Close()
		if err != nil {
			return nil, err
		}
		out[i].Sources = docs
	}
	return out, nil
}

// ---- search ----

// Search runs the shared query grammar: bare words go to FTS (last word as a
// prefix); `type:x` and `tag:x` filter; `is:task` switches to task search
// with optional `due:today|overdue|week|YYYY-MM-DD`; `is:decision` searches
// the decision log instead. today anchors the date
// filters. Returns snippeted hits.
func (ix *Index) Search(query string, limit int, today string) ([]SearchHit, error) {
	// Unset means the UI's page of 50; too many is clamped to the most the
	// index will return rather than quietly dropped back to the default.
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 100)
	var terms []string
	var docType, tag, due, area, after, before string
	isTask, isDone, isDecision := false, false, false
	for _, tok := range strings.Fields(query) {
		switch {
		case strings.HasPrefix(tok, "area:"):
			area = strings.TrimPrefix(tok, "area:")
		case tok == "is:task":
			isTask = true
		case tok == "is:done":
			isTask, isDone = true, true
		case tok == "is:decision":
			isDecision = true
		case strings.HasPrefix(tok, "after:"):
			after, _ = resolveSearchDate(strings.TrimPrefix(tok, "after:"), today)
		case strings.HasPrefix(tok, "before:"):
			before, _ = resolveSearchDate(strings.TrimPrefix(tok, "before:"), today)
		case strings.HasPrefix(tok, "due:"):
			isTask = true
			due = strings.TrimPrefix(tok, "due:")
		case strings.HasPrefix(tok, "type:"):
			docType = strings.TrimPrefix(tok, "type:")
		case strings.HasPrefix(tok, "tag:"):
			tag = strings.ToLower(strings.TrimPrefix(strings.TrimPrefix(tok, "tag:"), "#"))
		default:
			terms = append(terms, tok)
		}
	}
	if isDecision {
		return ix.searchDecisions(terms, area, after, before, limit)
	}
	if isTask {
		return ix.searchTasks(terms, tag, due, area, today, after, before, isDone, limit)
	}

	where := "WHERE 1=1"
	args := []any{}
	if clause, a := areaClause(area); clause != "" {
		where += clause
		args = append(args, a...)
	}
	join := ""
	if len(terms) > 0 {
		join = "JOIN fts ON fts.path = d.path"
		where += " AND fts MATCH ?"
		args = append(args, ftsQuery(terms))
	}
	if docType != "" {
		where += " AND d.type = ?"
		args = append(args, docType)
	} else {
		where += " AND d.type != 'template'"
	}
	if tag != "" {
		where += " AND d.path IN (SELECT path FROM tags WHERE tag = ?)"
		args = append(args, tag)
	}
	// Documents are dated by when the file last changed. The comparison is
	// made on the UTC calendar day, which can differ from the local one for
	// a few hours around midnight — immaterial for "notes from March", and
	// worth the simplicity of not threading a zone through every query.
	if after != "" {
		where += " AND strftime('%Y-%m-%d', d.mtime, 'unixepoch') >= ?"
		args = append(args, after)
	}
	if before != "" {
		where += " AND strftime('%Y-%m-%d', d.mtime, 'unixepoch') <= ?"
		args = append(args, before)
	}

	snippet := "''"
	order := "d.mtime DESC"
	if len(terms) > 0 {
		snippet = "snippet(fts, 2, '<mark>', '</mark>', '…', 16)"
		order = "fts.rank"
	}

	rows, err := ix.reader().Query(fmt.Sprintf(
		"SELECT d.path, d.type, d.title, %s FROM documents d %s %s ORDER BY %s LIMIT %d",
		snippet, join, where, order, limit), args...)
	if err != nil {
		return nil, fmt.Errorf("search %q: %w", query, err)
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.Path, &h.Type, &h.Title, &h.Snippet); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// searchTasks answers `is:task` queries against the task index: substring
// terms over the display text, tag/due filters. Hits carry the task text as
// the title and the source document as the snippet.
func (ix *Index) searchTasks(terms []string, tag, due, area, today, after, before string, done bool, limit int) ([]SearchHit, error) {
	where := "t.done = 0"
	if done {
		// Completed tasks are dated by their ✅ stamp, which the toggle
		// writes in the owner's own zone — so this window is exact.
		where = "t.done = 1"
	}
	args := []any{}
	if clause, a := areaClause(area); clause != "" {
		where += clause
		args = append(args, a...)
	}
	for _, term := range terms {
		where += " AND t.text LIKE ? COLLATE NOCASE"
		args = append(args, "%"+term+"%")
	}
	if tag != "" {
		where += ` AND EXISTS (SELECT 1 FROM json_each(t.tags_json) WHERE json_each.value = ?)`
		args = append(args, tag)
	}
	switch due {
	case "":
	case "today":
		where += " AND t.due != '' AND t.due <= ?"
		args = append(args, today)
	case "overdue":
		where += " AND t.due != '' AND t.due < ?"
		args = append(args, today)
	case "week":
		where += " AND t.due != '' AND t.due <= date(?, '+7 days')"
		args = append(args, today)
	default:
		where += " AND t.due = ?"
		args = append(args, due)
	}
	dateCol := "t.due"
	if done {
		dateCol = "t.completed_on"
	}
	if after != "" {
		where += " AND " + dateCol + " != '' AND " + dateCol + " >= ?"
		args = append(args, after)
	}
	if before != "" {
		where += " AND " + dateCol + " != '' AND " + dateCol + " <= ?"
		args = append(args, before)
	}
	order := "t.due = '', t.due"
	if done {
		order = "t.completed_on DESC"
	}

	rows, err := ix.reader().Query(fmt.Sprintf(`
		SELECT t.doc_path, t.text, COALESCE(d.title, t.doc_path)
		FROM tasks t LEFT JOIN documents d ON d.path = t.doc_path
		WHERE %s ORDER BY %s LIMIT %d`, where, order, limit), args...)
	if err != nil {
		return nil, fmt.Errorf("task search: %w", err)
	}
	defer rows.Close()
	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		h.Type = "task"
		if err := rows.Scan(&h.Path, &h.Title, &h.Snippet); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// resolveSearchDate turns an after:/before: value into a YYYY-MM-DD anchor.
// It takes an ISO date, "today"/"yesterday", a week/month/year window, or a
// relative "-7d"/"-3w"/"-6m" — the vocabulary someone actually types when
// asking "what did I do lately".
func resolveSearchDate(raw, today string) (string, bool) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	base, err := time.Parse("2006-01-02", today)
	if err != nil {
		base = time.Now()
	}
	shift := func(days int) (string, bool) {
		return base.AddDate(0, 0, days).Format("2006-01-02"), true
	}
	switch raw {
	case "":
		return "", false
	case "today":
		return base.Format("2006-01-02"), true
	case "yesterday":
		return shift(-1)
	case "week":
		return shift(-7)
	case "month":
		return base.AddDate(0, -1, 0).Format("2006-01-02"), true
	case "year":
		return base.AddDate(-1, 0, 0).Format("2006-01-02"), true
	}
	if _, err := time.Parse("2006-01-02", raw); err == nil {
		return raw, true
	}
	if m := relativeDateRe.FindStringSubmatch(raw); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return "", false
		}
		switch m[2] {
		case "d":
			return shift(-n)
		case "w":
			return shift(-7 * n)
		case "m":
			return base.AddDate(0, -n, 0).Format("2006-01-02"), true
		case "y":
			return base.AddDate(-n, 0, 0).Format("2006-01-02"), true
		}
	}
	return "", false
}

// relativeDateRe matches "-7d", "7d", "-3w", "-6m", "-1y".
var relativeDateRe = regexp.MustCompile(`^-?(\d+)([dwmy])$`)

// ftsQuery builds a safe FTS5 MATCH expression: each term double-quoted (so
// user punctuation can't inject FTS syntax), the final term as a prefix so
// search-as-you-type works.
func ftsQuery(terms []string) string {
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	quoted[len(quoted)-1] += "*"
	return strings.Join(quoted, " ")
}

// ---- collectors ----

func collectDocs(rows *sql.Rows) ([]DocRow, error) {
	var docs []DocRow
	for rows.Next() {
		d, err := scanDocRow(rows)
		if err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

// querier is what a task read runs its lookups through: the read
// transaction its rows came from.
type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// queryTasks runs a taskSelect query and resolves each task's project and
// who a waiting task is owed by, all inside one read transaction. The
// lookups are separate statements, and on separate pooled connections a
// reindex landing between them could pair a task's old text with links that
// are already gone — a task shown without its project. One transaction is
// one snapshot.
func (ix *Index) queryTasks(query string, args ...any) ([]TaskRow, error) {
	tx, err := ix.reader().Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return ix.collectTasks(tx, rows)
}

// collectTasks drains a taskSelect result and resolves its tasks through q,
// which must be the transaction the rows came from. It closes rows itself,
// since the lookups need the transaction's connection.
func (ix *Index) collectTasks(q querier, rows *sql.Rows) ([]TaskRow, error) {
	var tasks []TaskRow
	var projectNorm []string
	for rows.Next() {
		projectNorm = append(projectNorm, "")
		var t TaskRow
		var tagsJSON string
		if err := rows.Scan(&t.ID, &t.DocPath, &t.DocTitle, &t.DocType, &t.Line, &t.Text, &t.Done,
			&t.Due, &t.Defer, &t.CompletedOn, &t.Priority, &t.Waiting, &t.WaitingSince, &t.WaitingOnRaw, &t.Recur, &t.RawText, &tagsJSON, &projectNorm[len(tasks)]); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(tagsJSON), &t.Tags); err != nil {
			t.Tags = []string{}
		}
		tasks = append(tasks, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := resolveProjects(q, tasks, projectNorm); err != nil {
		return nil, err
	}
	if err := ix.resolveWaitingOn(q, tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

// resolveChunk bounds the ids bound into one IN list.
const resolveChunk = 500

// projectMapThreshold is where loading every project name (a fixed ~1 ms)
// starts to beat joining each task's links through docnames: a document's
// handful of tasks join, Today's thousand use the map.
var projectMapThreshold = 64

// resolveProjectsByJoin is resolveProjects for a few tasks: one query
// driven from their links (and inherited projects) through docnames_name.
func resolveProjectsByJoin(q querier, tasks []TaskRow, projectNorm []string) error {
	byID := map[string][]int{}
	var args []any
	var pairs []string
	for i, t := range tasks {
		if _, seen := byID[t.ID]; !seen {
			args = append(args, t.ID)
		}
		byID[t.ID] = append(byID[t.ID], i)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	for i, t := range tasks {
		if projectNorm[i] != "" && byID[t.ID][0] == i {
			pairs = append(pairs, "SELECT ?, ?")
			args = append(args, t.ID, projectNorm[i])
		}
	}
	names := "SELECT task_id AS id, target_norm AS name FROM task_links WHERE task_id IN (" + marks + ")"
	for _, p := range pairs {
		names += " UNION ALL " + p
	}
	rows, err := q.Query(`
		SELECT x.id, MIN(n.path) FROM (`+names+`) x
		JOIN docnames n ON n.name = x.name
		JOIN documents d ON d.path = n.path AND d.type = 'project'
		GROUP BY x.id`, args...)
	if err != nil {
		return fmt.Errorf("resolving task projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, p string
		if err := rows.Scan(&id, &p); err != nil {
			return err
		}
		for _, i := range byID[id] {
			tasks[i].ProjectPath = p
		}
	}
	return rows.Err()
}

// resolveProjects fills ProjectPath: the lowest-pathed project document that
// any of the task's links, or its inherited project, resolves to.
// projectNorm[i] is tasks[i]'s project_norm column. Projects are few, so
// their names are loaded once as a map and each task's links are looked up
// in it, rather than joining every link through docnames and documents.
func resolveProjects(q querier, tasks []TaskRow, projectNorm []string) error {
	if len(tasks) == 0 {
		return nil
	}
	if len(tasks) <= projectMapThreshold {
		return resolveProjectsByJoin(q, tasks, projectNorm)
	}
	projects := map[string]string{} // name → lowest project path answering to it
	// CROSS JOIN pins the order: start from the few project documents and
	// look up their names. Left to itself the planner walked all of
	// docnames by name and probed documents for each (12 ms vs 0.8 ms at
	// 4,680 documents, paid by every task read).
	rows, err := q.Query(`SELECT n.name, MIN(n.path) FROM documents d
		CROSS JOIN docnames n ON n.path = d.path WHERE d.type = 'project' GROUP BY n.name`)
	if err != nil {
		return fmt.Errorf("loading project names: %w", err)
	}
	for rows.Next() {
		var name, p string
		if err := rows.Scan(&name, &p); err != nil {
			rows.Close()
			return err
		}
		projects[name] = p
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(projects) == 0 {
		return nil
	}

	consider := func(i int, name string) {
		if p, ok := projects[name]; ok && (tasks[i].ProjectPath == "" || p < tasks[i].ProjectPath) {
			tasks[i].ProjectPath = p
		}
	}
	byID := map[string][]int{}
	var ids []any
	for i, t := range tasks {
		if _, seen := byID[t.ID]; !seen {
			ids = append(ids, t.ID)
		}
		byID[t.ID] = append(byID[t.ID], i)
		consider(i, projectNorm[i])
	}
	for start := 0; start < len(ids); start += resolveChunk {
		chunk := ids[start:min(start+resolveChunk, len(ids))]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		rows, err := q.Query("SELECT task_id, target_norm FROM task_links WHERE task_id IN ("+marks+")", chunk...)
		if err != nil {
			return fmt.Errorf("resolving task projects: %w", err)
		}
		for rows.Next() {
			var id, name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return err
			}
			for _, i := range byID[id] {
				consider(i, name)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// resolveWaitingOn fills WaitingOn for the waiting tasks among tasks, in
// one query. The rule — first person or company linked on the line, else
// the first link — is applied here rather than stored, because which link
// is a person depends on documents that may be written after the task.
func (ix *Index) resolveWaitingOn(q querier, tasks []TaskRow) error {
	byID := map[string][]int{}
	var ids []any
	for i, t := range tasks {
		if !t.Waiting {
			continue
		}
		if _, seen := byID[t.ID]; !seen {
			ids = append(ids, t.ID)
		}
		byID[t.ID] = append(byID[t.ID], i)
	}
	if len(ids) == 0 {
		return nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := q.Query(`
		SELECT tl.task_id, tl.target_raw, COALESCE(d.path, ''), COALESCE(d.type, ''), COALESCE(d.title, '')
		FROM task_links tl
		LEFT JOIN documents d ON d.path = (SELECT MIN(n.path) FROM docnames n WHERE n.name = tl.target_norm)
		WHERE tl.ord >= 0 AND tl.task_id IN (`+marks+`)
		ORDER BY tl.task_id, tl.ord`, ids...)
	if err != nil {
		return fmt.Errorf("resolving who waiting tasks are owed by: %w", err)
	}
	defer rows.Close()
	chosen := map[string]WaitingOn{}
	for rows.Next() {
		var id, raw, path, docType, title string
		if err := rows.Scan(&id, &raw, &path, &docType, &title); err != nil {
			return err
		}
		candidate := WaitingOn{Name: raw, Path: path, Type: docType}
		if title != "" {
			candidate.Name = title
		}
		current, have := chosen[id]
		// Rows arrive in line order: the first link wins until a person or
		// company turns up, and the first of those wins outright.
		if !have || (!isWho(current.Type) && isWho(candidate.Type)) {
			chosen[id] = candidate
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for id, who := range chosen {
		for _, i := range byID[id] {
			tasks[i].WaitingOn = who
		}
	}
	// An explicit who overrides the heuristic outright. One lookup each:
	// they are written on purpose, so there are few of them.
	for i, t := range tasks {
		if t.Waiting && t.WaitingOnRaw != "" {
			tasks[i].WaitingOn = resolveWho(q, t.WaitingOnRaw)
		}
	}
	// A line that names nobody, sitting on a person's or company's own
	// page, is owed by that page: "⏳ intro to their CFO" on Frances's
	// page needs no [[Frances]].
	for i, t := range tasks {
		if t.Waiting && t.WaitingOn.Name == "" && isWho(t.DocType) {
			tasks[i].WaitingOn = WaitingOn{Name: t.DocTitle, Path: t.DocPath, Type: t.DocType}
		}
	}
	return nil
}

// resolveWho names the document a raw link target reaches, or just the
// name as written when it reaches none.
func resolveWho(q querier, raw string) WaitingOn {
	who := WaitingOn{Name: strings.TrimSpace(stripHeading(raw))}
	// Through q, not the pool: a task read holds its transaction's
	// connection, and with no read pool that is the only one there is.
	var path string
	if err := q.QueryRow("SELECT MIN(path) FROM docnames WHERE name = ?", normalizeName(linkTarget(raw))).Scan(&path); err != nil || path == "" {
		return who
	}
	if row, err := scanDocRow(q.QueryRow(docSelect+" WHERE d.path = ?", path)); err == nil {
		who = WaitingOn{Name: row.Title, Path: row.Path, Type: row.Type}
	}
	return who
}

// isWho reports whether a document type can owe you something.
func isWho(docType string) bool { return docType == "person" || docType == "company" }

// TagCount is one tag with how many documents carry it.
type TagCount struct {
	Tag   string
	Count int
}

// Tags returns every tag in the vault with its document count, most-used
// first. Tags come from both body #tags and frontmatter tags:, already
// merged at index time.
func (ix *Index) Tags() ([]TagCount, error) {
	rows, err := ix.reader().Query(`SELECT tag, COUNT(DISTINCT path) AS n FROM tags GROUP BY tag ORDER BY n DESC, tag ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing tags: %w", err)
	}
	defer rows.Close()
	var out []TagCount
	for rows.Next() {
		var t TagCount
		if err := rows.Scan(&t.Tag, &t.Count); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DailyNotesBefore returns existing daily notes dated strictly before
// `date` (YYYY-MM-DD), newest first — the journal view's page of history,
// where `date` is the oldest day already on screen. Daily paths sort
// lexically as dates, which is what makes this one query.
func (ix *Index) DailyNotesBefore(date string, limit int) ([]DocRow, error) {
	return ix.dailyNotes("<", date, limit)
}

// DailyNotesThrough is DailyNotesBefore including `date` itself: "the most
// recent daily notes as of today", which must include today's own note.
func (ix *Index) DailyNotesThrough(date string, limit int) ([]DocRow, error) {
	return ix.dailyNotes("<=", date, limit)
}

// dailyNotes pages daily notes newest first against `date` with the given
// comparison ("<" or "<="; never caller input).
func (ix *Index) dailyNotes(comparison, date string, limit int) ([]DocRow, error) {
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	rows, err := ix.reader().Query(docSelect+` WHERE d.type = 'daily' AND d.path `+comparison+` ? ORDER BY d.path DESC LIMIT ?`,
		"daily/"+date+".md", limit)
	if err != nil {
		return nil, fmt.Errorf("listing daily notes: %w", err)
	}
	defer rows.Close()
	return collectDocs(rows)
}
