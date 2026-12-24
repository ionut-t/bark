package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/coffee/styles"
	editor "github.com/ionut-t/goeditor"
	"github.com/ionut-t/goeditor/core"
)

var viewMargin = lipgloss.NewStyle().Margin(2)

// newEditor builds an editor without letting it ask the terminal for its
// background colour. That query blocks until the terminal answers, and inside
// a running program Bubble Tea may read the answer first, leaving the query
// to time out. The value only picks the editor's default theme, which every
// model replaces in setStyles.
func newEditor(width, height int) editor.Model {
	return editor.New(width, height, editor.WithDarkBackground(true))
}

// inputHelp is the key help under a single-field input.
func inputHelp(s styles.Styles) string {
	key := s.Subtext0.Render
	desc := s.Overlay1.Render

	help := key("enter") + desc(" select")
	help += desc(" • ") + key("esc") + desc(" back")
	help += desc(" • ") + key("ctrl+c") + desc(" quit")

	return help
}

func promptPreview(system, prompt string) string {
	return system + "\n\n---\n\n" + prompt + "\n\n"
}

// saveMessageDuration is how long the editor shows a save's outcome.
const saveMessageDuration = 3 * time.Second

// writeFile is the editors' write function (editor.SetWriteFunc)
func writeFile(filePath *string, content string) (core.WriteJob, error) {
	if filePath == nil || strings.TrimSpace(*filePath) == "" {
		return nil, errors.New("invalid file path")
	}

	if err := os.MkdirAll(filepath.Dir(*filePath), 0o755); err != nil {
		return nil, err
	}

	return nil, os.WriteFile(*filePath, []byte(content), 0o644)
}

func handleSaveMsgSuccess(e *editor.Model, msg editor.SaveMsg) tea.Cmd {
	path := ""
	if msg.Path != nil {
		path = *msg.Path
	}

	return e.DispatchMessage("saved to "+path, saveMessageDuration)
}

func handleEditorError(e *editor.Model, msg editor.ErrorMsg) tea.Cmd {
	if msg.ID == core.ErrFailedToSaveId || msg.ID == core.ErrNoWriteFuncId {
		return e.DispatchError(msg.Error, saveMessageDuration)
	}

	return nil
}

func dispatchNoSearchResultsError(editor *editor.Model) tea.Cmd {
	return editor.DispatchError(errors.New("no search results found"), 2*time.Second)
}

type configErrMsg error

func setRelativeNumberCmd(cfg config.Config, value bool) tea.Cmd {
	return func() tea.Msg {
		if err := cfg.SetRelativeNumber(value); err != nil {
			return configErrMsg(err)
		}

		return nil
	}
}

func createEditorStatusLine(args ...string) func(ctx editor.StatusLineContext) string {
	return func(ctx editor.StatusLineContext) string {
		statusLine := getEditorMode(ctx)
		cursorInfo := getEditorCursorInfo(ctx)

		var info strings.Builder

		for _, arg := range args {
			info.WriteString(" | ")
			info.WriteString(arg)
		}

		infoStr := info.String()
		width := ctx.Width - (lipgloss.Width(cursorInfo) + lipgloss.Width(statusLine) + lipgloss.Width(infoStr))
		gap := strings.Repeat(" ", max(0, width))

		statusLine += ctx.Theme.StatusLineStyle.Render(
			gap + cursorInfo + infoStr,
		)

		return statusLine
	}
}

func getEditorCursorInfo(ctx editor.StatusLineContext) string {
	return fmt.Sprintf("%d:%d", ctx.Cursor.Position.Row+1, ctx.Cursor.Position.Col+1)
}

func getEditorMode(ctx editor.StatusLineContext) string {
	switch ctx.State.Mode {
	case core.NormalMode:
		return ctx.Theme.NormalModeStyle.Render(" NORMAL ")
	case core.InsertMode:
		return ctx.Theme.InsertModeStyle.Render(" INSERT ")
	case core.VisualMode:
		return ctx.Theme.VisualModeStyle.Render(" VISUAL ")
	case core.VisualLineMode:
		return ctx.Theme.VisualModeStyle.Render(" VISUAL LINE ")
	case core.CommandMode:
		return ctx.Theme.CommandModeStyle.Render(" COMMAND ")
	case core.SearchMode:
		return ctx.Theme.SearchModeStyle.Render(" SEARCH ")
	default:
		return ""
	}
}

// dispatchTruncatedWarning warns that the model stopped at its output limit,
// so what it wrote may be cut off.
func dispatchTruncatedWarning(e *editor.Model, what string) tea.Cmd {
	return e.DispatchError(fmt.Errorf("the model reached its output limit; the %s may be cut off", what), 10*time.Second)
}
