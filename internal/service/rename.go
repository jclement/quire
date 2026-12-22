// Rename: moving a document is a UI operation that keeps the link graph
// intact. Links that referenced the old filename/path are rewritten in the
// documents that hold them (each edited surgically, wikilink targets only);
// links by title or alias survive a move untouched and are left alone.
package service

import (
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/jclement/quire/internal/markdown"
	"github.com/jclement/quire/internal/vault"
)

// RenameDocument moves oldPath to newPath. With rewriteLinks, inbound
// wikilinks that referenced the old filename or path are re-pointed at the
// new filename. The set of affected documents is the old path's backlinks —
// callers can show those to the user before committing.
func (s *Service) RenameDocument(oldPath, newPath string, rewriteLinks bool) (RenameResult, error) {
	if err := vault.ValidatePath(newPath); err != nil {
		return RenameResult{}, err
	}
	// Checked up front, not left to the write and delete below: refusing
	// half-way would leave the file copied but not moved.
	for _, p := range []string{oldPath, newPath} {
		if err := s.checkWritable(p); err != nil {
			return RenameResult{}, err
		}
	}
	if !strings.HasSuffix(newPath, ".md") {
		return RenameResult{}, fmt.Errorf("new path must end in .md")
	}
	if s.Vault.Exists(newPath) {
		return RenameResult{}, fmt.Errorf("%s already exists: %w", newPath, vault.ErrConflict)
	}
	old, err := s.Vault.Read(oldPath)
	if err != nil {
		return RenameResult{}, err
	}

	// Names that stop resolving once the file moves: the path- and
	// filename-shaped references, MINUS every name the document still
	// answers to afterwards (title, slug, aliases, the new filename). A file
	// created from its title has stem == slug(title), and links written as
	// [[that-name]] keep resolving via the title — rewriting them would be
	// churn.
	oldStem := strings.TrimSuffix(path.Base(oldPath), ".md")
	newStem := strings.TrimSuffix(path.Base(newPath), ".md")

	surviving := map[string]bool{
		strings.ToLower(newPath):                            true,
		strings.ToLower(strings.TrimSuffix(newPath, ".md")): true,
		strings.ToLower(newStem):                            true,
	}
	scanned := markdown.Scan(oldPath, old.Raw)
	if scanned.Title != "" {
		surviving[strings.ToLower(scanned.Title)] = true
		surviving[vault.Slugify(scanned.Title)] = true
	}
	if fm := vault.ParseFrontmatter(old.Raw); fm != nil {
		if aliases, ok := fm["aliases"].([]any); ok {
			for _, a := range aliases {
				if name, ok := a.(string); ok {
					surviving[strings.ToLower(strings.TrimSpace(name))] = true
				}
			}
		}
	}

	dying := map[string]bool{}
	for _, name := range []string{oldPath, strings.TrimSuffix(oldPath, ".md"), oldStem} {
		if lower := strings.ToLower(name); !surviving[lower] {
			dying[lower] = true
		}
	}

	// Move first, then repair inbound links, then drop the old file — so a
	// crash mid-rename leaves both files rather than neither, and the new
	// file is written from the content as it is now, its links to itself
	// already re-pointed.
	var rewritten []string
	content := old.Raw
	if rewriteLinks {
		if moved, changed := retargetLinks(oldPath, old.Raw, dying, newStem); changed {
			content = []byte(moved)
			rewritten = append(rewritten, newPath)
		}
	}
	backlinks, err := s.Index.Backlinks(oldPath)
	if err != nil {
		return RenameResult{}, err
	}
	if _, err := s.vaultWrite(newPath, content, ""); err != nil {
		return RenameResult{}, err
	}
	if _, err := s.Index.IndexFile(newPath); err != nil {
		return RenameResult{}, err
	}

	if rewriteLinks {
		for _, src := range backlinks {
			if src.Path == oldPath {
				continue // moved above, with the file
			}
			if s.checkWritable(src.Path) != nil {
				// A delegated caller may move a note the owner's guidance
				// links to, but not rewrite the guidance; the link there
				// is left for the owner to repair.
				continue
			}
			changed, err := s.rewriteLinksIn(src.Path, dying, newStem)
			if err != nil {
				return RenameResult{}, fmt.Errorf("rewriting links in %s: %w", src.Path, err)
			}
			if changed {
				rewritten = append(rewritten, src.Path)
			}
		}
	}

	// Before the old file goes: once it has, the watcher may report it gone at
	// any moment, which revokes the share links still there.
	if s.Renamed != nil {
		s.Renamed(oldPath, newPath)
	}
	// Only the content the move copied may be deleted: an edit saved into
	// the old path since then exists nowhere else.
	if err := s.vaultDeleteIfUnchanged(oldPath, old.SHA256); err != nil {
		if s.Renamed != nil {
			s.Renamed(newPath, oldPath)
		}
		if errors.Is(err, vault.ErrConflict) {
			return RenameResult{}, fmt.Errorf("%s was edited during the move, so it was kept alongside %s — copy the edit across and delete it: %w",
				oldPath, newPath, err)
		}
		return RenameResult{}, err
	}
	if err := s.Index.Remove(oldPath); err != nil {
		return RenameResult{}, err
	}

	doc, err := s.GetDocument(newPath)
	if err != nil {
		return RenameResult{}, err
	}
	if rewritten == nil {
		rewritten = []string{}
	}
	return RenameResult{Document: doc, Rewritten: rewritten}, nil
}

// rewriteLinksIn re-targets matching wikilinks in one document, preserving
// aliases and every other byte. Returns whether anything changed. The edit
// is re-derived from the file, so it is re-applied if another write lands
// first.
func (s *Service) rewriteLinksIn(docPath string, dying map[string]bool, newTarget string) (bool, error) {
	return reapplying(s, docPath, func() (bool, error) {
		f, err := s.Vault.Read(docPath)
		if err != nil {
			return false, err
		}
		content, changed := retargetLinks(docPath, f.Raw, dying, newTarget)
		if !changed {
			return false, nil
		}
		if _, err := s.UpdateDocument(docPath, content, f.SHA256); err != nil {
			return false, err
		}
		return true, nil
	})
}

// retargetLinks rewrites raw's wikilinks to any dying name so they point at
// newTarget, returning the new content and whether anything changed.
func retargetLinks(docPath string, raw []byte, dying map[string]bool, newTarget string) (string, bool) {
	scanned := markdown.Scan(docPath, raw)
	content := string(raw)
	changed := false
	for _, link := range scanned.Links {
		if !dying[strings.ToLower(strings.TrimSpace(link.Raw))] {
			continue
		}
		oldRef := "[[" + link.Raw
		newRef := "[[" + newTarget
		if link.Display != "" {
			// Alias kept: [[old|Alias]] → [[new|Alias]].
			oldRef += "|" + link.Display
			newRef += "|" + link.Display
		} else if link.Raw != newTarget {
			// Preserve what the reader saw: the old name becomes the alias.
			newRef += "|" + link.Raw
		}
		oldRef += "]]"
		newRef += "]]"
		if strings.Contains(content, oldRef) {
			content = strings.ReplaceAll(content, oldRef, newRef)
			changed = true
		}
	}
	return content, changed
}
