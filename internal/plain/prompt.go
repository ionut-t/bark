package plain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/paths"
	"github.com/ionut-t/bark/v2/internal/prompt"
	"github.com/ionut-t/bark/v2/internal/redact"
)

// PromptOptions configures the review prompt for a coding agent. The fields
// mean what they do in ReviewOptions, except that a prompt has no reviewer
// unless ReviewerName is set.
type PromptOptions struct {
	Diff              *string
	ReviewerName      string
	Instructions      []string
	SkipInstruction   bool
	Paths             paths.Paths
	Config            config.Config
	WithPRDescription bool
	OtherRepository   bool

	// Diff source flags (used when Diff is nil)
	Staged bool
	Branch string
	Hash   string
	PR     string
}

// review returns the options of a review of the same change.
func (o PromptOptions) review() ReviewOptions {
	return ReviewOptions{
		Diff:              o.Diff,
		Config:            o.Config,
		WithPRDescription: o.WithPRDescription,
		OtherRepository:   o.OtherRepository,
		Staged:            o.Staged,
		Branch:            o.Branch,
		Hash:              o.Hash,
		PR:                o.PR,
	}
}

// RunPrompt writes to out a prompt that has a coding agent review a change:
// what a review reads, with secrets masked, and instructions to go by that
// alone, as the agent may have no access to the code. It calls no model and needs none
// configured. Warnings go to log.
func RunPrompt(out, log io.Writer, opts PromptOptions) error {
	source := opts.review()
	// Warnings name files, and a name can hold a secret too.
	log = redact.Writer(log)

	var persona string
	if opts.ReviewerName != "" {
		reviewer, err := resolveReviewer(opts.ReviewerName, opts.Paths.Config, false, false)
		if err != nil {
			return err
		}
		persona = reviewer.Prompt
	}

	// Instructions given with the command always count: only the
	// repository's own can be skipped.
	repoInstructions := !opts.SkipInstruction && !opts.OtherRepository
	instructions, err := resolveInstructions(opts.Instructions, opts.Paths.Config, repoInstructions)
	if err != nil {
		return err
	}

	diff, err := promptDiff(log, source)
	if err != nil {
		return err
	}

	var houseRules string
	if opts.Config.GetHouseRules() {
		houseRules = readHouseRules(log, source, diff).Text
	}

	var enclosingText string
	if opts.Config.GetContextEnrichment() {
		ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
		enclosingText = promptEnclosing(ctx, log, diff)
		cancel()
	}

	header, stat := diff.ContextHeader, diff.Stat
	numbered := prompt.NumberDiffLines(diff.Diff)

	// Masked apart, before they are joined: a private key without an END
	// line in one would mask what follows it, Bark's own headings too.
	// agentNotes adds the list of secrets after that.
	parts := []*string{
		&persona,
		&instructions,
		&houseRules,
		&diff.Notes,
		&header,
		&stat,
		&enclosingText,
		&numbered,
	}

	// A commit is one part: a key can start in its subject and go on in its
	// body. Masking keeps the lines, so the first is still the subject.
	messages := make([]string, len(diff.Commits))
	for i, c := range diff.Commits {
		messages[i] = c.Message + "\n" + c.Body
		parts = append(parts, &messages[i])
	}

	redact.MaskParts(log, parts...)

	for i, m := range messages {
		diff.Commits[i].Message, diff.Commits[i].Body, _ = strings.Cut(m, "\n")
	}

	content := prompt.FormatReviewContent(header, stat, diff.Commits, numbered, enclosingText)
	text := prompt.FormatAgentReview(persona, instructions, houseRules, agentNotes(diff), content)

	if _, err := fmt.Fprintln(out, strings.TrimRight(text, "\n")); err != nil {
		return fmt.Errorf("error writing the prompt: %w", err)
	}

	return nil
}

// promptDiff reads the change opts' source names, all of it: the config's
// diff limit is for the calls Bark pays for, and a prompt makes none. A
// change with nothing to review is an error, also when Bark ignores all its
// files: there is no prompt to print, and a note in its place would be piped
// to the agent.
func promptDiff(log io.Writer, opts ReviewOptions) (git.ReviewDiff, error) {
	if opts.Diff != nil {
		r := git.ReviewDiff{Diff: *opts.Diff}
		if r.Diff == "" {
			return r, emptyDiffError(opts, r)
		}
		return r, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()

	r, err := git.GetReviewDiff(ctx, reviewDiffParams(opts))
	if err != nil {
		return r, err
	}

	// Before an empty diff ends it: they may say why it's empty.
	warnReviewDiff(log, r)

	switch {
	case r.Diff == "" && len(r.Ignored) > 0:
		return r, errors.New(strings.TrimPrefix(ignoredOnlyNote(opts, r), "bark: "))
	case r.Diff == "":
		return r, emptyDiffError(opts, r)
	}

	enclosing.AddGoVersionNote(ctx, &r)

	return r, nil
}

// promptEnclosing returns the code around r's changes, and says on log what
// is missing from it: a review logs that, but the agent can't tell.
func promptEnclosing(ctx context.Context, log io.Writer, r git.ReviewDiff) string {
	c, err := enclosing.ForReview(ctx, r)
	if err == nil {
		// Out of time, it returns what it has.
		err = ctx.Err()
	}

	if err != nil {
		_, _ = fmt.Fprintf(log, "bark: warning: some related code may be missing: %v\n", err)
	}

	if dropped := c.DroppedSummary(); dropped != "" {
		_, _ = fmt.Fprintf(log, "bark: warning: %s\n", dropped)
	}

	return c.Text
}

// agentNotes returns r's notes with the secrets the change adds. They are in
// Bark's voice, so what is added here names no file of the change: its
// author picks the names. r's own notes name one kind, the directories of
// go.mod files, in code spans they can't end.
func agentNotes(r git.ReviewDiff) string {
	secrets := redact.Added(r.Diff)
	if len(secrets) == 0 {
		return r.Notes
	}

	var b strings.Builder
	b.WriteString(r.Notes)
	b.WriteString("## Hard-coded secrets\n\n" +
		"This change adds what look like secrets, which Bark masked. In the diff they are placeholders of these kinds, on added lines with these numbers. " +
		"Report each as a `critical` finding: the secret is the problem, not the placeholder that hides it. " +
		"If the code around it suggests a test value, say so in the finding.\n\n")
	for _, s := range secrets {
		fmt.Fprintf(&b, "- %s, on line %d of its file\n", s.Kind, s.Line)
	}
	b.WriteString("\n")

	return b.String()
}
