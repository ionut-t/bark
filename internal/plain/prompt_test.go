package plain

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/paths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// promptRepo makes a repository with one commit in the current directory
// and returns a function that runs git in it.
func promptRepo(t *testing.T) func(args ...string) string {
	t.Helper()
	isolateProvider(t)
	gittest.IsolateConfig(t)

	gitRun := func(args ...string) string {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}

	gitRun("init", "-b", "main")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	writeFile(t, "a.txt", "one\n")
	writeFile(t, ".barkignore", "CHANGELOG.md\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "init")
	return gitRun
}

func runPrompt(t *testing.T, opts PromptOptions) (out, log string, err error) {
	t.Helper()
	if opts.Config == nil {
		opts.Config = config.New("", config.Data{})
	}
	var o, l bytes.Buffer
	err = RunPrompt(&o, &l, opts)
	return o.String(), l.String(), err
}

// The prompt needs no model, credentials or reviewer, and nothing but it is
// printed.
func TestRunPrompt(t *testing.T) {
	promptRepo(t)
	writeFile(t, ".bark/review.md", "Look at the numbers.")
	writeFile(t, ".bark/reviewer.md", "Repo persona.")
	writeFile(t, "AGENTS.md", "Count from one.")
	writeFile(t, "a.txt", "one\ntwo\n")

	out, log, err := runPrompt(t, PromptOptions{Config: config.New("", config.Data{HouseRules: true})})
	require.NoError(t, err)
	assert.Empty(t, log)
	assert.True(t, strings.HasPrefix(out, "# Code review\n"), "no headings or notes before the prompt")
	assert.Contains(t, out, "     2 +two", "lines are numbered")
	assert.Contains(t, out, "Look at the numbers.")
	assert.Contains(t, out, "Count from one.")
	assert.NotContains(t, out[:strings.Index(out, "\n# The change\n")], "Repo persona.", "a persona only with --as")

	out, _, err = runPrompt(t, PromptOptions{SkipInstruction: true, Config: config.New("", config.Data{HouseRules: false})})
	require.NoError(t, err)
	trusted := out[:strings.Index(out, "\n# The change\n")]
	assert.NotContains(t, trusted, "Look at the numbers.")
	assert.NotContains(t, trusted, "Count from one.")
}

func TestRunPromptReviewer(t *testing.T) {
	promptRepo(t)
	writeFile(t, "a.txt", "two!\n")
	persona := filepath.Join(t.TempDir(), "me.md")
	writeFile(t, persona, "You are a pirate.")

	out, _, err := runPrompt(t, PromptOptions{ReviewerName: persona})
	require.NoError(t, err)
	assert.Contains(t, out, "You are a pirate.")

	storage := t.TempDir()
	writeFile(t, filepath.Join(storage, "reviewers", "Someone.md"), "You are someone.")
	_, _, err = runPrompt(t, PromptOptions{ReviewerName: "nobody at all", Paths: paths.Paths{Config: storage}})
	assert.ErrorContains(t, err, "resolving reviewer")
}

// Secrets are masked, but the agent still has to report the ones the change
// adds: no finding of Bark's own goes with a prompt.
func TestRunPromptSecrets(t *testing.T) {
	promptRepo(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	writeFile(t, "a.txt", "one\ntoken = \""+token+"\"\n")

	out, log, err := runPrompt(t, PromptOptions{})
	require.NoError(t, err)
	assert.NotContains(t, out, token)
	assert.Contains(t, out, "[REDACTED:github-token]")
	assert.Contains(t, out, "- github-token, on line 2 of its file\n")
	assert.Contains(t, log, "masked 1 secret(s) in the prompt: github-token (a.txt)", "nothing is sent to a provider")

	_, change, _ := strings.Cut(out, "\n# The change\n")
	assert.NotContains(t, change, "Bark masked", "Bark's words under this heading would read as the author's")
}

// Each part of the prompt is masked on its own: a private key without an
// END line in the instructions doesn't mask the change after them.
func TestRunPromptMasksPartsApart(t *testing.T) {
	gitRun := promptRepo(t)
	gitRun("checkout", "-b", "feature/"+strings.Repeat("abcd1234", 8))
	writeFile(t, "a.txt", "two!\n")

	change := func(instructions string) string {
		out, _, err := runPrompt(t, PromptOptions{Instructions: []string{instructions}})
		require.NoError(t, err)
		_, change, ok := strings.Cut(out, "\n# The change\n")
		require.True(t, ok)
		return change
	}
	assert.Equal(t, change("Look for keys."), change("Look for -----BEGIN "+"PRIVATE KEY----- lines."))
}

// --skip-instruction leaves out .bark/review.md, not the instructions given.
func TestRunPromptSkipInstructionKeepsGiven(t *testing.T) {
	promptRepo(t)
	writeFile(t, ".bark/review.md", "Repo instructions.")
	writeFile(t, "a.txt", "two!\n")

	out, _, err := runPrompt(t, PromptOptions{Instructions: []string{"Given instructions."}, SkipInstruction: true})
	require.NoError(t, err)
	trusted, _, _ := strings.Cut(out, "\n# The change\n")
	assert.Contains(t, trusted, "Given instructions.")
	assert.NotContains(t, trusted, "Repo instructions.")
}

func TestRunPromptNothingToReview(t *testing.T) {
	promptRepo(t)

	out, _, err := runPrompt(t, PromptOptions{})
	assert.ErrorContains(t, err, "no uncommitted changes to review")
	assert.Empty(t, out)

	writeFile(t, "CHANGELOG.md", "# 1.0\n")
	out, _, err = runPrompt(t, PromptOptions{})
	assert.ErrorContains(t, err, "touch only files Bark ignores (CHANGELOG.md)")
	assert.Empty(t, out)
}

// The config's diff limit is for the calls Bark pays for: the agent gets the
// whole change.
func TestRunPromptIgnoresDiffLimit(t *testing.T) {
	promptRepo(t)
	writeFile(t, "a.txt", strings.Repeat("line\n", 199)+"last line\n")

	out, log, err := runPrompt(t, PromptOptions{Config: config.New("", config.Data{MaxDiffTokens: 100})})
	require.NoError(t, err)
	assert.Contains(t, out, "+last line")
	assert.Empty(t, log)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestRunPromptWriteError(t *testing.T) {
	isolateProvider(t)
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n"

	err := RunPrompt(failingWriter{}, io.Discard, PromptOptions{Diff: &diff, Config: config.New("", config.Data{})})
	assert.EqualError(t, err, "error writing the prompt: disk full")
}

// The user hears about related code the prompt lacks: the agent can't.
func TestRunPromptWarnsOnMissingContext(t *testing.T) {
	gitRun := promptRepo(t)
	body := strings.Repeat("\tprintln()\n", 900)
	writeFile(t, "go.mod", "module m\n\ngo 1.27\n")
	writeFile(t, "a.go", "package m\n\nfunc long() {\n"+body+"}\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "long")
	writeFile(t, "a.go", "package m\n\nfunc long() {\n"+body+"\tprintln(1)\n}\n")

	cfg := config.New("", config.Data{ContextEnrichment: true})
	_, log, err := runPrompt(t, PromptOptions{Config: cfg})
	require.NoError(t, err)
	assert.Contains(t, log, "bark: warning: 1 enclosing declarations (903 lines) over the 800-line cap left out\n  a.go long")
	assert.NotContains(t, log, "may be missing")

	r, err := git.GetReviewDiff(t.Context(), git.WorkingTreeDiff(false))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var late bytes.Buffer
	promptEnclosing(ctx, &late, r)
	assert.Contains(t, late.String(), "bark: warning: some related code may be missing")
}

// Bark's notes name directories the change's author picked. They are masked
// before the list of secrets joins them, so none can hide the list.
func TestRunPromptMasksNotes(t *testing.T) {
	promptRepo(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	key := "-----BEGIN " + "PRIVATE KEY-----"
	for _, dir := range []string{token, key} {
		writeFile(t, filepath.Join(dir, "go.mod"), "module m\n\ngo 1.27\n")
		writeFile(t, filepath.Join(dir, "a.go"), "package m\n")
	}
	writeFile(t, "a.txt", "one\ntoken = \""+token+"\"\n")

	out, _, err := runPrompt(t, PromptOptions{})
	require.NoError(t, err)
	trusted, _, ok := strings.Cut(out, "\n# The change\n")
	require.True(t, ok)
	_, notes, ok := strings.Cut(trusted, "## Go version")
	require.True(t, ok)
	assert.NotContains(t, notes, token)
	assert.Contains(t, notes, "- github-token, on line 2 of its file\n")
}

// A private key header in a commit message masks nothing past the message:
// not Bark's own headings, nor the related code.
func TestRunPromptMasksCommitsApart(t *testing.T) {
	gitRun := promptRepo(t)
	writeFile(t, "a.go", "package m\n\nfunc short() {\n\tprintln(1)\n}\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "short")
	gitRun("checkout", "-b", "feature")
	writeFile(t, "a.go", "package m\n\nfunc short() {\n\tprintln(100)\n}\n")
	gitRun("commit", "-am", "Print a hundred", "-m", "Because one was too small.")
	gitRun("commit", "--allow-empty", "-m", "Drop -----BEGIN "+"PRIVATE KEY----- lines")

	out, _, err := runPrompt(t, PromptOptions{
		Branch: "main",
		Config: config.New("", config.Data{ContextEnrichment: true}),
	})
	require.NoError(t, err)
	assert.Contains(t, out, " - Drop [REDACTED:private-key] (", "only the date follows")
	assert.Contains(t, out, " - Print a hundred")
	assert.Contains(t, out, "   Because one was too small.\n")
	assert.Contains(t, out, "## Files Changed\n")
	assert.Contains(t, out, "## Enclosing Code Context\n_Read-only reference")

	// An encrypted key has a blank line after its header, where git splits
	// a message into subject and body.
	key := strings.Repeat("MIIEabcd", 8)
	gitRun("commit", "--amend", "--allow-empty", "-m", "-----BEGIN "+"PRIVATE KEY-----\n\n"+key+"\n-----END "+"PRIVATE KEY-----")
	out, _, err = runPrompt(t, PromptOptions{Branch: "main"})
	require.NoError(t, err)
	assert.NotContains(t, out, key)
}

// The warnings name files, whose names can hold a secret too.
func TestRunPromptMasksWarnings(t *testing.T) {
	gitRun := promptRepo(t)
	token := "ghp_" + strings.Repeat("a1B2", 9)
	body := strings.Repeat("\tprintln()\n", 900)
	writeFile(t, filepath.Join(token, "a.go"), "package m\n\nfunc long() {\n"+body+"}\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "long")
	writeFile(t, filepath.Join(token, "a.go"), "package m\n\nfunc long() {\n"+body+"\tprintln(1)\n}\n")

	out, log, err := runPrompt(t, PromptOptions{Config: config.New("", config.Data{ContextEnrichment: true})})
	require.NoError(t, err)
	assert.Contains(t, log, "[REDACTED:github-token]/a.go long: 903 lines")
	assert.NotContains(t, out+log, token)
}
