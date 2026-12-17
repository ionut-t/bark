package llm

import (
	"context"
	"errors"
	"time"
)

// Usage is one call's token counts, made the same across providers.
type Usage struct {
	// InputTokens counts every prompt token, including CachedInputTokens
	// and CacheWriteTokens.
	InputTokens int64
	// OutputTokens counts the answer. OpenAI and Anthropic include thinking
	// here; Gemini doesn't (see ThinkingTokens).
	OutputTokens int64
	TotalTokens  int64
	// CachedInputTokens are input tokens read from the provider's prompt
	// cache, billed at a lower price (Gemini, Anthropic, OpenAI).
	CachedInputTokens int64
	// CacheWriteTokens are input tokens written to the prompt cache
	// (Anthropic, OpenAI).
	CacheWriteTokens int64
	// Cost is the call's cost in USD when the provider reports it directly
	// (OpenRouter); nil when the provider only reports token counts.
	Cost *float64
}

// ThinkingTokens counts tokens in the total that are neither input nor
// output: Gemini's thinking, which it leaves out of OutputTokens.
func (u Usage) ThinkingTokens() int64 {
	return max(0, u.TotalTokens-u.InputTokens-u.OutputTokens)
}

type Response struct {
	Content string
	Time    time.Time
	Usage   *Usage
	// Truncated is true when the model stopped at its output limit, so the
	// answer ends early. A stream sets it on its last response.
	Truncated bool
}

type LLM interface {
	Stream(ctx context.Context, system, prompt string) (<-chan Response, <-chan error)
	Generate(ctx context.Context, system, prompt string) (Response, error)
}

// Sharer is an LLM that can send a prompt in two messages: shared, the
// whole prompt of an earlier call, then the call's own prompt. A provider
// that caches prompt prefixes can then read shared from the earlier call's
// cache, where its system prompt, which differs between the calls, would
// otherwise come first or break the match.
type Sharer interface {
	LLM
	// SharesPrompts reports whether GenerateShared sends shared on its
	// own; a wrapper asks the client it wraps.
	SharesPrompts() bool
	GenerateShared(ctx context.Context, system, shared, prompt string) (Response, error)
}

// ErrPromptTooLong is wrapped by a Sharer's GenerateShared when the
// provider rejects the call as longer than the model's context window.
var ErrPromptTooLong = errors.New("the prompt is longer than the model's context window")

// SharesPrompts reports whether client sends a shared prompt on its own
// (see Sharer).
func SharesPrompts(client LLM) bool {
	s, ok := client.(Sharer)
	return ok && s.SharesPrompts()
}

// GenerateShared calls client with shared as a message of its own before
// prompt. It returns an error for a client that doesn't share prompts
// (see SharesPrompts).
func GenerateShared(ctx context.Context, client LLM, system, shared, prompt string) (Response, error) {
	s, ok := client.(Sharer)
	if !ok || !s.SharesPrompts() {
		return Response{}, errors.New("this model provider can't send a shared prompt")
	}
	return s.GenerateShared(ctx, system, shared, prompt)
}

type willShareKey struct{}

// WithWillShare marks ctx for a call whose prompt a later GenerateShared
// call may read from the provider's prompt cache.
func WithWillShare(ctx context.Context) context.Context {
	return context.WithValue(ctx, willShareKey{}, true)
}

// WillShare reports whether ctx was marked with WithWillShare.
func WillShare(ctx context.Context) bool {
	if ctx == nil {
		return false
	}

	v, _ := ctx.Value(willShareKey{}).(bool)
	return v
}
