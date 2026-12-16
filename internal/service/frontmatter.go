// Frontmatter editing: the API behind entity linking (put a person in a
// company, attendees on a meeting) and any properties UI. Edits go through
// vault's key-preserving writer, so setting `company:` rewrites exactly that
// line and leaves key order, comments and quoting alone.
package service

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/jclement/quire/internal/vault"
)

// SetFrontmatter applies a set of top-level frontmatter changes to a
// document. A JSON null removes the key. Strings that look like wikilinks
// are quoted so the YAML stays valid; lists are written inline
// (`people: ["[[Sarah Chen]]"]`) because that is what a human writing this
// file by hand would type.
//
// An empty baseSHA means "whatever the file says now": the edit is
// re-applied if another write lands first. A caller that names a hash gets
// the conflict instead, since it is asserting what it last saw.
func (s *Service) SetFrontmatter(path string, values map[string]any, baseSHA string) (Document, error) {
	if baseSHA == "" {
		return reapplying(s, path, func() (Document, error) { return s.setFrontmatter(path, values, "") })
	}
	return s.setFrontmatter(path, values, baseSHA)
}

func (s *Service) setFrontmatter(path string, values map[string]any, baseSHA string) (Document, error) {
	if len(values) == 0 {
		return Document{}, fmt.Errorf("no frontmatter changes given")
	}
	f, err := s.Vault.Read(path)
	if err != nil {
		return Document{}, err
	}
	if baseSHA != "" && f.SHA256 != baseSHA {
		return Document{}, fmt.Errorf("%s: %w", path, vault.ErrConflict)
	}

	if vault.InferType(path) == vault.TypeProject {
		current := vault.ParseFrontmatter(f.Raw)
		if current == nil {
			current = map[string]any{}
		}
		if values, err = s.projectStatusChanges(current, values); err != nil {
			return Document{}, err
		}
	}

	// Keys in a fixed order, so keys new to the file land in the same order
	// every time.
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	content := f.Raw
	for _, key := range keys {
		value := values[key]
		if err := validFrontmatterKey(key); err != nil {
			return Document{}, err
		}
		if value == nil {
			content = vault.RemoveFrontmatterKey(content, key)
			continue
		}
		encoded, err := encodeYAMLValue(value)
		if err != nil {
			return Document{}, fmt.Errorf("frontmatter %q: %w", key, err)
		}
		content = vault.SetFrontmatterKey(content, key, encoded)
	}
	return s.UpdateDocument(path, string(content), f.SHA256)
}

// singularLinkKeys hold one wikilink, not a list — writing `company: [...]`
// would work but reads wrong to a human editing the file in vim, and
// DESIGN.md's schemas define these as scalars.
var singularLinkKeys = map[string]bool{"company": true, "project": true, "owner": true}

// LinkEntity is the convenience behind "add this person to that company":
// it sets or appends a wikilink without duplicating one already there. The
// list is read and rewritten inside one re-derivable edit, so two links
// added at once both land.
func (s *Service) LinkEntity(path, key, target string) (Document, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return Document{}, fmt.Errorf("link target is required")
	}
	return reapplying(s, path, func() (Document, error) {
		f, err := s.Vault.Read(path)
		if err != nil {
			return Document{}, err
		}
		existing := stringsFromFrontmatter(vault.ParseFrontmatter(f.Raw), key)
		if singularLinkKeys[key] {
			return s.setFrontmatter(path, map[string]any{key: wrapWikilink(target)}, f.SHA256)
		}
		for _, item := range existing {
			if strings.EqualFold(unwrapWikilink(item), unwrapWikilink(target)) {
				// Already linked — succeed without rewriting the file.
				return s.GetDocument(path)
			}
		}
		updated := append(existing, wrapWikilink(target))
		list := make([]any, 0, len(updated))
		for _, item := range updated {
			list = append(list, item)
		}
		return s.setFrontmatter(path, map[string]any{key: list}, f.SHA256)
	})
}

// UnlinkEntity removes a wikilink from a list-valued frontmatter key.
func (s *Service) UnlinkEntity(path, key, target string) (Document, error) {
	return reapplying(s, path, func() (Document, error) {
		f, err := s.Vault.Read(path)
		if err != nil {
			return Document{}, err
		}
		var kept []any
		for _, item := range stringsFromFrontmatter(vault.ParseFrontmatter(f.Raw), key) {
			if !strings.EqualFold(unwrapWikilink(item), unwrapWikilink(target)) {
				kept = append(kept, item)
			}
		}
		if len(kept) == 0 {
			return s.setFrontmatter(path, map[string]any{key: nil}, f.SHA256)
		}
		return s.setFrontmatter(path, map[string]any{key: kept}, f.SHA256)
	})
}

// ---- encoding helpers ----

// validFrontmatterKey keeps edits to simple top-level keys; anything with
// YAML structure in it would break the line-oriented writer.
func validFrontmatterKey(key string) error {
	if key == "" || strings.ContainsAny(key, ": \t\n\"'#[]{}") {
		return fmt.Errorf("invalid frontmatter key %q", key)
	}
	return nil
}

// encodeYAMLValue renders a JSON value as the YAML a person would write.
func encodeYAMLValue(value any) (string, error) {
	switch v := value.(type) {
	case string:
		return quoteYAMLString(v), nil
	case bool, float64, int:
		return fmt.Sprint(v), nil
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			str, ok := item.(string)
			if !ok {
				return "", fmt.Errorf("list values must be strings")
			}
			parts = append(parts, quoteYAMLString(str))
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	default:
		// Anything else (nested objects) is out of scope for a line-oriented
		// editor; the caller should write the document directly.
		raw, err := json.Marshal(value)
		if err != nil {
			return "", fmt.Errorf("unsupported value")
		}
		return "", fmt.Errorf("unsupported frontmatter value %s", raw)
	}
}

// quoteYAMLString renders s as a YAML scalar that reads back as exactly s:
// bare when YAML would read it as written, double-quoted with escapes
// otherwise. Values arrive from agents and calendar invites as well as the
// owner, so anything YAML treats specially must be quoted — wikilinks start
// with "[" (a flow sequence), "yes" and "null" are not strings, a leading
// "-" or "?" is a block indicator, and a raw newline would start a new key.
func quoteYAMLString(s string) string {
	if s == "" {
		return `""`
	}
	if !yamlNeedsQuotes(s) {
		return s
	}
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// yamlKeywords are plain scalars YAML 1.1 and 1.2 read as something other
// than a string (compared lower-cased).
var yamlKeywords = map[string]bool{
	"true": true, "false": true, "yes": true, "no": true, "on": true, "off": true,
	"y": true, "n": true, "null": true, "~": true,
}

// yamlNeedsQuotes reports whether s, written bare, would not read back as
// the string s.
func yamlNeedsQuotes(s string) bool {
	if strings.ContainsAny(s, `:[]{}#,&*!|>'"%@\`+"`") ||
		strings.HasPrefix(s, " ") || strings.HasSuffix(s, " ") ||
		strings.HasPrefix(s, "-") || strings.HasPrefix(s, "?") {
		return true
	}
	if yamlKeywords[strings.ToLower(s)] {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func wrapWikilink(target string) string {
	if strings.HasPrefix(target, "[[") {
		return target
	}
	return "[[" + target + "]]"
}

func unwrapWikilink(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "[[")
	s = strings.TrimSuffix(s, "]]")
	if target, _, found := strings.Cut(s, "|"); found {
		return strings.TrimSpace(target)
	}
	return s
}

// stringsFromFrontmatter reads a frontmatter value as a list of strings,
// tolerating a bare scalar (`company: "[[Acme]]"`).
func stringsFromFrontmatter(fm map[string]any, key string) []string {
	if fm == nil {
		return nil
	}
	switch v := fm[key].(type) {
	case string:
		return []string{v}
	case []any:
		var out []string
		for _, item := range v {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}
