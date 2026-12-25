package tui

import (
	"errors"
	"path/filepath"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/coffee/styles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPRModelSetSize(t *testing.T) {
	m := newPRModel(nil, 80, 24)
	m.setSize(50, 10)
	assert.Equal(t, 10, lipgloss.Height(m.editor.View()))
}

func TestPRModelInit(t *testing.T) {
	assert.Nil(t, newPRModel(nil, 80, 24).Init())
}

// A description written from a cut diff says so for as long as it is shown,
// in the status line: in the text, it would be copied into the pull request.
func TestPRDescriptionOfCutDiff(t *testing.T) {
	m := &Model{config: config.New("", config.Data{LLMModel: "llama3"}), width: 120, height: 24}

	for _, tt := range []struct {
		cut  *git.DiffCut
		want string
	}{
		{cut: &git.DiffCut{Files: 5, Kept: 2, Setting: "max_prompt_tokens"}, want: "Partial: 2 of 5 files (max_prompt_tokens)"},
		{cut: &git.DiffCut{Files: 5, Kept: 2, Partial: true, Setting: "max_prompt_tokens"}, want: "Partial: 2 of 5 files, 1 in part (max_prompt_tokens)"},
		{cut: &git.DiffCut{Files: 1, Kept: 1, Partial: true, Setting: "max_diff_tokens"}, want: "Partial: 1 of 1 files, 1 in part (max_diff_tokens)"},
		{cut: &git.DiffCut{Setting: "max_diff_tokens"}, want: "Partial: cut diff (max_diff_tokens)"},
		{},
	} {
		_, _ = m.handlePRDataLoaded(prDataLoadedMsg{content: "branch info", cut: tt.cut})
		pr, _ := m.pr.Update(prResponseMsg{message: "A description."})

		view := ansi.Strip(pr.View())
		assert.Contains(t, view, "A description.")
		if tt.want == "" {
			assert.NotContains(t, view, "Partial")
		} else {
			assert.Contains(t, view, tt.want)
		}
	}
}

func newTestPR() prModel {
	m := newPRModel(nil, 80, 24)
	m.setStyles(styles.New(true), true)
	m.setContent("SYS", "DIFF")

	return m
}

func pressPR(m prModel, keys ...tea.KeyPressMsg) prModel {
	for _, k := range keys {
		m, _ = m.Update(k)
	}

	return m
}

func TestPRPromptToggleKeepsEdits(t *testing.T) {
	m, _ := newTestPR().Update(prResponseMsg{message: "desc"})
	m = pressPR(m, keyPress('i'), keyPress('Z'), keyEsc, keyTab)

	view := ansi.Strip(m.View())
	assert.Contains(t, view, "SYS")
	assert.Contains(t, view, "DIFF")
	assert.NotContains(t, view, "desc")

	m = pressPR(m, keyPress('d'), keyPress('d'))
	assert.Equal(t, view, ansi.Strip(m.View()), "the prompt is read-only")

	m = pressPR(m, keyTab)
	assert.Contains(t, ansi.Strip(m.View()), "Zdesc")
}

func TestPRTabInInsertMode(t *testing.T) {
	m, _ := newTestPR().Update(prResponseMsg{message: "desc"})
	m = pressPR(m, keyPress('i'), keyTab)
	assert.False(t, m.showPrompt)
}

// Tab does nothing until there is a description to switch from.
func TestPRTabWithoutDescription(t *testing.T) {
	t.Run("loading", func(t *testing.T) {
		m, _ := pressPR(newTestPR(), keyTab).Update(prResponseMsg{message: "desc"})
		assert.False(t, m.showPrompt)
		assert.Contains(t, ansi.Strip(m.View()), "desc")
	})

	t.Run("error", func(t *testing.T) {
		m, _ := newTestPR().Update(prResponseMsg{error: errors.New("503")})
		assert.False(t, pressPR(m, keyTab).showPrompt)
	})
}

// No editor is on screen while loading or on an error, so keys must not
// edit or save its text.
func TestPRKeysWithoutDescription(t *testing.T) {
	failed, _ := newTestPR().Update(prResponseMsg{error: errors.New("503")})

	for name, m := range map[string]prModel{"loading": newTestPR(), "error": failed} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.md")
			for _, r := range ":w " + path {
				m = pressPR(m, keyPress(r))
			}
			m = pressPR(m, keyEnter)
			assert.NoFileExists(t, path)

			m = pressPR(m, keyPress('i'), keyPress('Z'))
			assert.True(t, m.editor.IsNormalMode())
			assert.True(t, m.editor.IsEmpty())
		})
	}
}

func TestPRUsesRelativeNumberSetting(t *testing.T) {
	cfg := config.New(filepath.Join(t.TempDir(), "config.toml"), config.Data{LLMModel: "llama3"})
	require.NoError(t, cfg.SetRelativeNumber(true))

	m := &Model{config: cfg, width: 80, height: 24}
	_, _ = m.handlePRDataLoaded(prDataLoadedMsg{content: "branch info"})
	assert.True(t, m.pr.editor.GetEditor().GetState().RelativeNumbers)
	assert.True(t, m.pr.promptEditor.GetEditor().GetState().RelativeNumbers)
}
