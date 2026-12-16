// Package vault is the only package that reads or writes the user's files.
// Everything here obeys the fidelity rules in DESIGN.md: atomic writes,
// compare-and-swap on content hash, and never touching bytes an operation
// didn't semantically change.
//
// Every file operation goes through an os.Root on the vault directory, so
// it cannot leave the vault: ValidatePath stops "../" in a path, and the
// root stops a symlink inside the vault (from a git pull, an unpacked
// archive, a sync tool) that points outside it. Symlinks that stay inside
// the vault keep working.
package vault

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Vault provides access to the markdown tree rooted at Dir.
type Vault struct {
	Dir string
	// writes serialises Write and Delete per path. Without it the hash
	// check and the rename were separate steps, two writers holding the
	// same base could both pass, and the second silently clobbered the
	// first.
	writes PathLocks

	// root confines file operations to Dir; opened on first use (see
	// fsRoot), so a Vault built as a literal works too.
	rootOnce sync.Once
	root     *os.Root
	rootErr  error
}

// fsRoot returns the os.Root every file operation goes through.
func (v *Vault) fsRoot() (*os.Root, error) {
	v.rootOnce.Do(func() {
		v.root, v.rootErr = os.OpenRoot(v.Dir)
		if v.rootErr != nil {
			v.rootErr = fmt.Errorf("opening vault %s: %w", v.Dir, v.rootErr)
		}
	})
	return v.root, v.rootErr
}

// rootPath converts a validated vault-relative path to the form os.Root
// takes (the OS separator).
func rootPath(rel string) string { return filepath.FromSlash(rel) }

// File is a raw vault file plus the metadata every caller needs.
type File struct {
	Path    string // vault-relative, forward slashes
	Raw     []byte
	SHA256  string
	ModTime time.Time
}

// ErrConflict is returned by Write when the on-disk content no longer matches
// the caller's base hash — someone (an editor, git pull, another tab) changed
// the file underneath them.
var ErrConflict = errors.New("file changed on disk")

// ErrNotFound is returned when a vault path does not exist.
var ErrNotFound = errors.New("not found")

// New returns a Vault rooted at dir, creating the standard entity directories
// so type inference and new-document placement always have a home.
func New(dir string) (*Vault, error) {
	for _, sub := range []string{"notes", "people", "companies", "projects", "meetings", "daily", "attachments"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, fmt.Errorf("creating vault dir %s: %w", sub, err)
		}
	}
	return &Vault{Dir: dir}, nil
}

// Read returns the file at the vault-relative path.
func (v *Vault) Read(rel string) (File, error) {
	if err := ValidatePath(rel); err != nil {
		return File{}, err
	}
	root, err := v.fsRoot()
	if err != nil {
		return File{}, err
	}
	raw, err := root.ReadFile(rootPath(rel))
	if errors.Is(err, fs.ErrNotExist) {
		return File{}, fmt.Errorf("%s: %w", rel, ErrNotFound)
	}
	if err != nil {
		return File{}, fmt.Errorf("reading %s: %w", rel, err)
	}
	info, err := root.Stat(rootPath(rel))
	if err != nil {
		return File{}, fmt.Errorf("stat %s: %w", rel, err)
	}
	return File{Path: rel, Raw: raw, SHA256: HashBytes(raw), ModTime: info.ModTime()}, nil
}

// Write atomically replaces the file at rel with content, but only if the
// current on-disk hash matches baseSHA (compare-and-swap). baseSHA "" means
// the caller expects to create a new file; if one already exists that is a
// conflict too. Returns the new file state.
func (v *Vault) Write(rel string, content []byte, baseSHA string) (File, error) {
	if err := ValidatePath(rel); err != nil {
		return File{}, err
	}
	defer v.writes.Lock(rel)()
	return v.writeLocked(rel, content, baseSHA)
}

// writeLocked is Write's body; the caller holds rel's lock.
func (v *Vault) writeLocked(rel string, content []byte, baseSHA string) (File, error) {
	current, err := v.Read(rel)
	switch {
	case err == nil:
		if current.SHA256 != baseSHA {
			return File{}, fmt.Errorf("%s: %w", rel, ErrConflict)
		}
	case errors.Is(err, ErrNotFound):
		if baseSHA != "" {
			return File{}, fmt.Errorf("%s: %w", rel, ErrConflict)
		}
	default:
		return File{}, err
	}
	if err := v.writeAtomic(rel, content); err != nil {
		return File{}, err
	}
	return v.Read(rel)
}

// WriteKeepingModTime is Write for maintenance rewrites: the content changes
// but the file keeps modTime, so nothing that sorts or windows by
// modification — recent documents, the weekly review's "touched" — mistakes
// the rewrite for real work on the note.
func (v *Vault) WriteKeepingModTime(rel string, content []byte, baseSHA string, modTime time.Time) (File, error) {
	if err := ValidatePath(rel); err != nil {
		return File{}, err
	}
	defer v.writes.Lock(rel)()
	if _, err := v.writeLocked(rel, content, baseSHA); err != nil {
		return File{}, err
	}
	root, err := v.fsRoot()
	if err != nil {
		return File{}, err
	}
	if err := root.Chtimes(rootPath(rel), time.Now(), modTime); err != nil {
		return File{}, fmt.Errorf("restoring modified time of %s: %w", rel, err)
	}
	return v.Read(rel)
}

// writeAtomic writes via a same-directory temp file + fsync + rename, so a
// crash never leaves a half-written document and the rename stays atomic
// (cross-device renames aren't).
func (v *Vault) writeAtomic(rel string, content []byte) error {
	root, err := v.fsRoot()
	if err != nil {
		return err
	}
	dir := path.Dir(rel)
	if err := root.MkdirAll(rootPath(dir), 0o755); err != nil {
		return fmt.Errorf("creating parent of %s: %w", rel, err)
	}
	tmp, tmpName, err := createTemp(root, dir)
	if err != nil {
		return fmt.Errorf("temp file for %s: %w", rel, err)
	}
	defer root.Remove(tmpName) // no-op after successful rename

	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return fmt.Errorf("writing %s: %w", rel, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("fsync %s: %w", rel, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("closing temp for %s: %w", rel, err)
	}
	if err := root.Rename(tmpName, rootPath(rel)); err != nil {
		return fmt.Errorf("renaming into %s: %w", rel, err)
	}
	return nil
}

// createTemp is os.CreateTemp inside root: a new, exclusively created
// ".quire-write-*" file in dir (a dotfile, so the watcher and walkers skip
// it). Mode 0600, as os.CreateTemp made them.
func createTemp(root *os.Root, dir string) (*os.File, string, error) {
	for range 10 {
		suffix := make([]byte, 8)
		if _, err := rand.Read(suffix); err != nil {
			return nil, "", err
		}
		name := rootPath(path.Join(dir, ".quire-write-"+hex.EncodeToString(suffix)))
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, name, err
	}
	return nil, "", fmt.Errorf("could not create a unique temp file in %s", dir)
}

// Delete removes the file at rel.
func (v *Vault) Delete(rel string) error {
	if err := ValidatePath(rel); err != nil {
		return err
	}
	defer v.writes.Lock(rel)()
	return v.deleteLocked(rel)
}

// DeleteIfUnchanged removes the file at rel only if its content still hashes
// to baseSHA (ErrConflict otherwise) — the delete half of a move, which must
// not drop an edit that landed after the move read the file.
func (v *Vault) DeleteIfUnchanged(rel, baseSHA string) error {
	if err := ValidatePath(rel); err != nil {
		return err
	}
	defer v.writes.Lock(rel)()
	current, err := v.Read(rel)
	if err != nil {
		return err
	}
	if current.SHA256 != baseSHA {
		return fmt.Errorf("%s: %w", rel, ErrConflict)
	}
	return v.deleteLocked(rel)
}

// deleteLocked is Delete's body; the caller holds rel's lock.
func (v *Vault) deleteLocked(rel string) error {
	root, err := v.fsRoot()
	if err != nil {
		return err
	}
	if err := root.Remove(rootPath(rel)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s: %w", rel, ErrNotFound)
		}
		return fmt.Errorf("deleting %s: %w", rel, err)
	}
	return nil
}

// WalkMarkdown calls fn for every .md file in the vault (vault-relative path
// plus os.FileInfo), skipping dotfiles and dot-directories.
func (v *Vault) WalkMarkdown(fn func(rel string, info fs.FileInfo) error) error {
	return filepath.WalkDir(v.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") && p != v.Dir {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(name, ".md") {
			return nil
		}
		rel, err := filepath.Rel(v.Dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel), info)
	})
}

// Exists reports whether rel exists in the vault.
func (v *Vault) Exists(rel string) bool {
	if err := ValidatePath(rel); err != nil {
		return false
	}
	root, err := v.fsRoot()
	if err != nil {
		return false
	}
	_, err = root.Stat(rootPath(rel))
	return err == nil
}

// HashBytes returns the hex sha256 used as the vault's content hash.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
