package tui

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/stretchr/testify/assert"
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
		assert.Equal(t, "A description.", pr.response)
		if tt.want == "" {
			assert.NotContains(t, view, "Partial")
		} else {
			assert.Contains(t, view, tt.want)
		}
	}
}
