package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/llm/llmtest"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStream_StreamErrorAndCloseErrorDoNotHang(t *testing.T) {
	o := &OpenAI{
		model: "gpt-test",
		client: openai.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(llmtest.StreamErrorClient()),
			option.WithMaxRetries(0),
		),
	}

	out, errc := o.Stream(t.Context(), "", "prompt")
	llmtest.AssertStreamCloses(t, out, errc)
}

func TestNew(t *testing.T) {
	c := New("some-model", "fake-key", "high")
	require.NotNil(t, c)
	assert.Equal(t, "some-model", c.model)
	assert.Equal(t, "high", c.effort)
}

func TestNewUsesKeepAliveTransport(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "http://127.0.0.1:1")

	o := New("gpt-test", "fake-key", "")
	require.NotNil(t, o.httpClient)

	tr, ok := o.httpClient.Transport.(*http.Transport)
	require.True(t, ok, "expected *http.Transport, got %T", o.httpClient.Transport)
	require.NotNil(t, tr.HTTP2)
	assert.Equal(t, llm.KeepAlivePing, tr.HTTP2.SendPingTimeout)

	// Prove the SDK client actually sends requests through o.httpClient.
	var used bool
	o.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		used = true
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"stop","type":"invalid_request_error"}}`)),
			Request:    r,
		}, nil
	})
	_, err := o.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.True(t, used)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The check sends the review's prompt as a message of its own, ending where
// the review's prompt ended, so OpenAI finds the review's cache entry
// there; instructions come after the input on GPT-6.2 and later. On
// GPT-5.6+ it uses explicit cache mode with a breakpoint on the shared
// message only, so the check's own part isn't written to the cache.
func TestSharedParams_SendSharedAsItsOwnMessage(t *testing.T) {
	type payload struct {
		Instructions string `json:"instructions"`
		Input        []struct {
			Role    string `json:"role"`
			Content []struct {
				Type                  string          `json:"type"`
				Text                  string          `json:"text"`
				PromptCacheBreakpoint json.RawMessage `json:"prompt_cache_breakpoint"`
			} `json:"content"`
		} `json:"input"`
		PromptCacheOptions json.RawMessage `json:"prompt_cache_options"`
	}

	t.Run("older model omits cache options", func(t *testing.T) {
		o := New("gpt-test", "fake-key", "")
		body, err := json.Marshal(o.sharedParams("system", "review prompt", "check prompt"))
		require.NoError(t, err)

		var got payload
		require.NoError(t, json.Unmarshal(body, &got))
		assert.Equal(t, "system", got.Instructions)
		require.Len(t, got.Input, 2)
		for i, want := range []string{"review prompt", "check prompt"} {
			assert.Equal(t, "user", got.Input[i].Role)
			require.Len(t, got.Input[i].Content, 1)
			assert.Equal(t, "input_text", got.Input[i].Content[0].Type)
			assert.Equal(t, want, got.Input[i].Content[0].Text)
			assert.Nil(t, got.Input[i].Content[0].PromptCacheBreakpoint)
		}
		assert.Nil(t, got.PromptCacheOptions, "older models may not take cache options")
	})

	t.Run("gpt-6.2 puts explicit breakpoint on shared only", func(t *testing.T) {
		o := New("gpt-6.2-sol", "fake-key", "")
		body, err := json.Marshal(o.sharedParams("system", "review prompt", "check prompt"))
		require.NoError(t, err)

		var got payload
		require.NoError(t, json.Unmarshal(body, &got))
		assert.Equal(t, "system", got.Instructions)
		require.Len(t, got.Input, 2)
		assert.JSONEq(t, `{"mode":"explicit"}`, string(got.PromptCacheOptions))
		assert.JSONEq(t, `{"mode":"explicit"}`, string(got.Input[0].Content[0].PromptCacheBreakpoint))
		assert.Nil(t, got.Input[1].Content[0].PromptCacheBreakpoint, "the check's own part must not be written to cache")
	})
}

// The review's prompt is one user message, the same as the first message of
// a call that shares it, so the two inputs match up to its end — including
// the explicit cache breakpoint on GPT-6.2+.
func TestParams_PromptIsTheSharedFirstMessage(t *testing.T) {
	for _, tc := range []struct {
		model string
		ctx   context.Context
	}{
		{model: "gpt-test", ctx: context.Background()},
		{model: "gpt-6.2-sol", ctx: llm.WithWillShare(context.Background())},
	} {
		t.Run(tc.model, func(t *testing.T) {
			o := New(tc.model, "fake-key", "")
			single, err := json.Marshal(o.params(tc.ctx, "review system", "review prompt").Input)
			require.NoError(t, err)
			shared, err := json.Marshal(o.sharedParams("check system", "review prompt", "check prompt").Input.OfInputItemList[:1])
			require.NoError(t, err)
			assert.JSONEq(t, string(shared), string(single))
		})
	}
}

// Explicit cache mode keeps one-shot calls on GPT-5.6+ from paying to write
// their input to the cache; only a call marked with llm.WithWillShare on a
// sharing model (GPT-6.2+) places a breakpoint.
func TestParams_ExplicitCacheMode(t *testing.T) {
	type payload struct {
		Input []struct {
			Content []struct {
				PromptCacheBreakpoint json.RawMessage `json:"prompt_cache_breakpoint"`
			} `json:"content"`
		} `json:"input"`
		PromptCacheOptions json.RawMessage `json:"prompt_cache_options"`
	}

	sharedCtx := llm.WithWillShare(context.Background())
	tests := []struct {
		name           string
		model          string
		ctx            context.Context
		wantExplicit   bool
		wantBreakpoint bool
	}{
		{name: "gpt-6.2 shared", model: "gpt-6.2-sol", ctx: sharedCtx, wantExplicit: true, wantBreakpoint: true},
		{name: "gpt-6.2 one-shot", model: "gpt-6.2-sol", ctx: context.Background(), wantExplicit: true, wantBreakpoint: false},
		{name: "gpt-6.1 does not share", model: "gpt-6.1-sol", ctx: sharedCtx, wantExplicit: true, wantBreakpoint: false},
		{name: "gpt-5.6 one-shot", model: "gpt-5.6", ctx: sharedCtx, wantExplicit: true, wantBreakpoint: false},
		{name: "gpt-5.5 no cache options", model: "gpt-5.5", ctx: sharedCtx, wantExplicit: false, wantBreakpoint: false},
		{name: "gpt-4o no cache options", model: "gpt-4o", ctx: sharedCtx, wantExplicit: false, wantBreakpoint: false},
		{name: "fine-tuned unknown", model: "ft:gpt-6.2-sol:org::abc", ctx: sharedCtx, wantExplicit: false, wantBreakpoint: false},
		{name: "openai vendor prefix rejected on direct openai", model: "openai/gpt-6.2-sol", ctx: sharedCtx, wantExplicit: false, wantBreakpoint: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := New(tt.model, "fake-key", "")
			body, err := json.Marshal(o.params(tt.ctx, "system", "prompt"))
			require.NoError(t, err)

			var got payload
			require.NoError(t, json.Unmarshal(body, &got))
			require.Len(t, got.Input, 1)
			require.Len(t, got.Input[0].Content, 1)

			if tt.wantExplicit {
				assert.JSONEq(t, `{"mode":"explicit"}`, string(got.PromptCacheOptions))
			} else {
				assert.Nil(t, got.PromptCacheOptions)
			}
			if tt.wantBreakpoint {
				assert.JSONEq(t, `{"mode":"explicit"}`, string(got.Input[0].Content[0].PromptCacheBreakpoint))
			} else {
				assert.Nil(t, got.Input[0].Content[0].PromptCacheBreakpoint)
			}
		})
	}

	for _, model := range []string{"gpt-6.2-sol", "openai/gpt-6.2-sol"} {
		t.Run("unknown custom provider "+model, func(t *testing.T) {
			o := NewWithOptions("custom", model, "fake-key", "")
			assert.False(t, llm.SharesPrompts(o))

			body, err := json.Marshal(o.params(sharedCtx, "system", "prompt"))
			require.NoError(t, err)

			var got payload
			require.NoError(t, json.Unmarshal(body, &got))
			require.Len(t, got.Input, 1)
			require.Len(t, got.Input[0].Content, 1)
			assert.Nil(t, got.PromptCacheOptions)
			assert.Nil(t, got.Input[0].Content[0].PromptCacheBreakpoint)
		})
	}
}

func TestSupportsExplicitCache(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-5.6":                 true,
		"gpt-5.6-mini":            true,
		"gpt-5.10":                true,
		"gpt-6":                   true,
		"gpt-6-sol":               true,
		"gpt-6.1-sol":             true,
		"gpt-6.2-sol":             true,
		"gpt-7":                   true,
		"gpt-5.5":                 false,
		"gpt-5.5-pro":             false,
		"gpt-5":                   false,
		"gpt-4o":                  false,
		"o3":                      false,
		"ft:gpt-6.2-sol:org::abc": false,
		"gpt-5.6x":                false,
		"":                        false,
	} {
		assert.Equal(t, want, supportsExplicitCache(model), model)
	}
}

// Only models that put the instructions after the input (GPT-6.2 and later)
// can read a shared prompt from another call's cache; on others the check
// would only grow. A name Bark can't read the version of doesn't share.
func TestSharesPrompts(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-6.2-sol":             true,
		"gpt-6.2":                 true,
		"gpt-6.3-astra":           true,
		"gpt-6.10-sol":            true,
		"gpt-7":                   true,
		"gpt-7.0-mini":            true,
		"gpt-6.1-sol":             false,
		"gpt-6-sol":               false,
		"gpt-5.5":                 false,
		"gpt-4o":                  false,
		"o3":                      false,
		"ft:gpt-6.2-sol:org::abc": false,
		"gpt-6.2x":                false,
		"":                        false,
	} {
		assert.Equal(t, want, llm.SharesPrompts(New(model, "fake-key", "")), model)
	}
}

// OpenAI's error for a prompt over the context window is told apart, so
// callers can handle it uniformly.
func TestPromptTooLong(t *testing.T) {
	o := &OpenAI{
		model: "gpt-6.2-sol",
		client: openai.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(llmtest.ErrorClient(http.StatusBadRequest,
				`{"error":{"message":"too long","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`)),
			option.WithMaxRetries(0),
		),
	}
	_, err := o.Generate(t.Context(), "system", "prompt")
	assert.ErrorIs(t, err, llm.ErrPromptTooLong)

	_, err = o.GenerateShared(t.Context(), "system", "shared", "prompt")
	assert.ErrorIs(t, err, llm.ErrPromptTooLong)

	o.client = openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(llmtest.ErrorClient(http.StatusBadRequest,
			`{"error":{"message":"bad","type":"invalid_request_error","param":"model","code":"model_not_found"}}`)),
		option.WithMaxRetries(0),
	)
	_, err = o.Generate(t.Context(), "system", "prompt")
	require.Error(t, err)
	assert.NotErrorIs(t, err, llm.ErrPromptTooLong)

	_, err = o.GenerateShared(t.Context(), "system", "shared", "prompt")
	require.Error(t, err)
	assert.NotErrorIs(t, err, llm.ErrPromptTooLong)

	streamClient := func(sse string) *OpenAI {
		return &OpenAI{
			model: "gpt-6.2-sol",
			client: openai.NewClient(
				option.WithAPIKey("test"),
				option.WithBaseURL("http://llm.test"),
				option.WithHTTPClient(&http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
							Request:    r,
						}, nil
					}),
				}),
				option.WithMaxRetries(0),
			),
		}
	}

	t.Run("SSE error event context_length_exceeded", func(t *testing.T) {
		c := streamClient("event: error\ndata: " + `{"type":"error","code":"context_length_exceeded","message":"too long"}` + "\n\n")
		out, errc := c.Stream(t.Context(), "system", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.ErrorIs(t, err, llm.ErrPromptTooLong)
	})

	t.Run("SSE error event server_error", func(t *testing.T) {
		c := streamClient("event: error\ndata: " + `{"type":"error","code":"server_error","message":"boom"}` + "\n\n")
		out, errc := c.Stream(t.Context(), "system", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.NotErrorIs(t, err, llm.ErrPromptTooLong)
	})

	t.Run("SSE error event metadata raw context_length_exceeded", func(t *testing.T) {
		c := streamClient("event: error\ndata: " + `{"type":"error","code":"provider_error","message":"Provider returned error","metadata":{"raw":{"error":{"code":"context_length_exceeded","message":"too long"}}}}` + "\n\n")
		out, errc := c.Stream(t.Context(), "system", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.ErrorIs(t, err, llm.ErrPromptTooLong)
		assert.Contains(t, err.Error(), "too long")
	})

	t.Run("SSE error event context_length_exceeded with array param", func(t *testing.T) {
		c := streamClient("event: error\ndata: " + `{"type":"error","code":"context_length_exceeded","message":"too long","param":["input"]}` + "\n\n")
		out, errc := c.Stream(t.Context(), "system", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.ErrorIs(t, err, llm.ErrPromptTooLong)
		assert.Contains(t, err.Error(), "too long")
	})
}

// reasoningServer answers with a two-part reasoning summary before the
// answer, streamed or whole, and records the request bodies it gets.
func reasoningServer(t *testing.T, provider, effort string) (*OpenAI, func() []string) {
	t.Helper()

	response := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"Reading the diff."},{"type":"summary_text","text":"Checking the loop."}]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`
	event := func(typ, data string) string {
		return "event: " + typ + "\ndata: {\"type\":\"" + typ + "\"," + data + "}\n\n"
	}
	part := `"item_id":"rs","output_index":0,"part":{"type":"summary_text","text":""}`
	stream := event("response.reasoning_summary_part.added", part+`,"summary_index":0,"sequence_number":1`) +
		event("response.reasoning_summary_text.delta", `"item_id":"rs","output_index":0,"summary_index":0,"delta":"Reading the diff.","sequence_number":2`) +
		event("response.reasoning_summary_part.added", part+`,"summary_index":1,"sequence_number":3`) +
		event("response.reasoning_summary_text.delta", `"item_id":"rs","output_index":0,"summary_index":1,"delta":"Checking the loop.","sequence_number":4`) +
		event("response.output_text.delta", `"item_id":"m","output_index":1,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":5`) +
		event("response.completed", `"sequence_number":6,"response":`+response)

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()

		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(stream))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(srv.Close)

	o := &OpenAI{provider: provider, model: "gpt-test", effort: effort, client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	return o, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

// The reasoning summary comes back as Reasoning, a paragraph a part, apart
// from the answer, from a stream and from Generate alike.
func TestReasoningKeptApartFromAnswer(t *testing.T) {
	t.Parallel()

	o, _ := reasoningServer(t, "openai", "low")
	ctx := llm.WithReasoning(t.Context())

	out, errc := o.Stream(ctx, "", "prompt")
	var content, reasoning string
	for r := range out {
		assert.False(t, r.Content != "" && r.Reasoning != "", "a chunk carries either the answer or the reasoning")
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "Reading the diff.\n\nChecking the loop.", reasoning)

	resp, err := o.Generate(ctx, "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Equal(t, "Reading the diff.\n\nChecking the loop.", resp.Reasoning)
}

// The summary is asked for only when the call wants the reasoning and has
// an effort; otherwise the request is as it was.
func TestReasoningAskedOnlyWhenWantedWithEffort(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		provider string
		effort   string
		want     bool
		asked    bool
	}{
		{name: "wanted with effort", provider: "openai", effort: "low", want: true, asked: true},
		{name: "not wanted", provider: "openai", effort: "low"},
		{name: "wanted without effort", provider: "openai", want: true},
		{name: "openrouter", provider: "openrouter", effort: "low", want: true, asked: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o, bodies := reasoningServer(t, tt.provider, tt.effort)
			ctx := t.Context()
			if tt.want {
				ctx = llm.WithReasoning(ctx)
			}

			out, errc := o.Stream(ctx, "", "prompt")
			for range out {
			}
			require.NoError(t, <-errc)
			_, err := o.Generate(ctx, "", "prompt")
			require.NoError(t, err)

			got := bodies()
			require.Len(t, got, 2)
			for _, body := range got {
				assert.Equal(t, tt.asked, strings.Contains(body, `"summary":"auto"`), body)
			}
		})
	}
}

// Reasoning a call didn't ask for is dropped: OpenRouter sends it anyway.
func TestReasoningDroppedWhenNotWanted(t *testing.T) {
	t.Parallel()

	o, _ := reasoningServer(t, "openrouter", "low")

	out, errc := o.Stream(t.Context(), "", "prompt")
	var content string
	for r := range out {
		assert.Empty(t, r.Reasoning)
		content += r.Content
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)

	resp, err := o.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Empty(t, resp.Reasoning)
}

// A call that reaches its output limit while reasoning fails without an
// answer, but keeps the summary, which says why.
func TestGenerateKeepsReasoningWithoutAnswer(t *testing.T) {
	t.Parallel()

	body := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},` +
		`"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"Still weighing the loop."}]}],` + usageJSON + `}`
	o := &OpenAI{provider: "openai", model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(llmtest.JSONClient(body)),
		option.WithMaxRetries(0),
	)}

	resp, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.Error(t, err)
	assert.Equal(t, "Still weighing the loop.", resp.Reasoning)
	assert.True(t, resp.Truncated)
	require.NotNil(t, resp.Usage)

	resp, err = o.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.Empty(t, resp.Reasoning)
}

// An account OpenAI won't send summaries to still gets its answer: the
// call is made again without the summary, and the reasoning says why it is
// missing.
func TestReasoningSummaryRefusedRetriesWithout(t *testing.T) {
	t.Parallel()

	const refusal = `{"error":{"message":"Your organization must be verified to generate reasoning summaries.","type":"invalid_request_error","param":"reasoning.summary","code":"unsupported_value"}}`
	response := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`
	stream := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":1}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":2,"response":` + response + `}` + "\n\n"

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()

		switch {
		case strings.Contains(body, `"summary"`):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(refusal))
		case strings.Contains(body, `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(stream))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(response))
		}
	}))
	t.Cleanup(srv.Close)

	o := &OpenAI{provider: "openai", model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	ctx := llm.WithReasoning(t.Context())

	out, errc := o.Stream(ctx, "", "prompt")
	var content, reasoning string
	for r := range out {
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Contains(t, reasoning, "No reasoning summary")
	assert.Contains(t, reasoning, "must be verified")

	resp, err := o.Generate(ctx, "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Contains(t, resp.Reasoning, "must be verified")

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, bodies, 4, "each call tried once with the summary, once without")
	assert.NotContains(t, bodies[1], `"summary"`)
	assert.NotContains(t, bodies[3], `"summary"`)
}

// refusingServer refuses any request that asks for a summary with refusal
// (a 400), and answers the rest with whole or, when streamed, sse; status
// is the status of those answers.
func refusingServer(t *testing.T, provider, refusal string, status int, whole, sse string) (*OpenAI, func() int) {
	t.Helper()

	var mu sync.Mutex
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		mu.Lock()
		calls++
		mu.Unlock()

		switch {
		case strings.Contains(body, `"summary"`):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(refusal))
		case strings.Contains(body, `"stream":true`):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(sse))
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(whole))
		}
	}))
	t.Cleanup(srv.Close)

	o := &OpenAI{provider: provider, model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	return o, func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
}

const answerJSON = `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
	`"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`

// OpenRouter passes the upstream refusal on in its error's metadata, under
// a message of its own; that refusal is retried too, and the note quotes it.
func TestReasoningSummaryRefusalWrappedByOpenRouter(t *testing.T) {
	t.Parallel()

	const refusal = `{"error":{"message":"Provider returned error","code":400,"metadata":{"provider_name":"OpenAI",` +
		`"raw":"{\"error\":{\"message\":\"Your organization must be verified to generate reasoning summaries.\",\"param\":\"reasoning.summary\"}}"}}}`
	o, calls := refusingServer(t, "openrouter", refusal, http.StatusOK, answerJSON, "")

	resp, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Contains(t, resp.Reasoning, "must be verified")
	assert.Equal(t, 2, calls())
}

// Another 400 is no refused summary: the call fails, without a retry.
func TestReasoningSummaryOtherErrorNotRetried(t *testing.T) {
	t.Parallel()

	const refusal = `{"error":{"message":"Invalid value for 'input'.","type":"invalid_request_error","param":"input","code":"invalid_value"}}`
	o, calls := refusingServer(t, "openai", refusal, http.StatusOK, answerJSON, "")

	_, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.Error(t, err)
	assert.Equal(t, 1, calls())
}

const verifyRefusal = `{"error":{"message":"Your organization must be verified to generate reasoning summaries.","type":"invalid_request_error","param":"reasoning.summary","code":"unsupported_value"}}`

// A retry that fails keeps the note on why there's no summary; one that
// brings reasoning anyway (OpenRouter sends some models' unasked) keeps it
// after the note.
func TestReasoningSummaryRetryKeepsNoteAndReasoning(t *testing.T) {
	t.Parallel()

	o, _ := refusingServer(t, "openai", verifyRefusal, http.StatusBadRequest,
		`{"error":{"message":"Something else broke.","type":"invalid_request_error","param":null,"code":null}}`, "")
	resp, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.Error(t, err)
	assert.Contains(t, resp.Reasoning, "must be verified")

	withReasoning := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[],"content":[{"type":"reasoning_text","text":"First the loop."}]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`
	o, _ = refusingServer(t, "openai", verifyRefusal, http.StatusOK, withReasoning, "")
	resp, err = o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.NoError(t, err)
	assert.Contains(t, resp.Reasoning, "must be verified")
	assert.True(t, strings.HasSuffix(resp.Reasoning, ")\n\nFirst the loop."), resp.Reasoning)
}

// A provider that puts the reasoning only in the last response, without
// deltas, still has it streamed, once.
func TestStreamReasoningFromTheLastResponse(t *testing.T) {
	t.Parallel()

	response := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"Reading the diff."}]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`
	sse := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":1,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":1}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":2,"response":` + response + `}` + "\n\n"
	o, _ := refusingServer(t, "openai", verifyRefusal, http.StatusOK, response, sse)
	// No refusal: this server refuses only a summary, so ask for none.
	o.effort = ""

	out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
	var content, reasoning string
	for r := range out {
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "Reading the diff.", reasoning)
}

// streamRefusingServer opens every stream with a 200, as OpenRouter does
// before the model's provider answers, then sends refusal as the stream's
// first event when the request asks for a summary, and answers otherwise.
func streamRefusingServer(t *testing.T, refusal string) (*OpenAI, func() []string) {
	t.Helper()

	stream := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":1}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":2,"response":` + answerJSON + `}` + "\n\n"

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": OPENROUTER PROCESSING\n\n"))
		if strings.Contains(string(raw), `"summary"`) {
			_, _ = w.Write([]byte(refusal))
			return
		}
		_, _ = w.Write([]byte(stream))
	}))
	t.Cleanup(srv.Close)

	o := &OpenAI{provider: "openrouter", model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	return o, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

// A summary refused inside a stream that already opened is retried
// without it too, whether the refusal comes as an error payload or as an
// error event; the note says why.
func TestStreamSummaryRefusedInTheStream(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]string{
		"error payload": `data: {"error":{"message":"Provider returned error","code":400,"metadata":{"raw":"{\"error\":{\"message\":\"Your organization must be verified to generate reasoning summaries.\",\"param\":\"reasoning.summary\"}}"}}}` + "\n\n",
		"error event": "event: error\n" +
			`data: {"type":"error","code":"unsupported_value","message":"Your organization must be verified to generate reasoning summaries.","param":"reasoning.summary","sequence_number":1}` + "\n\n",
		"failed response": "event: response.failed\n" +
			`data: {"type":"response.failed","sequence_number":1,"response":{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",` +
			`"error":{"code":"","message":"Your organization must be verified to generate reasoning summaries."},"incomplete_details":null,"output":[]}}` + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o, bodies := streamRefusingServer(t, refusal)
			out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
			var content, reasoning string
			for r := range out {
				content += r.Content
				reasoning += r.Reasoning
			}
			require.NoError(t, <-errc)
			assert.Equal(t, "answer", content)
			assert.Contains(t, reasoning, "must be verified")

			got := bodies()
			require.Len(t, got, 2)
			assert.NotContains(t, got[1], `"summary"`)
		})
	}
}

// Any other error in the stream fails the call, without a retry.
func TestStreamOtherErrorNotRetried(t *testing.T) {
	t.Parallel()

	o, bodies := streamRefusingServer(t, "event: error\n"+
		`data: {"type":"error","code":"server_error","message":"The server had an error.","param":null,"sequence_number":1}`+"\n\n")
	out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
	for range out {
	}
	require.Error(t, <-errc)
	assert.Len(t, bodies(), 1)
}

// A failed response keeps its reasoning and usage for the debug log.
func TestStreamFailedResponseKeepsReasoning(t *testing.T) {
	t.Parallel()

	failed := "event: response.failed\n" +
		`data: {"type":"response.failed","sequence_number":1,"response":{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",` +
		`"error":{"code":"server_error","message":"upstream overloaded"},"incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"Still weighing the loop."}]}],` + usageJSON + `}}` + "\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(failed))
	}))
	t.Cleanup(srv.Close)
	o := &OpenAI{provider: "openai", model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}

	out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
	var reasoning string
	var usage *llm.Usage
	for r := range out {
		reasoning += r.Reasoning
		if r.Usage != nil {
			usage = r.Usage
		}
	}
	require.ErrorContains(t, <-errc, "upstream overloaded")
	assert.Equal(t, "Still weighing the loop.", reasoning)
	require.NotNil(t, usage)
}

// summaryServer answers a request asking for a summary with status and
// body, and any other with answerJSON. It counts the calls.
func summaryServer(t *testing.T, status int, body string) (*OpenAI, func() int) {
	t.Helper()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(raw), `"summary"`) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
			return
		}
		_, _ = w.Write([]byte(answerJSON))
	}))
	t.Cleanup(srv.Close)

	o := &OpenAI{provider: "openrouter", model: "gpt-test", effort: "low", client: openai.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	return o, func() int { return int(calls.Load()) }
}

// A rate limit, quota or server error is no refused summary, whatever it
// echoes of the request: the call fails, without a retry.
func TestTransientErrorEchoingSummaryNotRetried(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"rate limit": {http.StatusTooManyRequests, `{"error":{"message":"Rate limit reached for reasoning summaries.",` +
			`"type":"requests","param":"reasoning.summary","code":"rate_limit_exceeded"}}`},
		"wrapped rate limit": {http.StatusTooManyRequests, `{"error":{"message":"Provider returned error","code":429,"metadata":{` +
			`"raw":"{\"error\":{\"message\":\"Rate limit reached.\",\"param\":\"reasoning.summary\",\"code\":\"rate_limit_exceeded\"}}"}}}`},
		"quota in a 400": {http.StatusBadRequest, `{"error":{"message":"You exceeded your quota for reasoning summaries.",` +
			`"param":"reasoning.summary","code":"insufficient_quota"}}`},
		"prompt too long quoting the options": {http.StatusBadRequest, `{"error":{"message":"Too many tokens for a request with ` +
			`{\"reasoning.summary\": \"auto\"}.","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`},
		"upstream rate limit in a 400": {http.StatusBadRequest, `{"error":{"message":"Provider returned error","code":400,"metadata":{` +
			`"raw":"{\"error\":{\"message\":\"Too many reasoning summaries.\",\"code\":429}}"}}}`},
		"another parameter blamed, no code": {http.StatusBadRequest, `{"error":{"message":"Too many tokens for a request with ` +
			`{\"reasoning.summary\":\"auto\"}.","param":"input","code":null}}`},
		"unreadable upstream code": {http.StatusBadRequest, `{"error":{"message":"Provider returned error","code":400,"metadata":{` +
			`"raw":"{\"error\":{\"message\":\"Too many reasoning summaries.\",\"code\":429.0}}"}}}`},
		"unknown code": {http.StatusBadRequest, `{"error":{"message":"Reasoning summaries are paused.","param":"reasoning.summary","code":"maintenance"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o, calls := summaryServer(t, tc.status, tc.body)
			_, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
			require.Error(t, err)
			assert.Equal(t, 1, calls())
		})
	}
}

// A 200 whose response failed for the summary is retried without it, as
// the stream does.
func TestGenerateRetriesFailedResponseRefusingSummary(t *testing.T) {
	t.Parallel()

	o, calls := summaryServer(t, http.StatusOK, `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",`+
		`"error":{"code":"","message":"Your organization must be verified to generate reasoning summaries."},"incomplete_details":null,"output":[]}`)

	resp, err := o.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Contains(t, resp.Reasoning, "must be verified")
	assert.Equal(t, 2, calls())
}

// In a stream too, a transient error never passes for a refused summary.
func TestStreamTransientErrorEchoingSummaryNotRetried(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]string{
		"error payload":       `data: {"error":{"message":"Provider returned error","code":429,"metadata":{"raw":"{\"error\":{\"message\":\"Rate limit reached.\",\"param\":\"reasoning.summary\"}}"}}}` + "\n\n",
		"upstream rate limit": `data: {"error":{"message":"Provider returned error","code":400,"metadata":{"raw":"{\"error\":{\"message\":\"Too many reasoning summaries.\",\"code\":429}}"}}}` + "\n\n",
		"error event": "event: error\n" +
			`data: {"type":"error","code":"rate_limit_exceeded","message":"Rate limit reached for reasoning summaries.","param":"reasoning.summary","sequence_number":1}` + "\n\n",
		"failed response": "event: response.failed\n" +
			`data: {"type":"response.failed","sequence_number":1,"response":{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",` +
			`"error":{"code":"rate_limit_exceeded","message":"Rate limit reached for reasoning summaries."},"incomplete_details":null,"output":[]}}` + "\n\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			o, bodies := streamRefusingServer(t, refusal)
			out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
			for range out {
			}
			require.Error(t, <-errc)
			assert.Len(t, bodies(), 1)
		})
	}
}

// A status is read alike whether a layer writes it as a number or as a
// string: both are a 400 that may refuse the summary.
func TestSummaryRefusalStatusAsNumberOrString(t *testing.T) {
	t.Parallel()

	for _, code := range []string{`400`, `"400"`} {
		for name, refusal := range map[string]string{
			"stream payload": `data: {"error":{"message":"Your organization must be verified to generate reasoning summaries.",` +
				`"param":"reasoning.summary","code":` + code + `}}` + "\n\n",
			"wrapped upstream": `data: {"error":{"message":"Provider returned error","code":400,"metadata":{"raw":` +
				strconv.Quote(`{"error":{"message":"Your organization must be verified to generate reasoning summaries.","param":"reasoning.summary","code":`+code+`}}`) +
				`}}}` + "\n\n",
		} {
			t.Run(name+" "+code, func(t *testing.T) {
				t.Parallel()

				o, bodies := streamRefusingServer(t, refusal)
				out, errc := o.Stream(llm.WithReasoning(t.Context()), "", "prompt")
				var content string
				for r := range out {
					content += r.Content
				}
				require.NoError(t, <-errc)
				assert.Equal(t, "answer", content)
				assert.Len(t, bodies(), 2)
			})
		}
	}
}
