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

// gluedFencePattern matches a line that ends with a +``` or -``` the model
// should have put on its own line.
var gluedFencePattern = regexp.MustCompile("^(.*?.)([+-]```\\S*)\\s*$")

// NormaliseCodeFences removes the leading spaces from code fences, and from
// added and removed lines in diff blocks. It also moves a +``` or -``` that
// ends a line to its own line. Code in any other block is never changed: there
// a leading + or - is code, such as a YAML list item, and a fence shorter than
// the block's own is literal text.
//
// Tilde fences are not supported: Bark writes only backtick fences and asks
// models for the same.
func NormaliseCodeFences(content string) string {
	var lines []string

	openLen := 0 // backticks in the open block's fence, 0 outside a block
	inDiff := false

	for line := range strings.SplitSeq(content, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		fenceLen, info := parseFence(trimmed)

		switch {
		case openLen == 0 && fenceLen > 0:
			openLen = fenceLen
			inDiff = isDiff(info)
			lines = append(lines, trimmed)

			continue

		case openLen > 0 && fenceLen >= openLen && info == "":
			openLen = 0
			inDiff = false
			lines = append(lines, trimmed)

			continue

		case openLen > 0 && !inDiff:
			lines = append(lines, line)

			continue
		}

		if inDiff && (strings.HasPrefix(trimmed, "+") || strings.HasPrefix(trimmed, "-")) {
			line = trimmed
		}

		if m := gluedFencePattern.FindStringSubmatch(line); m != nil {
			lines = append(lines, m[1], m[2])
		} else {
			lines = append(lines, line)
		}
	}

	return strings.Join(lines, "\n")
}

// parseFence returns the number of backticks in the code fence that line is,
// and the text after them. The number is 0 if line is not a fence, such as
// inline code in triple backticks.
func parseFence(line string) (int, string) {
	info := strings.TrimLeft(line, "`")
	n := len(line) - len(info)

	if n < 3 || strings.Contains(info, "`") {
		return 0, ""
	}

	return n, strings.TrimSpace(info)
}

// isDiff reports whether a code fence's info string names diff as its language.
func isDiff(info string) bool {
	words := strings.Fields(info)

	return len(words) > 0 && words[0] == "diff"
}

// RemoveCodeFences strips the backtick fences from message and keeps the code
// inside them.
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

// OpenInEditorCmd returns the command that opens path in editor, without
// running it. editor may include arguments, such as "code --wait".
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

// GetInstructions returns the content of a .bark/ override file, or what
// fallback returns if the file does not exist or is empty. fallback is called
// only then, as it may read a file.
func GetInstructions(path string, fallback func() string) (string, error) {
	override, err := ReadLocalOverride(path)
	if err != nil {
		return "", err
	}

	if override != "" {
		return override, nil
	}

	return fallback(), nil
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
