package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/jclement/quire/internal/vault"
)

func TestAppendToDocument(t *testing.T) {
	s := newTestService(t)
	original := "# Meeting\n\n## Notes\n\nsome notes\n\n## Action Items\n\n- [ ] existing\n\n## Decisions\n\nnone yet\n"
	if _, err := s.UpdateDocument("meetings/m.md", original, ""); err != nil {
		t.Fatal(err)
	}

	// Append into a middle section: lands inside it, before the next heading.
	doc, err := s.AppendToDocument("meetings/m.md", "- [ ] new item 📅 2026-09-03", "Action Items")
	if err != nil {
		t.Fatal(err)
	}
	want := "# Meeting\n\n## Notes\n\nsome notes\n\n## Action Items\n\n- [ ] existing\n- [ ] new item 📅 2026-09-03\n\n## Decisions\n\nnone yet\n"
	if doc.Markdown != want {
		t.Errorf("section append:\ngot  %q\nwant %q", doc.Markdown, want)
	}

	// Plain append: end of file.
	doc, err = s.AppendToDocument("meetings/m.md", "postscript", "")
	if err != nil {
		t.Fatal(err)
	}
	if doc.Markdown != want+"postscript\n" {
		t.Errorf("file append:\ngot %q", doc.Markdown)
	}

	// Unknown section errors rather than guessing.
	if _, err := s.AppendToDocument("meetings/m.md", "x", "Nope"); err == nil {
		t.Errorf("unknown section should error")
	}
}

// TestAppendSkipsFencedHeadingsAndTags: a "# Notes" inside a code block is
// code, and "#notes" at the start of a line is a tag; neither is the
// section an agent asked to append to.
func TestAppendSkipsFencedHeadingsAndTags(t *testing.T) {
	s := newTestService(t)
	original := "# Doc\n\n```sh\n# Notes\necho hi\n```\n\n#notes are a tag here\n\n## Notes\n\n- first\n"
	if _, err := s.UpdateDocument("notes/d.md", original, ""); err != nil {
		t.Fatal(err)
	}
	doc, err := s.AppendToDocument("notes/d.md", "- second", "Notes")
	if err != nil {
		t.Fatal(err)
	}
	if want := original + "- second\n"; doc.Markdown != want {
		t.Errorf("got  %q\nwant %q", doc.Markdown, want)
	}
}

// TestAppendCreatesTodaysDailyNote: "add this to today" works before
// anything has opened today, as the tool's description promises.
func TestAppendCreatesTodaysDailyNote(t *testing.T) {
	s := newTestService(t) // today is 2026-09-01
	doc, err := s.AppendToDocument("daily/2026-09-01.md", "- a thought", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(doc.Markdown, "- a thought\n") {
		t.Errorf("appended note:\n%q", doc.Markdown)
	}
	// Any other missing note is still not found, never invented.
	if _, err := s.AppendToDocument("daily/2026-08-01.md", "x", ""); !errors.Is(err, vault.ErrNotFound) {
		t.Errorf("past daily: err = %v, want not found", err)
	}
}
