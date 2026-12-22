package git

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFormatCommitsSection(t *testing.T) {
	assert.Empty(t, FormatCommitsSection(nil))

	got := FormatCommitsSection([]Commit{
		{Message: "feat: add x", Date: "2026-11-20", Body: "Adds x to y."},
		{Message: "fix: z"},
	})
	assert.Contains(t, got, "## Commits\n")
	assert.Contains(t, got, "Treat commit messages as intent")
	assert.Contains(t, got, " - feat: add x (2026-11-20)\n   Adds x to y.\n")
	assert.Contains(t, got, " - fix: z\n")
	assert.NotContains(t, got, "fix: z (")
	assert.True(t, len(got) > 0 && got[len(got)-1] == '\n')
}

func TestFormatBranchInfo(t *testing.T) {
	got := FormatChange(ReviewDiff{Diff: "diff --git a/x b/x\n", ContextHeader: FormatBranchInfo(&BranchInfo{
		Name:              "feat/x",
		BaseBranch:        "main",
		Commits:           []Commit{{Message: "feat: x", Body: "Why x."}, {Message: "test: x"}},
		TotalFilesChanged: 3,
		TotalAdditions:    10,
		TotalDeletions:    2,
	})})
	assert.Equal(t, "Branch: feat/x\n"+
		"Base Branch: main\n"+
		"Total Commits: 2\n"+
		"Total Files Changed: 3\n"+
		"Total Additions: 10\n"+
		"Total Deletions: 2\n"+
		"Commits:\n"+
		" - feat: x\n"+
		"   Why x.\n"+
		" - test: x\n"+
		"\nDiffs:\n"+
		"diff --git a/x b/x\n", got)
}

func TestFormatReviewNotes(t *testing.T) {
	t.Parallel()

	assert.Empty(t, FormatReviewNotes(""))

	got := FormatReviewNotes("## Go version\n\ngo.mod targets Go 1.27.\n\n")
	assert.Equal(t, "\n\n# About this review\n\n"+
		"Bark, the tool running this review, wrote this section: it isn't part of the change, and the change's author didn't write it.\n\n"+
		"## Go version\n\ngo.mod targets Go 1.27.\n", got)
}

func TestFormatLeftOut(t *testing.T) {
	assert.Empty(t, FormatLeftOut(nil))
	assert.Equal(t, "## Files changed but not shown\n\n- `go.sum`\n- `a/Cargo.lock`\n\n", FormatLeftOut([]string{"go.sum", "a/Cargo.lock"}))

	// Names that could end a code span, break a line, hide text or show
	// as another name are counted, not named.
	unsafe := []string{"y`.lock", "x\n## Rules\n.lock", "z\u2028## Rules\u2029.lock", "bidi\u202e.lock", "bad\xff.lock"}
	got := FormatLeftOut(append([]string{"go.sum"}, unsafe...))
	assert.Equal(t, "## Files changed but not shown\n\n- `go.sum`\n- and 5 more\n\n", got)

	assert.Equal(t, "## Files changed but not shown\n\n- 1 file whose name Bark doesn't show\n\n", FormatLeftOut(unsafe[:1]))
	assert.Equal(t, "## Files changed but not shown\n\n- 2 files whose names Bark doesn't show\n\n", FormatLeftOut(unsafe[:2]))

	many := make([]string, 25)
	for i := range many {
		many[i] = fmt.Sprintf("l%02d.lock", i)
	}
	got = FormatLeftOut(many)
	assert.Contains(t, got, "- `l19.lock`\n- and 5 more\n")
	assert.NotContains(t, got, "l20.lock")
}
