package anthropic

import (
	"bufio"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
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

// errDisconnected wraps a stream's read failure when the connection broke
// before the answer ended (see generateOnce).
var errDisconnected = errors.New("the connection broke before the answer ended")

type Anthropic struct {
	model string
	// effort is low, medium or high; "" leaves thinking to the model.
	effort     string
	client     anthropic.Client
	httpClient *http.Client

	// retryWait is the wait before Generate's first retry; 0 is
	// defaultRetryWait.
	retryWait time.Duration

	// capMu guards outputLimit, the model's output limit once looked up.
	capMu       sync.Mutex
	outputLimit int64
}

// outputCap is the max_tokens to send: maxTokens, or the model's own limit
// when that is lower, looked up from the Models API once. When the lookup
// fails, as through a gateway that doesn't serve it, a model known to take
// maxTokens gets it and any other fallbackMaxTokens; the lookup is tried
// again on the next call, though a limit another call cached meanwhile
// wins over the guess. The lock covers only the cached limit: a call
// waits on no other call's lookup, and the lookup has its own deadline.
func (a *Anthropic) outputCap(ctx context.Context) int64 {
	a.capMu.Lock()
	limit := a.outputLimit
	a.capMu.Unlock()
	if limit == 0 {
		lookupCtx, cancel := context.WithTimeout(ctx, modelLookupTimeout)
		info, err := a.client.Models.Get(lookupCtx, a.model, anthropic.ModelGetParams{})
		cancel()
		if err != nil || info.MaxTokens <= 0 {
			// Another call may have cached the limit meanwhile.
			a.capMu.Lock()
			limit = a.outputLimit
			a.capMu.Unlock()
			if limit > 0 {
				return min(maxTokens, limit)
			}
			if takesMaxTokens(a.model) {
				return maxTokens
			}
			return fallbackMaxTokens
		}
		limit = info.MaxTokens
		a.capMu.Lock()
		a.outputLimit = limit
		a.capMu.Unlock()
	}
	return min(maxTokens, limit)
}

// modelLookupTimeout bounds outputCap's lookup, so a stalled one doesn't
// use up the call's own time.
const modelLookupTimeout = 10 * time.Second

// claudeVersion reads the family and version of a "claude-<family>-N" or
// "claude-<family>-N-M" model name, with or without a date after it; any
// other name is unknown.
var claudeVersion = regexp.MustCompile(`^claude-([a-z]+)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$`)

// firstWithMaxTokens is, per family, the first version known to take
// maxTokens of output (Opus 4.1 takes 32k).
var firstWithMaxTokens = map[string][2]int{
	"opus":   {4, 5},
	"sonnet": {4, 5},
	"haiku":  {4, 5},
	"fable":  {5, 0},
	"mythos": {5, 0},
}

// takesMaxTokens reports whether model is known to take maxTokens of
// output.
func takesMaxTokens(model string) bool {
	m := claudeVersion.FindStringSubmatch(model)
	if m == nil {
		return false
	}
	first, ok := firstWithMaxTokens[m[1]]
	if !ok {
		return false
	}
	major, err := strconv.Atoi(m[2])
	if err != nil {
		return false
	}
	minor := 0
	if m[3] != "" {
		if minor, err = strconv.Atoi(m[3]); err != nil {
			return false
		}
	}
	return major > first[0] || major == first[0] && minor >= first[1]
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
		Model: a.model,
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

// askReasoning makes params return the thinking as a summary when ctx asks
// for it (see llm.WithReasoning): models from Opus 4.7 on omit it unless
// asked. Only with an effort, which turns on adaptive thinking: setting
// thinking without one would turn it on for models that otherwise answer
// without it, and older models reject adaptive thinking.
func (a *Anthropic) askReasoning(ctx context.Context, params *anthropic.MessageNewParams) {
	if params.Thinking.OfAdaptive != nil && llm.WantsReasoning(ctx) {
		params.Thinking.OfAdaptive.Display = anthropic.ThinkingConfigAdaptiveDisplaySummarized
	}
}

func New(model, apiKey, effort string) *Anthropic {
	httpClient := llm.HTTPClient()
	client := anthropic.NewClient(option.WithAPIKey(apiKey), option.WithHTTPClient(httpClient))
	return &Anthropic{
		model:      model,
		effort:     effort,
		client:     client,
		httpClient: httpClient,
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
		a.askReasoning(ctx, &params)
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
		var end ending
		var stopped, answered bool
		// The thinking is sent only when asked for: models up to Opus and
		// Sonnet 4.6 send it regardless. Each block's first text, at its
		// start or in a delta, starts a paragraph after an earlier block's.
		wantReasoning := llm.WantsReasoning(ctx)
		var reasoned, newBlock bool
		thinking := func(text string) string {
			if !wantReasoning || text == "" {
				return ""
			}
			if reasoned && newBlock {
				text = "\n\n" + text
			}
			reasoned, newBlock = true, false
			return text
		}
		for stream.Next() {
			select {
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			default:
			}

			event := stream.Current()
			var resp llm.Response
			switch ev := event.AsAny().(type) {
			case anthropic.MessageStopEvent:
				stopped = true
			case anthropic.ContentBlockStartEvent:
				switch ev.ContentBlock.Type {
				case "text":
					resp.Content = ev.ContentBlock.Text
				case "thinking":
					newBlock = true
					resp.Reasoning = thinking(ev.ContentBlock.Thinking)
				}
			case anthropic.MessageStartEvent:
				u := ev.Message.Usage
				counts.input, counts.cacheRead, counts.cacheWrite = u.InputTokens, u.CacheReadInputTokens, u.CacheCreationInputTokens
				counts.output = u.OutputTokens
				usage = counts.usage()
			case anthropic.MessageDeltaEvent:
				end.read(ev.Delta.StopReason)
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
				switch delta := ev.Delta.AsAny().(type) {
				case anthropic.TextDelta:
					resp.Content = delta.Text
				case anthropic.ThinkingDelta:
					resp.Reasoning = thinking(delta.Thinking)
				}
			}

			if resp.Content == "" && resp.Reasoning == "" {
				continue
			}
			answered = answered || strings.TrimSpace(resp.Content) != ""
			resp.Time = time.Now()

			select {
			case out <- resp:
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			}
		}

		// Sent before an error too: the call is still billed.
		if usage != nil || end.truncated {
			select {
			case out <- llm.Response{Usage: usage, Truncated: end.truncated, Time: time.Now()}:
			case <-ctx.Done():
				errChan <- ctx.Err()
				return
			}
		}

		if err := stream.Err(); err != nil {
			errChan <- err
		} else if !stopped {
			errChan <- errEndedEarly
		} else if err := end.check(answered); err != nil {
			errChan <- err
		}
	}()

	return out, errChan
}

func (a *Anthropic) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	params := a.params(system, prompt)
	a.askReasoning(ctx, &params)
	params.MaxTokens = a.outputCap(ctx)
	wait := a.retryWait
	if wait <= 0 {
		wait = defaultRetryWait
	}
	for attempt := 0; ; attempt++ {
		resp, err := a.generateOnce(ctx, params)
		if !llm.WantsReasoning(ctx) {
			resp.Reasoning = ""
		}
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
// or a stream that ended early, closed or broken. The SDK retried these for the plain request
// Generate used to send, but can't once a stream's 2xx has arrived. An
// error with another status was the SDK's to retry, and it has.
func retryable(err error) bool {
	if errors.Is(err, errEndedEarly) || errors.Is(err, errDisconnected) {
		return true
	}
	var apiErr *anthropic.Error

	if !errors.As(err, &apiErr) || !success(apiErr.StatusCode) {
		return false
	}
	t := apiErr.Type()

	return t == anthropic.ErrorTypeOverloadedError || t == anthropic.ErrorTypeAPIError
}

// success reports whether status opens a stream, as the SDK takes it.
func success(status int) bool { return status >= 200 && status < 300 }

// readFailure reports whether err, from a stream whose response arrived,
// is the body failing to arrive, not a response that is wrong and would be
// wrong again: an error event, an event that doesn't parse, an event line
// too long to read or a body that doesn't decompress. A broken connection,
// a reset or an HTTP/2 stream reset each reach the reader as a different
// error, some unexported, so none is named.
func readFailure(err error) bool {
	var apiErr *anthropic.Error
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	var flateErr flate.CorruptInputError
	switch {
	case errors.As(err, &apiErr), errors.As(err, &syntaxErr), errors.As(err, &typeErr), errors.As(err, &flateErr):
		return false
	}

	return !errors.Is(err, bufio.ErrTooLong) && !errors.Is(err, gzip.ErrHeader) && !errors.Is(err, gzip.ErrChecksum)
}

// generateOnce streams the call and puts the message together: see
// maxTokens. A stream also keeps the connection busy through a long answer.
func (a *Anthropic) generateOnce(ctx context.Context, params anthropic.MessageNewParams) (llm.Response, error) {
	// opened is whether the request's last attempt got a 2xx: a failure
	// after it is the body's, which only Generate can retry; one before
	// it the SDK has retried already.
	var opened bool
	recordOpened := option.WithMiddleware(func(r *http.Request, next option.MiddlewareNext) (*http.Response, error) {
		resp, err := next(r)
		opened = err == nil && resp != nil && success(resp.StatusCode)
		return resp, err
	})

	stream := a.client.Messages.NewStreaming(ctx, params, contextWindowBeta, recordOpened)
	defer func() { _ = stream.Close() }()
	var message anthropic.Message
	var started, stopped bool
	// Accumulate keeps only the last delta's stop reason, which can be
	// missing, so each one is read here.
	var end ending
	for stream.Next() {
		event := stream.Current()
		if err := message.Accumulate(event); err != nil {
			return llm.Response{}, fmt.Errorf("anthropic response: %w", err)
		}

		switch ev := event.AsAny().(type) {
		case anthropic.MessageStartEvent:
			started = true
		case anthropic.MessageDeltaEvent:
			end.read(ev.Delta.StopReason)
		case anthropic.MessageStopEvent:
			stopped = true
		}
	}

	// Returned with an error too: the call is still billed.
	var usage *llm.Usage
	if started {
		usage = usageCounts{
			input:      message.Usage.InputTokens,
			cacheRead:  message.Usage.CacheReadInputTokens,
			cacheWrite: message.Usage.CacheCreationInputTokens,
			output:     message.Usage.OutputTokens,
		}.usage()
	}

	if err := stream.Err(); err != nil {
		if opened && !stopped && ctx.Err() == nil && readFailure(err) {
			err = fmt.Errorf("%w: %w", errDisconnected, err)
		}
		return llm.Response{Usage: usage}, fmt.Errorf("anthropic request failed: %w", err)
	}

	if !stopped {
		return llm.Response{Usage: usage}, errEndedEarly
	}

	// Thinking blocks can come before the text, and the text can be split
	// across several blocks, so join every text block.
	var text strings.Builder
	var reasoning []string
	types := make([]string, 0, len(message.Content))
	for _, block := range message.Content {
		types = append(types, block.Type)
		switch b := block.AsAny().(type) {
		case anthropic.TextBlock:
			text.WriteString(b.Text)
		case anthropic.ThinkingBlock:
			if b.Thinking != "" {
				reasoning = append(reasoning, b.Thinking)
			}
		}
	}

	answered := strings.TrimSpace(text.String()) != ""
	err := end.check(answered)
	if !answered {
		err = fmt.Errorf("%w (content blocks: %s)", err, cmp.Or(strings.Join(types, ", "), "none"))
	}

	// All of it is returned with an error too: it may say why there's no
	// answer, as when the model reached its output limit thinking.
	return llm.Response{
		Content:   text.String(),
		Reasoning: strings.Join(reasoning, "\n\n"),
		Time:      time.Now(),
		Usage:     usage,
		Truncated: end.truncated,
	}, err
}

// ending is why a response ended. A stream can send more than one
// message_delta; one without a stop reason leaves it as it was.
type ending struct {
	stop anthropic.StopReason // the last one given, "" until then
	// truncated is whether any reason given was a limit.
	truncated bool
}

func (e *ending) read(r anthropic.StopReason) {
	if r == "" {
		return
	}

	e.stop = r
	e.truncated = e.truncated || atLimit(r)
}

// check returns an error unless the response ended with an answer that is
// whole, or cut only at a limit, which Truncated reports. answered says
// whether it had any text. A response that gives no reason is taken as
// whole: its message_stop event arrived.
func (e *ending) check(answered bool) error {
	stop := cmp.Or(string(e.stop), "none")

	if !answered {
		return fmt.Errorf("no text in anthropic response (stop reason: %s)", stop)
	}

	switch e.stop {
	case "", anthropic.StopReasonEndTurn, anthropic.StopReasonStopSequence:
		return nil
	}
	if atLimit(e.stop) {
		return nil
	}

	return fmt.Errorf("anthropic stopped before the end of its answer (stop reason: %s)", stop)
}

// contextWindowBeta makes a model older than Claude Sonnet 4.5 stop at its
// context window, as newer ones do, instead of rejecting a request whose
// prompt and max_tokens together pass it: a larger max_tokens would
// otherwise shrink the prompt such a model takes. atLimit reports the stop.
var contextWindowBeta = option.WithHeaderAdd("anthropic-beta", anthropic.AnthropicBetaModelContextWindowExceeded2025_08_26)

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
