package genai

import (
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"google.golang.org/genai"
)

// Gemini's prompt count includes cached tokens; thinking is in the total
// but not in the output.
func TestUsageOf(t *testing.T) {
	t.Parallel()

	assert.Nil(t, usageOf(nil))

	got := usageOf(&genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        10_000,
		CachedContentTokenCount: 6_000,
		CandidatesTokenCount:    300,
		ThoughtsTokenCount:      2_000,
		TotalTokenCount:         12_300,
	})
	assert.Equal(t, &llm.Usage{InputTokens: 10_000, OutputTokens: 300, TotalTokens: 12_300, CachedInputTokens: 6_000, ReasoningTokens: 2_000}, got)
	assert.Equal(t, int64(2_000), got.ThinkingTokens())
}

// Without a total, the total is the sum of the counts, so thinking still
// shows as outside the output and is priced.
func TestUsageOfWithoutTotal(t *testing.T) {
	t.Parallel()

	got := usageOf(&genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:     10_000,
		CandidatesTokenCount: 300,
		ThoughtsTokenCount:   2_000,
	})
	assert.Equal(t, int64(12_300), got.TotalTokens)
	tokens, inOutput := got.Reasoning()
	assert.Equal(t, int64(2_000), tokens)
	assert.False(t, inOutput)
}

// A tool-use prompt count never passes for thinking in a total Bark sums.
func TestUsageOfWithoutTotalLeavesToolUseOut(t *testing.T) {
	t.Parallel()

	got := usageOf(&genai.GenerateContentResponseUsageMetadata{
		PromptTokenCount:        100,
		CandidatesTokenCount:    20,
		ToolUsePromptTokenCount: 30,
	})
	assert.Zero(t, got.ThinkingTokens())
	tokens, _ := got.Reasoning()
	assert.Zero(t, tokens)
}
