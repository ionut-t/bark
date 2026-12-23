package prreview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/github"
)

// A finding that repeats a point whose thread is still open gets a reply on
// that thread, not a place in the new review, when there's something new to
// say; so does a point the review missed but Bark's check found still there: the thread's lines changed and the problem is still there, or it's
// more severe than the point was posted at. Any other repeat gets no reply,
// so a push doesn't notify every open thread.

// stillMarker starts every such reply, followed by what it records (said)
// as JSON and the end of the HTML comment.
const stillMarker = "<!-- bark-still-there "

// said is what a reply on a thread records, so later reviews know what
// Bark last said there.
type said struct {
	// Commit is the pull request's head the reply is about, and Line and
	// EndLine where the problem was then (0 if it wasn't on a line).
	Commit  string `json:"commit"`
	Line    int    `json:"line,omitempty"`
	EndLine int    `json:"end_line,omitempty"`
	// Severity is set when the reply raised the point's severity.
	Severity string `json:"severity,omitempty"`
	// Head and Base are what a posted review would have recorded (see
	// reviewedCommits), on the last reply of a run that posted no review.
	Head string `json:"head,omitempty"`
	Base string `json:"base,omitempty"`
}

// parseSaid reads what a still-there reply records, or returns false if
// body isn't one.
func parseSaid(body string) (said, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(body), stillMarker)
	if !ok {
		return said{}, false
	}
	record, _, ok := strings.Cut(rest, " -->")

	var s said
	// The commits are read back into git commands: take only hashes.
	if !ok || json.Unmarshal([]byte(record), &s) != nil || !commitHash.MatchString(s.Commit) {
		return said{}, false
	}
	if !commitHash.MatchString(s.Head) {
		s.Head = ""
	}
	if s.Head == "" || !commitHash.MatchString(s.Base) {
		s.Base = ""
	}
	switch findings.Severity(s.Severity) {
	case findings.Critical, findings.High, findings.Medium, findings.Low:
	default:
		s.Severity = ""
	}
	return s, true
}

// Span says where lines start..end of path at commit, or the lines that
// replaced them, are now, and whether any of them changed.
type Span func(commit, path string, start, end int) (newStart, newEnd int, changed bool, err error)

// Replies is what Reply did.
type Replies struct {
	// Events are the review's events, with Replied set on the findings
	// that got a reply.
	Events []findings.Event
	// Threads are the threads it replied on.
	Threads []Thread
	// NoReview is true when the replies are all the review had to say, and
	// they recorded the commit the next review can start from: posting the
	// review would add nothing.
	NoReview bool
}

// ReplyParams is the review Reply posts replies for, and what came before it.
type ReplyParams struct {
	// Events are the review's events, and Scope what it covered.
	Events []findings.Event
	Scope  Scope
	// History is what earlier reviews raised.
	History History
	// Resolved are the threads Bark resolved in this run: they get no reply.
	Resolved []Thread
	// Still are the open threads whose points Bark's check found still
	// there, whether or not the review raised them again.
	Still []Still
	// NeedReview is set when the review is posted whatever the replies say
	// (to approve, for example).
	NeedReview bool
}

// Still is a thread whose point Bark's check found still there.
type Still struct {
	Thread Thread
	Reason string
	// Severity is how severe the problem is now, or "" if unknown.
	Severity findings.Severity
}

// raises reports whether the problem is more severe than the thread says.
func (s Still) raises() bool {
	return s.Severity != "" && s.Severity.Raises(s.Thread.Point.Severity)
}

// Reply replies on the open threads whose points the review's findings
// repeat, or the check found still there, with something new to say. span finds the threads' lines now.
//
// A finding whose reply failed is left as it was, to go in the review. The
// errors, those of span too, are joined.
func Reply(ctx context.Context, p ReplyParams, span Span) (Replies, error) {
	return replyOnThreads(ctx, github.New(), p, span)
}

func replyOnThreads(ctx context.Context, gh client, params ReplyParams, span Span) (Replies, error) {
	events, scope := params.Events, params.Scope
	out := Replies{Events: events}
	if !commitHash.MatchString(scope.Head) {
		return out, nil
	}
	plan, err := planReplies(params, span)
	if len(plan) == 0 {
		return out, err
	}
	errs := []error{err}

	out.Events = slices.Clone(events)
	only := !params.NeedReview && !scope.Partial && onlyReplies(events, plan)
	for i, p := range plan {
		s := p.said
		s.Commit = scope.Head
		// Only the last reply, once the others are posted: if one fails,
		// the review is posted and records the head itself.
		last := only && i == len(plan)-1 && len(out.Threads) == i
		if last {
			s.Head, s.Base = scope.Head, scope.Base
		}

		if err := gh.Reply(ctx, p.thread.pull, p.thread.Comment, p.body(s)); err != nil {
			errs = append(errs, fmt.Errorf("failed to reply on the thread of %q: %w", p.thread.Point.Title, err))
			continue
		}
		if p.finding != nil {
			f := *p.finding
			f.Replied = true
			out.Events[p.event].Finding = &f
		}
		out.Threads = append(out.Threads, p.thread)
		out.NoReview = last
	}
	return out, errors.Join(errs...)
}

// ReplyCommits returns the commits Reply compares with the head for p: those
// of the threads still there, or whose points p's events may repeat.
func ReplyCommits(p ReplyParams) []string {
	var commits []string
	for _, s := range p.Still {
		if commit, _, _ := s.Thread.lastSaid(); !slices.Contains(commits, commit) {
			commits = append(commits, commit)
		}
	}
	for _, e := range p.Events {
		point := earlierPoint(e.Finding)
		if point == nil {
			continue
		}
		for _, t := range p.History.replyThreads() {
			if commit, _, _ := t.lastSaid(); samePoint(t.Point, *point) && !slices.Contains(commits, commit) {
				commits = append(commits, commit)
			}
		}
	}
	return commits
}

// plannedReply is a reply to post on thread: for finding, the event's by
// index, or, when that's nil, for reason, the check's.
type plannedReply struct {
	event   int
	finding *findings.Finding
	reason  string
	thread  Thread
	// said is what it records, without the commits.
	said said
}

// body is the reply, which records s.
func (p plannedReply) body(s said) string {
	if p.finding != nil {
		return stillBody(*p.finding, s)
	}
	return stillStart(s, p.thread.Point.Severity) + quotedReason(p.reason)
}

func planReplies(p ReplyParams, span Span) ([]plannedReply, error) {
	var open []Thread
	for _, t := range p.History.replyThreads() {
		if !slices.ContainsFunc(p.Resolved, func(r Thread) bool { return r.ID == t.ID }) {
			open = append(open, t)
		}
	}

	var plan []plannedReply
	var errs []error
	addErr := func(err error) {
		if !slices.ContainsFunc(errs, func(o error) bool { return o.Error() == err.Error() }) {
			errs = append(errs, err)
		}
	}
	used := map[string]bool{}
	// A thread gets one reply a run; the escalations come first, as they
	// say more than that the point is still there.
	for _, escalations := range []bool{true, false} {
		for i, e := range p.Events {
			point := earlierPoint(e.Finding)
			if point == nil || (e.Finding.Escalates != nil) != escalations {
				continue
			}
			t, changed, err := threadOf(*e.Finding, *point, open, p.History.Findings, span)
			if err != nil {
				addErr(err)
			}
			if t == nil || used[t.ID] {
				continue
			}
			if !escalations && (!changed || e.Finding.Line <= 0) {
				continue
			}
			used[t.ID] = true

			s := said{Line: e.Finding.Line, EndLine: e.Finding.EndLine}
			if escalations {
				s.Severity = severityName(e.Finding.Severity)
			}
			plan = append(plan, plannedReply{event: i, finding: e.Finding, thread: *t, said: s})
		}
	}

	// What the review missed. The findings' replies say more.
	for _, still := range p.Still {
		t := still.Thread
		if used[t.ID] || !slices.ContainsFunc(open, func(o Thread) bool { return o.ID == t.ID }) || escalatedInReview(p.Events, plan, t) {
			continue
		}

		commit, line, end := t.lastSaid()
		var s said
		changed := false
		if line > 0 {
			var err error
			s.Line, s.EndLine, changed, err = span(commit, t.Point.File, line, end)
			if err != nil {
				addErr(err)
				s.Line, s.EndLine, changed = 0, 0, false
			}
		}
		if still.raises() {
			s.Severity = severityName(still.Severity)
		} else if !changed {
			continue
		}

		used[t.ID] = true
		plan = append(plan, plannedReply{event: -1, reason: still.Reason, thread: t, said: s})
	}
	return plan, errors.Join(errs...)
}

// escalatedInReview reports whether a finding of events that plan has no
// reply for raises t's point at a higher severity: it's posted as a comment
// of its own, which a reply on t would only repeat.
func escalatedInReview(events []findings.Event, plan []plannedReply, t Thread) bool {
	for i, e := range events {
		if e.Finding == nil || e.Finding.SetAside() || e.Finding.Escalates == nil || !samePoint(t.Point, *e.Finding.Escalates) {
			continue
		}
		if !slices.ContainsFunc(plan, func(p plannedReply) bool { return p.event == i }) {
			return true
		}
	}
	return false
}

func severityName(s findings.Severity) string {
	return strings.ToLower(strings.TrimSpace(string(s)))
}

// earlierPoint returns the point raised before that f repeats, if it's one
// that may get a reply.
func earlierPoint(f *findings.Finding) *findings.Finding {
	switch {
	case f == nil || f.Doubt != "" || f.Dismissed != "":
		return nil
	case f.Escalates != nil:
		return f.Escalates
	case f.RaisedBefore != "":
		return f.Repeats
	}
	return nil
}

// threadOf returns the thread in open of point, which f repeats, and
// whether the thread's lines changed since Bark last said something there.
// It's nil when there's none, or when it can't tell which it is: earlier
// reviews may have raised points with the same title in one file, some
// without an open thread, and then only the thread whose lines f is on is
// the point's.
func threadOf(f, point findings.Finding, open []Thread, prior []findings.Finding, span Span) (*Thread, bool, error) {
	raised := 0
	for _, p := range prior {
		if samePoint(p, point) && !p.Fixed && p.Doubt == "" {
			raised++
		}
	}
	var same []Thread
	for _, t := range open {
		if samePoint(t.Point, point) {
			same = append(same, t)
		}
	}
	byLine := raised > 1 || len(same) > 1

	var found *Thread
	var foundChanged bool
	for _, t := range same {
		commit, line, end := t.lastSaid()
		var start, newEnd int
		var changed bool
		if line > 0 {
			var err error
			start, newEnd, changed, err = span(commit, t.Point.File, line, end)
			if err != nil {
				if byLine {
					return nil, false, err
				}
				// It's still the point's thread, for an escalation.
				return &t, false, nil
			}
		}
		if byLine && (start <= 0 || f.Line <= 0 || f.Line > newEnd || start > max(f.EndLine, f.Line)) {
			continue
		}
		// Of threads on the same lines too, the newest.
		if found == nil || t.Comment > found.Comment {
			found, foundChanged = &t, changed
		}
	}
	return found, foundChanged, nil
}

func samePoint(a, b findings.Finding) bool {
	return a.File == b.File && strings.EqualFold(oneLine(a.Title), oneLine(b.Title))
}

// onlyReplies reports whether the replies in plan are all that events have
// to say: every other finding is set aside, and Bark could read them all.
func onlyReplies(events []findings.Event, plan []plannedReply) bool {
	for i, e := range events {
		if strings.TrimSpace(e.Text) != "" {
			return false
		}
		if e.Finding == nil || e.Finding.SetAside() {
			continue
		}
		if !slices.ContainsFunc(plan, func(p plannedReply) bool { return p.event == i }) {
			return false
		}
	}
	return true
}

// replyThreads are the threads Bark may reply on: the open ones, answered
// or not.
func (h History) replyThreads() []Thread {
	return slices.Concat(h.Threads, h.Answered)
}

// lastSaid returns the commit Bark last said something about on t, and the
// lines it was about then: its last still-there reply, or the comment that
// starts the thread. The lines are 0 if that reply wasn't about any.
func (t Thread) lastSaid() (commit string, line, end int) {
	if t.said != nil {
		return t.said.Commit, t.said.Line, max(t.said.EndLine, t.said.Line)
	}
	return t.Point.Commit, t.Point.Line, max(t.Point.EndLine, t.Point.Line)
}

// stillBody is the reply for f, which records s. A suggestion is shown as
// plain code: GitHub would apply it to the lines the thread was started on.
func stillBody(f findings.Finding, s said) string {
	var earlier findings.Severity
	if f.Escalates != nil {
		earlier = f.Escalates.Severity
	}

	f.Escalates = nil
	return stillStart(s, earlier) + commentBody(f, false)
}

// stillStart starts a reply that records s: that the point is still there,
// where, and if s raises its severity, that it was earlier.
func stillStart(s said, earlier findings.Severity) string {
	// json.Marshal escapes < and >, so nothing can end the comment early.
	record, _ := json.Marshal(s)

	where := ""
	switch {
	case s.EndLine > s.Line && s.Line > 0:
		where = fmt.Sprintf(", now on lines %d-%d", s.Line, s.EndLine)
	case s.Line > 0:
		where = fmt.Sprintf(", now on line %d", s.Line)
	}

	head := s.Commit[:min(shortHash, len(s.Commit))]
	still := fmt.Sprintf("Still there after `%s`%s.", head, where)
	if s.Severity != "" {
		still = fmt.Sprintf("Still there at `%s`%s, and worse than first raised: %s, not %s.",
			head, where, s.Severity, severityName(earlier))
	}

	return stillMarker + string(record) + " -->\n" + still + "\n\n"
}
