package genai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"
)

// thoughtServer answers with a thought summary part before the answer,
// streamed or whole, and records the request bodies it gets.
func thoughtServer(t *testing.T, effort string) (*GenAI, func() []string) {
	t.Helper()

	const thought = `{"text":"Reading the diff.","thought":true}`
	chunk := func(parts, finish string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]}` + finish + `}],` +
			`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":25}}`
	}

	const stop = `,"finishReason":"STOP"`

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()

		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + chunk(thought, "") + "\n\n" + "data: " + chunk(`{"text":"answer"}`, stop) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chunk(thought+`,{"text":"answer"}`, stop)))
	}))
	t.Cleanup(srv.Close)

	g, err := New(t.Context(), "gemini-3.6-flash", effort, genai.ClientConfig{
		APIKey:      "test",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: srv.URL},
	})
	require.NoError(t, err)

	return g, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

// Thought parts come back as Reasoning, apart from the answer, from a
// stream and from Generate alike.
func TestReasoningKeptApartFromAnswer(t *testing.T) {
	t.Parallel()

	g, _ := thoughtServer(t, "low")
	ctx := llm.WithReasoning(t.Context())

	out, errc := g.Stream(ctx, "", "prompt")
	var content, reasoning string
	for r := range out {
		content += r.Content
		reasoning += r.Reasoning
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)
	assert.Equal(t, "Reading the diff.", reasoning)

	resp, err := g.Generate(ctx, "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Equal(t, "Reading the diff.", resp.Reasoning)
}

// Thought summaries are asked for only when the call wants the reasoning
// and has an effort; otherwise the request is as it was.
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

			g, bodies := thoughtServer(t, tt.effort)
			ctx := t.Context()
			if tt.want {
				ctx = llm.WithReasoning(ctx)
			}

			out, errc := g.Stream(ctx, "", "prompt")
			for range out {
			}
			require.NoError(t, <-errc)
			_, err := g.Generate(ctx, "", "prompt")
			require.NoError(t, err)

			got := bodies()
			require.Len(t, got, 2)
			for _, body := range got {
				assert.Equal(t, tt.asked, strings.Contains(body, `"includeThoughts":true`), body)
			}
		})
	}
}

// Thoughts a call didn't ask for are dropped, and never join the answer.
func TestReasoningDroppedWhenNotWanted(t *testing.T) {
	t.Parallel()

	g, _ := thoughtServer(t, "low")

	out, errc := g.Stream(t.Context(), "", "prompt")
	var content string
	for r := range out {
		assert.Empty(t, r.Reasoning)
		content += r.Content
	}
	require.NoError(t, <-errc)
	assert.Equal(t, "answer", content)

	resp, err := g.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.Empty(t, resp.Reasoning)
}

// bodyClient returns a client whose server answers every request with
// chunks: one event each for a stream, the first alone for Generate.
func bodyClient(t *testing.T, chunks ...string) *GenAI {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(chunks[0]))
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			_, _ = w.Write([]byte("data: " + c + "\n\n"))
		}
	}))
	t.Cleanup(srv.Close)

	g, err := New(t.Context(), "gemini-test", "low", genai.ClientConfig{
		APIKey:      "test",
		Backend:     genai.BackendGeminiAPI,
		HTTPOptions: genai.HTTPOptions{BaseURL: srv.URL},
	})
	require.NoError(t, err)

	return g
}

// collect reads a stream to its end and joins its responses into one.
func collect(out <-chan llm.Response, errc <-chan error) (llm.Response, error) {
	var all llm.Response
	for r := range out {
		all.Content += r.Content
		all.Reasoning += r.Reasoning
		all.Truncated = all.Truncated || r.Truncated
		if r.Usage != nil {
			all.Usage = r.Usage
		}
	}

	return all, <-errc
}

const testUsage = `"usageMetadata":{"promptTokenCount":10,"thoughtsTokenCount":5,"totalTokenCount":15}`

// A response without an answer is an error that says why, from a stream and
// from Generate alike. The usage, the reasoning and the cut are kept.
func TestNoAnswerIsAnError(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		body      string
		wantErr   string
		reasoning string
		truncated bool
	}{
		{
			name:    "blocked prompt",
			body:    `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},` + testUsage + `}`,
			wantErr: "gemini blocked the prompt: PROHIBITED_CONTENT",
		},
		{
			name:    "blocked answer",
			body:    `{"candidates":[{"finishReason":"SAFETY"}],` + testUsage + `}`,
			wantErr: "no text in gemini response (finish reason: SAFETY)",
		},
		{
			name:      "output limit reached thinking",
			body:      `{"candidates":[{"content":{"parts":[{"text":"hmm","thought":true}]},"finishReason":"MAX_TOKENS"}],` + testUsage + `}`,
			wantErr:   "no text in gemini response (finish reason: MAX_TOKENS)",
			reasoning: "hmm",
			truncated: true,
		},
		{
			name:    "only empty text",
			body:    `{"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"STOP"}],` + testUsage + `}`,
			wantErr: "no text in gemini response (finish reason: STOP)",
		},
		{
			name:    "only blank text",
			body:    `{"candidates":[{"content":{"parts":[{"text":" \n"}]},"finishReason":"STOP"}],` + testUsage + `}`,
			wantErr: "no text in gemini response (finish reason: STOP)",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			g := bodyClient(t, tt.body)
			ctx := llm.WithReasoning(t.Context())
			generated, genErr := g.Generate(ctx, "", "prompt")
			streamed, streamErr := collect(g.Stream(ctx, "", "prompt"))

			require.EqualError(t, genErr, tt.wantErr)
			require.EqualError(t, streamErr, tt.wantErr)
			for _, resp := range []llm.Response{generated, streamed} {
				assert.Empty(t, strings.TrimSpace(resp.Content))
				assert.Equal(t, tt.reasoning, resp.Reasoning)
				assert.Equal(t, tt.truncated, resp.Truncated)
				require.NotNil(t, resp.Usage)
				assert.Equal(t, int64(15), resp.Usage.TotalTokens)
			}
		})
	}
}

// A stream that closes before a finish reason ended early, whether or not
// it sent text.
func TestStreamWithoutFinishReasonIsAnError(t *testing.T) {
	t.Parallel()

	for name, body := range map[string]string{
		"some text":          `{"candidates":[{"content":{"parts":[{"text":"part"}]}}],` + testUsage + `}`,
		"no text":            `{` + testUsage + `}`,
		"unspecified reason": `{"candidates":[{"content":{"parts":[{"text":"part"}]},"finishReason":"FINISH_REASON_UNSPECIFIED"}],` + testUsage + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			resp, err := collect(bodyClient(t, body).Stream(t.Context(), "", "prompt"))
			require.EqualError(t, err, "gemini stream ended before the response completed")
			assert.NotNil(t, resp.Usage)
		})
	}
}

// Text without a finish reason may not be the whole answer, so Generate
// rejects it as a stream does.
func TestGenerateWithoutFinishReasonIsAnError(t *testing.T) {
	t.Parallel()

	for name, finish := range map[string]string{
		"omitted":     "",
		"unspecified": `,"finishReason":"FINISH_REASON_UNSPECIFIED"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			g := bodyClient(t, `{"candidates":[{"content":{"parts":[{"text":"part"}]}`+finish+`}],`+testUsage+`}`)
			resp, err := g.Generate(t.Context(), "", "prompt")
			require.EqualError(t, err, "gemini stopped before the end of its answer (finish reason: none)")
			assert.NotNil(t, resp.Usage)
		})
	}
}

// The finish reason can come in a chunk of its own, after the text and
// before the usage.
func TestStreamFinishReasonApartFromText(t *testing.T) {
	t.Parallel()

	g := bodyClient(t,
		`{"candidates":[{"content":{"parts":[{"text":"answer"}]}}]}`,
		`{"candidates":[{"finishReason":"STOP"}]}`,
		`{`+testUsage+`}`,
	)

	resp, err := collect(g.Stream(t.Context(), "", "prompt"))
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)
	assert.NotNil(t, resp.Usage)
}

// A null part is skipped, and a stream sends nothing for a part that has
// nothing to show.
func TestPartsWithNothingToShowAreSkipped(t *testing.T) {
	t.Parallel()

	g := bodyClient(t, `{"candidates":[{"content":{"parts":[null,{"text":"hmm","thought":true},{"text":""},{"text":"answer"}]},"finishReason":"STOP"}]}`)

	resp, err := g.Generate(t.Context(), "", "prompt")
	require.NoError(t, err)
	assert.Equal(t, "answer", resp.Content)

	out, errc := g.Stream(t.Context(), "", "prompt")
	var chunks []string
	for r := range out {
		chunks = append(chunks, r.Content)
	}
	require.NoError(t, <-errc)
	assert.Equal(t, []string{"answer"}, chunks)
}

// An answer that ends with a reason other than STOP or MAX_TOKENS is an
// error, though some of its text arrived.
func TestStoppedAnswerIsAnError(t *testing.T) {
	t.Parallel()

	const wantErr = "gemini stopped before the end of its answer (finish reason: SAFETY)"

	g := bodyClient(t, `{"candidates":[{"content":{"parts":[{"text":"part"}]},"finishReason":"SAFETY"}],`+testUsage+`}`)
	resp, err := g.Generate(t.Context(), "", "prompt")
	require.EqualError(t, err, wantErr)
	assert.NotNil(t, resp.Usage)

	g = bodyClient(t,
		`{"candidates":[{"content":{"parts":[{"text":"part"}]}}]}`,
		`{"candidates":[{"finishReason":"SAFETY"}],`+testUsage+`}`,
	)
	resp, err = collect(g.Stream(t.Context(), "", "prompt"))
	require.EqualError(t, err, wantErr)
	assert.Equal(t, "part", resp.Content)
	assert.NotNil(t, resp.Usage)
}

// A stream that fails partway still reports the usage it was given.
func TestStreamErrorKeepsUsage(t *testing.T) {
	t.Parallel()

	g := bodyClient(t,
		`{"candidates":[{"content":{"parts":[{"text":"part"}]}}],`+testUsage+`}`,
		`{"error":{"code":503,"message":"overloaded","status":"UNAVAILABLE"}}`,
	)

	resp, err := collect(g.Stream(t.Context(), "", "prompt"))
	require.ErrorContains(t, err, "genai request failed: ")
	require.ErrorContains(t, err, "overloaded")
	var apiErr genai.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, "part", resp.Content)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, int64(15), resp.Usage.TotalTokens)
}

// The SDK passes a null candidate on as nil from Vertex AI, though not from
// the Gemini API, so this reads the response itself.
func TestNullCandidate(t *testing.T) {
	t.Parallel()

	resp := &genai.GenerateContentResponse{Candidates: []*genai.Candidate{nil}}

	var end ending
	end.read(resp)
	assert.Empty(t, end.finish)
	assert.Empty(t, parts(resp))
	assert.False(t, atLimit(resp))
}
