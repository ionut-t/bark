package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/plain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// staticConfig returns a configFunc for commands built on their own, without
// the root command that loads the config.
func staticConfig(cfg config.Config) configFunc {
	return func() config.Config { return cfg }
}

// runRootCmd runs `bark <args>` with load as the config loader and returns
// the path load was called with.
func runRootCmd(t *testing.T, load configLoader, args ...string) (string, error) {
	t.Helper()

	var gotPath string
	cmd := newRootCmd(func(path string) (config.Config, error) {
		gotPath = path
		return load(path)
	})
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	return gotPath, cmd.Execute()
}

func TestRootCmd_ConfigFlagLoadsGivenFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args func(path string) []string
	}{
		{name: "before the subcommand", args: func(p string) []string { return []string{"--config", p, "config", "-m", "flag-model"} }},
		{name: "after the subcommand", args: func(p string) []string { return []string{"config", "--config", p, "-m", "flag-model"} }},
		{name: "with =", args: func(p string) []string { return []string{"config", "--config=" + p, "-m", "flag-model"} }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "custom.toml")
			require.NoError(t, os.WriteFile(path, []byte("editor = 'true'\nllm_model = 'old-model'\n"), 0o644))

			gotPath, err := runRootCmd(t, loadConfigFrom, tt.args(path)...)
			require.NoError(t, err)

			assert.Equal(t, path, gotPath)
			assert.Equal(t, "flag-model", readSavedConfig(t, path).LLMModel)
		})
	}
}

func TestRootCmd_NoConfigFlagLoadsDefault(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "default.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'true'\n"), 0o644))

	// The real loader maps "" to $HOME/.bark/.config.toml; stand in for it
	// so the test doesn't touch HOME.
	gotPath, err := runRootCmd(t, func(p string) (config.Config, error) {
		require.Empty(t, p)
		return loadConfig(path)
	}, "config", "-m", "flag-model")
	require.NoError(t, err)

	assert.Empty(t, gotPath)
	assert.Equal(t, "flag-model", readSavedConfig(t, path).LLMModel)
}

func TestRootCmd_LoadErrorStopsTheCommand(t *testing.T) {
	t.Parallel()

	errLoad := errors.New("load failed")
	ran := false

	_, err := runRootCmd(t, func(string) (config.Config, error) {
		ran = true
		return nil, errLoad
	}, "config", "-m", "flag-model")

	assert.True(t, ran)
	assert.ErrorIs(t, err, errLoad)
}

func TestRootCmd_ConfigFlagIsInheritedBySubcommands(t *testing.T) {
	t.Parallel()

	root := newRootCmd(loadConfigFrom)
	require.NotEmpty(t, root.Commands())

	// Not parallel: cobra merges inherited flags into the shared command tree
	// on lookup, so concurrent lookups race.
	for _, sub := range root.Commands() {
		t.Run(sub.Name(), func(t *testing.T) {
			flag := sub.InheritedFlags().Lookup(configFlag)
			require.NotNil(t, flag, "--config must be accepted by %q", sub.Name())
		})
	}
}

func TestPlainFlag_OnlyOnCommandsThatReadIt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		command   string
		wantPlain bool
	}{
		{command: "review", wantPlain: true},
		{command: "commit", wantPlain: true},
		{command: "pr", wantPlain: true},
		// The root command opens the TUI and never reads --plain.
		{command: "", wantPlain: false},
		{command: "config", wantPlain: false},
		{command: "reset", wantPlain: false},
		{command: "add", wantPlain: false},
		{command: "delete", wantPlain: false},
		{command: "edit", wantPlain: false},
		{command: "actions", wantPlain: false},
		{command: "prices", wantPlain: false},
		// It only ever prints.
		{command: "prompt", wantPlain: false},
	}

	for _, tt := range tests {
		name := tt.command
		if name == "" {
			name = "root"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := newRootCmd(loadConfig)
			cmd := root
			if tt.command != "" {
				var err error
				cmd, _, err = root.Find([]string{tt.command})
				require.NoError(t, err)
				require.Equal(t, tt.command, cmd.Name())
			}

			// ParseFlags merges inherited persistent flags, as Execute does.
			err := cmd.ParseFlags([]string{"--plain"})
			if !tt.wantPlain {
				require.ErrorContains(t, err, "unknown flag: --plain")
				assert.NotContains(t, cmd.UsageString(), "--plain")
				return
			}

			require.NoError(t, err)
			plain, err := cmd.Flags().GetBool(plainFlag)
			require.NoError(t, err)
			assert.True(t, plain)
			assert.Contains(t, cmd.UsageString(), "--plain")
		})
	}
}

// The version banner is coloured for the terminal's background, which takes a
// terminal query that can stall for seconds. Only --version may pay for it.
func TestRootCmd_VersionBannerIsRenderedOnDemand(t *testing.T) {
	t.Parallel()

	load := func(string) (config.Config, error) { return config.New("", config.Data{}), nil }

	cmd := newRootCmd(load)
	assert.NotContains(t, cmd.VersionTemplate(), "Release date",
		"building the command tree must not render the banner")

	var out strings.Builder
	cmd.Version = "test"
	cmd.SetArgs([]string{"--version"})
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)

	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), "Version")
}

// Commit and release date are only known for builds that record them, so the
// banner leaves out the rows it can't fill.
func TestWriteVersionLine_SkipsUnknownValues(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	writeVersionLine(&b, "Commit", "unknown")
	writeVersionLine(&b, "Release date", "")
	assert.Empty(t, b.String())

	writeVersionLine(&b, "Commit", "abc1234")
	assert.Equal(t, "  Commit         abc1234\n", b.String())
}

// A review that fails --fail-on exits 3, so CI can tell it from Bark
// failing (1).
func TestExitCode(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 0, ExitCode(nil))
	assert.Equal(t, 1, ExitCode(errors.New("boom")))
	assert.Equal(t, 3, ExitCode(&plain.FailOnError{Threshold: findings.High}))
	assert.Equal(t, 3, ExitCode(fmt.Errorf("wrapped: %w", &plain.FailOnError{Threshold: findings.High})))
}

// Every command that takes no positional arguments must refuse a stray one
// before loading the config, rather than run as if it weren't there. add,
// delete and edit take a name, so they are left out.
func TestCommandsRejectStrayArguments(t *testing.T) {
	t.Parallel()

	takesName := map[string]bool{"add": true, "delete": true, "edit": true}
	root := newRootCmd(func(string) (config.Config, error) {
		return config.New("", config.Data{}), nil
	})
	for _, sub := range root.Commands() {
		name := sub.Name()
		if takesName[name] {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			loaded := false
			_, err := runRootCmd(t, func(string) (config.Config, error) {
				loaded = true
				return config.New("", config.Data{}), nil
			}, name, "stray")

			require.EqualError(t, err, `unexpected argument "stray" for "bark `+name+`": it takes no arguments`)
			assert.False(t, loaded, "config loaded before the arguments were checked")
		})
	}
}
