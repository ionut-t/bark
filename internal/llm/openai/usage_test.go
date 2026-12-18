package openai

import (
	"encoding/json"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/openai/openai-go/v3/responses"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// OpenAI's input count already includes cached tokens, and its output
// count includes reasoning, which it also reports on its own.
func TestUsageOf(t *testing.T) {
	t.Parallel()

	got := usageOf(responses.ResponseUsage{
		InputTokens:         4_000,
		InputTokensDetails:  responses.ResponseUsageInputTokensDetails{CachedTokens: 3_000, CacheWriteTokens: 500},
		OutputTokens:        700,
		OutputTokensDetails: responses.ResponseUsageOutputTokensDetails{ReasoningTokens: 400},
		TotalTokens:         4_700,
	})
	assert.Equal(t, &llm.Usage{InputTokens: 4_000, OutputTokens: 700, TotalTokens: 4_700, CachedInputTokens: 3_000, CacheWriteTokens: 500, ReasoningTokens: 400}, got)
	assert.Zero(t, got.ThinkingTokens())
}

func TestUsageOfCost(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		rawJSON  string
		wantCost *float64
	}{
		{
			name:     "positive cost",
			rawJSON:  `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15,"cost":0.0015}`,
			wantCost: new(0.0015),
		},
		{
			name:     "free model zero cost",
			rawJSON:  `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15,"cost":0}`,
			wantCost: new(0.0),
		},
		{
			name:    "missing cost",
			rawJSON: `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}`,
		},
		{
			name:    "null cost",
			rawJSON: `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15,"cost":null}`,
		},
		{
			name:    "negative cost ignored",
			rawJSON: `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15,"cost":-0.5}`,
		},
		{
			name:    "non-numeric cost ignored",
			rawJSON: `{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15,"cost":"0.01"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var u responses.ResponseUsage
			require.NoError(t, json.Unmarshal([]byte(tt.rawJSON), &u))

			got := usageOf(u)
			if tt.wantCost == nil {
				assert.Nil(t, got.Cost)
				return
			}

			require.NotNil(t, got.Cost)
			assert.InDelta(t, *tt.wantCost, *got.Cost, 1e-12)
		})
	}
}
