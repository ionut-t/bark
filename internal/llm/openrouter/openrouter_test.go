package openrouter

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/ssestream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNewTargetsOpenRouterAndDoesNotLeakOpenAIEnv(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://[invalid")
	t.Setenv("OPENAI_API_KEY", "sk-openai-should-not-win")
	t.Setenv("OPENAI_ORG_ID", "org-leak")
	t.Setenv("OPENAI_PROJECT_ID", "proj-leak")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-OpenAI-Leak: secret")

	var gotURL, gotAuth, gotOrg, gotProj, gotLeak, gotReferer, gotTitle string
	var gotBody map[string]any

	client := newClient(
		"qwen/qwen3-coder",
		"sk-or-v1-testkey",
		"high",
		option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				gotURL = r.URL.String()
				gotAuth = r.Header.Get("Authorization")
				gotOrg = r.Header.Get("OpenAI-Organization")
				gotProj = r.Header.Get("OpenAI-Project")
				gotLeak = r.Header.Get("X-OpenAI-Leak")
				gotReferer = r.Header.Get("HTTP-Referer")
				gotTitle = r.Header.Get("X-Title")

				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)
				require.NoError(t, json.Unmarshal(raw, &gotBody))

				respBody := `{"id":"r","object":"response","created_at":0,"model":"qwen/qwen3-coder","status":"completed",` +
					`"incomplete_details":null,"output":[{"type":"message","id":"m","role":"assistant","status":"completed",` +
					`"content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
					`"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":40,"cache_write_tokens":10},` +
					`"output_tokens":20,"output_tokens_details":{"reasoning_tokens":5},"total_tokens":120,"cost":0.0042}}`

				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(respBody)),
					Request:    r,
				}, nil
			}),
		}),
		option.WithMaxRetries(0),
	)

	resp, err := client.Generate(t.Context(), "sys", "prompt")
	require.NoError(t, err)

	assert.Equal(t, "https://openrouter.ai/api/v1/responses", gotURL)
	assert.Equal(t, "Bearer sk-or-v1-testkey", gotAuth)
	assert.Empty(t, gotOrg)
	assert.Empty(t, gotProj)
	assert.Empty(t, gotLeak)
	assert.Equal(t, "https://github.com/ionut-t/bark", gotReferer)
	assert.Equal(t, "Bark", gotTitle)
	assert.Equal(t, "qwen/qwen3-coder", gotBody["model"])
	assert.Equal(t, map[string]any{"effort": "high"}, gotBody["reasoning"])
	assert.Nil(t, gotBody["prompt_cache_options"])

	assert.Equal(t, "ok", resp.Content)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(40), resp.Usage.CachedInputTokens)
	assert.Equal(t, int64(10), resp.Usage.CacheWriteTokens)
	require.NotNil(t, resp.Usage.Cost)
	assert.InDelta(t, 0.0042, *resp.Usage.Cost, 1e-12)
}

func TestStreamExtractsCostAndFreeZeroCost(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		costJSON string
		wantCost float64
	}{
		{name: "paid", costJSON: `"cost":0.0012`, wantCost: 0.0012},
		{name: "free", costJSON: `"cost":0`, wantCost: 0},
		{name: "byok", costJSON: `"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":0.0123}`, wantCost: 0.0123},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := newClient(
				"qwen/qwen3-coder:free",
				"sk-or-v1-testkey",
				"",
				option.WithHTTPClient(&http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						raw, err := io.ReadAll(r.Body)
						require.NoError(t, err)
						assert.NotContains(t, string(raw), `"reasoning"`)

						sse := "event: response.output_text.delta\n" +
							`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"hi","logprobs":[],"sequence_number":1}` + "\n\n" +
							"event: response.completed\n" +
							`data: {"type":"response.completed","sequence_number":2,"response":{"id":"r","object":"response","created_at":0,"model":"qwen/qwen3-coder:free","status":"completed","incomplete_details":null,"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hi","annotations":[]}]}],"usage":{"input_tokens":50,"input_tokens_details":{"cached_tokens":10},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":55,` + tc.costJSON + `}}}` + "\n\n"

						return &http.Response{
							StatusCode: http.StatusOK,
							Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
							Body:       io.NopCloser(strings.NewReader(sse)),
							Request:    r,
						}, nil
					}),
				}),
				option.WithMaxRetries(0),
			)
			out, errc := c.Stream(t.Context(), "sys", "prompt")

			var text string
			var usage *llm.Usage
			for r := range out {
				text += r.Content
				if r.Usage != nil {
					usage = r.Usage
				}
			}

			require.NoError(t, <-errc)
			assert.Equal(t, "hi", text)
			require.NotNil(t, usage)
			assert.Equal(t, int64(10), usage.CachedInputTokens)
			require.NotNil(t, usage.Cost)
			assert.InDelta(t, tc.wantCost, *usage.Cost, 1e-12)
		})
	}
}

func TestBYOKCostExtraction(t *testing.T) {
	t.Parallel()

	wantPtr := func(v float64) *float64 { return &v }

	tests := []struct {
		name      string
		usageJSON string
		wantCost  *float64
	}{
		{
			name:      "non-byok with upstream_inference_cost does not double-count",
			usageJSON: `"cost":0.0042,"is_byok":false,"cost_details":{"upstream_inference_cost":0.0042}`,
			wantCost:  wantPtr(0.0042),
		},
		{
			name:      "byok within free allowance uses upstream_inference_cost",
			usageJSON: `"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":0.0123}`,
			wantCost:  wantPtr(0.0123),
		},
		{
			name:      "byok with platform fee adds cost and upstream_inference_cost",
			usageJSON: `"cost":0.0006,"is_byok":true,"cost_details":{"upstream_inference_cost":0.012}`,
			wantCost:  wantPtr(0.0126),
		},
		{
			name:      "byok with omitted cost withholds cost",
			usageJSON: `"is_byok":true,"cost_details":{"upstream_inference_cost":0.012}`,
			wantCost:  nil,
		},
		{
			name:      "byok with null cost withholds cost",
			usageJSON: `"cost":null,"is_byok":true,"cost_details":{"upstream_inference_cost":0.012}`,
			wantCost:  nil,
		},
		{
			name:      "malformed is_byok flag withholds cost",
			usageJSON: `"cost":0,"is_byok":"true","cost_details":{"upstream_inference_cost":0.0123}`,
			wantCost:  nil,
		},
		{
			name:      "null is_byok flag withholds cost",
			usageJSON: `"cost":0,"is_byok":null,"cost_details":{"upstream_inference_cost":0.0123}`,
			wantCost:  nil,
		},
		{
			name:      "omitted is_byok flag uses cost",
			usageJSON: `"cost":0.0042`,
			wantCost:  wantPtr(0.0042),
		},
		{
			name:      "byok with explicit zero upstream_inference_cost returns zero",
			usageJSON: `"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":0}`,
			wantCost:  wantPtr(0),
		},
		{
			name:      "byok with null upstream_inference_cost withholds cost",
			usageJSON: `"cost":0,"is_byok":true,"cost_details":{"upstream_inference_cost":null}`,
			wantCost:  nil,
		},
		{
			name:      "byok with missing cost_details withholds cost",
			usageJSON: `"cost":0,"is_byok":true`,
			wantCost:  nil,
		},
		{
			name:      "byok with negative cost withholds cost",
			usageJSON: `"cost":-1,"is_byok":true,"cost_details":{"upstream_inference_cost":0.01}`,
			wantCost:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			respBody := `{"id":"r","object":"response","created_at":0,"model":"openai/gpt-6.2-sol","status":"completed",` +
				`"incomplete_details":null,"output":[{"type":"message","id":"m","role":"assistant","status":"completed",` +
				`"content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
				`"usage":{"input_tokens":100,"output_tokens":20,"total_tokens":120,` + tt.usageJSON + `}}`

			c := newClient("openai/gpt-6.2-sol", "k", "", option.WithHTTPClient(&http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(respBody)),
						Request:    r,
					}, nil
				}),
			}), option.WithMaxRetries(0))

			resp, err := c.Generate(t.Context(), "", "prompt")
			require.NoError(t, err)
			require.NotNil(t, resp.Usage)
			if tt.wantCost == nil {
				assert.Nil(t, resp.Usage.Cost)
				return
			}
			require.NotNil(t, resp.Usage.Cost)
			assert.InDelta(t, *tt.wantCost, *resp.Usage.Cost, 1e-12)
		})
	}
}

func TestSharesPrompts(t *testing.T) {
	t.Parallel()

	for model, want := range map[string]bool{
		"openai/gpt-6.2-sol":             true,
		"openai/gpt-6.2":                 true,
		"openai/gpt-6.2-sol:nitro":       true,
		"openai/gpt-6.2:floor":           true,
		"openai/gpt-6.2-sol:free:nitro":  true,
		"OPENAI/GPT-6.2-SOL":             true,
		"OPENAI/GPT-6.2-SOL:NITRO":       true,
		"openai/gpt-6.2-sol:\u212a":      false,
		"openai/gpt-6.1-sol":             false,
		"openai/gpt-5.6":                 false,
		"openai/gpt-5.5":                 false,
		"openai/gpt-6.2-sol:":            false,
		"openai/gpt-6.2::nitro":          false,
		"openai/gpt-6.2-sol: :nitro":     false,
		"openai/gpt-6.2-sol:bad tag":     false,
		"openai/gpt-6.2-sol:nitro ":      false,
		"openai/gpt-6.2-sol:?":           false,
		"openai/gpt-6.2-sol:-":           false,
		"openai/gpt-6.2-sol bad":         false,
		" openai/gpt-6.2-sol":            false,
		"openai/sub/gpt-6.2-sol":         false,
		"openai/ft:gpt-6.2-sol:org::abc": false,
		"gpt-6.2-sol":                    false,
		"other/gpt-6.2-sol":              false,
		"qwen/qwen3-coder":               false,
		"anthropic/claude-sonnet-4.5":    false,
	} {
		assert.Equal(t, want, llm.SharesPrompts(New(model, "k", "")), model)
	}
}

func TestExplicitCacheModeAndSharedPrompt(t *testing.T) {
	t.Parallel()

	type requestPayload struct {
		Input []struct {
			Role    string `json:"role"`
			Content []struct {
				Type                  string          `json:"type"`
				Text                  string          `json:"text"`
				PromptCacheBreakpoint json.RawMessage `json:"prompt_cache_breakpoint"`
			} `json:"content"`
		} `json:"input"`
		PromptCacheOptions json.RawMessage `json:"prompt_cache_options"`
	}

	captureClient := func(t *testing.T, model string) (llm.LLM, *[]requestPayload) {
		t.Helper()

		var payloads []requestPayload
		c := newClient(model, "sk-or-v1-testkey", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				raw, err := io.ReadAll(r.Body)
				require.NoError(t, err)

				var got requestPayload
				require.NoError(t, json.Unmarshal(raw, &got))
				payloads = append(payloads, got)

				respBody := `{"id":"r","object":"response","created_at":0,"model":"` + model + `","status":"completed",` +
					`"incomplete_details":null,"output":[{"type":"message","id":"m","role":"assistant","status":"completed",` +
					`"content":[{"type":"output_text","text":"ok","annotations":[]}]}],` +
					`"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}`

				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(respBody)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		return c, &payloads
	}

	t.Run("generate explicit cache mode", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name           string
			model          string
			willShare      bool
			wantExplicit   bool
			wantBreakpoint bool
		}{
			{
				name:           "gpt-6.2 shared",
				model:          "openai/gpt-6.2-sol",
				willShare:      true,
				wantExplicit:   true,
				wantBreakpoint: true,
			},
			{
				name:           "gpt-6.2 one-shot",
				model:          "openai/gpt-6.2-sol",
				willShare:      false,
				wantExplicit:   true,
				wantBreakpoint: false,
			},
			{
				name:           "gpt-5.6 explicit only",
				model:          "openai/gpt-5.6",
				willShare:      true,
				wantExplicit:   true,
				wantBreakpoint: false,
			},
			{
				name:           "gpt-6.1 explicit only",
				model:          "openai/gpt-6.1-sol",
				willShare:      true,
				wantExplicit:   true,
				wantBreakpoint: false,
			},
			{
				name:           "gpt-6.2 nitro shared",
				model:          "openai/gpt-6.2-sol:nitro",
				willShare:      true,
				wantExplicit:   true,
				wantBreakpoint: true,
			},
			{
				name:           "gpt-6.2 whitespace modifier uncached",
				model:          "openai/gpt-6.2-sol: :nitro",
				willShare:      true,
				wantExplicit:   false,
				wantBreakpoint: false,
			},
			{
				name:           "gpt-5.5 uncached",
				model:          "openai/gpt-5.5",
				willShare:      true,
				wantExplicit:   false,
				wantBreakpoint: false,
			},
			{
				name:           "other vendor uncached",
				model:          "other/gpt-6.2-sol",
				willShare:      true,
				wantExplicit:   false,
				wantBreakpoint: false,
			},
			{
				name:           "qwen uncached",
				model:          "qwen/qwen3-coder",
				willShare:      true,
				wantExplicit:   false,
				wantBreakpoint: false,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()

				c, payloads := captureClient(t, tt.model)
				ctx := t.Context()
				if tt.willShare {
					ctx = llm.WithWillShare(ctx)
				}

				_, err := c.Generate(ctx, "sys", "prompt")
				require.NoError(t, err)
				require.Len(t, *payloads, 1)

				got := (*payloads)[0]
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
	})

	t.Run("generate shared matches review first message", func(t *testing.T) {
		t.Parallel()

		c, payloads := captureClient(t, "openai/gpt-6.2-sol")

		_, err := c.Generate(llm.WithWillShare(t.Context()), "review system", "review prompt")
		require.NoError(t, err)

		_, err = llm.GenerateShared(t.Context(), c, "check system", "review prompt", "check prompt")
		require.NoError(t, err)

		require.Len(t, *payloads, 2)
		reviewReq := (*payloads)[0]
		checkReq := (*payloads)[1]

		assert.JSONEq(t, `{"mode":"explicit"}`, string(checkReq.PromptCacheOptions))
		require.Len(t, checkReq.Input, 2)

		assert.Equal(t, "user", checkReq.Input[0].Role)
		require.Len(t, checkReq.Input[0].Content, 1)
		assert.Equal(t, "review prompt", checkReq.Input[0].Content[0].Text)
		assert.JSONEq(t, `{"mode":"explicit"}`, string(checkReq.Input[0].Content[0].PromptCacheBreakpoint))

		assert.Equal(t, "user", checkReq.Input[1].Role)
		require.Len(t, checkReq.Input[1].Content, 1)
		assert.Equal(t, "check prompt", checkReq.Input[1].Content[0].Text)
		assert.Nil(t, checkReq.Input[1].Content[0].PromptCacheBreakpoint)

		require.Len(t, reviewReq.Input, 1)
		assert.Equal(t, reviewReq.Input[0], checkReq.Input[0])
	})
}

func TestPromptTooLong(t *testing.T) {
	t.Parallel()

	responseClient := func(status int, contentType, body string) llm.LLM {
		return newClient("openai/gpt-6.2-sol", "sk-or-v1-testkey", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: status,
					Header:     http.Header{"Content-Type": []string{contentType}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))
	}

	httpTests := []struct {
		name    string
		body    string
		wantErr bool
	}{
		{
			name:    "metadata raw as JSON string",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":"{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"too long\"}}"}}}`,
			wantErr: true,
		},
		{
			name:    "metadata raw as JSON object",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":{"error":{"code":"context_length_exceeded","message":"too long"}}}}}`,
			wantErr: true,
		},
		{
			name:    "metadata raw with array param",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":{"error":{"code":"context_length_exceeded","message":"too long","param":["input"]}}}}}`,
			wantErr: true,
		},
		{
			name:    "other upstream error code",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":{"error":{"code":"model_not_found","message":"bad"}}}}}`,
			wantErr: false,
		},
	}

	for _, tt := range httpTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := responseClient(http.StatusBadRequest, "application/json", tt.body)
			for name, call := range map[string]func() error{
				"Generate": func() error {
					_, err := c.Generate(t.Context(), "system", "prompt")
					return err
				},
				"GenerateShared": func() error {
					_, err := llm.GenerateShared(t.Context(), c, "system", "shared", "prompt")
					return err
				},
				"Stream": func() error {
					out, errc := c.Stream(t.Context(), "system", "prompt")
					for range out {
					}
					return <-errc
				},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()

					err := call()
					require.Error(t, err)
					if tt.wantErr {
						assert.ErrorIs(t, err, llm.ErrPromptTooLong)
					} else {
						assert.NotErrorIs(t, err, llm.ErrPromptTooLong)
					}
				})
			}
		})
	}

	sseTests := []struct {
		name    string
		body    string
		wantErr bool
		wantMsg string
	}{
		{
			name:    "SSE top-level error code",
			body:    `{"error":{"code":"context_length_exceeded","message":"too long"}}`,
			wantErr: true,
		},
		{
			name:    "SSE metadata raw as JSON string",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":"{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"too long\"}}"}}}`,
			wantErr: true,
		},
		{
			name:    "SSE metadata raw as JSON object",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":{"error":{"code":"context_length_exceeded","message":"too long"}}}}}`,
			wantErr: true,
		},
		{
			name:    "SSE nested error with array param",
			body:    `{"error":{"code":"context_length_exceeded","message":"too long","param":["input"]}}`,
			wantErr: true,
			wantMsg: "too long",
		},
		{
			name:    "SSE other error with array param",
			body:    `{"error":{"code":"model_not_found","message":"missing model","param":["model"]}}`,
			wantErr: false,
			wantMsg: "missing model",
		},
		{
			name:    "SSE other upstream error code",
			body:    `{"error":{"code":400,"message":"Provider returned error","metadata":{"raw":{"error":{"code":"model_not_found","message":"bad"}}}}}`,
			wantErr: false,
		},
	}

	for _, tt := range sseTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := responseClient(http.StatusOK, "text/event-stream", "data: "+tt.body+"\n\n")
			out, errc := c.Stream(t.Context(), "system", "prompt")
			for range out {
			}

			err := <-errc
			require.Error(t, err)
			var se *ssestream.StreamError
			assert.ErrorAs(t, err, &se)
			if tt.wantMsg != "" {
				assert.Contains(t, err.Error(), tt.wantMsg)
			}
			if tt.wantErr {
				assert.ErrorIs(t, err, llm.ErrPromptTooLong)
			} else {
				assert.NotErrorIs(t, err, llm.ErrPromptTooLong)
			}
		})
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "flat SSE error event metadata raw as JSON object",
			body: `{"type":"error","code":"provider_error","message":"Provider returned error","metadata":{"raw":{"error":{"code":"context_length_exceeded","message":"too long"}}}}`,
		},
		{
			name: "flat SSE error event metadata raw as JSON string",
			body: `{"type":"error","code":"provider_error","message":"Provider returned error","metadata":{"raw":"{\"error\":{\"code\":\"context_length_exceeded\",\"message\":\"too long\"}}"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			c := responseClient(http.StatusOK, "text/event-stream", "event: error\ndata: "+tc.body+"\n\n")
			out, errc := c.Stream(t.Context(), "system", "prompt")
			for range out {
			}

			err := <-errc
			require.Error(t, err)
			assert.ErrorIs(t, err, llm.ErrPromptTooLong)
			assert.Contains(t, err.Error(), "too long")
		})
	}
}

func TestErrorsNameOpenRouter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		headers http.Header
		body    string
		wantErr string
	}{
		{
			name:    "402 insufficient credits",
			status:  http.StatusPaymentRequired,
			headers: http.Header{"Content-Type": []string{"application/json"}},
			body:    `{"error":{"code":402,"message":"Insufficient credits"}}`,
			wantErr: "openrouter API error (402 Payment Required): Insufficient credits",
		},
		{
			name:    "401 unauthorized",
			status:  http.StatusUnauthorized,
			headers: http.Header{"Content-Type": []string{"application/json"}},
			body:    `{"error":{"code":401,"message":"User not found."}}`,
			wantErr: "openrouter API error (401 Unauthorized): User not found.",
		},
		{
			name:    "502 upstream metadata raw",
			status:  http.StatusBadGateway,
			headers: http.Header{"Content-Type": []string{"application/json"}},
			body:    `{"error":{"code":502,"message":"Provider returned error","metadata":{"raw":"{\"error\":{\"message\":\"upstream rate limit\"}}"}}}`,
			wantErr: "openrouter API error (502 Bad Gateway): Provider returned error: upstream rate limit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: tt.status,
						Header:     tt.headers,
						Body:       io.NopCloser(strings.NewReader(tt.body)),
						Request:    r,
					}, nil
				}),
			}), option.WithMaxRetries(0))

			_, err := c.Generate(t.Context(), "", "prompt")
			require.Error(t, err)
			assert.Equal(t, tt.wantErr, err.Error())
			assert.NotContains(t, err.Error(), "OpenAI API error")

			out, errc := c.Stream(t.Context(), "", "prompt")
			for range out {
			}
			streamErr := <-errc
			require.Error(t, streamErr)
			assert.Equal(t, tt.wantErr, streamErr.Error())
			assert.NotContains(t, streamErr.Error(), "OpenAI API error")
		})
	}

	t.Run("mid-stream SSE error object", func(t *testing.T) {
		t.Parallel()

		sse := "data: " + `{"error":{"code":402,"message":"Insufficient credits"}}` + "\n\n"
		c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		out, errc := c.Stream(t.Context(), "", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.Equal(t, "openrouter stream error: Insufficient credits", err.Error())
	})

	t.Run("raw metadata fallback is dropped and secrets/control chars sanitized", func(t *testing.T) {
		t.Parallel()

		secret := "sk-" + "proj-" + strings.Repeat("Ab3_-", 10)
		splitSecret := "sk-" + `\u001b[31m` + "proj-" + strings.Repeat("Ab3_-", 10)
		body := `{"error":{"code":502,"message":"\u001b[31mBad key ` + splitSecret + `\nline2\u001b[0m","metadata":{"raw":"raw upstream dump ` + secret + `"}}}`

		c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		_, err := c.Generate(t.Context(), "", "prompt")
		require.Error(t, err)
		assert.Equal(t, "openrouter API error (502 Bad Gateway): Bad key [REDACTED:openai-api-key] line2", err.Error())
		assert.NotContains(t, err.Error(), secret)
		assert.NotContains(t, err.Error(), "raw upstream dump")
		assert.NotContains(t, err.Error(), "\x1b")
	})

	t.Run("metadata.raw as JSON object in HTTP and SSE errors", func(t *testing.T) {
		t.Parallel()

		httpBody := `{"error":{"code":502,"message":"Provider returned error","metadata":{"raw":{"error":{"message":"upstream object error"}}}}}`
		c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(httpBody)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		_, err := c.Generate(t.Context(), "", "prompt")
		require.Error(t, err)
		assert.Equal(t, "openrouter API error (502 Bad Gateway): Provider returned error: upstream object error", err.Error())

		sse := "data: " + httpBody + "\n\n"
		sc := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		out, errc := sc.Stream(t.Context(), "", "prompt")
		for range out {
		}
		streamErr := <-errc
		require.Error(t, streamErr)
		assert.Equal(t, "openrouter stream error: Provider returned error: upstream object error", streamErr.Error())
	})

	t.Run("metadata.raw unexpected error or message field type does not hide valid message", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name string
			raw  string
			want string
		}{
			{
				name: "string error alongside top-level message",
				raw:  `{"message":"Upstream quota exhausted","error":"rate_limit"}`,
				want: "openrouter API error (502 Bad Gateway): Provider returned error: Upstream quota exhausted",
			},
			{
				name: "non-string message alongside nested error.message",
				raw:  `{"error":{"message":"upstream object error"},"message":123}`,
				want: "openrouter API error (502 Bad Gateway): Provider returned error: upstream object error",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				body := `{"error":{"code":502,"message":"Provider returned error","metadata":{"raw":` + tc.raw + `}}}`
				c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{
							StatusCode: http.StatusBadGateway,
							Header:     http.Header{"Content-Type": []string{"application/json"}},
							Body:       io.NopCloser(strings.NewReader(body)),
							Request:    r,
						}, nil
					}),
				}), option.WithMaxRetries(0))

				_, err := c.Generate(t.Context(), "", "prompt")
				require.Error(t, err)
				assert.Equal(t, tc.want, err.Error())
			})
		}
	})

	t.Run("unhandled SSE error object without message uses fixed fallback and preserves Unwrap", func(t *testing.T) {
		t.Parallel()

		secret := "sk-" + "proj-" + strings.Repeat("Ab3_-", 10)
		sse := "data: " + `{"error":{"code":500,"metadata":{"secret":"` + secret + `"}}}` + "\n\n"
		c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		out, errc := c.Stream(t.Context(), "", "prompt")
		for range out {
		}
		err := <-errc
		require.Error(t, err)
		assert.Equal(t, "openrouter stream error: upstream error", err.Error())
		assert.NotContains(t, err.Error(), secret)

		var se *ssestream.StreamError
		assert.ErrorAs(t, err, &se)
	})

	t.Run("HTTP 200 top-level error without status surfaces provider message", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"message":"upstream quota exceeded"}}`
		c := newClient("qwen/qwen3-coder", "k", "", option.WithHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			}),
		}), option.WithMaxRetries(0))

		_, err := c.Generate(t.Context(), "", "prompt")
		require.Error(t, err)
		assert.Equal(t, "openrouter request failed: upstream quota exceeded", err.Error())
	})
}

// sseClient answers a stream with body and any other call with whole.
func sseClient(t *testing.T, sse, whole string) option.RequestOption {
	t.Helper()

	return option.WithHTTPClient(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			body, typ := whole, "application/json"
			if strings.Contains(string(raw), `"stream":true`) {
				body, typ = sse, "text/event-stream"
			}

			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{typ}},
				Body:       io.NopCloser(strings.NewReader(body)),
				Request:    r,
			}, nil
		}),
	})
}

// Models that show their reasoning (DeepSeek, Qwen) send it as reasoning
// text, not a summary; it comes back as Reasoning, a paragraph a part,
// apart from the answer.
func TestReasoningText(t *testing.T) {
	t.Parallel()

	const response = `{"id":"r","object":"response","created_at":0,"model":"deepseek/deepseek-r1","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[],"content":[{"type":"reasoning_text","text":"First the loop."},{"type":"reasoning_text","text":"Then the map."}]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` +
		`"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
	sse := "event: response.reasoning_text.delta\n" +
		`data: {"type":"response.reasoning_text.delta","item_id":"rs","output_index":0,"content_index":0,"delta":"First ","sequence_number":1}` + "\n\n" +
		"event: response.reasoning_text.delta\n" +
		`data: {"type":"response.reasoning_text.delta","item_id":"rs","output_index":0,"content_index":0,"delta":"the loop.","sequence_number":2}` + "\n\n" +
		"event: response.reasoning_text.delta\n" +
		`data: {"type":"response.reasoning_text.delta","item_id":"rs","output_index":0,"content_index":1,"delta":"Then the map.","sequence_number":3}` + "\n\n" +
		"event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":1,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":4}` + "\n\n" +
		"event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":5,"response":` + response + `}` + "\n\n"

	c := newClient("deepseek/deepseek-r1", "sk-or-v1-testkey", "low", sseClient(t, sse, response), option.WithMaxRetries(0))
	ctx := llm.WithReasoning(t.Context())

	out, errc := c.Stream(ctx, "", "prompt")
	var content, reasoning string
	for r := range out {
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "First the loop.\n\nThen the map.", reasoning)

	resp, err := c.Generate(ctx, "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Equal(t, "First the loop.\n\nThen the map.", resp.Reasoning)
}

// OpenRouter's docs show summary parts as plain strings, not OpenAI's
// objects; those are read too.
func TestReasoningSummaryAsStrings(t *testing.T) {
	t.Parallel()

	const response = `{"id":"r","object":"response","created_at":0,"model":"openai/o4-mini","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":["Reading the diff.","Checking the loop."]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` +
		`"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`

	c := newClient("openai/o4-mini", "sk-or-v1-testkey", "low", sseClient(t, "", response), option.WithMaxRetries(0))

	resp, err := c.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Equal(t, "Reading the diff.\n\nChecking the loop.", resp.Reasoning)
}
