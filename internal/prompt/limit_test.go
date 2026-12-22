package prompt

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/ionut-t/bark/v2/internal/tokens"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func diffSection(path string, n int) string {
	return fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -0,0 +1,%[2]d @@\n", path, n) +
		strings.Repeat("+line of code\n", n)
}

// contextOf returns the review's context when each changed file is one
// function, extra lines longer than what the diff adds to it.
func contextOf(extra int) func(git.ReviewDiff) enclosing.Context {
	return func(r git.ReviewDiff) enclosing.Context {
		c, _ := enclosing.DeclarationsForDiff(context.Background(), r.Diff, func(_ context.Context, path string) ([]byte, error) {
			_, section, _ := strings.Cut(r.WholeDiff(), "+++ b/"+path+"\n")
			section, _, _ = strings.Cut(section, "diff --git ")
			lines := strings.Count(section, "\n+") + extra
			return []byte("func f() {\n" + strings.Repeat("\tcall()\n", lines-2) + "}\n"), nil
		})
		return c
	}
}

func noContext(git.ReviewDiff) enclosing.Context { return enclosing.Context{} }

// inputSize is what the review sends, in bytes.
func inputSize(r git.ReviewDiff, system string, c enclosing.Context) int {
	system, text, _ := redact.Prompts(system, FormatReviewContent(r.ContextHeader, r.Stat, r.Commits, NumberDiffLines(r.Diff), c.Text))
	return len(system) + len(text)
}

func TestFitReview(t *testing.T) {
	t.Parallel()

	system := strings.Repeat("s", 1000)
	small := diffSection("a.go", 10)
	big := diffSection("a.go", 100) + diffSection("b.go", 400) + diffSection("c.go", 100)

	t.Run("no limit", func(t *testing.T) {
		t.Parallel()
		r := git.PipedDiff(big, git.DiffLimit{})
		c, err := FitReview(&r, ReviewLimit{System: system, Structured: true, Context: contextOf(50)})
		require.NoError(t, err)
		assert.Equal(t, big, r.Diff)
		assert.Equal(t, 3, strings.Count(c.Text, "### File: "))
	})

	t.Run("a small diff leaves its room to the context", func(t *testing.T) {
		t.Parallel()
		r := git.PipedDiff(small, git.DiffLimit{})
		c, err := FitReview(&r, ReviewLimit{MaxTokens: 4000, System: system, Structured: true, Context: contextOf(600)})
		require.NoError(t, err)
		assert.Equal(t, small, r.Diff)
		assert.Greater(t, len(c.Text), 5000, "more than a quarter of the limit")
		assert.Empty(t, c.LeftOutSummary())
	})

	t.Run("a small context leaves its room to the diff", func(t *testing.T) {
		t.Parallel()
		r := git.PipedDiff(big, git.DiffLimit{})
		limit := ReviewLimit{MaxTokens: 5000, System: system, Structured: true, Context: noContext}
		c, err := FitReview(&r, limit)
		require.NoError(t, err)
		require.NotNil(t, r.Cut)
		assert.Contains(t, r.Stat, "3 files changed", "the model can tell what is missing")
		size := inputSize(r, system, c)
		assert.LessOrEqual(t, size, tokens.Bytes(limit.MaxTokens))
		assert.Greater(t, size, tokens.Bytes(limit.MaxTokens)-100, "the diff takes what is left")
	})

	t.Run("a big diff and a big context share the room", func(t *testing.T) {
		t.Parallel()
		r := git.PipedDiff(big, git.DiffLimit{})
		c, err := FitReview(&r, ReviewLimit{MaxTokens: 6000, System: system, Structured: true, Context: contextOf(100)})
		require.NoError(t, err)
		require.NotNil(t, r.Cut)
		room := tokens.Bytes(6000) - len(system)
		assert.Greater(t, len(NumberDiffLines(r.Diff)), room/2)
		assert.NotEmpty(t, c.Text)
	})

	t.Run("every size stays under the limit", func(t *testing.T) {
		t.Parallel()
		for _, maxTokens := range []uint32{700, 1500, 3001, 5003, 8999} {
			for _, contextSize := range []int{1, 100, 300} {
				r := git.PipedDiff(big, git.DiffLimit{})
				c, err := FitReview(&r, ReviewLimit{MaxTokens: maxTokens, System: system, Structured: true, Context: contextOf(contextSize)})
				require.NoError(t, err)
				assert.LessOrEqual(t, inputSize(r, system, c), tokens.Bytes(maxTokens), "%d tokens, %d more lines of context a file", maxTokens, contextSize)
			}
		}
	})

	// Each file has a secret, and what is left out leaves room unused, so
	// making the prompt smaller by what it was over isn't enough.
	t.Run("masked secrets count", func(t *testing.T) {
		t.Parallel()
		var diff strings.Builder
		for i := range 8 {
			key := fmt.Sprintf("+k := \"ghp_%s%02d\"\n", "abcdefghijklmnopqrstuvwxyz01234567", i)
			diff.WriteString(strings.Replace(diffSection(fmt.Sprintf("k%d.go", i), 30), "+line of code\n", key, 1))
		}
		for _, maxTokens := range []uint32{1500, 2000, 2500, 3000, 3500} {
			r := git.PipedDiff(diff.String(), git.DiffLimit{})
			c, err := FitReview(&r, ReviewLimit{MaxTokens: maxTokens, System: system, Structured: true, Context: contextOf(20)})
			require.NoError(t, err)
			assert.Contains(t, r.Diff, "ghp_", "the masked key is what this tests")
			assert.LessOrEqual(t, inputSize(r, system, c), tokens.Bytes(maxTokens), "%d tokens", maxTokens)
		}
	})

	t.Run("no room for the diff", func(t *testing.T) {
		t.Parallel()
		for _, maxTokens := range []uint32{1, 400, 410} {
			r := git.PipedDiff(big, git.DiffLimit{})
			r.ContextHeader = strings.Repeat("h", 50)
			_, err := FitReview(&r, ReviewLimit{MaxTokens: maxTokens, System: system, Context: noContext})
			require.Error(t, err)
			assert.Contains(t, err.Error(), fmt.Sprintf("max_prompt_tokens (%d)", maxTokens))
			assert.Contains(t, err.Error(), "system prompt takes about 400 tokens")
		}
	})

	// There is room, but not for the line: the numbers mustn't say there is
	// none.
	t.Run("the first change is one long line", func(t *testing.T) {
		t.Parallel()
		long := "diff --git a/a.json b/a.json\n--- a/a.json\n+++ b/a.json\n@@ -0,0 +1 @@\n+" + strings.Repeat("x", 100_000) + "\n"
		r := git.PipedDiff(long, git.DiffLimit{})
		_, err := FitReview(&r, ReviewLimit{MaxTokens: 20_000, System: system, Context: noContext})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "leaves no room")
		assert.Contains(t, err.Error(), "no change in the diff fits in the about 195")
		assert.Contains(t, err.Error(), "max_prompt_tokens (20000)")
	})
}
