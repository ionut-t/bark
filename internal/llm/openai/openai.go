package openai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/respjson"
	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/openai/openai-go/v3/responses"
	"github.com/openai/openai-go/v3/shared"
)

type OpenAI struct {
	provider string
	model    string
	// effort is low, medium or high; "" leaves reasoning to the model.
	effort     string
	client     openai.Client
	httpClient *http.Client
}

func (o *OpenAI) providerName() string {
	if o.provider == "" {
		return "openai"
	}
	return o.provider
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
// On GPT-5.6 and later (direct or OpenRouter openai/*), explicit cache mode is
// on with no breakpoint unless the model shares prompts and ctx is marked with
// llm.WithWillShare, so one-shot calls don't pay to write their prompt to the
// cache.
func (o *OpenAI) params(ctx context.Context, system, prompt string) responses.ResponseNewParams {
	cache := o.supportsExplicitCache() && o.SharesPrompts() && llm.WillShare(ctx)
	return o.paramsFor(system, responses.ResponseNewParamsInputUnion{OfInputItemList: responses.ResponseInputParam{
		userMessage(prompt, cache),
	}})
}

// sharedParams builds a request whose input is shared, then prompt, each a
// user message. GPT-6.2 and later put the instructions after the input, so
// the calls' different system prompts don't break the match. On GPT-5.6 and
// later (direct or OpenRouter openai/*), explicit cache mode puts a breakpoint
// on shared only, so OpenAI reads the earlier call's cache entry there and
// doesn't pay to write prompt to the cache.
func (o *OpenAI) sharedParams(system, shared, prompt string) responses.ResponseNewParams {
	return o.paramsFor(system, responses.ResponseNewParamsInputUnion{OfInputItemList: responses.ResponseInputParam{
		userMessage(shared, o.supportsExplicitCache()),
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
		Model: o.model,
	}
	applySystem(&params, system)

	if o.effort != "" {
		params.Reasoning = shared.ReasoningParam{Effort: shared.ReasoningEffort(o.effort)}
	}

	if o.supportsExplicitCache() {
		params.PromptCacheOptions = responses.ResponseNewParamsPromptCacheOptions{Mode: "explicit"}
	}

	return params
}

// askReasoning makes params return a summary of the reasoning when ctx asks
// for it (see llm.WithReasoning). Only with an effort, the one sign Bark
// has that the model reasons: others reject the setting. OpenAI's docs say
// an organization may need verifying first; OpenRouter passes the setting
// on to the models that take it, and sends other models' reasoning as
// reasoning text, asked for or not.
func (o *OpenAI) askReasoning(ctx context.Context, params *responses.ResponseNewParams) {
	if o.effort != "" && llm.WantsReasoning(ctx) {
		params.Reasoning.Summary = shared.ReasoningSummaryAuto
	}
}

func New(model, apiKey, effort string) *OpenAI {
	httpClient := llm.HTTPClient()
	client := openai.NewClient(option.WithAPIKey(apiKey), option.WithHTTPClient(httpClient))
	return &OpenAI{
		provider:   "openai",
		model:      model,
		effort:     effort,
		client:     client,
		httpClient: httpClient,
	}
}

// NewWithOptions creates a Responses API client for provider without reading
// OpenAI environment variables (OPENAI_BASE_URL, OPENAI_API_KEY,
// OPENAI_ORG_ID, OPENAI_PROJECT_ID, OPENAI_CUSTOM_HEADERS).
func NewWithOptions(provider, model, apiKey, effort string, opts ...option.RequestOption) *OpenAI {
	if provider == "" {
		provider = "openai"
	}
	httpClient := llm.HTTPClient()
	reqOpts := append([]option.RequestOption{
		option.WithEnvironmentProduction(),
		option.WithAPIKey(apiKey),
		option.WithHTTPClient(httpClient),
	}, opts...)
	client := openai.Client{
		Responses: responses.NewResponseService(reqOpts...),
	}
	return &OpenAI{
		provider:   provider,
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
		o.askReasoning(ctx, &params)

		// A summary the account may not have is no reason to lose the
		// answer: on its refusal, before anything was sent, ask again
		// without it and say why there is none (see refusalOf).
		noted := false
		for {
			refusal, err := o.streamOnce(ctx, params, noted, out)
			if refusal != "" && !noted {
				params.Reasoning.Summary = ""
				select {
				case out <- llm.Response{Reasoning: noSummaryNote(refusal), Time: time.Now()}:
				case <-ctx.Done():
					errChan <- ctx.Err()
					return
				}
				noted = true
				continue
			}
			if err != nil {
				errChan <- err
			}
			return
		}
	}()

	return out, errChan
}

// streamOnce streams one call with params to out. noted says a note on a
// refused summary went first. When the provider refuses the summary
// params asked for before anything was sent, as an HTTP error or as an
// error in the stream (OpenRouter opens the stream before the model's
// provider answers), it returns why, and sends nothing.
func (o *OpenAI) streamOnce(ctx context.Context, params responses.ResponseNewParams, noted bool, out chan<- llm.Response) (refusal string, err error) {
	stream := o.client.Responses.NewStreaming(ctx, params)
	var finished, sent, answered bool
	var blank string // the whitespace sent before any other text
	var unfinished error
	// A close error is reported only when nothing went wrong before it.
	defer func() {
		if cerr := stream.Close(); cerr != nil && !finished && err == nil && refusal == "" {
			err = fmt.Errorf("close stream: %w", cerr)
		}
	}()

	send := func(resp llm.Response) error {
		resp.Time = time.Now()
		select {
		case out <- resp:
			sent = true
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// The reasoning is sent only when asked for: OpenRouter sends it
	// regardless. part names the summary or text part the last of it came
	// from, so the next part starts a paragraph of its own; the deltas
	// don't end with a line break.
	wantReasoning := llm.WantsReasoning(ctx)
	var part string
	if noted {
		// The note came first: the reasoning starts a paragraph.
		part = noteKey
	}
	// final returns the reasoning of the last response, for a provider
	// that sent no deltas of it.
	final := func(resp responses.Response) string {
		if !wantReasoning || (part != "" && part != noteKey) {
			return ""
		}
		r := reasoningOf(resp)
		if r != "" && noted {
			r = "\n\n" + r
		}
		return r
	}

	// end reads the last response into resp.
	end := func(resp *llm.Response, r responses.Response) {
		resp.Usage = responseUsage(r)
		resp.Truncated = atLimit(r)
		resp.Reasoning = final(r)
		// For a provider that sent no deltas of the text.
		if !answered {
			resp.Content = strings.TrimPrefix(r.OutputText(), blank)
			answered = strings.TrimSpace(resp.Content) != ""
		}
		unfinished = o.checkEnding(r, answered)
		finished = true
	}

	for stream.Next() {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}

		event := stream.Current()
		var resp llm.Response
		switch event.Type {
		case "response.completed":
			end(&resp, event.AsResponseCompleted().Response)
		case "response.incomplete":
			r := event.AsResponseIncomplete().Response
			r.Status = responses.ResponseStatusIncomplete // in case a provider leaves it out
			end(&resp, r)
		case "response.failed":
			r := event.AsResponseFailed().Response
			if why := failedRefusal(params, r.Error); why != "" && !sent {
				return why, nil
			}
			// Kept for the debug log: they may say why the call failed.
			if reasoning, u := final(r), responseUsage(r); reasoning != "" || u != nil {
				if err := send(llm.Response{Reasoning: reasoning, Usage: u}); err != nil {
					return "", err
				}
			}
			return "", o.failedError(r.Error)
		case "error":
			e := event.AsError()
			msg := sanitizeErrorMessage(e.Message)
			if !sent && params.Reasoning.Summary != "" && refusesSummary(0, errorFields{Message: e.Message, Param: e.Param, Code: e.Code}) {
				return nonEmpty(msg), nil
			}
			parsedMsg, tooLong := parseStreamErrorPayload([]byte(event.RawJSON()))
			if parsedMsg != "" {
				msg = parsedMsg
			}
			if msg == "" {
				msg = "stream error"
			}
			err := fmt.Errorf("%s stream error: %s", o.providerName(), msg)
			if tooLong {
				return "", fmt.Errorf("%w: %w", llm.ErrPromptTooLong, err)
			}
			return "", err
		case "response.output_text.delta":
			resp.Content = event.AsResponseOutputTextDelta().Delta
			answered = answered || strings.TrimSpace(resp.Content) != ""
			if !answered {
				blank += resp.Content
			}
		case "response.reasoning_summary_text.delta":
			d := event.AsResponseReasoningSummaryTextDelta()
			resp.Reasoning = reasoningDelta(&part, fmt.Sprintf("%s summary %d", d.ItemID, d.SummaryIndex), d.Delta)
		case "response.reasoning_text.delta":
			d := event.AsResponseReasoningTextDelta()
			resp.Reasoning = reasoningDelta(&part, fmt.Sprintf("%s text %d", d.ItemID, d.ContentIndex), d.Delta)
		}
		if !wantReasoning {
			resp.Reasoning = ""
		}

		if finished {
			// Reasoning goes in a chunk of its own (see llm.Response).
			if resp.Reasoning != "" && resp.Content != "" {
				if err := send(llm.Response{Reasoning: resp.Reasoning}); err != nil {
					return "", err
				}
				resp.Reasoning = ""
			}

			// Sent before an error too: the call is still billed.
			if resp.Usage != nil || resp.Truncated || resp.Reasoning != "" || resp.Content != "" {
				if err := send(resp); err != nil {
					return "", err
				}
			}
			return "", unfinished
		}
		if resp.Content == "" && resp.Reasoning == "" {
			continue
		}
		if err := send(resp); err != nil {
			return "", err
		}
	}

	if err := stream.Err(); err != nil {
		if why := refusalOf(params, err); why != "" && !sent {
			return why, nil
		}
		return "", o.wrapError(err)
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return "", fmt.Errorf("%s stream ended before the response completed", o.providerName())
}

func (o *OpenAI) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	return o.generate(ctx, o.params(ctx, system, prompt))
}

// SharesPrompts reports whether the model can read a shared prompt from
// another call's cache (see llm.Sharer): only one that puts the
// instructions after the input, which OpenAI's docs say GPT-6.2 and later
// do (including OpenRouter openai/* slugs). On others the calls' different
// instructions come first, so sharing would only make the call longer.
func (o *OpenAI) SharesPrompts() bool {
	return instructionsAfterInput(o.openaiModel())
}

// openaiModel returns the normalized OpenAI model name when the client targets
// OpenAI directly or an openai/* model on OpenRouter, or "" otherwise.
func (o *OpenAI) openaiModel() string {
	if !isASCIIModel(o.model) {
		return ""
	}

	m := strings.ToLower(o.model)

	switch o.providerName() {
	case "openai":
		return m
	case "openrouter":
		rest, ok := strings.CutPrefix(m, "openai/")
		if !ok || rest == "" || strings.Contains(rest, "/") {
			return ""
		}

		parts := strings.Split(rest, ":")
		if !isOpenRouterSlug(parts[0]) {
			return ""
		}

		for _, suffix := range parts[1:] {
			if !isOpenRouterModifier(suffix) {
				return ""
			}
		}

		return parts[0]
	default:
		return ""
	}
}

func isOpenRouterSlug(s string) bool {
	return isOpenRouterToken(s, true)
}

func isOpenRouterModifier(s string) bool {
	return isOpenRouterToken(s, false)
}

func isOpenRouterToken(s string, allowDot bool) bool {
	hasAlnum := false
	for i := range len(s) {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			hasAlnum = true
			continue
		}
		if c == '_' || c == '-' || (allowDot && c == '.') {
			continue
		}
		return false
	}

	return hasAlnum
}

func isASCIIModel(s string) bool {
	for i := range len(s) {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}

	return true
}

func (o *OpenAI) supportsExplicitCache() bool {
	return supportsExplicitCache(o.openaiModel())
}

// gptVersion reads the version of a "gpt-N" or "gpt-N.M" model name, alone
// or followed by "-"; any other name, a fine-tuned model's say, is unknown.
var gptVersion = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+))?(?:-|$)`)

// instructionsAfterInput reports whether model is known to be GPT-6.2 or
// later.
func instructionsAfterInput(model string) bool {
	return gptAtLeast(model, 6, 2)
}

// supportsExplicitCache reports whether model is known to be GPT-5.6 or
// later, the earliest models that accept prompt_cache_options and
// prompt_cache_breakpoint.
func supportsExplicitCache(model string) bool {
	return gptAtLeast(model, 5, 6)
}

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
func (o *OpenAI) GenerateShared(ctx context.Context, system, shared, prompt string) (llm.Response, error) {
	return o.generate(ctx, o.sharedParams(system, shared, prompt))
}

func (o *OpenAI) generate(ctx context.Context, params responses.ResponseNewParams) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	o.askReasoning(ctx, &params)
	resp, err := o.client.Responses.New(ctx, params)
	// As in Stream: on a refused summary, as an error or a failed
	// response, ask again without it.
	var note string
	why := refusalOf(params, err)
	if err == nil && resp.Status == responses.ResponseStatusFailed {
		why = failedRefusal(params, resp.Error)
	}
	if why != "" {
		note = noSummaryNote(why)
		params.Reasoning.Summary = ""
		resp, err = o.client.Responses.New(ctx, params)
	}
	if err != nil {
		return llm.Response{Reasoning: note}, o.wrapError(err)
	}

	usage := responseUsage(*resp)
	truncated := atLimit(*resp)
	// Kept on failure too: the reasoning may say why there's no answer,
	// as when the model reached its output limit while thinking. A retry
	// may still bring reasoning: OpenRouter sends some models' unasked.
	var reasoning string
	if llm.WantsReasoning(ctx) {
		reasoning = joinParagraphs(note, reasoningOf(*resp))
	}

	if resp.Status == responses.ResponseStatusFailed || resp.Error.Message != "" || resp.Error.Code != "" {
		return llm.Response{
			Reasoning: reasoning,
			Time:      time.Now(),
			Usage:     usage,
			Truncated: truncated,
		}, o.failedError(resp.Error)
	}

	text := resp.OutputText()

	return llm.Response{
		Content:   text,
		Reasoning: reasoning,
		Time:      time.Now(),
		Usage:     usage,
		Truncated: truncated,
	}, o.checkEnding(*resp, strings.TrimSpace(text) != "")
}

// checkEnding returns an error unless r ended with an answer that is whole,
// or cut only at the output limit, which Truncated reports. answered says
// whether it had any text.
func (o *OpenAI) checkEnding(r responses.Response, answered bool) error {
	for _, item := range r.Output {
		for _, c := range item.Content {
			if c.Type == "refusal" {
				return fmt.Errorf("%s model refused to answer: %s", o.providerName(), cmp.Or(sanitizeErrorMessage(c.Refusal), "no reason given"))
			}
		}
	}

	// A response without a status is taken as completed.
	if r.Status != "" && r.Status != responses.ResponseStatusCompleted && !atLimit(r) {
		return fmt.Errorf("%s stopped before the end of its answer (reason: %s)", o.providerName(), cmp.Or(r.IncompleteDetails.Reason, string(r.Status)))
	}
	if !answered {
		return errors.New("no response from LLM")
	}

	return nil
}

// errorFields are the parts of a provider's error a refusal of the
// reasoning summary is judged by.
type errorFields struct {
	Message string `json:"message"`
	Param   string `json:"param"`
	Code    string `json:"code"`
	// Status is a code given as a number, as OpenRouter gives the HTTP
	// status of the error it wraps; 0 when there is none.
	Status int `json:"-"`
}

// requestErrorCodes are the codes a refused summary may come with: those
// of a request with an option the account may not use. Any other code,
// such as a rate limit or a prompt too long, is never taken for one,
// whatever its message mentions.
var requestErrorCodes = []string{"", "invalid_request_error", "unsupported_value", "invalid_value", "unsupported_parameter"}

// unreadableCode stands for a code given that Bark could not read: never
// one of requestErrorCodes, so it never passes for a refusal.
const unreadableCode = "(unreadable)"

// setCode puts code in f: as Status when it is a number written as a
// string, as the SDK gives OpenRouter's numeric codes, or as Code.
func (f *errorFields) setCode(code string) {
	if n, err := strconv.Atoi(code); err == nil {
		f.Status = n
		return
	}
	f.Code = code
}

// refusesSummary reports whether errs, an error and the upstream one it
// carries if any, refuse the reasoning summary, as OpenAI does for an
// organization it hasn't verified. Unsure means no: every layer must be a
// request error (status 400, or none given, and one of requestErrorCodes)
// that names no other parameter, and one of them must name the
// reasoning.summary parameter or be about the summary in its message.
// Only the parsed fields count, never the rest of the payload.
//
// The rest is settled as no retry, as it is no clear refusal: a failed
// response's own codes, such as invalid_prompt, whatever their message.
// A refusal that is missed fails the call, with BARK_DEBUG only.
func refusesSummary(status int, errs ...errorFields) bool {
	if status != 0 && status != http.StatusBadRequest {
		return false
	}

	refused := false
	for _, e := range errs {
		if e.Status != 0 && e.Status != http.StatusBadRequest || !slices.Contains(requestErrorCodes, strings.ToLower(e.Code)) {
			return false
		}
		// The provider blamed another parameter: a quoted option is not it.
		if e.Param != "" && e.Param != "reasoning.summary" {
			return false
		}

		msg := strings.ToLower(e.Message)
		if e.Param == "reasoning.summary" || strings.Contains(msg, "reasoning.summary") || strings.Contains(msg, "reasoning summar") {
			refused = true
		}
	}
	return refused
}

// upstreamError parses the error OpenRouter passes on from the model's
// provider in its metadata.raw: JSON, maybe encoded as a string, holding
// {"error": {...}} or the fields themselves.
func upstreamError(raw json.RawMessage) errorFields {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return errorFields{}
	}
	var encoded string
	if json.Unmarshal([]byte(trimmed), &encoded) == nil {
		trimmed = encoded
	}

	var wrapped struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(trimmed), &wrapped) == nil && len(wrapped.Error) > 0 && wrapped.Error[0] == '{' {
		trimmed = string(wrapped.Error)
	}
	return parseErrorFields([]byte(trimmed))
}

// parseErrorFields reads errorFields from a JSON object: a code that is a
// number, or one written as a string, goes to Status. What it cannot read
// gets unreadableCode, unlike a code that is absent or null.
func parseErrorFields(data []byte) errorFields {
	var e struct {
		Message string          `json:"message"`
		Param   string          `json:"param"`
		Code    json.RawMessage `json:"code"`
	}
	if json.Unmarshal(data, &e) != nil {
		return errorFields{Code: unreadableCode}
	}

	f := errorFields{Message: e.Message, Param: e.Param}
	var code string
	switch raw := strings.TrimSpace(string(e.Code)); {
	case raw == "" || raw == "null":
	case json.Unmarshal(e.Code, &code) == nil:
		f.setCode(code)
	case json.Unmarshal(e.Code, &f.Status) != nil:
		f.Code = unreadableCode
	}
	return f
}

// refusalOf says why the provider refused the reasoning summary params
// asked for (see refusesSummary), or "" when err is no such refusal: an
// HTTP error, OpenAI's own or one OpenRouter passes on in its error's
// metadata, or an error payload OpenRouter sends in the stream it opened
// before the model's provider answered.
func refusalOf(params responses.ResponseNewParams, err error) string {
	if params.Reasoning.Summary == "" || err == nil {
		return ""
	}

	if apiErr, ok := errors.AsType[*openai.Error](err); ok {
		metadata := apiErr.JSON.ExtraFields["metadata"]
		var meta struct {
			Raw json.RawMessage `json:"raw"`
		}
		_ = json.Unmarshal([]byte(metadata.Raw()), &meta)
		outer := errorFields{Message: apiErr.Message, Param: apiErr.Param}
		outer.setCode(apiErr.Code)
		if !refusesSummary(apiErr.StatusCode, outer, upstreamError(meta.Raw)) {
			return ""
		}
		return nonEmpty(appendDetail(sanitizeErrorMessage(apiErr.Message), metadataDetail(metadata)))
	}

	if se, ok := errors.AsType[*ssestream.StreamError](err); ok {
		var payload struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(se.Event.Data, &payload)
		var detail struct {
			Metadata struct {
				Raw json.RawMessage `json:"raw"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal(payload.Error, &detail)
		outer := parseErrorFields(payload.Error)
		if !refusesSummary(0, outer, upstreamError(detail.Metadata.Raw)) {
			return ""
		}
		return nonEmpty(appendDetail(sanitizeErrorMessage(outer.Message), extractRawMessage(detail.Metadata.Raw)))
	}

	return ""
}

// failedRefusal says why the provider refused the reasoning summary params
// asked for, when a response failed for it (see refusesSummary), or "".
func failedRefusal(params responses.ResponseNewParams, e responses.ResponseError) string {
	if params.Reasoning.Summary == "" || !refusesSummary(0, errorFields{Message: e.Message, Code: string(e.Code)}) {
		return ""
	}
	return nonEmpty(sanitizeErrorMessage(e.Message))
}

// nonEmpty is msg, or a stand-in when the provider gave no message.
func nonEmpty(msg string) string {
	if msg == "" {
		return "the request was refused"
	}
	return msg
}

// noSummaryNote says why a call has no reasoning summary, in its place.
func noSummaryNote(why string) string {
	return "(No reasoning summary: the provider refused to send one, so Bark asked again without it: " + why + ")"
}

// joinParagraphs joins the parts that aren't empty, a paragraph each.
func joinParagraphs(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "\n\n")
}

// noteKey names the note on a refused summary as the stream's last
// reasoning part (see reasoningDelta).
const noteKey = "note"

// reasoningDelta returns delta, a piece of the reasoning part named key,
// starting a paragraph when it begins a part after another (*last).
func reasoningDelta(last *string, key, delta string) string {
	if delta == "" {
		return ""
	}
	if *last != "" && *last != key {
		delta = "\n\n" + delta
	}
	*last = key
	return delta
}

// reasoningOf joins the summary and text parts of resp's reasoning items,
// a paragraph each: OpenAI sends a summary, OpenRouter a summary or the
// reasoning's text, depending on the model.
func reasoningOf(resp responses.Response) string {
	var parts []string
	for _, item := range resp.Output {
		if item.Type != "reasoning" {
			continue
		}
		r := item.AsReasoning()
		parts = append(parts, summaryTexts(r)...)
		for _, c := range r.Content {
			if c.Text != "" {
				parts = append(parts, c.Text)
			}
		}
	}

	return strings.Join(parts, "\n\n")
}

// summaryTexts returns r's summary parts. OpenAI sends each as an object
// with its text; OpenRouter's docs show plain strings, so those are read
// too.
func summaryTexts(r responses.ResponseReasoningItem) []string {
	var texts []string
	for _, s := range r.Summary {
		if s.Text != "" {
			texts = append(texts, s.Text)
		}
	}
	if len(texts) > 0 {
		return texts
	}

	var plain []string
	if json.Unmarshal([]byte(r.JSON.Summary.Raw()), &plain) != nil {
		return nil
	}
	for _, s := range plain {
		if s != "" {
			texts = append(texts, s)
		}
	}

	return texts
}

func responseUsage(resp responses.Response) *llm.Usage {
	raw := resp.JSON.Usage.Raw()
	if raw == "" || raw == "null" {
		return nil
	}
	return usageOf(resp.Usage)
}

func (o *OpenAI) failedError(err responses.ResponseError) error {
	msg := sanitizeErrorMessage(err.Message)
	if msg == "" {
		msg = "response failed"
	}
	e := fmt.Errorf("%s request failed: %s", o.providerName(), msg)
	if err.Code == "context_length_exceeded" {
		return fmt.Errorf("%w: %w", llm.ErrPromptTooLong, e)
	}
	return e
}

// apiError surfaces the provider name, HTTP status, and error message for
// *openai.Error instead of the SDK's hardcoded "OpenAI API error: <status>",
// while preserving Unwrap so errors.As still inspects the SDK error.
type apiError struct {
	provider string
	status   int
	message  string
	err      error
}

func (e *apiError) Error() string {
	status := strconv.Itoa(e.status)
	if text := http.StatusText(e.status); text != "" {
		status += " " + text
	}
	if e.message != "" {
		return fmt.Sprintf("%s API error (%s): %s", e.provider, status, e.message)
	}
	return fmt.Sprintf("%s API error (%s)", e.provider, status)
}

func (e *apiError) Unwrap() error { return e.err }

// streamError surfaces a sanitized message for *ssestream.StreamError without
// exposing raw upstream event payloads in Error(), while preserving Unwrap.
type streamError struct {
	provider string
	message  string
	err      error
}

func (e *streamError) Error() string {
	if e.message != "" {
		return fmt.Sprintf("%s stream error: %s", e.provider, e.message)
	}
	return fmt.Sprintf("%s stream error: upstream error", e.provider)
}

func (e *streamError) Unwrap() error {
	return e.err
}

func (o *OpenAI) wrapError(err error) error {
	if err == nil {
		return nil
	}

	if oe, ok := errors.AsType[*openai.Error](err); ok {
		metaRaw := metadataRaw(oe.JSON.ExtraFields["metadata"])
		msg := appendDetail(sanitizeErrorMessage(oe.Message), extractRawMessage(metaRaw))
		wrapped := error(&apiError{
			provider: o.providerName(),
			status:   oe.StatusCode,
			message:  msg,
			err:      err,
		})
		if isContextLengthExceeded(oe.Code, metaRaw) {
			return fmt.Errorf("%w: %w", llm.ErrPromptTooLong, wrapped)
		}

		return wrapped
	}

	if se, ok := errors.AsType[*ssestream.StreamError](err); ok {
		var payload struct {
			Error json.RawMessage `json:"error"`
		}
		var msg string
		var tooLong bool
		if json.Unmarshal(se.Event.Data, &payload) == nil && len(payload.Error) > 0 {
			msg, tooLong = parseStreamErrorPayload(payload.Error)
		}
		wrapped := error(&streamError{
			provider: o.providerName(),
			message:  msg,
			err:      err,
		})
		if tooLong {
			return fmt.Errorf("%w: %w", llm.ErrPromptTooLong, wrapped)
		}

		return wrapped
	}

	return fmt.Errorf("%s request failed: %w", o.providerName(), err)
}

func parseStreamErrorPayload(data []byte) (msg string, tooLong bool) {
	var fields struct {
		Message  json.RawMessage `json:"message"`
		Code     json.RawMessage `json:"code"`
		Metadata json.RawMessage `json:"metadata"`
	}
	if json.Unmarshal(data, &fields) != nil {
		return "", false
	}

	var outerMsg, outerCode string
	_ = json.Unmarshal(fields.Message, &outerMsg)
	_ = json.Unmarshal(fields.Code, &outerCode)

	var meta struct {
		Raw json.RawMessage `json:"raw"`
	}
	_ = json.Unmarshal(fields.Metadata, &meta)

	msg = appendDetail(sanitizeErrorMessage(outerMsg), extractRawMessage(meta.Raw))
	tooLong = isContextLengthExceeded(outerCode, meta.Raw)

	return msg, tooLong
}

func isContextLengthExceeded(code string, metaRaw json.RawMessage) bool {
	return code == "context_length_exceeded" || upstreamErrorCode(metaRaw) == "context_length_exceeded"
}

func upstreamErrorCode(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}

	var encoded string
	if json.Unmarshal([]byte(trimmed), &encoded) == nil {
		trimmed = strings.TrimSpace(encoded)
		if trimmed == "" || trimmed == "null" {
			return ""
		}
	}

	var wrapped struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(trimmed), &wrapped) == nil && len(wrapped.Error) > 0 && wrapped.Error[0] == '{' {
		trimmed = string(wrapped.Error)
	}

	var fields struct {
		Code json.RawMessage `json:"code"`
	}
	if json.Unmarshal([]byte(trimmed), &fields) != nil {
		return ""
	}

	var code string
	_ = json.Unmarshal(fields.Code, &code)
	return code
}

func metadataRaw(f respjson.Field) json.RawMessage {
	raw := f.Raw()
	if raw == "" || raw == "null" {
		return nil
	}
	var meta struct {
		Raw json.RawMessage `json:"raw"`
	}
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return nil
	}
	return meta.Raw
}

func metadataDetail(f respjson.Field) string {
	return extractRawMessage(metadataRaw(f))
}

func extractRawMessage(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var encoded string
	if json.Unmarshal([]byte(trimmed), &encoded) == nil {
		trimmed = strings.TrimSpace(encoded)
		if trimmed == "" || trimmed == "null" {
			return ""
		}
	}

	var fields struct {
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
	}

	if json.Unmarshal([]byte(trimmed), &fields) != nil {
		return ""
	}

	if len(fields.Error) > 0 {
		var nested struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(fields.Error, &nested) == nil {
			if m := sanitizeErrorMessage(nested.Message); m != "" {
				return m
			}
		}
	}

	if len(fields.Message) > 0 {
		var msg string
		if json.Unmarshal(fields.Message, &msg) == nil {
			if m := sanitizeErrorMessage(msg); m != "" {
				return m
			}
		}
	}

	return ""
}

const maxErrorMessageRunes = 500

var ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func sanitizeErrorMessage(msg string) string {
	if msg == "" {
		return ""
	}
	msg = ansiEscapeRE.ReplaceAllString(msg, "")
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	msg = strings.Join(strings.Fields(msg), " ")
	msg, _ = redact.Mask(msg)
	runes := []rune(msg)
	if len(runes) > maxErrorMessageRunes {
		return string(runes[:maxErrorMessageRunes]) + "..."
	}
	return msg
}

func appendDetail(msg, detail string) string {
	if detail == "" {
		return msg
	}
	if msg == "" {
		return detail
	}
	if strings.Contains(msg, detail) {
		return msg
	}
	return msg + ": " + detail
}

// atLimit says whether the response stopped because it reached the output
// token limit.
func atLimit(r responses.Response) bool {
	return r.Status == responses.ResponseStatusIncomplete && r.IncompleteDetails.Reason == "max_output_tokens"
}

// usageOf converts OpenAI's usage. Its input count includes cached tokens,
// and its output count includes reasoning. Providers such as OpenRouter
// also report a top-level cost field in USD (and for BYOK calls where
// is_byok is true, report the OpenRouter platform fee in cost and the
// provider inference cost in cost_details.upstream_inference_cost).
func usageOf(u responses.ResponseUsage) *llm.Usage {
	return &llm.Usage{
		InputTokens:       u.InputTokens,
		OutputTokens:      u.OutputTokens,
		TotalTokens:       u.TotalTokens,
		CachedInputTokens: u.InputTokensDetails.CachedTokens,
		CacheWriteTokens:  u.InputTokensDetails.CacheWriteTokens,
		ReasoningTokens:   u.OutputTokensDetails.ReasoningTokens,
		Cost:              usageCost(u.JSON.ExtraFields),
	}
}

func usageCost(fields map[string]respjson.Field) *float64 {
	var cost float64
	hasCost := false
	if f, ok := fields["cost"]; ok {
		if raw := strings.TrimSpace(f.Raw()); raw != "" && raw != "null" {
			v, valid := parseNonNegativeFloat(raw)
			if !valid {
				return nil
			}

			cost = v
			hasCost = true
		}
	}

	byok, ok := isBYOK(fields)
	if !ok {
		return nil
	}

	if byok {
		if !hasCost {
			return nil
		}

		upstream, ok := upstreamInferenceCost(fields)
		if !ok {
			return nil
		}

		total := cost + upstream
		if math.IsNaN(total) || math.IsInf(total, 0) || total < 0 {
			return nil
		}

		return &total
	}

	if !hasCost {
		return nil
	}
	return &cost
}

func parseNonNegativeFloat(raw string) (float64, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return 0, false
	}

	var v float64
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return 0, false
	}

	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, false
	}

	return v, true
}

func isBYOK(fields map[string]respjson.Field) (bool, bool) {
	f, ok := fields["is_byok"]
	if !ok {
		return false, true
	}

	raw := strings.TrimSpace(f.Raw())
	if raw == "" || raw == "null" {
		return false, false
	}

	var byok bool
	if json.Unmarshal([]byte(raw), &byok) != nil {
		return false, false
	}

	return byok, true
}

func upstreamInferenceCost(fields map[string]respjson.Field) (float64, bool) {
	f, ok := fields["cost_details"]
	if !ok {
		return 0, false
	}

	raw := strings.TrimSpace(f.Raw())
	if raw == "" || raw == "null" {
		return 0, false
	}

	var details struct {
		UpstreamInferenceCost json.RawMessage `json:"upstream_inference_cost"`
	}
	if json.Unmarshal([]byte(raw), &details) != nil {
		return 0, false
	}

	return parseNonNegativeFloat(string(details.UpstreamInferenceCost))
}
