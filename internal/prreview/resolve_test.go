package prreview

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const postedOn = "c0ffee1234567890c0ffee1234567890c0ffee12"

// postedComment is one of Bark's inline comments on a.go, covering lines
// line..end of commit postedOn.
func postedComment(id int64, line, end int, body string) github.ReviewComment {
	c := barkComment(id, 1, "a.go", line, body, 0)
	c.EndLine, c.Commit = end, postedOn
	return c
}

// thread is the thread of a comment, resolved by GitHub Actions if it is.
func thread(id string, comment int64, resolved bool) github.ReviewThread {
	if resolved {
		return resolvedThread(id, comment, "github-actions[bot]")
	}
	return github.ReviewThread{ID: id, Comment: comment}
}

func resolvedThread(id string, comment int64, by string) github.ReviewThread {
	return github.ReviewThread{
		ID:         id,
		Resolved:   true,
		ResolvedBy: by,
		Comment:    comment,
	}
}

// The threads Bark may resolve once its check finds them fixed are its own
// open ones that nobody answered and nobody dismissed. A thread resolved on
// the pull request makes its point resolved, so an incremental approval
// doesn't wait for it.
func TestHistoryThreads(t *testing.T) {
	t.Parallel()

	body := Build([]findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "Nil map", Body: "m may be nil. It panics."}},
		{Finding: &findings.Finding{File: "a.go", Line: 3, Title: "Answered", Body: "x."}},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Title: "Dismissed", Body: "x."}},
		{Finding: &findings.Finding{File: "a.go", Line: 5, Title: "Resolved", Body: "x."}},
		{Finding: &findings.Finding{File: "a.go", Line: 6, Title: "Unresolved again", Body: "x."}},
		{Finding: &findings.Finding{File: "a.go", Line: 8, Title: "Bot replied", Body: "y."}},
		{Finding: &findings.Finding{File: "a.go", Line: 9, Title: "Fixed earlier", Body: "z."}},
	}, diff).Body

	gh := &fakeReviews{
		bodies: []string{body},
		comments: []github.ReviewComment{
			postedComment(101, 2, 3, "**[HIGH · bug] Nil map**\n\nm may be nil. It panics.\n\n```suggestion\nx\n```"),
			postedComment(102, 3, 3, "**[LOW] Answered**\n\nx."),
			reply(201, 102, "maint", "User", "MEMBER", "Not sure, let's talk."),
			postedComment(103, 4, 4, "**[LOW] Dismissed**\n\nx."),
			reply(202, 103, "maint", "User", "MEMBER", "won't fix"),
			postedComment(104, 5, 5, "**[LOW] Resolved**\n\nx."),
			// Bark found it fixed, and someone unresolved the thread.
			postedComment(105, 6, 6, "**[LOW] Unresolved again**\n\nx."),
			reply(203, 105, "maint", "User", "OWNER", fixedMarker+"\nFixed in `abc1234`: the won't fix comment is gone."),
			postedComment(106, 8, 8, "**[LOW] Bot replied**\n\n"+findings.UncheckedNote+" it failed.\n\ny."),
			reply(204, 106, "some-bot[bot]", "Bot", "NONE", "Thanks!"),
			// Bark found it fixed and resolved it.
			postedComment(107, 9, 9, "**[LOW] Fixed earlier**\n\nz."),
			reply(205, 107, "github-actions[bot]", "Bot", "NONE", fixedMarker+"\nFixed in `abc1234`: gone."),
		},
		threads: []github.ReviewThread{
			thread("T101", 101, false), thread("T102", 102, false), thread("T103", 103, false),
			thread("T104", 104, true), thread("T105", 105, false), thread("T106", 106, false),
			thread("T107", 107, true),
		},
		permissions: map[string]string{"maint": "write"},
	}

	got, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	require.NoError(t, got.ThreadsErr)

	pull := testPull
	assert.Equal(t, []Thread{
		{ID: "T101", Comment: 101, pull: pull, Point: findings.Finding{
			File: "a.go", Line: 2, EndLine: 3, Title: "Nil map", Body: "m may be nil. It panics.", Commit: postedOn}},
		{ID: "T106", Comment: 106, pull: pull, Point: findings.Finding{
			File: "a.go", Line: 8, EndLine: 8, Title: "Bot replied", Body: "y.", Commit: postedOn}},
	}, got.Threads)

	resolved, fixed := map[string]string{}, map[string]bool{}
	for _, f := range got.Findings {
		resolved[f.Title] = f.Resolved
		fixed[f.Title] = f.Fixed
	}
	assert.Equal(t, map[string]string{
		"Nil map": "", "Answered": "", "Dismissed": "", "Resolved": "resolved on the pull request",
		"Unresolved again": "", "Bot replied": "", "Fixed earlier": "fixed, as Bark's check found",
	}, resolved)
	assert.Equal(t, map[string]bool{
		"Nil map": false, "Answered": false, "Dismissed": false, "Resolved": false,
		"Unresolved again": false, "Bot replied": false, "Fixed earlier": true,
	}, fixed, "only a thread Bark resolved as fixed is a fixed point")
	assert.Equal(t, `"won't fix" from maint`, got.Findings[2].Dismissed)
	assert.Empty(t, got.Findings[4].Dismissed, "Bark's reply saying it's fixed isn't a dismissal, whatever it quotes")
	assert.Contains(t, gh.calls, "ReviewThreads 7")
}

// A thread's author can resolve it without write access, and anyone can
// write the marker of Bark's reply saying a point is fixed: only a bot or
// someone with write access settles a point. Anyone else's resolution
// leaves the thread open, for Bark's check to look at.
func TestHistoryThreadTrust(t *testing.T) {
	t.Parallel()

	marker := func(user, userType, association string) *github.ReviewComment {
		c := reply(201, 101, user, userType, association, fixedMarker+"\nFixed.")
		return &c
	}
	fromBark := marker("github-actions[bot]", "Bot", "NONE")
	fromApp := marker("bark[bot]", "Bot", "NONE")
	fromOtherBot := marker("other[bot]", "Bot", "NONE")
	forged := marker("author", "User", "CONTRIBUTOR")
	readerForged := marker("reader", "User", "MEMBER")
	fromReader := reply(201, 101, "reader", "User", "MEMBER", "Looks fine.")
	open := thread("T101", 101, false)

	tests := []struct {
		name     string
		thread   github.ReviewThread
		reply    *github.ReviewComment
		resolved string
		fixed    bool
		threads  int
		answered int
		err      string
	}{
		{name: "a writer resolved it", thread: resolvedThread("T101", 101, "boss"), resolved: resolvedNote},
		{name: "a bot resolved it", thread: resolvedThread("T101", 101, "github-actions[bot]"), resolved: resolvedNote},
		{name: "Bark found it fixed", thread: resolvedThread("T101", 101, "github-actions[bot]"), reply: fromBark, resolved: fixedNote, fixed: true},
		{name: "the author resolved it", thread: resolvedThread("T101", 101, "author"), threads: 1},
		{name: "a read-only member who replied resolved it", thread: resolvedThread("T101", 101, "reader"), reply: &fromReader, answered: 1},
		{name: "a deleted account resolved it", thread: resolvedThread("T101", 101, ""), threads: 1},
		{name: "the lookup failed", thread: resolvedThread("T101", 101, "unknown"), err: "failed to look up unknown's permission: HTTP 502"},
		{name: "a deleted account's marker", thread: open, reply: marker("", "User", "NONE"), answered: 1},
		{name: "forged marker, open", thread: open, reply: forged, answered: 1},
		{name: "forged marker from a read-only member, open", thread: open, reply: readerForged, answered: 1},
		{name: "forged marker from a read-only member, resolved by a writer", thread: resolvedThread("T101", 101, "boss"), reply: readerForged, resolved: resolvedNote},
		{name: "forged marker, resolved by the author", thread: resolvedThread("T101", 101, "author"), reply: forged, answered: 1},
		{name: "forged marker, resolved by a writer", thread: resolvedThread("T101", 101, "boss"), reply: forged, resolved: resolvedNote},
		{name: "forged marker from another bot, open", thread: open, reply: fromOtherBot, threads: 1},
		{name: "forged marker from another bot, resolved by a writer", thread: resolvedThread("T101", 101, "boss"), reply: fromOtherBot, resolved: resolvedNote},
		{name: "the app Bark runs as found it fixed", thread: resolvedThread("T101", 101, "bark[bot]"), reply: fromApp, resolved: fixedNote, fixed: true},
		{name: "reopened after Bark's fix", thread: open, reply: fromBark},
		{name: "reopened, then the author resolved it", thread: resolvedThread("T101", 101, "author"), reply: fromBark},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gh := &fakeReviews{
				bodies: []string{Build([]findings.Event{
					{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "One", Body: "b."}},
				}, diff).Body},
				comments:       []github.ReviewComment{postedComment(101, 2, 2, "**[LOW] One**\n\nb.")},
				threads:        []github.ReviewThread{tt.thread},
				permissions:    map[string]string{"boss": "write", "reader": "read"},
				permissionErrs: map[string]error{"unknown": errors.New("HTTP 502")},
				viewer:         "bark[bot]",
			}
			if tt.reply != nil {
				gh.comments = append(gh.comments, *tt.reply)
			}

			h, err := history(context.Background(), gh, "7")
			require.NoError(t, err)
			require.NoError(t, h.ThreadsErr)
			require.Len(t, h.Findings, 1)
			assert.Equal(t, tt.resolved, h.Findings[0].Resolved)
			assert.Equal(t, tt.fixed, h.Findings[0].Fixed)
			assert.Len(t, h.Threads, tt.threads)
			assert.Len(t, h.Answered, tt.answered)

			assert.NotContains(t, gh.calls, "CanWrite o/r ", "a deleted account has no login to look up")
			if tt.thread.Resolved {
				assert.Empty(t, h.replyThreads(), "a reply on a resolved thread is hidden")
			}

			if tt.err == "" {
				assert.NoError(t, h.ResolversErr)
			} else {
				assert.EqualError(t, h.ResolversErr, tt.err)
			}
		})
	}
}

// Each person's permission is looked up once, whether it's for a 👎 or for
// the threads they resolved, and also when the lookup fails.
func TestHistoryResolversLookedUpOnce(t *testing.T) {
	t.Parallel()

	var events []findings.Event
	gh := &fakeReviews{
		reactions:      map[int64][]github.Reactor{101: {{User: "boss", UserType: "User"}}},
		permissions:    map[string]string{"boss": "write"},
		permissionErrs: map[string]error{"unknown": errors.New("HTTP 502")},
	}
	for i, by := range []string{"", "boss", "boss", "unknown", "unknown"} {
		id, line := int64(101+i), 2+i
		title := fmt.Sprintf("Point %d", i)
		events = append(events, findings.Event{Finding: &findings.Finding{File: "a.go", Line: line, Title: title, Body: "b."}})
		gh.comments = append(gh.comments, postedComment(id, line, line, "**[LOW] "+title+"**\n\nb."))
		if by != "" {
			gh.threads = append(gh.threads, resolvedThread(fmt.Sprintf("T%d", id), id, by))
		}
	}
	gh.comments[0].ThumbsDown = 1
	gh.bodies = []string{Build(events, diff).Body}

	h, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	assert.Equal(t, "👎 from boss", h.Findings[0].Dismissed)
	assert.Equal(t, resolvedNote, h.Findings[1].Resolved)
	assert.EqualError(t, h.ResolversErr, "failed to look up unknown's permission: HTTP 502", "said once")

	var lookups []string
	for _, c := range gh.calls {
		if strings.HasPrefix(c, "CanWrite ") {
			lookups = append(lookups, c)
		}
	}
	assert.Equal(t, []string{"CanWrite o/r boss", "CanWrite o/r unknown"}, lookups)
}

// Without an inline comment of Bark's, the threads aren't read; when they
// can't be, the history is still good and says why.
func TestHistoryThreadsError(t *testing.T) {
	t.Parallel()

	body := Build([]findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "One", Body: "b"}}}, diff).Body

	gh := &fakeReviews{bodies: []string{body}}
	got, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	assert.Empty(t, got.Threads)
	assert.NotContains(t, gh.calls, "ReviewThreads 7")

	gh = &fakeReviews{
		bodies:     []string{body},
		comments:   []github.ReviewComment{postedComment(101, 2, 2, "**[LOW] One**\n\nb")},
		threadsErr: errors.New("HTTP 502"),
	}
	got, err = history(context.Background(), gh, "7")
	require.NoError(t, err)
	assert.Len(t, got.Findings, 1)
	assert.Empty(t, got.Threads)
	assert.ErrorContains(t, got.ThreadsErr, "HTTP 502")
}

// A comment Bark posted on a commit it can't read back into git, or not on
// a line, can't be compared with the code now.
func TestHistoryThreadsNeedCommitAndLine(t *testing.T) {
	t.Parallel()

	body := Build([]findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "One", Body: "b"}}}, diff).Body
	noCommit := postedComment(101, 2, 2, "**[LOW] One**\n\nb")
	noCommit.Commit = "main; rm -rf /"
	noLine := postedComment(102, 0, 0, "**[LOW] One**\n\nb")
	gh := &fakeReviews{
		bodies:   []string{body},
		comments: []github.ReviewComment{noCommit, noLine},
		threads:  []github.ReviewThread{thread("T101", 101, false), thread("T102", 102, false)},
	}
	got, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	assert.Empty(t, got.Threads)
}

// GitHub takes a comment on several lines only within one hunk of the
// diff, so a finding on lines in two hunks is posted on its first line
// alone. Its thread still covers every line the finding recorded: a fix
// below the first line is a change to its code. A comment that isn't on
// the recorded lines (a suggestion found elsewhere) keeps its own.
func TestHistoryThreadsCoverTheRecordedLines(t *testing.T) {
	t.Parallel()

	body := Build([]findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 2, EndLine: 8, Title: "Split", Body: "x."}},
		{Finding: &findings.Finding{File: "a.go", Line: 20, EndLine: 22, Title: "Moved", Body: "y."}},
	}, diff).Body
	gh := &fakeReviews{
		bodies: []string{body},
		comments: []github.ReviewComment{
			postedComment(101, 2, 2, "**[HIGH · bug] Split**\n\nx."),
			postedComment(102, 30, 31, "**[LOW] Moved**\n\ny."),
		},
		threads: []github.ReviewThread{thread("T101", 101, false), thread("T102", 102, false)},
	}

	got, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	require.NoError(t, got.ThreadsErr)
	pull := testPull
	assert.Equal(t, []Thread{
		{ID: "T101", Comment: 101, pull: pull, Point: findings.Finding{
			File: "a.go", Line: 2, EndLine: 8, Title: "Split", Body: "x.", Commit: postedOn}},
		{ID: "T102", Comment: 102, pull: pull, Point: findings.Finding{
			File: "a.go", Line: 30, EndLine: 31, Title: "Moved", Body: "y.", Commit: postedOn}},
	}, got.Threads)
}

// fakeResolve answers replies and the resolveReviewThread and
// unresolveReviewThread mutations, failing for the comments and threads
// given.
type fakeResolve struct {
	noGitHub
	replyErr     map[int64]error
	resolveErr   map[string]error
	unresolveErr map[string]error
	replies      map[int64]string
	resolved     map[string]bool
	order        []string
	// cancel, if set, is called after a thread is resolved, as if the
	// context timed out then.
	cancel context.CancelFunc
}

func (f *fakeResolve) ResolveThread(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		f.order = append(f.order, "cancelled")
		return err
	}
	f.order = append(f.order, "resolve "+id)
	if err := f.resolveErr[id]; err != nil {
		return err
	}
	if f.resolved == nil {
		f.resolved = map[string]bool{}
	}
	f.resolved[id] = true
	if f.cancel != nil {
		f.cancel()
	}
	return nil
}

func (f *fakeResolve) UnresolveThread(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		f.order = append(f.order, "cancelled")
		return err
	}
	f.order = append(f.order, "unresolve "+id)
	if err := f.unresolveErr[id]; err != nil {
		return err
	}
	delete(f.resolved, id)
	return nil
}

func (f *fakeResolve) Reply(ctx context.Context, pull github.Pull, id int64, body string) error {
	if err := ctx.Err(); err != nil {
		f.order = append(f.order, "cancelled")
		return err
	}
	if pull != testPull {
		return fmt.Errorf("wrong pull request %v", pull)
	}
	f.order = append(f.order, fmt.Sprintf("reply %d", id))
	if err := f.replyErr[id]; err != nil {
		return err
	}
	if f.replies == nil {
		f.replies = map[int64]string{}
	}
	f.replies[id] = body
	return nil
}

func openThread(id string, comment int64, title string) Thread {
	return Thread{ID: id, Comment: comment, pull: testPull,
		Point: findings.Finding{File: "a.go", Line: 2, Title: title, Commit: postedOn}}
}

// Bark resolves each fixed thread, then says on it why. A thread it
// couldn't resolve gets no reply, so a missing permission posts nothing;
// one it couldn't reply on is unresolved again, so a resolved thread always
// says why.
func TestResolve(t *testing.T) {
	t.Parallel()

	gh := &fakeResolve{
		resolveErr:   map[string]error{"T102": errors.New("HTTP 403")},
		replyErr:     map[int64]error{103: errors.New("HTTP 502"), 104: errors.New("HTTP 503")},
		unresolveErr: map[string]error{"T104": errors.New("HTTP 404")},
	}
	fixed := []Fixed{
		{Thread: openThread("T101", 101, "Nil map"), Reason: "m is checked\n  for nil   now."},
		{Thread: openThread("T102", 102, "Two"), Reason: "x"},
		{Thread: openThread("T103", 103, "Three"), Reason: "y"},
		{Thread: openThread("T104", 104, "Four"), Reason: "z"},
	}
	got, err := resolve(context.Background(), gh, fixed, "abcdef1234567890")

	assert.Equal(t, []Thread{fixed[0].Thread}, got)
	require.Error(t, err)
	assert.ErrorContains(t, err, `failed to resolve the thread of "Two": HTTP 403`)
	assert.ErrorContains(t, err, `failed to reply on the thread of "Three", so it was unresolved again: HTTP 502`)
	assert.ErrorContains(t, err, `failed to reply on the thread of "Four": HTTP 503`)
	assert.ErrorContains(t, err, `failed to unresolve it again, so it's resolved without saying why: HTTP 404`)
	assert.Equal(t, []string{"resolve T101", "reply 101", "resolve T102", "resolve T103", "reply 103", "unresolve T103",
		"resolve T104", "reply 104", "unresolve T104"}, gh.order)
	assert.Equal(t, map[string]bool{"T101": true, "T104": true}, gh.resolved)
	assert.Equal(t, []int64{101}, slices.Sorted(maps.Keys(gh.replies)))
	assert.Equal(t, fixedMarker+"\nFixed in `abcdef1`: m is checked for nil now.\n\n"+
		"_Bark's check found this fixed, so it resolved the thread. Unresolve it if it isn't fixed._", gh.replies[101])
}

// A thread resolved by someone without write access is unresolved first, so
// GitHub records that Bark resolved it: the next run would take it as open
// otherwise.
func TestResolveTakesOverResolution(t *testing.T) {
	t.Parallel()

	first, second := openThread("T101", 101, "One"), openThread("T102", 102, "Two")
	first.resolved, second.resolved = true, true
	gh := &fakeResolve{unresolveErr: map[string]error{"T102": errors.New("HTTP 403")}}

	got, err := resolve(context.Background(), gh, []Fixed{{Thread: first, Reason: "x"}, {Thread: second, Reason: "y"}}, "abcdef1234")
	assert.Equal(t, []Thread{first}, got)
	assert.ErrorContains(t, err, `failed to reopen the thread of "Two"`)
	assert.ErrorContains(t, err, "HTTP 403")
	assert.Equal(t, []string{"unresolve T101", "resolve T101", "reply 101", "unresolve T102"}, gh.order)
}

// When the time for resolving runs out between resolving a thread and
// replying on it, the thread is still unresolved again.
func TestResolveUnresolvesAfterTimeout(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	gh := &fakeResolve{cancel: cancel}
	got, err := resolve(ctx, gh, []Fixed{{Thread: openThread("T101", 101, "Nil map"), Reason: "x"}}, "abcdef1234")

	assert.Empty(t, got)
	assert.ErrorContains(t, err, `failed to reply on the thread of "Nil map", so it was unresolved again`)
	assert.Equal(t, []string{"resolve T101", "cancelled", "unresolve T101"}, gh.order)
	assert.Empty(t, gh.resolved)
}

// sameTitleHistory reads two reviews that raised "Nil map" in a.go: the first
// on lines 2 and 5, doubting another on 5, the second on line 2 again.
// resolved are the comments whose thread is resolved, and fixed those
// Bark said were fixed.
func sameTitleHistory(t *testing.T, resolved, fixed []int64) History {
	t.Helper()

	point := func(line int) findings.Event {
		return findings.Event{Finding: &findings.Finding{
			File:  "a.go",
			Line:  line,
			Title: "Nil map",
			Body:  "x.",
		}}
	}
	doubted := point(5)
	doubted.Finding.Doubt = "No."
	second := postedComment(103, 2, 2, "**[LOW] nil  MAP**\n\nx.")
	second.ReviewID = 2

	gh := &fakeReviews{
		bodies: []string{
			Build([]findings.Event{doubted, point(2), point(5)}, diff).Body,
			Build([]findings.Event{point(2)}, diff).Body,
		},
		comments: []github.ReviewComment{
			postedComment(101, 2, 2, "**[LOW] Nil map**\n\nx."),
			postedComment(102, 5, 5, "**[LOW] Nil map**\n\nx."),
			second,
		},
	}
	for _, c := range []int64{101, 102, 103} {
		gh.threads = append(gh.threads, thread(fmt.Sprintf("T%d", c), c, slices.Contains(resolved, c)))
	}
	for _, c := range fixed {
		gh.comments = append(gh.comments, reply(100+c, c, "github-actions[bot]", "Bot", "NONE", fixedMarker+"\nFixed."))
	}

	h, err := history(context.Background(), gh, "7")
	require.NoError(t, err)
	require.NoError(t, h.ThreadsErr)
	require.Len(t, h.Findings, 4)
	return h
}

func fixedPoints(h History) []bool {
	out := make([]bool, len(h.Findings))
	for i, f := range h.Findings {
		out[i] = f.Fixed
	}
	return out
}

// A resolved thread settles its own point, not others with the same title
// in the file: one elsewhere, one raised again since, or a doubted one.
func TestHistoryResolvedThreadMarksItsOwnPoint(t *testing.T) {
	t.Parallel()

	h := sameTitleHistory(t, []int64{101}, []int64{101})
	assert.Equal(t, []bool{false, true, false, false}, fixedPoints(h))
	assert.Empty(t, h.Findings[3].Resolved)

	h = sameTitleHistory(t, []int64{102}, nil)
	assert.Equal(t, resolvedNote, h.Findings[2].Resolved, "resolved by someone")
	assert.Equal(t, []bool{false, false, false, false}, fixedPoints(h))
	assert.Empty(t, h.Findings[0].Resolved)
	assert.Empty(t, h.Findings[1].Resolved)
	assert.Empty(t, h.Findings[3].Resolved)
}

// So does a thread Bark resolves in this run.
func TestHistoryMarkResolved(t *testing.T) {
	t.Parallel()

	h := sameTitleHistory(t, []int64{101}, nil)
	h.MarkResolved([]Thread{openThread("T102", 102, "Nil map"), openThread("T101", 101, "Nil map"), openThread("T9", 9, "Nil map")}, "abcdef1234")
	assert.Equal(t, []bool{false, false, true, false}, fixedPoints(h))
	assert.Equal(t, "fixed in abcdef1", h.Findings[2].Resolved)
	assert.Equal(t, resolvedNote, h.Findings[1].Resolved, "how it was resolved first stands")
}

// A comment moved to the lines its suggestion replaces isn't on the
// finding's own: it's still that finding's when no other shares its title.
func TestHistoryResolvedMovedComment(t *testing.T) {
	t.Parallel()

	one := findings.Event{Finding: &findings.Finding{
		File:  "a.go",
		Line:  2,
		Title: "One",
		Body:  "b",
	}}
	other := findings.Event{Finding: &findings.Finding{
		File:  "a.go",
		Line:  8,
		Title: "One",
		Body:  "b",
	}}
	for _, tt := range []struct {
		events []findings.Event
		want   []bool
	}{
		{[]findings.Event{one}, []bool{true}},
		{[]findings.Event{one, other}, []bool{false, false}},
	} {
		gh := &fakeReviews{
			bodies: []string{Build(tt.events, diff).Body},
			comments: []github.ReviewComment{
				postedComment(101, 4, 4, "**[LOW] One**\n\nb"),
				reply(201, 101, "github-actions[bot]", "Bot", "NONE", fixedMarker+"\nFixed."),
			},
			threads: []github.ReviewThread{thread("T101", 101, true)},
		}
		h, err := history(context.Background(), gh, "7")
		require.NoError(t, err)
		assert.Equal(t, tt.want, fixedPoints(h))
	}
}

// A bug Bark resolved as fixed that came back under the same title, and is
// still there after another push, gets a reply on its new thread.
func TestReplyOnRegressionThread(t *testing.T) {
	t.Parallel()

	h := sameTitleHistory(t, []int64{101, 102}, []int64{101, 102})
	assert.Equal(t, []bool{false, true, true, false}, fixedPoints(h), "the check still sees the new point as raised")

	gh := &fakeReplies{}
	_, err := replyOnThreads(context.Background(), gh, ReplyParams{
		Events:  []findings.Event{repeatOf(h.Findings[3], 4)},
		Scope:   Scope{Head: replyHead},
		History: h,
	}, spanOf(true))
	require.NoError(t, err)
	assert.Equal(t, []int64{103}, gh.ids)
}

func TestResolveUsesGH(t *testing.T) {
	ctx := context.Background()
	log := failingGH(t)

	got, err := Resolve(ctx, nil, "abcdef1234")
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Empty(t, calls(t, log), "nothing to resolve makes no call")

	fixed := []Fixed{{Thread: Thread{ID: "T_1", Point: findings.Finding{Title: "Nil map"}}, Reason: "checked"}}
	got, err = Resolve(ctx, fixed, "abcdef1234")
	assert.Empty(t, got)
	assert.ErrorContains(t, err, `failed to resolve the thread of "Nil map"`)
	assert.NotEmpty(t, calls(t, log))
}

// Of findings with one title whose lines overlap, a comment is the one's
// whose lines are exactly its own; otherwise it can't tell.
func TestPostedIndexOverlappingFindings(t *testing.T) {
	t.Parallel()

	wide := findings.Finding{
		File:    "a.go",
		Line:    10,
		EndLine: 20,
		Title:   "Leak",
	}
	inner := findings.Finding{File: "a.go", Line: 15, Title: "Leak"}
	wider := findings.Finding{
		File:    "a.go",
		Line:    5,
		EndLine: 30,
		Title:   "Leak",
	}

	tests := []struct {
		name     string
		start    int
		end      int
		recorded []findings.Finding
		want     int
	}{
		{name: "the inner one", start: 15, end: 15, recorded: []findings.Finding{wide, inner}, want: 1},
		{name: "the wide one", start: 10, end: 20, recorded: []findings.Finding{wider, wide, inner}, want: 1},
		{name: "part of one", start: 10, end: 10, recorded: []findings.Finding{wide, inner}, want: 0},
		{name: "two on its lines", start: 15, end: 15, recorded: []findings.Finding{wide, inner, inner}, want: -1},
		{name: "part of two", start: 12, end: 12, recorded: []findings.Finding{wide, wider}, want: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := reviewComment{
				Path:    "a.go",
				Line:    tt.start,
				EndLine: tt.end,
				Body:    "**[LOW] Leak**\n\nx.",
			}
			assert.Equal(t, tt.want, postedIndex(c, tt.recorded))
		})
	}
}
