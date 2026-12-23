package utils

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

var codeFenceEndPattern = regexp.MustCompile("(?m)([^\\n])(\\+```|-```)([^\\n\\s]*)\\s*$")

// NormaliseCodeFences removes the leading spaces from code fences, and from
// added and removed lines in diff blocks. In any other block a leading + or -
// is code, such as a YAML list item, so its indentation stays.
func NormaliseCodeFences(content string) string {
	// Put a +``` or -``` that ends a line on its own line.
	content = codeFenceEndPattern.ReplaceAllString(content, "$1\n$2$3")

	lines := strings.Split(content, "\n")
	inCodeBlock := false
	inDiff := false

	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")

		if strings.HasPrefix(trimmed, "```") {
			lines[i] = trimmed
			inCodeBlock = !inCodeBlock
			inDiff = inCodeBlock && isDiffFence(trimmed)

			continue
		}

		if inDiff && (strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "-")) {
			lines[i] = trimmed
		}
	}

	return strings.Join(lines, "\n")
}

// isDiffFence reports whether an opening code fence names diff as its language.
func isDiffFence(fence string) bool {
	info := strings.Fields(strings.TrimLeft(fence, "`"))

	return len(info) > 0 && info[0] == "diff"
}

// RemoveCodeFences removes markdown code fences from a given message string.
func RemoveCodeFences(message string) string {
	if message == "" {
		return ""
	}

	codeBlockRegex := regexp.MustCompile("(?s)```[a-z]*\n?(.*?)```")
	message = codeBlockRegex.ReplaceAllString(message, "$1")

	return strings.TrimSpace(message)
}

// OpenEditor opens path in editor, attached to the terminal.
func OpenEditor(editor, path string) error {
	cmd, err := OpenInEditorCmd(editor, path)
	if err != nil {
		return err
	}

	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		return err
	}

	return nil
}

// OpenInEditorCmd returns an exec.Cmd configured to open the specified file in the user's preferred text editor.
func OpenInEditorCmd(editor, path string) (*exec.Cmd, error) {
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		return nil, fmt.Errorf("editor is not configured")
	}

	cmd := exec.Command(parts[0], append(parts[1:], path)...)

	return cmd, nil
}

// ReadLocalOverride reads the content of a .bark/ override file.
// Returns ("", nil) if the file does not exist or is empty — use the fallback.
// Returns ("", err) for any other I/O error — the caller should surface this to the user.
func ReadLocalOverride(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("could not read %s: %w", path, err)
	}
	if len(content) == 0 {
		return "", nil
	}
	return string(content), nil
}

// GetInstructions returns the content of a .bark/ override file, or fallback if the file does not exist or is empty.
func GetInstructions(path, fallback string) (string, error) {
	override, err := ReadLocalOverride(path)
	if err != nil {
		return "", err
	}

	if override != "" {
		return override, nil
	}

	return fallback, nil
}

func DispatchMsg(msg tea.Msg) tea.Cmd {
	return func() tea.Msg {
		return msg
	}
}

type ClearMsg struct{}

func DispatchClearMsg(duration time.Duration) tea.Cmd {
	return tea.Tick(duration, func(t time.Time) tea.Msg {
		return ClearMsg{}
	})
}
