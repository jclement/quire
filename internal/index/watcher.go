// Filesystem watcher: fsnotify over the vault tree, debounced, drained by a
// single goroutine. External edits (vim, git pull) land in the index within
// ~a second; quire's own writes are naturally skipped because IndexFile
// compares content hashes before doing any work.
package index

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fsnotify/fsnotify"

	"github.com/jclement/quire/internal/vault"
)

// debounceWindow batches rapid event bursts (editor save dances, git pull
// touching hundreds of files) into one indexing pass per file.
const debounceWindow = 300 * time.Millisecond

// Watch blocks, watching the vault until ctx is cancelled. Call in a
// goroutine after the initial FullScan.
func (ix *Index) Watch(ctx context.Context) error {
	w, err := watchVault(ix.Vault.Dir)
	if err != nil {
		return err
	}
	defer func() { w.Close() }()

	pending := map[string]struct{}{}
	// A directory moved or replaced is an event or two on the directory, with
	// nothing said of the documents in it. gone holds paths that went, any of
	// which may have been a directory, and arrived holds directories that came.
	gone := map[string]struct{}{}
	arrived := map[string]struct{}{}
	timer := time.NewTimer(time.Hour)
	timer.Stop()

	note := func(ev fsnotify.Event) {
		if ev.Has(fsnotify.Remove) || ev.Has(fsnotify.Rename) {
			gone[ev.Name] = struct{}{}
			timer.Reset(debounceWindow)
		}
		if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
			if ev.Has(fsnotify.Create) {
				// At once, to miss as little as possible; the pass after
				// the burst picks up what was missed.
				if err := watchTree(w, ev.Name); err != nil {
					slog.Warn("watching new directory", "dir", ev.Name, "err", err)
				}
				arrived[ev.Name] = struct{}{}
				timer.Reset(debounceWindow)
			}
			return
		}
		if rel, ok := ix.relMarkdownPath(ev.Name); ok {
			pending[rel] = struct{}{}
			timer.Reset(debounceWindow)
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil

		case ev, ok := <-w.Events:
			if !ok {
				return nil
			}
			note(ev)

		case <-timer.C:
			if len(arrived) > 0 || anyWatched(w, gone) {
				// On Linux a watch is on the directory itself: it follows a
				// move and goes on reporting the old name. Undoing single
				// watches is no way out, since fsnotify loses track of them
				// when names are reused, and panics. So start afresh.
				if fresh, err := watchVault(ix.Vault.Dir); err != nil {
					slog.Warn("watching the vault again", "err", err)
				} else {
					old := w
					w = fresh
					drain(old, note)
					old.Close()
				}
			}
			for _, dirs := range []map[string]struct{}{gone, arrived} {
				for dir := range dirs {
					for _, rel := range ix.documentsUnder(dir) {
						pending[rel] = struct{}{}
					}
				}
			}
			for rel := range pending {
				ix.applyChange(rel)
			}
			clear(pending)
			clear(gone)
			clear(arrived)
		}
	}
}

// watchVault watches every directory under root; fsnotify is not recursive.
func watchVault(root string) (*fsnotify.Watcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	// Read apart from the events: fsnotify holds a lock while it reports an
	// error, and adding a watch waits for that lock.
	go func() {
		for err := range w.Errors {
			slog.Warn("watcher error", "err", err)
		}
	}()
	if err := watchTree(w, root); err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}

// drain hands over the events w still holds, which closing it would drop. It
// stops at a pause, or after a second if there is none: what comes later is
// also reported by the watcher that took over.
func drain(w *fsnotify.Watcher, note func(fsnotify.Event)) {
	limit := time.After(time.Second)
	for {
		select {
		case ev, ok := <-w.Events:
			if !ok {
				return
			}
			note(ev)
		case <-time.After(20 * time.Millisecond):
			return
		case <-limit:
			return
		}
	}
}

// anyWatched reports whether w watches a directory at or under any of paths.
func anyWatched(w *fsnotify.Watcher, paths map[string]struct{}) bool {
	if len(paths) == 0 {
		return false
	}
	for _, watched := range w.WatchList() {
		for dir := watched; ; dir = filepath.Dir(dir) {
			if _, ok := paths[dir]; ok {
				return true
			}
			if dir == filepath.Dir(dir) {
				break
			}
		}
	}
	return false
}

// documentsUnder lists the documents inside the directory at abs, both those
// indexed there and those on disk there now.
func (ix *Index) documentsUnder(abs string) []string {
	rel, err := filepath.Rel(ix.Vault.Dir, abs)
	if err != nil {
		return nil
	}
	indexed, err := ix.indexedUnder(filepath.ToSlash(rel))
	if err != nil {
		slog.Warn("finding the documents of a directory", "dir", rel, "err", err)
	}
	return append(indexed, ix.markdownUnder(abs)...)
}

// indexedUnder lists the indexed documents inside directory dir.
func (ix *Index) indexedUnder(dir string) ([]string, error) {
	prefix := dir + "/"
	rows, err := ix.DB.Query("SELECT path FROM documents WHERE substr(path, 1, length(?1)) = ?1", prefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, rows.Err()
}

// markdownUnder lists the documents on disk inside the directory at abs.
func (ix *Index) markdownUnder(abs string) []string {
	var paths []string
	_ = filepath.WalkDir(abs, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil // unreadable, or already gone again
		}
		if rel, ok := ix.relMarkdownPath(p); ok {
			paths = append(paths, rel)
		}
		return nil
	})
	return paths
}

// applyChange indexes or removes one path depending on whether it still
// exists — event *kinds* are unreliable across editors (vim renames, atomic
// saves), so the filesystem state is what we trust.
func (ix *Index) applyChange(rel string) {
	_, err := ix.Vault.Read(rel)
	switch {
	case err == nil:
		if _, err := ix.IndexFile(rel); err != nil {
			slog.Warn("indexing changed file", "path", rel, "err", err)
		}
	case errors.Is(err, vault.ErrNotFound):
		if err := ix.Remove(rel); err != nil {
			slog.Warn("removing deleted file from index", "path", rel, "err", err)
		}
	default:
		slog.Warn("reading changed file", "path", rel, "err", err)
	}
}

// relMarkdownPath converts an absolute fsnotify path to a vault-relative
// markdown path, filtering out non-markdown and hidden files (editor swap
// files, .quire, temp writes).
func (ix *Index) relMarkdownPath(abs string) (string, bool) {
	rel, err := filepath.Rel(ix.Vault.Dir, abs)
	if err != nil {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if !strings.HasSuffix(rel, ".md") || vault.ValidatePath(rel) != nil {
		return "", false
	}
	return rel, true
}

func watchTree(w *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) && p != root {
			return nil // went while we looked; its parent reports that
		}
		if err != nil || !d.IsDir() {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") && p != root {
			return filepath.SkipDir
		}
		if err := w.Add(p); err != nil && (p == root || !errors.Is(err, fs.ErrNotExist)) {
			return err
		}
		return nil
	})
}
