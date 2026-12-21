// Package diffs reads a unified diff's headers: the files it changes and
// moves, its added lines, and which paths are tests.
package diffs

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// NewFilePath extracts the new-side path from a `+++ ` diff header line.
// It handles git-quoted paths (`+++ "b/caf\303\251.go"`) and paths containing
// spaces, which git ends with a tab. Returns "" for `+++ /dev/null` (deleted
// file) or unparsable lines.
func NewFilePath(line string) string {
	p := strings.TrimSuffix(strings.TrimPrefix(line, "+++ "), "\t")
	if p == "/dev/null" {
		return ""
	}
	if strings.HasPrefix(p, "\"") {
		unquoted, err := strconv.Unquote(p)
		if err != nil {
			return ""
		}
		p = unquoted
	}
	return strings.TrimPrefix(p, "b/")
}

// ChangedFiles returns the new-side paths the diff touches.
func ChangedFiles(diff string) map[string]bool {
	out := map[string]bool{}
	inHeader := true
	for l := range strings.SplitSeq(diff, "\n") {
		l = strings.TrimSuffix(l, "\r")
		switch {
		case strings.HasPrefix(l, "diff --git "):
			inHeader = true
		case strings.HasPrefix(l, "@@"):
			inHeader = false
		case inHeader && strings.HasPrefix(l, "+++ "):
			if p := NewFilePath(l); p != "" {
				out[p] = true
			}
		}
	}
	return out
}

// AddedLines returns the new-side numbers of the added lines per file,
// including files the diff adds.
func AddedLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var file string
	line := -1
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, line = "", -1
		case line == -1 && strings.HasPrefix(l, "+++ "):
			file = NewFilePath(l)
		case strings.HasPrefix(l, "@@ "):
			line = -1
			if parts := strings.Split(l, " "); len(parts) >= 3 {
				start, _, _ := strings.Cut(strings.TrimPrefix(parts[2], "+"), ",")
				var n int
				if _, err := fmt.Sscan(start, &n); err == nil {
					line = n - 1
				}
			}
		case file == "" || line < 0:
		case strings.HasPrefix(l, "+"):
			line++
			if out[file] == nil {
				out[file] = map[int]bool{}
			}
			out[file][line] = true
		case strings.HasPrefix(l, " "):
			line++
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
	var from string
	inHunk, copied := false, false
	unquote := func(p string) string {
		if strings.HasPrefix(p, "\"") {
			u, err := strconv.Unquote(p)
			if err != nil {
				return ""
			}
			return u
		}
		return p
	}
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			from, inHunk = "", false
		case inHunk:
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case strings.HasPrefix(l, "rename from "):
			from, copied = unquote(strings.TrimPrefix(l, "rename from ")), false
		case strings.HasPrefix(l, "copy from "):
			from, copied = unquote(strings.TrimPrefix(l, "copy from ")), true
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			_, to, _ := strings.Cut(l, " to ")
			if to = unquote(to); from != "" && to != "" {
				out = append(out, Move{from, to, copied})
			}
		}
	}
	return out
}
