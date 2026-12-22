package share

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/jclement/quire/internal/index"
	"github.com/jclement/quire/internal/vault"
)

// TestShareStaysOnItsDocument: a link must never come to show a document
// other than the one shared, whatever later takes its path.
func TestShareStaysOnItsDocument(t *testing.T) {
	for _, tc := range []struct {
		name string
		// leave takes notes/plan.md out of the path that was shared.
		leave    func(t *testing.T, m *Manager) error
		followed bool // the link still shows the document, elsewhere
	}{
		{"deleted", func(t *testing.T, m *Manager) error {
			return m.Service.DeleteDocument("notes/plan.md", "")
		}, false},
		{"renamed", func(t *testing.T, m *Manager) error {
			_, err := m.Service.RenameDocument("notes/plan.md", "notes/old-plan.md", true)
			return err
		}, true},
		{"renamed with the watcher quick off the mark", func(t *testing.T, m *Manager) error {
			// The old path is reported gone as soon as the file is.
			moved := m.Service.Renamed
			m.Service.Renamed = func(oldPath, newPath string) func() {
				if _, err := m.Service.Vault.Read(oldPath); err != nil {
					m.DocumentChanged(index.Event{Path: oldPath, Action: "delete"})
				}
				return moved(oldPath, newPath)
			}
			_, err := m.Service.RenameDocument("notes/plan.md", "notes/old-plan.md", true)
			return err
		}, true},
		{"removed outside quire", func(t *testing.T, m *Manager) error {
			if err := os.Remove(filepath.Join(m.Service.Vault.Dir, "notes/plan.md")); err != nil {
				return err
			}
			return m.Service.Index.FullScan()
		}, false},
		{"removed while quire was down", func(t *testing.T, m *Manager) error {
			m.Service.Index.Notify = nil
			if err := m.Service.DeleteDocument("notes/plan.md", ""); err != nil {
				return err
			}
			return m.RevokeOrphans()
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, svc := newTestManager(t)
			svc.Index.Notify = m.DocumentChanged
			svc.Renamed = m.DocumentRenamed
			create := func(title, markdown string) {
				t.Helper()
				if _, err := svc.CreateDocument(vault.TypeNote, title, markdown); err != nil {
					t.Fatal(err)
				}
			}
			create("Plan", "# Plan\n\npublic\n")
			create("Other", "# Other\n")
			info, err := m.Create("notes/plan.md", 0)
			if err != nil {
				t.Fatal(err)
			}
			other, err := m.Create("notes/other.md", 0)
			if err != nil {
				t.Fatal(err)
			}

			if err := tc.leave(t, m); err != nil {
				t.Fatal(err)
			}
			create("Plan", "# Plan\n\nprivate\n")

			ts := serveShares(m)
			defer ts.Close()
			status := func(token string) int {
				res, err := http.Get(ts.URL + "/s/" + token)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				return res.StatusCode
			}
			want := http.StatusNotFound
			if tc.followed {
				want = http.StatusOK
				if sh, err := m.Auth.ResolveShare(info.Token); err != nil || sh.DocPath != "notes/old-plan.md" {
					t.Errorf("share = %+v, %v; want it at notes/old-plan.md", sh, err)
				}
			}
			if got := status(info.Token); got != want {
				t.Errorf("the link answers %d, want %d", got, want)
			}
			if got := status(other.Token); got != http.StatusOK {
				t.Errorf("another document's link answers %d", got)
			}
		})
	}
}

// TestUnmountedVaultRevokesNothing: every document missing at once is a
// vault that is not there yet, not a vault that was emptied.
func TestUnmountedVaultRevokesNothing(t *testing.T) {
	m, svc := newTestManager(t)
	if _, err := svc.CreateDocument(vault.TypeNote, "Plan", "# Plan\n"); err != nil {
		t.Fatal(err)
	}
	info, err := m.Create("notes/plan.md", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteDocument("notes/plan.md", ""); err != nil {
		t.Fatal(err)
	}
	if err := m.RevokeOrphans(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Auth.ResolveShare(info.Token); err != nil {
		t.Errorf("share revoked: %v", err)
	}
}

// TestFailedRenameMovesOnlyItsOwnLinksBack: the note is edited while it is
// being moved, so both copies stay. A link made to the copy meanwhile was
// never one to the original.
func TestFailedRenameMovesOnlyItsOwnLinksBack(t *testing.T) {
	m, svc := newTestManager(t)
	doc, err := svc.CreateDocument(vault.TypeNote, "Plan", "# Plan\n")
	if err != nil {
		t.Fatal(err)
	}
	original, err := m.Create(doc.Path, 0)
	if err != nil {
		t.Fatal(err)
	}
	var copied string
	svc.Renamed = func(oldPath, newPath string) func() {
		undo := m.DocumentRenamed(oldPath, newPath)
		info, err := m.Create(newPath, 0)
		if err != nil {
			t.Error(err)
		}
		copied = info.Token
		if _, err := svc.UpdateDocument(oldPath, "# Plan\n\nprivate\n", doc.SHA256); err != nil {
			t.Error(err)
		}
		return undo
	}
	if _, err := svc.RenameDocument(doc.Path, "notes/copy.md", true); err == nil {
		t.Fatal("the rename succeeded over an edit")
	}
	for token, want := range map[string]string{original.Token: doc.Path, copied: "notes/copy.md"} {
		if sh, err := m.Auth.ResolveShare(token); err != nil || sh.DocPath != want {
			t.Errorf("share is at %q (%v), want %q", sh.DocPath, err, want)
		}
	}
}
