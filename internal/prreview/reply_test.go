package prreview

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	replyHead = "abcdef1234567890abcdef1234567890abcdef12"
	replyBase = "1234567890abcdef1234567890abcdef12345678"
)

// fakeReplies records the replies posted, and fails those on the comments
// in fail.
type fakeReplies struct {
	noGitHub
	fail   map[int64]bool
	ids    []int64
	bodies []string
}

func (f *fakeReplies) Reply(_ context.Context, _ github.Pull, id int64, body string) error {
	if f.fail[id] {
		return errors.New("HTTP 502")
	}
	f.ids = append(f.ids, id)
	f.bodies = append(f.bodies, body)
	return nil
}

func threadOn(comment int64, title string, line int) Thread {
	return Thread{
		ID:      "T" + title + string(rune('0'+comment%10)),
		Comment: comment,
		pull:    testPull,
		Point: findings.Finding{
			File:    "a.go",
			Line:    line,
			EndLine: line,
			Title:   title,
			Commit:  postedOn,
		},
	}
}

func pointAt(title string, line int, severity findings.Severity) findings.Finding {
	return findings.Finding{
		File:     "a.go",
		Line:     line,
		Title:    title,
		Severity: severity,
	}
}

func repeatOf(point findings.Finding, line int) findings.Event {
	return findings.Event{Finding: &findings.Finding{
		File: "a.go", Line: line, Severity: findings.Low, Title: "Again", Body: "Still broken.",
		RaisedBefore: point.Title, Repeats: &point,
	}}
}

func escalationOf(point findings.Finding, line int) findings.Event {
	return findings.Event{Finding: &findings.Finding{
		File: "a.go", Line: line, Severity: findings.High, Title: "Worse", Body: "It panics.",
		Suggestion: "x := 1", Escalates: &point,
	}}
}

// spanOf maps every line to itself, changed or not.
func spanOf(changed bool) Span {
	return func(_, _ string, start, end int) (int, int, bool, error) { return start, end, changed, nil }
}

func TestReply(t *testing.T) {
	t.Parallel()

	nilMap, leak := pointAt("Nil map", 3, findings.Low), pointAt("Leak", 9, findings.Low)
	hist := History{
		Findings: []findings.Finding{nilMap, leak},
		Threads:  []Thread{threadOn(101, "Nil map", 3)},
		Answered: []Thread{threadOn(102, "Leak", 9)},
	}
	fresh := findings.Event{Finding: &findings.Finding{
		File:     "a.go",
		Line:     5,
		Title:    "New",
		Severity: findings.Low,
	}}
	doubted := findings.Event{Finding: &findings.Finding{
		File:  "a.go",
		Line:  5,
		Title: "Hmm",
		Doubt: "No.",
	}}
	verdict := findings.Event{Verdict: "Bye."}
	scope := Scope{Head: replyHead, Base: replyBase}
	fails := func(string, string, int, int) (int, int, bool, error) { return 0, 0, false, errors.New("no commit") }

	tests := []struct {
		name       string
		events     []findings.Event
		hist       History
		resolved   []Thread
		scope      Scope
		needReview bool
		span       Span
		fail       map[int64]bool
		want       []int64
		noReview   bool
		wantErr    string
		// covered is how many findings the replies cover, if not one each.
		covered int
	}{
		{name: "changed repeat", events: []findings.Event{repeatOf(nilMap, 3), verdict}, want: []int64{101}, noReview: true},
		{name: "unchanged repeat", events: []findings.Event{repeatOf(nilMap, 3)}, span: spanOf(false)},
		{name: "unchanged escalation", events: []findings.Event{escalationOf(nilMap, 3)}, span: spanOf(false), want: []int64{101}, noReview: true},
		{name: "answered thread", events: []findings.Event{repeatOf(leak, 9)}, want: []int64{102}, noReview: true},
		{name: "resolved in this run", events: []findings.Event{repeatOf(nilMap, 3)}, resolved: hist.Threads},
		{name: "no thread", events: []findings.Event{escalationOf(pointAt("Other", 3, findings.Low), 3)}},
		{name: "repeat on no line", events: []findings.Event{repeatOf(nilMap, 0)}},
		{name: "a new finding needs a review", events: []findings.Event{repeatOf(nilMap, 3), fresh}, want: []int64{101}},
		{name: "a doubted one doesn't", events: []findings.Event{repeatOf(nilMap, 3), doubted}, want: []int64{101}, noReview: true},
		{name: "unread output needs a review", events: []findings.Event{repeatOf(nilMap, 3), {Text: `{"file"`}}, want: []int64{101}},
		{name: "review needed anyway", events: []findings.Event{repeatOf(nilMap, 3)}, needReview: true, want: []int64{101}},
		{name: "partial review", events: []findings.Event{repeatOf(nilMap, 3)}, scope: Scope{Head: replyHead, Partial: true}, want: []int64{101}},
		{name: "steered review", events: []findings.Event{repeatOf(nilMap, 3)}, scope: Scope{Head: replyHead, Steered: true}, want: []int64{101}},
		{name: "an approval starts over", events: []findings.Event{repeatOf(nilMap, 3)}, scope: Scope{Head: replyHead, StartOver: true}, want: []int64{101}, noReview: true},
		{name: "unknown head", events: []findings.Event{repeatOf(nilMap, 3)}, scope: Scope{Head: "main"}},
		{name: "one reply a thread, for both findings", events: []findings.Event{repeatOf(nilMap, 3), escalationOf(nilMap, 3)},
			want: []int64{101}, noReview: true, covered: 2},
		{name: "a failed reply needs a review", events: []findings.Event{repeatOf(nilMap, 3), repeatOf(leak, 9)},
			fail: map[int64]bool{101: true}, want: []int64{102}, wantErr: "HTTP 502"},
		{name: "the last reply fails", events: []findings.Event{repeatOf(nilMap, 3), repeatOf(leak, 9)},
			fail: map[int64]bool{102: true}, want: []int64{101}, wantErr: "HTTP 502"},
		{name: "repeat that can't be compared", events: []findings.Event{repeatOf(nilMap, 3)}, span: fails},
		{name: "escalation that can't be compared", events: []findings.Event{escalationOf(nilMap, 3)}, span: fails, want: []int64{101}, noReview: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.span == nil {
				tt.span = spanOf(true)
			}
			if tt.scope.Head == "" {
				tt.scope = scope
			}
			gh := &fakeReplies{fail: tt.fail}
			got, err := replyOnThreads(context.Background(), gh, ReplyParams{
				Events:     tt.events,
				Scope:      tt.scope,
				History:    hist,
				Resolved:   tt.resolved,
				NeedReview: tt.needReview,
			}, tt.span)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}

			assert.Equal(t, tt.want, gh.ids)
			assert.Equal(t, tt.noReview, got.NoReview)

			replied := 0
			for i, e := range got.Events {
				if e.Finding != nil && e.Finding.Replied {
					replied++
					assert.False(t, tt.events[i].Finding.Replied, "the events passed in are left alone")
				}
			}
			assert.Equal(t, cmp.Or(tt.covered, len(tt.want)), replied)

			// Only a run without a review says where the next one starts.
			for i, body := range gh.bodies {
				s, ok := parseSaid(body)
				require.True(t, ok, body)
				assert.Equal(t, tt.noReview && i == len(gh.bodies)-1, s.Head != "")
				assert.Equal(t, s.Head != "" && tt.scope.StartOver, s.StartOver)
			}
		})
	}
}

// Points with the same title in one file are told apart by their lines, and
// get no reply when those don't settle it.
func TestReplySameTitle(t *testing.T) {
	t.Parallel()

	a, b := pointAt("Ignored error", 3, findings.Low), pointAt("Ignored error", 30, findings.Low)
	first, second := threadOn(101, "Ignored error", 3), threadOn(102, "ignored  error", 30)
	fixed, doubted := a, a
	fixed.Fixed = true
	doubted.Doubt = findings.DoubtedEarlier

	tests := []struct {
		name    string
		prior   []findings.Finding
		threads []Thread
		line    int
		want    []int64
	}{
		{"the first", []findings.Finding{a, b}, []Thread{first, second}, 3, []int64{101}},
		{"the second", []findings.Finding{a, b}, []Thread{first, second}, 30, []int64{102}},
		{"neither", []findings.Finding{a, b}, []Thread{first, second}, 15, nil},
		{"the other's thread is closed", []findings.Finding{a, b}, []Thread{second}, 3, nil},
		{"the only one raised, moved", []findings.Finding{b}, []Thread{second}, 3, []int64{102}},
		{"others fixed or doubted", []findings.Finding{fixed, doubted, b}, []Thread{second}, 3, []int64{102}},
		{"both on the line: the newest", []findings.Finding{a, a}, []Thread{first, threadOn(103, "Ignored error", 3)}, 3, []int64{103}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gh := &fakeReplies{}
			_, err := replyOnThreads(context.Background(), gh, ReplyParams{
				Events:  []findings.Event{escalationOf(b, tt.line)},
				Scope:   Scope{Head: replyHead},
				History: History{Findings: tt.prior, Threads: tt.threads},
			}, spanOf(true))
			require.NoError(t, err)
			assert.Equal(t, tt.want, gh.ids)
		})
	}
}

func TestStillBody(t *testing.T) {
	t.Parallel()

	point := pointAt("Nil map", 3, findings.Low)
	e := *escalationOf(point, 4).Finding
	e.EndLine = 6
	body := stillBody(e, said{
		Commit:   replyHead,
		Line:     4,
		EndLine:  6,
		Severity: "high",
	})
	assert.Contains(t, body, "\nStill there at `abcdef1`, now on lines 4-6, and worse than first raised: high, not low.\n\n**[HIGH] Worse**\n\nIt panics.")
	assert.NotContains(t, body, "```suggestion", "GitHub would apply it to the thread's old lines")
	assert.NotContains(t, body, findings.EscalatedNote)

	body = stillBody(*repeatOf(point, 4).Finding, said{Commit: replyHead, Line: 4})
	assert.Contains(t, body, "\nStill there after `abcdef1`, now on line 4.\n\n**[LOW] Again**")
}

func TestParseSaid(t *testing.T) {
	t.Parallel()

	want := said{
		Commit:   replyHead,
		Line:     4,
		EndLine:  5,
		Severity: "high",
		Head:     replyHead,
		Base:     replyBase,
	}
	got, ok := parseSaid(" \n" + stillBody(findings.Finding{}, want))
	assert.True(t, ok)
	assert.Equal(t, want, got)

	got, ok = parseSaid(stillMarker + `{"commit":"` + replyHead + `","severity":"awful","head":"--all","base":"` + replyBase + `"} -->`)
	assert.True(t, ok)
	assert.Equal(t, said{Commit: replyHead}, got, "only hashes and known severities are taken")

	for _, body := range []string{
		"Still there", stillMarker, stillMarker + "{} -->", stillMarker + "nonsense -->",
		stillMarker + `{"commit":"main; rm -rf /"} -->`, "> " + stillBody(findings.Finding{}, want),
	} {
		_, ok = parseSaid(body)
		assert.False(t, ok, body)
	}
}

// What a reply records is read back: the lines to compare next time, the
// severity, and where the next review starts.
func TestHistoryReadsStillThereReplies(t *testing.T) {
	t.Parallel()

	const reviewHead = "fc4cb814c9a4b110f6b03b5f77182099e9f1dfee"
	body := build([]findings.Event{
		{Finding: &findings.Finding{
			File:     "a.go",
			Line:     2,
			Title:    "Nil map",
			Body:     "x.",
			Severity: findings.Low,
		}},
		{Finding: &findings.Finding{
			File:     "a.go",
			Line:     5,
			Title:    "Leak",
			Body:     "x.",
			Severity: findings.Low,
		}},
	}, diff, Scope{Head: reviewHead}).Body

	raised := stillBody(*escalationOf(pointAt("Nil map", 2, findings.Low), 7).Finding,
		said{Commit: reviewHead, Line: 6, Severity: "high"}) + "\n\nThis won't fix itself."
	last := stillBody(*repeatOf(pointAt("Nil map", 2, findings.Low), 7).Finding,
		said{
			Commit: replyHead,
			Line:   7,
			Head:   replyHead,
			Base:   replyBase,
		})

	read := func(user string, votes int) History {
		userType := "User"
		if strings.HasSuffix(user, "[bot]") {
			userType = "Bot"
		}
		escalation := reply(201, 101, user, userType, "MEMBER", raised)
		repeat := reply(202, 101, user, userType, "MEMBER", last)
		repeat.CreatedAt = "2026-12-23T10:00:00Z"
		repeat.ThumbsDown = votes
		gh := &fakeReviews{
			bodies: []string{body},
			comments: []github.ReviewComment{
				postedComment(101, 2, 2, "**[LOW] Nil map**\n\nx."),
				postedComment(102, 5, 5, "**[LOW] Leak**\n\nx."),
				escalation, repeat,
				reply(203, 102, "dev", "User", "MEMBER", "Fixed, I think."),
			},
			threads:     []github.ReviewThread{thread("T101", 101, false), thread("T102", 102, false)},
			reactions:   map[int64][]github.Reactor{202: {{User: "boss", UserType: "User"}}},
			permissions: map[string]string{"boss": "admin", "maint": "write", "reader": "read"},
		}
		got, err := history(context.Background(), gh, "7")
		require.NoError(t, err)
		return got
	}

	got := read("maint", 0)
	require.Len(t, got.Threads, 1, "Bark's own reply doesn't answer the point")
	assert.Equal(t, findings.High, got.Threads[0].Point.Severity, "as the reply raised it")
	commit, line, end := got.Threads[0].lastSaid()
	assert.Equal(t, replyHead, commit)
	assert.Equal(t, []int{7, 7}, []int{line, end})
	require.Len(t, got.Answered, 1)
	assert.Equal(t, "T102", got.Answered[0].ID)
	assert.Equal(t, findings.High, got.Findings[0].Severity, "a later repeat doesn't undo an escalation")
	assert.Equal(t, findings.Low, got.Findings[1].Severity)
	assert.Empty(t, got.Findings[0].Dismissed, "a reply of Bark's quoting won't fix isn't a dismissal")
	assert.Equal(t, replyHead, got.Head)
	assert.Equal(t, replyBase, got.Base)

	got = read("reader", 0)
	assert.Empty(t, got.Threads)
	assert.Equal(t, reviewHead, got.Head, "anyone could write the marker")
	assert.Equal(t, findings.Low, got.Findings[0].Severity)

	got = read("other[bot]", 0)
	require.Len(t, got.Threads, 1, "a bot's reply doesn't answer the point")
	assert.Equal(t, reviewHead, got.Head, "nor is another bot's marker Bark's")
	assert.Equal(t, findings.Low, got.Findings[0].Severity)

	got = read("maint", 1)
	assert.Empty(t, got.Threads)
	assert.Equal(t, "👎 from boss", got.Findings[0].Dismissed)
}

// The newest of the reviews and the replies says where the next review
// starts.
func TestHistoryHeadNewest(t *testing.T) {
	t.Parallel()

	const reviewHead = "fc4cb814c9a4b110f6b03b5f77182099e9f1dfee"
	body := build([]findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "Nil map"}}}, diff, Scope{Head: reviewHead}).Body
	for created, want := range map[string]string{"2026-12-23T09:00:00Z": reviewHead, "2026-12-23T11:00:00Z": replyHead} {
		r := reply(201, 101, "github-actions[bot]", "Bot", "NONE", stillBody(findings.Finding{}, said{Commit: replyHead, Head: replyHead, StartOver: true}))
		r.CreatedAt = created
		gh := &datedReviews{
			fakeReviews: &fakeReviews{bodies: []string{body}, comments: []github.ReviewComment{postedComment(101, 2, 2, "**[LOW] Nil map**"), r}},
			at:          "2026-12-23T10:00:00Z",
		}
		got, err := history(context.Background(), gh, "7")
		require.NoError(t, err)
		assert.Equal(t, want, got.Head, created)
		assert.Equal(t, want == replyHead, got.StartOver, "from the same record as the head")
	}
}

// datedReviews gives every review of fakeReviews a time.
type datedReviews struct {
	*fakeReviews
	at string
}

func (d *datedReviews) Reviews(ctx context.Context, pull github.Pull) ([]github.Review, error) {
	rs, err := d.fakeReviews.Reviews(ctx, pull)
	for i := range rs {
		rs[i].SubmittedAt = d.at
	}
	return rs, err
}

// A finding Bark replied about is neither posted nor recorded again.
func TestBuildLeavesOutReplied(t *testing.T) {
	t.Parallel()

	e, r := escalationOf(pointAt("Nil map", 2, findings.Low), 2), repeatOf(pointAt("Leak", 3, findings.Low), 3)
	e.Finding.Replied, r.Finding.Replied = true, true
	got := Build([]findings.Event{e, r, {Verdict: "Bye."}}, diff)

	assert.Empty(t, got.Comments)
	assert.Empty(t, Recorded(got.Body))
	assert.NotContains(t, got.Body, "Raised before on this pull request")
	note := strings.Index(got.Body, "Still there from earlier reviews: 2 finding(s)")
	assert.Positive(t, note)
	assert.Less(t, note, strings.Index(got.Body, "Bye."))
}

// The check may find a point still there that the review didn't raise
// again: its thread gets a reply all the same, on the same conditions.
func TestReplyStillThere(t *testing.T) {
	t.Parallel()

	nilMap := pointAt("Nil map", 3, findings.Medium)
	thread := threadOn(101, "Nil map", 3)
	thread.Point.Severity = findings.Medium
	leak := threadOn(102, "Leak", 9)
	unplaced := escalationOf(nilMap, 30)
	fresh := findings.Event{Finding: &findings.Finding{
		File:     "a.go",
		Line:     5,
		Title:    "New",
		Severity: findings.Low,
	}}
	doubted := findings.Event{Finding: &findings.Finding{
		File:  "a.go",
		Line:  5,
		Title: "Hmm",
		Doubt: "No.",
	}}

	tests := []struct {
		name       string
		events     []findings.Event
		still      []Still
		prior      []findings.Finding
		resolved   []Thread
		span       Span
		want       []int64
		wantBody   string
		wantNoPost bool
	}{
		{
			name:       "changed",
			events:     []findings.Event{doubted, {Verdict: "Fine."}},
			still:      []Still{{Thread: thread, Reason: "m is\nwritten.", Severity: findings.Medium}},
			span:       spanOf(true),
			want:       []int64{101},
			wantBody:   "Still there after `abcdef1`, now on line 3.\n\nm is written.",
			wantNoPost: true,
		},
		{
			name:  "unchanged",
			still: []Still{{Thread: thread, Reason: "m is written.", Severity: findings.Low}},
			span:  spanOf(false),
		},
		{
			name:       "unchanged but worse",
			still:      []Still{{Thread: thread, Reason: "m is written.", Severity: findings.High}},
			span:       spanOf(false),
			want:       []int64{101},
			wantBody:   "Still there at `abcdef1`, now on line 3, and worse than first raised: high, not medium.\n\nm is written.",
			wantNoPost: true,
		},
		{
			name:     "a new finding needs a review",
			events:   []findings.Event{fresh},
			still:    []Still{{Thread: thread, Reason: "m is written."}},
			span:     spanOf(true),
			want:     []int64{101},
			wantBody: "Still there after `abcdef1`",
		},
		{
			name:       "raised again too: one reply, the finding's",
			events:     []findings.Event{repeatOf(nilMap, 3)},
			still:      []Still{{Thread: thread, Reason: "m is written."}},
			span:       spanOf(true),
			want:       []int64{101},
			wantBody:   "Still broken.",
			wantNoPost: true,
		},
		{
			name:     "an escalation of another point with its title",
			events:   []findings.Event{unplaced},
			still:    []Still{{Thread: thread, Reason: "m is written."}},
			prior:    []findings.Finding{nilMap, pointAt("Nil map", 30, findings.Medium)},
			span:     spanOf(true),
			want:     []int64{101},
			wantBody: "m is written.",
		},
		{
			name:     "resolved in this run",
			still:    []Still{{Thread: thread, Reason: "m is written."}},
			resolved: []Thread{thread},
			span:     spanOf(true),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gh := &fakeReplies{}
			got, err := replyOnThreads(context.Background(), gh, ReplyParams{
				Events:   tt.events,
				Scope:    Scope{Head: replyHead, Base: replyBase},
				History:  History{Findings: tt.prior, Threads: []Thread{thread, leak}},
				Resolved: tt.resolved,
				Still:    tt.still,
			}, tt.span)

			require.NoError(t, err)
			assert.Equal(t, tt.want, gh.ids)
			assert.Equal(t, tt.wantNoPost, got.NoReview)
			if len(tt.want) == 0 {
				return
			}

			require.Len(t, gh.bodies, 1)
			assert.Contains(t, gh.bodies[0], tt.wantBody)
			s, ok := parseSaid(gh.bodies[0])
			require.True(t, ok)
			assert.Equal(t, 3, s.Line)
			assert.Equal(t, tt.wantNoPost, s.Head != "", "a run without a review records where the next one starts")
		})
	}
}

func TestReplyCommitsOfThreadsStillThere(t *testing.T) {
	t.Parallel()

	got := ReplyCommits(ReplyParams{Still: []Still{{Thread: threadOn(101, "Nil map", 3)}}})
	assert.Equal(t, []string{postedOn}, got)
}

// Everything a run says of one thread goes in one reply, at the highest
// severity it was found at, and that reply covers every finding of it.
func TestReplyMergesWhatIsSaidOfAThread(t *testing.T) {
	t.Parallel()

	nilMap := pointAt("Nil map", 3, findings.Low)
	thread := threadOn(101, "Nil map", 3)
	thread.Point.Severity = findings.Low
	medium, high := escalationOf(nilMap, 3), escalationOf(nilMap, 3)
	medium.Finding.Severity, medium.Finding.Body = findings.Medium, "It may panic."
	low, repeatHigh := repeatOf(nilMap, 3), repeatOf(nilMap, 3)
	low.Finding.Title, low.Finding.Body = "Minor", "Barely\nmatters."
	repeatHigh.Finding.Severity = findings.High
	noLine := repeatOf(nilMap, 0)
	wasHigh := thread
	wasHigh.Point.Severity = findings.High

	tests := []struct {
		name     string
		events   []findings.Event
		still    []Still
		span     Span
		thread   Thread
		wantBody string
		wantEnd  string
		notWorse bool
	}{
		{
			name:     "two escalations",
			events:   []findings.Event{medium, high},
			span:     spanOf(true),
			wantBody: "high, not low.\n\n**[HIGH] Worse**\n\nIt panics.",
			wantEnd:  "\n\nAlso reported here:\n\n**[MEDIUM] Worse**\n\nIt may panic.\n\n```\nx := 1\n```",
		},
		{
			name:     "two repeats, the milder first",
			events:   []findings.Event{low, repeatHigh},
			span:     spanOf(true),
			thread:   wasHigh,
			wantBody: "now on line 3.\n\n**[HIGH] Again**\n\nStill broken.",
			wantEnd:  "\n\nAlso reported here:\n\n**[LOW] Minor**\n\nBarely\nmatters.",
			notWorse: true,
		},
		{
			name:     "a repeat on no line, under the check's reason",
			events:   []findings.Event{noLine},
			still:    []Still{{Thread: thread, Reason: "m is written."}},
			span:     spanOf(true),
			wantBody: "now on line 3.\n\nm is written.",
			wantEnd:  "\n\nAlso reported here:\n\n**[LOW] Again**\n\nStill broken.",
			notWorse: true,
		},
		{
			name:     "a repeat the check found worse",
			events:   []findings.Event{repeatOf(nilMap, 3)},
			still:    []Still{{Thread: thread, Reason: "m is written.", Severity: findings.High}},
			span:     spanOf(false),
			wantBody: "high, not low.\n\n**[HIGH] Again**\n\nStill broken.",
			wantEnd:  "\n\nBark's check: m is written.",
		},
		{
			name:     "an escalation the check found worse still",
			events:   []findings.Event{medium},
			still:    []Still{{Thread: thread, Reason: "m is written.", Severity: findings.High}},
			span:     spanOf(true),
			wantBody: "high, not low.\n\n**[HIGH] Worse**\n\nIt may panic.",
			wantEnd:  "\n\nBark's check: m is written.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.thread.ID == "" {
				tt.thread = thread
			}
			gh := &fakeReplies{}
			got, err := replyOnThreads(context.Background(), gh, ReplyParams{
				Events:  tt.events,
				Scope:   Scope{Head: replyHead},
				History: History{Findings: []findings.Finding{nilMap}, Threads: []Thread{tt.thread}},
				Still:   tt.still,
			}, tt.span)

			require.NoError(t, err)
			require.Len(t, gh.bodies, 1)
			assert.Contains(t, gh.bodies[0], tt.wantBody)
			assert.True(t, strings.HasSuffix(gh.bodies[0], tt.wantEnd), gh.bodies[0])
			s, ok := parseSaid(gh.bodies[0])
			require.True(t, ok)
			assert.Equal(t, !tt.notWorse, s.Severity == "high")
			assert.True(t, got.NoReview)
			for _, e := range got.Events {
				assert.True(t, e.Finding.Replied)
			}
		})
	}
}

// A repeat with no thread to reply on is only shown in the review's "Raised
// before" block, so a reply on another thread doesn't stand in for it.
func TestReplyKeepsReviewForRepeatWithoutThread(t *testing.T) {
	t.Parallel()

	nilMap, leak, bodyOnly := pointAt("Nil map", 3, findings.Low), pointAt("Leak", 9, findings.Low), pointAt("Body only", 20, findings.Low)
	hist := History{
		Findings: []findings.Finding{nilMap, leak, bodyOnly},
		Threads:  []Thread{threadOn(101, "Nil map", 3), threadOn(102, "Leak", 9)},
	}
	// Only the first thread's lines changed: the second stays quiet.
	span := func(_, _ string, start, end int) (int, int, bool, error) { return start, end, start == 3, nil }

	for _, tt := range []struct {
		name  string
		other findings.Finding
		want  bool
	}{
		{name: "no thread", other: bodyOnly, want: false},
		{name: "a quiet thread", other: leak, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gh := &fakeReplies{}
			got, err := replyOnThreads(context.Background(), gh, ReplyParams{
				Events:  []findings.Event{repeatOf(nilMap, 3), repeatOf(tt.other, tt.other.Line)},
				Scope:   Scope{Head: replyHead},
				History: hist,
			}, span)

			require.NoError(t, err)
			assert.Equal(t, []int64{101}, gh.ids)
			assert.Equal(t, tt.want, got.NoReview)
		})
	}
}

// When the check says which thread a finding is of, that's the one, even if
// a newer thread with the same title is on the same lines.
func TestReplyOnTheThreadTheCheckNamed(t *testing.T) {
	t.Parallel()

	nilMap := pointAt("Nil map", 3, findings.Low)
	older, newer := threadOn(101, "Nil map", 3), threadOn(102, "Nil map", 3)
	linked := repeatOf(nilMap, 3)
	linked.Finding.Thread = older.ID

	gh := &fakeReplies{}
	_, err := replyOnThreads(context.Background(), gh, ReplyParams{
		Events:  []findings.Event{linked},
		Scope:   Scope{Head: replyHead},
		History: History{Findings: []findings.Finding{nilMap, nilMap}, Threads: []Thread{older, newer}},
	}, spanOf(true))

	require.NoError(t, err)
	assert.Equal(t, []int64{101}, gh.ids)
}
