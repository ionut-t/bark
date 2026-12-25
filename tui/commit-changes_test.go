package tui

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ionut-t/coffee/styles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommitChangesModelSetSize(t *testing.T) {
	m := newCommitChangesModel(nil, "s", "p", false, 80, 24)
	m.setSize(100, 30)
	assert.Equal(t, 100, m.width)
	assert.Equal(t, 30, m.height)
	assert.Equal(t, 96, m.viewport.Width())
	assert.Equal(t, 25, m.viewport.Height())

	m.setSize(40, 6)
	assert.Equal(t, 5, m.viewport.Height(), "the viewport keeps 5 lines")
}

func TestCommitChangesModelHelpers(t *testing.T) {
	m := newCommitChangesModel(nil, "s", "p", true, 80, 24)
	m.setStyles(styles.New(true), true)

	assert.False(t, m.canRetry(), "not while loading (a new model starts loading)")
	m.loading = false
	assert.True(t, m.canRetry())
	m.editor.SetInsertMode()
	assert.False(t, m.canRetry(), "not while editing")

	m.error = errors.New("commit failed")
	got := m.getError()
	assert.Contains(t, got, "Error: commit failed")
	assert.Contains(t, got, "Press r to retry")
}

func TestCommitChangesModelDispatch(t *testing.T) {
	m := newCommitChangesModel(nil, "s", "p", true, 80, 24)
	m.editor.SetContent("feat: x")

	cmd := m.dispatch()
	require.NotNil(t, cmd)
	var found bool
	for _, c := range runCmd(t, cmd).(tea.BatchMsg) {
		if c == nil {
			continue
		}
		if msg, ok := c().(commitChangesMsg); ok {
			assert.Equal(t, commitChangesMsg{message: "feat: x", commitAll: true}, msg)
			found = true
		}
	}
	assert.True(t, found, "dispatch sends the message to commit")
}

func TestListenCommitOutput(t *testing.T) {
	t.Run("a line", func(t *testing.T) {
		out := make(chan string, 1)
		out <- "1 file changed"
		assert.Equal(t, commitOutputMsg{line: "1 file changed"}, listenCommitOutput(out, make(chan error))())
	})

	t.Run("output ends without an error", func(t *testing.T) {
		out, errs := make(chan string), make(chan error)
		close(out)
		close(errs)
		assert.Equal(t, commitStatusMsg{}, listenCommitOutput(out, errs)())
	})

	t.Run("output ends with an error", func(t *testing.T) {
		out, errs := make(chan string), make(chan error, 1)
		close(out)
		errs <- errors.New("nothing to commit")
		assert.Equal(t, commitStatusMsg{error: errors.New("nothing to commit")}, listenCommitOutput(out, errs)())
	})

	t.Run("an error before any output", func(t *testing.T) {
		errs := make(chan error, 1)
		errs <- errors.New("boom")
		assert.Equal(t, commitStatusMsg{error: errors.New("boom")}, listenCommitOutput(make(chan string), errs)())
	})

	t.Run("error channel closed first", func(t *testing.T) {
		errs := make(chan error)
		close(errs)
		assert.Equal(t, commitStatusMsg{}, listenCommitOutput(make(chan string), errs)())
	})
}

func TestCommitChangesModelInit(t *testing.T) {
	assert.Nil(t, newCommitChangesModel(nil, "s", "p", false, 80, 24).Init())
}

var (
	keyCtrlS    = tea.KeyPressMsg{Code: 's', Mod: tea.ModCtrl}
	keyAltEnter = tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}
)

// generatedCommit is the commit view after the model's response.
func generatedCommit(resp commitResponseMsg) commitChangesModel {
	m := newCommitChangesModel(nil, "SYS", "DIFF", false, 80, 24)
	m.setStyles(styles.New(true), true)
	m, _ = m.Update(resp)

	return m
}

func pressCommit(m commitChangesModel, keys ...tea.KeyPressMsg) (commitChangesModel, tea.Cmd) {
	var cmd tea.Cmd
	for _, k := range keys {
		m, cmd = m.Update(k)
	}

	return m, cmd
}

// committed returns the message cmd commits, and fails the test if it
// commits none. A blocked submit returns no command at all, so tests of one
// check for nil instead of waiting for a message that must not come.
func committed(t *testing.T, cmd tea.Cmd) string {
	t.Helper()
	require.NotNil(t, cmd)

	batch, ok := cmd().(tea.BatchMsg)
	require.True(t, ok, "a submit starts the loader and the commit")

	for _, c := range batch {
		if c == nil {
			continue
		}
		if msg, ok := c().(commitChangesMsg); ok {
			return msg.message
		}
	}

	require.Fail(t, "no commit")

	return ""
}

func TestCommitPromptIsNeverCommitted(t *testing.T) {
	for name, submit := range map[string]tea.KeyPressMsg{"ctrl+s": keyCtrlS, "alt+enter": keyAltEnter} {
		t.Run(name, func(t *testing.T) {
			m, cmd := pressCommit(generatedCommit(commitResponseMsg{message: "feat: x"}), keyTab, submit)
			assert.Nil(t, cmd, "nothing is committed from the prompt")
			assert.False(t, m.loading)

			_, cmd = pressCommit(m, keyTab, submit)
			assert.Equal(t, "feat: x", committed(t, cmd))
		})
	}
}

func TestCommitPromptToggleKeepsMessageEdits(t *testing.T) {
	m, _ := pressCommit(generatedCommit(commitResponseMsg{message: "feat: x"}),
		keyPress('i'), keyPress('Z'), keyEsc, keyTab, keyTab)
	assert.Contains(t, ansi.Strip(m.View()), "Zfeat: x")

	_, cmd := pressCommit(m, keyCtrlS)
	assert.Equal(t, "Zfeat: x", committed(t, cmd))
}

func TestCommitPromptToggleShowsSamePrompt(t *testing.T) {
	m, _ := pressCommit(generatedCommit(commitResponseMsg{message: "feat: x"}), keyTab)
	first := ansi.Strip(m.View())
	assert.Contains(t, first, "SYS")
	assert.Contains(t, first, "DIFF")
	assert.NotContains(t, first, "edit prompt")

	m, _ = pressCommit(m, keyTab, keyTab)
	assert.Equal(t, first, ansi.Strip(m.View()))

	m, _ = pressCommit(m, keyPress('i'), keyPress('Z'), keyEsc, keyPress('d'), keyPress('d'))
	assert.Equal(t, first, ansi.Strip(m.View()), "the prompt is read-only")
}

// Tab in insert mode is text, not the toggle.
func TestCommitTabInInsertMode(t *testing.T) {
	m, _ := pressCommit(generatedCommit(commitResponseMsg{message: "feat: x"}), keyPress('i'), keyTab)
	assert.False(t, m.isShowingPrompt)
	assert.NotEqual(t, "feat: x", m.editor.GetCurrentContent())
}

func TestCommitFailedGenerationCommitsNothing(t *testing.T) {
	for name, keys := range map[string][]tea.KeyPressMsg{
		"message": {keyCtrlS},
		"prompt":  {keyTab, keyCtrlS},
	} {
		t.Run(name, func(t *testing.T) {
			m := generatedCommit(commitResponseMsg{error: errors.New("503")})
			for _, k := range keys {
				var cmd tea.Cmd
				m, cmd = pressCommit(m, k)
				assert.Nil(t, cmd)
			}

			assert.False(t, m.isShowingPrompt, "tab does nothing behind the error")
			assert.True(t, m.canRetry())
			assert.Contains(t, m.View(), "503")
		})
	}
}
