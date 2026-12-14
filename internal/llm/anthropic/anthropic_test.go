package anthropic

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/ionut-t/bark/v2/internal/llm/llmtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStream_StreamErrorAndCloseErrorDoNotHang(t *testing.T) {
	a := &Anthropic{
		model: "claude-test",
		client: anthropic.NewClient(
			option.WithAPIKey("test"),
			option.WithBaseURL("http://llm.test"),
			option.WithHTTPClient(llmtest.StreamErrorClient()),
			option.WithMaxRetries(0),
		),
	}

	out, errc := a.Stream(t.Context(), "", "prompt")
	llmtest.AssertStreamCloses(t, out, errc)
}

func TestNew(t *testing.T) {
	c := New("some-model", "fake-key", "high")
	require.NotNil(t, c)
	assert.Equal(t, "some-model", c.model)
	assert.Equal(t, "high", c.effort)
}

// Every call has room for the thinking a long review takes: at 16,000
// tokens Claude Sonnet 5.5 spent them all thinking on a 140k-token review
// and wrote nothing. Generate streams too, as the SDK sends no cap over
// about 21k without streaming, and CI reviews aren't streamed.
func TestMaxTokens(t *testing.T) {
	var mu sync.Mutex
	var bodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		if bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(
				"event: message_start\n" +
					`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}` + "\n\n" +
					"event: content_block_start\n" +
					`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"ok"}}` + "\n\n" +
					"event: content_block_stop\n" +
					`data: {"type":"content_block_stop","index":0}` + "\n\n" +
					"event: message_stop\n" +
					`data: {"type":"message_stop"}` + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"claude-test",` +
			`"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()
	a := &Anthropic{model: "claude-sonnet-5-5", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}

	_, err := a.Generate(t.Context(), "system", "prompt")
	require.NoError(t, err)
	out, errc := a.Stream(t.Context(), "system", "prompt")
	for range out {
	}
	require.NoError(t, <-errc)

	require.Len(t, bodies, 2)
	for i, call := range []string{"Generate", "Stream"} {
		var got struct {
			MaxTokens int  `json:"max_tokens"`
			Stream    bool `json:"stream"`
		}
		require.NoError(t, json.Unmarshal(bodies[i], &got))
		assert.Equal(t, 64_000, got.MaxTokens, call)
		assert.True(t, got.Stream, call)
	}
}
