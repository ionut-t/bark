package anthropic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/ionut-t/bark/v2/internal/llm"
)

// maxTokens caps a call's output, thinking included: on a large prompt
// thinking alone can use 16k and leave nothing for the answer. The SDK
// sends no cap over about 21k without streaming, so Generate streams too.
// A model whose own limit is lower gets its limit (see outputCap).
const maxTokens = 64_000

// fallbackMaxTokens is the cap when the model's limit can't be looked up:
// the one every call had before, which the models Bark knows of accept.
const fallbackMaxTokens = 16_000

// errEndedEarly is returned when a stream ends without its message_stop
// event, as when the connection closes cleanly mid-answer: what arrived
// isn't the whole answer.
var errEndedEarly = errors.New("the anthropic stream ended before the answer did")

type Anthropic struct {
	model string
	// effort is low, medium or high; "" leaves thinking to the model.
	effort string
	client anthropic.Client

	// retryWait is the wait before Generate's first retry; 0 is
	// defaultRetryWait.
	retryWait time.Duration

	// capMu guards outputLimit, the model's output limit once looked up.
	capMu       sync.Mutex
	outputLimit int64
}

// outputCap is the max_tokens to send: maxTokens, or the model's own limit
// when that is lower, looked up from the Models API once. A failed lookup
// gives fallbackMaxTokens and is tried again on the next call.
func (a *Anthropic) outputCap(ctx context.Context) int64 {
	a.capMu.Lock()
	defer a.capMu.Unlock()
	if a.outputLimit == 0 {
		info, err := a.client.Models.Get(ctx, a.model, anthropic.ModelGetParams{})
		if err != nil || info.MaxTokens <= 0 {
			return fallbackMaxTokens
		}
		a.outputLimit = info.MaxTokens
	}
	return min(maxTokens, a.outputLimit)
}

func applySystem(params *anthropic.MessageNewParams, system string) {
	if system != "" {
		params.System = []anthropic.TextBlockParam{{Text: system}}
	}
}

// params builds a request. An effort also turns on adaptive thinking: some
// models (Opus 4.6-4.8) don't think unless asked, and effort alone would
// leave them answering without it.
func (a *Anthropic) params(system, prompt string) anthropic.MessageNewParams {
	params := anthropic.MessageNewParams{
		Model:     anthropic.Model(a.model),
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(prompt)),
		},
	}
	applySystem(&params, system)
	if a.effort != "" {
		params.OutputConfig = anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffort(a.effort)}
		params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
	}
	return params
}

func New(model, apiKey, effort string) *Anthropic {
	client := anthropic.NewClient(option.WithAPIKey(apiKey))
	return &Anthropic{
		model:  model,
		effort: effort,
		client: client,
	}
}

func (a *Anthropic) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errChan := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(errChan)

		if ctx.Err() != nil {
			errChan <- ctx.Err()
			return
		}

		params := a.params(system, prompt)
		params.MaxTokens = a.outputCap(ctx)

		stream := a.client.Messages.NewStreaming(ctx, params, contextWindowBeta)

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
		var counts usageCounts
		var truncated, stopped bool
		for stream.Next() {
			select {
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			default:
			}

			event := stream.Current()
			switch ev := event.AsAny().(type) {
			case anthropic.MessageStopEvent:
				stopped = true
			case anthropic.MessageStartEvent:
				u := ev.Message.Usage
				counts.input, counts.cacheRead, counts.cacheWrite = u.InputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens
				usage = counts.usage()
			case anthropic.MessageDeltaEvent:
				// There can be more than one delta; a later one without a
				// stop reason doesn't undo the cut.
				truncated = truncated || atLimit(ev.Delta.StopReason)
				counts.output = ev.Usage.OutputTokens
				// The delta carries up-to-date cumulative input counts when
				// the API sends them; otherwise keep the message_start values.
				if ev.Usage.InputTokens > 0 {
					counts.input = ev.Usage.InputTokens
				}
				if ev.Usage.CacheReadInputTokens > 0 {
					counts.cacheRead = ev.Usage.CacheReadInputTokens
				}
				if ev.Usage.CacheCreationInputTokens > 0 {
					counts.cacheWrite = ev.Usage.CacheCreationInputTokens
				}
				usage = counts.usage()
			case anthropic.ContentBlockDeltaEvent:
				textDelta, ok := ev.Delta.AsAny().(anthropic.TextDelta)
				if !ok || textDelta.Text == "" {
					continue
				}

				select {
				case out <- llm.Response{Content: textDelta.Text, Time: time.Now()}:
				case <-ctx.Done():
					errChan <- ctx.Err()
					return
				}
			}
		}

		if err := stream.Err(); err != nil {
			errChan <- err
		} else if !stopped {
			errChan <- errEndedEarly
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

func (a *Anthropic) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	params := a.params(system, prompt)
	params.MaxTokens = a.outputCap(ctx)
	wait := a.retryWait
	if wait <= 0 {
		wait = defaultRetryWait
	}
	for attempt := 0; ; attempt++ {
		resp, err := a.generateOnce(ctx, params)
		if err == nil || attempt == streamRetries || !retryable(err) {
			return resp, err
		}
		select {
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		case <-time.After(wait << attempt):
		}
	}
}

// streamRetries is how many more times Generate tries a call that failed
// mid-stream (see retryable): as many as the SDK retries a request.
const streamRetries = 2

// defaultRetryWait is the wait before Generate's first retry; it doubles
// for each one after.
const defaultRetryWait = time.Second

// retryable reports whether err is a failure Generate tries again: an
// overload or server error sent as an event once the stream had started,
// or a stream that ended early. The SDK retried both for the plain request
// Generate used to send, but can't once a stream's 200 has arrived. An
// error with another status was the SDK's to retry, and it has.
func retryable(err error) bool {
	if errors.Is(err, errEndedEarly) {
		return true
	}
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusOK {
		return false
	}
	t := apiErr.Type()
	return t == anthropic.ErrorTypeOverloadedError || t == anthropic.ErrorTypeAPIError
}

// generateOnce streams the call and puts the message together: see
// maxTokens. A stream also keeps the connection busy through a long answer.
func (a *Anthropic) generateOnce(ctx context.Context, params anthropic.MessageNewParams) (llm.Response, error) {
	stream := a.client.Messages.NewStreaming(ctx, params, contextWindowBeta)
	defer func() { _ = stream.Close() }()
	var message anthropic.Message
	var stopped, truncated bool
	for stream.Next() {
		event := stream.Current()
		if err := message.Accumulate(event); err != nil {
			return llm.Response{}, fmt.Errorf("anthropic response: %w", err)
		}
		switch ev := event.AsAny().(type) {
		case anthropic.MessageDeltaEvent:
			// Accumulate keeps only the last delta's stop reason; a later
			// one without a reason doesn't undo the cut.
			truncated = truncated || atLimit(ev.Delta.StopReason)
		case anthropic.MessageStopEvent:
			stopped = true
		}
	}
	if err := stream.Err(); err != nil {
		return llm.Response{}, fmt.Errorf("anthropic request failed: %w", err)
	}
	if !stopped {
		return llm.Response{}, errEndedEarly
	}

	// Thinking blocks can come before the text, and the text can be split
	// across several blocks, so join every text block.
	var text strings.Builder
	types := make([]string, 0, len(message.Content))
	for _, block := range message.Content {
		types = append(types, block.Type)
		if tb, ok := block.AsAny().(anthropic.TextBlock); ok {
			text.WriteString(tb.Text)
		}
	}
	if text.Len() == 0 {
		blocks := "none"
		if len(types) > 0 {
			blocks = strings.Join(types, ", ")
		}
		reason := string(message.StopReason)
		if truncated && !atLimit(message.StopReason) {
			reason = string(anthropic.StopReasonMaxTokens)
		}
		return llm.Response{}, fmt.Errorf("no text in anthropic response (content blocks: %s; stop reason: %s)", blocks, reason)
	}

	return llm.Response{
		Content: text.String(),
		Time:    time.Now(),
		Usage: usageCounts{
			input:      message.Usage.InputTokens,
			cacheRead:  message.Usage.CacheReadInputTokens,
			cacheWrite: message.Usage.CacheCreationInputTokens,
			output:     message.Usage.OutputTokens,
		}.usage(),
		Truncated: truncated || atLimit(message.StopReason),
	}, nil
}

// contextWindowBeta makes a model older than Claude Sonnet 4.5 stop at its
// context window, as newer ones do, instead of rejecting a request whose
// prompt and max_tokens together pass it: a larger max_tokens would
// otherwise shrink the prompt such a model takes. atLimit reports the stop.
var contextWindowBeta = option.WithHeaderAdd("anthropic-beta", string(anthropic.AnthropicBetaModelContextWindowExceeded2025_08_26))

// atLimit says whether the model stopped because it ran out of room for
// its answer.
func atLimit(r anthropic.StopReason) bool {
	return r == anthropic.StopReasonMaxTokens || r == anthropic.StopReasonModelContextWindowExceeded
}

// usageCounts are Anthropic's token counts. Its input count leaves out the
// tokens read from and written to the cache; output includes thinking.
type usageCounts struct {
	input, cacheRead, cacheWrite, output int64
}

func (c usageCounts) usage() *llm.Usage {
	in := c.input + c.cacheRead + c.cacheWrite
	return &llm.Usage{
		InputTokens:       in,
		OutputTokens:      c.output,
		TotalTokens:       in + c.output,
		CachedInputTokens: c.cacheRead,
		CacheWriteTokens:  c.cacheWrite,
	}
}
