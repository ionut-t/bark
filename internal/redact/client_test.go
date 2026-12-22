package redact

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recorder is an llm.LLM that keeps what it was sent.
type recorder struct {
	mu               sync.Mutex
	systems, prompts []string
}

func (r *recorder) record(system, prompt string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.systems = append(r.systems, system)
	r.prompts = append(r.prompts, prompt)
}

func (r *recorder) Generate(_ context.Context, system, prompt string) (llm.Response, error) {
	r.record(system, prompt)
	return llm.Response{Content: "ok"}, nil
}

func (r *recorder) Stream(_ context.Context, system, prompt string) (<-chan llm.Response, <-chan error) {
	r.record(system, prompt)
	out, errs := make(chan llm.Response, 1), make(chan error)
	out <- llm.Response{Content: "ok"}
	close(out)
	close(errs)
	return out, errs
}

func TestClientMasksWhatItSends(t *testing.T) {
	rec := &recorder{}
	var warn bytes.Buffer
	c := Wrap(rec, &warn)

	diff := "+++ b/config/prod.env\n@@ -0,0 +1,2 @@\n+AWS_ACCESS_KEY_ID=" + awsKeyID + "\n+GITHUB_TOKEN=" + ghToken + "\n"
	if _, err := c.Generate(context.Background(), "rules: "+anthropicKey, diff); err != nil {
		t.Fatal(err)
	}
	out, _ := c.Stream(context.Background(), "system", "again: "+awsKeyID)
	for range out {
	}

	for _, s := range append(rec.systems, rec.prompts...) {
		for _, secret := range []string{awsKeyID, ghToken, anthropicKey} {
			if strings.Contains(s, secret) {
				t.Errorf("sent %q, which holds a secret", s)
			}
		}
	}
	if !strings.Contains(rec.prompts[0], "AWS_ACCESS_KEY_ID=[REDACTED:aws-access-key-id]") {
		t.Errorf("prompt = %q, want the key masked", rec.prompts[0])
	}

	got := warn.String()
	want := "bark: warning: masked 3 secret(s) before sending them to the model provider: " +
		"anthropic-api-key, aws-access-key-id (config/prod.env), github-token (config/prod.env)\n"
	if got != want {
		t.Errorf("warning =\n%q\nwant\n%q", got, want)
	}
}

func TestClientWarnsOnlyAboutNewSecrets(t *testing.T) {
	rec := &recorder{}
	var warn bytes.Buffer
	c := Wrap(rec, &warn)
	ctx := context.Background()

	_, _ = c.Generate(ctx, "", "a "+awsKeyID)
	_, _ = c.Generate(ctx, "", "b "+awsKeyID) // the check sees the same key
	if n := strings.Count(warn.String(), "\n"); n != 1 {
		t.Errorf("warned %d times about one key:\n%s", n, warn.String())
	}
	_, _ = c.Generate(ctx, "", "c "+awsKeyID+" "+googleKey)
	if !strings.HasSuffix(warn.String(), "masked 1 secret(s) before sending them to the model provider: google-api-key\n") {
		t.Errorf("warning = %q, want only the new key", warn.String())
	}
}

func TestClientWithoutSecretsIsQuiet(t *testing.T) {
	rec := &recorder{}
	var warn bytes.Buffer
	c := Wrap(rec, &warn)
	_, _ = c.Generate(context.Background(), "system", "+func main() {}\n")
	if warn.Len() != 0 {
		t.Errorf("warning = %q, want none", warn.String())
	}
	if rec.prompts[0] != "+func main() {}\n" {
		t.Errorf("prompt = %q, want it unchanged", rec.prompts[0])
	}
}

// A prompt with masked secrets ends with a note saying what the
// placeholders are, so the model doesn't take them for text in the code.
func TestClientExplainsPlaceholders(t *testing.T) {
	rec := &recorder{}
	c := Wrap(rec, nil)
	ctx := context.Background()

	_, _ = c.Generate(ctx, "system", "+key := \""+awsKeyID+"\"\n")
	assert.Equal(t, "system", rec.systems[0], "the system prompt stays the same, so it can be cached")
	assert.True(t, strings.HasPrefix(rec.prompts[0], "+key := \"[REDACTED:aws-access-key-id]\"\n"))
	assert.True(t, strings.HasSuffix(rec.prompts[0], "\n\n"+Note), "prompt = %q", rec.prompts[0])

	// A secret in the system prompt (house rules, say) gets the note
	// there: the prompt stays as it is, so a call that shares it sends the
	// same bytes (see SharedPrompts).
	_, _ = c.Generate(ctx, "rules "+awsKeyID, "+x := 1\n")
	assert.Equal(t, "+x := 1\n", rec.prompts[1])
	assert.Equal(t, "rules [REDACTED:aws-access-key-id]\n\n"+Note, rec.systems[1])

	// Without a secret, the prompt is sent as it is.
	_, _ = c.Generate(ctx, "system", "+x := 1\n")
	assert.Equal(t, "+x := 1\n", rec.prompts[2])
}

// Sent and logged prompts are the same (see debuglog).
func TestPrompts(t *testing.T) {
	system, prompt, matches := Prompts("rules", "+key := \""+awsKeyID+"\"")
	assert.Equal(t, "rules", system)
	assert.Equal(t, "+key := \"[REDACTED:aws-access-key-id]\"\n\n"+Note, prompt)
	assert.Len(t, matches, 1)
}

// sharer is a recorder that also takes a shared prompt (see llm.Sharer).
type sharer struct {
	recorder
	shares bool
	shared []string
}

func (s *sharer) SharesPrompts() bool { return s.shares }

func (s *sharer) GenerateShared(_ context.Context, system, shared, prompt string) (llm.Response, error) {
	s.record(system, prompt)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shared = append(s.shared, shared)
	return llm.Response{Content: "ok"}, nil
}

// The check's shared prompt is the review's prompt: masked the same way, it
// is sent byte for byte as the review sent it, so the provider's cache
// matches.
func TestClientMasksSharedPromptAsTheCallThatSentItWhole(t *testing.T) {
	rec := &sharer{shares: true}
	c := Wrap(rec, nil)
	review := "+AWS_ACCESS_KEY_ID=" + awsKeyID + "\n"

	_, err := c.Generate(context.Background(), "review system", review)
	assert.NoError(t, err)
	_, err = c.GenerateShared(context.Background(), "check system", review, "findings: "+ghToken)
	assert.NoError(t, err)

	assert.Equal(t, rec.prompts[0], rec.shared[0], "the shared prompt as the review sent it")
	assert.NotContains(t, rec.prompts[1], ghToken)
	assert.True(t, strings.HasSuffix(rec.prompts[1], Note), "the check's own prompt had a secret masked")
	assert.Equal(t, "check system", rec.systems[1])
}

func TestClientSharesPromptsAsItsClientDoes(t *testing.T) {
	assert.True(t, llm.SharesPrompts(Wrap(&sharer{shares: true}, nil)))
	assert.False(t, llm.SharesPrompts(Wrap(&sharer{}, nil)))
	assert.False(t, llm.SharesPrompts(Wrap(&recorder{}, nil)))
}

// A secret only in the review's system prompt (its house rules, say)
// doesn't change the review's prompt, so the check still shares it.
func TestClientSharedPromptMatchesWithSecretInSystem(t *testing.T) {
	rec := &sharer{shares: true}
	c := Wrap(rec, nil)

	_, err := c.Generate(context.Background(), "rules "+awsKeyID, "+x := 1\n")
	assert.NoError(t, err)
	_, err = c.GenerateShared(context.Background(), "check system", "+x := 1\n", "findings")
	assert.NoError(t, err)

	assert.Equal(t, rec.prompts[0], rec.shared[0])
}

func TestNoteDoesNotClaimRealSecret(t *testing.T) {
	lower := strings.ToLower(Note)

	assert.NotContains(t, lower, "real secret")
	assert.NotContains(t, lower, "hard-coded secret")
	assert.NotContains(t, lower, "hardcoded secret")

	assert.Contains(t, Note, "`[REDACTED:aws-access-key-id]`")
	assert.Contains(t, Note, "masked because they look like secrets")
	assert.Contains(t, Note, "don't treat a placeholder as a bug")
	assert.Contains(t, Note, "don't judge whether the value is real")
	assert.Contains(t, Note, "never copy a placeholder into code you write")
}

// A secret in two parts is masked in both and counted once, and an unclosed
// private key in one part leaves the next alone.
func TestMaskParts(t *testing.T) {
	t.Parallel()

	token := "ghp_" + strings.Repeat("a1B2", 9)
	first, second, third := "use "+token, pemBegin, "and "+token+" longidentifier"
	var warn bytes.Buffer
	MaskParts(&warn, &first, &second, &third)

	assert.Equal(t, "use [REDACTED:github-token]", first)
	assert.Equal(t, "[REDACTED:private-key]", second)
	assert.Equal(t, "and [REDACTED:github-token] longidentifier", third)
	assert.Equal(t, "bark: warning: masked 2 secret(s) in the prompt: github-token, private-key\n", warn.String())

	warn.Reset()
	clean := "nothing here"
	MaskParts(&warn, &clean)
	assert.Equal(t, "nothing here", clean)
	assert.Empty(t, warn.String())
}

func TestWriter(t *testing.T) {
	t.Parallel()

	token := "ghp_" + strings.Repeat("a1B2", 9)
	var out strings.Builder
	n, err := fmt.Fprintf(Writer(&out), "cut %s/a.go\n", token)
	require.NoError(t, err)
	assert.Equal(t, len("cut /a.go\n")+len(token), n)
	assert.Equal(t, "cut [REDACTED:github-token]/a.go\n", out.String())

	n, err = Writer(shortWriter{}).Write([]byte("no secret"))
	require.ErrorIs(t, err, io.ErrShortWrite)
	assert.Equal(t, 3, n, "the count of what was written")
}

// shortWriter fails after three bytes.
type shortWriter struct{}

func (shortWriter) Write([]byte) (int, error) { return 3, io.ErrShortWrite }
