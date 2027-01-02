package anthropic

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Generate and Stream read every content block, not only the first: thinking
// blocks can come before the text, and the text can be split across blocks.
func TestContentBlocks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		content   string
		stop      string
		want      string
		wantErrIn []string
	}{
		{
			name:    "first block is not text",
			content: `{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"answer"}`,
			stop:    "end_turn",
			want:    "answer",
		},
		{
			name:    "text split across blocks",
			content: `{"type":"text","text":"first "},{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"text","text":"second"}`,
			stop:    "end_turn",
			want:    "first second",
		},
		{
			name:      "only empty text",
			content:   `{"type":"text","text":""}`,
			stop:      "max_tokens",
			wantErrIn: []string{"text", "max_tokens"},
		},
		{
			name:      "no text blocks",
			content:   `{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"redacted_thinking","data":"x"}`,
			stop:      "max_tokens",
			wantErrIn: []string{"thinking", "redacted_thinking", "max_tokens"},
		},
		{
			name:      "no blocks",
			content:   ``,
			stop:      "refusal",
			wantErrIn: []string{"refusal"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			body := `{"id":"m","type":"message","role":"assistant","model":"claude-test",` +
				`"content":[` + tt.content + `],"stop_reason":"` + tt.stop + `",` +
				`"usage":{"input_tokens":10,"output_tokens":5}}`
			a := &Anthropic{model: "claude-test", client: anthropic.NewClient(
				option.WithAPIKey("test"),
				option.WithBaseURL("http://llm.test"),
				option.WithHTTPClient(messageClient(t, body)),
				option.WithMaxRetries(0),
			)}

			resp, err := a.Generate(t.Context(), "", "prompt")
			if tt.wantErrIn != nil {
				require.Error(t, err)
				for _, s := range tt.wantErrIn {
					assert.ErrorContains(t, err, s)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, resp.Content)
			require.NotNil(t, resp.Usage)
			assert.Equal(t, int64(15), resp.Usage.TotalTokens)

			out, errc := a.Stream(t.Context(), "", "prompt")
			var text string
			for r := range out {
				text += r.Content
			}
			require.NoError(t, <-errc)
			assert.Equal(t, tt.want, text)
		})
	}
}

// messageClient returns an HTTP client that answers every request with
// message, a Messages API response: as a stream of events when the request
// asks for one, the content blocks whole in their start events. A model
// lookup gets a 404.
func messageClient(t *testing.T, message string) *http.Client {
	t.Helper()
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(message), &m))
	var blocks []json.RawMessage
	require.NoError(t, json.Unmarshal(m["content"], &blocks))
	var usage struct {
		OutputTokens int64 `json:"output_tokens"`
	}
	require.NoError(t, json.Unmarshal(m["usage"], &usage))

	start := map[string]json.RawMessage{}
	maps.Copy(start, m)
	start["content"] = json.RawMessage(`[]`)
	start["stop_reason"] = json.RawMessage(`null`)
	event := func(name string, data any) string {
		b, err := json.Marshal(data)
		require.NoError(t, err)
		return "event: " + name + "\ndata: " + string(b) + "\n\n"
	}
	var sse strings.Builder
	sse.WriteString(event("message_start", map[string]any{"type": "message_start", "message": start}))
	for i, b := range blocks {
		sse.WriteString(event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": b}))
		sse.WriteString(event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i}))
	}
	sse.WriteString(event("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]json.RawMessage{"stop_reason": m["stop_reason"]},
		"usage": map[string]int64{"output_tokens": usage.OutputTokens},
	}))
	sse.WriteString(event("message_stop", map[string]any{"type": "message_stop"}))

	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			// The model's output limit: unknown here (see outputCap).
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"not_found_error","message":"model"}}`)),
				Request:    r,
			}, nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		contentType, payload := "application/json", message
		if strings.Contains(string(body), `"stream":true`) {
			contentType, payload = "text/event-stream", sse.String()
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{contentType}},
			Body:       io.NopCloser(strings.NewReader(payload)),
			Request:    r,
		}, nil
	})}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
