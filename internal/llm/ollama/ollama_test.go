package ollama

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm/llmtest"
	"github.com/stretchr/testify/assert"
)

type failingCloseBody struct{ io.Reader }

func (failingCloseBody) Close() error { return llmtest.ErrClose }

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStream_StreamErrorAndCloseErrorDoNotHang(t *testing.T) {
	o := New("llama-test")
	o.host = "http://llm.test"
	o.client = &http.Client{Transport: roundTripper(func(r *http.Request) (*http.Response, error) {
		body := `{"error":"boom"}` + "\n"
		if r.URL.Path == "/api/show" {
			body = `{"model_info":{}}`
		}
		return &http.Response{StatusCode: http.StatusOK, Body: failingCloseBody{strings.NewReader(body)}, Request: r}, nil
	})}

	out, errc := o.Stream(t.Context(), "", "prompt")
	llmtest.AssertStreamCloses(t, out, errc)
}

// Without a scheme, OLLAMA_HOST means what it means to Ollama itself.
func TestNew_Host(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{"unset", "", "http://localhost:11434"},
		{"only spaces", "  ", "http://localhost:11434"},
		{"address and port", "127.0.0.1:11434", "http://127.0.0.1:11434"},
		{"hostname and port", "localhost:1234", "http://localhost:1234"},
		{"only address", "1.2.3.4", "http://1.2.3.4:11434"},
		{"only port", ":1234", "http://127.0.0.1:1234"},
		{"invalid port", "1.2.3.4:66000", "http://1.2.3.4:11434"},
		{"no port after the colon", "1.2.3.4:", "http://1.2.3.4:11434"},
		{"trailing slash", "localhost:1234/", "http://localhost:1234"},
		{"path", "example.com:1234/ollama", "http://example.com:1234/ollama"},
		{"spaces and quotes", ` "1.2.3.4" `, "http://1.2.3.4:11434"},
		{"ollama.com", "ollama.com", "https://ollama.com:443"},
		{"ollama.com with a path", "ollama.com/api/", "https://ollama.com:443/api"},
		{"escaped path", "example.com/ollama%20proxy", "http://example.com:11434/ollama%20proxy"},

		{"IPv6", "[::1]", "http://[::1]:11434"},
		{"IPv6 without brackets", "::1", "http://[::1]:11434"},
		{"IPv6 and port", "[::1]:1234", "http://[::1]:1234"},
		{"IPv6 with a zone", "[fe80::1%en0]:1234", "http://[fe80::1%25en0]:1234"},

		{"any address", "0.0.0.0", "http://127.0.0.1:11434"},
		{"any address and port", "0.0.0.0:1234", "http://127.0.0.1:1234"},
		{"any IPv6 address", "[::]:1234", "http://[::1]:1234"},
		{"any address with a scheme", "http://0.0.0.0:1234", "http://127.0.0.1:1234"},
		{"any address with a scheme, no port", "http://0.0.0.0", "http://127.0.0.1"},
		{"any IPv6 address with a scheme, no port", "http://[::]", "http://[::1]"},

		{"http keeps its default port", "http://example.com", "http://example.com"},
		{"https keeps its default port", "https://example.com/ollama/", "https://example.com/ollama"},
		{"credentials", "https://user:pass@example.com", "https://user:pass@example.com"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OLLAMA_HOST", tt.value)
			assert.Equal(t, tt.want, New("llama-test").host)
		})
	}
}
