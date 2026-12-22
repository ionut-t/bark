package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/ionut-t/bark/v2/internal/tokens"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTruncateDiff(t *testing.T) {
	t.Parallel()

	// Each line is 10 bytes with its newline, so 4 tokens (10 bytes at 2.5
	// bytes a token) hold exactly one line.
	diff := "line-0001\nline-0002\nline-0003\n"

	tests := []struct {
		name  string
		diff  string
		limit DiffLimit
		want  string
	}{
		{name: "no limit", diff: diff, want: diff},
		{name: "empty diff", diff: "", limit: DiffLimit{Tokens: 1}, want: ""},
		{name: "tokens: whole diff fits", diff: diff, limit: DiffLimit{Tokens: 12}, want: diff},
		{name: "tokens: cut at a line end", diff: diff, limit: DiffLimit{Tokens: 9}, want: "line-0001\nline-0002\n" + truncatedMarker},
		{name: "tokens: exactly one line", diff: diff, limit: DiffLimit{Tokens: 4}, want: "line-0001\n" + truncatedMarker},
		{
			name:  "tokens: a first line longer than the budget is cut, not dropped",
			diff:  strings.Repeat("x", 100) + "\nnext\n",
			limit: DiffLimit{Tokens: 4},
			want:  strings.Repeat("x", 9) + "\n" + truncatedMarker,
		},
		{name: "tokens: no trailing newline", diff: "line-0001\nlast", limit: DiffLimit{Tokens: 100}, want: "line-0001\nlast"},
		{name: "lines: cut", diff: diff, limit: DiffLimit{Lines: 2}, want: "line-0001\nline-0002\n" + truncatedMarker},
		{name: "lines: exactly the limit is not truncated", diff: diff, limit: DiffLimit{Lines: 3}, want: diff},
		{name: "both: tokens cut first", diff: diff, limit: DiffLimit{Lines: 3, Tokens: 4}, want: "line-0001\n" + truncatedMarker},
		{name: "both: lines cut first", diff: diff, limit: DiffLimit{Lines: 1, Tokens: 100}, want: "line-0001\n" + truncatedMarker},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, _ := truncateDiff(tt.diff, tt.limit)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTruncateDiff_KeepsUTF8Valid(t *testing.T) {
	t.Parallel()

	// "é" is 2 bytes; a 10-byte budget (4 tokens) falls inside the 6th one
	// only if the cut ignores rune boundaries.
	got, _ := truncateDiff(" "+strings.Repeat("é", 20)+"\n", DiffLimit{Tokens: 4})

	assert.True(t, utf8.ValidString(got), "cut mid-rune: %q", got)
	assert.Equal(t, " "+strings.Repeat("é", 4)+"\n"+truncatedMarker, got)
}

func TestGetBranchDiff_TokenLimit(t *testing.T) {
	dir := newDivergedRepo(t)
	commitFile(t, dir, "big.txt", strings.Repeat("a line of the big file\n", 1000))

	full, err := GetBranchDiff(t.Context(), "main", DiffLimit{})
	require.NoError(t, err)

	const limit = 200
	diff, err := GetBranchDiff(t.Context(), "main", DiffLimit{Tokens: limit})
	require.NoError(t, err)

	assert.True(t, strings.HasSuffix(diff, truncatedMarker), "diff should say it was cut")
	body := strings.TrimSuffix(diff, truncatedMarker)
	assert.LessOrEqual(t, len(body), int(limit*2.5), "diff should fit the token budget")
	small := strings.Index(full, "diff --git a/feature.txt")
	require.Positive(t, small)
	rest, ok := strings.CutPrefix(body, full[small:])
	assert.True(t, ok, "the small file is whole: %q", body)
	assert.True(t, strings.HasPrefix(full, rest), "then the start of the big one")
	assert.Contains(t, rest, "+a line of the big file\n")
	assert.True(t, strings.HasSuffix(body, "\n"), "cut at a line end")
}

// The cut says how many of the diff's files were kept, and whether the last
// one was kept whole.
func TestTruncateDiffReportsCut(t *testing.T) {
	t.Parallel()

	// Three files of four lines: a 19-byte header, a 16-byte hunk header
	// and two 3-byte lines, 41 bytes a file.
	const hunk = "@@ -0,0 +1,2 @@\n+1\n+2\n"
	diff := "diff --git a/a b/a\n" + hunk + "diff --git a/b b/b\n" + hunk + "diff --git a/c b/c\n" + hunk

	tests := []struct {
		name  string
		limit DiffLimit
		want  *DiffCut
	}{
		{name: "no limit", want: nil},
		{name: "whole diff fits", limit: DiffLimit{Tokens: 50}, want: nil}, // 125 bytes
		{name: "tokens: cut inside the second file", limit: DiffLimit{Tokens: 32}, want: &DiffCut{Files: 3, Kept: 2, Partial: true, PartialFile: "b", Dropped: []string{"c"}, Setting: "max_diff_tokens"}}, // 80 bytes
		{name: "tokens: cut at a file boundary", limit: DiffLimit{Tokens: 17}, want: &DiffCut{Files: 3, Kept: 1, Dropped: []string{"b", "c"}, Setting: "max_diff_tokens"}},                                 // 42 bytes
		{name: "tokens: first line cut", limit: DiffLimit{Tokens: 2}, want: &DiffCut{Files: 3, Kept: 1, Partial: true, PartialFile: "a", Dropped: []string{"b", "c"}, Setting: "max_diff_tokens"}},
		{name: "lines: cut inside the second file", limit: DiffLimit{Lines: 7}, want: &DiffCut{Files: 3, Kept: 2, Partial: true, PartialFile: "b", Dropped: []string{"c"}, Setting: "max_diff_lines"}},
		{name: "lines: cut at a file boundary", limit: DiffLimit{Lines: 8}, want: &DiffCut{Files: 3, Kept: 2, Dropped: []string{"c"}, Setting: "max_diff_lines"}},
		{name: "lines: cut inside the first file", limit: DiffLimit{Lines: 1}, want: &DiffCut{Files: 3, Kept: 1, Partial: true, PartialFile: "a", Dropped: []string{"b", "c"}, Setting: "max_diff_lines"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, cut := truncateDiff(diff, tt.limit)
			assert.Equal(t, tt.want, cut)
		})
	}
}

func TestDiffCutSummary(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "Bark reviewed only 2 of 5 changed files, one of them in part: the diff was cut to fit max_diff_tokens, code first and tests, docs, fixtures and generated files last.",
		DiffCut{Files: 5, Kept: 2, Partial: true, Setting: "max_diff_tokens"}.Summary(), "no names known")
	assert.Equal(t, "Bark reviewed only 2 of 5 changed files: the diff was cut to fit max_diff_lines, code first and tests, docs, fixtures and generated files last.",
		DiffCut{Files: 5, Kept: 2, Setting: "max_diff_lines"}.Summary())
	assert.Equal(t, "Bark reviewed only part of the 1 changed file: the diff was cut to fit max_diff_tokens.",
		DiffCut{Files: 1, Kept: 1, Partial: true, Setting: "max_diff_tokens"}.Summary())
	assert.Equal(t, "Bark reviewed only part of the diff: it was cut to fit max_diff_tokens.",
		DiffCut{Setting: "max_diff_tokens"}.Summary())
}

// GetReviewDiff reports a cut diff, whether it streams the diff (a branch)
// or cuts it whole (the working tree).
func TestGetReviewDiffReportsCut(t *testing.T) {
	dir := newDivergedRepo(t)
	small := "small\n"
	big := strings.Repeat("a line of the big file\n", 100)

	// Every file fits but the end of b.txt.
	limitInB := func(full string) DiffLimit {
		return DiffLimit{Tokens: uint32(float64(len(full)-500) / tokens.CharsPerToken)}
	}
	want := &DiffCut{Files: 4, Kept: 4, Partial: true, PartialFile: "b.txt", Setting: "max_diff_tokens"}

	t.Run("branch", func(t *testing.T) {
		commitFile(t, dir, "a.txt", small)
		commitFile(t, dir, "b.txt", big)
		commitFile(t, dir, "c.txt", small)

		full, err := GetReviewDiff(t.Context(), BranchDiff("main"))
		require.NoError(t, err)
		assert.Nil(t, full.Cut, "an unlimited diff isn't cut")
		assert.Equal(t, full.Diff, full.WholeDiff())

		r, err := GetReviewDiff(t.Context(), BranchDiff("main").WithLimit(limitInB(full.Diff)))
		require.NoError(t, err)
		assert.Equal(t, want, r.Cut)
		assert.NotEqual(t, full.Diff, r.Diff)
		assert.Equal(t, full.Diff, r.WholeDiff())
	})

	t.Run("working tree", func(t *testing.T) {
		for name, content := range map[string]string{"a.txt": "edit\n", "b.txt": strings.Repeat("a changed line of the big file\n", 100), "c.txt": "edit\n", "feature.txt": "edit\n"} {
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
		}

		full, err := GetReviewDiff(t.Context(), WorkingTreeDiff(false))
		require.NoError(t, err)
		assert.Nil(t, full.Cut)

		r, err := GetReviewDiff(t.Context(), WorkingTreeDiff(false).WithLimit(limitInB(full.Diff)))
		require.NoError(t, err)
		assert.Equal(t, want, r.Cut)
		assert.NotEqual(t, full.Diff, r.Diff)
		assert.Equal(t, full.Diff, r.WholeDiff())
	})
}

type limitSettings struct{ tokens, lines uint32 }

func (s limitSettings) GetMaxDiffTokens() uint32 { return s.tokens }

func (s limitSettings) GetMaxDiffLines() uint32 { return s.lines }

func TestLimitFrom(t *testing.T) {
	assert.Equal(t, DiffLimit{Tokens: 1000, Lines: 50}, LimitFrom(limitSettings{tokens: 1000, lines: 50}))
	assert.Equal(t, DiffLimit{}, LimitFrom(limitSettings{}))
}

// numbered stands in for prompt.NumberDiffLines, which adds 7 bytes to the
// lines inside hunks.
func numbered(diff string) string {
	var b strings.Builder
	hunks := false
	for line := range strings.Lines(diff) {
		switch {
		case strings.HasPrefix(line, fileHeader):
			hunks = false
		case strings.HasPrefix(line, "@@"):
			hunks = true
			b.WriteString(line)
			continue
		}
		if hunks && line != truncatedMarker {
			b.WriteString("     1 ")
		}
		b.WriteString(line)
	}
	return b.String()
}

func TestFitPrompt(t *testing.T) {
	t.Parallel()

	whole := section("a.go", 20) + section("b.go", 200) + section("c.go", 20)

	t.Run("fits", func(t *testing.T) {
		t.Parallel()
		r := PipedDiff(whole, DiffLimit{})
		require.True(t, r.FitPrompt(len(numbered(whole)), numbered))
		assert.Equal(t, whole, r.Diff)
		assert.Nil(t, r.Cut)
	})

	t.Run("counts what the prompt shows, not the raw diff", func(t *testing.T) {
		t.Parallel()
		r := PipedDiff(whole, DiffLimit{})
		require.True(t, r.FitPrompt(len(whole), numbered))
		assert.LessOrEqual(t, len(numbered(r.Diff)), len(whole))
		require.NotNil(t, r.Cut)
		assert.Equal(t, "max_prompt_tokens", r.Cut.Setting)
		assert.Equal(t, "b.go", r.Cut.PartialFile)
		assert.Equal(t, 3, r.Cut.Kept, "smaller files are packed as for max_diff_tokens")
		assert.Equal(t, whole, r.WholeDiff())
	})

	t.Run("grows again from the whole diff", func(t *testing.T) {
		t.Parallel()
		r := PipedDiff(whole, DiffLimit{})
		require.True(t, r.FitPrompt(600, numbered))
		small := len(r.Diff)
		require.True(t, r.FitPrompt(1200, numbered))
		assert.Greater(t, len(r.Diff), small)
		require.True(t, r.FitPrompt(1<<20, numbered))
		assert.Equal(t, whole, r.Diff)
		assert.Nil(t, r.Cut)
	})

	t.Run("max_diff_tokens applies too", func(t *testing.T) {
		t.Parallel()
		r := PipedDiff(whole, DiffLimit{Tokens: 200})
		before := r.Diff
		require.True(t, r.FitPrompt(1<<20, numbered))
		assert.Equal(t, before, r.Diff)
		assert.Equal(t, "max_diff_tokens", r.Cut.Setting)

		require.True(t, r.FitPrompt(300, numbered))
		assert.Less(t, len(r.Diff), len(before))
		assert.LessOrEqual(t, len(numbered(r.Diff)), 300)
	})

	t.Run("no room for a change leaves the diff alone", func(t *testing.T) {
		t.Parallel()
		for _, size := range []int{-1, 0, 1, len(truncatedMarker), 60} {
			r := PipedDiff(whole, DiffLimit{})
			assert.False(t, r.FitPrompt(size, numbered), "%d bytes", size)
			assert.Equal(t, whole, r.Diff)
		}
	})

	t.Run("no renderer", func(t *testing.T) {
		t.Parallel()
		r := PipedDiff(whole, DiffLimit{})
		require.True(t, r.FitPrompt(700, nil))
		assert.LessOrEqual(t, len(r.Diff), 700)
		assert.NotNil(t, r.Cut)
	})
}

// GitHub's diff of a pull request whose commits aren't local is all
// PathsDiff has to go by, so a cut keeps the whole of it.
func TestFitPrompt_KeepsPathsDiff(t *testing.T) {
	t.Parallel()

	lock := section("yarn.lock", 3)
	r := ReviewDiff{prPathsDiff: lock, prPathsRead: true}
	r.setDiff(section("a.go", 20)+section("package.json", 100), DiffLimit{})
	require.True(t, r.FitPrompt(400, nil))
	require.True(t, r.FitPrompt(420, nil))

	got, ok := r.PathsDiff(t.Context(), nil, func(string) bool { return true })
	assert.True(t, ok)
	assert.Equal(t, 1, strings.Count(got, "diff --git a/package.json"))
	assert.Equal(t, 1, strings.Count(got, "diff --git a/yarn.lock"))
}

// A piped diff has no stat, so a cut one lists its files: the model can't
// tell what is missing otherwise.
func TestPipedDiff(t *testing.T) {
	t.Parallel()

	whole := section("a.go", 5) + section("b.go", 200)

	r := PipedDiff(whole, DiffLimit{})
	assert.Equal(t, whole, r.Diff)
	assert.Nil(t, r.Cut)
	assert.Empty(t, r.Stat)

	r = PipedDiff(whole, DiffLimit{Tokens: 100})
	require.NotNil(t, r.Cut)
	assert.Contains(t, r.Stat, "a.go")
	assert.Contains(t, r.Stat, "b.go | 200")
	assert.Contains(t, r.Stat, "2 files changed, 205 insertions(+)")

	odd := "diff --git \"a/x\\ny.go\" \"b/x\\ny.go\"\n--- \"a/x\\ny.go\"\n+++ \"b/x\\ny.go\"\n@@ -1 +1 @@\n-a\n+b\n"
	r = PipedDiff(odd+section("b.go", 200), DiffLimit{Tokens: 100})
	assert.Contains(t, r.Stat, `"x\ny.go"`, "a name can't break the list")
}

// A cut between a change's removed and added lines would read as a deletion,
// so it goes back to before the removed ones.
func TestCutDiff_KeepsReplacementsTogether(t *testing.T) {
	t.Parallel()

	const (
		header  = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n"
		first   = "@@ -1,2 +1,2 @@\n-old one\n+new one\n context\n"
		second  = "@@ -9,2 +9,1 @@\n-old two\n-old three\n"
		noEOL   = "\\ No newline at end of file\n"
		tooLong = 40
	)
	long := "+" + strings.Repeat("x", 500) + "\n"

	fit := func(t *testing.T, diff string, size int) (ReviewDiff, bool) {
		t.Helper()
		r := PipedDiff(diff, DiffLimit{})
		ok := r.FitPrompt(size, nil)
		return r, ok
	}

	t.Run("an earlier change is kept", func(t *testing.T) {
		t.Parallel()
		whole := header + first + second + long
		r, ok := fit(t, whole, len(header+first+second)+tooLong)
		require.True(t, ok)
		assert.Equal(t, header+first+"@@ -9,2 +9,1 @@\n"+truncatedMarker, r.Diff)

		// In the middle of the removed lines too, and for max_diff_tokens.
		got, _ := truncateDiff(whole, DiffLimit{Tokens: uint32(tokens.Estimate(len(whole)-len(long)-5)) + 1})
		assert.Equal(t, header+first+"@@ -9,2 +9,1 @@\n"+truncatedMarker, got)
	})

	t.Run("no newline at the end of the old file", func(t *testing.T) {
		t.Parallel()
		r, ok := fit(t, header+first+second+noEOL+long, len(header+first+second+noEOL)+tooLong)
		require.True(t, ok)
		assert.NotContains(t, r.Diff, "-old two")
	})

	t.Run("a deletion is shown in part", func(t *testing.T) {
		t.Parallel()
		diff := header + "@@ -1,50 +0,0 @@\n" + strings.Repeat("-gone\n", 50)
		r, ok := fit(t, diff, 150)
		require.True(t, ok)
		assert.Contains(t, r.Diff, "-gone\n")
	})

	t.Run("the only change doesn't fit", func(t *testing.T) {
		t.Parallel()
		_, ok := fit(t, header+"@@ -1 +1 @@\n-old\n"+long, 200)
		assert.False(t, ok, "it would show a deletion")

		// max_diff_tokens has no error to give: it sends what it can.
		got, _ := truncateDiff(header+"@@ -1 +1 @@\n-old\n"+long, DiffLimit{Tokens: 80})
		assert.Contains(t, got, "-old\n")
	})

	t.Run("the removed lines give their room back", func(t *testing.T) {
		t.Parallel()
		removed := strings.Repeat("-a removed line\n", 100)
		tests := section("a_test.go", 60)
		sameTier := section("b.go", 60)
		whole := header + first + "@@ -9,100 +9,1 @@\n" + removed + long + sameTier + tests

		r, ok := fit(t, whole, len(header+first)+len(sameTier)+len(tests)+100)
		require.True(t, ok)
		assert.Contains(t, r.Diff, "+new one\n")
		assert.Empty(t, r.Cut.Dropped)
		assert.Equal(t, "a.go", r.Cut.PartialFile)
	})

	t.Run("another file takes its place", func(t *testing.T) {
		t.Parallel()
		r, ok := fit(t, header+"@@ -1 +1 @@\n-old\n"+long+section("b.go", 2), 300)
		require.True(t, ok)
		assert.NotContains(t, r.Diff, "a.go")
		assert.Equal(t, []string{"a.go"}, r.Cut.Dropped)

		_, cut := truncateDiff(header+"@@ -1 +1 @@\n-old\n"+long+section("b.go", 2), DiffLimit{Tokens: 120})
		require.NotNil(t, cut)
		assert.Equal(t, []string{"a.go"}, cut.Dropped)
	})
}

// section is a file's section of a diff that adds n lines.
func section(path string, n int) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -0,0 +1,%[2]d @@\n", path, n) +
		strings.Repeat("+line of code\n", n)
}

// A cut patch from diff -u has no "diff --git" headers to list its files by.
// The prompt says so: the list isn't just missing.
func TestPipedDiffWithoutGitHeaders(t *testing.T) {
	t.Parallel()

	const patch = "--- old/a.go\n+++ new/a.go\n@@ -0,0 +1,2 @@\n+one\n+two\n--- old/b.go\n+++ new/b.go\n@@ -0,0 +1 @@\n+three\n"

	r := PipedDiff(patch, DiffLimit{})
	assert.Empty(t, r.Stat, "all of it is shown")

	r = PipedDiff(patch, DiffLimit{Lines: 4})
	require.NotNil(t, r.Cut)
	assert.Contains(t, r.Stat, "can't be listed")

	r = PipedDiff(patch+section("c.go", 3), DiffLimit{Lines: 4})
	assert.Contains(t, r.Stat, "c.go")
	assert.Contains(t, r.Stat, "can't be listed")

	const contextPatch = "*** old/a.go\n--- new/a.go\n***************\n*** 1 ****\n--- 1,3 ----\n  one\n+ two\n+ three\n"
	r = PipedDiff(contextPatch, DiffLimit{Lines: 6})
	assert.Contains(t, r.Stat, "can't be listed", "diff -c")

	r = PipedDiff(contextPatch+section("c.go", 3), DiffLimit{Lines: 6})
	assert.Contains(t, r.Stat, "c.go")
	assert.Contains(t, r.Stat, "can't be listed", "diff -c, then git diff")

	// What git format-patch writes before a diff isn't a change.
	r = PipedDiff("From: A\nSubject: [PATCH] x\n\n---\n c.go | 3 +++\n\n"+section("c.go", 3), DiffLimit{Lines: 11})
	require.NotNil(t, r.Cut)
	assert.NotContains(t, r.Stat, "can't be listed")

	r = PipedDiff(section("c.go", 3), DiffLimit{Lines: 5})
	assert.NotContains(t, r.Stat, "can't be listed")
}
