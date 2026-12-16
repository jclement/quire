package service

import (
	"strings"
	"testing"
)

// TestCRLFTaskEditsKeepLineEndings: the line rewriters split on "\n", so in
// a CRLF file every line carried a trailing "\r" and a completion stamp or
// due date landed after it: "- [x] task\r ✅ 2026-12-15". The marker must
// go before the line ending, and every other byte must stay as it was.
func TestCRLFTaskEditsKeepLineEndings(t *testing.T) {
	s := newTestService(t)
	raw := "---\r\ntype: note\r\n---\r\n# Calls\r\n- [ ] call mum\r\n- [ ] book dentist\r\n"
	if _, err := s.UpdateDocument("notes/crlf.md", raw, ""); err != nil {
		t.Fatal(err)
	}
	doc, err := s.GetDocument("notes/crlf.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Tasks) != 2 {
		t.Fatalf("tasks = %+v", doc.Tasks)
	}
	today := s.today()

	if _, err := s.ToggleTask(doc.Tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	due := "2026-10-01"
	if _, err := s.EditTask(doc.Tasks[1].ID, TaskEdit{Due: &due}); err != nil {
		t.Fatal(err)
	}

	f, _ := s.Vault.Read("notes/crlf.md")
	want := "---\r\ntype: note\r\n---\r\n# Calls\r\n- [x] call mum ✅ " + today + "\r\n- [ ] book dentist 📅 2026-10-01\r\n"
	if string(f.Raw) != want {
		t.Errorf("after edits:\n got %q\nwant %q", f.Raw, want)
	}
}

// TestCRLFFrontmatterIsRecognised: SetFrontmatter on a CRLF document used to
// miss its block and prepend a second one.
func TestCRLFFrontmatterIsRecognised(t *testing.T) {
	s := newTestService(t)
	raw := "---\r\ntype: project\r\nstatus: active\r\n---\r\n# Plan\r\n"
	f, err := s.UpdateDocument("projects/plan.md", raw, "")
	if err != nil {
		t.Fatal(err)
	}
	if f.Frontmatter["status"] != "active" {
		t.Errorf("frontmatter not parsed: %+v", f.Frontmatter)
	}
	if _, err := s.SetFrontmatter("projects/plan.md", map[string]any{"owner": "Jeff"}, ""); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Vault.Read("projects/plan.md")
	if strings.Count(string(after.Raw), "---") != 2 {
		t.Errorf("a second frontmatter block was added: %q", after.Raw)
	}
	if strings.Contains(strings.ReplaceAll(string(after.Raw), "\r\n", ""), "\n") {
		t.Errorf("a bare LF crept into a CRLF file: %q", after.Raw)
	}
}
