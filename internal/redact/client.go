package redact

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/llm"
)

// Client is an llm.LLM that masks secrets in the system prompt and the
// prompt before passing a call on, and warns about the secrets it masked.
type Client struct {
	next llm.LLM
	warn io.Writer

	mu   sync.Mutex
	seen map[string]bool
}

// Wrap returns client with every call's prompts masked (see Mask). Each
// secret is warned about on warn once, the first time a call holds it: a
// review and its check send the same diff.
func Wrap(client llm.LLM, warn io.Writer) *Client {
	return &Client{next: client, warn: warn, seen: map[string]bool{}}
}

// Generate masks the prompts and makes the call.
func (c *Client) Generate(ctx context.Context, system, prompt string) (llm.Response, error) {
	system, prompt = c.Mask(system, prompt)
	return c.next.Generate(ctx, system, prompt)
}

// Stream masks the prompts and starts the call.
func (c *Client) Stream(ctx context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	system, prompt = c.Mask(system, prompt)
	return c.next.Stream(ctx, system, prompt)
}

// SharesPrompts reports whether the client it wraps sends a shared prompt
// on its own (see llm.Sharer).
func (c *Client) SharesPrompts() bool { return llm.SharesPrompts(c.next) }

// GenerateShared masks the prompts and makes the call (see SharedPrompts).
func (c *Client) GenerateShared(ctx context.Context, system, shared, prompt string) (llm.Response, error) {
	system, shared, prompt, matches := SharedPrompts(system, shared, prompt)
	c.report(matches)
	return llm.GenerateShared(ctx, c.next, system, shared, prompt)
}

// Mask returns a call's prompts as the client sends them (see Prompts),
// warning about the secrets it hasn't warned about before. A dry run uses
// it to show what would be sent; it doesn't need a client to pass calls on
// to (Wrap(nil, warn)).
func (c *Client) Mask(system, prompt string) (string, string) {
	system, prompt, matches := Prompts(system, prompt)
	c.report(matches)
	return system, prompt
}

// Note ends a prompt that had secrets masked. Without it, models take the
// placeholders for text in the code (a string that will break at runtime)
// and copy them into the code they suggest.
const Note = "Note: placeholders such as `[REDACTED:aws-access-key-id]` above stand for values Bark masked because they look like secrets. " +
	"The original text holds the original value, not the placeholder: don't treat a placeholder as a bug in the code, " +
	"don't judge whether the value is real, and never copy a placeholder into code you write."

// Prompts masks the secrets in a call's system prompt and prompt, as
// Client sends them, and returns what it found. When it masked any in the
// prompt, the prompt ends with Note; when only the system prompt had
// secrets, the system prompt does. Each changes only where it had a secret,
// so a call that shares the prompt sends the same bytes (see
// SharedPrompts), and an unchanged system prompt can still be cached.
func Prompts(system, prompt string) (string, string, []Match) {
	system, inSystem := Mask(system)
	prompt, inPrompt := Mask(prompt)
	switch {
	case len(inPrompt) > 0:
		prompt = withNote(prompt)
	case len(inSystem) > 0:
		system = withNote(system)
	}
	return system, prompt, append(inSystem, inPrompt...)
}

func withNote(s string) string {
	return strings.TrimRight(s, "\n") + "\n\n" + Note
}

// SharedPrompts masks a call's prompts as Client sends them with a shared
// prompt (see llm.Sharer). shared is masked as Prompts masks the prompt of
// the call that sent it whole, Note included, so both send the same bytes
// and the provider's cache matches. system and prompt are masked as
// Prompts masks them.
func SharedPrompts(system, shared, prompt string) (string, string, string, []Match) {
	_, shared, inShared := Prompts("", shared)
	system, prompt, matches := Prompts(system, prompt)
	return system, shared, prompt, append(inShared, matches...)
}

// report warns about the secrets in matches not warned about before.
func (c *Client) report(matches []Match) {
	if len(matches) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var fresh []Match
	for _, m := range matches {
		if c.seen[m.ID] {
			continue
		}
		c.seen[m.ID] = true
		fresh = append(fresh, m)
	}
	if len(fresh) == 0 || c.warn == nil {
		return
	}
	_, _ = fmt.Fprintf(c.warn, "bark: warning: masked %d secret(s) before sending them to the model provider: %s\n",
		len(fresh), describe(fresh))
}

type maskWriter struct {
	w io.Writer
}

// Writer returns a writer that masks the secrets in what is written to w.
// Each write is masked on its own, so write whole messages.
func Writer(w io.Writer) io.Writer {
	return maskWriter{w}
}

func (m maskWriter) Write(p []byte) (int, error) {
	masked, matches := Mask(string(p))
	if len(matches) == 0 {
		return m.w.Write(p)
	}

	if _, err := io.WriteString(m.w, masked); err != nil {
		return 0, err
	}

	return len(p), nil
}

// MaskParts masks each of parts in place and on its own, and says on warn
// what it masked, each secret once. It adds no Note: the parts go into a
// prompt that Bark prints for an agent, which explains the placeholders
// itself (see prompt.FormatAgentReview).
func MaskParts(warn io.Writer, parts ...*string) {
	var found []Match
	seen := map[string]bool{}
	for _, part := range parts {
		masked, matches := Mask(*part)
		*part = masked
		for _, m := range matches {
			if !seen[m.ID] {
				seen[m.ID] = true
				found = append(found, m)
			}
		}
	}

	if len(found) > 0 {
		_, _ = fmt.Fprintf(warn, "bark: warning: masked %d secret(s) in the prompt: %s\n", len(found), describe(found))
	}
}

// describe lists the kinds of secrets in matches with their files, each
// pair once, sorted.
func describe(matches []Match) string {
	var items []string
	for _, m := range matches {
		item := m.Kind
		if m.File != "" {
			item += " (" + m.File + ")"
		}
		items = append(items, item)
	}
	slices.Sort(items)
	return strings.Join(slices.Compact(items), ", ")
}
