// Package diffs reads a unified diff's headers: the files it changes and
// moves, its added lines, and which paths are tests.
//
// The package reads diffs by hand. ChangedFiles, AddedLines and MovedFiles all
// walk them through sections, so they agree on where a file and a hunk start
// and end. What the walker does not cover:
//   - combined diffs (`diff --cc`, `@@@ ... @@@` hunks): their lines are not
//     credited to any file, and a file whose hunk header does not parse
//     gets no more added lines. In a plain diff without `diff` lines
//     between files, the files after it are left out too: nothing marks
//     where the next file starts;
//   - a `diff --git a/X b/Y` line is split into a path only when that is
//     certain: equal a/ and b/ halves, both quoted or neither. Otherwise
//     the path has to come from a `+++` or `rename to` / `copy to` header,
//     and a file with none of them is left out;
//   - a plain diff made with -N can't tell a deleted file from an emptied
//     one, so the file's path stays;
//   - a plain diff's `+++` path loses a trailing timestamp, and a leading b/
//     as git's does, but keeps every other prefix: a new/ directory stays.
package diffs

import (
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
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

// unquote undoes git's C-style quoting of a path. An unquoted path comes
// back as is; a quoted one that doesn't parse comes back as "".
func unquote(p string) string {
	if !strings.HasPrefix(p, "\"") {
		return p
	}

	u, err := strconv.Unquote(p)
	if err != nil {
		return ""
	}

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

// hunkHeader matches a unified hunk header. It doesn't match the combined
// diff form `@@@ -a -b +c @@@`.
var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@(?: |$)`)

// parseHunk reads a hunk header's new start and its old and new line counts,
// which are 1 when omitted.
func parseHunk(l string) (start, oldN, newN int, ok bool) {
	m := hunkHeader.FindStringSubmatch(l)
	if m == nil {
		return 0, 0, 0, false
	}

	count := func(s string) (int, bool) {
		if s == "" {
			return 1, true
		}
		n, err := strconv.Atoi(s)

		return n, err == nil
	}

	start, ok1 := count(m[2])
	oldN, ok2 := count(m[1])
	newN, ok3 := count(m[3])

	return start, oldN, newN, ok1 && ok2 && ok3 && m[2] != ""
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

			start, oldN, newN, ok := parseHunk(l)
			if !ok {
				// Don't credit the lines that follow to a guess.
				lost = true

				continue
			}
			newLine, oldLeft, newLeft = start, oldN, newN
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
