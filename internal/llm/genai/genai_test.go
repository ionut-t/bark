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
	chunk := func(parts string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]}}],` +
			`"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"totalTokenCount":25}}`
	}

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()

		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + chunk(thought) + "\n\n" + "data: " + chunk(`{"text":"answer"}`) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(chunk(thought + `,{"text":"answer"}`)))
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
