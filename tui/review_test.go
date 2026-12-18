package tui

import (
	"context"
	"errors"
	"os"
	"strconv"
	"testing"

	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/coffee/styles"
	editor "github.com/ionut-t/goeditor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReviewModelSetSize(t *testing.T) {
	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "s", "p", 80, 24, nil)
	m.setSize(100, 30)
	assert.Equal(t, 100, m.width)
	assert.Equal(t, 30, m.height)
}

func TestReviewHelp(t *testing.T) {
	s := styles.New(true)

	all := reviewHelp(120, false, s)
	assert.Contains(t, all, "Help")
	assert.Contains(t, all, "toggle between review and prompt")
	assert.Contains(t, all, "generate commit message (for staged changes)")
	assert.Contains(t, all, "show LLM usage stats")

	commits := reviewHelp(120, true, s)
	assert.Contains(t, commits, "toggle between review and prompt")
	assert.NotContains(t, commits, "generate commit message", "reviewing a commit can't make a commit message")
	assert.Contains(t, commits, "show LLM usage stats")
}

func TestReviewModelCanGenerateCommitMessage(t *testing.T) {
	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "s", "p", 80, 24, nil)
	assert.True(t, m.canGenerateCommitMessage())

	m.editor, _ = m.editor.Update(keyPress('/'))
	require.True(t, m.editor.IsSearchMode())
	assert.False(t, m.canGenerateCommitMessage(), "not while searching")
}

func TestReviewModelInit(t *testing.T) {
	assert.Nil(t, newReviewModel(reviewers.Reviewer{Name: "Spock"}, "s", "p", 80, 24, nil).Init())
}

// The review asks for the reasoning only when the BARK_DEBUG log will
// keep it.
func TestReviewAsksForReasoningOnlyForTheDebugLog(t *testing.T) {
	for _, debug := range []bool{false, true} {
		t.Setenv(debuglog.EnvVar, strconv.FormatBool(debug))

		m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 24, nil)
		m.setLogInfo(t.TempDir(), "openai")
		_ = m.startReview(context.Background())
		assert.Equal(t, debug, llm.WantsReasoning(m.streamContext(context.Background())))
		m.finishLog(nil)
	}
}

// The reasoning goes to the debug log only: never on screen, in the
// review or in the raw output the check parses.
func TestReviewLogsReasoningWithoutShowingIt(t *testing.T) {
	t.Setenv(debuglog.EnvVar, "1")

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 24, nil)
	m.setLogInfo(t.TempDir(), "openai")
	_ = m.startReview(context.Background())
	path := m.debugLog.Path()

	m, _ = m.Update(streamChunkMsg{reasoning: "Reading the diff."})
	assert.True(t, m.loading)
	assert.NotContains(t, m.View(), "Reading the diff.")

	m, _ = m.Update(streamChunkMsg{content: "Looks fine."})
	m, _ = m.Update(streamCompleteMsg{})
	assert.Contains(t, m.editor.GetCurrentContent(), "Looks fine.")
	assert.NotContains(t, m.editor.GetCurrentContent(), "Reading the diff.")
	assert.NotContains(t, m.raw.String(), "Reading the diff.")

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(content), "===== reasoning (summary) =====\nReading the diff.\n")
}

// A failed stream's last reasoning still reaches the debug log.
func TestReviewLogsReasoningOfAFailedStream(t *testing.T) {
	t.Setenv(debuglog.EnvVar, "1")

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 24, nil)
	m.setLogInfo(t.TempDir(), "openai")
	_ = m.startReview(context.Background())
	path := m.debugLog.Path()

	m, _ = m.Update(streamErrorMsg{error: errors.New("boom"), reasoning: "Reading the diff."})
	require.Error(t, m.error)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(content), "===== reasoning (summary) =====\nReading the diff.\n")
	assert.Contains(t, string(content), "error:        boom\n")
}

// Quitting mid-review finishes its debug log, which keeps the reasoning
// so far: it is written only when the log finishes.
func TestQuitFinishesTheDebugLog(t *testing.T) {
	t.Setenv(debuglog.EnvVar, "1")

	m := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 24, nil)
	m.setLogInfo(t.TempDir(), "openai")
	_ = m.startReview(context.Background())
	path := m.debugLog.Path()

	m, _ = m.Update(streamChunkMsg{reasoning: "Reading the diff."})
	m, _ = m.Update(editor.QuitMsg{})
	assert.Nil(t, m.debugLog)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(content), "===== reasoning (summary) =====\nReading the diff.\n")
	assert.Contains(t, string(content), "error:        quit before the review finished\n")
}
