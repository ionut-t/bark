package genai

import (
	"context"
	"fmt"
	"net/http"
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
		var truncated bool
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

			if len(resp.Candidates) > 0 {
				truncated = truncated || atLimit(resp)
				if content := resp.Candidates[0].Content; content != nil {
					for _, part := range content.Parts {
						resp := llm.Response{Content: part.Text, Time: time.Now()}
						if part.Thought {
							resp.Content = ""
							if wantReasoning {
								resp.Reasoning = part.Text
							}
						}
						// Send response, but also watch for cancellation
						select {
						case out <- resp:
						case <-ctx.Done():
							errChan <- ctx.Err()
							return
						}
					}
				}
			}
		}

		if usage != nil || truncated {
			select {
			case out <- llm.Response{Usage: usage, Truncated: truncated, Time: time.Now()}:
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			}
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

	var reasoning string
	if llm.WantsReasoning(ctx) {
		reasoning = thoughts(result)
	}

	return llm.Response{
		Content:   result.Text(),
		Reasoning: reasoning,
		Time:      time.Now(),
		Usage:     usageOf(result.UsageMetadata),
		Truncated: atLimit(result),
	}, nil
}

// thoughts joins the thought summary parts of resp's first candidate,
// which Text leaves out.
func thoughts(resp *genai.GenerateContentResponse) string {
	if len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return ""
	}

	var text strings.Builder
	for _, part := range resp.Candidates[0].Content.Parts {
		if part.Thought {
			text.WriteString(part.Text)
		}
	}

	return text.String()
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
