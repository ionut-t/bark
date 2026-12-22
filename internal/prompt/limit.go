package prompt

import (
	"fmt"

	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/ionut-t/bark/v2/internal/tokens"
)

// ReviewLimit is what FitReview fits a review to, and the parts of it that
// aren't in its diff.
type ReviewLimit struct {
	// MaxTokens is max_prompt_tokens, estimated from the prompt's size (see
	// tokens.CharsPerToken); 0 sets no limit.
	MaxTokens uint32
	// System is the review's system prompt.
	System string
	// Structured says the diff is sent with its line numbers.
	Structured bool
	// Context finds the context of a diff. A cut diff has less of it, so it
	// may be asked more than once.
	Context func(git.ReviewDiff) enclosing.Context

	// format assembles the prompt from r, its diff as shown and its context.
	format func(r *git.ReviewDiff, diff, context string) string
}

// The part of the room left for the diff and its context that the diff can
// have when both want more: diffShare/diffShareOf.
const (
	diffShare   = 3
	diffShareOf = 4
)

// maxFits is how often FitReview fits a review whose prompt masking its
// secrets makes too long. The second time nearly always does it: only a cut
// that shows more secrets than the last one needs another.
const maxFits = 4

// FitReview returns the context of r, a review's diff, after cutting both so
// the review's system prompt and prompt, as sent, stay within l.MaxTokens.
// The diff gets diffShare of the room the fixed parts leave (the system
// prompt, the header, the commits and the list of files) and its context the
// rest, and either can use what the other doesn't need. It is an error if
// there is no room to show any of the change.
func FitReview(r *git.ReviewDiff, l ReviewLimit) (enclosing.Context, error) {
	if l.MaxTokens == 0 {
		return l.Context(*r), nil
	}

	l.format = func(r *git.ReviewDiff, diff, context string) string {
		return FormatReviewContent(r.ContextHeader, r.Stat, r.Commits, diff, context)
	}
	return l.fitAll(r)
}

// FitPR cuts r, the change a PR description is written from, so system and
// the prompt git.FormatChange makes of it stay within maxTokens
// (max_prompt_tokens; 0 sets no limit), as FitReview does. A description has
// no context, so the diff gets all the room.
func FitPR(r *git.ReviewDiff, system string, maxTokens uint32) error {
	if maxTokens == 0 {
		return nil
	}

	_, err := ReviewLimit{
		MaxTokens: maxTokens,
		System:    system,
		Context:   func(git.ReviewDiff) enclosing.Context { return enclosing.Context{} },
		format: func(r *git.ReviewDiff, diff, _ string) string {
			shown := *r
			shown.Diff = diff
			return git.FormatChange(shown)
		},
	}.fitAll(r)
	return err
}

// fitAll cuts r's diff and its context to l.MaxTokens, as sent.
func (l ReviewLimit) fitAll(r *git.ReviewDiff) (enclosing.Context, error) {

	// Finding the context reads and parses files, so the last one is kept.
	find, last, found := l.Context, "", enclosing.Context{}
	l.Context = func(r git.ReviewDiff) enclosing.Context {
		if last != r.Diff {
			last, found = r.Diff, find(r)
		}
		return found
	}

	limit := tokens.Bytes(l.MaxTokens)
	whole := *r

	var c enclosing.Context
	// reserve is kept free for what masking adds: a placeholder may be
	// longer than its secret, and a note about them ends the prompt.
	reserve := 0
	for range maxFits {
		*r = whole

		var err error
		if c, err = l.fit(r, limit-reserve); err != nil {
			return enclosing.Context{}, err
		}

		text := l.format(r, l.render(r.Diff), c.Text)
		system, sent, _ := redact.Prompts(l.System, text)
		if len(system)+len(sent) <= limit {
			break
		}
		// More than before, as what wasn't masked fit in limit-reserve.
		reserve = len(system) + len(sent) - len(l.System) - len(text)
	}

	return c, nil
}

// render returns diff as the prompt shows it.
func (l ReviewLimit) render(diff string) string {
	if l.Structured {
		return NumberDiffLines(diff)
	}
	return diff
}

// room is how many of size bytes the fixed parts leave for r's diff and its
// context.
func (l ReviewLimit) room(r *git.ReviewDiff, size int) int {
	return size - len(l.System) - len(l.format(r, "", ""))
}

// fit cuts r's diff and its context to a review of size bytes, secrets not
// masked, and returns the context.
func (l ReviewLimit) fit(r *git.ReviewDiff, size int) (enclosing.Context, error) {
	room := l.room(r, size)
	diffSize := len(l.render(r.Diff))

	if diffSize <= room {
		c := l.Context(*r)
		if diffSize+len(c.Text) <= room || diffSize <= room*diffShare/diffShareOf {
			return c.Fit(room - diffSize), nil
		}
	}

	// A cut diff needs the list of files to say what is missing.
	r.StatFromDiff()
	room = l.room(r, size)

	if !r.FitPrompt(room*diffShare/diffShareOf, l.render) && !r.FitPrompt(room, l.render) {
		return enclosing.Context{}, l.noRoom(r, room)
	}
	c := l.Context(*r).Fit(room - len(l.render(r.Diff)))

	// The diff takes what its context leaves. More of the diff can have more
	// context, which then has to fit in what this one took.
	before := r.Diff
	if r.FitPrompt(room-len(c.Text), l.render) && r.Diff != before {
		c = l.Context(*r).Fit(room - len(l.render(r.Diff)))
	}

	return c, nil
}

// noRoom is why no prompt fits: what takes the room of its diff.
func (l ReviewLimit) noRoom(r *git.ReviewDiff, room int) error {
	system := tokens.Estimate(len(l.System))
	rest := tokens.Estimate(len(l.format(r, "", "")))

	if left := tokens.Estimate(room); left > 0 {
		// Such as one long line: a line is never cut in part.
		return fmt.Errorf("no change in the diff fits in the about %d tokens max_prompt_tokens (%d) leaves for it: the system prompt takes about %d tokens, "+
			"and the title, commits and list of files about %d; raise the limit or use a smaller change",
			left, l.MaxTokens, system, rest)
	}

	return fmt.Errorf("max_prompt_tokens (%d) leaves no room for the diff: the system prompt takes about %d tokens, "+
		"and the title, commits and list of files about %d; raise the limit or use a smaller change",
		l.MaxTokens, system, rest)
}
