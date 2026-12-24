package redact

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

// position is where a line of a diff or a prompt is.
type position struct {
	// file is the file named by the last header or heading before the
	// line, or on it; empty if there is none. The line may be past the
	// file's end: see inFile.
	file string
	// inFile is set when the line's format says it's part of file: a line
	// of a hunk, or a numbered line of an excerpt.
	inFile bool
	// boundary is set on a line that starts a file or a hunk.
	boundary bool
	// added is the line's number in the new version of file, if it's a
	// line a diff adds; 0 otherwise.
	added int
}

// path returns the file the line is certainly part of, or "".
func (p position) path() string {
	if !p.inFile {
		return ""
	}

	return p.file
}

var (
	// numberedLineRE matches a line that prompt.NumberDiffLines numbered,
	// and removedLineRE one it didn't, as it's removed.
	numberedLineRE = regexp.MustCompile(`^ *\d+ (?:[+ ]|\r?$)`)
	removedLineRE  = regexp.MustCompile(`^ {7}-`)
	// excerptLineRE matches a line of a file's excerpt or of related code,
	// and excerptGapRE what the check writes between them.
	excerptLineRE = regexp.MustCompile(`^\d+\t`)
	excerptGapRE  = regexp.MustCompile(`^(?:|\.\.\.|\(\d+ lines; .*\))$`)
	// headingRangeRE matches the end of a heading of related code,
	// "path:start-end (label)".
	headingRangeRE = regexp.MustCompile(`:\d+-\d+ \(.*\)$`)
)

// isNoNewline reports whether l is the line git writes after a last line that
// has no newline. In a diff piped to Bark, it may end with a carriage return.
func isNoNewline(l string) bool {
	return strings.TrimSuffix(l, "\r") == `\ No newline at end of file`
}

// positions returns the position of each of lines. A diff's lines may be
// numbered or not. A header counts only outside a hunk, and a heading only
// as Bark writes one, so neither a file's content nor most prose is taken
// for one. Prose that has the exact format of a diff or an excerpt can't be
// told from it, nor can a list ("- x") after a hunk that was cut, with no
// marker, before its last old line.
func positions(lines []string) []position {
	out := make([]position, len(lines))

	var file string
	// excerpt is set from a heading that names file to the end of the
	// numbered lines under it, or to a hunk.
	var excerpt bool
	var h hunk
	for i, l := range lines {
		p := &out[i]

		if header, ok := hunkheader.Parse(l); ok {
			h, excerpt = newHunk(header, lines[i+1:]), false
			// The text after its closing @@ is a line of the file.
			*p = position{file: file, inFile: true, boundary: true}
			continue
		}

		if added, ok := h.next(l); ok {
			*p = position{file: file, inFile: true, added: added}
			continue
		}

		if f, ok := fileHeader(l); ok {
			file, excerpt, p.boundary = f, false, true
		} else if f, ok := fileHeading(lines, i); ok {
			file, excerpt, p.boundary = f, true, true
		} else {
			p.inFile = excerpt && excerptLineRE.MatchString(l)
			excerpt = p.inFile || excerpt && excerptGapRE.MatchString(l)
		}
		p.file = file
	}

	return out
}

// hunk is what's left of a hunk being read. The zero hunk has ended.
type hunk struct {
	newLine          int
	oldLeft, newLeft int
	numbered         bool
}

// newHunk returns the hunk that header starts; rest is the lines after it.
func newHunk(header hunkheader.Header, rest []string) hunk {
	h := hunk{newLine: header.NewStart, oldLeft: header.OldCount, newLeft: header.NewCount}

	// A numbered diff's removed line looks like a context line of an
	// unnumbered one ("       - x" in YAML), so the first line of the new
	// version decides.
	for _, l := range rest {
		if isNoNewline(l) {
			// Never numbered.
			continue
		}
		if !removedLineRE.MatchString(l) {
			h.numbered = strings.HasPrefix(l, fmt.Sprintf("%6d ", h.newLine))
			break
		}
		if h.newLeft == 0 {
			h.numbered = true
			break
		}
	}

	return h
}

// next reads l as the hunk's next line. It returns the line's number if the
// hunk adds it, or 0, and whether l is in the hunk. A line that isn't ends
// the hunk, whatever its header's counts said: the diff was cut.
func (h *hunk) next(l string) (int, bool) {
	if isNoNewline(l) && h.newLine > 0 {
		// Git can write it after the hunk's counts are used up.
		return 0, true
	}

	var removed, added, context bool
	if h.numbered {
		removed = removedLineRE.MatchString(l)
		if numberedLineRE.MatchString(l) {
			_, code, _ := strings.Cut(strings.TrimLeft(l, " "), " ")
			added = strings.HasPrefix(code, "+")
			context = !added
		}
	} else {
		removed = strings.HasPrefix(l, "-")
		added = strings.HasPrefix(l, "+")
		// Some tools strip the space from blank context lines.
		context = strings.HasPrefix(l, " ") || strings.TrimSuffix(l, "\r") == ""
	}

	switch {
	case removed && h.oldLeft > 0:
		h.oldLeft--
		return 0, true
	case added && h.newLeft > 0:
		n := h.newLine
		h.newLine++
		h.newLeft--
		return n, true
	case context && h.oldLeft > 0 && h.newLeft > 0:
		h.newLine++
		h.oldLeft--
		h.newLeft--
		return 0, true
	}

	*h = hunk{}
	return 0, false
}

// fileHeader returns the file a line of a diff's file header names, and
// whether it is one. Only a line outside a hunk can be.
func fileHeader(l string) (string, bool) {
	// A diff piped to Bark may have had its line endings changed.
	l = strings.TrimSuffix(l, "\r")

	switch {
	case strings.HasPrefix(l, "+++ "):
		return diffs.NewFilePath(l), true
	case strings.HasPrefix(l, "diff --git "):
		if i := strings.LastIndex(l, " b/"); i >= 0 {
			return l[i+3:], true
		}
		return "", true
	}

	return "", false
}

// fileHeading returns the file that lines[i] heads, and whether it's a
// heading as Bark writes one over code: "### path", "### path (label)",
// "### path:start-end (label)" or "### File: path", after a blank line and
// before a blank line or a code fence. A Markdown heading in prose can look
// the same.
func fileHeading(lines []string, i int) (string, bool) {
	heading, ok := strings.CutPrefix(lines[i], "### ")
	if !ok || i > 0 && lines[i-1] != "" {
		return "", false
	}
	if i+1 >= len(lines) || lines[i+1] != "" && !strings.HasPrefix(lines[i+1], "```") {
		return "", false
	}

	if f, ok := strings.CutPrefix(heading, "File: "); ok {
		return f, true
	}
	if loc := headingRangeRE.FindStringIndex(heading); loc != nil {
		return heading[:loc[0]], true
	}
	if strings.HasSuffix(heading, ")") {
		heading, _, _ = strings.Cut(heading, " (")
	}

	return heading, true
}
