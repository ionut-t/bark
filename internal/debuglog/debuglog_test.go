package debuglog

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogWritesPromptsRawOutputAndStats(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	now := time.Date(2026, 11, 8, 14, 30, 5, 0, time.UTC)
	l, err := start(dir, "review", Meta{
		Fields: []Field{{"provider", "gemini"}, {"model", "gemini-3.6-flash"}, {"reviewer", "Spock"}},
		System: "SYSTEM", Prompt: "PROMPT",
	}, now)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "logs", "2026-11-08T14-30-05.000-review.log"), l.Path())

	l.Write(`{"type":"intro",`, nil)
	l.Write(`"text":"Hi"}`, &llm.Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 150})
	l.Finish(errors.New("boom"))

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	got := string(content)

	assert.True(t, strings.HasPrefix(got,
		"kind:     review\n"+
			"time:     2026-11-08T14:30:05Z\n"+
			"provider: gemini\n"+
			"model:    gemini-3.6-flash\n"+
			"reviewer: Spock\n"), got)
	assert.Contains(t, got, "===== system =====\nSYSTEM\n")
	assert.Contains(t, got, "===== prompt =====\nPROMPT\n")
	assert.Contains(t, got, "===== response (raw) =====\n"+`{"type":"intro","text":"Hi"}`+"\n")
	assert.Contains(t, got, "tokens:       100 input, 20 output, 150 total\n              30 thinking, in the total but not the output\n")
	assert.Contains(t, got, "error:        boom\n")
	assert.Regexp(t, `first output: \d+\.\ds\n`, got)
}

func TestLogWithoutOutput(t *testing.T) {
	t.Parallel()

	l, err := start(t.TempDir(), "commit", Meta{}, time.Now())
	require.NoError(t, err)
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.Contains(t, string(content), "first output: none\n")
	assert.NotContains(t, string(content), "error:")
}

// Callers use the log without checking whether logging is on.
func TestNilLogDoesNothing(t *testing.T) {
	t.Parallel()

	var l *Log
	l.Write("x", &llm.Usage{})
	l.Finish(nil)
	assert.Empty(t, l.Path())
}

func TestStartIsOffByDefault(t *testing.T) {
	t.Setenv(EnvVar, "")
	dir := t.TempDir()

	l, err := Start(dir, "review", Meta{})
	require.NoError(t, err)
	assert.Nil(t, l)
	assert.NoDirExists(t, filepath.Join(dir, "logs"))

	t.Setenv(EnvVar, "1")
	l, err = Start(dir, "review", Meta{})
	require.NoError(t, err)
	require.NotNil(t, l)
	l.Finish(nil)
	assert.FileExists(t, l.Path())
}

func TestLogShowsCachedTokensAndCost(t *testing.T) {
	t.Parallel()

	pricing := &prices.Pricing{Price: prices.Price{Input: 1, Output: 2, CacheRead: 0.1}, Date: "2026-11-09", Path: ".bark/prices.json"}
	l, err := start(t.TempDir(), "check", Meta{Pricing: pricing}, time.Now())
	require.NoError(t, err)
	l.Write("x", &llm.Usage{InputTokens: 10_000, CachedInputTokens: 8_000, OutputTokens: 1_000, TotalTokens: 11_000})
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	got := string(content)
	assert.Contains(t, got, "              8000 input read from the cache, 0 written to it\n")
	// 2,000 uncached at $1, 8,000 cached at $0.10, 1,000 output at $2.
	assert.Contains(t, got, "cost:         $0.0048 (prices from 2026-11-09, .bark/prices.json)\n")
}

func TestLogWithoutPricingShowsNoCost(t *testing.T) {
	t.Parallel()

	l, err := start(t.TempDir(), "check", Meta{}, time.Now())
	require.NoError(t, err)
	l.Write("x", &llm.Usage{InputTokens: 10, OutputTokens: 1, TotalTokens: 11})
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.NotContains(t, string(content), "cost:")
	assert.NotContains(t, string(content), "cache")
}

func TestLogShowsProviderReportedCostWithoutPricing(t *testing.T) {
	t.Parallel()

	l, err := start(t.TempDir(), "check", Meta{}, time.Now())
	require.NoError(t, err)
	l.Write("x", &llm.Usage{InputTokens: 10, OutputTokens: 1, TotalTokens: 11, Cost: new(0.0048)})
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	got := string(content)
	assert.Contains(t, got, "cost:         $0.0048\n")
	assert.NotContains(t, got, "prices from")
}

// The prompts are logged as they were sent: with secrets masked (see
// redact.Wrap), so the log doesn't keep another copy of them.
func TestLogMasksSecretsInPrompts(t *testing.T) {
	t.Parallel()

	key := "AKIA" + "IOSFODNN7EXAMPLE"
	l, err := start(t.TempDir(), "review", Meta{System: "rules " + key, Prompt: "+key = " + key}, time.Now())
	require.NoError(t, err)
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.NotContains(t, string(content), key)
	assert.Contains(t, string(content), "rules [REDACTED:aws-access-key-id]\n")
	assert.Contains(t, string(content), "+key = [REDACTED:aws-access-key-id]\n")
	assert.Contains(t, string(content), redact.Note, "the note sent with the prompt")
}

func TestLogsStartedInTheSameMillisecondGetTheirOwnFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	now := time.Date(2026, 11, 8, 18, 48, 55, 169_000_000, time.UTC)
	base := filepath.Join(dir, "logs", "2026-11-08T18-48-55.169-review")

	var paths []string
	for i := range 3 {
		l, err := start(dir, "review", Meta{Prompt: fmt.Sprintf("PROMPT %d", i)}, now)
		require.NoError(t, err)
		l.Finish(nil)
		paths = append(paths, l.Path())
	}

	assert.Equal(t, []string{base + ".log", base + "-2.log", base + "-3.log"}, paths)
	for i, path := range paths {
		content, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(content), fmt.Sprintf("PROMPT %d\n", i))
	}
}

// The reasoning goes in a section of its own after the raw output, not
// mixed into it, and doesn't count as the first output.
func TestLogWritesReasoningApart(t *testing.T) {
	t.Parallel()

	l, err := start(t.TempDir(), "review", Meta{}, time.Now())
	require.NoError(t, err)
	l.Reason("Reading ")
	l.Write("", nil)
	l.Reason("the diff.\n")
	l.Write("answer", &llm.Usage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15})
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.Contains(t, string(content),
		"===== response (raw) =====\nanswer\n"+
			"\n===== reasoning (summary) =====\nReading the diff.\n"+
			"\n===== stats =====\n")
}

func TestLogWithoutReasoningHasNoSection(t *testing.T) {
	t.Parallel()

	l, err := start(t.TempDir(), "review", Meta{}, time.Now())
	require.NoError(t, err)
	l.Write("answer", nil)
	l.Finish(nil)

	content, err := os.ReadFile(l.Path())
	require.NoError(t, err)
	assert.NotContains(t, string(content), "reasoning")
}

// A call asks for the reasoning only when there is a log to write it to.
func TestContextAsksForReasoningOnlyWithALog(t *testing.T) {
	t.Parallel()

	var off *Log
	off.Reason("x")
	assert.False(t, llm.WantsReasoning(off.Context(t.Context())))

	l, err := start(t.TempDir(), "review", Meta{}, time.Now())
	require.NoError(t, err)
	defer l.Finish(nil)
	assert.True(t, llm.WantsReasoning(l.Context(t.Context())))
}

// Reasoning tokens the provider counts in the output are said to be part
// of it; none are mentioned when it doesn't count them.
func TestLogShowsReasoningTokens(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name  string
		usage llm.Usage
		want  string
	}{
		{name: "in the output", usage: llm.Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120, ReasoningTokens: 15}, want: "              15 of the output reasoning\n"},
		{name: "outside the output", usage: llm.Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 170, ReasoningTokens: 45}, want: "              45 thinking, in the total but not the output\n"},
		{name: "not counted", usage: llm.Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			l, err := start(t.TempDir(), "review", Meta{}, time.Now())
			require.NoError(t, err)
			l.Write("x", &tt.usage)
			l.Finish(nil)

			content, err := os.ReadFile(l.Path())
			require.NoError(t, err)
			if tt.want == "" {
				assert.NotContains(t, string(content), "reasoning")
				assert.NotContains(t, string(content), "thinking")
				return
			}
			assert.Contains(t, string(content), tt.want)
		})
	}
}
