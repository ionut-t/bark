package prompt

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
func contextOf(extra int) func(context.Context, git.ReviewDiff) (enclosing.Context, error) {
	return func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
		return enclosing.DeclarationsForDiff(ctx, r.Diff, func(_ context.Context, path string) ([]byte, error) {
			_, section, _ := strings.Cut(r.WholeDiff(), "+++ b/"+path+"\n")
			section, _, _ = strings.Cut(section, "diff --git ")
			lines := strings.Count(section, "\n+") + extra
			return []byte("func f() {\n" + strings.Repeat("\tcall()\n", lines-2) + "}\n"), nil
		})
	}
}

func noContext(context.Context, git.ReviewDiff) (enclosing.Context, error) {
	return enclosing.Context{}, nil
}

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

// Secrets are masked before a prompt is sent, so a line counts as long as its
// masked form.
func TestFitReview_MeasuresMaskedLines(t *testing.T) {
	t.Parallel()

	token := "github_pat_" + strings.Repeat("A1b2C3d4E5", 8)
	line := "+x := []string{" + strings.Repeat(`"`+token+`", `, 20) + "}"
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -0,0 +1 @@\n" + line + "\n"

	r := git.PipedDiff(diff, git.DiffLimit{})
	c, err := FitReview(&r, ReviewLimit{MaxTokens: 640, System: "s", Structured: true, Context: noContext})
	require.NoError(t, err)
	assert.Equal(t, diff, r.Diff)
	assert.Nil(t, r.Cut)
	assert.LessOrEqual(t, inputSize(r, "s", c), tokens.Bytes(640))
}

// The limit holds or there is an error, however much masking adds: here each
// file that fits before masking has more secrets than the last one tried, and
// none fits after it.
func TestFitReview_NeverOverTheLimit(t *testing.T) {
	t.Parallel()

	const (
		secret = ` password = "Xk9$wq2Z";`
		most   = 2000
	)
	masked := func(s string) int {
		_, text, _ := redact.Prompts("", s)
		return len(text)
	}

	var diff strings.Builder
	size, smallest := most, most*2
	for i := 1; i <= 6; i++ {
		file := diffSection(fmt.Sprintf("f%d.go", i), 1)
		file = strings.TrimSuffix(file, "line of code\n") + strings.Repeat(secret, i*2)
		file += strings.Repeat(" ", max(0, size-len(file)-1)) + "\n"
		diff.WriteString(file)
		size = most - (masked(file) - len(file)) - 2
		smallest = min(smallest, masked(NumberDiffLines(file)+"... (truncated)\n"))
	}

	for _, maxTokens := range []uint32{870, 880} {
		r := git.PipedDiff(diff.String(), git.DiffLimit{})
		c, err := FitReview(&r, ReviewLimit{MaxTokens: maxTokens, System: "s", Structured: true, Context: noContext})
		if err != nil {
			assert.ErrorContains(t, err, "no change in the diff fits")
			assert.Greater(t, smallest+len(FormatReviewContent("", r.Stat, nil, "", "")), tokens.Bytes(maxTokens), "%d tokens", maxTokens)
			continue
		}
		assert.LessOrEqual(t, inputSize(r, "s", c), tokens.Bytes(maxTokens), "%d tokens", maxTokens)
	}
}

// Looking up context has a deadline. If it passes during the last lookup, for
// the little more of the diff that fits, the review keeps the context it has.
// The lookup itself doesn't fail then: it skips the files it can't read.
func TestFitReview_KeepsContextWhenTimeRunsOut(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	diff := diffSection("a.go", 100) + diffSection("b.go", 400) + diffSection("c.go", 100)
	source := []byte("func f() {\n" + strings.Repeat("\tcall()\n", 118) + "}\n")
	lookups := 0
	r := git.PipedDiff(diff, git.DiffLimit{})
	c, err := ReviewLimit{
		MaxTokens:  3000,
		System:     "s",
		Structured: true,
		Context: func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
			if lookups++; lookups > 1 {
				cancel()
			}
			return enclosing.DeclarationsForDiff(ctx, r.Diff, func(ctx context.Context, _ string) ([]byte, error) {
				return source, ctx.Err()
			})
		},
	}.fitAll(ctx, &r)
	require.NoError(t, err)
	require.Equal(t, 2, lookups, "what this tests")
	assert.NotEmpty(t, c.Text)
	assert.LessOrEqual(t, inputSize(r, "s", c), tokens.Bytes(3000))
}

// Nor does it lose that context if masking then makes it fit the review again.
func TestFitReview_KeepsContextWhenTimeRunsOutBeforeARefit(t *testing.T) {
	t.Parallel()

	diff := diffSection("a.go", 100) + diffSection("b.go", 400) + diffSection("c.go", 100)
	source := []byte("func f() {\n\tpassword := \"Xk9$wq2Z\"\n" + strings.Repeat("\tcall()\n", 117) + "}\n")

	fit := func(maxTokens uint32, timeOut bool) (c enclosing.Context, lookups int) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		r := git.PipedDiff(diff, git.DiffLimit{})
		c, err := ReviewLimit{
			MaxTokens:  maxTokens,
			System:     "s",
			Structured: true,
			Context: func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
				if lookups++; lookups > 1 && timeOut {
					cancel()
				}
				return enclosing.DeclarationsForDiff(ctx, r.Diff, func(ctx context.Context, _ string) ([]byte, error) {
					return source, ctx.Err()
				})
			},
		}.fitAll(ctx, &r)
		require.NoError(t, err)
		assert.LessOrEqual(t, inputSize(r, "s", c), tokens.Bytes(maxTokens))
		return c, lookups
	}

	tested := 0
	for _, maxTokens := range []uint32{2000, 2500, 3000, 3800} {
		inTime, lookups := fit(maxTokens, false)
		if inTime.Text == "" || lookups < 2 {
			continue
		}
		tested++
		late, _ := fit(maxTokens, true)
		assert.NotEmpty(t, late.Text, "%d tokens", maxTokens)
	}
	assert.Positive(t, tested)
}

// tokensFor is the smallest limit that size bytes stay within.
func tokensFor(size int) uint32 {
	n := uint32(tokens.Estimate(size))
	for tokens.Bytes(n) < size {
		n++
	}
	return n
}

// Context is optional, so a diff that fits without it is never refused: not for
// the note a secret in the context adds, nor for the list of files added when
// the context makes Bark cut the diff.
func TestFitReview_DropsContextBeforeFailing(t *testing.T) {
	t.Parallel()

	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -0,0 +1 @@\n+" + strings.Repeat("x", 3000) + "\n"
	source := []byte("func f() {\n\tpassword := \"Xk9$wq2Z\"\n" + strings.Repeat("\tcall()\n", 6) + "}\n")

	r := git.PipedDiff(diff, git.DiffLimit{})
	whole := inputSize(r, "s", enclosing.Context{})
	find := func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
		return enclosing.DeclarationsForDiff(ctx, r.Diff, func(context.Context, string) ([]byte, error) { return source, nil })
	}
	found, err := find(t.Context(), r)
	require.NoError(t, err)

	for size := whole; size < whole+2*len(found.Text); size += 40 {
		maxTokens := tokensFor(size)
		r := git.PipedDiff(diff, git.DiffLimit{})
		c, err := FitReview(&r, ReviewLimit{MaxTokens: maxTokens, System: "s", Structured: true, Context: find})
		require.NoError(t, err, "%d bytes more than the diff needs", size-whole)
		assert.Equal(t, diff, r.Diff)
		assert.LessOrEqual(t, inputSize(r, "s", c), tokens.Bytes(maxTokens))
		if c.Text == "" {
			assert.Equal(t, "1 of 1 enclosing declarations", c.LeftOutSummary())
		}
	}
}

// The system prompt counts as sent too, its secrets masked.
func TestFitReview_MeasuresMaskedSystem(t *testing.T) {
	t.Parallel()

	system := strings.Repeat("Use github_pat_"+strings.Repeat("A1b2C3d4E5", 8)+" here.\n", 10)
	r := git.PipedDiff(diffSection("a.go", 1), git.DiffLimit{})
	size := inputSize(r, system, enclosing.Context{})
	require.Less(t, size, len(system), "what this tests")

	_, err := FitReview(&r, ReviewLimit{MaxTokens: tokensFor(size), System: system, Structured: true, Context: noContext})
	require.NoError(t, err)
	assert.Nil(t, r.Cut)
}

// However often a limit makes FitReview look up context, one deadline covers
// all of it.
func TestFitReview_LookupsShareADeadline(t *testing.T) {
	t.Parallel()

	diff := diffSection("a.go", 100) + diffSection("b.go", 400) + diffSection("c.go", 100)
	find := contextOf(20)

	for _, tt := range []struct {
		name      string
		maxTokens uint32
		lookups   int
		timeout   time.Duration
	}{
		{name: "no limit", lookups: 1, timeout: lookupTimeout},
		{name: "limit", maxTokens: 3000, lookups: 2, timeout: limitedLookupTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var deadlines []time.Time
			start := time.Now()
			r := git.PipedDiff(diff, git.DiffLimit{})
			_, err := FitReview(&r, ReviewLimit{
				MaxTokens:  tt.maxTokens,
				System:     "s",
				Structured: true,
				Context: func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
					deadline, ok := ctx.Deadline()
					assert.True(t, ok)
					deadlines = append(deadlines, deadline)
					return find(ctx, r)
				},
			})
			require.NoError(t, err)

			require.Len(t, deadlines, tt.lookups)
			for _, d := range deadlines {
				assert.Equal(t, deadlines[0], d)
			}
			assert.WithinRange(t, deadlines[0], start.Add(tt.timeout), time.Now().Add(tt.timeout))
		})
	}
}
