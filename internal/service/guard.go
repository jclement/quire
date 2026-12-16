// Write guard: paths only the owner in person may change. Every vault write
// and delete the service makes goes through the helpers here, so the rule
// is enforced once — beneath REST, MCP and every route that can reach a
// file indirectly (a task toggle, a link rewrite during a rename) — rather
// than at each entry point, where a new route would silently reopen it.
//
// The service has no request context of its own, so the restriction rides
// on a per-request view: handlers acting for a delegated principal (an API
// token, an OAuth client) call RestrictedToVault, which returns a shallow
// copy that refuses guarded paths. The owner's own requests use the
// unrestricted service.
package service

import (
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/jclement/quire/internal/vault"
)

// ErrOwnerOnly is returned when a delegated caller tries to change a path
// only the owner may. Callers map it to 403.
var ErrOwnerOnly = fmt.Errorf("only the owner signed in with a passkey may change %s "+
	"— it is appended to every agent's instructions. Edit it in the quire web UI under Settings", GuidancePath)

// RestrictedToVault returns a view of s for a delegated caller: it shares
// every dependency (vault, index, locks) with s but refuses to write, rename
// or delete owner-only paths.
func (s *Service) RestrictedToVault() *Service {
	view := *s
	view.restricted = true
	return &view
}

// IsOwnerOnlyPath reports whether rel is a path only the owner may change.
// The comparison ignores case because the vault usually sits on a
// case-insensitive filesystem (APFS), where "agents.md" IS the guidance.
func IsOwnerOnlyPath(rel string) bool {
	return strings.EqualFold(path.Clean(rel), GuidancePath)
}

// checkWritable refuses an owner-only path on a restricted view.
func (s *Service) checkWritable(rel string) error {
	if s.restricted && IsOwnerOnlyPath(rel) {
		return ErrOwnerOnly
	}
	return nil
}

// ---- Guarded vault operations ----
// These are the only way service code writes or deletes vault files.

func (s *Service) vaultWrite(rel string, content []byte, baseSHA string) (vault.File, error) {
	if err := s.checkWritable(rel); err != nil {
		return vault.File{}, err
	}
	return s.Vault.Write(rel, content, baseSHA)
}

func (s *Service) vaultWriteKeepingModTime(rel string, content []byte, baseSHA string, modTime time.Time) (vault.File, error) {
	if err := s.checkWritable(rel); err != nil {
		return vault.File{}, err
	}
	return s.Vault.WriteKeepingModTime(rel, content, baseSHA, modTime)
}

func (s *Service) vaultDelete(rel string) error {
	if err := s.checkWritable(rel); err != nil {
		return err
	}
	return s.Vault.Delete(rel)
}

func (s *Service) vaultDeleteIfUnchanged(rel, baseSHA string) error {
	if err := s.checkWritable(rel); err != nil {
		return err
	}
	return s.Vault.DeleteIfUnchanged(rel, baseSHA)
}
