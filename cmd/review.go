package cmd

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/plain"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/tui"
	"github.com/spf13/cobra"
)

func reviewCmd(getCfg configFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "review",
		Short: "Review code changes",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runReviewCmd(cmd, getCfg())
		},
	}

	cmd.Flags().String("as", "", "Specify the reviewer to use directly")
	cmd.Flags().StringP("model", "m", "", "Model to use (overrides config)")
	cmd.Flags().StringP("provider", "P", "", "Model provider to use (overrides config; by default inferred from the model name): "+strings.Join(config.SupportedProviders(), ", "))
	cmd.Flags().BoolP("commit", "t", false, "Pick the commit to review from a list of recent ones (TUI only; use --hash to name one)")
	cmd.Flags().BoolP("skip-instruction", "k", false, "Skip the instructions selection step and leave out the repository's .bark/review.md (instructions given with -i still count)")
	cmd.Flags().BoolP("stream", "S", false, "Stream the review output in real-time (only for plain mode)")
	cmd.Flags().Uint32("max-prompt-tokens", 0, "Maximum number of tokens the review sends: system prompt, related code and diff, which are cut to fit, estimated at 2.5 characters a token; the check of the findings isn't covered (0 disables the limit)")
	cmd.Flags().Uint32("max-diff-tokens", 0, "Maximum number of diff tokens to include in the prompt, estimated at 2.5 characters a token (0 disables the limit)")
	cmd.Flags().Uint32("max-diff-lines", 0, "Maximum number of diff lines to include in the prompt (0 disables the limit)")
	deprecateDiffLimits(cmd.Flags())
	cmd.Flags().Bool("structured", false, "Ask for structured findings (file, line, severity, suggestion); the reviewer persona voices the intro, remarks and verdict")
	cmd.Flags().Bool("check", true, "Check structured findings with a second model call that reads the code around them, and set aside the ones that don't hold up (overrides config)")
	cmd.Flags().String("min-severity", "", "Show only structured findings of this severity or higher: "+strings.Join(config.Severities(), ", ")+" (overrides config)")
	cmd.Flags().String("fail-on", "", "Exit with status 3 when the review keeps a structured finding of this severity or higher: "+strings.Join(config.Severities(), ", ")+"; doubted findings and repeats of points dismissed on the pull request don't count, repeats of other points raised before do (overrides config; implies --structured and plain output)")
	addReviewInputFlags(cmd)
	addEffortFlag(cmd)
	addTimeoutFlag(cmd)
	cmd.Flags().Bool("comment", false, "Post the review to the pull request, with findings as inline comments and fixes as suggestions (requires --pr; implies --structured)")
	cmd.Flags().Bool("approve", false, "Post the review as an approval when it keeps no finding at or above --approve-below; a review of only the changes since the last one also needs no earlier finding still open at or above it, or whose severity Bark can't tell (requires --comment)")
	cmd.Flags().String("approve-below", "", "With --approve, approve only when every finding is below this severity: "+strings.Join(config.Severities(), ", ")+" (default medium, so low findings are left as comments on the approval; a lower --fail-on wins)")
	cmd.Flags().Bool("no-resolve", false, "With --comment, leave open the threads of Bark's earlier inline comments that its check finds fixed (by default Bark replies on each with the reason and resolves it)")
	cmd.Flags().Bool("full", false, "Review the whole pull request, not only the changes since Bark's last posted review of it (requires --pr; matters with --comment)")
	cmd.Flags().String("format", formatText, "Output format of a plain review: text (Markdown), or json, one object with every finding and what Bark's check made of it, for scripts and agents (json implies --structured and plain output; not with --stream or --dry-run)")
	cmd.Flags().Bool("dry-run", false, "Print the system prompt and prompt the review would send (diff, related code, house rules, secrets masked) with an estimate of their tokens and cost, then exit without calling the model or posting (implies plain output)")
	cmd.Flags().Bool("library-modules", false, "Print the Go modules (module@version) and the npm, Python and Rust packages not installed (npm name@version, pypi name==version, crate name@version sha256:…) the review would read library code from, then exit without calling the model or posting (implies plain output; for the review action, which fetches them)")
	_ = cmd.Flags().MarkHidden("library-modules")
	addPlainFlag(cmd)

	cmd.MarkFlagsMutuallyExclusive("changes", "commit", "branch", "staged", "hash", "pr")

	return cmd
}

// addReviewInputFlags adds the flags that say what a review reads: the
// change, and what goes with it. bark review and bark prompt share them.
func addReviewInputFlags(cmd *cobra.Command) {
	cmd.Flags().BoolP("changes", "c", false, "Review current changes")
	cmd.Flags().StringArrayP("instructions", "i", nil, "Custom instructions to guide the reviewer's feedback: a saved instruction name, file path or raw text (repeat to combine several)")
	cmd.Flags().StringP("branch", "b", "", "Provide a branch name to diff against the current branch")
	cmd.Flags().BoolP("staged", "s", false, "Review only staged changes")
	cmd.Flags().String("hash", "", "Review the commit named by a hash, tag or any git revision, such as HEAD~2")
	cmd.Flags().StringP("pr", "p", "", "Review a GitHub pull request by number, or by URL for one in another repository (requires gh CLI)")
	cmd.Flags().Bool("with-description", false, "Include the PR description in the review context (only applies with --pr)")
	cmd.Flags().Bool("with-context", true, "Include enclosing declarations (functions, structs, classes) and related code (definitions the change uses, callers of changed functions) as context for review (overrides config)")
	cmd.Flags().Bool("house-rules", true, "Read the repository's house rules (AGENTS.md and CLAUDE.md, or the house_rules_files config) into the review and hold the change to them (overrides config)")
}

// overrideReviewInput applies the flags addReviewInputFlags adds that
// override cfg, when they were passed.
func overrideReviewInput(cmd *cobra.Command, cfg config.Config) {
	if cmd.Flags().Changed("with-context") {
		contextEnrich, _ := cmd.Flags().GetBool("with-context")
		cfg.OverrideContextEnrichment(contextEnrich)
	}

	if cmd.Flags().Changed("house-rules") {
		houseRules, _ := cmd.Flags().GetBool("house-rules")
		cfg.OverrideHouseRules(houseRules)
	}
}

func runReviewCmd(cmd *cobra.Command, cfg config.Config) error {
	dirs, err := config.Paths()
	if err != nil {
		return err
	}

	reviewerName, _ := cmd.Flags().GetString("as")
	commit, _ := cmd.Flags().GetBool("commit")
	changes, _ := cmd.Flags().GetBool("changes")
	instructions, _ := cmd.Flags().GetStringArray("instructions")
	branch, _ := cmd.Flags().GetString("branch")
	staged, _ := cmd.Flags().GetBool("staged")
	skipInstruction, _ := cmd.Flags().GetBool("skip-instruction")
	hash, _ := cmd.Flags().GetString("hash")
	stream, _ := cmd.Flags().GetBool("stream")
	pr, _ := cmd.Flags().GetString("pr")
	withDescription, _ := cmd.Flags().GetBool("with-description")
	model, _ := cmd.Flags().GetString("model")
	provider, _ := cmd.Flags().GetString("provider")
	comment, _ := cmd.Flags().GetBool("comment")
	full, _ := cmd.Flags().GetBool("full")
	approve, _ := cmd.Flags().GetBool("approve")
	approveBelow, _ := cmd.Flags().GetString("approve-below")
	noResolve, _ := cmd.Flags().GetBool("no-resolve")
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	libraryModules, _ := cmd.Flags().GetBool("library-modules")
	format, _ := cmd.Flags().GetString("format")

	asJSON, err := jsonFormat(format, stream, dryRun)
	if err != nil {
		return err
	}

	if withDescription && pr == "" {
		return fmt.Errorf("--with-description requires --pr")
	}

	if comment && pr == "" {
		return fmt.Errorf("--comment requires --pr")
	}

	if approve && !comment {
		return fmt.Errorf("--approve requires --comment")
	}

	if noResolve && !comment {
		return fmt.Errorf("--no-resolve requires --comment")
	}

	if cmd.Flags().Changed("approve-below") && !approve {
		return fmt.Errorf("--approve-below requires --approve")
	}
	approveBelow, err = config.NormaliseApproveBelow(approveBelow)
	if err != nil {
		return err
	}

	if full && pr == "" {
		return fmt.Errorf("--full requires --pr")
	}

	source := changes || commit || branch != "" || staged || hash != "" || pr != ""
	stdinDiff, err := readStdinIfPiped(source)
	if err != nil {
		return err
	}

	cfg.OverrideModel(model)

	if err := cfg.OverrideProvider(provider); err != nil {
		return fmt.Errorf("error overriding provider: %w", err)
	}

	overrideReviewInput(cmd, cfg)

	if cmd.Flags().Changed("max-diff-tokens") {
		maxDiffTokens, _ := cmd.Flags().GetUint32("max-diff-tokens")
		cfg.OverrideMaxDiffTokens(maxDiffTokens)
	}

	if cmd.Flags().Changed("max-prompt-tokens") {
		maxPromptTokens, _ := cmd.Flags().GetUint32("max-prompt-tokens")
		cfg.OverrideMaxPromptTokens(maxPromptTokens)
	}

	if cmd.Flags().Changed("max-diff-lines") {
		maxDiffLines, _ := cmd.Flags().GetUint32("max-diff-lines")
		cfg.OverrideMaxDiffLines(maxDiffLines)
	}

	if cmd.Flags().Changed("structured") {
		structured, _ := cmd.Flags().GetBool("structured")
		cfg.OverrideStructuredFindings(structured)
	}

	if cmd.Flags().Changed("check") {
		check, _ := cmd.Flags().GetBool("check")
		cfg.OverrideCheckFindings(check)
	}

	if cmd.Flags().Changed("min-severity") {
		minSeverity, _ := cmd.Flags().GetString("min-severity")
		if err := cfg.OverrideMinSeverity(minSeverity); err != nil {
			return err
		}
	}
	if err := overrideEffort(cmd, cfg); err != nil {
		return err
	}
	if err := overrideTimeout(cmd, cfg); err != nil {
		return err
	}
	// failOn is the --fail-on flag only: a fail_on from a config file
	// applies when the run is plain anyway, and the TUI ignores it.
	failOn := ""
	if cmd.Flags().Changed("fail-on") {
		failOn, _ = cmd.Flags().GetString("fail-on")
		if err := cfg.OverrideFailOn(failOn); err != nil {
			return err
		}
	}
	otherRepository := pr != "" && useOwnConfigForOtherRepository(cmd.Context(), cfg, pr)
	warnRepoLLM(os.Stderr, cfg)

	pickedReviewer := false
	if reviewerName == "" && (otherRepository || !repoReviewerExists(cmd.Context())) {
		reviewerName = pickPreferredReviewer(cfg.GetPreferredReviewers(), rand.IntN)
		pickedReviewer = reviewerName != ""
	}

	namedCommit, err := hashCommit(cmd.Context(), hash)
	if err != nil {
		return err
	}

	if namedCommit != nil {
		hash = namedCommit.Hash
	}

	// Posting and failing on findings run in plain mode: the TUI has no
	// step for posting, and its exit status means nothing. A dry run prints
	// prompts, and JSON is for programs, neither of which the TUI shows.
	if stdinDiff != nil || comment || failOn != "" || dryRun || libraryModules || asJSON || isPlainMode(cmd) {
		if err := plainSourceError(commit, source, stdinDiff); err != nil {
			return err
		}
		if pickedReviewer {
			// Says why this reviewer: plain.ReviewerPrefix names the one used.
			// The review action reads this line when it runs a Bark from
			// before that one.
			fmt.Fprintf(os.Stderr, "%s%s\n", pickedReviewerPrefix, reviewerName)
		}
		return plain.RunReview(plain.ReviewOptions{
			Diff:                   stdinDiff,
			ReviewerName:           reviewerName,
			FindReviewerByNameOnly: pickedReviewer,

			Instructions:      instructions,
			SkipInstruction:   skipInstruction,
			Paths:             dirs,
			Config:            cfg,
			Staged:            staged,
			All:               changes,
			Branch:            branch,
			Hash:              hash,
			Stream:            stream,
			PR:                pr,
			WithPRDescription: withDescription,
			OtherRepository:   otherRepository,
			Comment:           comment,
			Full:              full,
			Approve:           approve,
			ApproveBelow:      findings.Severity(approveBelow),
			NoResolve:         noResolve,
			DryRun:            dryRun,
			LibraryModules:    libraryModules,
			JSON:              asJSON,
		})
	}

	return runTUI(tui.Options{
		Task:              tui.TaskReview,
		Paths:             dirs,
		ReviewerName:      reviewerName,
		Instructions:      instructions,
		Branch:            branch,
		SelectCommit:      commit,
		Config:            cfg,
		StagedOnly:        staged,
		SkipInstruction:   skipInstruction,
		ReviewOption:      tuiReviewOption(changes, staged, commit, hash, branch, pr),
		PR:                pr,
		WithPRDescription: withDescription,
		OtherRepository:   otherRepository,
		Commit:            namedCommit,
	})
}

// hashTimeout bounds resolving --hash, as tui's gitTimeout does its git
// calls.
const hashTimeout = 30 * time.Second

// hashCommit is the commit --hash names, or nil without one. It is
// resolved before either mode starts, so one that names no commit fails
// the command, which the TUI's exit status can't, and the review reads
// that commit even if hash names it by a message search (:/text).
func hashCommit(ctx context.Context, hash string) (*git.Commit, error) {
	if hash == "" {
		return nil, nil
	}
	// Bounded, as the TUI's git calls are: a message search (:/text) walks
	// the whole history before anything shows.
	ctx, cancel := context.WithTimeout(ctx, hashTimeout)
	defer cancel()
	commit, err := git.GetCommit(ctx, hash)
	if err != nil {
		return nil, fmt.Errorf("--hash: %w", err)
	}
	return commit, nil
}

// tuiReviewOption is the review option the source flags pick in the TUI,
// or tui.ReviewOptionNone to ask: --hash reviews its commit as if --commit
// had picked it.
func tuiReviewOption(changes, staged, commit bool, hash, branch, pr string) tui.ReviewOption {
	switch {
	case changes:
		return tui.ReviewOptionCurrentChanges
	case staged:
		return tui.ReviewOptionStagedChanges
	case commit, hash != "":
		return tui.ReviewOptionCommit
	case branch != "":
		return tui.ReviewOptionBranch
	case pr != "":
		return tui.ReviewPR
	}
	return tui.ReviewOptionNone
}

// useOwnConfigForOtherRepository reports whether pull request pr is in
// another repository than the checked-out one (see git.PRElsewhere), and
// if so drops the checked-out repository's .bark/config.toml from cfg: that
// is another project's, so the review runs with the user's own config.
func useOwnConfigForOtherRepository(ctx context.Context, cfg config.Config, pr string) bool {
	if _, ok := git.PRElsewhere(ctx, pr); !ok {
		return false
	}
	cfg.ApplyRepo("", config.RepoData{})
	return true
}

// plainSourceError is why a plain review can't tell what to review, or nil
// if it can: source is whether a source flag was passed (commit, the
// --commit picker, among them), stdin the diff piped in, if any. The TUI
// asks when nothing says; a plain review has no one to ask, and guessing
// the uncommitted changes would review something else than meant when
// stdout is merely piped.
func plainSourceError(commit, source bool, stdin *string) error {
	switch {
	case commit:
		return errors.New("--commit picks a commit in the TUI; to review one in plain mode, pass --hash <commit>")
	case !source && stdin == nil:
		return errors.New("say what to review: -c (uncommitted changes), -s (staged), -b <branch>, --hash <commit> or --pr <number>, or pipe a diff")
	}
	return nil
}

// The values of review's --format flag.
const (
	formatText = "text"
	formatJSON = "json"
)

// jsonFormat reports whether format, the --format flag, asks for JSON, and
// fails on a format Bark doesn't know or one stream or dryRun rules out.
func jsonFormat(format string, stream, dryRun bool) (bool, error) {
	switch format {
	case formatText:
		return false, nil
	case formatJSON:
	default:
		return false, fmt.Errorf("unknown --format %q: use %s or %s", format, formatText, formatJSON)
	}
	if stream {
		return false, plain.ErrJSONStream
	}
	if dryRun {
		return false, plain.ErrJSONDryRun
	}
	return true, nil
}

// pickedReviewerPrefix starts the message naming the reviewer picked from
// preferred_reviewers. The review action matches it for a Bark from before
// plain.ReviewerPrefix, so keep them in step.
const pickedReviewerPrefix = "bark: reviewer picked from preferred_reviewers: "

// repoReviewerExists reports whether the repository has its own reviewer,
// .bark/reviewer.md at its root, which beats the preferred reviewers. A
// path there that can't be read counts too, so the review reports it
// instead of silently picking another reviewer.
func repoReviewerExists(ctx context.Context) bool {
	_, err := reviewers.FromRepo(ctx)
	return !errors.Is(err, os.ErrNotExist)
}

// pickPreferredReviewer returns one of names chosen with intN (rand.IntN,
// or a fixed choice in tests), or "" if names is empty.
func pickPreferredReviewer(names []string, intN func(n int) int) string {
	if len(names) == 0 {
		return ""
	}

	return names[intN(len(names))]
}
