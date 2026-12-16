package git

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/execx"
)

// ErrCommitMissing is returned when a commit isn't in the local repository
// (for example, a CI checkout without fetch-depth: 0).
var ErrCommitMissing = errors.New("commit isn't in the local repository")

// hunk is a hunk header of a diff without context: old lines
// oldStart..oldStart+oldCount-1 became newCount lines from newStart. With
// oldCount 0, the new lines were inserted after old line oldStart; with
// newCount 0, the old lines were deleted after new line newStart.
type hunk struct {
	oldStart, oldCount, newStart, newCount int
}

// LineMap says where the lines of a file at one commit are at a later one.
type LineMap struct {
	hunks []hunk
}

// GetLineMap returns where the lines of path at commit from are at commit
// to. Both must be in the local repository.
func GetLineMap(ctx context.Context, from, to, path string) (LineMap, error) {
	for _, c := range []string{from, to} {
		if !hasCommit(ctx, c) {
			return LineMap{}, fmt.Errorf("%w: %s", ErrCommitMissing, c[:min(7, len(c))])
		}
	}
	// path is the repository's, not the working directory's, and a name,
	// not a pattern.
	out, err := execx.CommandContext(ctx, "git", "diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-renames",
		from, to, "--", ":(top,literal)"+path).Output()
	if err != nil {
		return LineMap{}, fmt.Errorf("failed to diff %s: %w", path, err)
	}
	return parseLineMap(string(out)), nil
}

// hunkHeader matches a hunk header: old start and count, new start and
// count (a missing count is 1).
var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func count(s string) int {
	if s == "" {
		return 1
	}
	n, _ := strconv.Atoi(s)
	return n
}

func parseLineMap(diff string) LineMap {
	var m LineMap
	for l := range strings.Lines(diff) {
		h := hunkHeader.FindStringSubmatch(l)
		if h == nil {
			continue
		}
		start, _ := strconv.Atoi(h[1])
		newStart, _ := strconv.Atoi(h[3])
		m.hunks = append(m.hunks, hunk{oldStart: start, oldCount: count(h[2]), newStart: newStart, newCount: count(h[4])})
	}
	return m
}

// Map returns where lines start..end are at the later commit, and false
// if any of them changed (or new lines were inserted between them).
func (m LineMap) Map(start, end int) (int, int, bool) {
	offset := 0
	for _, h := range m.hunks {
		if h.oldCount == 0 {
			if start <= h.oldStart && h.oldStart < end {
				return 0, 0, false
			}
			if h.oldStart < start {
				offset += h.newCount
			}
			continue
		}
		last := h.oldStart + h.oldCount - 1
		if h.oldStart <= end && start <= last {
			return 0, 0, false
		}
		if last < start {
			offset += h.newCount - h.oldCount
		}
	}
	return start + offset, end + offset, true
}

// Span returns where lines start..end are at the later commit, changed or
// not: a changed line at either end counts as the lines that replaced it,
// and a deleted one as the line before where it was. It's 0, 0 when
// nothing is left of them (the file was deleted).
func (m LineMap) Span(start, end int) (int, int) {
	s, e := m.at(start, true), m.at(end, false)
	return s, max(e, s)
}

// at returns where line is at the later commit or, if it changed, the
// first (with first) or last line that replaced it.
func (m LineMap) at(line int, first bool) int {
	offset := 0
	for _, h := range m.hunks {
		if h.oldCount == 0 {
			if h.oldStart < line {
				offset += h.newCount
			}
			continue
		}
		last := h.oldStart + h.oldCount - 1
		if h.oldStart <= line && line <= last {
			if first || h.newCount == 0 {
				return h.newStart
			}
			return h.newStart + h.newCount - 1
		}
		if last < line {
			offset += h.newCount - h.oldCount
		}
	}
	return line + offset
}
