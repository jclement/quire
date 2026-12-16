// Finding a heading by name in raw markdown, for the writers that add to a
// named section (append_to_document, quick capture). Both must agree on
// what a heading is: a line inside a fenced code block is code, not a
// heading, and a "#tag" at the start of a line is a tag.
package service

import "strings"

// maxHeadingLevel is the deepest ATX heading CommonMark recognises.
const maxHeadingLevel = 6

// atxHeading reports whether line is an ATX heading ("## Action Items"),
// returning its level and its text with surrounding spaces and any closing
// hashes removed. "#tag" (no space after the hashes) is not a heading.
func atxHeading(line string) (level int, title string, ok bool) {
	level = len(line) - len(strings.TrimLeft(line, "#"))
	if level == 0 || level > maxHeadingLevel {
		return 0, "", false
	}
	rest := line[level:]
	if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
		return 0, "", false
	}
	title = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(rest), "#"))
	return level, title, true
}

// isFenceLine reports whether line opens or closes a fenced code block.
// Callers toggle on it, as the scanner and the vision backfill do.
func isFenceLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

// headingLines returns, for each line, its heading level, or 0 when the
// line is not a heading (including every line inside a fenced block).
func headingLines(lines []string) []int {
	levels := make([]int, len(lines))
	inFence := false
	for i, line := range lines {
		if isFenceLine(line) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if level, _, ok := atxHeading(line); ok {
			levels[i] = level
		}
	}
	return levels
}
