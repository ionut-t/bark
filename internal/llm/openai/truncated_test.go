package openai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/llm/llmtest"
	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const usageJSON = `"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":5,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":15}`

var endings = []struct {
	name      string
	status    string
	details   string
	event     string
	truncated bool
}{
	{name: "completed", status: "completed", details: `null`, event: "response.completed"},
	{name: "output limit", status: "incomplete", details: `{"reason":"max_output_tokens"}`, event: "response.incomplete", truncated: true},
}

func responseJSON(status, details string) string {
	return responseWith(status, details, `{"type":"output_text","text":"answer","annotations":[]}`)
}

// responseWith is a response whose message has content, a JSON list without
// its brackets.
func responseWith(status, details, content string) string {
	return `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"` + status + `",` +
		`"incomplete_details":` + details + `,` +
		`"output":[{"type":"message","id":"m","role":"assistant","status":"` + status + `",` +
		`"content":[` + content + `]}],` + usageJSON + `}`
}

// An answer cut off at the output limit is marked as truncated.
func TestGenerateTruncated(t *testing.T) {
	t.Parallel()

	for _, tt := range endings {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := clientFor(llmtest.JSONClient(responseJSON(tt.status, tt.details)))

			resp, err := o.Generate(t.Context(), "", "prompt")
			require.NoError(t, err)
			assert.Equal(t, "answer", resp.Content)
			assert.Equal(t, tt.truncated, resp.Truncated)
		})
	}
}

// A stream that ends incomplete is marked as truncated when it hit the
// output limit, and still reports its usage.
func TestStreamTruncated(t *testing.T) {
	t.Parallel()

	for _, tt := range endings {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(
					"event: response.output_text.delta\n" +
						`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"answer","logprobs":[],"sequence_number":1}` + "\n\n" +
						"event: " + tt.event + "\n" +
						`data: {"type":"` + tt.event + `","sequence_number":2,"response":` + responseJSON(tt.status, tt.details) + `}` + "\n\n"))
			}))
			defer srv.Close()

			o := &OpenAI{model: "gpt-test", client: openai.NewClient(
				option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
			)}

			out, errc := o.Stream(t.Context(), "", "prompt")
			var text string
			var usage *llm.Usage
			var truncated bool
			for r := range out {
				text += r.Content
				truncated = truncated || r.Truncated
				if r.Usage != nil {
					usage = r.Usage
				}
			}
			require.NoError(t, <-errc)
			assert.Equal(t, "answer", text)
			assert.Equal(t, tt.truncated, truncated)
			require.NotNil(t, usage)
			assert.Equal(t, int64(15), usage.TotalTokens)
		})
	}
}

func TestGenerateFailedStatusReturnsError(t *testing.T) {
	t.Parallel()

	body := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",` +
		`"error":{"code":"server_error","message":"upstream overloaded"},` +
		`"incomplete_details":null,"output":[],"usage":null}`

	o := clientFor(llmtest.JSONClient(body))

	_, err := o.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "openai request failed")
	assert.Contains(t, err.Error(), "upstream overloaded")
}

func TestStreamFailedAndErrorEventsReturnError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sse     string
		wantErr string
	}{
		{
			name: "response.failed",
			sse: "event: response.failed\n" +
				`data: {"type":"response.failed","sequence_number":1,"response":{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed","error":{"code":"server_error","message":"provider timeout"},"incomplete_details":null,"output":[]}}` + "\n\n",
			wantErr: "provider timeout",
		},
		{
			name: "error event",
			sse: "event: error\n" +
				`data: {"type":"error","code":"rate_limit","message":"rate limit hit","param":"","sequence_number":1}` + "\n\n",
			wantErr: "rate limit hit",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := clientFor(llmtest.SSEClient(tt.sse))

			out, errc := o.Stream(t.Context(), "", "prompt")
			for range out {
			}
			err := <-errc
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestHTTPErrorsSurfaceMessageInGenerateAndStream(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{
			name:    "401 unauthorized",
			status:  http.StatusUnauthorized,
			body:    `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`,
			wantErr: "openai API error (401 Unauthorized): Incorrect API key provided",
		},
		{
			name:    "429 rate limited",
			status:  http.StatusTooManyRequests,
			body:    `{"error":{"message":"Rate limit reached","type":"rate_limit_exceeded"}}`,
			wantErr: "openai API error (429 Too Many Requests): Rate limit reached",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			o := clientFor(llmtest.ErrorClient(tt.status, tt.body))

			_, err := o.Generate(t.Context(), "", "prompt")
			require.Error(t, err)
			assert.Equal(t, tt.wantErr, err.Error())
			assert.NotContains(t, err.Error(), "OpenAI API error")

			out, errc := o.Stream(t.Context(), "", "prompt")
			for range out {
			}
			streamErr := <-errc
			require.Error(t, streamErr)
			assert.Equal(t, tt.wantErr, streamErr.Error())
			assert.NotContains(t, streamErr.Error(), "OpenAI API error")
		})
	}
}

func TestStreamInBandErrorObjectSurfacesMessage(t *testing.T) {
	t.Parallel()

	sse := "data: " + `{"error":{"code":402,"message":"Insufficient credits"}}` + "\n\n"
	o := clientFor(llmtest.SSEClient(sse))

	out, errc := o.Stream(t.Context(), "", "prompt")
	for range out {
	}
	err := <-errc
	require.Error(t, err)
	assert.Equal(t, "openai stream error: Insufficient credits", err.Error())
}

func TestStreamCleanEOFWithoutTerminalEventReturnsError(t *testing.T) {
	t.Parallel()

	sse := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"partial","logprobs":[],"sequence_number":1}` + "\n\n"

	o := clientFor(llmtest.SSEClient(sse))

	out, errc := o.Stream(t.Context(), "", "prompt")
	var text string
	for r := range out {
		text += r.Content
	}
	err := <-errc
	assert.Equal(t, "partial", text)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stream ended before the response completed")
}

func TestGenerateFailedPromptTooLongAndStatuslessErrorEnvelope(t *testing.T) {
	t.Parallel()

	t.Run("failed status context_length_exceeded wraps ErrPromptTooLong", func(t *testing.T) {
		t.Parallel()

		body := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"failed",` +
			`"error":{"code":"context_length_exceeded","message":"prompt too long"},` +
			`"incomplete_details":null,"output":[],"usage":null}`

		o := clientFor(llmtest.JSONClient(body))

		_, err := o.Generate(t.Context(), "", "prompt")
		require.ErrorIs(t, err, llm.ErrPromptTooLong)
		assert.Contains(t, err.Error(), "prompt too long")
	})

	t.Run("HTTP 200 error envelope without status surfaces message", func(t *testing.T) {
		t.Parallel()

		body := `{"error":{"code":"server_error","message":"upstream stalled"}}`
		o := clientFor(llmtest.JSONClient(body))

		_, err := o.Generate(t.Context(), "", "prompt")
		require.Error(t, err)
		assert.Equal(t, "openai request failed: upstream stalled", err.Error())
	})
}

func TestGenerateEmptyTextPreservesUsageAndTruncated(t *testing.T) {
	t.Parallel()

	body := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"incomplete",` +
		`"incomplete_details":{"reason":"max_output_tokens"},"output":[],` +
		`"usage":{"input_tokens":100,"input_tokens_details":{"cached_tokens":0},"output_tokens":500,"output_tokens_details":{"reasoning_tokens":500},"total_tokens":600,"cost":0.0123}}`

	o := clientFor(llmtest.JSONClient(body))

	resp, err := o.Generate(t.Context(), "", "prompt")
	require.EqualError(t, err, "no response from LLM")
	assert.True(t, resp.Truncated)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(600), resp.Usage.TotalTokens)
	require.NotNil(t, resp.Usage.Cost)
	assert.InDelta(t, 0.0123, *resp.Usage.Cost, 1e-12)
}

func TestStreamStopsImmediatelyOnTerminalEventWithoutEOF(t *testing.T) {
	t.Parallel()

	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })

	go func() {
		_, _ = pw.Write([]byte(
			"event: response.output_text.delta\n" +
				`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"done","logprobs":[],"sequence_number":1}` + "\n\n" +
				"event: response.completed\n" +
				`data: {"type":"response.completed","sequence_number":2,"response":` + responseJSON("completed", "null") + `}` + "\n\n",
		))
		// Keep pipe open without sending EOF to prove Stream exits on the terminal event.
	}()

	o := clientFor(&http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       pr,
				Request:    r,
			}, nil
		}),
	})

	out, errc := o.Stream(t.Context(), "", "prompt")
	done := make(chan struct{})
	var text string
	var usage *llm.Usage
	var streamErr error
	go func() {
		defer close(done)
		for r := range out {
			text += r.Content
			if r.Usage != nil {
				usage = r.Usage
			}
		}
		streamErr = <-errc
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream waited for EOF after response.completed")
	}

	require.NoError(t, streamErr)
	assert.Equal(t, "done", text)
	require.NotNil(t, usage)
	assert.Equal(t, int64(15), usage.TotalTokens)
}

// An answer the model didn't finish, or never wrote, is an error from both
// Generate and Stream, which still report its usage.
func TestUnfinishedAnswerIsAnError(t *testing.T) {
	t.Parallel()

	const text = `{"type":"output_text","text":"partial","annotations":[]}`

	tests := []struct {
		name    string
		status  string
		details string
		content string
		wantErr string
	}{
		{"content filter after text", "incomplete", `{"reason":"content_filter"}`, text, "content_filter"},
		{"content filter without text", "incomplete", `{"reason":"content_filter"}`, "", "content_filter"},
		{"incomplete without a reason", "incomplete", `null`, text, "reason: incomplete"},
		{"cancelled after text", "cancelled", `null`, text, "cancelled"},
		{"refusal", "completed", `null`, `{"type":"refusal","refusal":"I can't help with that."}`, "I can't help with that."},
		{"refusal after text", "completed", `null`, text + `,{"type":"refusal","refusal":"I can't go on."}`, "I can't go on."},
		{"no text", "completed", `null`, "", "no response from LLM"},
		{"only whitespace", "completed", `null`, `{"type":"output_text","text":" \n","annotations":[]}`, "no response from LLM"},
		{"no text at the output limit", "incomplete", `{"reason":"max_output_tokens"}`, "", "no response from LLM"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := responseWith(tt.status, tt.details, tt.content)

			resp, err := clientFor(llmtest.JSONClient(body)).Generate(t.Context(), "", "prompt")
			require.ErrorContains(t, err, tt.wantErr)
			require.NotNil(t, resp.Usage)
			assert.Equal(t, int64(15), resp.Usage.TotalTokens)

			event := "response.completed"
			if tt.status == "incomplete" {
				event = "response.incomplete"
			}
			sse := "event: " + event + "\n" +
				`data: {"type":"` + event + `","sequence_number":2,"response":` + body + `}` + "\n\n"

			out, errc := clientFor(llmtest.SSEClient(sse)).Stream(t.Context(), "", "prompt")
			var usage *llm.Usage
			for r := range out {
				if r.Usage != nil {
					usage = r.Usage
				}
			}
			require.ErrorContains(t, <-errc, tt.wantErr)
			require.NotNil(t, usage)
			assert.Equal(t, int64(15), usage.TotalTokens)
		})
	}
}

// A provider that sends no text deltas, or only whitespace, still gives the
// answer in the last event; whitespace already sent isn't repeated.
func TestStreamTextOnlyInLastEvent(t *testing.T) {
	t.Parallel()

	const blankDelta = "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","item_id":"m","output_index":0,"content_index":0,"delta":"    ","logprobs":[],"sequence_number":1}` + "\n\n"

	tests := []struct {
		name   string
		deltas string
		text   string
	}{
		{"no deltas", "", "answer"},
		{"whitespace delta", blankDelta, "    answer"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := responseWith("completed", "null", `{"type":"output_text","text":"`+tt.text+`","annotations":[]}`)
			sse := tt.deltas + "event: response.completed\n" +
				`data: {"type":"response.completed","sequence_number":2,"response":` + body + `}` + "\n\n"

			out, errc := clientFor(llmtest.SSEClient(sse)).Stream(t.Context(), "", "prompt")
			var text string
			for r := range out {
				text += r.Content
			}
			require.NoError(t, <-errc)
			assert.Equal(t, tt.text, text)
		})
	}
}

// Reasoning and text that both come only in the last event are sent in
// chunks of their own, the reasoning first.
func TestStreamLastEventSplitsReasoning(t *testing.T) {
	t.Parallel()

	body := `{"id":"r","object":"response","created_at":0,"model":"gpt-test","status":"completed","incomplete_details":null,` +
		`"output":[{"type":"reasoning","id":"rs","summary":[{"type":"summary_text","text":"thinking"}]},` +
		`{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"output_text","text":"answer","annotations":[]}]}],` + usageJSON + `}`
	sse := "event: response.completed\n" +
		`data: {"type":"response.completed","sequence_number":1,"response":` + body + `}` + "\n\n"

	out, errc := clientFor(llmtest.SSEClient(sse)).Stream(llm.WithReasoning(t.Context()), "", "prompt")
	var chunks []string
	for r := range out {
		chunks = append(chunks, r.Reasoning+"|"+r.Content)
	}
	require.NoError(t, <-errc)
	assert.Equal(t, []string{"thinking|", "|answer"}, chunks)
}

func clientFor(client *http.Client) *OpenAI {
	return &OpenAI{
		model: "gpt-test",
		client: openai.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(client),
			option.WithMaxRetries(0),
		),
	}
}
