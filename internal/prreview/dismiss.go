package prreview

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
)

// A finding Bark posted as an inline comment is dismissed on the pull
// request by someone with write access: with a 👎 on that comment, or on
// Bark's reply that it's still there, or with a reply saying "won't fix".
// Resolving the thread doesn't count: threads are also resolved after a
// fix.

// barkReview is a review Bark posted (see writeAccess.canBeBark): the commit
// it was posted on (if it's a valid hash) and the findings it recorded.
type barkReview struct {
	id       int64
	commit   string
	findings []findings.Finding
}

// reviewComment is an inline comment of a review.
type reviewComment = github.ReviewComment

// dismissedComment is an inline comment of Bark's that someone dismissed,
// and how.
type dismissedComment struct {
	comment reviewComment
	how     string
}

// inlineComments is what the inline comments of a pull request say about
// the ones Bark posted.
type inlineComments struct {
	// bark are the inline comments of Bark's reviews, without replies.
	bark []reviewComment
	// dismissed are those that were dismissed, by review id.
	dismissed map[int64][]dismissedComment
	// answered are those someone other than a bot replied to, and those
	// Bark said were fixed, by comment id.
	answered map[int64]bool
	// fixed are those Bark said were fixed, by comment id.
	fixed map[int64]bool
	// said is what Bark's last reply saying each is still there recorded,
	// by comment id, with the last severity such a reply raised it to.
	said map[int64]said
	// head and base are the commits the newest such reply that stood in
	// for a review recorded, at headAt, and startOver its StartOver.
	head, base, headAt string
	startOver          bool
}

// isDismissed reports whether comment c was dismissed.
func (in inlineComments) isDismissed(c reviewComment) bool {
	return slices.ContainsFunc(in.dismissed[c.ReviewID], func(d dismissedComment) bool { return d.comment.ID == c.ID })
}

// readInline reads the inline comments of the reviews in bark (by id) on
// pull: which were dismissed, and which were answered. access says whose
// 👎, "won't fix" and Bark's markers count. Comments whose dismissal it
// couldn't decide on count as not dismissed and the error says why; the
// rest are still returned.
func readInline(ctx context.Context, gh client, pull github.Pull, bark map[int64]bool, access *writeAccess) (inlineComments, error) {
	var in inlineComments
	comments, err := gh.ReviewComments(ctx, pull)
	if err != nil {
		return in, fmt.Errorf("failed to read review comments: %w", err)
	}

	var barks []reviewComment
	isBark := map[int64]bool{}
	for _, c := range comments {
		if bark[c.ReviewID] && c.InReplyTo == 0 {
			barks = append(barks, c)
			isBark[c.ID] = true
		}
	}

	how := map[int64]string{}
	in.answered = map[int64]bool{}
	in.fixed = map[int64]bool{}
	in.said = map[int64]said{}
	// The comments whose 👎 count: Bark's own, and its replies saying a
	// point is still there.
	voted := slices.Clone(barks)

	var errs []error
	noted := func(ok bool, err error) bool {
		if err != nil && !slices.Contains(errs, err) {
			errs = append(errs, err)
		}
		return ok
	}
	canWrite := func(login string) bool {
		return noted(access.canWrite(ctx, login))
	}
	// A reply with one of Bark's markers from anyone who can't be Bark is a
	// reply like any other.
	canBeBark := func(c reviewComment) bool {
		return noted(access.canBeBark(ctx, c.User, c.UserType))
	}

	for _, c := range comments {
		if !isBark[c.InReplyTo] {
			continue
		}
		// Bark's own reply saying the point is fixed is posted as whoever
		// runs it, which may be a member: it's never a dismissal.
		if fixedReply(c.Body) && canBeBark(c) {
			in.answered[c.InReplyTo] = true
			in.fixed[c.InReplyTo] = true
			continue
		}

		// Nor is one saying it's still there, which doesn't answer the
		// point either.
		if s, ok := parseSaid(c.Body); ok && canBeBark(c) {
			if s.Head != "" && c.CreatedAt >= in.headAt {
				in.head, in.base, in.headAt, in.startOver = s.Head, s.Base, c.CreatedAt, s.StartOver
			}

			if s.Severity == "" {
				s.Severity = in.said[c.InReplyTo].Severity
			}

			in.said[c.InReplyTo] = s
			voted = append(voted, c)
			continue
		}

		if c.UserType != "Bot" {
			in.answered[c.InReplyTo] = true
		}

		if how[c.InReplyTo] == "" && c.UserType != "Bot" && wontFix(c.Body) && canWrite(c.User) {
			how[c.InReplyTo] = fmt.Sprintf("%q from %s", "won't fix", c.User)
		}
	}

	for _, c := range voted {
		root := c.ID
		if c.InReplyTo != 0 {
			root = c.InReplyTo
		}
		if c.ThumbsDown == 0 || how[root] != "" {
			continue
		}
		reactors, err := gh.ThumbsDown(ctx, pull.Repo, c.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to read reactions to comment %d: %w", c.ID, err))
			continue
		}
		for _, r := range reactors {
			if r.UserType == "Bot" {
				continue
			}
			if canWrite(r.User) {
				how[root] = "👎 from " + r.User
				break
			}
		}
	}

	in.bark = barks
	in.dismissed = map[int64][]dismissedComment{}
	for _, c := range barks {
		if how[c.ID] != "" {
			in.dismissed[c.ReviewID] = append(in.dismissed[c.ReviewID], dismissedComment{comment: c, how: how[c.ID]})
			in.answered[c.ID] = true
		}
	}
	return in, errors.Join(errs...)
}

var wontFixRe = regexp.MustCompile(`(?i)\bwon['’]?t[ -]?fix\b`)

// wontFix reports whether a reply says the finding won't be fixed.
func wontFix(body string) bool {
	return wontFixRe.MatchString(body)
}

// commentHeading matches the first line of an inline comment Bark posts
// (see commentBody): "**[SEVERITY · category] Title**".
var commentHeading = regexp.MustCompile(`^\*\*\[[^\]]*\] (.+)\*\*$`)

// commentFinding returns the title and the body's first sentence of the
// finding an inline comment of Bark's posted.
func commentFinding(body string) (title, first string, ok bool) {
	title, para, ok := commentParts(body)
	return title, findings.FirstSentence(para), ok
}

// commentParts returns the title and the first paragraph of the body of
// the finding an inline comment of Bark's posted (see commentBody): the
// notes that Bark's check didn't check it, or that it was raised before at a
// lower severity, are skipped, and a suggestion or
// remark isn't the body.
func commentParts(body string) (title, para string, ok bool) {
	head, rest, _ := strings.Cut(strings.TrimSpace(body), "\n")
	m := commentHeading.FindStringSubmatch(strings.TrimSpace(head))
	if m == nil {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	for _, note := range []string{findings.UncheckedNote, findings.EscalatedNote} {
		if strings.HasPrefix(rest, note) {
			_, rest, _ = strings.Cut(rest, "\n\n")
			rest = strings.TrimSpace(rest)
		}
	}
	para, _, _ = strings.Cut(strings.TrimSpace(rest), "\n\n")
	if strings.HasPrefix(para, "```") || strings.HasPrefix(para, "> _") {
		para = ""
	}
	return findings.CleanTitle(m[1]), strings.TrimSpace(para), true
}

// markDismissed marks the recorded finding each dismissed comment posted or,
// if it can't tell which, every one with the comment's file and title. A
// dismissed comment whose finding the review didn't record is added as a
// finding of its own, with commit, the one the review was posted on.
func markDismissed(recorded []findings.Finding, dismissed []dismissedComment, commit string) []findings.Finding {
	for _, d := range dismissed {
		title, body, ok := commentFinding(d.comment.Body)
		if !ok {
			continue
		}
		if i := postedIndex(d.comment, recorded); i >= 0 {
			if recorded[i].Dismissed == "" {
				recorded[i].Dismissed = d.how
			}
			continue
		}

		matched := false
		for i, f := range recorded {
			if f.File == d.comment.Path && strings.EqualFold(findings.OneLine(f.Title), findings.OneLine(title)) {
				matched = true
				if recorded[i].Dismissed == "" {
					recorded[i].Dismissed = d.how
				}
			}
		}
		if !matched {
			recorded = append(recorded, findings.Finding{
				File: d.comment.Path, Line: d.comment.Line, Title: title, Body: body,
				Dismissed: d.how, Commit: commit,
			})
		}
	}
	return recorded
}
