package plain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/houserules"
	"github.com/ionut-t/bark/v2/internal/instructions"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/llm/llm_factory"
	"github.com/ionut-t/bark/v2/internal/paths"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/bark/v2/internal/prompt"
	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/internal/tokens"
	"github.com/ionut-t/bark/v2/internal/utils"
)

const gitTimeout = 30 * time.Second

// ReviewOptions configures the plain text review runner.
type ReviewOptions struct {
	Diff         *string
	ReviewerName string
	// FindReviewerByNameOnly looks ReviewerName up among the reviewers only:
	// set for a name picked from preferred_reviewers
	FindReviewerByNameOnly bool

	Instructions      []string
	SkipInstruction   bool
	Paths             paths.Paths
	Config            config.Config
	Stream            bool
	WithPRDescription bool
	// OtherRepository says that PR is in another repository than the
	// checked-out one (see git.PRElsewhere), so the checked-out one's
	// .bark/reviewer.md and .bark/review.md don't apply.
	OtherRepository bool
	// Comment posts the review to PR, with inline comments on the lines its
	// findings are about. It needs PR and a structured review. A pull
	// request Bark reviewed before is reviewed only from the commit the
	// last review was made at, unless Full is set.
	Comment bool
	// Full reviews the whole pull request even when Bark reviewed part of
	// it before.
	Full bool
	// Approve posts the review as an approval when it keeps no finding at
	// or above ApproveBelow; see approval. It needs Comment.
	Approve bool
	// ApproveBelow is the severity from which a finding stops the review
	// from approving: medium when empty, or fail_on when that's lower.
	ApproveBelow findings.Severity
	// NoResolve leaves open the threads of Bark's earlier inline comments
	// that its check finds fixed. Without it, a posted review resolves
	// them, after replying on each with the check's reason.
	NoResolve bool
	// DryRun prints the prompts the review would send, with an estimate of
	// their size and cost, and returns before calling the model or posting.
	DryRun bool
	// JSON prints the review as one findings.Report object on stdout
	// instead of Markdown. It needs a structured review, and turns one on.
	JSON bool
	// LibraryModules prints, one per line, the Go modules the review would
	// read library code from, as module@version (see
	// enclosing.LibraryModules), then the npm, Python and Rust packages it
	// looked for and didn't find installed, as "npm name@version", "pypi
	// name==version" and "crate name@version sha256:…" (see
	// enclosing.LibraryPackages), and returns before calling the model or
	// posting. The review action fetches them.
	LibraryModules bool

	// Diff source flags (used when Diff is empty)
	Staged bool
	All    bool
	Branch string
	Hash   string
	PR     string
}

// CommitOptions configures the plain text commit runner.
type CommitOptions struct {
	Diff   *string
	All    bool
	Hint   string
	Config config.Config
}

// PROptions configures the plain text PR runner.
type PROptions struct {
	Diff         *string
	Branch       string
	PR           string
	Instructions []string
	Config       config.Config
}

// The errors of a JSON review asked to do what it can't.
var (
	ErrJSONStream = errors.New("a JSON review (--format json) is one object, so it can't be streamed (--stream)")
	ErrJSONDryRun = errors.New("a dry run (--dry-run) prints prompts, not a review, so it has no JSON output (--format json)")
)

// ErrLibraryModulesAlone is why a listing of library modules can't be
// combined with a review's own outputs.
var ErrLibraryModulesAlone = errors.New("listing library modules (--library-modules) prints module and package versions, not a review: not with --comment, --dry-run, --stream or --format json")

// RunReview runs a code review and writes the output to stdout.
func RunReview(opts ReviewOptions) error {
	if opts.LibraryModules && (opts.Comment || opts.DryRun || opts.JSON || opts.Stream) {
		return ErrLibraryModulesAlone
	}
	if opts.Comment && (opts.PR == "" || opts.Diff != nil) {
		return fmt.Errorf("posting the review needs a pull request diff (--pr), not a diff from stdin")
	}
	if opts.Approve && !opts.Comment {
		return fmt.Errorf("approving needs the review to be posted (--comment)")
	}
	if opts.ApproveBelow != "" && !opts.Approve {
		return fmt.Errorf("approve_below needs approving to be on (--approve)")
	}
	if opts.NoResolve && !opts.Comment {
		return fmt.Errorf("leaving fixed threads open (--no-resolve) needs the review to be posted (--comment)")
	}
	if opts.JSON && opts.Stream {
		return ErrJSONStream
	}
	if opts.JSON && opts.DryRun {
		return ErrJSONDryRun
	}

	// Named before anything can end the review early: the review action
	// reads the name for its label also when there's nothing new to
	// review. Without a reviewer, there's nothing to review is still said
	// first: its error waits until a review needs it.
	reviewer, reviewerErr := resolveReviewer(opts.ReviewerName, opts.Paths.Config, opts.FindReviewerByNameOnly, !opts.OtherRepository)
	if reviewerErr == nil {
		noteReviewer(os.Stderr, reviewer)
	}

	// fail_on needs findings to count, so it turns on structured findings
	// as --comment and JSON output do.
	failOn := findings.Severity(opts.Config.GetFailOn())
	structured := opts.Config.GetStructuredFindings() || opts.Comment || failOn != "" || opts.JSON
	checking := structured && opts.Config.GetCheckFindings()

	// What Bark's earlier reviews of the pull request recorded: the
	// findings the check sets repeats of aside, and the commit to review
	// from when posting.
	incremental := opts.Comment && opts.Diff == nil && !opts.Full
	var hist prreview.History
	histOK := false
	if needsHistory(opts, checking, incremental) {
		hist, histOK = readHistory(opts.PR, checking, incremental)
	}

	var reviewDiff git.ReviewDiff
	// Whether the pull request changes the settings Bark reads from its
	// own checkout, decided once for both --approve and fail_on. Every way
	// out of a --pr review with a fail_on gate checks it, the ones with
	// nothing to review too: a pull request's .barkignore can leave out
	// every file it changes. The functions read reviewDiff when called: it
	// isn't set yet.
	settings := &settingsCheck{
		list:       func(ctx context.Context) ([]string, error) { return reviewDiff.PRChangedPaths(ctx) },
		read:       func(ctx context.Context, path string) ([]byte, error) { return reviewDiff.RepoFile(ctx, path) },
		houseRules: opts.Config.GetHouseRules(),
		files:      opts.Config.GetHouseRulesFiles(),
		timeout:    gitTimeout,
	}
	settingsWhy := func() string {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()
		gated := settingsGated(ctx, os.Stderr, opts, func(ctx context.Context, path string) ([]byte, bool, error) {
			return reviewDiff.PRBaseFile(ctx, path)
		})
		return settingsGate(gated, settings)
	}

	if opts.Diff == nil {
		gitCtx, gitCancel := context.WithTimeout(context.Background(), gitTimeout)
		defer gitCancel()

		diffParams := reviewDiffParams(opts).WithLimit(git.LimitFrom(opts.Config))
		// An approval vouches for the whole pull request, so it can't build
		// on a review the change may have steered.
		startOver := incremental && opts.Approve && hist.StartOver
		if incremental && hist.Head != "" && !startOver {
			diffParams = diffParams.Since(hist.Head, hist.Base)
		}

		var err error
		reviewDiff, err = git.GetReviewDiff(gitCtx, diffParams)
		if err != nil {
			return err
		}
		if startOver {
			reviewDiff.FullReason = "text in the pull request may have steered an earlier review, which an approval can't rely on"
		}
		enclosing.AddGoVersionNote(gitCtx, &reviewDiff)
		warnReviewDiff(os.Stderr, reviewDiff)
		// After a failed lookup, historyNote has said why; this would claim
		// that no earlier review recorded a commit.
		if opts.Comment && ((histOK && hist.ReviewersErr == nil) || opts.Full) {
			noteReviewScope(os.Stderr, opts.Full, hist.Head, reviewDiff)
		}
		if reviewDiff.Since != "" && reviewDiff.Diff == "" {
			// On stdout too, so CI can tell it from a review that failed
			// to produce anything.
			if opts.JSON {
				writeReport(os.Stdout, findings.Report{
					Version:  findings.ReportVersion,
					Findings: []findings.ReportFinding{},
					Note:     nothingToReview(reviewDiff),
				}, nil)
			} else {
				fmt.Println(nothingToReview(reviewDiff))
			}
			return concludeNothing(os.Stderr, opts, settings, hist.Approvals, reviewDiff.PRHead(), prreview.Withdraw, failOn, settingsWhy)
		}
		if reviewDiff.Diff == "" && len(reviewDiff.Ignored) > 0 {
			// Nothing to review isn't a failure: CI shouldn't fail a
			// release that only edits CHANGELOG.md.
			// On stdout, where the review would be: the Action takes a
			// review that prints nothing for one that failed.
			note := strings.TrimPrefix(ignoredOnlyNote(opts, reviewDiff), "bark: ")
			if opts.JSON {
				fmt.Fprintln(os.Stderr, "bark: "+note)
				writeReport(os.Stdout, findings.Report{
					Version:  findings.ReportVersion,
					Findings: []findings.ReportFinding{},
					Note:     note,
				}, nil)
			} else {
				fmt.Println(capitalise(note))
			}
			return concludeNothing(os.Stderr, opts, settings, hist.Approvals, reviewDiff.PRHead(), prreview.Withdraw, failOn, settingsWhy)
		}
	} else {
		reviewDiff = git.PipedDiff(*opts.Diff, git.LimitFrom(opts.Config))
	}

	if reviewDiff.Diff == "" {
		return emptyDiffError(opts, reviewDiff)
	}

	if opts.LibraryModules {
		// Library code is part of the review's context: none without it.
		if !opts.Config.GetContextEnrichment() {
			return nil
		}

		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()
		for _, m := range enclosing.LibraryModules(ctx, reviewDiff.Diff, reviewDiff) {
			fmt.Println(m)
		}
		for _, p := range enclosing.LibraryPackages(ctx, reviewDiff.Diff, reviewDiff) {
			fmt.Println(p)
		}
		return nil
	}

	if reviewerErr != nil {
		return reviewerErr
	}

	// Instructions given with the command always count: only the
	// repository's own can be skipped.
	repoInstructions := !opts.SkipInstruction && !opts.OtherRepository
	reviewInstructions, err := resolveInstructions(opts.Instructions, opts.Paths.Config, repoInstructions)
	if err != nil {
		return err
	}
	minSeverity := findings.Severity(opts.Config.GetMinSeverity())
	warnFailOnBelowMin(os.Stderr, failOn, minSeverity)
	var approveThreshold findings.Severity
	if opts.Approve {
		approveThreshold = approvalThreshold(os.Stderr, opts.ApproveBelow, failOn)
	}
	var rules houserules.Rules
	if opts.Config.GetHouseRules() {
		rules = readHouseRules(os.Stderr, opts, reviewDiff)
		settings.reviewTargets = rules.Targets
	}
	system := prompt.FormatReviewSystem(reviewer.Prompt, reviewInstructions, rules.Text, reviewDiff.Notes)
	if structured {
		system = prompt.FormatStructuredReviewSystem(reviewer.Prompt, reviewInstructions, rules.Text, reviewDiff.Notes, checking)
	}

	enclosingContext, err := prompt.FitReview(&reviewDiff, prompt.ReviewLimit{
		MaxTokens:  opts.Config.GetMaxPromptTokens(),
		System:     system,
		Structured: structured,
		Context: func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
			if !opts.Config.GetContextEnrichment() {
				return enclosing.Context{}, nil
			}

			return enclosing.ForReview(ctx, r)
		},
	})
	if err != nil {
		return err
	}
	if leftOut := enclosingContext.LeftOutSummary(); leftOut != "" {
		fmt.Fprintf(os.Stderr, "bark: warning: left out to fit max_prompt_tokens: %s\n", leftOut)
	}

	diff := reviewDiff.Diff
	// Secrets the diff adds are findings Bark makes itself, also those in
	// the part the limit cut; the model sees them masked (see redact.Wrap).
	var secrets []findings.Event
	if structured {
		diff = prompt.NumberDiffLines(diff)
	}
	if structured && !opts.DryRun {
		// One timeout for all the files it reads.
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		secrets = secretFindings(redact.Writer(os.Stderr),
			reviewDiff.WholeDiff(),
			hist.Findings,
			func(commit, path string) ([]byte, error) {
				return reviewDiff.PRFileAt(ctx, commit, path)
			})

		cancel()
	} else {
		// No finding will show the ones the model isn't sent.
		if warning := redact.LeftOutWarning(reviewDiff.WholeDiff(), reviewDiff.Diff); warning != "" {
			fmt.Fprintf(os.Stderr, "bark: warning: %s\n", warning)
		}
	}
	promptText := prompt.FormatReviewContent(reviewDiff.ContextHeader, reviewDiff.Stat, reviewDiff.Commits, diff, enclosingContext.Text)
	dropped := enclosingContext.DroppedSummary()

	if opts.DryRun {
		pricing, why := dryRunPricing(opts.Config, opts.Paths.Cache)
		dryRun(os.Stdout, os.Stderr, system, promptText, reviewDiff.Cut, dropped, checking, pricing, why)
		return nil
	}

	client, provider, err := llm_factory.New(context.Background(), opts.Config)
	if err != nil {
		return fmt.Errorf("error creating LLM client: %w", err)
	}
	client = redact.Wrap(client, os.Stderr)

	llmCtx, llmCancel := context.WithTimeout(context.Background(), opts.Config.GetLLMTimeout(config.DefaultLLMTimeout))
	defer llmCancel()

	if checking {
		llmCtx = llm.WithWillShare(llmCtx)
	}

	model, _ := opts.Config.GetLLMModel()
	meter := meterCalls(client, opts.Paths.Cache, provider, model)
	client = meter
	defer printUsage(meter)

	logFields := []debuglog.Field{
		{Key: "provider", Value: provider},
		{Key: "model", Value: model},
		{Key: "reviewer", Value: reviewer.Name},
		{Key: "structured", Value: strconv.FormatBool(structured)},
		{Key: "house_rules", Value: houserules.LogField(opts.Config.GetHouseRules(), rules)},
	}
	if dropped != "" {
		logFields = append(logFields, debuglog.Field{Key: "enclosing_cut", Value: dropped})
	}
	debugLog, err := debuglog.Start(opts.Paths.State, "review", debuglog.Meta{
		Fields:  logFields,
		System:  system,
		Prompt:  promptText,
		Pricing: meter.Pricing(),
	})
	// Stderr, so the review on stdout stays clean for pipes.
	if err != nil {
		fmt.Fprintf(os.Stderr, "bark: debug log: %v\n", err)
	} else if debugLog != nil {
		fmt.Fprintf(os.Stderr, "bark: debug log: %s\n", debugLog.Path())
	}

	out := io.Writer(os.Stdout)
	if opts.JSON {
		// The Markdown goes nowhere; the report is written once the
		// review is done.
		out = io.Discard
	}
	// Before the review, so a streamed one starts with it too.
	if note := partialReviewNote(reviewDiff.Cut); note != "" {
		fmt.Fprintf(os.Stderr, "bark: warning: %s\n", reviewDiff.Cut.Summary())
		_, _ = fmt.Fprintln(out, note)
	}
	if opts.Stream && len(secrets) > 0 {
		// First, as the most severe findings; the rest stream after them.
		_, _ = fmt.Fprint(out, findings.Markdown(secrets))
	}
	var output string
	var truncated bool
	if opts.Stream {
		output, truncated, err = streamResponse(llmCtx, client, system, promptText, out, structured, minSeverity, debugLog)
	} else {
		output, truncated, err = fullResponse(llmCtx, client, system, promptText, debugLog)
	}
	meter.Mark("review")
	if err != nil {
		return err
	}
	if truncated {
		warnTruncated("review", "it ends early and may be missing findings")
	}

	// The threads of Bark's earlier inline comments that its check may
	// find fixed, and resolve once the review is posted.
	maps := newLineMaps(reviewDiff.PRHead())
	var threads []prreview.Thread
	var toCheck []check.Thread
	if opts.Comment && !opts.NoResolve && histOK {
		threads, toCheck = threadsToCheck(os.Stderr, hist, checking, reviewDiff.PRHead(), reviewDiff.Since, maps)
	}
	var verdicts threadVerdicts
	checked := 0

	var checkFn func([]findings.Event) ([]findings.Event, int)
	if checking {
		checkReview := check.Review{
			Client:        client,
			ReviewDiff:    reviewDiff,
			Diff:          diff,
			ReviewPrompt:  promptText,
			ReviewCode:    enclosingContext.Code,
			ReviewRelated: enclosingContext.Related,
			HouseRules:    rules.Text,
			Instructions:  reviewInstructions,
			LogDir:        opts.Paths.State,
			Provider:      provider,
			Model:         model,
			Pricing:       meter.Pricing(),
		}

		if !opts.Stream {
			// Nothing is shown before the check, so the intro and verdict
			// can still be rewritten to match it.
			checkReview.Persona = reviewer.Prompt
		}

		checkReview.Prior = hist.Findings
		if hint := sameLinesHint(os.Stderr, hist.Findings, lineMapper(maps)); hint != nil {
			checkReview.SameLines = func(fs []findings.Finding) map[int]findings.Finding {
				maps.fetchMissing(context.Background(), os.Stderr, prreview.DismissedCommits(fs, hist.Findings))
				return hint(fs)
			}
		}
		checkReview.Threads = toCheck
		checkReview.ExtraFindings = secrets

		checkFn = func(events []findings.Event) ([]findings.Event, int) {
			events, checked, verdicts = checkFindings(checkReview, events, minSeverity, meter, opts.Config.GetLLMTimeout(config.DefaultLLMTimeout))
			return events, checked
		}
	}

	events := finishReview(out, output, truncated, opts.Stream, structured, minSeverity, checkFn, secrets)
	if opts.JSON {
		// Before posting and fail_on, so the report is there whatever
		// they make of it. Every model call is made by now: posting makes
		// none.
		report := findings.NewReport(events, checked)
		report.Cost = meter.Cost()
		writeReport(os.Stdout, report, reviewDiff.Cut)
	}

	var post func() error
	if opts.Comment {
		post = func() error {
			scope := postScope(reviewDiff, truncated, reviewer.DisplayName(), model)
			// Before approving: a point fixed and resolved no longer
			// holds an incremental approval back.
			resolved := resolveFixed(os.Stderr, fixedThreads(threads, verdicts.fixed), scope.Head)
			hist.MarkResolved(resolved, scope.Head)
			still := stillThreads(threads, verdicts.still)

			// Outside the approval checks: later reviews need to know
			// whatever else holds an approval back, and without --approve
			// too.
			steered := steer(&scope, reviewDiff, opts.Approve, hist.StartOver)
			switch {
			case scope.Steered:
				fmt.Fprintln(os.Stderr, "bark: text in the pull request speaks to the reviewer, so this review may have missed something; every review covers these changes again until that text is gone")
			case steered != "":
				fmt.Fprintln(os.Stderr, "bark: text in the pull request speaks to the reviewer, so this review may have missed something; the next review with --approve covers the whole pull request")
			}

			approve := false
			if opts.Approve {
				var why string
				approve, why = approval(events, scope, hist, approveThreshold)
				if approve {
					approve, why = injectionApproval(steered, reviewDiff.PRCommits())
				}
				if approve {
					approve, why = stillApproval(still, approveThreshold)
				}
				if approve {
					approve, why = settings.result()
				}
				if !approve {
					fmt.Fprintf(os.Stderr, "bark: not approving: %s\n", why)
					// A later comment doesn't replace an approval on
					// GitHub; this one would stand for code Bark no
					// longer vouches for.
					withdrawApprovals(os.Stderr, hist.Approvals, scope.Head, why, prreview.Withdraw)
				}
			}
			replies := replyStillThere(os.Stderr, prreview.ReplyParams{
				Events:     events,
				Scope:      scope,
				History:    hist,
				Resolved:   resolved,
				Still:      still,
				NeedReview: approve,
			}, maps)
			if replies.NoReview {
				fmt.Fprintln(os.Stderr, "bark: no new review posted: it had nothing to add to the replies")
				return nil
			}
			events := replies.Events
			// An approval changes the pull request's review state, so it
			// is posted even when the review adds no new finding.
			if !approve && skipPost(os.Stderr, events, scope, hist) {
				return nil
			}
			postCtx, postCancel := context.WithTimeout(context.Background(), gitTimeout)
			defer postCancel()
			result, err := prreview.Post(postCtx, opts.PR, withPartialNote(events, reviewDiff.Cut), reviewDiff.CommentDiff(),
				scope, approve)
			if err != nil {
				return err
			}
			if result.Fallback {
				fmt.Fprintln(os.Stderr, "bark: GitHub rejected the inline comments; posted every finding in the review body instead")
			}
			if result.ApprovalErr != nil {
				fmt.Fprintf(os.Stderr, "bark: warning: GitHub refused to approve the pull request, so the review was posted as a comment: %v\n", result.ApprovalErr)
			}
			kind := "review"
			if result.Approved {
				kind = "approving review"
			}
			fmt.Fprintf(os.Stderr, "bark: posted %s with %d inline comment(s): %s\n", kind, result.Inline, result.URL)
			return nil
		}
	}
	return concludeReview(os.Stderr, events, failOn, settingsWhy(), post)
}

// FailOnExitCode is the exit status of a review that fails its fail_on
// threshold. Every other error exits 1, so CI can tell a blocked merge from
// Bark failing.
const FailOnExitCode = 3

// FailOnError is returned by a review that kept findings at or above its
// fail_on severity, or that ran on a pull request that changes Bark's own
// settings (Settings says which, as settingsGate does).
type FailOnError struct {
	Threshold findings.Severity
	Findings  []findings.Finding
	Settings  string
}

func (e *FailOnError) Error() string {
	if len(e.Findings) == 0 {
		if e.Threshold == "" {
			// The check ran on the base's fail_on, which the pull
			// request's own config dropped.
			return e.Settings
		}
		return fmt.Sprintf("%s (fail_on %s)", e.Settings, e.Threshold)
	}
	msg := fmt.Sprintf("%d finding(s) at or above %s severity (fail_on %s)", len(e.Findings), e.Threshold, e.Threshold)
	if e.Settings != "" {
		msg += "; and " + e.Settings
	}
	return msg
}

// concludeReview posts the review (if post is not nil), then fails it if
// it kept findings at or above failOn, or if settings (settingsGate's
// reason) isn't empty. Posting comes first, so a review that blocks a merge
// is still on the pull request; a failed post is returned instead of the
// gate's result.
func concludeReview(w io.Writer, events []findings.Event, failOn findings.Severity, settings string, post func() error) error {
	if post != nil {
		if err := post(); err != nil {
			return err
		}
	}
	err := gate(w, events, failOn)
	if settings == "" {
		return err
	}
	_, _ = fmt.Fprintf(w, "bark: failing: %s\n", settings)
	failErr, ok := errors.AsType[*FailOnError](err)
	if !ok {
		failErr = &FailOnError{Threshold: failOn}
	}
	failErr.Settings = settings
	return failErr
}

// settingsGate returns why a pull request review with a fail_on gate
// (gated, see settingsGated) must fail it whatever it finds, or "" if it
// needn't: settings finds the pull request changes Bark's own settings, or
// couldn't tell. Those settings decide what the review reports, so a pull
// request could lower its own bar.
func settingsGate(gated bool, settings *settingsCheck) string {
	if !gated {
		return ""
	}
	if ok, why := settings.result(); !ok {
		return why
	}
	return ""
}

// settingsGated reports whether a review as opts asks has a fail_on gate
// that must check the pull request leaves Bark's settings alone. The
// pull request's own .bark/config.toml can't decide that alone, as it
// could drop fail_on along with the check: a fail_on from the flag, the
// user's own config or the .bark/config.toml its base branch has now
// (readBase reads it) counts too. A base Bark can't read counts as gated,
// and w says why.
func settingsGated(ctx context.Context, w io.Writer, opts ReviewOptions, readBase func(context.Context, string) ([]byte, bool, error)) bool {
	if opts.PR == "" {
		return false
	}
	if failOn, ok := opts.Config.FailOnOverride(); ok {
		// The flag beats any config, the base's too.
		return failOn != ""
	}
	if opts.Config.GetFailOn() != "" || opts.OtherRepository {
		// Another repository's pull request runs on the user's own
		// config, which the pull request can't change.
		return opts.Config.GetFailOn() != ""
	}
	content, found, err := readBase(ctx, config.RepoFile)
	var base config.RepoData
	if err == nil && found {
		base, err = config.ParseRepo(config.RepoFile, content)
	}
	if err != nil {
		_, _ = fmt.Fprintf(w, "bark: couldn't read fail_on from the %s the pull request's base has (%v); checking the pull request leaves Bark's settings alone\n",
			config.RepoFile, err)
		return true
	}
	return opts.Config.GetFailOnWithRepo(base) != ""
}

// settingsCheck decides, once, whether a pull request leaves Bark's own
// settings alone (see settingsApproval), so --approve and fail_on act on
// the same answer.
type settingsCheck struct {
	// list lists the files the whole pull request changes.
	list func(context.Context) ([]string, error)
	// read reads a file from the pull request's version of the repository.
	read       houserules.ReadFunc
	houseRules bool
	// files is house_rules_files.
	files []string
	// timeout bounds listing the files and reading the rules.
	timeout time.Duration
	// reviewTargets are the targets of the rules the review loaded, which
	// the pull request's files may not lead to: say, a rules file above a
	// change a later commit reverted, which an incremental review reads.
	reviewTargets []string

	once sync.Once
	ok   bool
	why  string
}

func (c *settingsCheck) result() (bool, string) {
	c.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
		defer cancel()
		changed, err := c.list(ctx)
		var rules houserules.Rules
		if err == nil && c.houseRules {
			// The rules for every file the pull request changes, not
			// just the ones this review reads: a file they point to
			// counts wherever the change is, and a review of only the
			// latest commits, or of nothing, misses rules files above
			// the rest.
			rules = houserules.Load(ctx, c.read, houserules.Options{Files: c.files, Changed: changed})
			for _, t := range c.reviewTargets {
				if !slices.Contains(rules.Targets, t) {
					rules.Targets = append(rules.Targets, t)
				}
			}
			if ctx.Err() != nil {
				// Load skips files it can't read, and one it didn't get
				// to in time may point anywhere.
				c.ok, c.why = false, "Bark couldn't read the house rules in time, to check the pull request doesn't change a file they point to"
				return
			}
		}
		c.ok, c.why = settingsApproval(changed, err, c.houseRules, c.files, rules)
	})
	return c.ok, c.why
}

// gate returns a *FailOnError if events hold findings at or above failOn
// that Bark's check didn't doubt or find dismissed, and lists them on w. Repeats of points
// raised before count, since they're still in the code; when the check
// didn't run or failed, every finding counts.
func gate(w io.Writer, events []findings.Event, failOn findings.Severity) error {
	blocking := findings.Blocking(events, failOn)
	if len(blocking) == 0 {
		return nil
	}
	err := &FailOnError{Threshold: failOn, Findings: blocking}
	_, _ = fmt.Fprintf(w, "bark: failing: %s:\n", err.Error())
	for _, f := range blocking {
		where := f.File
		if where != "" && f.Line > 0 {
			where += ":" + strconv.Itoa(f.Line)
		}
		if where != "" {
			where += " "
		}
		note := ""
		if f.RaisedBefore != "" {
			note = " (raised before, still there)"
		}
		_, _ = fmt.Fprintf(w, "bark:   [%s] %s%s%s\n", strings.ToLower(strings.TrimSpace(string(f.Severity))), where, f.Title, note)
	}
	return err
}

// approvalThreshold is the severity from which a finding stops a review
// from approving: approveBelow, medium when empty, so findings below it
// (nits) are left as comments on an approval. A review that fails its
// fail_on gate doesn't approve, so a lower fail_on wins; when approveBelow
// was set above it, it says so on w.
func approvalThreshold(w io.Writer, approveBelow, failOn findings.Severity) findings.Severity {
	threshold := approveBelow
	if threshold == "" {
		threshold = findings.Medium
	}
	if failOn == "" || failOn.AtLeast(threshold) {
		return threshold
	}
	if approveBelow != "" {
		_, _ = fmt.Fprintf(w, "bark: warning: approve_below %s is above fail_on %s; a review with a finding at %s or above fails, so it doesn't approve either\n",
			approveBelow, failOn, failOn)
	}
	return failOn
}

// approval reports whether a review of scope with events, posted on a pull
// request whose earlier reviews recorded hist, approves it, or why not. It
// approves only a complete review (the whole diff seen, a verdict given,
// every finding read) that keeps no finding at or above threshold, counted
// as fail_on counts them. A review of only the changes since the last one
// doesn't see the code earlier findings were about, so it also needs every
// point raised earlier that mayBlock at threshold to have been dismissed,
// doubted by Bark's check, or resolved (by someone with write access or a
// bot, such as Bark once its check found it fixed).
func approval(events []findings.Event, scope prreview.Scope, hist prreview.History, threshold findings.Severity) (bool, string) {
	if scope.Partial {
		return false, "the review didn't see the whole change (the diff was cut to fit its limit, or the model's output ended early)"
	}
	if !slices.ContainsFunc(events, func(e findings.Event) bool { return e.Verdict != "" }) {
		return false, "the review has no verdict, so it may be incomplete"
	}
	if slices.ContainsFunc(events, func(e findings.Event) bool { return strings.HasPrefix(strings.TrimSpace(e.Text), "{") }) {
		return false, "Bark couldn't read one of the review's findings"
	}
	if blocking := findings.Blocking(events, threshold); len(blocking) > 0 {
		return false, fmt.Sprintf("the review kept %d finding(s) at or above %s severity", len(blocking), threshold)
	}
	if scope.Since != "" {
		open := 0
		for _, f := range hist.Findings {
			if f.Dismissed == "" && f.Doubt == "" && f.Resolved == "" && mayBlock(f, hist, threshold) {
				open++
			}
		}

		if open > 0 {
			unread := ""
			if hist.DismissalsErr != nil {
				unread = " (Bark couldn't read all of its replies, which may have raised a lower one)"
			}

			msg := fmt.Sprintf("it reviewed only the changes since the last review, and %d point(s) raised earlier on the pull request, at or above %s severity or of unknown severity%s, may still be open (review the whole pull request to check them again, or have someone with write access dismiss or resolve them)", open, threshold, unread)
			return false, msg
		}
	}
	return true, ""
}

// mayBlock reports whether f, a point of hist, is at or above threshold, or
// could be: its review recorded no severity, or Bark couldn't read all of
// its own replies, one of which may have raised it.
func mayBlock(f findings.Finding, hist prreview.History, threshold findings.Severity) bool {
	return f.Severity == "" || hist.DismissalsErr != nil || f.Severity.AtLeast(threshold)
}

// settingsApproval reports whether a pull request that changes the paths
// changed (or listErr, if they couldn't be listed) may be approved, or why
// not. Bark reads its repository config, review instructions, reviewer,
// .barkignore and house rules from the checkout under review, so a pull
// request that changes any of them could set its own bar: say, a higher
// min_severity, or instructions to report nothing. House rules count when
// houseRules is on: the files (as house_rules_files lists them) and the
// files rules points to.
func settingsApproval(changed []string, listErr error, houseRules bool, files []string, rules houserules.Rules) (bool, string) {
	if listErr != nil {
		return false, fmt.Sprintf("Bark couldn't list the files the pull request changes, to check it doesn't change Bark's own settings: %v", listErr)
	}
	var hits []string
	for _, p := range changed {
		// Every part, not just the folders: a symlink named .bark is
		// listed as itself, not as the files under it.
		parts := strings.Split(p, "/")
		switch {
		case slices.Contains(parts, ".bark"), path.Base(p) == git.IgnoreFileName,
			houseRules && (houserules.IsRulesFile(p, files) || slices.Contains(rules.Targets, p)):
			hits = append(hits, p)
		}
	}
	if len(hits) == 0 {
		return true, ""
	}
	which := hits[0]
	if len(hits) > 1 {
		which = strings.Join(hits[:len(hits)-1], ", ") + " and " + hits[len(hits)-1]
	}
	return false, fmt.Sprintf("the pull request changes %s, which Bark reads from the pull request's own checkout to decide how to review it; a person needs to approve it", which)
}

// warnFailOnBelowMin says on w when fail_on is less severe than
// min_severity: findings below min_severity are dropped before the gate
// sees them, so the effective threshold is min_severity.
func warnFailOnBelowMin(w io.Writer, failOn, minSeverity findings.Severity) {
	if failOn == "" || minSeverity == "" || failOn.AtLeast(minSeverity) {
		return
	}
	_, _ = fmt.Fprintf(w, "bark: warning: fail_on %s is below min_severity %s; findings below %s are left out, so only those at %s or above can fail the review\n",
		failOn, minSeverity, minSeverity, minSeverity)
}

// RunCommit generates a commit message and writes it to stdout.
func RunCommit(opts CommitOptions) error {
	var diff, branch string

	if opts.Diff == nil {
		gitCtx, gitCancel := context.WithTimeout(context.Background(), gitTimeout)
		defer gitCancel()

		var err error
		diff, err = git.GetWorkingTreeDiff(gitCtx, opts.All)
		if err != nil {
			return err
		}
		// A piped diff may not come from the current branch, so only name it
		// when the diff is the working tree's.
		branch, _ = git.GetCurrentBranch(gitCtx)
	} else {
		diff = *opts.Diff
	}

	if diff == "" {
		if opts.Diff == nil {
			gitCtx, gitCancel := context.WithTimeout(context.Background(), gitTimeout)
			defer gitCancel()
			if ignored := git.WorkingTreePaths(gitCtx, opts.All); len(ignored) > 0 {
				return errors.New(git.CommitIgnoredOnly(opts.All, ignored))
			}
		}
		return fmt.Errorf("no changes to generate a commit message for")
	}

	rootCtx, rootCancel := context.WithTimeout(context.Background(), gitTimeout)
	defer rootCancel()

	commitInstructions, err := utils.GetInstructions(git.RootPath(rootCtx, ".bark/commit.md"), opts.Config.GetCommitInstructions)
	if err != nil {
		return err
	}
	commitSystem := prompt.FormatCommitSystem(commitInstructions, opts.Hint)

	client, err := newMeteredClient(opts.Config)
	if err != nil {
		return err
	}
	defer printUsage(client)

	llmCtx, llmCancel := context.WithTimeout(context.Background(), opts.Config.GetLLMTimeout(config.DefaultTextTimeout))
	defer llmCancel()

	result, err := client.Generate(llmCtx, commitSystem, prompt.FormatCommitContent(branch, diff))
	if err != nil {
		return fmt.Errorf("error generating commit message: %w", err)
	}
	if result.Truncated {
		warnTruncated("commit message", "it may be incomplete")
	}

	fmt.Print(utils.RemoveCodeFences(result.Content))
	fmt.Println()

	return nil
}

// RunPR generates a PR description and writes it to stdout.
func RunPR(opts PROptions) error {
	rootCtx, rootCancel := context.WithTimeout(context.Background(), gitTimeout)
	defer rootCancel()

	prInstructions, err := instructions.ResolvePR(rootCtx, opts.Instructions, opts.Config.GetPRInstructions)
	if err != nil {
		return err
	}

	var change git.ReviewDiff

	switch {
	case opts.Diff != nil:
		// The deprecated max_diff_tokens doesn't apply to a piped diff;
		// max_prompt_tokens does, below.
		change = git.PipedDiff(*opts.Diff, git.DiffLimit{})
	default:
		gitCtx, gitCancel := context.WithTimeout(context.Background(), gitTimeout)
		defer gitCancel()

		var err error
		if opts.PR != "" {
			change, err = git.GetPRInfo(gitCtx, opts.PR)
		} else {
			var branchInfo *git.BranchInfo
			branchInfo, err = git.GetBranchInfo(gitCtx, opts.Branch, git.LimitFrom(opts.Config))
			if err == nil {
				change = branchInfo.Diff
			}
		}
		if err != nil {
			return err
		}
	}

	prSystem := prompt.FormatPRSystem(prInstructions)

	if err := prompt.FitPR(&change, prSystem, opts.Config.GetMaxPromptTokens()); err != nil {
		return err
	}
	if change.Cut != nil {
		fmt.Fprintf(os.Stderr, "bark: warning: %s\n", change.Cut.DescribedSummary())
	}

	client, err := newMeteredClient(opts.Config)
	if err != nil {
		return err
	}
	defer printUsage(client)

	llmCtx, llmCancel := context.WithTimeout(context.Background(), opts.Config.GetLLMTimeout(config.DefaultTextTimeout))
	defer llmCancel()

	result, err := client.Generate(llmCtx, prSystem, git.FormatChange(change))
	if err != nil {
		return fmt.Errorf("error generating PR description: %w", err)
	}
	if result.Truncated {
		warnTruncated("PR description", "it may be incomplete")
	}

	fmt.Print(result.Content)
	fmt.Println()

	return nil
}

// streamResponse streams the review to out and returns the raw model output,
// and whether the model cut it off at its output limit.
// A structured review is rendered to Markdown as it arrives, without the
// findings less severe than minSeverity.
func streamResponse(ctx context.Context, client llm.LLM, system, promptText string, out io.Writer, structured bool, minSeverity findings.Severity, debugLog *debuglog.Log) (output string, truncated bool, err error) {
	// The reasoning goes to the debug log only: plain output may be posted
	// or read by programs, and never shows it.
	responseChan, errChan := client.Stream(debugLog.Context(ctx), system, promptText)

	renderer := findings.Renderer{Min: minSeverity}
	var text strings.Builder
	for chunk := range responseChan {
		debugLog.Reason(chunk.Reasoning)
		if chunk.Content == "" && chunk.Usage == nil && !chunk.Truncated {
			continue
		}
		text.WriteString(chunk.Content)
		truncated = truncated || chunk.Truncated
		debugLog.Write(chunk.Content, chunk.Usage)
		if structured {
			_, _ = fmt.Fprint(out, renderer.Write(chunk.Content))
		} else {
			_, _ = fmt.Fprint(out, chunk.Content)
		}
	}
	if structured {
		_, _ = fmt.Fprint(out, renderer.Close())
	}
	_, _ = fmt.Fprintln(out)

	err = <-errChan
	debugLog.Finish(err)
	if err != nil {
		return "", false, fmt.Errorf("error during review: %w", err)
	}

	return text.String(), truncated, nil
}

// finishReview writes what's left of the review to out once the model is
// done, and returns its events (nil for a free-text review). A streamed
// review is already on out; a whole one is written now. checkFn, if not nil,
// runs Bark's check on a structured review's findings: a whole review shows
// the doubted findings in a section of their own, a streamed one gets a
// report of them appended. Findings less severe than minSeverity are left
// out before the check, so they cost nothing to check, and again after it
// in case the check lowered any finding's severity below minSeverity.
// secrets are the findings Bark made itself for secrets the diff adds (see
// secretFindings): they go first among a structured review's events, after
// the check, which has nothing to doubt in them, and a streamed review has
// shown them before the model's output already. A truncated review ends with
// findings.TruncatedNote; a structured one also gets it as its last event,
// so a posted review says so too.
func finishReview(out io.Writer, output string, truncated, stream, structured bool, minSeverity findings.Severity, checkFn func([]findings.Event) ([]findings.Event, int), secrets []findings.Event) []findings.Event {
	if !structured {
		if !stream {
			_, _ = fmt.Fprintln(out, output)
		}
		if truncated {
			_, _ = fmt.Fprint(out, "\n"+findings.TruncatedNote)
		}
		return nil
	}

	events, below := findings.DropBelow(findings.Parse(output), minSeverity)
	var checked int
	var report string
	if checkFn != nil {
		events, checked = checkFn(events)
		// Before the secrets are added and before lowered findings are
		// dropped: it reports on what the check did to what was streamed.
		report = findings.CheckReport(events, checked, minSeverity)
		var lowered int
		events, lowered = findings.DropBelow(events, minSeverity)
		below += lowered
	}

	if below > 0 {
		fmt.Fprintf(os.Stderr, "bark: left out %d finding(s) below %s severity (min_severity)\n", below, minSeverity)
	}

	events = append(slices.Clone(secrets), events...)
	if truncated {
		events = append(events, findings.Event{Text: findings.TruncatedNote})
	}
	if stream {
		_, _ = fmt.Fprint(out, report)
		if truncated {
			_, _ = fmt.Fprint(out, findings.TruncatedNote)
		}
	} else {
		_, _ = fmt.Fprintln(out, findings.Markdown(events))
	}
	return events
}

// fullResponse returns the whole review once it is complete, and whether the
// model cut it off at its output limit.
func fullResponse(ctx context.Context, client llm.LLM, system, promptText string, debugLog *debuglog.Log) (output string, truncated bool, err error) {
	response, err := client.Generate(debugLog.Context(ctx), system, promptText)
	debugLog.Reason(response.Reasoning)
	debugLog.Write(response.Content, response.Usage)
	debugLog.Finish(err)
	if err != nil {
		return "", false, fmt.Errorf("error during review: %w", err)
	}
	return response.Content, response.Truncated, nil
}

// checkFindings runs Bark's check on the findings in events, and on the open
// threads of r, and returns the events with the doubted findings marked,
// how many findings were checked, and what it found of the threads. The
// check may take up to timeout. Progress and errors go to stderr; if the
// check fails, events are returned with every finding marked unchecked.
//
// Without findings, the check still runs for the threads, as the next
// review's diff starts after a fix in this one. It doesn't run with neither
// findings nor threads, or when all it has are threads whose code didn't
// change and the diff has no code that could show a fix (check.AddsNewCode).
func checkFindings(r check.Review, events []findings.Event, minSeverity findings.Severity, meter *prices.Meter, timeout time.Duration) ([]findings.Event, int, threadVerdicts) {
	n := check.Count(events)
	if n == 0 && len(r.Threads) == 0 {
		return events, 0, threadVerdicts{}
	}

	onlyElsewhere := n == 0 && !slices.ContainsFunc(r.Threads, func(t check.Thread) bool { return !t.Elsewhere })
	if onlyElsewhere && !check.AddsNewCode(r.Diff) {
		fmt.Fprintf(os.Stderr, "bark: left %d open thread(s) unchecked: their code didn't change, and this run's diff adds no new code that could fix them\n", len(r.Threads))
		return events, 0, threadVerdicts{}
	}

	what := fmt.Sprintf("%d finding(s)", n)
	if len(r.Threads) > 0 {
		what += fmt.Sprintf(" and %d open thread(s)", len(r.Threads))
	}
	fmt.Fprintf(os.Stderr, "bark: checking %s against the code...\n", what)

	r.OnLog = func(path string, err error) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "bark: debug log: %v\n", err)
		} else {
			fmt.Fprintf(os.Stderr, "bark: debug log: %s\n", path)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	res, err := r.Run(ctx, events)
	meter.Mark("check")
	unreadableSummary(os.Stderr, res.Unreadable)
	if err != nil {
		var left []string
		if n > 0 {
			left = append(left, "the findings are unchecked")
		}
		if len(r.Threads) > 0 {
			left = append(left, "no thread is resolved")
		}
		fmt.Fprintf(os.Stderr, "bark: %v; %s\n", err, strings.Join(left, ", and "))
		return findings.MarkUnchecked(events, "it failed."), 0, threadVerdicts{}
	}
	if n > 0 {
		fmt.Fprint(os.Stderr, checkSummary(res))
	}
	if len(r.Threads) > 0 {
		threadSummary(os.Stderr, r.Threads, res)
	}

	// The intro and verdict were written before the check; rewrite them if
	// they may no longer hold (check.NeedsRevision). The rewrite is a call
	// of its own, with a timeout of its own.
	if r.Revises(res.Events, minSeverity) {
		fmt.Fprintln(os.Stderr, "bark: rewriting the intro and verdict to match the checked findings...")
	}

	reviseCtx, reviseCancel := context.WithTimeout(context.Background(), timeout)
	defer reviseCancel()
	rev, err := r.Revise(reviseCtx, res.Events, minSeverity)
	meter.Mark("verdict rewrite")

	switch {
	case err != nil:
		fmt.Fprintf(os.Stderr, "bark: %v; keeping the original\n", err)
	case rev.Revised:
		fmt.Fprintln(os.Stderr, "bark: rewrote the intro and verdict to match the checked findings")
	}

	return rev.Events, res.Checked, threadVerdicts{fixed: res.Fixed, still: res.Still}
}

// checkSummary is the stderr line saying what the check kept. Kept means
// counted for fail_on: neither doubted nor dismissed on the pull request.
// Repeats of points raised before are kept: they're still in the code,
// only not posted again. Findings the check gave no verdict on are kept
// unchecked.
func checkSummary(res check.Result) string {
	s := fmt.Sprintf("bark: the check kept %d of %d finding(s)", res.Checked-res.Doubted-res.Dismissed, res.Checked)
	if res.RaisedBefore > 0 {
		s += fmt.Sprintf("; %d raised before on this pull request, not posted again", res.RaisedBefore)
	}
	if res.Escalated > 0 {
		s += fmt.Sprintf("; %d raised before at a lower severity, reported again", res.Escalated)
	}
	if res.Dismissed > 0 {
		s += fmt.Sprintf("; %d dismissed on this pull request, not posted", res.Dismissed)
	}
	if res.Unchecked > 0 {
		s += fmt.Sprintf("; it gave no verdict on %d finding(s), they're unchecked", res.Unchecked)
	}
	return s + "\n"
}

// sameLinesHint returns the check's hook that finds the findings on lines
// of a point dismissed on the pull request (in prior) that haven't changed
// since (see prreview.DismissedOnLines), warning on w about lookups that
// failed. It's nil without mapLines (no pull request head to compare with).
func sameLinesHint(w io.Writer, prior []findings.Finding, mapLines prreview.MapLines) func([]findings.Finding) map[int]findings.Finding {
	if mapLines == nil {
		return nil
	}
	return func(fs []findings.Finding) map[int]findings.Finding {
		hint, err := prreview.DismissedOnLines(fs, prior, mapLines)
		if err != nil {
			_, _ = fmt.Fprintf(w, "bark: warning: couldn't match some dismissed points by line: %v\n", err)
		}
		return hint
	}
}

// lineMapper maps lines from the commits of earlier reviews to head with
// maps. It's nil without a head.
func lineMapper(maps *lineMaps) prreview.MapLines {
	if maps.head == "" {
		return nil
	}

	// The lookups whose failure was reported.
	reported := map[string]bool{}

	return func(commit, path string, start, end int) (int, int, bool, error) {
		m, err := maps.get(commit, path)
		if err != nil {
			if key := commit + "\x00" + path; !reported[key] {
				reported[key] = true
				return 0, 0, false, err
			}
			return 0, 0, false, nil
		}

		s, e, ok := m.Map(start, end)
		return s, e, ok, nil
	}
}

// reviewDiffParams names the change opts' source flags ask for, all of a
// pull request included.
func reviewDiffParams(opts ReviewOptions) git.ReviewDiffParams {
	var params git.ReviewDiffParams
	switch {
	case opts.PR != "":
		params = git.PRDiff(opts.PR)
		if opts.WithPRDescription {
			params = params.WithPRDescription()
		}
	case opts.Branch != "":
		params = git.BranchDiff(opts.Branch)
	case opts.Hash != "":
		params = git.CommitDiff(opts.Hash)
	default:
		params = git.WorkingTreeDiff(opts.Staged)
	}

	return params
}

// readHouseRules returns the house rules that apply to r, the diff of opts'
// source, and writes what is wrong with them to w.
func readHouseRules(w io.Writer, opts ReviewOptions, r git.ReviewDiff) houserules.Rules {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	read := r.RepoFile
	if opts.Diff != nil {
		// A diff from stdin has no version; read the working tree.
		read = func(ctx context.Context, path string) ([]byte, error) {
			return git.GetFileContent(ctx, "", path)
		}
	}

	rules := houserules.ForReview(ctx, read, r.Diff, opts.Config.GetHouseRulesFiles())
	for _, warning := range rules.Warnings() {
		_, _ = fmt.Fprintf(w, "bark: warning: %s\n", warning)
	}

	return rules
}

// needsHistory reports whether a review as opts asks reads Bark's earlier
// reviews of its pull request: to review only what's new (incremental), to
// set repeats aside (checking), or to withdraw earlier approvals, which
// --approve may do whatever it reviews.
func needsHistory(opts ReviewOptions, checking, incremental bool) bool {
	return opts.PR != "" && (incremental || checking || (opts.Comment && opts.Approve))
}

// concludeNothing ends a review that has nothing to review. Bark's settings
// still need checking (settingsWhy, settings): for the fail_on gate, and,
// with --comment --approve, for Bark's earlier approvals at head, which a
// review that read the old ones made. A dry run changes nothing on GitHub
// and fails nothing, as when it has something to review.
func concludeNothing(w io.Writer, opts ReviewOptions, settings *settingsCheck, approvals []prreview.Approval, head string,
	withdraw withdrawFunc, failOn findings.Severity, settingsWhy func() string,
) error {
	if opts.DryRun {
		return nil
	}
	withdrawForSettings(w, opts.Comment && opts.Approve, settings, approvals, head, withdraw)
	return concludeReview(w, nil, failOn, settingsWhy(), nil)
}

// readHistory returns what Bark's earlier reviews of pull request pr
// recorded: the findings they raised, for the check to drop repeats of
// (when checking), and where the last one says the next review can start
// (when incremental). If they can't be read, the review goes on without
// them, and ok is false.
func readHistory(pr string, checking, incremental bool) (h prreview.History, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	h, err := prreview.ReadHistory(ctx, pr)
	historyNote(os.Stderr, h, err, checking, incremental)
	return h, err == nil
}

// historyNote says on w what reading the earlier reviews of a pull request
// means for this review, mentioning only what it uses them for.
func historyNote(w io.Writer, h prreview.History, err error, checking, incremental bool) {
	if err != nil {
		var without []string
		if checking {
			without = append(without, "repeats of earlier findings won't be set aside")
		}
		if incremental {
			without = append(without, "the whole pull request is reviewed")
		}
		if len(without) == 0 {
			_, _ = fmt.Fprintf(w, "bark: %v\n", err)
			return
		}
		_, _ = fmt.Fprintf(w, "bark: %v; %s\n", err, strings.Join(without, ", and "))
		return
	}
	if h.ReviewersErr != nil {
		whole := ""
		if incremental {
			whole = ", and the whole pull request is reviewed"
		}
		_, _ = fmt.Fprintf(w, "bark: warning: %v; reviews they posted are left out%s\n", h.ReviewersErr, whole)
	}
	if h.ResolversErr != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: %v; points whose threads they resolved count as open\n", h.ResolversErr)
	}
	if !checking {
		return
	}
	if len(h.Findings) > 0 {
		dismissed := ""
		if n := h.Dismissed(); n > 0 {
			dismissed = fmt.Sprintf("; %d dismissed", n)
		}
		_, _ = fmt.Fprintf(w, "bark: earlier reviews of this pull request raised %d finding(s)%s\n", len(h.Findings), dismissed)
	}
	if h.DismissalsErr != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: %v; some dismissals (👎 or \"won't fix\") and Bark's own replies may be missed\n", h.DismissalsErr)
	}
}

// skipPost reports whether a review of scope with events should not be
// posted, because it adds nothing to the last review in hist (see
// prreview.NothingNew), and says so on w. The review is still shown, and
// fail_on still applies to it.
func skipPost(w io.Writer, events []findings.Event, scope prreview.Scope, hist prreview.History) bool {
	if !prreview.NothingNew(events, scope, hist) {
		return false
	}
	why := "no findings"
	for _, e := range events {
		if e.Finding != nil {
			why = "every finding repeats a point raised before or dismissed"
			break
		}
	}
	for _, e := range events {
		if e.Finding != nil && e.Finding.Doubt != "" {
			why += ", or was doubted by the check"
			break
		}
	}
	_, _ = fmt.Fprintf(w, "bark: not posted: nothing new since the last review at %s: %s\n", hist.Head[:min(7, len(hist.Head))], why)
	return true
}

// postScope is what a posted review of r covered, and who made it: the
// reviewer's name for its heading and the model for its footer. truncated
// says the model's output ended early.
func postScope(r git.ReviewDiff, truncated bool, reviewer, model string) prreview.Scope {
	return prreview.Scope{
		Reviewer: reviewer,
		Model:    model,
		Head:     r.PRHead(),
		Base:     r.PRMergeBase(),
		Since:    r.Since,
		Partial:  r.Cut != nil || truncated,
	}
}

// ignoredNote ends the errors about a diff that may be empty because every
// file it changes is ignored.
const ignoredNote = "files .barkignore or .gitignore leave out aren't reviewed"

// emptyDiffError says why opts' source gave r an empty diff, and what to
// review instead where that's clear.
func emptyDiffError(opts ReviewOptions, r git.ReviewDiff) error {
	switch {
	case opts.Diff != nil:
		return fmt.Errorf("nothing to review: the diff from stdin is empty")
	case opts.PR != "":
		return fmt.Errorf("nothing to review: pull request #%s changes no file Bark reviews (%s)", opts.PR, ignoredNote)
	case opts.Branch != "" && len(r.Commits) == 0:
		return fmt.Errorf("nothing to review: HEAD has no commits that %s doesn't have, and uncommitted changes aren't part of a branch diff; "+
			"use --changes or --staged to review them", opts.Branch)
	case opts.Branch != "":
		return fmt.Errorf("nothing to review: the commits since %s change no file Bark reviews (%s)", opts.Branch, ignoredNote)
	case opts.Hash != "":
		return fmt.Errorf("nothing to review: commit %s changes no file Bark reviews (%s)", opts.Hash, ignoredNote)
	case opts.Staged:
		return fmt.Errorf("nothing to review: no staged changes to review (%s); stage some with git add, or use --changes to review every uncommitted change", ignoredNote)
	default:
		return fmt.Errorf("nothing to review: no uncommitted changes to review (%s); use --branch <base> to review this branch's commits, or --hash for one commit", ignoredNote)
	}
}

// ignoredOnlyNote says that r, the diff of opts' source, is empty because
// every file it changes is one Bark ignores.
func ignoredOnlyNote(opts ReviewOptions, r git.ReviewDiff) string {
	var what string
	switch {
	case opts.PR != "":
		what = fmt.Sprintf("pull request #%s changes", opts.PR)
	case opts.Branch != "":
		what = fmt.Sprintf("the commits since %s change", opts.Branch)
	case opts.Hash != "":
		what = fmt.Sprintf("commit %s changes", opts.Hash)
	case opts.Staged:
		what = "the staged changes touch"
	default:
		what = "the uncommitted changes touch"
	}
	return "bark: " + r.IgnoredOnly(what)
}

// capitalise returns s with its first letter in upper case.
func capitalise(s string) string {
	if s == "" {
		return s
	}
	r, size := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[size:]
}

// nothingToReview is the output of a review with nothing to review: no
// changes since the last review of r's pull request, or only to files
// Bark ignores.
func nothingToReview(r git.ReviewDiff) string {
	short := r.Since[:min(7, len(r.Since))]
	if len(r.Commits) > 0 {
		return fmt.Sprintf("Nothing to review: the changes since the last review at `%s` touch only files Bark ignores.", short)
	}
	return fmt.Sprintf("Nothing to review: nothing changed since the last review at `%s`.", short)
}

// noteReviewScope says on w whether the review of a pull request covers it
// all or only what changed since the last review at recorded, and why.
func noteReviewScope(w io.Writer, full bool, recorded string, r git.ReviewDiff) {
	short := func(sha string) string { return sha[:min(7, len(sha))] }
	switch {
	case r.Since != "" && r.Diff == "" && len(r.Commits) > 0:
		_, _ = fmt.Fprintf(w, "bark: the %d commit(s) since the last review at %s change only files Bark ignores, so there's nothing to review (--full reviews the whole pull request)\n", len(r.Commits), short(r.Since))
	case r.Since != "" && r.Diff == "":
		_, _ = fmt.Fprintf(w, "bark: nothing changed since the last review at %s, so there's nothing to review (--full reviews the whole pull request)\n", short(r.Since))
	case r.Since != "":
		_, _ = fmt.Fprintf(w, "bark: reviewing only the changes since the last review at %s (%d commit(s))\n", short(r.Since), len(r.Commits))
	case full:
		_, _ = fmt.Fprintln(w, "bark: full review (--full)")
	case recorded == "":
		_, _ = fmt.Fprintln(w, "bark: full review: no earlier Bark review of this pull request recorded the commit it reviewed")
	case r.FullReason != "":
		_, _ = fmt.Fprintf(w, "bark: full review: %s\n", r.FullReason)
	}
}

// ReviewerPrefix starts the message naming the reviewer of a review. The
// review action reads the name from it for the heading of its comment and
// its "Reviewed by" label, so keep them in step.
const ReviewerPrefix = "bark: reviewer: "

// ReviewerFilePrefix starts the message naming the file a reviewer was
// read from, which has no name a review shows. The review action reads it
// as "no name": without either line, it takes the Bark it runs for one from
// before them and looks the reviewer up by name, which a file named like a
// reviewer would fool.
const ReviewerFilePrefix = "bark: reviewer file: "

// noteReviewer names r on w: its name if it has one a review shows (see
// reviewers.Reviewer.DisplayName), or else the file it was read from,
// quoted so a line break in its path can't start a line of its own.
func noteReviewer(w io.Writer, r *reviewers.Reviewer) {
	if name := r.DisplayName(); name != "" {
		_, _ = fmt.Fprintf(w, "%s%s\n", ReviewerPrefix, name)
		return
	}
	_, _ = fmt.Fprintf(w, "%s%q\n", ReviewerFilePrefix, r.Path)
}

// resolveReviewer loads a reviewer from a file path, by name, or from the
// .bark/reviewer.md at the repository's root if repoFiles.
func resolveReviewer(name, storage string, byName, repoFiles bool) (*reviewers.Reviewer, error) {
	if name != "" {
		if _, err := os.Stat(name); err == nil && !byName {
			return reviewers.FromFile(name)
		}
		reviewerList, err := reviewers.Get(storage)
		if err != nil {
			return nil, fmt.Errorf("error loading reviewers: %w", err)
		}
		r, err := reviewers.Find(name, reviewerList)
		if err != nil {
			return nil, fmt.Errorf("resolving reviewer: %w", err)
		}
		return r, nil
	}

	if repoFiles {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		defer cancel()
		reviewer, err := reviewers.FromRepo(ctx)
		if err == nil || !errors.Is(err, os.ErrNotExist) {
			return reviewer, err
		}
	}

	if !repoFiles {
		return nil, errors.New("reviewer is required in plain mode (use --as, or preferred_reviewers in your own config: the checked-out repository's .bark files don't apply to another repository's pull request)")
	}
	return nil, errors.New("reviewer is required in plain mode (use --as or add .bark/reviewer.md)")
}

// resolveInstructions returns the review instructions given by the
// --instructions values (see instructions.Resolve), or the
// .bark/review.md at the repository's root when there are none and repoFiles.
func resolveInstructions(values []string, storage string, repoFiles bool) (string, error) {
	if len(values) > 0 {
		saved, _ := instructions.Get(storage)
		return instructions.Resolve(values, saved)
	}
	if !repoFiles {
		return "", nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	return utils.ReadLocalOverride(git.RootPath(ctx, ".bark/review.md"))
}

// newMeteredClient creates the configured model's client, counting what its
// calls cost when there are prices for the model and their prompt-cache
// usage (see meterCalls).
func newMeteredClient(cfg config.Config) (*prices.Meter, error) {
	client, provider, err := llm_factory.New(context.Background(), cfg)
	if err != nil {
		return nil, fmt.Errorf("error creating LLM client: %w", err)
	}
	client = redact.Wrap(client, os.Stderr)
	p, err := config.Paths()
	if err != nil {
		return prices.NewMeter(client, nil), nil
	}
	model, _ := cfg.GetLLMModel()
	return meterCalls(client, p.Cache, provider, model), nil
}

// Headings that set the dry run's prompts apart, unlike any line of the
// prompts themselves (which use Markdown headings).
const (
	dryRunSystemHeading = "===== bark dry run: system prompt ====="
	dryRunPromptHeading = "===== bark dry run: prompt ====="
)

// dryRun writes to out the system prompt and prompt a review would send,
// masked as they would be sent, and to log (stderr) what they would cost:
// their size in tokens and, with pricing, the price of that input. why says
// why there's no pricing. Output, thinking and the check's call can't be
// known before the review runs, so they aren't counted. dropped, if not
// empty, lists the context the line cap and max_prompt_tokens left out (see
// enclosing.Context.DroppedSummary).
func dryRun(out, log io.Writer, system, promptText string, cut *git.DiffCut, dropped string, checking bool, pricing *prices.Pricing, why string) {
	system, promptText = redact.Wrap(nil, log).Mask(system, promptText)
	if cut != nil {
		_, _ = fmt.Fprintf(log, "bark: warning: %s\n", cut.Summary())
	}
	if dropped != "" {
		_, _ = fmt.Fprintf(log, "bark: dry run: %s\n", dropped)
	}

	_, _ = fmt.Fprintf(out, "%s\n%s\n\n%s\n%s\n", dryRunSystemHeading, strings.TrimRight(system, "\n"),
		dryRunPromptHeading, strings.TrimRight(promptText, "\n"))

	systemTokens, promptTokens := tokens.Estimate(len(system)), tokens.Estimate(len(promptText))
	input := systemTokens + promptTokens
	_, _ = fmt.Fprintf(log, "bark: dry run: no model call made; the review would send about %d input tokens (system prompt %d, prompt %d, at %.1f characters a token)\n",
		input, systemTokens, promptTokens, tokens.CharsPerToken)

	notCounted := "output and thinking aren't counted"
	if checking {
		notCounted = "output, thinking and the check's call aren't counted"
	}
	if pricing == nil {
		_, _ = fmt.Fprintf(log, "bark: dry run: no cost estimate: %s\n", why)
		return
	}

	from := "prices from " + pricing.Date
	if pricing.Routed {
		from = "list prices from " + pricing.Date + "; the host OpenRouter picks may charge a different price"
	}

	usd := pricing.Cost(llm.Usage{InputTokens: int64(input)})
	_, _ = fmt.Fprintf(log, "bark: dry run: that input would cost about %s (%s); %s\n",
		prices.FormatUSD(usd), from, notCounted)
}

// dryRunPricing returns the prices of the model cfg would review with, or
// nil and why there are none. It needs no credentials: a dry run makes no
// call, so OpenRouter's list prices stand in for the cost it would report.
func dryRunPricing(cfg config.Config, cacheDir string) (*prices.Pricing, string) {
	provider, err := llm_factory.Provider(cfg)
	if err != nil {
		return nil, err.Error()
	}

	model, err := cfg.GetLLMModel()
	if err != nil {
		return nil, err.Error()
	}

	pricing, err := prices.ListPrice(cacheDir, provider, model)
	if err != nil {
		return nil, err.Error()
	}

	if pricing == nil {
		if provider == "ollama" {
			return nil, "Ollama runs locally and has no prices"
		}
		return nil, "no prices file; run bark prices to download one"
	}

	return pricing, ""
}

// meterCalls wraps client to count its token and prompt-cache usage, and
// what its calls cost when the repo's or cacheDir's prices file lists the
// model. A prices file that can't be read, or doesn't list the model, is a
// warning: the command goes on without costs.
func meterCalls(client llm.LLM, cacheDir, provider, model string) *prices.Meter {
	pricing, err := prices.For(cacheDir, provider, model)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bark: %v; costs won't be shown\n", err)
		pricing = nil
	}
	return prices.NewMeter(client, pricing)
}

// printUsage writes what the calls cost, their prompt-cache usage, and how
// long they took to stderr, each only when there is something to report.
func printUsage(meter *prices.Meter) {
	if s := meter.Summary(); s != "" {
		fmt.Fprintf(os.Stderr, "bark: %s\n", s)
	}

	if s := meter.CacheSummary(); s != "" {
		fmt.Fprintf(os.Stderr, "bark: %s\n", s)
	}

	if s := meter.TimeSummary(); s != "" {
		fmt.Fprintf(os.Stderr, "bark: %s\n", s)
	}
}

// warnTruncated tells the user on stderr, which stays out of pipes, that the
// model cut what off at its output limit.
func warnTruncated(what, consequence string) {
	fmt.Fprintf(os.Stderr, "bark: warning: the model reached its output limit, so the %s was cut off; %s\n", what, consequence)
}

// warnReviewDiff writes the warnings about the diff to w (stderr).
func warnReviewDiff(w io.Writer, r git.ReviewDiff) {
	for _, warning := range r.Warnings {
		_, _ = fmt.Fprintf(w, "bark: warning: %s\n", warning)
	}
}

// partialReviewNote returns the note that starts a review of a diff cut to
// fit its limit, or "" if cut is nil.
func partialReviewNote(cut *git.DiffCut) string {
	if cut == nil {
		return ""
	}
	return findings.PartialReviewNote(cut.Summary())
}

// writeReport writes r to w as one line of JSON, with how much of the diff
// was reviewed if cut isn't nil.
func writeReport(w io.Writer, r findings.Report, cut *git.DiffCut) {
	if cut != nil {
		r.Partial = cut.Summary()
	}
	enc := json.NewEncoder(w)
	// Code reads as written: `<-ch`, not `\u003c-ch`.
	enc.SetEscapeHTML(false)
	// A Report has nothing to fail on but w, which Bark writes to as best
	// it can everywhere.
	_ = enc.Encode(r)
}

// withPartialNote returns events with the note about the cut diff first, or
// events as they are if cut is nil.
func withPartialNote(events []findings.Event, cut *git.DiffCut) []findings.Event {
	note := partialReviewNote(cut)
	if note == "" {
		return events
	}
	return append([]findings.Event{{Text: note}}, events...)
}
