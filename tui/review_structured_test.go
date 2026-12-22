package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/redact"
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

// seqCheckLLM answers each Generate call with the next of outputs (or errs)
// and usages after the matching delay, and records the prompts it received.
type seqCheckLLM struct {
	calls   *int
	delays  []time.Duration
	outputs []string
	errs    []error
	usages  []*llm.Usage
	prompts *[]string
}

func (s seqCheckLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	panic("the check doesn't stream")
}

func (s seqCheckLLM) Generate(ctx context.Context, _, prompt string) (llm.Response, error) {
	i := *s.calls
	*s.calls++
	if s.prompts != nil {
		*s.prompts = append(*s.prompts, prompt)
	}

	if i < len(s.delays) && s.delays[i] > 0 {
		select {
		case <-time.After(s.delays[i]):
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}

	var usage *llm.Usage
	if i < len(s.usages) {
		usage = s.usages[i]
	}

	if i < len(s.errs) && s.errs[i] != nil {
		return llm.Response{Usage: usage}, s.errs[i]
	}

	return llm.Response{Content: s.outputs[i], Usage: usage}, nil
}

// The verdict rewrite after the check is a model call of its own, so its
// usage comes back apart from the check's, to be counted and priced on its
// own.
func TestRunCheckCmdReportsTheRewriteUsage(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Intro: "Flawed."},
		{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.High, Title: "Nil map", Body: "b"}},
		{Verdict: "Fix the map."},
	}

	calls := 0
	r := check.Review{
		Diff:    checkDiff,
		Persona: "You are Spock.",
		Client: seqCheckLLM{
			calls: &calls,
			outputs: []string{
				`{"id":1,"verdict":"drop","reason":"m is never nil."}`,
				`{"type":"verdict","text":"Proceed."}`,
			},
			usages: []*llm.Usage{
				{InputTokens: 30_000, OutputTokens: 500},
				{InputTokens: 800, OutputTokens: 40},
			},
		},
	}

	msg, ok := runCheckCmd(r, time.Minute, 1, events, "")().(checkDoneMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	assert.Equal(t, 2, calls, "the check and the rewrite")
	assert.Equal(t, &llm.Usage{InputTokens: 30_000, OutputTokens: 500}, msg.usage)
	assert.Equal(t, &llm.Usage{InputTokens: 800, OutputTokens: 40}, msg.reviseUsage)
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
		assert.Equal(t, "Bark's check kept all 2 findings; 1 left out below high severity", m.checkSummary)
	})

	t.Run("all lowered below min_severity rewrites verdict", func(t *testing.T) {
		t.Parallel()

		calls := 0
		var prompts []string
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				prompts: &prompts,
				outputs: []string{
					`{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`,
					`{"type":"intro","text":"Logical enough."}` + "\n" + `{"type":"verdict","text":"Nothing severe remains."}`,
				},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"A grave flaw."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix it."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)
		assert.True(t, m.checking, "spinner stays active while checking and rewriting")

		m, _ = m.Update(cmd())

		assert.False(t, m.checking)
		assert.Equal(t, 2, calls, "check and verdict rewrite")
		require.Len(t, prompts, 2)
		assert.Contains(t, prompts[1], "## Findings that remain\n\nNone.\n")
		assert.NotContains(t, prompts[1], "Nil map")
		assert.Equal(t, "Logical enough.\n\n## Verdict\n\nNothing severe remains.\n\n", m.response)
		assert.Equal(t, strings.TrimRight(m.response, "\n"), strings.TrimRight(m.editor.GetCurrentContent(), "\n"))
		assert.Equal(t, "Bark's check kept the finding; 1 left out below high severity", m.checkSummary)
	})
}

// After the check doubts a finding, the TUI rewrites the intro and verdict in
// the reviewer's voice; the rewrite gets its own timeout, and on failure the
// original intro and verdict stay.
func TestReviewStructuredCheckRevisesVerdict(t *testing.T) {
	t.Parallel()

	t.Run("rewrites on doubted finding with its own timeout", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			calls := 0
			m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
			m.setStructured(true)
			_ = m.startReview(context.Background())
			m.setCheck(4*time.Minute, check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls:  &calls,
					delays: []time.Duration{3 * time.Minute, 2 * time.Minute},
					outputs: []string{
						`{"id":1,"verdict":"drop","reason":"m is never nil."}`,
						`{"type":"intro","text":"Acceptable."}` + "\n" + `{"type":"verdict","text":"Proceed."}`,
					},
				},
			})

			m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Flawed."}` + "\n"})
			m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
			m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
			m, cmd := m.Update(streamCompleteMsg{})
			require.NotNil(t, cmd)

			m, _ = m.Update(cmd())

			assert.Equal(t, 2, calls, "the check and the rewrite")
			assert.Contains(t, m.response, "Acceptable.\n\n")
			assert.Contains(t, m.response, "> **Doubted by Bark's check:** m is never nil.")
			assert.Contains(t, m.response, "## Verdict\n\nProceed.\n\n")
		})
	})

	t.Run("rewrite failure keeps original intro and verdict", func(t *testing.T) {
		t.Parallel()

		calls := 0
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				outputs: []string{`{"id":1,"verdict":"drop","reason":"m is never nil."}`, ""},
				errs:    []error{nil, errors.New("boom")},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Flawed."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		assert.Equal(t, 2, calls)
		assert.Contains(t, m.response, "Flawed.\n\n")
		assert.Contains(t, m.response, "> **Doubted by Bark's check:** m is never nil.")
		assert.Contains(t, m.response, "## Verdict\n\nFix the map.\n\n")
		assert.NotContains(t, m.response, "The check failed")
		assert.Equal(t, "Bark's check kept 0 of 1 findings; rewrite failed; keeping the original intro and verdict", m.checkSummary)
	})

	t.Run("rewrite failure after lowering finding drops finding and notes original kept", func(t *testing.T) {
		t.Parallel()

		calls := 0
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				outputs: []string{`{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`, ""},
				errs:    []error{nil, errors.New("boom")},
				usages: []*llm.Usage{
					{InputTokens: 1000, OutputTokens: 50},
					{InputTokens: 200, OutputTokens: 10},
				},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"A grave flaw."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		msg := cmd()
		checked, ok := msg.(checkDoneMsg)
		require.True(t, ok)
		assert.NoError(t, checked.err)
		assert.ErrorContains(t, checked.reviseErr, "boom")
		assert.Equal(t, &llm.Usage{InputTokens: 200, OutputTokens: 10}, checked.reviseUsage)

		m, _ = m.Update(msg)

		assert.Equal(t, 2, calls)
		assert.NotContains(t, m.response, "Nil map", "check succeeded so the lowered finding is still dropped")
		assert.Contains(t, m.response, "A grave flaw.\n\n")
		assert.Contains(t, m.response, "## Verdict\n\nFix the map.\n\n")
		assert.NotContains(t, m.response, "The check failed")
		assert.Equal(t, "Bark's check kept the finding; 1 left out below high severity; rewrite failed; keeping the original intro and verdict", m.checkSummary)
	})

	t.Run("no rewrite when finding stays at or above min_severity", func(t *testing.T) {
		t.Parallel()

		calls := 0
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				outputs: []string{`{"id":1,"verdict":"keep","severity":"high","evidence":"counts := make(map[string]int)"}`},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Flawed."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"critical","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		assert.Equal(t, 1, calls, "check only; no rewrite call needed")
		assert.Contains(t, m.response, "### [HIGH] Nil map")
		assert.Contains(t, m.response, "## Verdict\n\nFix the map.\n\n")
	})

	t.Run("handleReviewDiffLoaded passes reviewer persona to check", func(t *testing.T) {
		t.Parallel()

		app := &Model{
			config: config.New("", config.Data{
				StructuredFindings: true,
				CheckFindings:      true,
			}),
			width:  80,
			height: 40,
		}
		app.selectedReviewer = &reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}
		_, _ = app.handleReviewDiffLoaded(reviewDiffLoadedMsg{
			diff:       "+a\n",
			reviewDiff: git.ReviewDiff{Diff: "+a\n"},
		})

		require.NotNil(t, app.review.check)
		assert.Equal(t, "You are Spock.", app.review.check.Persona)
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
	_, _ = app.handleReviewDiffLoaded(reviewDiffLoadedMsg{
		diff:       secretDiff,
		reviewDiff: git.ReviewDiff{Diff: secretDiff},
		secrets:    redact.Findings(secretDiff),
	})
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

// When the check lowers or doubts the model's findings while Bark also found
// a secret, the rewrite prompt sees the secret as a remaining finding without
// sending it to the check or duplicating it in the rendered review. Secrets
// alone do not trigger a rewrite.
func TestReviewStructuredCheckRevisesWithSecrets(t *testing.T) {
	t.Parallel()

	t.Run("lowered model finding with secret includes secret in rewrite prompt", func(t *testing.T) {
		t.Parallel()

		calls := 0
		var prompts []string
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		m.setSecrets(redact.Findings(secretDiff))
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				prompts: &prompts,
				outputs: []string{
					`{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`,
					`{"type":"intro","text":"A secret remains."}` + "\n" + `{"type":"verdict","text":"Rotate the AWS key."}`,
				},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Two grave flaws."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		require.Equal(t, 2, calls, "check and verdict rewrite")
		require.Len(t, prompts, 2)
		assert.NotContains(t, prompts[0], "Hard-coded secret", "secrets are not sent to the check")
		assert.Contains(t, prompts[1], "## Findings that remain\n\n- [CRITICAL] Hard-coded secret (aws-access-key-id) (aws.go):")
		assert.NotContains(t, prompts[1], "## Findings that remain\n\nNone.")
		assert.NotContains(t, prompts[1], "Nil map")
		assert.Equal(t, 1, strings.Count(m.response, "Hard-coded secret (aws-access-key-id)"), "secret is not duplicated in rendered review")
		assert.Contains(t, m.response, "A secret remains.")
		assert.Contains(t, m.response, "## Verdict\n\nRotate the AWS key.")
		assert.NotContains(t, m.response, "Nil map")
	})

	t.Run("secrets alone do not trigger a rewrite", func(t *testing.T) {
		t.Parallel()

		calls := 0
		m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
		m.setStructured(true)
		m.minSeverity = findings.High
		m.setSecrets(redact.Findings(secretDiff))
		_ = m.startReview(context.Background())
		m.setCheck(time.Minute, check.Review{
			Diff:    checkDiff,
			Persona: "You are Spock.",
			Client: seqCheckLLM{
				calls:   &calls,
				outputs: []string{`{"id":1,"verdict":"keep","severity":"high","evidence":"counts := make(map[string]int)"}`},
			},
		})

		m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Flawed."}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
		m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
		m, cmd := m.Update(streamCompleteMsg{})
		require.NotNil(t, cmd)

		m, _ = m.Update(cmd())

		assert.Equal(t, 1, calls, "check only; secrets alone must not trigger a rewrite")
		assert.Equal(t, 1, strings.Count(m.response, "Hard-coded secret (aws-access-key-id)"))
		assert.Contains(t, m.response, "## Verdict\n\nFix the map.")
	})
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

func TestRunCheckCmdTiming(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Intro: "Flawed."},
		{Finding: &findings.Finding{
			File:     "a.go",
			Line:     2,
			Severity: findings.High,
			Title:    "Nil map",
			Body:     "b",
		}},
		{Verdict: "Fix the map."},
	}

	t.Run("times check and rewrite independently from when each starts", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			m := newReviewModel(reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}, "system", "prompt", 80, 40, nil)
			m.setStructured(true)
			_ = m.startReview(context.Background())

			// Simulate review streaming taking 10s before check starts.
			time.Sleep(10 * time.Second)

			calls := 0
			r := check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls: &calls,
					delays: []time.Duration{
						4200 * time.Millisecond,
						1500 * time.Millisecond,
					},
					outputs: []string{
						`{"id":1,"verdict":"drop","reason":"m is never nil."}`,
						`{"type":"verdict","text":"Proceed."}`,
					},
					usages: []*llm.Usage{
						{InputTokens: 30_000, OutputTokens: 500},
						{InputTokens: 800, OutputTokens: 40},
					},
				},
			}

			m.setCheck(time.Minute, r)
			m, _ = m.Update(streamChunkMsg{content: `{"type":"intro","text":"Flawed."}` + "\n"})
			m, _ = m.Update(streamChunkMsg{content: `{"file":"a.go","line":2,"severity":"high","title":"Nil map","body":"b"}` + "\n"})
			m, _ = m.Update(streamChunkMsg{content: `{"type":"verdict","text":"Fix the map."}`})
			_, cmd := m.Update(streamCompleteMsg{})
			require.NotNil(t, cmd)

			msg, ok := cmd().(checkDoneMsg)
			require.True(t, ok)
			require.NoError(t, msg.err)
			require.NoError(t, msg.reviseErr)
			assert.Equal(t, 2, calls)
			assert.Equal(t, 4200*time.Millisecond, msg.checkDuration)
			assert.Equal(t, 1500*time.Millisecond, msg.reviseDuration)
		})
	})

	t.Run("check without rewrite leaves reviseDuration zero", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			calls := 0
			r := check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls:  &calls,
					delays: []time.Duration{2500 * time.Millisecond},
					outputs: []string{
						`{"id":1,"verdict":"keep","evidence":"counts := make(map[string]int)"}`,
					},
					usages: []*llm.Usage{
						{InputTokens: 20_000, OutputTokens: 300},
					},
				},
			}

			msg, ok := runCheckCmd(r, time.Minute, 1, events, "")().(checkDoneMsg)
			require.True(t, ok)
			require.NoError(t, msg.err)
			assert.Equal(t, 1, calls)
			assert.Equal(t, 2500*time.Millisecond, msg.checkDuration)
			assert.Zero(t, msg.reviseDuration)
		})
	})

	t.Run("timed-out check records elapsed time", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			calls := 0
			r := check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls:   &calls,
					delays:  []time.Duration{5 * time.Minute},
					outputs: []string{`{"id":1,"verdict":"keep","evidence":"counts := make(map[string]int)"}`},
				},
			}

			msg, ok := runCheckCmd(r, 3*time.Minute, 1, events, "")().(checkDoneMsg)
			require.True(t, ok)
			require.Error(t, msg.err)
			assert.Nil(t, msg.usage)
			assert.Equal(t, 3*time.Minute, msg.checkDuration)
			assert.Zero(t, msg.reviseDuration)
		})
	})

	t.Run("failed check with usage records elapsed time", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			calls := 0
			r := check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls:   &calls,
					delays:  []time.Duration{3 * time.Second},
					outputs: []string{""},
					errs:    []error{errors.New("boom")},
					usages: []*llm.Usage{
						{InputTokens: 12_000, OutputTokens: 100},
					},
				},
			}

			msg, ok := runCheckCmd(r, time.Minute, 1, events, "")().(checkDoneMsg)
			require.True(t, ok)
			require.Error(t, msg.err)
			require.NotNil(t, msg.usage)
			assert.Equal(t, 3*time.Second, msg.checkDuration)
			assert.Zero(t, msg.reviseDuration)
		})
	})

	t.Run("timed-out rewrite records both check and rewrite elapsed times", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			calls := 0
			r := check.Review{
				Diff:    checkDiff,
				Persona: "You are Spock.",
				Client: seqCheckLLM{
					calls: &calls,
					delays: []time.Duration{
						2 * time.Second,
						5 * time.Minute,
					},
					outputs: []string{
						`{"id":1,"verdict":"drop","reason":"m is never nil."}`,
						`{"type":"verdict","text":"Proceed."}`,
					},
					usages: []*llm.Usage{
						{InputTokens: 30_000, OutputTokens: 500},
					},
				},
			}

			msg, ok := runCheckCmd(r, 3*time.Minute, 1, events, "")().(checkDoneMsg)
			require.True(t, ok)
			require.NoError(t, msg.err)
			require.Error(t, msg.reviseErr)
			assert.Nil(t, msg.reviseUsage)
			assert.Equal(t, 2*time.Second, msg.checkDuration)
			assert.Equal(t, 3*time.Minute, msg.reviseDuration)
		})
	})
}

// The diff limit is for what the model reads: the TUI reports a secret in
// the part it cuts too, as a finding or, in an unstructured review, a
// warning.
func TestReviewReportsSecretsPastTheDiffLimit(t *testing.T) {
	gittest.IsolateConfig(t)
	dir := t.TempDir()
	t.Chdir(dir)
	out, err := exec.Command("git", "init").CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, os.WriteFile("a.go", []byte("package a\n"+strings.Repeat("// a line of code\n", 200)), 0o644))
	// Too long to fit after a.go, or it would be kept whole.
	require.NoError(t, os.WriteFile("z.go", []byte("package a\n\nconst key = \""+"AKIA"+"IOSFODNN7EXAMPLE"+"\"\n"+strings.Repeat("// a line of code\n", 200)), 0o644))

	for _, structured := range []bool{true, false} {
		params := reviewDiffCmdParams{diffLimit: git.DiffLimit{Tokens: 100}, structured: structured}
		msg, ok := loadReviewDiffCmd(params)().(reviewDiffLoadedMsg)
		require.True(t, ok)
		require.NoError(t, msg.err)
		require.NotContains(t, msg.diff, "z.go")

		app := &Model{config: config.New("", config.Data{StructuredFindings: structured}), width: 80, height: 40}
		app.selectedReviewer = &reviewers.Reviewer{Name: "Spock"}
		_, _ = app.handleReviewDiffLoaded(msg)

		warning := "the part of the diff left out adds 1 secret(s): aws-access-key-id (z.go)"
		if structured {
			require.Len(t, app.review.secrets, 1)
			assert.Equal(t, "z.go", app.review.secrets[0].Finding.File)
			assert.NotContains(t, app.review.diffNote, warning, "the finding says it")
		} else {
			assert.Empty(t, app.review.secrets)
			assert.Contains(t, app.review.diffNote, warning)
		}
	}
}
