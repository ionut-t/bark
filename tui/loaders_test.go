package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/instructions"
	"github.com/ionut-t/bark/v2/internal/prompt"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/internal/tokens"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoaders(t *testing.T) {
	storage := t.TempDir()
	require.NoError(t, reviewers.Config(storage, false))
	require.NoError(t, instructions.Config(storage, false))

	t.Run("reviewers", func(t *testing.T) {
		t.Chdir(t.TempDir())
		msg := loadReviewersCmd(storage, true)().(reviewersLoadedMsg)
		require.NoError(t, msg.reviewersErr)
		assert.NotEmpty(t, msg.reviewers)
		assert.Error(t, msg.fileErr, "no .bark/reviewer.md")
		assert.Nil(t, msg.fileReviewer)

		require.NoError(t, os.MkdirAll(".bark", 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(".bark", "reviewer.md"), []byte("Repo persona."), 0o644))
		msg = loadReviewersCmd(storage, true)().(reviewersLoadedMsg)
		require.NoError(t, msg.fileErr)
		assert.Equal(t, "Repo persona.", msg.fileReviewer.Prompt)

		// Not for a pull request in another repository.
		msg = loadReviewersCmd(storage, false)().(reviewersLoadedMsg)
		require.NoError(t, msg.reviewersErr)
		assert.ErrorIs(t, msg.fileErr, os.ErrNotExist)
		assert.Nil(t, msg.fileReviewer)
	})

	// From a subdirectory of a repository, the .bark files at its root are
	// found.
	t.Run(".bark files from a subdirectory", func(t *testing.T) {
		gittest.IsolateConfig(t)

		root := t.TempDir()
		t.Chdir(root)
		gitRun(t, root, "init", "-q")
		require.NoError(t, os.MkdirAll(".bark", 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(".bark", "reviewer.md"), []byte("Repo persona."), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(".bark", "review.md"), []byte("Repo rules."), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(".bark", "commit.md"), []byte("Repo commit rules."), 0o644))
		require.NoError(t, os.MkdirAll(filepath.Join("internal", "pkg"), 0o755))
		t.Chdir(filepath.Join(root, "internal", "pkg"))

		msg := loadReviewersCmd(storage, true)().(reviewersLoadedMsg)
		require.NoError(t, msg.fileErr)
		assert.Equal(t, "Repo persona.", msg.fileReviewer.Prompt)

		review := loadReviewInstructionsCmd(storage, true)().(reviewInstructionsLoadedMsg)
		require.NoError(t, review.overrideErr)
		assert.Equal(t, "Repo rules.", review.override)

		commit := loadCommitDataCmd(func() string { return "fallback" }, true)().(commitDataLoadedMsg)
		require.NoError(t, commit.err)
		assert.Equal(t, "Repo commit rules.", commit.instructions)
	})

	t.Run("instructions", func(t *testing.T) {
		t.Chdir(t.TempDir())
		msg := loadReviewInstructionsCmd(storage, true)().(reviewInstructionsLoadedMsg)
		require.NoError(t, msg.instructionsErr)
		assert.NotEmpty(t, msg.instructions)
		require.NoError(t, msg.overrideErr)
		assert.Empty(t, msg.override)

		require.NoError(t, os.MkdirAll(".bark", 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(".bark", "review.md"), []byte("Repo rules."), 0o644))
		msg = loadReviewInstructionsCmd(storage, true)().(reviewInstructionsLoadedMsg)
		assert.Equal(t, "Repo rules.", msg.override)

		msg = loadReviewInstructionsCmd(storage, false)().(reviewInstructionsLoadedMsg)
		require.NoError(t, msg.overrideErr)
		assert.Empty(t, msg.override, "not for a pull request in another repository")
		assert.NotEmpty(t, msg.instructions)
	})

	t.Run("missing storage", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")
		assert.Error(t, loadReviewersCmd(missing, true)().(reviewersLoadedMsg).reviewersErr)
		assert.Error(t, loadReviewInstructionsCmd(missing, true)().(reviewInstructionsLoadedMsg).instructionsErr)
	})

	t.Run("commits outside a repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		msg := loadCommitsCmd(5)().(commitsLoadedMsg)
		assert.Error(t, msg.err)
		assert.Empty(t, msg.commits)
	})
}

// The TUI holds a review to max_prompt_tokens as the CLI does.
func TestLoadReviewDiffMaxPromptTokens(t *testing.T) {
	gittest.IsolateConfig(t)
	t.Chdir(t.TempDir())
	out, err := exec.Command("git", "init").CombinedOutput()
	require.NoError(t, err, string(out))
	require.NoError(t, os.WriteFile("a.go", []byte("package a\n"+strings.Repeat("// a line of code\n", 400)), 0o644))

	cfg := config.New("", config.Data{StructuredFindings: true, CheckFindings: true, MaxPromptTokens: 5000})
	app := &Model{config: cfg, width: 80, height: 40}
	app.selectedReviewer = &reviewers.Reviewer{Name: "Spock", Prompt: "You are Spock."}

	load := func() reviewDiffLoadedMsg {
		msg, ok := loadReviewDiffCmd(app.reviewDiffParams("Be brief."))().(reviewDiffLoadedMsg)
		require.True(t, ok)
		return msg
	}

	msg := load()
	require.NoError(t, msg.err)
	require.NotNil(t, msg.reviewDiff.Cut)
	assert.Equal(t, "max_prompt_tokens", msg.reviewDiff.Cut.Setting)
	assert.Equal(t, msg.reviewDiff.Diff, msg.diff)

	_, _ = app.handleReviewDiffLoaded(msg)
	size := len(app.review.system) + len(app.review.prompt)
	assert.LessOrEqual(t, size, tokens.Bytes(5000))
	assert.Greater(t, size, tokens.Bytes(4900), "the diff takes what is left")

	cfg.OverrideMaxPromptTokens(20)
	msg = load()
	require.Error(t, msg.err)
	assert.Contains(t, msg.err.Error(), "leaves no room for the diff")
}

func TestLoadPRDataMaxPromptTokens(t *testing.T) {
	gittest.IsolateConfig(t)
	t.Chdir(t.TempDir())
	run := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	run("init", "-b", "main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	run("commit", "--allow-empty", "-m", "init")
	run("checkout", "-b", "feature")
	require.NoError(t, os.WriteFile("a.go", []byte("package a\n"+strings.Repeat("// a line of code\n", 400)), 0o644))
	run("add", ".")
	run("commit", "-m", "feature")

	m := &Model{
		config:            config.New("", config.Data{MaxPromptTokens: 1500}),
		instructionValues: []string{"Be brief."},
		branch:            "main",
	}
	msg, ok := loadPRDataCmd(m.prDataParams())().(prDataLoadedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	assert.Contains(t, msg.content, "... (truncated)")
	assert.LessOrEqual(t, len(prompt.FormatPRSystem(msg.instructions))+len(msg.content), tokens.Bytes(1500))
	require.NotNil(t, msg.cut)
	assert.Equal(t, "max_prompt_tokens", msg.cut.Setting)

	m.config.OverrideMaxPromptTokens(0)
	msg, ok = loadPRDataCmd(m.prDataParams())().(prDataLoadedMsg)
	require.True(t, ok)
	assert.Nil(t, msg.cut)
}

// From a subdirectory of a repository, the PR instructions at its root are
// found and the branch still loads.
func TestLoadPRDataFromSubdirectory(t *testing.T) {
	gittest.IsolateConfig(t)

	root := t.TempDir()
	gitRun(t, root, "init", "-q", "-b", "main")
	require.NoError(t, os.Mkdir(filepath.Join(root, ".bark"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".bark", "pr.md"), []byte("Repo PR rules."), 0o644))
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "init")

	sub := filepath.Join(root, "sub")
	gitRun(t, root, "checkout", "-q", "-b", "feature")
	require.NoError(t, os.Mkdir(sub, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sub, "a.go"), []byte("package a\n"), 0o644))
	gitRun(t, root, "add", ".")
	gitRun(t, root, "commit", "-q", "-m", "feature")
	t.Chdir(sub)

	m := &Model{config: config.New("", config.Data{}), branch: "main"}
	msg, ok := loadPRDataCmd(m.prDataParams())().(prDataLoadedMsg)
	require.True(t, ok)
	require.NoError(t, msg.err)
	assert.Equal(t, "Repo PR rules.", msg.instructions)
	assert.Contains(t, msg.content, "+package a")
}
