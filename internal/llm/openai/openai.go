package openai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

type OpenAI struct {
	model string
	// effort is low, medium or high; "" leaves reasoning to the model.
	effort     string
	client     openai.Client
	httpClient *http.Client
}

func applySystem(params *responses.ResponseNewParams, system string) {
	if system != "" {
		params.Instructions = openai.String(system)
	}
}

// params builds a request. Only reasoning models (gpt-5, o-series) accept
// an effort; others may reject the request.
//
// The prompt goes as one user message, built as sharedParams builds its
// first, so a later call that shares it sends the same input up to there.
// On GPT-5.6 and later, explicit cache mode is on with no breakpoint unless
// the model shares prompts and ctx is marked with llm.WithWillShare, so
// one-shot calls don't pay to write their prompt to the cache.
func (o *OpenAI) params(ctx context.Context, system, prompt string) responses.ResponseNewParams {
	cache := supportsExplicitCache(o.model) && o.SharesPrompts() && llm.WillShare(ctx)
	return o.paramsFor(system, responses.ResponseNewParamsInputUnion{OfInputItemList: responses.ResponseInputParam{
		userMessage(prompt, cache),
	}})
}

// sharedParams builds a request whose input is shared, then prompt, each a
// user message. GPT-6.2 and later put the instructions after the input, so
// the calls' different system prompts don't break the match. On GPT-5.6 and
// later, explicit cache mode puts a breakpoint on shared only, so OpenAI
// reads the earlier call's cache entry there and doesn't pay to write
// prompt to the cache.
func (o *OpenAI) sharedParams(system, shared, prompt string) responses.ResponseNewParams {
	return o.paramsFor(system, responses.ResponseNewParamsInputUnion{OfInputItemList: responses.ResponseInputParam{
		userMessage(shared, supportsExplicitCache(o.model)),
		userMessage(prompt, false),
	}})
}

func userMessage(text string, cacheBreakpoint bool) responses.ResponseInputItemUnionParam {
	part := &responses.ResponseInputTextParam{Text: text}
	if cacheBreakpoint {
		part.PromptCacheBreakpoint = responses.NewResponseInputTextPromptCacheBreakpointParam()
	}

	return responses.ResponseInputItemParamOfMessage(responses.ResponseInputMessageContentListParam{
		{OfInputText: part},
	}, responses.EasyInputMessageRoleUser)
}

func (o *OpenAI) paramsFor(system string, input responses.ResponseNewParamsInputUnion) responses.ResponseNewParams {
	params := responses.ResponseNewParams{
		Input: input,
		Model: openai.ChatModel(o.model),
	}
	applySystem(&params, system)

	if o.effort != "" {
		params.Reasoning = shared.ReasoningParam{Effort: shared.ReasoningEffort(o.effort)}
	}

	if supportsExplicitCache(o.model) {
		params.PromptCacheOptions = responses.ResponseNewParamsPromptCacheOptions{Mode: "explicit"}
	}

	return params
}

func New(model, apiKey, effort string) *OpenAI {
	httpClient := llm.HTTPClient()
	client := openai.NewClient(option.WithAPIKey(apiKey), option.WithHTTPClient(httpClient))
	return &OpenAI{
		model:      model,
		effort:     effort,
		client:     client,
		httpClient: httpClient,
	}
}

func (o *OpenAI) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errChan := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(errChan)

		if ctx.Err() != nil {
			errChan <- ctx.Err()
			return
		}

		params := o.params(ctx, system, prompt)

		stream := o.client.Responses.NewStreaming(ctx, params)
		// Runs before close(errChan). The send must not block: errChan may
		// already hold an earlier error that nobody reads, so the first wins.
		defer func() {
			if err := stream.Close(); err != nil {
				select {
				case errChan <- fmt.Errorf("close stream: %w", err):
				default:
				}
			}
		}()

		var usage *llm.Usage
		var truncated bool
		for stream.Next() {
			select {
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			default:
			}

			event := stream.Current()
			switch event.Type {
			case "response.completed":
				usage = usageOf(event.AsResponseCompleted().Response.Usage)
				continue
			case "response.incomplete":
				resp := event.AsResponseIncomplete().Response
				usage = usageOf(resp.Usage)
				truncated = atLimit(resp)
				continue
			}

			if event.Type != "response.output_text.delta" {
				continue
			}

			delta := event.AsResponseOutputTextDelta()
			if delta.Delta == "" {
				continue
			}

			select {
			case out <- llm.Response{
				Content: delta.Delta,
				Time:    time.Now(),
			}:
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			}
		}

		if err := stream.Err(); err != nil {
			errChan <- err
		} else if usage != nil || truncated {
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

func (o *OpenAI) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	return o.generate(ctx, o.params(ctx, system, prompt))
}

// SharesPrompts reports whether the model can read a shared prompt from
// another call's cache (see llm.Sharer): only one that puts the
// instructions after the input, which OpenAI's docs say GPT-6.2 and later
// do. On others the calls' different instructions come first, so sharing
// would only make the call longer.
func (o *OpenAI) SharesPrompts() bool { return instructionsAfterInput(o.model) }

// gptVersion reads the version of a "gpt-N" or "gpt-N.M" model name, alone
// or followed by "-"; any other name, a fine-tuned model's say, is unknown.
var gptVersion = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:-|$)`)

// instructionsAfterInput reports whether model is known to be GPT-6.2 or
// later.
func instructionsAfterInput(model string) bool { return gptAtLeast(model, 6, 2) }

// supportsExplicitCache reports whether model is known to be GPT-5.6 or
// later, the earliest models that accept prompt_cache_options and
// prompt_cache_breakpoint.
func supportsExplicitCache(model string) bool { return gptAtLeast(model, 5, 6) }

func gptAtLeast(model string, minMajor, minMinor int) bool {
	m := gptVersion.FindStringSubmatch(model)
	if m == nil {
		return false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return false
	}
	minor := 0
	if m[2] != "" {
		if minor, err = strconv.Atoi(m[2]); err != nil {
			return false
		}
	}
	return major > minMajor || major == minMajor && minor >= minMinor
}

// GenerateShared sends shared and prompt as two messages (see sharedParams).
// A call over the model's context window wraps llm.ErrPromptTooLong.
func (o *OpenAI) GenerateShared(ctx context.Context, system, shared, prompt string) (llm.Response, error) {
	resp, err := o.generate(ctx, o.sharedParams(system, shared, prompt))
	var apiErr *openai.Error
	if errors.As(err, &apiErr) && apiErr.Code == "context_length_exceeded" {
		err = fmt.Errorf("%w: %w", llm.ErrPromptTooLong, err)
	}
	return resp, err
}

func (o *OpenAI) generate(ctx context.Context, params responses.ResponseNewParams) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	resp, err := o.client.Responses.New(ctx, params)
	if err != nil {
		return llm.Response{}, fmt.Errorf("openai request failed: %w", err)
	}

	text := resp.OutputText()
	if text == "" {
		return llm.Response{}, fmt.Errorf("no response from LLM")
	}

	return llm.Response{
		Content:   text,
		Time:      time.Now(),
		Usage:     usageOf(resp.Usage),
		Truncated: atLimit(*resp),
	}, nil
}

// atLimit says whether the response stopped because it reached the output
// token limit.
func atLimit(r responses.Response) bool {
	return r.Status == responses.ResponseStatusIncomplete && r.IncompleteDetails.Reason == "max_output_tokens"
}

// usageOf converts OpenAI's usage. Its input count includes cached tokens,
// and its output count includes reasoning.
func usageOf(u responses.ResponseUsage) *llm.Usage {
	return &llm.Usage{
		InputTokens:       u.InputTokens,
		OutputTokens:      u.OutputTokens,
		TotalTokens:       u.TotalTokens,
		CachedInputTokens: u.InputTokensDetails.CachedTokens,
		CacheWriteTokens:  u.InputTokensDetails.CacheWriteTokens,
	}
}
