// `quire backup`: one tar.gz holding everything that matters — the vault
// plus auth.db (snapshotted via VACUUM INTO so a live server can't hand us a
// torn copy), config.yaml, settings.json and the calendar feed list. The
// index is deliberately excluded: it is rebuildable by design.
//
// The archive holds password hashes, session tokens and secret feed URLs,
// so it is created owner-only (0600), like the files it copies.
package main

import (
	"archive/tar"
	"compress/gzip"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/jclement/quire/internal/config"
)

func runBackup(args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	out := fmt.Sprintf("quire-backup-%s.tar.gz", time.Now().Format("20060102-150405"))
	if len(args) > 0 {
		out = args[0]
	}
	files, err := writeBackup(cfg, out)
	if err != nil {
		return err
	}
	fmt.Printf("backup written: %s (%d files)\nrestore: extract into an empty data dir and run `quire reindex`\n", out, files)
	return nil
}

// backupFileMode is the archive's permission: owner-only, because it holds
// auth.db and the feed secrets.
const backupFileMode = 0o600

// writeBackup writes the archive to out and returns how many files it holds.
// Close errors are returned rather than deferred away: a gzip or tar footer
// that failed to flush leaves an archive that will not extract.
func writeBackup(cfg config.Config, out string) (files int, err error) {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, backupFileMode)
	if err != nil {
		return 0, fmt.Errorf("creating %s: %w", out, err)
	}
	// OpenFile's mode applies only to a new file; overwriting an old,
	// wider-permissioned backup must not keep its mode.
	if err := f.Chmod(backupFileMode); err != nil {
		f.Close()
		return 0, fmt.Errorf("restricting %s: %w", out, err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	files, err = archiveData(cfg, tw)
	for _, closer := range []io.Closer{tw, gz, f} {
		if cerr := closer.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("finishing %s: %w", out, cerr)
		}
	}
	return files, err
}

// archiveData adds everything a restore needs to tw.
func archiveData(cfg config.Config, tw *tar.Writer) (int, error) {
	files := 0
	addFile := func(diskPath, tarPath string) error {
		info, err := os.Stat(diskPath)
		if err != nil {
			return err
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = tarPath
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		src, err := os.Open(diskPath)
		if err != nil {
			return err
		}
		defer src.Close()
		if _, err := io.Copy(tw, src); err != nil {
			return err
		}
		files++
		return nil
	}

	// The vault, wholesale.
	err := filepath.WalkDir(cfg.VaultDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		rel, err := filepath.Rel(cfg.DataDir, p)
		if err != nil {
			return err
		}
		return addFile(p, filepath.ToSlash(rel))
	})
	if err != nil {
		return files, fmt.Errorf("archiving vault: %w", err)
	}

	// auth.db via VACUUM INTO — a consistent snapshot even mid-write.
	authPath := filepath.Join(cfg.StateDir(), "auth.db")
	if fileExists(authPath) {
		// A private directory, not a guessable name in the shared temp
		// dir another user could pre-create or read.
		tmpDir, err := os.MkdirTemp("", "quire-backup-")
		if err != nil {
			return files, fmt.Errorf("snapshot directory: %w", err)
		}
		defer os.RemoveAll(tmpDir)
		snapshot := filepath.Join(tmpDir, "auth.db")
		db, err := sql.Open("sqlite", authPath)
		if err != nil {
			return files, fmt.Errorf("opening auth.db: %w", err)
		}
		_, err = db.Exec("VACUUM INTO ?", snapshot)
		db.Close()
		if err != nil {
			return files, fmt.Errorf("snapshotting auth.db: %w", err)
		}
		if err := addFile(snapshot, ".quire/auth.db"); err != nil {
			return files, fmt.Errorf("archiving auth.db: %w", err)
		}
	}

	// The small state files, each restored to the same place:
	// config.yaml; settings.json (areas, time zone, work-item links —
	// without it a restore silently loses them); and the calendar feed
	// URLs, secrets the owner would otherwise dig out of each provider.
	for _, name := range []string{"config.yaml", "settings.json", "calendar-feeds.json"} {
		path := filepath.Join(cfg.StateDir(), name)
		if !fileExists(path) {
			continue
		}
		if err := addFile(path, ".quire/"+name); err != nil {
			return files, fmt.Errorf("archiving %s: %w", name, err)
		}
	}
	return files, nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
