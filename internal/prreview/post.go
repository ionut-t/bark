package prreview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
)

// client is what prreview asks of GitHub (github.Client). Tests replace
// it.
type client interface {
	PullRef(ctx context.Context, pr string) (github.PullRef, error)
	PostReview(ctx context.Context, pull github.Pull, review any) (string, error)
	DismissReview(ctx context.Context, pull github.Pull, id int64, message string) error
	Reviews(ctx context.Context, pull github.Pull) ([]github.Review, error)
	ReviewComments(ctx context.Context, pull github.Pull) ([]github.ReviewComment, error)
	Reply(ctx context.Context, pull github.Pull, id int64, body string) error
	ThumbsDown(ctx context.Context, repo github.Repo, id int64) ([]github.Reactor, error)
	CanWrite(ctx context.Context, repo github.Repo, login string) (bool, error)
	Viewer(ctx context.Context) (string, error)
	ReviewThreads(ctx context.Context, pull github.Pull) ([]github.ReviewThread, error)
	ResolveThread(ctx context.Context, id string) error
	UnresolveThread(ctx context.Context, id string) error
}

// Result says how a review was posted.
type Result struct {
	URL string
	// Inline is the number of findings posted as inline comments.
	Inline int
	// Fallback is true when GitHub rejected the inline comments and every
	// finding was posted in the review body instead.
	Fallback bool
	// Approved is true when the review was posted as an approval.
	Approved bool
	// ApprovalErr is why GitHub refused to approve the pull request, when
	// the review was to approve it but was posted as a comment instead.
	ApprovalErr error
}

// Post posts the events of a structured review of diff to pull request pr
// (a number, URL or branch, as gh accepts) as a review with inline
// comments. diff must be the diff the review was made from, so that only
// lines it shows get comments.
//
// scope says what the review covered. Its head, when set, is the commit
// the review is posted on and is recorded for the next review; otherwise
// the review goes on the pull request's current head and records none.
//
// With approve, the review approves the pull request; otherwise it's a
// comment.
//
// If GitHub rejects the review (for example because a line is no longer
// in the pull request), Post posts it again with every finding in the body.
// If GitHub refuses the approval (GitHub Actions isn't allowed to approve
// pull requests, or the pull request is the poster's own), the review is
// posted as a comment, and Result.ApprovalErr says why.
func Post(ctx context.Context, pr string, events []findings.Event, diff string, scope Scope, approve bool) (Result, error) {
	return post(ctx, github.New(), pr, events, diff, scope, approve)
}

func post(ctx context.Context, gh client, pr string, events []findings.Event, diff string, scope Scope, approve bool) (Result, error) {
	ref, err := lookUp(ctx, gh, pr)
	if err != nil {
		return Result{}, err
	}

	// The comments are on the lines of diff, which is of scope.Head: the
	// pull request may have moved on while the review ran.
	commit := scope.Head
	if commit == "" {
		commit = ref.HeadSHA
	}

	// Each attempt drops something GitHub may have rejected: first the
	// approval, then the inline comments, then both.
	kinds := []string{eventComment}
	if approve {
		kinds = []string{eventApprove, eventComment}
	}
	var errs []error
	var approvalErr error
	review := build(events, diff, scope)
	for _, withLines := range []bool{true, false} {
		if !withLines {
			if len(review.Comments) == 0 {
				break
			}
			review = build(events, "", scope)
		}
		review.CommitID = commit
		for _, event := range kinds {
			review.Event = event
			result, err := send(ctx, gh, ref.Pull, review)
			if err != nil {
				if event == eventApprove {
					// The last one: without inline comments, only the
					// approval can be what GitHub rejected.
					approvalErr = err
				}
				errs = append(errs, err)
				continue
			}
			result.Fallback = !withLines
			result.Approved = event == eventApprove
			if approve && !result.Approved {
				result.ApprovalErr = approvalErr
			}
			return result, nil
		}
	}
	if len(errs) == 1 {
		return Result{}, errs[0]
	}
	return Result{}, fmt.Errorf("failed to post review: %w", errors.Join(errs...))
}

// writeAccess looks up who has write access to repo, once for each login:
// GitHub's author_association can't tell, as members and collaborators may
// have read access only. It also looks up who Bark runs as.
type writeAccess struct {
	gh    client
	repo  github.Repo
	known map[string]permission
	// viewer returns the login Bark runs as, looked up once.
	viewer func() (string, error)
}

func newWriteAccess(ctx context.Context, gh client, repo github.Repo) *writeAccess {
	return &writeAccess{
		gh:    gh,
		repo:  repo,
		known: map[string]permission{},
		viewer: sync.OnceValues(func() (string, error) {
			login, err := gh.Viewer(ctx)
			if err != nil {
				return "", fmt.Errorf("failed to look up who Bark runs as: %w", err)
			}
			return login, nil
		}),
	}
}

// permission is whether someone has write access, or why that couldn't be
// looked up.
type permission struct {
	write bool
	err   error
}

// canWrite reports whether login, a person, has write access. login is ""
// when GitHub doesn't say who it was, as for a deleted account.
func (a *writeAccess) canWrite(ctx context.Context, login string) (bool, error) {
	if login == "" {
		return false, nil
	}
	if p, ok := a.known[login]; ok {
		return p.write, p.err
	}

	write, err := a.gh.CanWrite(ctx, a.repo, login)
	if err != nil {
		err = fmt.Errorf("failed to look up %s's permission: %w", login, err)
	}
	a.known[login] = permission{write: write, err: err}

	return write, err
}

// actionsBot is who Bark posts as in GitHub Actions, with the token every
// workflow gets.
const actionsBot = "github-actions[bot]"

// canBeBark reports whether a review or reply that starts with one of
// Bark's markers, posted by login of userType, can be Bark's. Anyone can
// write the markers, and what they record decides which commits the next
// review skips and which points count as settled. So it's Bark's only from
// GitHub Actions, from the bot Bark runs as now, or from someone with write
// access running Bark locally.
//
// It doesn't cover other workflows of the repository, which post as
// actionsBot too, nor a Bark that ran as another app than now: its reviews
// aren't recognized.
func (a *writeAccess) canBeBark(ctx context.Context, login, userType string) (bool, error) {
	if userType != "Bot" {
		return a.canWrite(ctx, login)
	}
	if login == actionsBot {
		return true, nil
	}

	viewer, err := a.viewer()
	return err == nil && login != "" && login == viewer, err
}

// canSettle reports whether a thread login resolved counts as resolved. A
// pull request's author can resolve its threads without write access, so a
// person needs it. A bot has it: GitHub lets an app's token resolve threads
// only with contents: write. GitHub's permission lookup says a bot has
// none, so a bot is told by its login instead: a person's can't have
// brackets.
func (a *writeAccess) canSettle(ctx context.Context, login string) (bool, error) {
	if strings.HasSuffix(login, "[bot]") {
		return true, nil
	}
	return a.canWrite(ctx, login)
}

// History is what the reviews Bark posted earlier on a pull request
// recorded.
type History struct {
	// Findings are the points they raised, oldest first.
	Findings []findings.Finding
	// Head is the commit the newest review that recorded one says the
	// next review can start from, or "" if none did.
	Head string
	// Base is the pull request's merge base that review recorded, if any.
	Base string
	// StartOver is that review's Scope.StartOver.
	StartOver bool
	// ReviewersErr is set when Bark couldn't look up whether some reviews
	// that look like its own are. They're left out, and Head, Base and
	// StartOver are unset, so that the next review covers the whole pull
	// request: they may have raised points that are still open.
	ReviewersErr error
	// DismissalsErr is set when the inline comments, who reacted to them,
	// whether someone has write access, or who Bark runs as couldn't all be
	// read: some dismissed findings may lack Dismissed, and replies Bark
	// posted may be missed. The rest of the history is still good.
	DismissalsErr error
	// Threads are the open threads of Bark's inline comments that nobody
	// answered or dismissed, with those someone without write access
	// resolved: the points Bark may resolve once its check finds them fixed
	// (see Resolve).
	Threads []Thread
	// Answered are the other open threads of Bark's inline comments that
	// weren't dismissed: someone replied, so Bark doesn't resolve them, but
	// it may say there that the point is still there (see Reply).
	Answered []Thread
	// ThreadsErr is set when the review threads couldn't be read: Threads
	// and Answered are empty, and no finding has Resolved.
	ThreadsErr error
	// ResolversErr is set when Bark couldn't look up whether some people
	// who resolved threads have write access: the points of those threads
	// lack Resolved, and the threads are in neither Threads nor Answered.
	ResolversErr error
	// Approvals are Bark's approving reviews still in force (not
	// dismissed), oldest first.
	Approvals []Approval

	// points are the indexes in Findings of the points Bark's inline
	// comments posted, by comment id. A comment whose point can't be told
	// has none.
	points map[int64]int
}

// Dismissed returns how many of h's findings were dismissed.
func (h History) Dismissed() int {
	n := 0
	for _, f := range h.Findings {
		if f.Dismissed != "" {
			n++
		}
	}
	return n
}

// ReadHistory returns what the reviews Bark posted earlier on pull request
// pr (a number, URL or branch, as gh accepts) recorded. Reviews posted by
// anyone who can't be Bark (see writeAccess.canBeBark) are skipped; those
// posted before Bark recorded findings add none.
func ReadHistory(ctx context.Context, pr string) (History, error) {
	return history(ctx, github.New(), pr)
}

func history(ctx context.Context, gh client, pr string) (History, error) {
	ref, err := lookUp(ctx, gh, pr)
	if err != nil {
		return History{}, err
	}
	pull := ref.Pull

	all, err := gh.Reviews(ctx, pull)
	if err != nil {
		return History{}, fmt.Errorf("failed to read earlier reviews: %w", err)
	}
	var h History
	var reviews []barkReview
	headAt := ""
	access := newWriteAccess(ctx, gh, pull.Repo)
	var reviewerErrs []error
	for _, r := range all {
		if !strings.HasPrefix(r.Body, Marker) {
			continue
		}
		ok, err := access.canBeBark(ctx, r.User, r.UserType)
		if err != nil && !slices.Contains(reviewerErrs, err) {
			reviewerErrs = append(reviewerErrs, err)
		}
		if !ok {
			continue
		}

		// It's read back into git commands: take only a hash.
		if !commitHash.MatchString(r.CommitID) {
			r.CommitID = ""
		}
		fs := Recorded(r.Body)
		for i := range fs {
			fs[i].Commit = r.CommitID
		}
		reviews = append(reviews, barkReview{id: r.ID, commit: r.CommitID, findings: fs})
		if r.State == "APPROVED" {
			h.Approvals = append(h.Approvals, Approval{ID: r.ID, Commit: r.CommitID, pull: pull})
		}
		if s := RecordedScope(r.Body); s.Head != "" {
			h.Head, h.Base, h.StartOver, headAt = s.Head, s.Base, s.StartOver, r.SubmittedAt
		}
	}
	h.ReviewersErr = errors.Join(reviewerErrs...)
	if len(reviews) == 0 {
		return h, nil
	}

	ids := map[int64]bool{}
	for _, r := range reviews {
		ids[r.id] = true
	}
	inline, err := readInline(ctx, gh, pull, ids, access)
	h.DismissalsErr = err
	// A run that only replied on threads posted no review, so its last
	// reply says where the next one starts.
	if inline.head != "" && inline.headAt >= headAt {
		h.Head, h.Base, h.StartOver = inline.head, inline.base, inline.startOver
	}
	if h.ReviewersErr != nil {
		h.Head, h.Base, h.StartOver = "", "", false
	}

	for _, r := range reviews {
		inline.raiseSeverities(r)
	}
	h.points = map[int64]int{}
	for _, r := range reviews {
		for _, c := range inline.bark {
			if c.ReviewID != r.id {
				continue
			}
			if i := postedIndex(c, r.findings); i >= 0 {
				h.points[c.ID] = len(h.Findings) + i
			}
		}
		// It only adds findings after the recorded ones, so the indexes
		// hold.
		h.Findings = append(h.Findings, markDismissed(r.findings, inline.dismissed[r.id], r.commit)...)
	}
	if len(inline.bark) > 0 {
		recorded := make(map[int64][]findings.Finding, len(reviews))
		for _, r := range reviews {
			recorded[r.id] = r.findings
		}
		h.ThreadsErr = h.readThreads(ctx, gh, pull, inline, recorded, access)
	}
	return h, nil
}

// lookUp finds pull request pr (a number, URL or branch, as gh accepts).
func lookUp(ctx context.Context, gh client, pr string) (github.PullRef, error) {
	ref, err := gh.PullRef(ctx, pr)
	if err != nil {
		return github.PullRef{}, fmt.Errorf("failed to look up pull request %s: %w", pr, err)
	}
	return ref, nil
}

func send(ctx context.Context, gh client, pull github.Pull, review Review) (Result, error) {
	url, err := gh.PostReview(ctx, pull, review)
	if err != nil {
		return Result{}, fmt.Errorf("failed to post review: %w", err)
	}
	return Result{URL: url, Inline: len(review.Comments)}, nil
}
