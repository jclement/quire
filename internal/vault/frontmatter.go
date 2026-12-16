// Frontmatter handling. The prime rule (DESIGN.md "Fidelity rules"): we never
// round-trip a document through a YAML re-serializer. Reads parse a copy;
// writes edit the raw block line-by-line so key order, comments, and quoting
// styles survive untouched.
package vault

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/goccy/go-yaml"
)

// SplitFrontmatter splits raw into the YAML block (without delimiters) and
// the body. A document has frontmatter only if it starts with a `---` line
// closed by another. Returns ok=false (and body=raw) otherwise.
//
// Files written on Windows (or by an editor set to CRLF) end their lines in
// "\r\n"; the delimiters are matched in the file's own line ending, which
// the opening line decides. Missing this used to make every such document
// look frontmatter-less: share pages published the raw block, private keys
// included, and set_frontmatter stacked a second block on top.
func SplitFrontmatter(raw []byte) (yamlBlock, body []byte, ok bool) {
	nl := []byte(lineEnding(raw))
	delimiter := append([]byte("---"), nl...)
	rest, found := bytes.CutPrefix(raw, delimiter)
	if !found {
		return nil, raw, false
	}
	// The closing delimiter must sit on its own line.
	if after, closed := bytes.CutPrefix(rest, delimiter); closed {
		return nil, after, true // empty frontmatter block
	}
	closing := append(append([]byte{}, nl...), delimiter...) // "\n---\n"
	end := bytes.Index(rest, closing)
	if end < 0 {
		// Closing delimiter at EOF without trailing newline.
		atEOF := append(append([]byte{}, nl...), "---"...)
		if bytes.HasSuffix(rest, atEOF) {
			return rest[:len(rest)-len(atEOF)], nil, true
		}
		return nil, raw, false
	}
	return rest[:end], rest[end+len(closing):], true
}

// lineEnding is the line ending a document's frontmatter is written in:
// "\r\n" when its opening delimiter line ends that way, "\n" otherwise.
func lineEnding(raw []byte) string {
	if bytes.HasPrefix(raw, []byte("---\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// ParseFrontmatter returns the document's frontmatter as a map (nil if none
// or unparseable — broken YAML must never break indexing; the file is just a
// note with odd leading text).
func ParseFrontmatter(raw []byte) map[string]any {
	block, _, ok := SplitFrontmatter(raw)
	if !ok || len(block) == 0 {
		return nil
	}
	var m map[string]any
	if err := yaml.Unmarshal(block, &m); err != nil {
		return nil
	}
	return m
}

// BuildDoc assembles a brand-new document from frontmatter fields and a body.
// Only used at creation time — existing documents are never rebuilt this way.
// fields preserves the given order.
func BuildDoc(fields [][2]string, body string) []byte {
	var b bytes.Buffer
	if len(fields) > 0 {
		b.WriteString("---\n")
		for _, kv := range fields {
			fmt.Fprintf(&b, "%s: %s\n", kv[0], kv[1])
		}
		b.WriteString("---\n")
	}
	b.WriteString(body)
	if !strings.HasSuffix(body, "\n") {
		b.WriteString("\n")
	}
	return b.Bytes()
}

// RemoveFrontmatterKey deletes a top-level key, leaving every other line
// (including comments) untouched. Removing the last key leaves an empty
// block rather than guessing whether the user wants the delimiters gone.
// The file's line ending is kept.
func RemoveFrontmatterKey(raw []byte, key string) []byte {
	block, body, ok := SplitFrontmatter(raw)
	if !ok {
		return raw
	}
	nl := lineEnding(raw)
	lines := strings.Split(string(block), nl)
	var kept []string
	if start, end := keySpan(lines, key); start >= 0 {
		kept = append(append(kept, lines[:start]...), lines[end:]...)
	} else {
		kept = lines
	}
	var b bytes.Buffer
	b.WriteString("---" + nl)
	if joined := strings.Join(kept, nl); strings.TrimSpace(joined) != "" {
		b.WriteString(strings.TrimSuffix(joined, nl))
		b.WriteString(nl)
	}
	b.WriteString("---" + nl)
	b.Write(body)
	return b.Bytes()
}

// SetFrontmatterKey surgically sets a top-level scalar key in the document's
// frontmatter, replacing the key's line if present (preserving everything
// else byte-for-byte) or appending it just before the closing delimiter.
// Documents without frontmatter gain a minimal block. Nested keys are out of
// scope — quire's own schema is flat scalars and inline lists. Lines are
// split and joined in the file's own line ending, so a CRLF file stays CRLF.
func SetFrontmatterKey(raw []byte, key, value string) []byte {
	block, body, ok := SplitFrontmatter(raw)
	newLine := key + ": " + value
	if !ok {
		nl := bodyLineEnding(raw)
		return append([]byte("---"+nl+newLine+nl+"---"+nl), raw...)
	}

	nl := lineEnding(raw)
	lines := strings.Split(string(block), nl)
	if start, end := keySpan(lines, key); start >= 0 {
		lines = append(append(append([]string{}, lines[:start]...), newLine), lines[end:]...)
	} else {
		lines = append(lines, newLine)
	}
	newBlock := strings.Join(lines, nl)

	// Reassemble around the original body bytes.
	var b bytes.Buffer
	b.WriteString("---" + nl)
	b.WriteString(strings.TrimSuffix(newBlock, nl))
	b.WriteString(nl + "---" + nl)
	b.Write(body)
	return b.Bytes()
}

// bodyLineEnding guesses the line ending of a document with no frontmatter
// from its first line, so a block added to a CRLF file matches it.
func bodyLineEnding(raw []byte) string {
	if i := bytes.IndexByte(raw, '\n'); i > 0 && raw[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// keySpan finds the lines a top-level key occupies: its own line plus any
// indented or "- " continuation lines under it (blank lines between them
// included), which is how a YAML block
// list ("aliases:\n  - Fran") is written by hand and by Obsidian. Returns
// [start, end) or (-1, -1) when the key is absent. Replacing only the key's
// own line would orphan the items beneath it and break the whole block.
func keySpan(lines []string, key string) (int, int) {
	prefix := key + ":"
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		// Blank lines belong to the key only when more of its content
		// follows them (a gap in a block list, a paragraph break in a `|`
		// scalar); trailing ones before the next key stay where they are.
		end := i + 1
		for j := i + 1; j < len(lines); j++ {
			if strings.TrimSpace(lines[j]) == "" {
				continue
			}
			if !isContinuation(lines[j]) {
				break
			}
			end = j + 1
		}
		return i, end
	}
	return -1, -1
}

func isContinuation(line string) bool {
	return strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "- ") || line == "-"
}

// FrontmatterPairs walks a frontmatter block as ordered (key, raw value)
// pairs — only top-level scalar or inline-list lines, which is quire's own
// schema. Comments, blank lines and nested structure are skipped. Used to
// copy a template's frontmatter into a new document in the order it was
// written, which a map would lose.
func FrontmatterPairs(block []byte) [][2]string {
	var out [][2]string
	for _, line := range strings.Split(string(block), "\n") {
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		key, value, found := strings.Cut(line, ":")
		if !found || strings.ContainsAny(key, " \t") {
			continue
		}
		out = append(out, [2]string{key, strings.TrimSpace(value)})
	}
	return out
}
