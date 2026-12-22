package prompt

import (
	"context"
	"fmt"
	"time"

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
	// may be asked more than once. If it fails, the review goes on without.
	// Its context has one deadline for all of a review's lookups.
	Context func(context.Context, git.ReviewDiff) (enclosing.Context, error)

	// format assembles the prompt from r, its diff as shown and its context;
	// nil for a review's.
	format func(r *git.ReviewDiff, diff, context string) string
	// show returns a part of the diff as sent, line for line.
	show func(diff string) string
	// mask returns text with its secrets masked, line for line.
	mask func(text string) string
}

// The part of the room left for the diff and its context that the diff can
// have when both want more: diffShare/diffShareOf.
const (
	diffShare   = 3
	diffShareOf = 4
)

// maxFits is how often FitReview fits a review whose prompt masking its
// secrets makes too long before it takes larger steps. The second time nearly
// always does it: only a cut with more secrets than the last needs another.
const maxFits = 4

// lookupTimeout is for finding the context of a review once, and
// limitedLookupTimeout for all the times a limit makes FitReview find it.
const (
	lookupTimeout        = 30 * time.Second
	limitedLookupTimeout = 2 * lookupTimeout
)

// FitReview returns the context of r, a review's diff, after cutting both so
// the review's system prompt and prompt, as sent, stay within l.MaxTokens.
// The diff gets diffShare of the room the fixed parts leave (the system
// prompt, the header, the commits and the list of files) and its context the
// rest, and either can use what the other doesn't need. It is an error if
// there is no room to show any of the change.
func FitReview(r *git.ReviewDiff, l ReviewLimit) (enclosing.Context, error) {
	timeout := lookupTimeout
	if l.MaxTokens > 0 {
		timeout = limitedLookupTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if l.MaxTokens == 0 {
		c, err := l.Context(ctx, *r)
		if err != nil {
			return enclosing.Context{}, nil //nolint:nilerr // A review can do without its context.
		}
		return c, nil
	}

	return l.fitAll(ctx, r)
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
		Context:   func(context.Context, git.ReviewDiff) (enclosing.Context, error) { return enclosing.Context{}, nil },
		format: func(r *git.ReviewDiff, diff, _ string) string {
			shown := *r
			shown.Diff = diff
			return git.FormatChange(shown)
		},
	}.fitAll(context.Background(), r)
	return err
}

// fitAll cuts r's diff and its context to l.MaxTokens, as sent.
func (l ReviewLimit) fitAll(ctx context.Context, r *git.ReviewDiff) (enclosing.Context, error) {
	if l.format == nil {
		l.format = func(r *git.ReviewDiff, diff, context string) string {
			return FormatReviewContent(r.ContextHeader, r.Stat, r.Commits, diff, context)
		}
	}

	// Finding the context reads and parses files, so what is found for each
	// cut of the diff is kept.
	type lookup struct {
		context enclosing.Context
		err     error
	}
	find, found := l.Context, map[string]lookup{}
	// complete is the last one found in time.
	var complete *enclosing.Context
	l.Context = func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
		if f, ok := found[r.Diff]; ok {
			return f.context, f.err
		}

		c, err := find(ctx, r)
		if err == nil {
			// A lookup skips what it can't read, so out of time it returns
			// less context, not an error.
			err = ctx.Err()
		}

		switch {
		case err == nil:
			complete = &c
		case complete != nil:
			// The context of another cut of the diff is still code this
			// change touches, and more of it than c.
			c = *complete
		}
		found[r.Diff] = lookup{context: c, err: err}
		return c, err
	}

	// So are the diff's parts as sent, and the masked parts of the prompt:
	// masking a large one is slow.
	shown := map[string]string{}
	l.show = func(diff string) string {
		s, ok := shown[diff]
		if !ok {
			s, _ = redact.Mask(l.number(diff))
			shown[diff] = s
		}
		return s
	}
	masked := map[string]string{}
	l.mask = func(text string) string {
		s, ok := masked[text]
		if !ok {
			s, _ = redact.Mask(text)
			masked[text] = s
		}
		return s
	}

	limit := tokens.Bytes(l.MaxTokens)
	whole := *r

	var c enclosing.Context
	// reserve is kept free for what masking adds to the context, whose
	// placeholders may be longer than its secrets, and for the note about
	// them that ends the prompt.
	reserve, withContext := 0, true
	for tries := 1; ; tries++ {
		*r = whole

		var err error
		c, err = l.fit(ctx, r, limit-reserve)
		if err != nil && withContext {
			// The context may be what takes the diff's room: masking its
			// secrets, or the list of files a diff cut for it needs. Try
			// without it, still counting it as left out.
			look := l.Context
			l.Context = func(ctx context.Context, r git.ReviewDiff) (enclosing.Context, error) {
				c, err := look(ctx, r)
				return c.Fit(0), err
			}
			reserve, withContext, tries = 0, false, 0
			continue
		}
		if err != nil {
			return enclosing.Context{}, err
		}

		system, sent, _ := redact.Prompts(l.System, l.format(r, l.number(r.Diff), c.Text))
		if len(system)+len(sent) <= limit {
			return c, nil
		}

		// More than before, as this fit in limit-reserve. A smaller prompt
		// can have more to mask, so after maxFits the steps grow: in the end
		// it fits, or fit finds no room.
		counted := l.fixed(r) + len(l.show(r.Diff)) + len(c.Text)
		added := len(system) + len(sent) - counted
		if tries >= maxFits {
			added = max(added, 2*reserve)
		}
		reserve = added
	}
}

// number returns diff as the prompt has it before secrets are masked.
func (l ReviewLimit) number(diff string) string {
	if l.Structured {
		return NumberDiffLines(diff)
	}
	return diff
}

// fixed is how many bytes the prompts take, as sent, without r's diff and its
// context.
func (l ReviewLimit) fixed(r *git.ReviewDiff) int {
	return len(l.mask(l.System)) + len(l.mask(l.format(r, "", "")))
}

// room is how many of size bytes the fixed parts leave for r's diff and its
// context.
func (l ReviewLimit) room(r *git.ReviewDiff, size int) int {
	return size - l.fixed(r)
}

// fit cuts r's diff and its context to a review of size bytes, not counting
// what masking adds to the context, and returns the context.
func (l ReviewLimit) fit(ctx context.Context, r *git.ReviewDiff, size int) (enclosing.Context, error) {
	room := l.room(r, size)
	diffSize := len(l.show(r.Diff))

	if diffSize <= room {
		c, _ := l.Context(ctx, *r)
		if diffSize+len(c.Text) <= room || diffSize <= room*diffShare/diffShareOf {
			return c.Fit(room - diffSize), nil
		}
	}

	// A cut diff needs the list of files to say what is missing.
	r.StatFromDiff()
	room = l.room(r, size)

	if !r.FitPrompt(room*diffShare/diffShareOf, l.show) && !r.FitPrompt(room, l.show) {
		return enclosing.Context{}, l.noRoom(r, room)
	}
	c, _ := l.Context(ctx, *r)
	c = c.Fit(room - len(l.show(r.Diff)))

	// The diff takes what its context leaves. More of the diff can have more
	// context, which then has to fit in what this one took.
	before := *r
	if r.FitPrompt(room-len(c.Text), l.show) && r.Diff != before.Diff {
		more, err := l.Context(ctx, *r)
		if err != nil {
			// Out of time, say: what there is beats a bit more diff.
			*r = before
			return c, nil //nolint:nilerr // The review has its context.
		}
		c = more.Fit(room - len(l.show(r.Diff)))
	}

	return c, nil
}

// noRoom is why no prompt fits: what takes the room of its diff.
func (l ReviewLimit) noRoom(r *git.ReviewDiff, room int) error {
	system := tokens.Estimate(len(l.mask(l.System)))
	rest := tokens.Estimate(len(l.mask(l.format(r, "", ""))))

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
