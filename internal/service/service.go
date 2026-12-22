// Package service is the one business-logic layer under every transport:
// REST handlers and MCP tools both call these methods and nothing else, so
// permissions and behavior cannot drift between them (DESIGN.md decision 5).
// The wire shapes those methods return live in apitypes.go, which
// generates the frontend's TypeScript types.
package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jclement/quire/internal/calendar"
	"github.com/jclement/quire/internal/index"
	"github.com/jclement/quire/internal/markdown"
	"github.com/jclement/quire/internal/semantic"
	"github.com/jclement/quire/internal/settings"
	"github.com/jclement/quire/internal/vault"
	"github.com/jclement/quire/internal/vision"
)

// ErrValidation marks a caller mistake — a missing field, a date that
// cannot be resolved — as distinct from a server fault, so the HTTP layer
// can answer 400 instead of 500. Without it, `{"due":"someday"}` looked to
// the client like an internal error.
var ErrValidation = errors.New("validation")

// Service wires the vault and index together.
type Service struct {
	Vault *vault.Vault
	Index *index.Index
	// Settings holds the owner's app-level configuration (areas and their
	// colours). Nil means defaults, which is what tests get.
	Settings *settings.Store
	// Semantic is the embedding pipeline; nil unless an API key is set.
	Semantic *semantic.Embedder
	// Vision describes pasted screenshots; nil unless a vision model is
	// named. Separate from Semantic because the same endpoint often serves
	// embeddings without serving vision.
	Vision *vision.Client
	// Feeds serves the owner's calendar from subscribed ICS feeds; nil
	// means no calendar (tests, and the CLI verbs).
	Feeds *calendar.Fetcher
	// Renamed, when set, is told that a document has moved, once it is at its
	// new path, and returns how to take that back should the move fail. Share
	// links use it to follow their document.
	Renamed func(oldPath, newPath string) (undo func())
	// Now allows tests to pin the clock.
	Now func() time.Time
	// edits serialises re-derivable edits per path (see edits.go).
	edits *vault.PathLocks
	// restricted marks a view for a delegated caller (see guard.go): it
	// refuses to change owner-only paths.
	restricted bool
}

// New returns a Service whose clock reads in the configured time zone
// (Settings, once assigned; the server's own until then).
func New(v *vault.Vault, ix *index.Index) *Service {
	s := &Service{Vault: v, Index: ix, edits: &vault.PathLocks{}}
	s.Now = func() time.Time { return time.Now().In(s.Location()) }
	return s
}

// Location is the zone every date in the app is reckoned in.
func (s *Service) Location() *time.Location {
	if s.Settings == nil {
		return time.Local
	}
	return s.Settings.Location()
}

// Timezone reports the setting and what it resolves to.
func (s *Service) Timezone() TimezoneInfo {
	info := TimezoneInfo{Effective: s.Location().String()}
	if s.Settings != nil {
		if cfg, err := s.Settings.Load(); err == nil {
			info.Timezone = cfg.Timezone
		}
	}
	info.Now = s.Now().Format(time.RFC3339)
	return info
}

// SetTimezone stores an IANA zone name ("" for the server's own).
func (s *Service) SetTimezone(name string) error {
	if s.Settings == nil {
		return fmt.Errorf("%w: settings are not available", ErrValidation)
	}
	if err := settings.ValidateTimezone(strings.TrimSpace(name)); err != nil {
		return fmt.Errorf("%w: %v", ErrValidation, err)
	}
	cfg, err := s.Settings.Load()
	if err != nil {
		return err
	}
	cfg.Timezone = strings.TrimSpace(name)
	return s.Settings.Save(cfg)
}

func (s *Service) today() string { return s.Now().Format("2006-01-02") }

// Today2006 is today's date in the configured zone, for transports that
// need to default a date parameter.
func (s *Service) Today2006() string { return s.today() }

// ---- conversions ----

func metaFromRow(d index.DocRow) DocMeta {
	return DocMeta{
		Path:     d.Path,
		Type:     d.Type,
		Title:    d.Title,
		Mtime:    d.Mtime.Format(time.RFC3339),
		SHA256:   d.SHA256,
		Tags:     d.Tags,
		Area:     d.Area,
		AreaFrom: d.AreaFrom,
		Project:  projectMetaFromJSON(d.Type, d.Frontmatter),
	}
}

// definedAreas is the Settings list; none when there is no store.
func (s *Service) definedAreas() ([]settings.AreaDef, error) {
	if s.Settings == nil {
		return nil, nil
	}
	cfg, err := s.Settings.Load()
	if err != nil {
		return nil, err
	}
	return cfg.Areas, nil
}

// Areas returns the defined areas in their configured order with colours
// and counts, followed by any area found only in frontmatter (neutral, so a
// document filed under a typo'd area still has somewhere to be found).
func (s *Service) Areas() ([]AreaCount, error) {
	defined, err := s.definedAreas()
	if err != nil {
		return nil, err
	}
	rows, err := s.Index.Areas()
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, r := range rows {
		counts[r.Area] = r.Count
	}
	out := make([]AreaCount, 0, len(defined)+len(rows))
	seen := map[string]bool{}
	for _, d := range defined {
		seen[d.Name] = true
		out = append(out, AreaCount{Area: d.Name, Count: counts[d.Name], Color: d.Color, Defined: true})
	}
	for _, r := range rows {
		if !seen[r.Area] {
			out = append(out, AreaCount{Area: r.Area, Count: r.Count, Color: "slate"})
		}
	}
	return out, nil
}

// SetAreas replaces the defined areas. Renaming here does not rewrite
// documents — the frontmatter is the truth, and a document filed under the
// old name simply becomes a discovered area until it is re-filed.
func (s *Service) SetAreas(areas []AreaDef) error {
	if s.Settings == nil {
		return fmt.Errorf("settings are not available on this instance")
	}
	defs := make([]settings.AreaDef, 0, len(areas))
	for _, a := range areas {
		defs = append(defs, settings.AreaDef{Name: a.Name, Color: a.Color})
	}
	if err := settings.ValidateAreas(defs); err != nil {
		return fmt.Errorf("%w: %s", ErrValidation, err)
	}
	cfg, err := s.Settings.Load()
	if err != nil {
		return err
	}
	cfg.Areas = defs
	return s.Settings.Save(cfg)
}

func metasFromRows(rows []index.DocRow) []DocMeta {
	out := make([]DocMeta, 0, len(rows))
	for _, d := range rows {
		out = append(out, metaFromRow(d))
	}
	return out
}

func optStr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func taskFromRow(t index.TaskRow) Task {
	return Task{
		ID:          t.ID,
		DocPath:     t.DocPath,
		DocTitle:    t.DocTitle,
		Line:        t.Line,
		Text:        t.Text,
		Done:        t.Done,
		Due:         optStr(t.Due),
		Defer:       optStr(t.Defer),
		Priority:    t.Priority,
		Waiting:     t.Waiting,
		WaitingFor:  waitingFor(t),
		Recur:       optStr(t.Recur),
		Project:     optStr(t.ProjectPath),
		Tags:        t.Tags,
		CompletedOn: optStr(t.CompletedOn),
	}
}

func tasksFromRows(rows []index.TaskRow) []Task {
	out := make([]Task, 0, len(rows))
	for _, t := range rows {
		out = append(out, taskFromRow(t))
	}
	return out
}

// ---- documents ----

// ListDocuments lists document metadata, optionally filtered by type and a
// title substring.
// ListDocuments lists by type and title substring within an area ("" = all,
// "none" = unclassified), most recently modified first.
func (s *Service) ListDocuments(docType, q, area string, limit int) ([]DocMeta, error) {
	rows, err := s.Index.ListDocuments(docType, q, area, limit)
	if err != nil {
		return nil, err
	}
	return metasFromRows(rows), nil
}

// GetDocument returns the full document at path: raw markdown plus parsed
// structure so clients (and agents) never re-parse markdown themselves.
func (s *Service) GetDocument(path string) (Document, error) {
	f, err := s.Vault.Read(path)
	if err != nil {
		return Document{}, err
	}
	return s.buildDocument(f)
}

func (s *Service) buildDocument(f vault.File) (Document, error) {
	scanned := markdown.Scan(f.Path, f.Raw)
	fm := vault.ParseFrontmatter(f.Raw)
	if fm == nil {
		fm = map[string]any{}
	}

	meta := DocMeta{Path: f.Path, SHA256: f.SHA256, Mtime: f.ModTime.Format(time.RFC3339)}
	// The area comes from the file, exactly as the indexer reads it, so a
	// document returned straight after a write agrees with the index.
	if area, ok := fm["area"].(string); ok && vault.InferType(f.Path) != vault.TypeDaily {
		meta.Area = index.NormalizeArea(area)
	}
	// Prefer the indexed row for type/title/tags (it applies the same
	// inference rules); fall back to a direct scan for not-yet-indexed files.
	if row, err := s.Index.GetDocMeta(f.Path); err == nil {
		meta.Type = row.Type
		meta.Title = row.Title
		meta.Tags = row.Tags
		// The effective area (explicit or inherited) is the index's answer;
		// the frontmatter value above only stands in for an unindexed file.
		meta.Area = row.Area
		meta.AreaFrom = row.AreaFrom
	} else {
		meta.Type = string(vault.InferType(f.Path))
		meta.Title = scanned.Title
		meta.Tags = scanned.Tags
	}
	meta.Project = projectMeta(meta.Type, fm)

	links := make([]Link, 0, len(scanned.Links))
	for _, l := range scanned.Links {
		links = append(links, Link{Target: optStr(s.Index.ResolveLink(l.Raw)), Raw: l.Raw, Display: l.Display})
	}
	backRows, err := s.Index.Backlinks(f.Path)
	if err != nil {
		return Document{}, err
	}

	ids := make([]string, 0, len(scanned.Tasks))
	for _, t := range scanned.Tasks {
		ids = append(ids, t.ID)
	}
	indexed, err := s.Index.TasksByID(ids)
	if err != nil {
		return Document{}, err
	}
	tasks := make([]Task, 0, len(scanned.Tasks))
	for _, t := range scanned.Tasks {
		row, ok := indexed[t.ID]
		if !ok {
			// Not yet indexed (fresh write); shape it directly.
			tasks = append(tasks, Task{
				ID: t.ID, DocPath: f.Path, Line: t.Line, Text: t.Text, Done: t.Done,
				Due: optStr(t.Due), Defer: optStr(t.Defer), Priority: t.Priority,
				Waiting: t.Waiting, Tags: t.Tags, CompletedOn: optStr(t.CompletedOn),
			})
			continue
		}
		tasks = append(tasks, taskFromRow(row))
	}
	tasks = ageTasks(tasks, s.today())

	// The task rollup that makes an entity page worth opening: open tasks
	// anywhere in the vault that name it. Entities only — a note or a
	// meeting is where tasks live, not what they are about, and the extra
	// query should not ride on every document read.
	// Always a list, never null: the clients treat it as one.
	openTasks, waitingOn := []Task{}, []Task{}
	switch vault.DocType(meta.Type) {
	case vault.TypePerson, vault.TypeCompany, vault.TypeProject:
		if rows, err := s.Index.TasksMentioning(f.Path); err == nil {
			openTasks = s.tasksOut(rows)
		}
	}
	// What this person or company owes — the half of the rollup a 1:1
	// opens with.
	switch vault.DocType(meta.Type) {
	case vault.TypePerson, vault.TypeCompany:
		if rows, err := s.Index.WaitingOnDoc(f.Path); err == nil {
			waitingOn = s.tasksOut(rows)
		}
	}

	return Document{
		DocMeta:     meta,
		Markdown:    string(f.Raw),
		Frontmatter: fm,
		Links:       links,
		Backlinks:   metasFromRows(backRows),
		Tasks:       tasks,
		OpenTasks:   openTasks,
		WaitingOn:   waitingOn,
	}, nil
}

// UpdateDocument replaces a document's content, guarded by the caller's base
// hash (vault.ErrConflict when stale). The index is updated synchronously so
// the response reflects the write.
func (s *Service) UpdateDocument(path, content, baseSHA string) (Document, error) {
	if beforeWriteHook != nil {
		beforeWriteHook(path)
	}
	f, err := s.vaultWrite(path, []byte(content), baseSHA)
	if err != nil {
		return Document{}, err
	}
	if _, err := s.Index.IndexFile(path); err != nil {
		return Document{}, fmt.Errorf("indexing after write: %w", err)
	}
	return s.buildDocument(f)
}

// CreateDocument creates a new typed document, picking its path and seeding
// type-appropriate frontmatter. Duplicate titles get a numeric suffix.
func (s *Service) CreateDocument(docType vault.DocType, title, body string) (Document, error) {
	return s.CreateDocumentIn(docType, title, body, "")
}

// CreateDocumentIn creates a document filed under an area ("" for none).
func (s *Service) CreateDocumentIn(docType vault.DocType, title, body, area string) (Document, error) {
	return s.CreateDocumentWith(docType, title, body, CreateOptions{Area: area})
}

// CreateOptions are the optional parts of creating a document.
type CreateOptions struct {
	// Area files the document (frontmatter area:). "" or "none" for none.
	Area string
	// Template names a template (path or bare name) to start from. When
	// empty and Body is empty, the type's default template applies if one
	// exists. Ignored when a body is supplied — the caller knows better.
	Template string
}

// CreateDocumentWith creates a document from a body, a template, or the
// type's default template, in that order of precedence.
func (s *Service) CreateDocumentWith(docType vault.DocType, title, body string, opts CreateOptions) (Document, error) {
	var templateSeed [][2]string
	if body == "" {
		if path, ok := s.resolveTemplate(docType, opts.Template); ok {
			seed, rendered, err := s.renderTemplate(path, title, s.Now())
			if err != nil {
				return Document{}, err
			}
			templateSeed, body = seed, rendered
		} else if opts.Template != "" {
			return Document{}, fmt.Errorf("%w: no template named %q", ErrValidation, opts.Template)
		}
	}
	area := opts.Area
	_ = templateSeed // applied below once the path is known
	if title == "" {
		return Document{}, fmt.Errorf("title is required")
	}
	path := vault.NewDocPath(docType, title, s.Now())
	for n := 2; s.Vault.Exists(path); n++ {
		base := strings.TrimSuffix(path, ".md")
		path = fmt.Sprintf("%s-%d.md", base, n)
		if n > 100 {
			return Document{}, fmt.Errorf("could not find a free path for %q", title)
		}
	}

	if body == "" {
		body = "# " + title + "\n\n"
	}
	content := s.seedFrontmatter(docType, body, area)
	for _, kv := range templateSeed {
		content = vault.SetFrontmatterKey(content, kv[0], kv[1])
	}

	f, err := s.vaultWrite(path, content, "")
	if err != nil {
		return Document{}, err
	}
	if _, err := s.Index.IndexFile(path); err != nil {
		return Document{}, fmt.Errorf("indexing new document: %w", err)
	}
	return s.buildDocument(f)
}

// seedFrontmatter gives new entity documents their minimal starting block.
// Notes get none — a plain file stays a plain file.
//
// When the caller supplied their own frontmatter (agents do this constantly,
// since create_document invites passing markdown), that block is authoritative:
// we only fill in seed keys it doesn't already set. Prepending a second block
// produced a file with two `---` fences, the second of which rendered as body
// text.
func (s *Service) seedFrontmatter(docType vault.DocType, body, area string) []byte {
	var seed [][2]string
	switch docType {
	case vault.TypeProject:
		seed = [][2]string{{"status", "active"}}
	case vault.TypeMeeting:
		seed = [][2]string{{"date", s.Now().Format("2006-01-02T15:04")}, {"people", "[]"}}
	default:
		seed = nil
	}
	// The area a document is created in is the one it files under; daily
	// notes never carry one.
	if area = index.NormalizeArea(area); area != "" && area != index.AreaUnclassified && docType != vault.TypeDaily {
		seed = append(seed, [2]string{"area", area})
	}
	if seed == nil {
		return []byte(body)
	}

	raw := []byte(body)
	if _, _, hasFrontmatter := vault.SplitFrontmatter(raw); !hasFrontmatter {
		return vault.BuildDoc(seed, body)
	}
	existing := vault.ParseFrontmatter(raw)
	for _, kv := range seed {
		if _, present := existing[kv[0]]; !present {
			raw = vault.SetFrontmatterKey(raw, kv[0], kv[1])
		}
	}
	return raw
}

// AppendToDocument adds markdown to the end of a document, or to the end of
// a named section when given — the safe write for agents and quick capture:
// existing content is never rewritten, only added to.
//
// Appending to today's daily note creates it first (from the daily
// template), as capture does: "add this to today" should not fail because
// nothing has opened today yet.
func (s *Service) AppendToDocument(path, addition, section string) (Document, error) {
	if path == "daily/"+s.today()+".md" {
		if _, err := s.EnsureDaily(s.today()); err != nil {
			return Document{}, err
		}
	}
	return reapplying(s, path, func() (Document, error) { return s.appendToDocument(path, addition, section) })
}

func (s *Service) appendToDocument(path, addition, section string) (Document, error) {
	f, err := s.Vault.Read(path)
	if err != nil {
		return Document{}, err
	}
	content := string(f.Raw)
	addition = strings.TrimRight(addition, "\n") + "\n"

	if section == "" {
		if content != "" && !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		return s.UpdateDocument(path, content+addition, f.SHA256)
	}

	lines := strings.Split(content, "\n")
	levels := headingLines(lines)
	start := -1
	for i, line := range lines {
		if levels[i] == 0 {
			continue
		}
		if _, title, _ := atxHeading(line); strings.EqualFold(title, strings.TrimSpace(section)) {
			start = i
			break
		}
	}
	if start < 0 {
		return Document{}, fmt.Errorf("section %q not found in %s", section, path)
	}
	// The section ends at the next heading of any level (or EOF).
	end := len(lines)
	for i := start + 1; i < len(lines); i++ {
		if levels[i] > 0 {
			end = i
			break
		}
	}
	// Insert before trailing blank lines so the appended text sits inside
	// the section, not after its separating whitespace.
	insert := end
	for insert > start+1 && strings.TrimSpace(lines[insert-1]) == "" {
		insert--
	}
	updated := append(append(append([]string{}, lines[:insert]...), strings.Split(strings.TrimRight(addition, "\n"), "\n")...), lines[insert:]...)
	return s.UpdateDocument(path, strings.Join(updated, "\n"), f.SHA256)
}

// TasksFromRows converts index rows to the API shape (exported for the MCP
// layer's rollup tools).
func TasksFromRows(rows []index.TaskRow) []Task { return tasksFromRows(rows) }

// DeleteDocument removes a document and its index rows. With a baseSHA, only
// if the document is still that version (vault.ErrConflict otherwise): a
// decision to delete covers what was on screen, not what was saved since.
func (s *Service) DeleteDocument(path, baseSHA string) error {
	remove := s.vaultDelete
	if baseSHA != "" {
		remove = func(rel string) error { return s.vaultDeleteIfUnchanged(rel, baseSHA) }
	}
	if err := remove(path); err != nil {
		return err
	}
	return s.Index.Remove(path)
}

// Search runs the shared query grammar.
func (s *Service) Search(q string, limit int) ([]SearchResult, error) {
	hits, err := s.Index.Search(q, limit, s.today())
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, 0, len(hits))
	for _, h := range hits {
		out = append(out, SearchResult{Path: h.Path, Type: h.Type, Title: h.Title, Snippet: h.Snippet})
	}
	return out, nil
}

// UnwrittenLinks lists wikilink targets with no document behind them, most
// referred to first.
func (s *Service) UnwrittenLinks(limit int) ([]Unwritten, error) {
	rows, err := s.Index.UnwrittenLinks(limit)
	if err != nil {
		return nil, err
	}
	candidates, err := s.Index.MatchCandidates()
	if err != nil {
		return nil, err
	}
	out := make([]Unwritten, 0, len(rows))
	for _, r := range rows {
		out = append(out, Unwritten{Name: r.Name, Refs: r.Refs, Sources: metasFromRows(r.Sources),
			LikelyMatches: likelyMatches(r.Name, candidates)})
	}
	return out, nil
}

// ---- daily & today ----

// GetDaily returns the daily note for date (vault.ErrNotFound if absent).
func (s *Service) GetDaily(date string) (Document, error) {
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return Document{}, fmt.Errorf("invalid date %q", date)
	}
	return s.GetDocument("daily/" + date + ".md")
}

// EnsureDaily returns the daily note for date, creating it from the template
// if missing.
func (s *Service) EnsureDaily(date string) (Document, error) {
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return Document{}, fmt.Errorf("invalid date %q", date)
	}
	path := "daily/" + date + ".md"
	if s.Vault.Exists(path) {
		return s.GetDocument(path)
	}
	// templates/daily.md, if present, shapes every new day.
	content := []byte("# " + date + "\n\n")
	if tpl, ok := s.resolveTemplate(vault.TypeDaily, ""); ok {
		// Placeholders describe the note's day, at this instant's time.
		day, _ := time.ParseInLocation("2006-01-02", date, s.Now().Location())
		at := time.Date(day.Year(), day.Month(), day.Day(), s.Now().Hour(), s.Now().Minute(), 0, 0, s.Now().Location())
		if seed, body, err := s.renderTemplate(tpl, date, at); err == nil {
			content = []byte(body)
			for _, kv := range seed {
				content = vault.SetFrontmatterKey(content, kv[0], kv[1])
			}
		}
	}
	f, err := s.vaultWrite(path, content, "")
	if errors.Is(err, vault.ErrConflict) {
		// Another request created the day between the check and the
		// write. Its note is as good as ours, and the caller only wanted
		// one to exist.
		return s.GetDocument(path)
	}
	if err != nil {
		return Document{}, err
	}
	if _, err := s.Index.IndexFile(path); err != nil {
		return Document{}, err
	}
	return s.buildDocument(f)
}

// Today composes the home-screen payload: meetings, task buckets, recent
// documents, and the daily note if it exists (nil, not auto-created — files
// appear when the user writes, DESIGN.md decision 9).
// Today composes the "what matters now" payload. An area narrows the tasks,
// meetings and recent documents; the daily note and birthdays are shared.
func (s *Service) Today() (TodayPayload, error) { return s.TodayIn("") }

func (s *Service) TodayIn(area string) (TodayPayload, error) {
	day := s.today()
	payload := TodayPayload{Date: day}

	if doc, err := s.GetDaily(day); err == nil {
		payload.Daily = &doc
	}

	meetings, err := s.Index.MeetingsOn(day, area)
	if err != nil {
		return payload, err
	}
	payload.Meetings = metasFromRows(meetings)

	dueRows, err := s.Index.OpenTasksDue(day, area)
	if err != nil {
		return payload, err
	}
	payload.Overdue, payload.DueToday = []Task{}, []Task{}
	for _, t := range dueRows {
		if t.Due < day {
			payload.Overdue = append(payload.Overdue, taskFromRow(t))
		} else {
			payload.DueToday = append(payload.DueToday, taskFromRow(t))
		}
	}

	// Available is only the today view's deferred-to-now remainder, so
	// sections don't repeat the dated rows above.
	availableRows, err := s.Index.DeferredAvailable(day, area)
	if err != nil {
		return payload, err
	}
	payload.Available = []Task{}
	for _, t := range availableRows {
		payload.Available = append(payload.Available, taskFromRow(t))
	}

	waitingRows, err := s.Index.Tasks(index.ViewWaiting, day, area)
	if err != nil {
		return payload, err
	}
	payload.Waiting = s.tasksOut(waitingRows)

	payload.Birthdays, err = s.upcomingBirthdays(7)
	if err != nil {
		return payload, err
	}

	recent, err := s.Index.ListDocuments("", "", area, 8) // "" excludes templates
	if err != nil {
		return payload, err
	}
	payload.Recent = metasFromRows(recent)

	// The calendar is shared like birthdays: a feed has no areas.
	payload.Events, err = s.todayEvents(day)
	if err != nil {
		return payload, err
	}

	return payload, nil
}

// upcomingBirthdays scans person frontmatter for birthdays falling within
// the next `days` days. Accepts YYYY-MM-DD (age computable) or MM-DD.
func (s *Service) upcomingBirthdays(days int) ([]Birthday, error) {
	people, err := s.Index.PeopleWithBirthdays()
	if err != nil {
		return nil, err
	}
	now := s.Now()
	// Local midnight, not now.Truncate(24h): Truncate rounds to UTC days, so
	// in the evening west of Greenwich "today" was already tomorrow and a
	// birthday today was pushed to next year.
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	out := []Birthday{}
	for _, p := range people {
		var fm struct {
			Birthday any `json:"birthday"`
		}
		if err := json.Unmarshal(p.Frontmatter, &fm); err != nil {
			continue
		}
		raw, _ := fm.Birthday.(string)
		month, day, birthYear, ok := parseBirthday(raw)
		if !ok {
			continue
		}
		next := time.Date(now.Year(), month, day, 0, 0, 0, 0, now.Location())
		if next.Before(today) {
			next = next.AddDate(1, 0, 0)
		}
		until := daysBetween(today, next)
		if until > days {
			continue
		}
		b := Birthday{Path: p.Path, Title: p.Title, Date: next.Format("2006-01-02"), DaysUntil: until}
		if birthYear > 0 {
			age := next.Year() - birthYear
			b.Age = &age
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].DaysUntil < out[j].DaysUntil })
	return out, nil
}

// daysBetween counts calendar days from one local midnight to another. It
// compares the dates, not the elapsed hours, which a daylight-saving change
// makes 23 or 25 to the day.
func daysBetween(from, to time.Time) int {
	fromDay := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
	toDay := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.UTC)
	return int(toDay.Sub(fromDay).Hours() / 24)
}

// parseBirthday accepts "YYYY-MM-DD" or "MM-DD".
func parseBirthday(raw string) (time.Month, int, int, bool) {
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.Month(), t.Day(), t.Year(), true
	}
	if t, err := time.Parse("01-02", raw); err == nil {
		return t.Month(), t.Day(), 0, true
	}
	return 0, 0, 0, false
}

// Tags lists every tag with its document count, most-used first.
func (s *Service) Tags() ([]TagCount, error) {
	rows, err := s.Index.Tags()
	if err != nil {
		return nil, err
	}
	out := make([]TagCount, 0, len(rows))
	for _, r := range rows {
		out = append(out, TagCount{Tag: r.Tag, Count: r.Count})
	}
	return out, nil
}

// DailyNotesBefore is the journal's page of history: existing daily notes
// dated before `date`, newest first, as full documents so they render
// without a second round trip each.
func (s *Service) DailyNotesBefore(date string, limit int) ([]Document, error) {
	rows, err := s.Index.DailyNotesBefore(date, limit)
	if err != nil {
		return nil, err
	}
	return s.dailyDocuments(rows), nil
}

// DailyNotesThrough is DailyNotesBefore including `date`'s own note: MCP
// list_daily's "recent daily notes", which would be wrong without today.
func (s *Service) DailyNotesThrough(date string, limit int) ([]Document, error) {
	rows, err := s.Index.DailyNotesThrough(date, limit)
	if err != nil {
		return nil, err
	}
	return s.dailyDocuments(rows), nil
}

// dailyDocuments reads each listed daily note in full.
func (s *Service) dailyDocuments(rows []index.DocRow) []Document {
	out := make([]Document, 0, len(rows))
	for _, r := range rows {
		doc, err := s.GetDocument(r.Path)
		if err != nil {
			continue // deleted between index and read; the journal just skips it
		}
		out = append(out, doc)
	}
	return out
}
