package genai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"google.golang.org/genai"
)

type GenAI struct {
	model string
	// effort is low, medium or high; "" leaves thinking to the model.
	effort string
	client *genai.Client
}

// config builds a request's config, nil when there is nothing to set.
// reasoning asks for thought summaries (see llm.WithReasoning); only with
// an effort, as models that don't think may reject a thinking config.
func (g *GenAI) config(system string, reasoning bool) *genai.GenerateContentConfig {
	thinking := thinkingConfig(g.model, g.effort)
	if thinking != nil && reasoning {
		thinking.IncludeThoughts = true
	}
	if system == "" && thinking == nil {
		return nil
	}
	cfg := &genai.GenerateContentConfig{ThinkingConfig: thinking}
	if system != "" {
		cfg.SystemInstruction = &genai.Content{Parts: []*genai.Part{{Text: system}}}
	}
	return cfg
}

// gemini25Budgets are the thinking budgets for each effort on Gemini 2.5,
// which takes a budget but not a level. 24576 is the most Flash accepts.
var gemini25Budgets = map[string]int32{"low": 1024, "medium": 8192, "high": 24576}

// thinkingConfig maps effort to model's thinking setting: a level on
// Gemini 3 and later, a token budget on Gemini 2.5. Older models don't
// think and may reject either.
func thinkingConfig(model, effort string) *genai.ThinkingConfig {
	if effort == "" {
		return nil
	}
	// The name is the last part of a path: models/..., or a Vertex AI
	// resource name (publishers/google/models/..., projects/.../models/...).
	m := strings.ToLower(model)
	m = m[strings.LastIndex(m, "/")+1:]
	if strings.HasPrefix(m, "gemini-2.5") {
		budget := gemini25Budgets[effort]
		return &genai.ThinkingConfig{ThinkingBudget: &budget}
	}
	return &genai.ThinkingConfig{ThinkingLevel: genai.ThinkingLevel(strings.ToUpper(effort))}
}

func New(ctx context.Context, model, effort string, config genai.ClientConfig) (*GenAI, error) {
	client, err := genai.NewClient(ctx, &config)
	if err != nil {
		return nil, err
	}

	return &GenAI{
		client: client,
		model:  model,
		effort: effort,
	}, nil
}

// HTTPClient returns the underlying HTTP client configured on the GenAI client.
func (g *GenAI) HTTPClient() *http.Client {
	if g.client == nil {
		return nil
	}

	return g.client.ClientConfig().HTTPClient
}

func (g *GenAI) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errChan := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(errChan)

		// Check if context is already cancelled before starting
		if ctx.Err() != nil {
			errChan <- ctx.Err()
			return
		}

		contents := genai.Text(prompt)
		wantReasoning := llm.WantsReasoning(ctx)
		stream := g.client.Models.GenerateContentStream(ctx, g.model, contents, g.config(system, wantReasoning))

		var usage *llm.Usage
		var end ending
		var truncated, answered bool
		for resp, err := range stream {
			select {
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			default:
			}

			if err != nil {
				errChan <- err
				return
			}

			if resp.UsageMetadata != nil {
				usage = usageOf(resp.UsageMetadata)
			}

			end.read(resp)
			truncated = truncated || atLimit(resp)

			for _, part := range parts(resp) {
				chunk := llm.Response{Time: time.Now()}
				switch {
				case !part.Thought:
					chunk.Content = part.Text
				case wantReasoning:
					chunk.Reasoning = part.Text
				}
				if chunk.Content == "" && chunk.Reasoning == "" {
					continue
				}
				answered = answered || chunk.Content != ""

				// Send response, but also watch for cancellation
				select {
				case out <- chunk:
				case <-ctx.Done():
					errChan <- ctx.Err()
					return
				}
			}
		}

		// Sent before an error too: the call is billed without an answer.
		if usage != nil || truncated {
			select {
			case out <- llm.Response{Usage: usage, Truncated: truncated, Time: time.Now()}:
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			}
		}

		switch {
		case end.finish != "" && answered:
		case ctx.Err() != nil:
			errChan <- ctx.Err()
		case end.finish == "" && end.block == "":
			// The SDK takes a connection that closes early for the end.
			errChan <- errEndedEarly
		default:
			errChan <- end.noAnswer()
		}
	}()

	return out, errChan
}

func (g *GenAI) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	result, err := g.client.Models.GenerateContent(ctx, g.model, genai.Text(prompt), g.config(system, llm.WantsReasoning(ctx)))
	if err != nil {
		return llm.Response{}, fmt.Errorf("genai request failed: %w", err)
	}

	if result == nil {
		return llm.Response{}, fmt.Errorf("no response from LLM")
	}

	var text, reasoning strings.Builder
	for _, part := range parts(result) {
		switch {
		case !part.Thought:
			text.WriteString(part.Text)
		case llm.WantsReasoning(ctx):
			reasoning.WriteString(part.Text)
		}
	}

	resp := llm.Response{
		Content:   text.String(),
		Reasoning: reasoning.String(),
		Time:      time.Now(),
		Usage:     usageOf(result.UsageMetadata),
		Truncated: atLimit(result),
	}
	if resp.Content == "" {
		// The thinking and usage are kept: they may say why there's no
		// answer, as when the model reached its output limit thinking.
		var end ending
		end.read(result)
		return resp, end.noAnswer()
	}

	return resp, nil
}

// errEndedEarly is a stream that closed before Gemini gave a finish reason
// or said it blocked the prompt.
var errEndedEarly = errors.New("gemini stream ended before the response completed")

// ending is why a response ended, each reason "" until one is given.
type ending struct {
	finish genai.FinishReason
	// block is why Gemini refused the prompt; it then sends no candidate.
	block genai.BlockedReason
}

// read takes the reasons resp gives. A stream can give them in any of its
// chunks, so one without them leaves e as it was.
func (e *ending) read(resp *genai.GenerateContentResponse) {
	if len(resp.Candidates) > 0 && resp.Candidates[0].FinishReason != "" {
		e.finish = resp.Candidates[0].FinishReason
	}
	if resp.PromptFeedback != nil && resp.PromptFeedback.BlockReason != "" {
		e.block = resp.PromptFeedback.BlockReason
	}
}

// noAnswer is the error for a response that ended without an answer.
func (e *ending) noAnswer() error {
	if e.block != "" {
		return fmt.Errorf("gemini blocked the prompt: %s", e.block)
	}

	finish := string(e.finish)
	if finish == "" {
		finish = "none"
	}

	return fmt.Errorf("no text in gemini response (finish reason: %s)", finish)
}

// parts returns the parts of resp's first candidate, without null ones.
func parts(resp *genai.GenerateContentResponse) []*genai.Part {
	if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return nil
	}

	return slices.DeleteFunc(resp.Candidates[0].Content.Parts, func(p *genai.Part) bool { return p == nil })
}

// atLimit says whether the answer stopped because it reached the output
// token limit.
func atLimit(resp *genai.GenerateContentResponse) bool {
	return len(resp.Candidates) > 0 && resp.Candidates[0].FinishReason == genai.FinishReasonMaxTokens
}

// usageOf converts Gemini's usage, or returns nil without one. The prompt
// count includes cached tokens; thinking is in the total, not the output.
func usageOf(md *genai.GenerateContentResponseUsageMetadata) *llm.Usage {
	if md == nil {
		return nil
	}
	// The tool-use prompt is input, billed as such; left out, it would
	// pass for thinking in what the total holds beyond input and output.
	input := int64(md.PromptTokenCount) + int64(md.ToolUsePromptTokenCount)
	// Without a total, thinking would look like part of the output and
	// go unpriced (see llm.Usage.ThinkingTokens): sum the counts instead.
	total := int64(md.TotalTokenCount)
	if total == 0 {
		total = input + int64(md.CandidatesTokenCount) + int64(md.ThoughtsTokenCount)
	}
	return &llm.Usage{
		InputTokens:       input,
		OutputTokens:      int64(md.CandidatesTokenCount),
		TotalTokens:       total,
		CachedInputTokens: int64(md.CachedContentTokenCount),
		ReasoningTokens:   int64(md.ThoughtsTokenCount),
	}
}
