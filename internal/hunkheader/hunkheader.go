// Package hunkheader parses the header line of a unified diff's hunk.
package hunkheader

import (
	"regexp"
	"strconv"
)

// Header is what a hunk header says: OldCount lines from OldStart became
// NewCount lines from NewStart. When a side's count is 0, its start is the
// line before the hunk, not the first one in it.
type Header struct {
	OldStart, OldCount int
	NewStart, NewCount int

	// Overflow is set when a number doesn't fit an int. It is then
	// math.MaxInt: a caller that needs the real one checks Overflow.
	Overflow bool

	// After is the rest of the line after the closing @@, usually a space
	// and the function the hunk is in. Text without the space isn't git's;
	// Parse leaves it to the caller to refuse it.
	After string
}

// header matches a hunk header, at the start of a line only. It doesn't
// match a combined diff's (`@@@ -a -b +c @@@`), one without its closing @@,
// or one whose spacing differs from git's.
var header = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// Parse reads line as a hunk header, and reports whether it is one. A
// missing count is 1. Parse sees one line, so it can't tell a header from
// hunk content that looks like one; a caller that must counts the hunk's
// lines.
func Parse(line string) (Header, bool) {
	m := header.FindStringSubmatch(line)
	if m == nil {
		return Header{}, false
	}

	h := Header{After: line[len(m[0]):]}
	number := func(s string) int {
		if s == "" {
			return 1
		}

		// Only digits match, so the one error is a number out of range,
		// for which Atoi returns math.MaxInt.
		n, err := strconv.Atoi(s)
		if err != nil {
			h.Overflow = true
		}

		return n
	}

	h.OldStart, h.OldCount = number(m[1]), number(m[2])
	h.NewStart, h.NewCount = number(m[3]), number(m[4])

	return h, true
}
