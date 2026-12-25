package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/instructions"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/coffee/styles"
	editor "github.com/ionut-t/goeditor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An empty diff has nothing to review, so the TUI must say why instead of
// sending the model a prompt without a diff.
func TestReviewDiffLoadedEmptyDiff(t *testing.T) {
	ignored := []string{"CHANGELOG.md"}
	tests := []struct {
		name    string
		setup   func(m *Model)
		ignored []string
		want    string
	}{
		{name: "no uncommitted changes", want: "No uncommitted changes to review."},
		{
			name: "no staged changes", setup: func(m *Model) { m.stagedOnly = true },
			want: "No staged changes to review.",
		},
		{
			name: "branch without new commits", setup: func(m *Model) { m.branch = "main" },
			want: "No changes since main to review.",
		},
		{name: "empty commit", setup: func(m *Model) {
			m.selectCommit = true
			m.selectedCommit = &git.Commit{Hash: "abc1234def5678"}
		}, want: "Commit abc1234 has no changes to review."},
		{
			name: "empty pull request", setup: func(m *Model) { m.prNumber = "42" },
			want: "Pull request #42 has no changes to review.",
		},
		{
			name: "only ignored uncommitted changes", ignored: ignored,
			want: "The uncommitted changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to review.",
		},
		{
			name: "only ignored staged changes", setup: func(m *Model) { m.stagedOnly = true }, ignored: ignored,
			want: "The staged changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to review.",
		},
		{
			name: "only ignored branch changes", setup: func(m *Model) { m.branch = "main" }, ignored: ignored,
			want: "The commits since main change only files Bark ignores (CHANGELOG.md), so there's nothing to review.",
		},
		{
			name: "only ignored commit changes", setup: func(m *Model) {
				m.selectCommit = true
				m.selectedCommit = &git.Commit{Hash: "abc1234def5678"}
			}, ignored: ignored,
			want: "Commit abc1234 changes only files Bark ignores (CHANGELOG.md), so there's nothing to review.",
		},
		{
			name: "only ignored pull request changes", setup: func(m *Model) { m.prNumber = "42" },
			ignored: []string{"a.lock", "b.lock", "c.lock", "d.lock"},
			want:    "Pull request #42 changes only files Bark ignores (a.lock, b.lock, c.lock and 1 more), so there's nothing to review.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &Model{
				config:           config.New("", config.Data{}),
				width:            200,
				height:           24,
				currentView:      viewInstructions,
				selectedReviewer: &reviewers.Reviewer{Name: "Spock"},
			}
			if tt.setup != nil {
				tt.setup(m)
			}
			_, _ = m.handleSelectedInstruction("")

			_, cmd := m.handleReviewDiffLoaded(reviewDiffLoadedMsg{reviewDiff: git.ReviewDiff{Ignored: tt.ignored}})

			assert.Nil(t, cmd, "nothing to review must not call the model")
			assert.Equal(t, viewInstructions, m.currentView)
			assert.False(t, m.preparing)
			view := m.createView()
			assert.Contains(t, view, tt.want)
			assert.Contains(t, view, "Press Esc to go back, or ctrl+c to exit.")
		})
	}
}

// A commit whose changes are all in files Bark ignores has nothing to send
// the model, but "No changes to commit." would be wrong: the TUI must say
// the changes are ignored, as a review does.
func TestCommitIgnoredOnlyChanges(t *testing.T) {
	tests := []struct {
		name      string
		commitAll bool
		stage     bool
		want      string
	}{
		{
			name: "staged", stage: true,
			want: "The staged changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to write a commit message for.",
		},
		{
			name: "all", commitAll: true,
			want: "The uncommitted changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to write a commit message for.",
		},
		{name: "nothing staged", want: "No changes to commit."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gittest.IsolateConfig(t)

			dir := t.TempDir()
			t.Chdir(dir)
			gitRun(t, dir, "init", "-q", "-b", "main")
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".barkignore"), []byte("CHANGELOG.md\n"), 0o644))
			gitRun(t, dir, "add", ".")
			gitRun(t, dir, "commit", "-q", "-m", "init")
			require.NoError(t, os.WriteFile(filepath.Join(dir, "CHANGELOG.md"), []byte("# 1.0\n"), 0o644))
			if tt.stage {
				gitRun(t, dir, "add", "CHANGELOG.md")
			}

			m := &Model{config: config.New("", config.Data{}), width: 200, height: 24, selectedTask: TaskCommit}
			_, cmd := m.handleCommitMessage(tt.commitAll)
			msg, ok := findMsg[commitDataLoadedMsg](cmdMsgs(t, cmd))
			require.True(t, ok)
			require.NoError(t, msg.err)

			_, cmd = m.handleCommitDataLoaded(msg)

			assert.Nil(t, cmd, "nothing to commit must not call the model")
			assert.Contains(t, m.createView(), tt.want)
		})
	}
}

// Going back from the commit list and choosing another review option must
// not review commit "": git fails with "bad revision ”".
func TestReviewOptionAfterCancelledCommitSelection(t *testing.T) {
	var m tea.Model = Model{
		config:        config.New("", config.Data{}),
		width:         80,
		height:        24,
		currentView:   viewReviewOptions,
		reviewOptions: newReviewOptionsModel(styles.New(true), true),
	}
	m, _ = m.Update(reviewOptionSelectedMsg{option: ReviewOptionCommit})
	m, _ = m.Update(commitSelectedMsg{commit: git.Commit{Hash: "abc1234"}})
	require.True(t, asModel(m).selectCommit)

	m, _ = m.Update(cancelCommitSelectionMsg{})
	m, _ = m.Update(reviewOptionSelectedMsg{option: ReviewOptionCurrentChanges})

	assert.False(t, asModel(m).selectCommit, "the current changes, not a commit, are reviewed")
}

// The menu's review option decides whether only staged changes are reviewed,
// also after going back and picking another one.
func TestReviewOptionSetsStagedOnly(t *testing.T) {
	tests := []struct {
		name    string
		options []ReviewOption
		want    bool
	}{
		{name: "staged changes", options: []ReviewOption{ReviewOptionStagedChanges}, want: true},
		{name: "current changes", options: []ReviewOption{ReviewOptionCurrentChanges}, want: false},
		{name: "current changes after staged", options: []ReviewOption{ReviewOptionStagedChanges, ReviewOptionCurrentChanges}, want: false},
		{name: "staged after current changes", options: []ReviewOption{ReviewOptionCurrentChanges, ReviewOptionStagedChanges}, want: true},
		{name: "branch after staged", options: []ReviewOption{ReviewOptionStagedChanges, ReviewOptionBranch}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m tea.Model = Model{
				config:        config.New("", config.Data{}),
				width:         80,
				height:        24,
				currentView:   viewReviewOptions,
				reviewOptions: newReviewOptionsModel(styles.New(true), true),
			}
			for i, option := range tt.options {
				if i > 0 {
					m, _ = m.Update(cancelReviewerSelectionMsg{})
				}
				m, _ = m.Update(reviewOptionSelectedMsg{option: option})
			}

			assert.Equal(t, tt.want, asModel(m).stagedOnly)
		})
	}
}

// bark review --hash reviews that commit, as if it was picked from the
// list, and going back from the reviewers shows the list, loaded already,
// to pick another.
func TestReviewHash(t *testing.T) {
	gittest.IsolateConfig(t)

	dir := t.TempDir()
	t.Chdir(dir)
	gitRun(t, dir, "init", "-q")
	gitRun(t, dir, "commit", "-q", "--allow-empty", "-m", "first")

	commit, err := git.GetCommit(t.Context(), "HEAD")
	require.NoError(t, err)

	var m tea.Model = Model{
		config:               config.New("", config.Data{}),
		width:                80,
		height:               24,
		currentView:          viewInit,
		reviewOptions:        newReviewOptionsModel(styles.New(true), true),
		selectedReviewOption: ReviewOptionCommit,
		hashCommit:           commit,
		individualTask:       true,
	}
	// Run the messages the commands send in turn, up to listing the
	// reviewers, which needs a reviewers directory.
	var msg tea.Msg = taskSelectedMsg{task: TaskReview}
	for {
		var cmd tea.Cmd
		m, cmd = m.Update(msg)
		msgs := cmdMsgs(t, cmd)
		require.NotEmpty(t, msgs, "stopped before listing the reviewers")
		if _, ok := msgs[0].(listReviewersMsg); ok {
			break
		}
		msg = msgs[0]
	}
	require.NoError(t, asModel(m).error)
	assert.Equal(t, commit, asModel(m).selectedCommit)
	assert.True(t, asModel(m).selectCommit)
	assert.Nil(t, asModel(m).hashCommit, "used once")

	m, cmd := m.Update(cancelReviewerSelectionMsg{})
	assert.Nil(t, cmd, "nothing left to load")
	assert.Equal(t, viewCommits, asModel(m).currentView)
	assert.Len(t, asModel(m).commits.list.Items(), 1, "the commit list to pick another")
}

// The commit list is only there to go back to: failing to load it must not
// stop the review of the commit --hash named.
func TestReviewHashWithoutCommitList(t *testing.T) {
	commit := &git.Commit{Hash: "abc1234def5678"}
	var m tea.Model = Model{
		config:               config.New("", config.Data{}),
		width:                80,
		height:               24,
		currentView:          viewInit,
		selectedReviewOption: ReviewOptionCommit,
		selectCommit:         true,
		hashCommit:           commit,
		individualTask:       true,
	}

	m, cmd := m.Update(commitsLoadedMsg{err: errors.New("git log timed out")})
	require.NoError(t, asModel(m).error)
	assert.Equal(t, commitSelectedMsg{commit: *commit}, runCmd(t, cmd))
}

// Going back from the review options to the task list must not leave a
// staged-only selection behind for the commit task, which then commits all
// changes again.
func TestCancelReviewOptionsResetsStagedOnly(t *testing.T) {
	var m tea.Model = Model{
		config:        config.New("", config.Data{}),
		width:         80,
		height:        24,
		currentView:   viewReviewOptions,
		reviewOptions: newReviewOptionsModel(styles.New(true), true),
		tasks:         newTasksModel(styles.New(true), true),
	}
	m, _ = m.Update(reviewOptionSelectedMsg{option: ReviewOptionStagedChanges})
	m, _ = m.Update(cancelReviewerSelectionMsg{})
	m, _ = m.Update(cancelReviewOptionSelectionMsg{})

	assert.Equal(t, viewTasks, asModel(m).currentView)
	assert.False(t, asModel(m).stagedOnly)
}

// The window size arrives once at startup, before the reviewers and
// instructions load, so their lists must take the known size when built
// instead of staying at the default 25 lines.
// A reviewer named by --as or preferred_reviewers that doesn't exist is an
// error, as in plain mode, not a silent fall back to .bark/reviewer.md.
func TestUnknownReviewerNameIsAnError(t *testing.T) {
	t.Parallel()

	repoReviewer := &reviewers.Reviewer{Name: "reviewer"}
	var m tea.Model = Model{config: config.New("", config.Data{}), styles: styles.New(true), reviewerName: "Nobody"}
	m, cmd := m.Update(reviewersLoadedMsg{reviewers: []reviewers.Reviewer{{Name: "Yoda"}}, fileReviewer: repoReviewer})

	got := asModel(m)
	require.Error(t, got.error)
	assert.Contains(t, got.error.Error(), "Nobody")
	assert.Nil(t, got.selectedReviewer)
	assert.Nil(t, cmd, "the repo's reviewer isn't selected")
}

func TestListsFollowWindowSize(t *testing.T) {
	const count = 30

	t.Run("reviewers", func(t *testing.T) {
		rs := make([]reviewers.Reviewer, count)
		for i := range rs {
			rs[i] = reviewers.Reviewer{Name: fmt.Sprintf("Reviewer %02d", i)}
		}
		var m tea.Model = Model{config: config.New("", config.Data{}), styles: styles.New(true)}
		m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
		m, _ = m.Update(reviewersLoadedMsg{reviewers: rs, fileErr: os.ErrNotExist})

		got := asModel(m)
		require.Equal(t, viewReviewers, got.currentView)
		assert.Equal(t, 56, got.reviewers.list.Height())
		assert.Equal(t, 120, got.reviewers.list.Width())
		assert.Equal(t, 1, got.reviewers.list.Paginator.TotalPages, "every reviewer fits on one page")
	})

	t.Run("instructions", func(t *testing.T) {
		is := make([]instructions.Instruction, count)
		for i := range is {
			is[i] = instructions.Instruction{Name: fmt.Sprintf("Instruction %02d", i)}
		}
		var m tea.Model = Model{config: config.New("", config.Data{}), styles: styles.New(true)}
		m, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 60})
		m, _ = m.Update(reviewInstructionsLoadedMsg{instructions: is})

		got := asModel(m)
		require.Equal(t, viewInstructions, got.currentView)
		assert.Equal(t, 56, got.instructions.list.Height())
		assert.Equal(t, 120, got.instructions.list.Width())
		assert.Equal(t, 1, got.instructions.list.Paginator.TotalPages, "every instruction fits on one page")
	})
}

// A resize must reach every list that has been built, not only the one on
// screen: the fixed lists built at startup and the lists you go back to would
// otherwise keep their old size and, in a short terminal, lose their title.
func TestResizeSizesEveryBuiltList(t *testing.T) {
	s := styles.New(true)
	var m tea.Model = Model{
		config:               config.New("", config.Data{}),
		styles:               s,
		width:                80,
		height:               24,
		currentView:          viewReviewers,
		tasks:                newTasksModel(s, true),
		reviewOptions:        newReviewOptionsModel(s, true),
		prDescriptionOptions: newPRDescriptionOptionsModel(s, true),
		commits:              newCommitsModel([]git.Commit{{Hash: "abc1234"}}),
		reviewers:            newReviewersModel([]reviewers.Reviewer{{Name: "Spock"}}, s, true),
		instructions:         newInstructionsModel([]instructions.Instruction{{Name: "Go"}}, s, true),
	}
	m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})

	got := asModel(m)
	for name, l := range map[string]list.Model{
		"tasks":                  got.tasks.list,
		"review options":         got.reviewOptions.list,
		"PR description options": got.prDescriptionOptions.list,
		"commits":                got.commits.list,
		"reviewers":              got.reviewers.list,
		"instructions":           got.instructions.list,
	} {
		assert.Equal(t, 100, l.Width(), name)
		assert.Equal(t, 16, l.Height(), name)
	}
}

// Lists not built yet are zero values; a resize must not touch them.
func TestResizeBeforeListsLoad(t *testing.T) {
	var m tea.Model = Model{config: config.New("", config.Data{}), currentView: viewInit}

	assert.NotPanics(t, func() { m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 20}) })
	assert.Equal(t, 100, asModel(m).width)
}

// The resize message is also passed on to the view on screen; that view must
// not undo the room the app leaves for the header (height - 4).
func TestResizeOnScreenListKeepsHeaderRoom(t *testing.T) {
	s := styles.New(true)
	tests := []struct {
		name   string
		view   view
		height func(Model) int
	}{
		{"commits", viewCommits, func(m Model) int { return m.commits.list.Height() }},
		{"instructions", viewInstructions, func(m Model) int { return m.instructions.list.Height() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m tea.Model = Model{
				config:       config.New("", config.Data{}),
				styles:       s,
				currentView:  tt.view,
				commits:      newCommitsModel([]git.Commit{{Hash: "abc1234"}}),
				instructions: newInstructionsModel([]instructions.Instruction{{Name: "Go"}}, s, true),
			}
			m, _ = m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})

			assert.Equal(t, 26, tt.height(asModel(m)))
		})
	}
}

// asModel returns the Model that Update returned, by value or by pointer.
func asModel(m tea.Model) Model {
	if p, ok := m.(*Model); ok {
		return *p
	}
	return m.(Model)
}

// A pull request's review named by its URL reads it from GitHub, so it runs
// outside a git repository; everything else needs one, a pull request's
// number included: gh resolves it in the current repository.
func TestNeedsGitRepo(t *testing.T) {
	t.Parallel()

	assert.False(t, needsGitRepo(Options{Task: TaskReview, PR: "https://github.com/o/r/pull/1"}))
	assert.True(t, needsGitRepo(Options{Task: TaskReview, PR: "42"}))
	assert.True(t, needsGitRepo(Options{Task: TaskReview, PR: "feature-branch"}))
	assert.True(t, needsGitRepo(Options{Task: TaskReview}))
	assert.True(t, needsGitRepo(Options{Task: TaskNone, PR: "7"}))
	assert.True(t, needsGitRepo(Options{Task: TaskCommit}))
}

// New returns a model that only shows an error when it can't start (no git
// repository, no LLM client). The terminal's background colour still
// arrives, on a dark terminal or a light one, and mustn't crash it.
func TestModel_ErrorModelTakesBackgroundColor(t *testing.T) {
	t.Parallel()

	for _, bg := range []tea.BackgroundColorMsg{darkBackground, lightBackground} {
		m := Model{error: git.ErrNotAGitRepository}
		var updated tea.Model
		require.NotPanics(t, func() { updated, _ = m.Update(bg) })
		assert.Contains(t, updated.(Model).View().Content, git.ErrNotAGitRepository.Error())
	}
}

// Without a timeout set, a review and its check get 10 minutes and a commit
// message or PR description 3, as in plain mode. A set timeout still wins for
// every call.
func TestLLMTimeoutDefaults(t *testing.T) {
	unset := &Model{config: config.New("", config.Data{})}
	set := &Model{config: config.New("", config.Data{LLMTimeout: "90s"})}

	assert.Equal(t, 10*time.Minute, (&Model{}).reviewTimeout(), "review, no config")
	assert.Equal(t, 10*time.Minute, unset.reviewTimeout(), "review, timeout unset")
	assert.Equal(t, 90*time.Second, set.reviewTimeout(), "review, timeout set")

	assert.Equal(t, 3*time.Minute, (&Model{}).textTimeout(), "text, no config")
	assert.Equal(t, 3*time.Minute, unset.textTimeout(), "text, timeout unset")
	assert.Equal(t, 90*time.Second, set.textTimeout(), "text, timeout set")
}

// ctrl+c mid-review finishes the review's debug log before quitting.
func TestCtrlCFinishesTheReviewLog(t *testing.T) {
	t.Setenv(debuglog.EnvVar, "1")

	review := newReviewModel(reviewers.Reviewer{Name: "Spock"}, "system", "prompt", 80, 24, nil)
	review.setLogInfo(t.TempDir(), "openai")
	_ = review.startReview(context.Background())
	path := review.debugLog.Path()

	var m tea.Model = Model{
		config:      config.New("", config.Data{}),
		width:       80,
		height:      24,
		currentView: viewReview,
		review:      review,
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	require.NotNil(t, cmd)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(content), "error:        quit before the review finished\n")
}

// --skip-instruction skips the question and .bark/review.md, not the
// instructions given with -i.
func TestSkipInstructionKeepsGivenOnes(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir(".bark", 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(".bark", "review.md"), []byte("Repo rules."), 0o644))

	m := &Model{skipInstruction: true}
	m.paths.Config = t.TempDir()
	_, cmd := m.handleSelectedReviewer(&reviewers.Reviewer{})
	assert.Empty(t, selectedInstruction(t, cmd))

	m.instructionValues = []string{"Be brief."}
	_, cmd = m.handleSelectedReviewer(&reviewers.Reviewer{})
	_, cmd = m.Update(cmd())
	assert.Equal(t, "Be brief.", selectedInstruction(t, cmd))
}

func newCommitApp(t *testing.T) Model {
	t.Helper()

	return Model{
		config:        config.New(filepath.Join(t.TempDir(), "config.toml"), config.Data{}),
		styles:        styles.New(true),
		selectedTask:  TaskCommit,
		currentView:   viewCommitChanges,
		commitChanges: generatedCommit(commitResponseMsg{message: "feat: x"}),
		width:         80,
		height:        24,
	}
}

func updateApp(m Model, msgs ...tea.Msg) (Model, tea.Cmd) {
	var cmd tea.Cmd
	for _, msg := range msgs {
		var next tea.Model
		next, cmd = m.Update(msg)
		m = asModel(next)
	}

	return m, cmd
}

// Keys pressed on a failed commit's screen must not change the message that
// r commits again.
func TestCommitRetryAfterFailedCommit(t *testing.T) {
	for name, keys := range map[string][]tea.Msg{
		"r":           {keyPress('r')},
		"tab then r":  {keyTab, keyPress('r')},
		"dd then r":   {keyPress('d'), keyPress('d'), keyPress('r')},
		"edit then r": {keyPress('i'), keyPress('Z'), keyPress('r')},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := updateApp(newCommitApp(t), commitStatusMsg{error: errors.New("hook failed")})
			_, cmd := updateApp(m, keys...)
			assert.Equal(t, "feat: x", committed(t, cmd))
		})
	}

	t.Run("ctrl+s", func(t *testing.T) {
		m, _ := updateApp(newCommitApp(t), commitStatusMsg{error: errors.New("hook failed")})
		m, cmd := updateApp(m, keyCtrlS)
		assert.Nil(t, cmd)

		_, cmd = updateApp(m, keyEsc, keyCtrlS)
		assert.Equal(t, "feat: x", committed(t, cmd), "esc goes back to the message")
	})
}

// A reload that fails or finds nothing covers the commit view: the message
// under it can't be committed until it shows again.
func TestCommitBehindFailedReload(t *testing.T) {
	for name, loaded := range map[string]commitDataLoadedMsg{
		"error":      {err: errors.New("git diff failed")},
		"no changes": {},
	} {
		t.Run(name, func(t *testing.T) {
			// C in the editor would delete the line and start insert mode.
			for _, key := range []rune{'c', 'C'} {
				back, cmd := updateApp(newCommitApp(t), loaded, keyCtrlS)
				assert.Nil(t, cmd)

				back, _ = updateApp(back, keyPress(key))
				assert.NoError(t, back.error)
				assert.Empty(t, back.message)
				assert.True(t, back.commitChanges.editor.IsNormalMode(), "%c only dismisses the screen", key)

				_, cmd = updateApp(back, keyCtrlS)
				assert.Equal(t, "feat: x", committed(t, cmd))
			}

			m, _ := updateApp(newCommitApp(t), loaded, tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
			assert.True(t, m.preparing)
			assert.NoError(t, m.error, "a retry leaves the old outcome behind")
			assert.Empty(t, m.message)
		})
	}
}

func TestCommitRegenerateAfterFailedCommit(t *testing.T) {
	m, _ := updateApp(newCommitApp(t),
		commitStatusMsg{error: errors.New("hook failed")},
		tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl},
	)
	assert.True(t, m.preparing)
	assert.NoError(t, m.commitErr)
}

func TestRelativeNumbersReachBothEditors(t *testing.T) {
	m := newCommitApp(t)
	m, _ = updateApp(m, editor.RelativeNumbersChangeMsg{Enabled: true})
	assert.True(t, m.commitChanges.editor.GetEditor().GetState().RelativeNumbers)
	assert.True(t, m.commitChanges.promptEditor.GetEditor().GetState().RelativeNumbers)

	m.pr = newTestPR()
	m.currentView = viewPRDescription
	m, _ = updateApp(m, editor.RelativeNumbersChangeMsg{Enabled: true})
	assert.True(t, m.pr.editor.GetEditor().GetState().RelativeNumbers)
	assert.True(t, m.pr.promptEditor.GetEditor().GetState().RelativeNumbers)
}

func TestPRUsesRelativeNumberSetting(t *testing.T) {
	cfg := config.New(filepath.Join(t.TempDir(), "config.toml"), config.Data{LLMModel: "llama3"})
	require.NoError(t, cfg.SetRelativeNumber(true))

	m := &Model{config: cfg, width: 80, height: 24}
	_, _ = m.handlePRDataLoaded(prDataLoadedMsg{content: "branch info"})
	t.Cleanup(m.operationCancelFunc)

	assert.True(t, m.pr.editor.GetEditor().GetState().RelativeNumbers)
	assert.True(t, m.pr.promptEditor.GetEditor().GetState().RelativeNumbers)
}
