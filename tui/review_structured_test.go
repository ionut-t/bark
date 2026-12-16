package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newStructuredReview(t *testing.T) reviewModel {
	t.Helper()

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, nil)
	m.setStructured(true)
	// The returned command would start the stream; the test sends the
	// stream messages itself.
	_ = m.startReview(context.Background())
	return m
}

// Findings stream into the editor as they arrive; the loading screen stays
// up until there is something to show.
func TestReviewStructuredRendersCompleteLines(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high",`})
	assert.True(t, m.loading, "nothing to render yet")

	m, _ = m.Update(streamChunkMsg{content: `"title":"Nil m`})
	require.False(t, m.loading)
	assert.Contains(t, m.editor.GetCurrentContent(), "### [HIGH] Nil m", "the title streams before its line completes")

	m, _ = m.Update(streamChunkMsg{content: `ap"}` + "\n" + `{"type":"verdict",`})
	content := m.editor.GetCurrentContent()
	assert.Contains(t, content, "### [HIGH] Nil map")
	assert.Contains(t, content, "`a.go:2`")
	assert.NotContains(t, content, `"type"`, "raw JSON must never be shown")

	m, _ = m.Update(streamChunkMsg{content: `"text":"Fix it."}`})
	m, _ = m.Update(streamCompleteMsg{})
	assert.Contains(t, m.response, "### [HIGH] Nil map")
	assert.Contains(t, m.response, "## Verdict\n\nFix it.", "the last line, without a newline, is flushed on completion")
}

// A retry starts from a fresh renderer, so a line cut off by an error isn't
// glued onto the new stream.
func TestReviewStructuredRetryResetsParser(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","title":"Lost`})
	m, _ = m.Update(streamErrorMsg{error: assert.AnError})

	_ = m.startReview(context.Background())
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Clean."}` + "\n"})
	m, _ = m.Update(streamCompleteMsg{})

	assert.Equal(t, "## Verdict\n\nClean.\n\n", m.contentBuilder.String())
}

// With BARK_DEBUG set, the raw output (not the rendered Markdown) and the
// stats go to a log file under the storage directory.
func TestReviewWritesDebugLog(t *testing.T) {
	t.Setenv(debuglog.EnvVar, "1")
	dir := t.TempDir()

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "SYSTEM", "PROMPT", 80, 40, nil)
	m.setStructured(true)
	m.setLogInfo(dir, "gemini")
	_ = m.startReview(context.Background())

	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fine."}`})
	_, _ = m.Update(streamCompleteMsg{usage: llm.Usage{InputTokens: 1, OutputTokens: 2, TotalTokens: 3}, hasUsage: true})

	logs, err := filepath.Glob(filepath.Join(dir, "logs", "*-review.log"))
	require.NoError(t, err)
	require.Len(t, logs, 1)
	content, err := os.ReadFile(logs[0])
	require.NoError(t, err)

	assert.Contains(t, string(content), "provider:   gemini\n")
	assert.Contains(t, string(content), "reviewer:   Spock\nstructured: true\n", "the widest key, structured, sets the alignment")
	assert.Contains(t, string(content), "===== response (raw) =====\n"+`{"type":"verdict","text":"Fine."}`)
	assert.Contains(t, string(content), "tokens:       1 input, 2 output, 3 total\n")
}

// checkDiff is a diff a kept finding's evidence can quote.
const checkDiff = "+counts := make(map[string]int)"

// checkLLM answers the check's Generate call with output.
type checkLLM struct{ output string }

func (c checkLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	panic("the check doesn't stream")
}

func (c checkLLM) Generate(context.Context, string, string) (llm.Response, error) {
	return llm.Response{Content: c.output}, nil
}

// slowLLM answers only when the call is cancelled.
type slowLLM struct{}

func (slowLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	panic("the check doesn't stream")
}

func (slowLLM) Generate(ctx context.Context, _, _ string) (llm.Response, error) {
	<-ctx.Done()
	return llm.Response{}, ctx.Err()
}

// The check gives up after the timeout setCheck was given (llm_timeout).
func TestReviewStructuredCheckTimeout(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(50*time.Millisecond, check.Review{Diff: checkDiff, Client: slowLLM{}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	_, cmd := m.Update(streamCompleteMsg{})
	require.NotNil(t, cmd)

	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case msg := <-done:
		checked, ok := msg.(checkDoneMsg)
		require.True(t, ok, "got %T", msg)
		assert.ErrorIs(t, checked.err, context.DeadlineExceeded)
	case <-time.After(30 * time.Second):
		t.Fatal("the check ignored its timeout")
	}
}

// Once a structured review is done, its findings are checked and the
// doubted ones are marked where they are, so nothing the reader has seen
// moves and the verdict stays last.
func TestReviewStructuredRunsCheck(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"drop","reason":"m is never nil."}` + "\n" +
		`{"id":2,"verdict":"keep","evidence":"counts := make(map[string]int)"}`}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	m, _ = m.Update(streamChunkMsg{content: `{"file":"b.go","line":5,"severity":"low","title":"Typo","body":"t"}` + "\n"})
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix it."}`})
	m, cmd := m.Update(streamCompleteMsg{})
	require.NotNil(t, cmd)
	assert.True(t, m.checking)

	msg := cmd()
	require.IsType(t, checkDoneMsg{}, msg)
	m, _ = m.Update(msg)

	assert.False(t, m.checking)
	assert.Equal(t, "### [HIGH] Nil map\n\n> **Doubted by Bark's check:** m is never nil.\n\n`a.go:2`\n\nb\n\n"+
		"### [LOW] Typo\n\n`b.go:5`\n\nt\n\n"+
		"## Verdict\n\nFix it.\n\n", m.response)
	assert.Equal(t, strings.TrimRight(m.response, "\n"), strings.TrimRight(m.editor.GetCurrentContent(), "\n"), "the checked review is shown, not only stored")
	assert.Equal(t, "Bark's check kept 1 of 2 findings", m.checkSummary)
}

// When the check keeps every finding, the review reads as it streamed.
func TestReviewStructuredCheckKeepsAll(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"keep","evidence":"counts := make(map[string]int)"}`}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix it."}`})
	m, cmd := m.Update(streamCompleteMsg{})
	streamed := m.response
	m, _ = m.Update(cmd())

	assert.Equal(t, strings.TrimRight(streamed, "\n"), strings.TrimRight(m.response, "\n"))
	assert.Equal(t, "Bark's check kept the finding", m.checkSummary)
}

// A finding the check lowers below min_severity is left out when the
// checked review is redrawn.
func TestReviewStructuredCheckLowersBelowMinSeverity(t *testing.T) {
	t.Parallel()

	t.Run("one lowered, one kept", func(t *testing.T) {
		t.Parallel()

		m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}` + "\n" +
			`{"id":2,"verdict":"keep","severity":"high","evidence":"counts := make(map[string]int)"}`}})

		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":1,"severity":"medium","title":"Style nit","body":"nit"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"b.go","line":5,"severity":"high","title":"SQL injection","body":"s"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix them."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		assert.False(t, m.checking)
		assert.Equal(t, "### [HIGH] SQL injection\n\n`b.go:5`\n\ns\n\n## Verdict\n\nFix them.\n\n", m.response)
		assert.Equal(t, strings.TrimRight(m.response, "\n"), strings.TrimRight(m.editor.GetCurrentContent(), "\n"))
		assert.NotContains(t, m.response, "Nil map")
		assert.NotContains(t, m.response, "Style nit")
	})

	t.Run("all lowered below min_severity", func(t *testing.T) {
		t.Parallel()

		m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`}})

		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix it."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		assert.False(t, m.checking)
		assert.Equal(t, "## Verdict\n\nFix it.\n\n", m.response)
		assert.Equal(t, strings.TrimRight(m.response, "\n"), strings.TrimRight(m.editor.GetCurrentContent(), "\n"))
	})
}

// A check that answers only some findings says how many it left unchecked.
func TestReviewStructuredCheckAnswersSome(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"keep","evidence":"counts := make(map[string]int)"}`}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	m, _ = m.Update(streamChunkMsg{content: `{"file":"b.go","line":5,"severity":"low","title":"Typo","body":"t"}` + "\n"})
	m, cmd := m.Update(streamCompleteMsg{})
	m, _ = m.Update(cmd())

	assert.Equal(t, "Bark's check kept the finding; 1 unchecked", m.checkSummary)
	assert.Contains(t, m.response, "### [LOW] Typo\n\n> **Not checked by Bark's check:** it gave no verdict on this finding.\n\n`b.go:5`")
}

// An empty answer from the check is a failed check, not one that kept
// nothing.
func TestReviewStructuredCheckEmptyAnswer(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: ""}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	m, cmd := m.Update(streamCompleteMsg{})
	m, _ = m.Update(cmd())

	assert.Contains(t, m.response, "The check failed, so the findings above are unchecked: the check gave no verdict on any of the 1 finding(s)")
	assert.Empty(t, m.checkSummary)
}

// A failed check leaves the review as it streamed and says so at the end.
func TestReviewStructuredCheckFails(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","title":"T","body":"b"}` + "\n"})
	m.response = "### [MEDIUM] T\n\n`a.go`\n\nb\n\n"
	m.checking = true

	m, _ = m.Update(checkDoneMsg{run: m.run, err: assert.AnError})

	assert.Equal(t, "### [MEDIUM] T\n\n`a.go`\n\nb\n\n## Bark's check\n\n"+
		"The check failed, so the findings above are unchecked: "+assert.AnError.Error()+"\n", m.response)
}

// Marking findings after the check keeps the cursor on the line it was on,
// though the notes add lines above it.
func TestReviewCheckKeepsCursorOnFinding(t *testing.T) {
	t.Parallel()

	old := "### [HIGH] Nil map\n\n`a.go:2`\n\nb\n\n### [LOW] Typo\n\n`b.go:5`\n\nt\n"
	updated := "### [HIGH] Nil map\n\n> **Doubted by Bark's check:** m is never nil.\n\n`a.go:2`\n\nb\n\n### [LOW] Typo\n\n`b.go:5`\n\nt\n"

	assert.Equal(t, 10, followCursor(old, updated, 8), "on Typo's location line, below the note")
	assert.Equal(t, 6, followCursor(old, updated, 4), "on Nil map's body, below its own note")
	assert.Equal(t, 0, followCursor(old, updated, 0), "on the heading")
	assert.Equal(t, 1, followCursor("intro\n\n### [HIGH] Nil map\n", updated, 1), "above every heading, the cursor stays put")
	assert.Equal(t, 13, followCursor(old+"\n\n\n\n\n\n\n", updated, 20), "clamped to the new content")

	unchecked := "### [HIGH] Nil map\n\n`a.go:2`\n\nb\n\n### [LOW] Typo\n\n> **Not checked by Bark's check:** it gave no verdict on this finding.\n\n`b.go:5`\n\nt\n"
	assert.Equal(t, 10, followCursor(old, unchecked, 8), "on Typo's location line, below its unchecked note")

	escalated := "### [HIGH] Nil map\n\n`a.go:2`\n\nb\n\n### [LOW] Typo\n\n> **Raised before at a lower severity:** Typo (`b.go:5`), raised as low\n\n`b.go:5`\n\nt\n"
	assert.Equal(t, 10, followCursor(old, escalated, 8), "on Typo's location line, below its note")
}

// Two findings can share a heading; the cursor stays on its own one.
func TestReviewCheckCursorWithDuplicateHeadings(t *testing.T) {
	t.Parallel()

	old := "### [LOW] Typo\n\n`a.go`\n\nx\n\n### [LOW] Typo\n\n`b.go`\n\ny\n"
	updated := "### [LOW] Typo\n\n`a.go`\n\nx\n\n### [LOW] Typo\n\n> **Doubted by Bark's check:** no.\n\n`b.go`\n\ny\n"

	assert.Equal(t, 6, followCursor(old, updated, 6), "on the second heading")
	assert.Equal(t, 12, followCursor(old, updated, 10), "on the second finding's body")
}

// Lines starting with "#" inside a suggestion aren't headings.
func TestReviewCheckCursorIgnoresHashesInCode(t *testing.T) {
	t.Parallel()

	old := "### [HIGH] Include\n\n`a.c:1`\n\nb\n\n```c\n#include <x.h>\nint y;\n```\n\n### [LOW] Typo\n\nt\n"
	updated := "### [HIGH] Include\n\n> **Doubted by Bark's check:** no.\n\n`a.c:1`\n\nb\n\n```c\n#include <x.h>\nint y;\n```\n\n### [LOW] Typo\n\nt\n"

	assert.Equal(t, 10, followCursor(old, updated, 8), "on the code line after #include")
	assert.Equal(t, 13, followCursor(old, updated, 11), "on the second heading")
}

// The check can change a finding's severity or drop its broken suggestion;
// the cursor still stays on that finding.
func TestReviewCheckCursorFollowsChangedFinding(t *testing.T) {
	t.Parallel()

	old := "### [HIGH] Nil map\n\n`a.go:2`\n\nb\n\n```go\nx := 1\n```\n\n### [LOW] Typo\n\nt\n"
	updated := "### [MEDIUM] Nil map\n\n`a.go:2`\n\nb\n\n### [LOW] Typo\n\nt\n"

	assert.Equal(t, 4, followCursor(old, updated, 4), "on the body of the finding whose severity changed")
	assert.Equal(t, 4, followCursor(old, updated, 7), "in the dropped suggestion, held on the finding's last line")
	assert.Equal(t, 8, followCursor(old, updated, 12), "on the next finding's body")
}

// A check result for a review that was restarted is dropped.
func TestReviewStructuredIgnoresStaleCheck(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m.setCheck(time.Minute, check.Review{Client: checkLLM{}})
	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","title":"T","body":"b"}` + "\n"})
	m, _ = m.Update(streamCompleteMsg{})
	require.True(t, m.checking)
	stale := checkDoneMsg{run: m.run, err: errors.New("stale")}

	_ = m.startReview(context.Background())
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Clean."}`})
	m, _ = m.Update(streamCompleteMsg{})
	m, _ = m.Update(stale)

	assert.NotContains(t, m.response, "stale")
}

// A review the model cut off at its output limit ends with a note saying
// so, also after Bark's check redraws it; a new review starts without it.
func TestReviewTruncated(t *testing.T) {
	t.Parallel()

	m := newStructuredReview(t)
	m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Looks rough."}` + "\n" + `{"file":"a.go","title":"Lo`, truncated: true})
	m, _ = m.Update(streamCompleteMsg{})
	assert.True(t, strings.HasSuffix(strings.TrimRight(m.response, "\n"), strings.TrimRight(findings.TruncatedNote, "\n")), m.response)

	m.checking = true
	m, _ = m.Update(checkDoneMsg{run: m.run, events: findings.Parse(m.raw.String())})
	assert.Contains(t, m.response, findings.TruncatedNote, "the check's redraw keeps the note")

	_ = m.startReview(context.Background())
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Clean."}` + "\n"})
	m, _ = m.Update(streamCompleteMsg{})
	assert.NotContains(t, m.response, "Cut off")
}

// A review of a diff cut to fit its limit starts with a note saying so,
// also after Bark's check redraws it and when the review is retried.
func TestReviewOfCutDiff(t *testing.T) {
	t.Parallel()

	cut := &git.DiffCut{Files: 5, Kept: 2, Partial: true, Setting: "max_diff_tokens"}
	note := findings.PartialReviewNote(cut.Summary())

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, nil)
	m.setStructured(true)
	m.setDiffNotes(cut, nil)
	_ = m.startReview(context.Background())

	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix it."}` + "\n"})
	m, _ = m.Update(streamCompleteMsg{})
	assert.True(t, strings.HasPrefix(m.response, note), m.response)
	assert.Contains(t, m.response, "## Verdict\n\nFix it.")

	m.checking = true
	m, _ = m.Update(checkDoneMsg{run: m.run, events: findings.Parse(m.raw.String())})
	assert.True(t, strings.HasPrefix(m.response, note), "the check's redraw keeps the note: %s", m.response)

	_ = m.startReview(context.Background())
	m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Clean."}` + "\n"})
	m, _ = m.Update(streamCompleteMsg{})
	assert.True(t, strings.HasPrefix(m.response, note), "a retry reviews the same cut diff: %s", m.response)
	assert.Equal(t, 1, strings.Count(m.response, "Partial review"))
}

// A review whose diff came with warnings (e.g. a pull request whose
// metadata couldn't be read) starts with them, after the note about a cut
// diff.
func TestReviewWithDiffWarnings(t *testing.T) {
	t.Parallel()

	cut := &git.DiffCut{Files: 5, Kept: 2, Partial: true, Setting: "max_diff_tokens"}
	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, nil)
	m.setDiffNotes(cut, []string{"could not read pull request #7's title", "second"})
	_ = m.startReview(context.Background())

	m, _ = m.Update(streamChunkMsg{content: "Looks fine."})
	m, _ = m.Update(streamCompleteMsg{})
	want := findings.PartialReviewNote(cut.Summary()) +
		findings.WarningNote("could not read pull request #7's title") +
		findings.WarningNote("second")
	assert.True(t, strings.HasPrefix(m.response, want), m.response)
	assert.Contains(t, m.response, "could not read pull request #7's title")
	assert.Contains(t, m.response, "Looks fine.")

	m.setDiffNotes(nil, nil)
	_ = m.startReview(context.Background())
	m, _ = m.Update(streamChunkMsg{content: "Clean."})
	m, _ = m.Update(streamCompleteMsg{})
	assert.NotContains(t, m.response, "Warning")
}

// secretDiff adds an AWS access key, split so the source holds no key.
const secretDiff = "diff --git a/aws.go b/aws.go\n" +
	"--- a/aws.go\n" +
	"+++ b/aws.go\n" +
	"@@ -1,1 +1,2 @@\n" +
	" package aws\n" +
	"+const key = \"" + "AKIA" + "IOSFODNN7EXAMPLE" + "\"\n"

// With structured findings on, a secret the diff adds is a critical finding
// Bark makes itself, as in the CLI: the model is told not to report its
// placeholder, so otherwise the TUI wouldn't report the secret at all. It
// shows before the model's findings and stays first once the check is done.
func TestReviewStructuredReportsAddedSecrets(t *testing.T) {
	t.Parallel()

	app := &Model{config: config.New("", config.Data{StructuredFindings: true}), width: 80, height: 40}
	app.selectedReviewer = &reviewers.Reviewer{Name: "Spock"}
	_, _ = app.handleReviewDiffLoaded(reviewDiffLoadedMsg{diff: secretDiff, reviewDiff: git.ReviewDiff{Diff: secretDiff}})
	m := app.review
	m.setCheck(time.Minute, check.Review{Diff: checkDiff, Client: checkLLM{output: `{"id":1,"verdict":"keep","evidence":"counts := make(map[string]int)"}`}})

	m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
	content := m.editor.GetCurrentContent()
	secret := strings.Index(content, "### [CRITICAL · security] Hard-coded secret (aws-access-key-id)")
	require.GreaterOrEqual(t, secret, 0, "the secret is reported")
	assert.Less(t, secret, strings.Index(content, "### [HIGH] Nil map"), "Bark's own finding comes first")
	assert.Contains(t, content, "`aws.go:2`")
	assert.NotContains(t, content, "IOSFODNN7EXAMPLE", "the finding doesn't repeat the secret")

	m, cmd := m.Update(streamCompleteMsg{})
	require.NotNil(t, cmd)
	m, _ = m.Update(cmd())

	assert.True(t, strings.HasPrefix(m.response, "### [CRITICAL · security] Hard-coded secret (aws-access-key-id)"), "still first after the check")
	assert.Contains(t, m.response, "### [HIGH] Nil map")
	assert.Equal(t, "Bark's check kept the finding", m.checkSummary, "the check only counts the model's findings")
}

// streamCtxLLM records the context passed to Stream.
type streamCtxLLM struct {
	gotCtx context.Context
}

func (s *streamCtxLLM) Stream(ctx context.Context, _, _ string) (<-chan llm.Response, <-chan error) {
	s.gotCtx = ctx
	out := make(chan llm.Response)
	errc := make(chan error)
	close(out)
	close(errc)
	return out, errc
}

func (*streamCtxLLM) Generate(context.Context, string, string) (llm.Response, error) {
	panic("not called")
}

// A TUI review marks its context with llm.WithWillShare only when a check
// is configured to run after it.
func TestReviewStartMarksWillShareOnlyWhenChecking(t *testing.T) {
	t.Parallel()

	run := func(withCheck bool) bool {
		client := &streamCtxLLM{}
		m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 40, client)
		if withCheck {
			m.setCheck(time.Minute, check.Review{Client: checkLLM{}})
		}
		batch := m.startReview(context.Background())()
		msgs, ok := batch.(tea.BatchMsg)
		require.True(t, ok)
		for _, cmd := range msgs {
			if cmd != nil {
				cmd()
			}
		}
		require.NotNil(t, client.gotCtx)
		return llm.WillShare(client.gotCtx)
	}

	assert.True(t, run(true))
	assert.False(t, run(false))
}
