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

// The tool-use prompt counts as input, so it never passes for thinking,
// with or without a total.
func TestUsageOfCountsToolUseAsInput(t *testing.T) {
	t.Parallel()

	for _, total := range []int32{0, 150} {
		got := usageOf(&genai.GenerateContentResponseUsageMetadata{
			PromptTokenCount:        100,
			CandidatesTokenCount:    20,
			ToolUsePromptTokenCount: 30,
			TotalTokenCount:         total,
		})
		assert.Equal(t, int64(130), got.InputTokens)
		assert.Equal(t, int64(150), got.TotalTokens)
		assert.Zero(t, got.ThinkingTokens())
		tokens, _ := got.Reasoning()
		assert.Zero(t, tokens)
	}
}
