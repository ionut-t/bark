// Package diffs reads a unified diff's headers: the files it changes and
// moves, its added lines, and which paths are tests.
//
// The package reads diffs by hand. ChangedFiles, AddedLines, MovedFiles and
// BinaryFiles all walk them through sections, so they agree on where a file
// and a hunk start and end. What the walker does not cover:
//   - combined diffs (`diff --cc`, `@@@ ... @@@` hunks): their lines are not
//     credited to any file, and a file whose hunk header does not parse
//     gets no more added lines. In a plain diff without `diff` lines
//     between files, the files after it are left out too: nothing marks
//     where the next file starts;
//   - a `diff --git a/X b/Y` line is split into a path only when that is
//     certain: equal a/ and b/ halves, both quoted or neither. Otherwise
//     the path has to come from a `+++` or `rename to` / `copy to` header,
//     and a file with none of them is left out;
//   - a plain diff's "Binary files x and y differ" is left out: diff prints
//     it only for content with NUL bytes, UTF-16 included, and Bark can't
//     read a dependency file like that;
//   - a plain diff made with -N can't tell a deleted file from an emptied
//     one, so the file's path stays;
//   - a plain diff's `+++` path loses a trailing timestamp, and a leading b/
//     as git's does, but keeps every other prefix: a new/ directory stays.
package diffs

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/gitpath"
	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

// NewFilePath extracts the new-side path from a `+++ ` diff header line.
// It handles git-quoted paths (`+++ "b/caf\303\251.go"`) and paths containing
// spaces, which git ends with a tab. The path ends at the first tab: git
// quotes a path that holds one, and `diff -u` puts a timestamp after it.
// Only a b/ prefix is stripped. Returns "" for `+++ /dev/null` (deleted
// file) or unparsable lines.
func NewFilePath(line string) string {
	p, _, _ := strings.Cut(strings.TrimPrefix(line, "+++ "), "\t")
	if p == "/dev/null" {
		return ""
	}

	return strings.TrimPrefix(unquote(p), "b/")
}

// unquote is gitpath.Unquote for the headers read here, where a path that
// can't be decoded is one the diff doesn't give: "".
func unquote(p string) string {
	u, _ := gitpath.Unquote(p)

	return u
}

// ChangedFiles returns the new-side paths the diff touches, including files
// with no text hunk: pure renames and copies, mode-only changes and binary
// changes. Deleted files are left out.
func ChangedFiles(diff string) map[string]bool {
	out := map[string]bool{}
	for _, s := range sections(diff) {
		if p := s.newPath(); p != "" {
			out[p] = true
		}
	}

	return out
}

// AddedLines returns the new-side numbers of the added lines per file,
// including files the diff adds.
func AddedLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	for _, s := range sections(diff) {
		p := s.newPath()
		if p == "" || len(s.added) == 0 {
			continue
		}

		if out[p] == nil {
			out[p] = map[int]bool{}
		}
		for _, n := range s.added {
			out[p][n] = true
		}
	}

	return out
}

// IsTestPath reports whether p is a test file or sits inside a conventional
// test directory (test/, tests/, __tests__/). Used for prod-over-test ranking.
func IsTestPath(p string) bool {
	p = strings.ToLower(p)
	return IsTestBase(path.Base(p)) || HasDir(p, "__tests__", "test", "tests")
}

func IsTestBase(base string) bool {
	return strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(strings.TrimSuffix(base, path.Ext(base)), "_test") ||
		strings.Contains(base, ".test.") || strings.Contains(base, ".spec.")
}

func HasDir(p string, names ...string) bool {
	dir := path.Dir(p)
	if dir == "." {
		return false
	}

	for seg := range strings.SplitSeq(dir, "/") {
		if slices.Contains(names, seg) {
			return true
		}
	}

	return false
}

// Move is a file the diff renames or copies.
type Move struct {
	From, To string
	Copy     bool
}

// MovedFiles returns the files the diff renames or copies, from git's
// extended headers ("rename from <path>", "copy to <path>"), whose paths
// git may quote.
func MovedFiles(diff string) []Move {
	var out []Move
	for _, s := range sections(diff) {
		out = append(out, s.moves...)
	}

	return out
}

// BinaryFiles returns the files whose change the diff gives without its
// lines, as git does for a binary file or one marked -diff in
// .gitattributes; both paths of a renamed one, and a copy's new one.
func BinaryFiles(diff string) []string {
	var out []string
	for _, s := range sections(diff) {
		switch {
		case !s.binary:
		case len(s.moves) > 0:
			for _, mv := range s.moves {
				if !mv.Copy {
					out = append(out, mv.From)
				}
				out = append(out, mv.To)
			}
		case s.gitPath != "":
			out = append(out, s.gitPath)
		}
	}

	return out
}

// parseHunk reads a hunk header as hunkheader.Parse does, but refuses one
// with a number out of range or text right after its closing @@: the lines
// of such a hunk are credited to no line number.
func parseHunk(l string) (hunkheader.Header, bool) {
	h, ok := hunkheader.Parse(l)
	if !ok || h.Overflow || h.After != "" && !strings.HasPrefix(h.After, " ") {
		return hunkheader.Header{}, false
	}

	return h, true
}

// section is one file's part of a diff: its headers and its hunks.
type section struct {
	// path is the new-side path from a +++ header or a rename/copy "to"
	// header; hasPath is set when such a header was seen, even if it gave
	// no usable path.
	path    string
	hasPath bool

	// gitPath is the path of a `diff --git` line whose split is certain,
	// or of a `diff --cc` line.
	gitPath string

	deleted bool
	sawHunk bool
	sawPlus bool

	// binary is a section that says the file differs, not how.
	binary bool

	// combined is a `diff --cc` or `diff --combined` section, whose lines
	// are not credited.
	combined bool

	added []int
	moves []Move

	from   string
	copied bool
}

// newPath returns the section's new-side path, or "" for a deleted file or
// one whose path isn't known for certain.
func (s *section) newPath() string {
	switch {
	case s.deleted:
		return ""
	case s.hasPath:
		return s.path
	}

	return s.gitPath
}

// gitLinePath returns the path of a `diff --git` line when the split is
// certain, and "" otherwise. Without rename or copy headers git's two paths
// are the same, so equal halves prove where the line splits.
func gitLinePath(rest string) string {
	if strings.HasPrefix(rest, "\"") {
		return quotedGitLinePath(rest)
	}

	if strings.ContainsAny(rest, "\"\t\\") || !strings.HasPrefix(rest, "a/") {
		return ""
	}

	n := (len(rest) - len("a/ b/")) / 2
	if n <= 0 || len(rest) != 2*n+len("a/ b/") {
		return ""
	}

	x := rest[len("a/") : len("a/")+n]
	if rest != "a/"+x+" b/"+x {
		return ""
	}

	return x
}

// quotedGitLinePath handles a `diff --git "a/X" "b/X"` line with both halves
// quoted: one quoted string, one space, and one quoted string that is the
// rest of the line.
func quotedGitLinePath(rest string) string {
	first, err := strconv.QuotedPrefix(rest)
	if err != nil || !strings.HasPrefix(rest[len(first):], " ") {
		return ""
	}

	second := rest[len(first)+1:]
	if q, err := strconv.QuotedPrefix(second); err != nil || q != second {
		return ""
	}

	a, b := unquote(first), unquote(second)
	x, ok := strings.CutPrefix(a, "a/")
	y, ok2 := strings.CutPrefix(b, "b/")
	if !ok || !ok2 || x != y || x == "" {
		return ""
	}

	return x
}

// sections splits a diff into its file sections. A hunk ends when its old
// and new line counts run out, so the headers of the next file of a plain
// multi-file diff (no `diff --git` lines) are read as headers.
func sections(diff string) []*section {
	var out []*section
	var cur *section

	var newLine, oldLeft, newLeft int
	lost := false

	for l := range strings.SplitSeq(diff, "\n") {
		l = strings.TrimSuffix(l, "\r")

		if oldLeft > 0 || newLeft > 0 {
			switch {
			case strings.HasPrefix(l, "\\"):
				continue
			case strings.HasPrefix(l, "+") && newLeft > 0:
				cur.added = append(cur.added, newLine)
				newLine++
				newLeft--

				continue
			case strings.HasPrefix(l, "-") && oldLeft > 0:
				oldLeft--

				continue
			case (strings.HasPrefix(l, " ") || l == "") && oldLeft > 0 && newLeft > 0:
				newLine++
				oldLeft--
				newLeft--

				continue
			}

			// The counts promised more lines than the diff has.
			oldLeft, newLeft = 0, 0
		}

		if lost {
			// Start again at the next diff line: `diff --git`, `diff --cc`
			// or a plain diff's `diff -ruN old new`.
			if !strings.HasPrefix(l, "diff ") {
				continue
			}
			lost = false
		}

		switch {
		case strings.HasPrefix(l, "diff --git "):
			cur = &section{gitPath: gitLinePath(strings.TrimPrefix(l, "diff --git "))}
			out = append(out, cur)
		case strings.HasPrefix(l, "diff --cc "), strings.HasPrefix(l, "diff --combined "):
			// A combined header names one path, the rest of the line, which
			// git quotes when it needs to. A +++ header still wins.
			_, p, _ := strings.Cut(strings.TrimPrefix(l, "diff --"), " ")
			cur = &section{combined: true, gitPath: unquote(p)}
			out = append(out, cur)
		case strings.HasPrefix(l, "--- "):
			// In a git diff this follows the `diff --git` line; in a plain
			// one it starts the next file.
			if cur == nil || cur.sawHunk || cur.sawPlus {
				cur = &section{}
				out = append(out, cur)
			}
		case strings.HasPrefix(l, "+++ "):
			if cur == nil {
				cur = &section{}
				out = append(out, cur)
			}
			cur.path, cur.hasPath, cur.sawPlus = NewFilePath(l), true, true
			cur.deleted = cur.deleted || (strings.HasPrefix(l, "+++ /dev/null") && NewFilePath(l) == "")
		case cur == nil:
		case strings.HasPrefix(l, "@@"):
			cur.sawHunk = true
			if cur.combined {
				lost = true

				continue
			}

			h, ok := parseHunk(l)
			if !ok {
				// Don't credit the lines that follow to a guess.
				lost = true

				continue
			}
			newLine, oldLeft, newLeft = h.NewStart, h.OldCount, h.NewCount
		case strings.HasPrefix(l, "Binary files "), strings.HasPrefix(l, "GIT binary patch"):
			cur.binary = true
		case strings.HasPrefix(l, "deleted file mode"):
			cur.deleted = true
		case strings.HasPrefix(l, "rename from "):
			cur.from, cur.copied = unquote(strings.TrimPrefix(l, "rename from ")), false
		case strings.HasPrefix(l, "copy from "):
			cur.from, cur.copied = unquote(strings.TrimPrefix(l, "copy from ")), true
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			_, to, _ := strings.Cut(l, " to ")
			to = unquote(to)
			cur.path, cur.hasPath = to, true
			if cur.from != "" && to != "" {
				cur.moves = append(cur.moves, Move{cur.from, to, cur.copied})
			}
		}
	}

	return out
}
