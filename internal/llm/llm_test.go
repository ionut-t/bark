package llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWillShare(t *testing.T) {
	assert.False(t, WillShare(nil)) //nolint:staticcheck // nil-safety check
	assert.False(t, WillShare(context.Background()))
	assert.True(t, WillShare(WithWillShare(context.Background())))
}

func TestUsageThinkingTokens(t *testing.T) {
	tests := []struct {
		name  string
		usage Usage
		want  int64
	}{
		{name: "zero usage", usage: Usage{}, want: 0},
		{
			name:  "total equals input plus output",
			usage: Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120},
			want:  0,
		},
		{
			name:  "gemini thinking left out of output",
			usage: Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 170},
			want:  50,
		},
		{
			name:  "cached tokens are part of input, not thinking",
			usage: Usage{InputTokens: 100, CachedInputTokens: 80, OutputTokens: 20, TotalTokens: 120},
			want:  0,
		},
		{
			name:  "total below input plus output never goes negative",
			usage: Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 50},
			want:  0,
		},
		{
			name:  "missing total never goes negative",
			usage: Usage{InputTokens: 100, OutputTokens: 20},
			want:  0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.usage.ThinkingTokens())
		})
	}
}

func TestUsageReasoning(t *testing.T) {
	tests := []struct {
		name     string
		usage    Usage
		tokens   int64
		inOutput bool
	}{
		{name: "not reported", usage: Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120}, inOutput: true},
		{
			name:     "openai reasoning is part of the output",
			usage:    Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 120, ReasoningTokens: 15},
			tokens:   15,
			inOutput: true,
		},
		{
			name:   "gemini thinking is outside the output, as reported",
			usage:  Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 170, ReasoningTokens: 45},
			tokens: 45,
		},
		{
			name:   "gemini thinking without a reported count is the rest of the total",
			usage:  Usage{InputTokens: 100, OutputTokens: 20, TotalTokens: 170},
			tokens: 50,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tokens, inOutput := tt.usage.Reasoning()
			assert.Equal(t, tt.tokens, tokens)
			assert.Equal(t, tt.inOutput, inOutput)
		})
	}
}
