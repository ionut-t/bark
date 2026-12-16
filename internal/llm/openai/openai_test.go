package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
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
// the check can fall back to its shorter layout.
func TestGenerateShared_PromptTooLong(t *testing.T) {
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
	_, err := o.GenerateShared(t.Context(), "system", "shared", "prompt")
	assert.ErrorIs(t, err, llm.ErrPromptTooLong)

	o.client = openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(llmtest.ErrorClient(http.StatusBadRequest,
			`{"error":{"message":"bad","type":"invalid_request_error","param":"model","code":"model_not_found"}}`)),
		option.WithMaxRetries(0),
	)
	_, err = o.GenerateShared(t.Context(), "system", "shared", "prompt")
	require.Error(t, err)
	assert.NotErrorIs(t, err, llm.ErrPromptTooLong)
}
