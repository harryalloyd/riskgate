// Package diff reads the unified diff fragments GitHub returns per file.
package diff

import (
	"regexp"
	"strconv"
	"strings"
)

// Line is one line of a patch. New is its line number in the new version of the
// file, or 0 for a removed line.
type Line struct {
	Op   byte // '+', '-' or ' '
	New  int
	Text string
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

// Parse returns the lines of a patch with their new line numbers.
func Parse(patch string) []Line {
	var lines []Line
	next := 0
	for _, raw := range strings.Split(patch, "\n") {
		if m := hunkHeader.FindStringSubmatch(raw); m != nil {
			next, _ = strconv.Atoi(m[1]) // the pattern only matches digits
			continue
		}
		if next == 0 && len(lines) == 0 || raw == "" {
			continue
		}
		switch raw[0] {
		case '+', ' ':
			lines = append(lines, Line{Op: raw[0], New: next, Text: raw[1:]})
			next++
		case '-':
			lines = append(lines, Line{Op: '-', Text: raw[1:]})
		}
	}
	return lines
}

// Added maps new line numbers to the text of added lines.
func Added(patch string) map[int]string {
	added := map[int]string{}
	for _, l := range Parse(patch) {
		if l.Op == '+' {
			added[l.New] = l.Text
		}
	}
	return added
}

var hunkRanges = regexp.MustCompile(`^@@ -(\S+) \+(\S+) @@(.*)$`)

// Reverse returns the patch that undoes this one: added lines become removed
// lines and the reverse. Within each block of changes, removed lines come
// first, as they do in an ordinary diff.
func Reverse(patch string) string {
	var out, removed, added []string
	flush := func() {
		out = append(append(out, removed...), added...)
		removed, added = nil, nil
	}
	for _, raw := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(raw, "@@"):
			flush()
			out = append(out, hunkRanges.ReplaceAllString(raw, "@@ -$2 +$1 @@$3"))
		case strings.HasPrefix(raw, "+"):
			removed = append(removed, "-"+raw[1:])
		case strings.HasPrefix(raw, "-"):
			added = append(added, "+"+raw[1:])
		case strings.HasPrefix(raw, `\`):
			// "\ No newline at end of file" carries no code.
		default:
			flush()
			out = append(out, raw)
		}
	}
	flush()
	return strings.Join(out, "\n")
}
