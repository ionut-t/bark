package tui

import (
	"context"
	"errors"
	"fmt"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/houserules"
	"github.com/ionut-t/bark/v2/internal/instructions"
	"github.com/ionut-t/bark/v2/internal/prompt"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/internal/utils"
)

// The commands in this file offload all blocking I/O onto goroutines via tea.Cmd, so Update() never
// blocks the Bubble Tea event loop. Each command performs its work and returns
// a *LoadedMsg that the Update handler turns into a pure state transition.

type commitsLoadedMsg struct {
	commits []git.Commit
	err     error
}

func loadCommitsCmd(limit int) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()
		commits, err := git.GetCommits(ctx, limit)
		return commitsLoadedMsg{commits: commits, err: err}
	}
}

type reviewersLoadedMsg struct {
	reviewers    []reviewers.Reviewer
	reviewersErr error
	fileReviewer *reviewers.Reviewer
	fileErr      error
}

// loadReviewersCmd loads the reviewers in storage and, if repoFiles, the
// repository's .bark/reviewer.md.
func loadReviewersCmd(storage string, repoFiles bool) tea.Cmd {
	return func() tea.Msg {
		list, listErr := reviewers.Get(storage)
		var fileReviewer *reviewers.Reviewer
		fileErr := fmt.Errorf("%s not read for another repository's pull request: %w", reviewers.RepoFile, os.ErrNotExist)
		if repoFiles {
			ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
			defer cancel()
			fileReviewer, fileErr = reviewers.FromRepo(ctx)
		}
		return reviewersLoadedMsg{
			reviewers:    list,
			reviewersErr: listErr,
			fileReviewer: fileReviewer,
			fileErr:      fileErr,
		}
	}
}

type reviewInstructionsLoadedMsg struct {
	instructions    []instructions.Instruction
	instructionsErr error
	override        string
	overrideErr     error
}

// loadReviewInstructionsCmd loads the instructions in storage and, if
// repoFiles, the repository's .bark/review.md.
func loadReviewInstructionsCmd(storage string, repoFiles bool) tea.Cmd {
	return func() tea.Msg {
		list, listErr := instructions.Get(storage)
		var override string
		var overrideErr error
		if repoFiles {
			override, overrideErr = utils.ReadLocalOverride(".bark/review.md")
		}
		return reviewInstructionsLoadedMsg{
			instructions:    list,
			instructionsErr: listErr,
			override:        override,
			overrideErr:     overrideErr,
		}
	}
}

type reviewDiffLoadedMsg struct {
	// reviewDiff is everything else GetReviewDiff returned; Bark's check
	// reads the files it points to.
	reviewDiff       git.ReviewDiff
	instruction      string
	diff             string
	stat             string
	commits          []git.Commit
	contextHeader    string
	enclosingContext enclosing.Context
	houseRules       houserules.Rules
	// secrets are Bark's own findings for the secrets the diff adds, for a
	// structured review.
	secrets   []findings.Event
	err       error
	branchErr error
}

type reviewDiffCmdParams struct {
	prNumber          string
	branch            string
	diffLimit         git.DiffLimit
	maxPromptTokens   uint32
	selectCommit      bool
	commitHash        string
	stagedOnly        bool
	instruction       string
	withPRDescription bool
	contextEnrichment bool
	// houseRules reads the repository's house rules from houseRulesFiles
	// (empty means the defaults).
	houseRules      bool
	houseRulesFiles []string
	// structured makes the secrets the diff adds findings.
	structured bool
	// checked says Bark's check follows. With the reviewer's prompt, it
	// makes the system prompt, which counts towards maxPromptTokens.
	checked  bool
	reviewer string
}

func loadReviewDiffCmd(params reviewDiffCmdParams) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()

		var diffParams git.ReviewDiffParams
		switch {
		case params.prNumber != "":
			diffParams = git.PRDiff(params.prNumber).WithLimit(params.diffLimit)
			if params.withPRDescription {
				diffParams = diffParams.WithPRDescription()
			}
		case params.branch != "":
			diffParams = git.BranchDiff(params.branch).WithLimit(params.diffLimit)
		case params.selectCommit:
			diffParams = git.CommitDiff(params.commitHash).WithLimit(params.diffLimit)
		default:
			diffParams = git.WorkingTreeDiff(params.stagedOnly).WithLimit(params.diffLimit)
		}

		result, err := git.GetReviewDiff(ctx, diffParams)

		if branchErr, ok := errors.AsType[*git.BranchDiffError](err); ok {
			return reviewDiffLoadedMsg{instruction: params.instruction, branchErr: branchErr}
		}

		if err == nil {
			enclosing.AddGoVersionNote(ctx, &result)
		}

		var rules houserules.Rules
		if params.houseRules && err == nil {
			rules = houserules.ForReview(ctx, result.RepoFile, result.Diff, params.houseRulesFiles)
			result.Warnings = append(result.Warnings, rules.Warnings()...)
		}

		var enclosingContext enclosing.Context
		if err == nil && result.Diff != "" {
			enclosingContext, err = fitReview(&result, params, rules)
		}

		// Here and not in Update: the whole diff has no size limit, and
		// scanning takes about half a second per MB.
		var secrets []findings.Event
		if err == nil {
			if params.structured {
				secrets = redact.Findings(result.WholeDiff())
			} else if warning := redact.LeftOutWarning(result.WholeDiff(), result.Diff); warning != "" {
				result.Warnings = append(result.Warnings, warning)
			}
		}

		return reviewDiffLoadedMsg{
			reviewDiff:       result,
			instruction:      params.instruction,
			diff:             result.Diff,
			stat:             result.Stat,
			commits:          result.Commits,
			contextHeader:    result.ContextHeader,
			enclosingContext: enclosingContext,
			houseRules:       rules,
			secrets:          secrets,
			err:              err,
		}
	}
}

// fitReview returns the context of r, the diff of a review as params asks,
// with both cut to fit max_prompt_tokens.
func fitReview(r *git.ReviewDiff, params reviewDiffCmdParams, rules houserules.Rules) (enclosing.Context, error) {
	limit := prompt.ReviewLimit{
		MaxTokens:  params.maxPromptTokens,
		System:     reviewSystem(params.reviewer, params.instruction, rules.Text, r.Notes, params.structured, params.checked),
		Structured: params.structured,
		Context: func(r git.ReviewDiff) enclosing.Context {
			if !params.contextEnrichment {
				return enclosing.Context{}
			}

			ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
			defer cancel()

			c, err := enclosing.ForReview(ctx, r)
			if err != nil {
				return enclosing.Context{}
			}
			return c
		},
	}

	c, err := prompt.FitReview(r, limit)
	if leftOut := c.LeftOutSummary(); leftOut != "" {
		r.Warnings = append(r.Warnings, "left out to fit max_prompt_tokens: "+leftOut)
	}
	return c, err
}

type commitDataLoadedMsg struct {
	instructions string
	diff         string
	ignored      []string
	branch       string
	commitAll    bool
	err          error
}

func loadCommitDataCmd(fallbackInstructions string, commitAll bool) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()

		instr, err := utils.GetInstructions(".bark/commit.md", fallbackInstructions)
		if err != nil {
			return commitDataLoadedMsg{commitAll: commitAll, err: err}
		}

		diff, err := git.GetWorkingTreeDiff(ctx, commitAll)
		var ignored []string
		if err == nil && diff == "" {
			ignored = git.WorkingTreePaths(ctx, commitAll)
		}
		branch, _ := git.GetCurrentBranch(ctx)
		return commitDataLoadedMsg{
			instructions: instr,
			diff:         diff,
			ignored:      ignored,
			branch:       branch,
			commitAll:    commitAll,
			err:          err,
		}
	}
}

type prDataLoadedMsg struct {
	instructions string
	content      string
	// cut says how much of the diff content holds; nil if all of it.
	cut *git.DiffCut
	err error
}

type prDataCmdParams struct {
	// instructions are the --instructions values; when given they replace
	// .bark/pr.md and fallbackInstructions.
	instructions         []string
	fallbackInstructions string
	prNumber             string
	branch               string
	diffLimit            git.DiffLimit
	maxPromptTokens      uint32
}

func loadPRDataCmd(params prDataCmdParams) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()

		instr, err := resolvePRInstructions(params.instructions, params.fallbackInstructions)
		if err != nil {
			return prDataLoadedMsg{err: err}
		}

		var change git.ReviewDiff
		if params.prNumber != "" {
			change, err = git.GetPRInfo(ctx, params.prNumber)
			if err != nil {
				return prDataLoadedMsg{err: err}
			}
		} else {
			branchInfo, infoErr := git.GetBranchInfo(ctx, params.branch, params.diffLimit)
			if infoErr != nil {
				return prDataLoadedMsg{err: infoErr}
			}
			change = branchInfo.Diff
		}

		if err := prompt.FitPR(&change, prompt.FormatPRSystem(instr), params.maxPromptTokens); err != nil {
			return prDataLoadedMsg{err: err}
		}

		return prDataLoadedMsg{instructions: instr, content: git.FormatChange(change), cut: change.Cut}
	}
}

// resolvePRInstructions returns the PR instructions given by the
// --instructions values (file paths or raw text), or the repo's .bark/pr.md
// or fallback when there are none.
func resolvePRInstructions(values []string, fallback string) (string, error) {
	if len(values) > 0 {
		return instructions.Resolve(values, nil)
	}
	return utils.GetInstructions(".bark/pr.md", fallback)
}
