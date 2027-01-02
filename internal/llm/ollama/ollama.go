// Package ollama talks to a local Ollama server through its native chat API.
//
// Ollama's OpenAI-compatible endpoint can't set the context size, and a
// prompt longer than the context the server loads the model with (4096
// tokens by default, more on some machines or with OLLAMA_CONTEXT_LENGTH)
// is cut without an error: a 35k-token check prompt was cut to 16k, lost
// its instructions, and the model wrote a review instead of verdicts. The native API takes the context size per request, so each request
// asks for one that fits its prompt.
package ollama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/tokens"
)

const defaultPort = "11434"

type Ollama struct {
	model  string
	host   string
	client *http.Client

	showMu     sync.Mutex // guards the lookup and maxContext
	maxContext int        // the model's context length; 0 if unknown
}

func New(model string) *Ollama {
	return &Ollama{
		model:  model,
		host:   serverURL(os.Getenv("OLLAMA_HOST")),
		client: http.DefaultClient,
	}
}

// serverURL turns the value of OLLAMA_HOST into the URL requests go to.
// Ollama's server reads the same variable, so it's often an address to
// listen on, without a scheme or a port, such as 0.0.0.0. A value that
// can't be parsed is returned as it is, and the request reports the error.
func serverURL(value string) string {
	value = strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"'`))
	if value == "" {
		return "http://localhost:" + defaultPort
	}

	if !strings.Contains(value, "://") {
		value = addScheme(value)
	}

	u, err := url.Parse(value)
	if err != nil {
		return strings.TrimRight(value, "/")
	}

	// A server can listen on 0.0.0.0 or ::, but connecting to them fails on
	// Windows.
	if ip := net.ParseIP(u.Hostname()); ip != nil && ip.IsUnspecified() {
		loopback := "127.0.0.1"
		if ip.To4() == nil {
			loopback = "[::1]"
		}

		if port := u.Port(); port != "" {
			loopback += ":" + port
		}
		u.Host = loopback
	}

	return strings.TrimRight(u.String(), "/")
}

// addScheme completes a value without a scheme by the rules of Ollama's
// envconfig.Host: http, and port 11434 if there is none or it's invalid.
func addScheme(value string) string {
	hostport, path, _ := strings.Cut(value, "/")
	if hostport == "ollama.com" {
		return "https://ollama.com:443/" + path
	}

	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		host, port = strings.Trim(hostport, "[]"), defaultPort
	}

	if host == "" {
		host = "127.0.0.1"
	}

	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		port = defaultPort
	}

	u := url.URL{
		Scheme: "http",
		Host:   net.JoinHostPort(host, port),
	}

	return u.String() + "/" + path
}

// Sizing the context: tokens are estimated from the prompt's length (see
// tokens.CharsPerToken), with room for the answer. The size is rounded up
// to a power of two so that consecutive requests usually ask for the same
// one; Ollama reloads the model when it changes.
//
// The reserve is what a request asks for, not what it needs: on a model
// whose context is smaller than prompt + reserve, the answer gets what the
// prompt leaves, as long as that is at least minAnswer.
const (
	outputReserve = 8192
	minAnswer     = 1024
)

// numCtx returns the context size for a request. A prompt that can't fit in
// the model's context with room for an answer is an error rather than
// being cut.
func (o *Ollama) numCtx(ctx context.Context, system, prompt string) (int, error) {
	promptTokens := tokens.Estimate(len(system) + len(prompt))
	n := outputReserve
	for n < promptTokens+outputReserve {
		n *= 2
	}
	if limit := o.contextLength(ctx); limit > 0 {
		if promptTokens+minAnswer > limit {
			return 0, fmt.Errorf("the prompt is about %d tokens, too long for %s's context of %d tokens with room for an answer: review a smaller change or limit the prompt (--max-prompt-tokens), or use a model with a longer context",
				promptTokens, o.model, limit)
		}
		n = min(n, limit)
	}
	return n, nil
}

// contextLength caches a known limit. If the lookup fails or the server
// doesn't report a positive limit, the next call tries again.
func (o *Ollama) contextLength(ctx context.Context) int {
	o.showMu.Lock()
	defer o.showMu.Unlock()
	if o.maxContext > 0 {
		return o.maxContext
	}

	body, _ := json.Marshal(map[string]string{"model": o.model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.host+"/api/show", bytes.NewReader(body))
	if err != nil {
		return 0
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return 0
	}
	defer func() { _ = resp.Body.Close() }()
	var show struct {
		ModelInfo map[string]any `json:"model_info"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&show) != nil {
		return 0
	}
	arch, _ := show.ModelInfo["general.architecture"].(string)
	if n, ok := show.ModelInfo[arch+".context_length"].(float64); ok && int(n) > 0 {
		o.maxContext = int(n)
	}
	return o.maxContext
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string         `json:"model"`
	Messages []message      `json:"messages"`
	Stream   bool           `json:"stream"`
	Options  map[string]any `json:"options"`
}

// chatChunk is one line of a chat response: a piece of the answer, the
// final line with the token counts, or an error.
type chatChunk struct {
	Message struct {
		Content string `json:"content"`
	} `json:"message"`
	Done            bool   `json:"done"`
	DoneReason      string `json:"done_reason"`
	PromptEvalCount int64  `json:"prompt_eval_count"`
	EvalCount       int64  `json:"eval_count"`
	Error           string `json:"error"`
}

// truncated says whether the answer stopped because it reached the output
// limit or filled the context.
func (c chatChunk) truncated() bool {
	return c.DoneReason == "length"
}

func (c chatChunk) usage() *llm.Usage {
	if c.PromptEvalCount+c.EvalCount == 0 {
		return nil
	}
	return &llm.Usage{InputTokens: c.PromptEvalCount, OutputTokens: c.EvalCount, TotalTokens: c.PromptEvalCount + c.EvalCount}
}

// chat sends a chat request and returns the response body.
func (o *Ollama) chat(ctx context.Context, system, prompt string, stream bool) (io.ReadCloser, error) {
	numCtx, err := o.numCtx(ctx, system, prompt)
	if err != nil {
		return nil, err
	}
	var msgs []message
	if system != "" {
		msgs = append(msgs, message{Role: "system", Content: system})
	}
	msgs = append(msgs, message{Role: "user", Content: prompt})
	body, err := json.Marshal(chatRequest{Model: o.model, Messages: msgs, Stream: stream, Options: map[string]any{"num_ctx": numCtx}})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.host+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("ollama request failed: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		defer func() { _ = resp.Body.Close() }()
		var e chatChunk
		data, _ := io.ReadAll(resp.Body)
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return nil, fmt.Errorf("ollama request failed: %s: %s", resp.Status, e.Error)
		}
		return nil, fmt.Errorf("ollama request failed: %s", resp.Status)
	}
	return resp.Body, nil
}

// errEndedEarly is a response without its final part, done.
var errEndedEarly = errors.New("ollama response ended early")

// errNoText is a response that finished without an answer.
var errNoText = errors.New("empty response from Ollama")

func (o *Ollama) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errChan := make(chan error, 1)

	go func() {
		defer close(out)
		defer close(errChan)

		if ctx.Err() != nil {
			errChan <- ctx.Err()
			return
		}

		body, err := o.chat(ctx, system, prompt, true)
		if err != nil {
			errChan <- err
			return
		}
		// Runs before close(errChan). The send must not block: errChan may
		// already hold an earlier error that nobody reads, so the first wins.
		defer func() {
			if err := body.Close(); err != nil {
				select {
				case errChan <- fmt.Errorf("close stream: %w", err):
				default:
				}
			}
		}()

		send := func(r llm.Response) bool {
			select {
			case out <- r:
				return true
			case <-ctx.Done():
				errChan <- ctx.Err()
				return false
			}
		}

		answered := false
		dec := json.NewDecoder(body)
		for {
			var chunk chatChunk
			if err := dec.Decode(&chunk); err != nil {
				switch {
				case ctx.Err() != nil:
					errChan <- ctx.Err()
				case errors.Is(err, io.EOF):
					errChan <- errEndedEarly
				default:
					errChan <- fmt.Errorf("ollama stream: %w", err)
				}
				return
			}
			if chunk.Error != "" {
				errChan <- fmt.Errorf("ollama stream: %s", chunk.Error)
				return
			}
			if c := chunk.Message.Content; c != "" && !send(llm.Response{Content: c, Time: time.Now()}) {
				return
			}
			answered = answered || strings.TrimSpace(chunk.Message.Content) != ""
			if chunk.Done {
				if u := chunk.usage(); u != nil || chunk.truncated() {
					if !send(llm.Response{Usage: u, Truncated: chunk.truncated(), Time: time.Now()}) {
						return
					}
				}
				if !answered {
					errChan <- errNoText
				}
				return
			}
		}
	}()

	return out, errChan
}

func (o *Ollama) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	if ctx.Err() != nil {
		return llm.Response{}, ctx.Err()
	}

	body, err := o.chat(ctx, system, prompt, false)
	if err != nil {
		return llm.Response{}, err
	}
	defer func() { _ = body.Close() }()

	var resp chatChunk
	if err := json.NewDecoder(body).Decode(&resp); err != nil {
		return llm.Response{}, fmt.Errorf("ollama response: %w", err)
	}
	if resp.Error != "" {
		return llm.Response{}, fmt.Errorf("ollama request failed: %s", resp.Error)
	}

	switch {
	case !resp.Done:
		err = errEndedEarly
	case strings.TrimSpace(resp.Message.Content) == "":
		err = errNoText
	}

	// The usage is returned with an error too.
	return llm.Response{
		Content:   resp.Message.Content,
		Time:      time.Now(),
		Usage:     resp.usage(),
		Truncated: resp.truncated(),
	}, err
}
