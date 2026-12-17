package cmd

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/plain"
	"github.com/ionut-t/bark/v2/tui"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPickPreferredReviewer(t *testing.T) {
	t.Parallel()

	assert.Empty(t, pickPreferredReviewer(nil, func(int) int { panic("not called") }))

	names := []string{"Yoda", "Linus", "Bob"}
	for i, want := range names {
		got := pickPreferredReviewer(names, func(n int) int {
			assert.Equal(t, len(names), n, "every name can be picked")
			return i
		})
		assert.Equal(t, want, got)
	}
}

// The review action and Bark's own workflow read the reviewer's name from
// Bark's messages for the heading of their comment and their "Reviewed by"
// label, so they must match the line Bark prints.
func TestReviewActionReadsReviewer(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"../.github/actions/bark-review/action.yaml",
		"../.github/workflows/bark.yaml",
	} {
		script, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(script), "REVIEWER_PREFIX='"+plain.ReviewerPrefix+"'", path)
		assert.Contains(t, string(script), `HEADING="$HEADING · $REVIEWER"`, path)
		// The footer Bark gives a review it posts itself (prreview.Footer).
		assert.Contains(t, string(script), `FOOTER=$'\n\n'"<sub>Reviewed with $MODEL</sub>"`, path)
	}
}

// The review action may run a Bark from before it printed the reviewer's
// name (a pinned bark-version): it then reads the reviewer Bark picked
// from preferred_reviewers from the line that Bark printed.
func TestReviewActionReadsPickedReviewer(t *testing.T) {
	t.Parallel()

	script, err := os.ReadFile("../.github/actions/bark-review/action.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(script), "PICKED_PREFIX='"+pickedReviewerPrefix+"'")
	// A Bark that names no reviewer because it read one from a file says so.
	assert.Contains(t, string(script), "REVIEWER_FILE_PREFIX='"+plain.ReviewerFilePrefix+"'")
	assert.Contains(t, string(script), "reviewer-label-name.sh")
}

// The repository's reviewer, which beats the preferred reviewers, is found
// at the repository's root from a subdirectory too.
func TestRepoReviewerExists(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, exec.Command("git", "init", "-q").Run())
	sub := filepath.Join(root, "internal", "pkg")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	t.Chdir(sub)

	assert.False(t, repoReviewerExists(context.Background()), "no reviewer file")

	require.NoError(t, os.MkdirAll(filepath.Join(root, ".bark"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".bark", "reviewer.md"), []byte("Repo persona."), 0o644))
	assert.True(t, repoReviewerExists(context.Background()))
}

// --format takes text or json, and rejects anything else before doing any
// work; json can't be streamed.
func TestReviewFormatFlag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"--format", "sarif"}, want: `unknown --format "sarif": use text or json`},
		{args: []string{"--format", "json", "--stream"}, want: "can't be streamed"},
		{args: []string{"--format", "json", "--dry-run"}, want: "no JSON output"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()

			cmd := reviewCmd(staticConfig(config.New("", config.Data{})))
			cmd.SetArgs(tt.args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			assert.ErrorContains(t, cmd.Execute(), tt.want)
		})
	}
}

// A plain review has no menu to ask what to review, so it needs a source
// flag or a piped diff instead of quietly reviewing the uncommitted
// changes. --commit picks a commit in the TUI, so it isn't one.
func TestPlainSourceError(t *testing.T) {
	t.Parallel()

	diff := "diff --git a/a.go b/a.go\n"
	tests := []struct {
		name   string
		commit bool
		source bool
		stdin  *string
		want   string
	}{
		{name: "source flag", source: true},
		{name: "piped diff", stdin: &diff},
		{name: "nothing", want: "say what to review: -c (uncommitted changes), -s (staged), -b <branch>, --hash <commit> or --pr <number>, or pipe a diff"},
		{name: "commit picker", commit: true, source: true, want: "--commit picks a commit in the TUI; to review one in plain mode, pass --hash <commit>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := plainSourceError(tt.commit, tt.source, tt.stdin)
			if tt.want == "" {
				assert.NoError(t, err)
			} else {
				assert.EqualError(t, err, tt.want)
			}
		})
	}
}

// Each source flag starts the TUI on its review option; --hash on the
// commit one, as if --commit had picked it, not on the options to pick.
func TestTUIReviewOption(t *testing.T) {
	t.Parallel()

	assert.Equal(t, tui.ReviewOptionNone, tuiReviewOption(false, false, false, "", "", ""))
	assert.Equal(t, tui.ReviewOptionCurrentChanges, tuiReviewOption(true, false, false, "", "", ""))
	assert.Equal(t, tui.ReviewOptionStagedChanges, tuiReviewOption(false, true, false, "", "", ""))
	assert.Equal(t, tui.ReviewOptionCommit, tuiReviewOption(false, false, true, "", "", ""))
	assert.Equal(t, tui.ReviewOptionCommit, tuiReviewOption(false, false, false, "abc1234", "", ""))
	assert.Equal(t, tui.ReviewOptionBranch, tuiReviewOption(false, false, false, "", "main", ""))
	assert.Equal(t, tui.ReviewPR, tuiReviewOption(false, false, false, "", "", "7"))
}

// --hash is resolved before the review starts, so a hash that names no
// commit fails the command, which the TUI's exit status can't do, and the
// review reads the commit it names, not a range.
func TestHashCommit(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	head, err := exec.Command("git", "rev-parse", "HEAD").Output()
	require.NoError(t, err)

	commit, err := hashCommit(t.Context(), "")
	require.NoError(t, err)
	assert.Nil(t, commit, "no --hash")

	commit, err = hashCommit(t.Context(), string(head[:7]))
	require.NoError(t, err)
	require.NotNil(t, commit)
	assert.Equal(t, strings.TrimSpace(string(head)), commit.Hash)

	_, err = hashCommit(t.Context(), "no-such-commit")
	assert.EqualError(t, err, "--hash: no-such-commit is not a commit")
}

// A pull request in another repository is reviewed with the user's own
// config, not the checked-out repository's .bark/config.toml.
func TestUseOwnConfigForOtherRepository(t *testing.T) {
	t.Chdir(t.TempDir())
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	repoConfig := func() config.Config {
		cfg := config.New("", config.Data{})
		cfg.ApplyRepo(".bark/config.toml", config.RepoData{PreferredReviewers: &[]string{"linus"}})
		return cfg
	}

	cfg := repoConfig()
	assert.False(t, useOwnConfigForOtherRepository(t.Context(), cfg, "7"))
	assert.Equal(t, []string{"linus"}, cfg.GetPreferredReviewers(), "the current repository's pull request")

	cfg = repoConfig()
	assert.True(t, useOwnConfigForOtherRepository(t.Context(), cfg, "https://github.com/other/repo/pull/7"))
	assert.Empty(t, cfg.GetPreferredReviewers())
}

// A stray word, such as a flag name missing its "--", must stop the review
// before the config is loaded, so nothing reaches git or the model, and
// must not leave the flag it was meant to be at its default.
func TestReviewRejectsStrayArguments(t *testing.T) {
	t.Parallel()

	tests := []struct {
		args []string
		want string
	}{
		{
			args: []string{"review", "--pr", "2", "--comment", "--approve", "approve-below", "critical"},
			want: `unexpected argument "approve-below" for "bark review": did you mean --approve-below?`,
		},
		{
			args: []string{"review", "--changes", "main"},
			want: `unexpected argument "main" for "bark review": it takes no arguments`,
		},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()

			loaded := false
			_, err := runRootCmd(t, func(string) (config.Config, error) {
				loaded = true
				return config.New("", config.Data{}), nil
			}, tt.args...)

			require.EqualError(t, err, tt.want)
			assert.False(t, loaded, "config loaded before the arguments were checked")
		})
	}
}
