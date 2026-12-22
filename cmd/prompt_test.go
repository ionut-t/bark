package cmd

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPromptFlagErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"--with-description", "--changes"}, want: "--with-description requires --pr"},
		{args: []string{"--staged", "--changes"}, want: "none of the others can be"},
		{args: []string{"main"}, want: "it takes no arguments"},
		{args: []string{"--model", "x"}, want: "unknown flag: --model"},
		{args: []string{"--max-diff-tokens", "9"}, want: "unknown flag: --max-diff-tokens"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()

			cmd := promptCmd(staticConfig(config.New("", config.Data{})))
			cmd.SetArgs(tt.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			assert.ErrorContains(t, cmd.Execute(), tt.want)
		})
	}
}

// A wrong flag is reported before anything is made on disk.
func TestPromptFlagErrorMakesNoConfigDir(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	for _, dir := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
		t.Setenv(dir, filepath.Join(root, dir))
	}

	cmd := promptCmd(staticConfig(config.New("", config.Data{})))
	cmd.SetArgs([]string{"--with-description", "--changes"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	require.Error(t, cmd.Execute())

	made, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, made)
}

// Each source flag prints the change it names, and only that one.
func TestPromptSourceFlags(t *testing.T) {
	isolateDirs(t)
	gittest.IsolateConfig(t)
	t.Chdir(t.TempDir())

	gitRun := func(args ...string) {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	write := func(name, content string) {
		require.NoError(t, os.WriteFile(name, []byte(content), 0o644))
	}

	gitRun("init", "-b", "main")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	write("a.txt", "base\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "init")

	gitRun("checkout", "-b", "feature")
	for _, name := range []string{"first", "second"} {
		write(name+".txt", name+" commit\n")
		gitRun("add", ".")
		gitRun("commit", "-m", name)
	}

	write("staged.txt", "staged edit\n")
	gitRun("add", ".")
	write("a.txt", "base\nunstaged edit\n")

	lines := []string{"+first commit", "+second commit", "+staged edit", "+unstaged edit"}
	tests := []struct {
		args []string
		want []string
	}{
		{args: []string{"--changes"}, want: []string{"+staged edit", "+unstaged edit"}},
		{args: []string{"--staged"}, want: []string{"+staged edit"}},
		{args: []string{"--branch", "main"}, want: []string{"+first commit", "+second commit"}},
		{args: []string{"--hash", "HEAD"}, want: []string{"+second commit"}},
		{args: []string{"--hash", "HEAD~1"}, want: []string{"+first commit"}},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			var out, log bytes.Buffer
			cmd := promptCmd(staticConfig(config.New("", config.Data{})))
			cmd.SetArgs(tt.args)
			cmd.SetOut(&out)
			cmd.SetErr(&log)
			require.NoError(t, cmd.Execute(), log.String())

			var got []string
			for _, line := range lines {
				if strings.Contains(out.String(), line) {
					got = append(got, line)
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}
