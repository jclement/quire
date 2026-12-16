package main

import (
	"archive/tar"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/jclement/quire/internal/config"
)

// TestBackupIsPrivateAndComplete: the archive holds auth.db and the feed
// secrets, so it must not be world-readable — it was created with the
// umask's 0644 — and a restore must bring back settings.json (areas, time
// zone, work-item links), which it used to leave out.
func TestBackupIsPrivateAndComplete(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir()}
	for path, body := range map[string]string{
		filepath.Join(cfg.VaultDir(), "notes", "a.md"):         "# A\n",
		filepath.Join(cfg.StateDir(), "settings.json"):         `{"timezone":"America/Edmonton"}`,
		filepath.Join(cfg.StateDir(), "calendar-feeds.json"):   `[]`,
		filepath.Join(cfg.VaultDir(), ".obsidian", "app.json"): `{}`,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(t.TempDir(), "backup.tar.gz")
	// An old backup left world-readable must not keep its mode.
	if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := writeBackup(cfg, out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("backup mode = %o, want 600", perm)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	names := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names[hdr.Name] = true
	}
	for _, want := range []string{"vault/notes/a.md", ".quire/settings.json", ".quire/calendar-feeds.json"} {
		if !names[want] {
			t.Errorf("backup is missing %s (has %v)", want, names)
		}
	}
}
