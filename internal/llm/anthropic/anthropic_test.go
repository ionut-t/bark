package anthropic

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/ionut-t/bark/v2/internal/llm"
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

func TestNewUsesKeepAliveTransport(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")

	a := New("claude-test", "fake-key", "")
	require.NotNil(t, a.httpClient)

	tr, ok := a.httpClient.Transport.(*http.Transport)
	require.True(t, ok, "expected *http.Transport, got %T", a.httpClient.Transport)
	require.NotNil(t, tr.HTTP2)
	assert.Equal(t, llm.KeepAlivePing, tr.HTTP2.SendPingTimeout)

	// Prove the SDK client sends the message request itself through
	// a.httpClient, not only the model lookup Generate makes first.
	var requests []string
	a.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.Method+" "+r.URL.Path)

		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"stop"}}`)),
			Request:    r,
		}, nil
	})

	_, err := a.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.Contains(t, requests, "POST /v1/messages")
}

// Every call has room for the thinking a long review takes: at 16,000
// tokens Claude Sonnet 5.5 spent them all thinking on a 140k-token review
// and wrote nothing. Generate streams too, as the SDK sends no cap over
// about 21k without streaming, and CI reviews aren't streamed. A model
// whose own limit is lower (Opus 4.1: 32k) gets its limit, looked up once;
// when the lookup fails (a gateway may not serve it), 64k for a model
// known to take it, and otherwise the cap every model took before.
func TestMaxTokens(t *testing.T) {
	tests := []struct {
		name        string
		model       string
		modelStatus int
		modelLimit  int
		want        int
	}{
		{name: "model allows more", model: "claude-test", modelStatus: http.StatusOK, modelLimit: 128_000, want: 64_000},
		{name: "model allows less", model: "claude-test", modelStatus: http.StatusOK, modelLimit: 32_000, want: 32_000},
		{name: "lookup fails, unknown model", model: "claude-test", modelStatus: http.StatusNotFound, want: 16_000},
		{name: "lookup fails, Sonnet 5.5", model: "claude-sonnet-5-5", modelStatus: http.StatusNotFound, want: 64_000},
		{name: "lookup fails, dated Haiku 4.5", model: "claude-haiku-4-5-20251001", modelStatus: http.StatusNotFound, want: 64_000},
		{name: "lookup fails, Fable 5", model: "claude-fable-5", modelStatus: http.StatusNotFound, want: 64_000},
		{name: "lookup fails, Opus 4.1 (32k)", model: "claude-opus-4-1", modelStatus: http.StatusNotFound, want: 16_000},
		{name: "lookup fails, server error", model: "claude-opus-5-5", modelStatus: http.StatusInternalServerError, want: 64_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			lookups := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					mu.Lock()
					lookups++
					mu.Unlock()
					assert.Equal(t, "/v1/models/"+tt.model, r.URL.Path)
					w.WriteHeader(tt.modelStatus)
					if tt.modelStatus != http.StatusOK {
						_, _ = w.Write([]byte(`{"type":"error","error":{"type":"not_found_error","message":"model"}}`))
						return
					}
					_, _ = fmt.Fprintf(w, `{"id":"`+tt.model+`","type":"model","display_name":"Test","created_at":"2026-01-01T00:00:00Z",`+
						`"max_input_tokens":1000000,"max_tokens":%d,"capabilities":{}}`, tt.modelLimit)
					return
				}
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				mu.Lock()
				bodies = append(bodies, body)
				mu.Unlock()
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(textStream("ok", "end_turn", 1)))
			}))
			defer srv.Close()
			a := &Anthropic{model: tt.model, client: anthropic.NewClient(
				option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
			)}

			_, err := a.Generate(t.Context(), "system", "prompt")
			require.NoError(t, err)
			out, errc := a.Stream(t.Context(), "system", "prompt")
			for range out {
			}
			require.NoError(t, <-errc)

			mu.Lock()
			got, n := slices.Clone(bodies), lookups
			mu.Unlock()
			require.Len(t, got, 2)
			for i, call := range []string{"Generate", "Stream"} {
				var req struct {
					MaxTokens int  `json:"max_tokens"`
					Stream    bool `json:"stream"`
				}
				require.NoError(t, json.Unmarshal(got[i], &req))
				assert.Equal(t, tt.want, req.MaxTokens, call)
				assert.True(t, req.Stream, call)
			}
			if tt.modelStatus == http.StatusOK {
				assert.Equal(t, 1, n, "the limit is looked up once")
			}
		})
	}
}

// textStream is a streamed message whose text arrives in deltas, one per
// word, with output tokens counted only in the final delta.
func textStream(text, stop string, output int) string {
	var b strings.Builder
	b.WriteString("event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\n" +
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n")
	for _, word := range strings.SplitAfter(text, " ") {
		delta, _ := json.Marshal(word)
		b.WriteString("event: content_block_delta\n" +
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":` + string(delta) + `}}` + "\n\n")
	}
	fmt.Fprintf(&b, "event: content_block_stop\n"+
		`data: {"type":"content_block_stop","index":0}`+"\n\n"+
		"event: message_delta\n"+
		`data: {"type":"message_delta","delta":{"stop_reason":%q},"usage":{"output_tokens":%d}}`+"\n\n"+
		"event: message_stop\n"+
		`data: {"type":"message_stop"}`+"\n\n", stop, output)
	return b.String()
}

// Generate puts the answer together from the stream's deltas and takes the
// output count from its last event, not its first.
func TestGenerateAssemblesDeltas(t *testing.T) {
	a := &Anthropic{model: "claude-test", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(llmtest.SSEClient(textStream("three word answer", "end_turn", 42))), option.WithMaxRetries(0),
	)}
	resp, err := a.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "three word answer", resp.Content)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(42), resp.Usage.OutputTokens)
	assert.Equal(t, int64(10), resp.Usage.InputTokens)
	assert.False(t, resp.Truncated)
}

// A stream that ends without message_stop, as when the connection closes
// cleanly mid-answer, is an error, not a complete answer, and still reports
// the usage it gave; Generate's retries end the same way here.
func TestStreamEndingEarlyIsAnError(t *testing.T) {
	tests := []struct {
		name      string
		cutAt     string
		wantUsage int64
	}{
		{"mid-answer", "event: content_block_stop", 11},
		{"after the final usage", "event: message_stop", 15},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sse, _, found := strings.Cut(textStream("partial answer", "end_turn", 5), tt.cutAt)
			require.True(t, found)
			a := &Anthropic{model: "claude-test", retryWait: time.Millisecond, client: anthropic.NewClient(
				option.WithAPIKey("test"), option.WithBaseURL("http://llm.test"),
				option.WithHTTPClient(llmtest.SSEClient(sse)), option.WithMaxRetries(0),
			)}

			resp, err := a.Generate(t.Context(), "", "prompt")
			require.ErrorContains(t, err, "ended before the answer did")
			require.NotNil(t, resp.Usage)
			assert.Equal(t, tt.wantUsage, resp.Usage.TotalTokens)

			out, errc := a.Stream(t.Context(), "", "prompt")
			var usage *llm.Usage
			for r := range out {
				if r.Usage != nil {
					usage = r.Usage
				}
			}
			require.ErrorContains(t, <-errc, "ended before the answer did")
			require.NotNil(t, usage)
			assert.Equal(t, tt.wantUsage, usage.TotalTokens)
		})
	}
}

// sequenceClient answers the model lookup with a 404 and the calls with
// bodies in turn, as SSE streams; it records each call's request.
type sequenceClient struct {
	mu     sync.Mutex
	bodies []string
	// readErrs, by call, ends that call's body with an error instead of EOF.
	readErrs map[int]error
	// status is the calls' status; 0 is 200.
	status   int
	requests []*http.Request
}

// erringReader returns err once r is drained.
type erringReader struct {
	r   io.Reader
	err error
}

func (e erringReader) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	if err == io.EOF {
		return n, e.err
	}
	return n, err
}

func (c *sequenceClient) client() *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"not_found_error","message":"model"}}`)),
				Request:    r,
			}, nil
		}
		c.mu.Lock()
		i := len(c.requests)
		c.requests = append(c.requests, r)
		body := io.Reader(strings.NewReader(c.bodies[min(i, len(c.bodies)-1)]))
		if err := c.readErrs[i]; err != nil {
			body = erringReader{body, err}
		}
		status := c.status
		c.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(body),
			Request:    r,
		}, nil
	})}
}

func (c *sequenceClient) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

func sequenceAnthropic(c *sequenceClient) *Anthropic {
	return &Anthropic{model: "claude-test", retryWait: time.Millisecond, client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(c.client()), option.WithMaxRetries(0),
	)}
}

// The SDK retries an overloaded request only while it can still see an
// HTTP status; once the stream has started, an overload arrives as an
// error event. Generate, which has shown nothing yet, tries again, as the
// SDK did for the plain request it used to send. A stream that ends early
// is tried again too, whether the connection closed or broke.
func TestGenerateRetriesFailedStreams(t *testing.T) {
	overloaded := llmtest.StreamErrorEvent
	apiError := "event: error\n" + `data: {"type":"error","error":{"type":"api_error","message":"boom"}}` + "\n\n"
	full := textStream("the answer", "end_turn", 5)
	endedEarly := full[:strings.Index(full, "event: content_block_stop")]
	invalid := "event: error\n" + `data: {"type":"error","error":{"type":"invalid_request_error","message":"bad"}}` + "\n\n"

	tests := []struct {
		name      string
		bodies    []string
		readErrs  map[int]error
		status    int
		wantCalls int
		wantErr   error
	}{
		{name: "overloaded, then fine", bodies: []string{overloaded, full}, wantCalls: 2},
		{name: "connection broken, then fine", bodies: []string{endedEarly, full},
			readErrs: map[int]error{0: io.ErrUnexpectedEOF}, wantCalls: 2},
		{name: "connection reset, then fine", bodies: []string{endedEarly, full},
			readErrs: map[int]error{0: syscall.ECONNRESET}, wantCalls: 2},
		// An HTTP/2 stream reset reaches the body as an error no
		// connection error matches.
		{name: "stream reset, then fine", bodies: []string{endedEarly, full},
			readErrs: map[int]error{0: errors.New("stream error: stream ID 3; INTERNAL_ERROR; received from peer")}, wantCalls: 2},
		{name: "reset before any event, then fine", bodies: []string{"", full},
			readErrs: map[int]error{0: syscall.ECONNRESET}, wantCalls: 2},
		{name: "api error twice, then fine", bodies: []string{apiError, apiError, full}, wantCalls: 3},
		{name: "ended early, then fine", bodies: []string{endedEarly, full}, wantCalls: 2},
		// Any 2xx opens the stream, as the SDK takes it.
		{name: "201, connection reset, then fine", bodies: []string{endedEarly, full}, status: http.StatusCreated,
			readErrs: map[int]error{0: syscall.ECONNRESET}, wantCalls: 2},
		{name: "201, overloaded, then fine", bodies: []string{overloaded, full}, status: http.StatusCreated, wantCalls: 2},
		{name: "overloaded every time", bodies: []string{overloaded}, wantCalls: 3, wantErr: errors.New("")},
		{name: "not retried", bodies: []string{invalid, full}, wantCalls: 1, wantErr: errors.New("")},
		// A response that is wrong, not cut, would be wrong again.
		{name: "invalid gzip", bodies: []string{"", full},
			readErrs: map[int]error{0: gzip.ErrHeader}, wantCalls: 1, wantErr: gzip.ErrHeader},
		{name: "corrupt compressed data", bodies: []string{endedEarly, full},
			readErrs: map[int]error{0: flate.CorruptInputError(12)}, wantCalls: 1, wantErr: flate.CorruptInputError(12)},
		{name: "event line too long", bodies: []string{endedEarly, full},
			readErrs: map[int]error{0: bufio.ErrTooLong}, wantCalls: 1, wantErr: bufio.ErrTooLong},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &sequenceClient{bodies: tt.bodies, readErrs: tt.readErrs, status: tt.status}
			resp, err := sequenceAnthropic(c).Generate(t.Context(), "", "prompt")
			assert.Equal(t, tt.wantCalls, c.calls())
			if tt.wantErr != nil {
				require.Error(t, err)
				if tt.wantErr.Error() != "" {
					assert.ErrorIs(t, err, tt.wantErr)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "the answer", resp.Content)
		})
	}
}

// A later message_delta without a stop reason doesn't undo a cut at the
// output limit, as in Stream (see TestStreamTruncatedSurvivesLaterDelta).
func TestGenerateTruncatedSurvivesLaterDelta(t *testing.T) {
	full := textStream("cut answer", "max_tokens", 5)
	stop := strings.Index(full, "event: message_stop")
	body := full[:stop] + "event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":null},"usage":{"output_tokens":5}}` + "\n\n" + full[stop:]
	resp, err := sequenceAnthropic(&sequenceClient{bodies: []string{body}}).Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "cut answer", resp.Content)
	assert.True(t, resp.Truncated)
}

// A model older than Claude Sonnet 4.5 rejects a request whose prompt and
// max_tokens together pass its context window; with this beta it stops at
// the window instead, which Bark reports as a cut-off answer. Newer models
// do that without it.
func TestRequestsStopAtContextWindow(t *testing.T) {
	c := &sequenceClient{bodies: []string{textStream("ok", "end_turn", 1)}}
	a := sequenceAnthropic(c)
	_, err := a.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	out, errc := a.Stream(t.Context(), "", "prompt")
	for range out {
	}
	require.NoError(t, <-errc)

	require.Equal(t, 2, c.calls())
	for i, call := range []string{"Generate", "Stream"} {
		assert.Contains(t, c.requests[i].Header.Values("anthropic-beta"), "model-context-window-exceeded-2025-08-26", call)
	}
}

// A call doesn't wait on another call's model lookup: it gives up when
// its own context does.
func TestOutputCapLookupDoesNotBlockOtherCalls(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			started <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(textStream("ok", "end_turn", 1)))
	}))
	defer srv.Close()
	// Closing, not sending, frees the first lookup even if it has
	// already given up, and closes once whatever the test does.
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	a := &Anthropic{model: "claude-test", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		_, _ = a.Generate(context.Background(), "", "prompt")
	}()
	<-started

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := a.Generate(ctx, "", "prompt")
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("the second call waited on the first one's lookup past its own deadline")
	}
	releaseAll()
	select {
	case <-firstDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the first call didn't finish once its lookup was released")
	}
}

// A request that never got a response was the SDK's to retry, and it has:
// Generate doesn't try it again.
func TestGenerateLeavesUnopenedRequestsToTheSDK(t *testing.T) {
	var mu sync.Mutex
	posts := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPost {
			mu.Lock()
			posts++
			mu.Unlock()
		}
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	})}
	a := &Anthropic{model: "claude-test", retryWait: time.Millisecond, client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(client), option.WithMaxRetries(0),
	)}

	_, err := a.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, 1, posts)
}

// When the lookup fails after another call has cached the model's limit,
// the cached limit wins over the guess from the model's name.
func TestOutputCapRechecksTheCacheAfterAFailedLookup(t *testing.T) {
	var a *Anthropic
	var mu sync.Mutex
	var maxTokens []int64
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet {
			// Another call caches the limit while this lookup fails.
			a.capMu.Lock()
			a.outputLimit = 32_000
			a.capMu.Unlock()
			return &http.Response{
				StatusCode: http.StatusInternalServerError,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"api_error","message":"down"}}`)),
				Request:    r,
			}, nil
		}
		var body struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, err
		}
		mu.Lock()
		maxTokens = append(maxTokens, body.MaxTokens)
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(textStream("ok", "end_turn", 1))),
			Request:    r,
		}, nil
	})}
	// The name says 64k; the cached limit says 32k.
	a = &Anthropic{model: "claude-opus-4-5", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(client), option.WithMaxRetries(0),
	)}

	_, err := a.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []int64{32_000}, maxTokens)
}

// The no-text error names the limit the model actually hit, even when a
// later delta has no stop reason.
func TestGenerateNoTextNamesTheLimit(t *testing.T) {
	body := "event: message_start\n" +
		`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"model_context_window_exceeded"},"usage":{"output_tokens":5}}` + "\n\n" +
		"event: message_delta\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":null},"usage":{"output_tokens":5}}` + "\n\n" +
		"event: message_stop\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	_, err := sequenceAnthropic(&sequenceClient{bodies: []string{body}}).Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.ErrorContains(t, err, "stop reason: model_context_window_exceeded")
}

// thinkingServer streams two thinking blocks, then the answer, and records the
// bodies of the message requests it gets.
func thinkingServer(t *testing.T) (*Anthropic, func() []string) {
	t.Helper()

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()

		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"event: message_start\n" +
				`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":100,"output_tokens":1}}}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Looking at "}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"the diff."}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig"}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":0}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":1,"delta":{"type":"thinking_delta","thinking":"Then the tests."}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":1}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":2,"content_block":{"type":"text","text":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":2,"delta":{"type":"text_delta","text":"answer"}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":2}` + "\n\n" +
				"event: message_delta\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50}}` + "\n\n" +
				"event: message_stop\n" +
				`data: {"type":"message_stop"}` + "\n\n"))
	}))
	t.Cleanup(srv.Close)

	a := &Anthropic{model: "claude-test", effort: "low", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}
	return a, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

// The thinking comes back as Reasoning, apart from the answer, a paragraph
// a block, from a stream and from Generate alike.
func TestReasoningKeptApartFromAnswer(t *testing.T) {
	t.Parallel()

	a, _ := thinkingServer(t)
	ctx := llm.WithReasoning(t.Context())

	out, errc := a.Stream(ctx, "", "prompt")
	var content, reasoning string
	for r := range out {
		assert.False(t, r.Content != "" && r.Reasoning != "", "a chunk carries either the answer or the reasoning")
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "Looking at the diff.\n\nThen the tests.", reasoning)

	resp, err := a.Generate(ctx, "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Equal(t, "Looking at the diff.\n\nThen the tests.", resp.Reasoning)
}

// The summary is asked for only when the call wants the reasoning and has
// an effort, which turns on adaptive thinking; otherwise the request is
// as it was.
func TestReasoningAskedOnlyWhenWantedWithEffort(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name   string
		effort string
		want   bool
		asked  bool
	}{
		{name: "wanted with effort", effort: "low", want: true, asked: true},
		{name: "not wanted", effort: "low"},
		{name: "wanted without effort", want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			a, bodies := thinkingServer(t)
			a.effort = tt.effort
			ctx := t.Context()
			if tt.want {
				ctx = llm.WithReasoning(ctx)
			}

			out, errc := a.Stream(ctx, "", "prompt")
			for range out {
			}
			require.NoError(t, <-errc)
			_, err := a.Generate(ctx, "", "prompt")
			require.NoError(t, err)

			got := bodies()
			require.Len(t, got, 2)
			for _, body := range got {
				assert.Equal(t, tt.asked, strings.Contains(body, `"display":"summarized"`), body)
				assert.Equal(t, tt.effort != "", strings.Contains(body, `"thinking":{`), body)
			}
		})
	}
}

// Thinking a call didn't ask for is dropped: models up to Opus and Sonnet
// 4.6 send it anyway.
func TestReasoningDroppedWhenNotWanted(t *testing.T) {
	t.Parallel()

	a, _ := thinkingServer(t)

	out, errc := a.Stream(t.Context(), "", "prompt")
	var content string
	for r := range out {
		assert.Empty(t, r.Reasoning)
		content += r.Content
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)

	resp, err := a.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Empty(t, resp.Reasoning)
}

// A call that reaches its output limit while thinking fails without an
// answer, but keeps the thinking and usage, which say why.
func TestGenerateKeepsReasoningWithoutAnswer(t *testing.T) {
	t.Parallel()

	body := `{"id":"m","type":"message","role":"assistant","model":"claude-test",` +
		`"content":[{"type":"thinking","thinking":"Still weighing the loop.","signature":"s"}],"stop_reason":"max_tokens",` +
		`"usage":{"input_tokens":10,"output_tokens":5}}`
	a := &Anthropic{model: "claude-test", effort: "low", client: anthropic.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL("http://llm.test"),
		option.WithHTTPClient(messageClient(t, body)),
		option.WithMaxRetries(0),
	)}

	resp, err := a.Generate(llm.WithReasoning(t.Context()), "", "prompt")
	require.Error(t, err)
	assert.Equal(t, "Still weighing the loop.", resp.Reasoning)
	assert.True(t, resp.Truncated)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(5), resp.Usage.OutputTokens)

	resp, err = a.Generate(t.Context(), "", "prompt")
	require.Error(t, err)
	assert.Empty(t, resp.Reasoning)
}

// Thinking that arrives with its block's start, not in a delta, streams
// too, a paragraph after the block before; an empty block adds no break.
func TestStreamThinkingAtBlockStart(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(
			"event: message_start\n" +
				`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":100,"output_tokens":1}}}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"Looking at the diff.","signature":""}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":0}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":1,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":1}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":2,"content_block":{"type":"thinking","thinking":"","signature":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":2,"delta":{"type":"thinking_delta","thinking":"Then the tests."}}` + "\n\n" +
				"event: content_block_stop\n" +
				`data: {"type":"content_block_stop","index":2}` + "\n\n" +
				"event: content_block_start\n" +
				`data: {"type":"content_block_start","index":3,"content_block":{"type":"text","text":""}}` + "\n\n" +
				"event: content_block_delta\n" +
				`data: {"type":"content_block_delta","index":3,"delta":{"type":"text_delta","text":"answer"}}` + "\n\n" +
				"event: message_delta\n" +
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":50}}` + "\n\n" +
				"event: message_stop\n" +
				`data: {"type":"message_stop"}` + "\n\n"))
	}))
	t.Cleanup(srv.Close)

	a := &Anthropic{model: "claude-test", effort: "low", client: anthropic.NewClient(
		option.WithAPIKey("test"), option.WithBaseURL(srv.URL), option.WithMaxRetries(0),
	)}

	out, errc := a.Stream(llm.WithReasoning(t.Context()), "", "prompt")
	var content, reasoning string
	for r := range out {
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "Looking at the diff.\n\nThen the tests.", reasoning)
}
