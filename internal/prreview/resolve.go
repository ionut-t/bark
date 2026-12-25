package prreview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
)

// Bark resolves the thread of one of its inline comments when its check
// finds the point fixed in the code that changed since. It never resolves
// one because a later review didn't raise the point again: a review of
// only the changes since the last one doesn't see the rest of the code,
// and models don't raise the same points on every run.

// Thread is an open review thread on one of Bark's inline comments.
type Thread struct {
	// ID is the thread's GraphQL node id.
	ID string
	// Comment is the id of the inline comment that starts it.
	Comment int64
	// Point is what the comment raised: its file, title and body, and the
	// lines it covered on Commit, the commit it was posted on. Its Severity
	// is the one it has now: a reply may have raised it.
	Point findings.Finding

	// said is what Bark's last reply that the point is still there
	// recorded, or nil without one.
	said *said
	// resolved is set when someone without write access resolved it, which
	// doesn't count: Bark still takes it as open.
	resolved bool
	// pull is the pull request it's on.
	pull github.Pull
}

// Fixed is a thread Bark's check found fixed, and why.
type Fixed struct {
	Thread Thread
	Reason string
}

// fixedMarker starts every reply Bark posts on a thread it resolves, so
// the reply isn't taken for someone answering the point.
const fixedMarker = "<!-- bark-fixed -->"

// fixedReply reports whether a reply on a thread is Bark's saying it's
// fixed.
func fixedReply(body string) bool {
	return strings.HasPrefix(strings.TrimSpace(body), fixedMarker)
}

// The Resolved of a point whose thread was resolved on the pull request
// before this review: by someone with write access, or by Bark after saying
// it's fixed.
const (
	resolvedNote = "resolved on the pull request"
	fixedNote    = "fixed, as Bark's check found"
)

// readThreads reads the review threads of pull and, of Bark's inline
// comments in inline, marks the findings whose thread was resolved by
// someone who can settle it (see canSettle). It keeps the other threads
// nobody answered as h.Threads, and those someone did as h.Answered.
// recorded are the findings each of Bark's reviews recorded, by review id:
// a thread covers every line its finding did (see recordedLines).
func (h *History) readThreads(ctx context.Context, gh client, pull github.Pull, inline inlineComments, recorded map[int64][]findings.Finding, access *writeAccess) error {
	all, err := gh.ReviewThreads(ctx, pull)
	if err != nil {
		return fmt.Errorf("failed to read review threads: %w", err)
	}
	threads := map[int64]github.ReviewThread{}
	for _, t := range all {
		if t.ID != "" && t.Comment != 0 {
			threads[t.Comment] = t
		}
	}

	var resolverErrs []error
	for _, c := range inline.bark {
		t, ok := threads[c.ID]
		if !ok {
			continue
		}
		title, body, ok := commentParts(c.Body)
		if !ok {
			continue
		}
		settled := false
		if t.Resolved {
			settled, err = access.canSettle(ctx, t.ResolvedBy)
			if err != nil {
				// It may well be settled: leave the thread alone, and
				// the point open.
				if !slices.Contains(resolverErrs, err) {
					resolverErrs = append(resolverErrs, err)
				}
				continue
			}
		}

		if settled {
			// Bark's reply saying it's fixed, on a resolved thread: Bark
			// resolved it, and nobody reopened it.
			if inline.fixed[c.ID] {
				h.markResolved(c.ID, fixedNote, true)
			} else {
				h.markResolved(c.ID, resolvedNote, false)
			}
			continue
		}

		// The commit is read back into git commands: take only a hash.
		if c.Line <= 0 || !commitHash.MatchString(c.Commit) {
			continue
		}

		// Someone reopened a thread Bark resolved, or dismissed the point:
		// Bark leaves it alone.
		if inline.fixed[c.ID] || inline.isDismissed(c) {
			continue
		}

		line, end := recordedLines(c, title, recorded[c.ReviewID])
		open := Thread{
			ID: t.ID, Comment: c.ID, resolved: t.Resolved, pull: pull,
			Point: findings.Finding{
				File: c.Path, Line: line, EndLine: end, Title: title, Body: body, Commit: c.Commit,
			},
		}

		if i, ok := h.points[c.ID]; ok {
			open.Point.Severity = h.Findings[i].Severity
		}

		if s, ok := inline.said[c.ID]; ok {
			open.said = &s
		}

		if inline.answered[c.ID] {
			h.Answered = append(h.Answered, open)
		} else {
			h.Threads = append(h.Threads, open)
		}
	}
	h.ResolversErr = errors.Join(resolverErrs...)

	return nil
}

// recordedLines returns the lines the thread of comment c, titled title,
// covers: those its finding in recorded (its review's) covered, when they
// hold the comment's, or else the comment's own. GitHub takes a comment on
// several lines only within one hunk, so a finding whose lines span two
// hunks is posted on its first line alone; a fix further down its lines
// is still a change to its code.
func recordedLines(c reviewComment, title string, recorded []findings.Finding) (int, int) {
	if i := recordedIndex(c, title, recorded); i >= 0 {
		return recorded[i].Line, max(recorded[i].EndLine, recorded[i].Line)
	}

	return c.Line, max(c.EndLine, c.Line)
}

// recordedIndex returns the index in recorded, the findings of its review,
// of the one comment c, titled title, posted: the only one on exactly
// c's lines, or if none is, the only one whose lines hold them. It's -1 if there's none, or if
// it can't tell.
func recordedIndex(c reviewComment, title string, recorded []findings.Finding) int {
	end := max(c.EndLine, c.Line)
	exact, exactly := -1, 0
	found, holding := -1, 0
	for i, f := range recorded {
		if !postedAs(f, c, title) {
			continue
		}
		fEnd := max(f.EndLine, f.Line)
		if f.Line == c.Line && fEnd == end {
			exact = i
			exactly++
		}
		if f.Line <= c.Line && end <= fEnd {
			found = i
			holding++
		}
	}

	switch {
	case exactly == 1:
		return exact
	case holding == 1:
		return found
	}
	return -1
}

// postedAs reports whether comment c, titled title, can be the one that
// posted f. A doubted finding gets no comment.
func postedAs(f findings.Finding, c reviewComment, title string) bool {
	return f.File == c.Path && f.Doubt == "" && strings.EqualFold(findings.OneLine(f.Title), findings.OneLine(title))
}

// postedIndex returns the index in recorded, the findings of its review, of
// the one comment c posted, or -1 if it can't tell. A comment may be off its
// finding's lines, moved to where its suggestion fits (see locate): it's
// still that finding's when no other in the review could be.
func postedIndex(c reviewComment, recorded []findings.Finding) int {
	title, _, ok := commentParts(c.Body)
	if !ok {
		return -1
	}
	if i := recordedIndex(c, title, recorded); i >= 0 {
		return i
	}

	found := -1
	for i, f := range recorded {
		if !postedAs(f, c, title) {
			continue
		}
		if found >= 0 {
			return -1
		}
		found = i
	}

	return found
}

// raiseSeverities gives the findings review r recorded the severity Bark's
// replies on their threads raised them to.
func (in inlineComments) raiseSeverities(r barkReview) {
	for _, c := range in.bark {
		s := findings.Severity(in.said[c.ID].Severity)
		if c.ReviewID != r.id || s == "" {
			continue
		}
		if i := postedIndex(c, r.findings); i >= 0 && s.Raises(r.findings[i].Severity) {
			r.findings[i].Severity = s
		}
	}
}

// MarkResolved marks the points of h that the threads Bark resolved, as
// of commit head, raised.
func (h *History) MarkResolved(threads []Thread, head string) {
	for _, t := range threads {
		h.markResolved(t.Comment, "fixed in "+head[:min(shortHash, len(head))], true)
	}
}

// markResolved marks the point inline comment id posted, and no other with
// its title: the same problem elsewhere in the file, or back since, has a
// thread of its own.
func (h *History) markResolved(id int64, how string, fixed bool) {
	i, ok := h.points[id]
	if !ok || h.Findings[i].Resolved != "" {
		return
	}
	h.Findings[i].Resolved = how
	h.Findings[i].Fixed = fixed
}

// Resolve resolves each fixed thread, then replies on it that it's fixed
// as of commit head, with the check's reason. Resolving first means a
// token that may not resolve threads posts nothing; a thread Bark resolved
// but couldn't reply on is unresolved again, so a resolved thread always
// says why. A thread someone without write access resolved is unresolved
// first, so GitHub records Bark as who resolved it and the next review
// counts it. It returns the threads it resolved; the errors for the rest are
// joined.
func Resolve(ctx context.Context, fixed []Fixed, head string) ([]Thread, error) {
	return resolve(ctx, github.New(), fixed, head)
}

func resolve(ctx context.Context, gh client, fixed []Fixed, head string) ([]Thread, error) {
	var resolved []Thread
	var errs []error
	for _, f := range fixed {
		t := f.Thread
		if t.resolved {
			if err := gh.UnresolveThread(ctx, t.ID); err != nil {
				errs = append(errs, fmt.Errorf("failed to reopen the thread of %q, which someone without write access resolved: %w", t.Point.Title, err))
				continue
			}
		}
		if err := gh.ResolveThread(ctx, t.ID); err != nil {
			errs = append(errs, fmt.Errorf("failed to resolve the thread of %q: %w", t.Point.Title, err))
			continue
		}
		if err := gh.Reply(ctx, t.pull, t.Comment, fixedBody(f.Reason, head)); err != nil {
			if uerr := unresolve(ctx, gh, t.ID); uerr != nil {
				errs = append(errs, fmt.Errorf("failed to reply on the thread of %q: %w; and failed to unresolve it again, so it's resolved without saying why: %w",
					t.Point.Title, err, uerr))
			} else {
				errs = append(errs, fmt.Errorf("failed to reply on the thread of %q, so it was unresolved again: %w", t.Point.Title, err))
			}
			continue
		}
		resolved = append(resolved, t)
	}
	return resolved, errors.Join(errs...)
}

// unresolveTimeout is how long unresolving a thread may take, even once
// the time for resolving has run out.
const unresolveTimeout = 15 * time.Second

// unresolve reopens a thread Bark resolved but couldn't reply on. It has
// its own time limit: the reply may have failed because ctx ran out, and
// the thread mustn't stay resolved without saying why.
func unresolve(ctx context.Context, gh client, id string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unresolveTimeout)
	defer cancel()
	return gh.UnresolveThread(ctx, id)
}

// maxReason caps the check's reason Bark quotes on a thread.
const maxReason = 600

// fixedBody is the reply Bark posts on a thread before resolving it.
func fixedBody(reason, head string) string {
	return fmt.Sprintf("%s\nFixed in `%s`: %s\n\n_Bark's check found this fixed, so it resolved the thread. Unresolve it if it isn't fixed._",
		fixedMarker, head[:min(shortHash, len(head))], quotedReason(reason))
}

// quotedReason is the check's reason as Bark quotes it on a thread: one
// line, cut to maxReason.
func quotedReason(reason string) string {
	reason = findings.OneLine(reason)
	if len(reason) > maxReason {
		reason = strings.ToValidUTF8(reason[:maxReason], "") + "…"
	}
	return reason
}
