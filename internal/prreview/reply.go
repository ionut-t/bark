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
	// Head, Base and StartOver are what a posted review would have recorded
	// (see reviewedCommits), on the last reply of a run that posted no
	// review.
	Head      string `json:"head,omitempty"`
	Base      string `json:"base,omitempty"`
	StartOver bool   `json:"start_over,omitempty"`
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
// repeat, or the check found still there, with something new to say. span
// finds the threads' lines now.
//
// A finding whose reply failed is left as it was, to go in the review. The
// errors, those of span too, are joined.
func Reply(ctx context.Context, params ReplyParams, span Span) (Replies, error) {
	return replyOnThreads(ctx, github.New(), params, span)
}

func replyOnThreads(ctx context.Context, gh client, params ReplyParams, span Span) (Replies, error) {
	events, scope := params.Events, params.Scope
	out := Replies{Events: events}
	if !commitHash.MatchString(scope.Head) {
		return out, nil
	}
	plan, unmatched, err := planReplies(params, span)
	if len(plan) == 0 {
		return out, err
	}
	errs := []error{err}

	out.Events = slices.Clone(events)
	only := !params.NeedReview && !scope.mayMiss() && !unmatched && onlyReplies(events, plan)
	for i, planned := range plan {
		record := planned.said
		record.Commit = scope.Head
		// Only the last reply, once the others are posted: if one fails,
		// the review is posted and records the head itself.
		last := only && i == len(plan)-1 && len(out.Threads) == i
		if last {
			record.Head, record.Base, record.StartOver = scope.Head, scope.Base, scope.StartOver
		}

		if err := gh.Reply(ctx, planned.thread.pull, planned.thread.Comment, planned.body(record)); err != nil {
			errs = append(errs, fmt.Errorf("failed to reply on the thread of %q: %w", planned.thread.Point.Title, err))
			continue
		}
		for _, i := range planned.events {
			f := *events[i].Finding
			f.Replied = true
			out.Events[i].Finding = &f
		}
		out.Threads = append(out.Threads, planned.thread)
		out.NoReview = last
	}
	return out, errors.Join(errs...)
}

// ReplyCommits returns the commits Reply compares with the head: those of
// the threads still there, or whose points the review's events may repeat.
func ReplyCommits(params ReplyParams) []string {
	var commits []string
	for _, still := range params.Still {
		if commit, _, _ := still.Thread.lastSaid(); !slices.Contains(commits, commit) {
			commits = append(commits, commit)
		}
	}
	for _, e := range params.Events {
		point := earlierPoint(e.Finding)
		if point == nil {
			continue
		}
		for _, t := range params.History.replyThreads() {
			if commit, _, _ := t.lastSaid(); samePoint(t.Point, *point) && !slices.Contains(commits, commit) {
				commits = append(commits, commit)
			}
		}
	}
	return commits
}

// plannedReply is a reply to post on thread: for finding, or, when that's
// nil, for reason, the check's.
type plannedReply struct {
	thread  Thread
	finding *findings.Finding
	// reason is left out of a reply for finding, unless it's why the point
	// is more severe than finding says.
	reason string
	// others are the other findings the reply covers, shown after it.
	others []*findings.Finding
	// events are the indexes of the events the reply covers: every finding
	// of the thread's point.
	events []int
	// said is what it records, without the commits.
	said said
}

// body is the reply, with record in it.
func (p plannedReply) body(record said) string {
	var b strings.Builder
	b.WriteString(p.lead(record))
	for i, other := range p.others {
		if i == 0 {
			b.WriteString("\n\nAlso reported here:")
		}
		f := *other
		f.Escalates = nil
		b.WriteString("\n\n" + commentBody(f, false))
	}
	return b.String()
}

// lead is the reply without the other findings it covers.
func (p plannedReply) lead(record said) string {
	if p.finding == nil {
		return stillStart(record, p.thread.Point.Severity) + quotedReason(p.reason)
	}

	f := *p.finding
	if record.Severity != "" {
		f.Severity = findings.Severity(record.Severity)
		if f.Escalates == nil {
			f.Escalates = &p.thread.Point
		}
	}

	body := stillBody(f, record)
	if p.reason != "" {
		body += "\n\nBark's check: " + quotedReason(p.reason)
	}
	return body
}

// threadNews is what a run found of one open thread's point.
type threadNews struct {
	thread Thread
	// changed is whether the thread's lines changed since Bark last said
	// something there.
	changed bool
	// events are the indexes of the findings that repeat the point.
	events []int
	// still is what the check said of the thread, if it's still there, and
	// line and end where its lines are now.
	still     *Still
	line, end int
}

// planReplies returns the replies to post, one a thread at most, and whether
// a repeat has no thread it belongs to: only the review shows it.
func planReplies(params ReplyParams, span Span) (plan []plannedReply, unmatched bool, err error) {
	news, unmatched, err := findNews(params, span)
	for _, n := range news {
		if reply, ok := n.reply(params.Events); ok {
			plan = append(plan, reply)
		}
	}
	return plan, unmatched, err
}

// findNews gathers what the run says of each open thread, in the order it's
// said.
func findNews(params ReplyParams, span Span) (news []*threadNews, unmatched bool, err error) {
	var open []Thread
	for _, t := range params.History.replyThreads() {
		if !slices.ContainsFunc(params.Resolved, func(r Thread) bool { return r.ID == t.ID }) {
			open = append(open, t)
		}
	}
	newsOf := func(t Thread) *threadNews {
		if i := slices.IndexFunc(news, func(n *threadNews) bool { return n.thread.ID == t.ID }); i >= 0 {
			return news[i]
		}
		return nil
	}

	var errs []error
	addErr := func(err error) {
		if err != nil && !slices.ContainsFunc(errs, func(o error) bool { return o.Error() == err.Error() }) {
			errs = append(errs, err)
		}
	}

	for i, e := range params.Events {
		point := earlierPoint(e.Finding)
		if point == nil {
			continue
		}
		t, changed, err := threadOf(*e.Finding, *point, open, params.History.Findings, span)
		addErr(err)
		if t == nil {
			// An escalation is posted as a comment, so the review isn't
			// left out anyway.
			unmatched = true
			continue
		}

		n := newsOf(*t)
		if n == nil {
			n = &threadNews{thread: *t, changed: changed}
			news = append(news, n)
		}
		n.events = append(n.events, i)
	}

	for _, still := range params.Still {
		n := newsOf(still.Thread)
		if n == nil {
			if !slices.ContainsFunc(open, func(t Thread) bool { return t.ID == still.Thread.ID }) {
				continue
			}
			n = &threadNews{thread: still.Thread}
			news = append(news, n)
		}
		n.still = &still

		commit, line, end := n.thread.lastSaid()
		if line <= 0 {
			continue
		}
		start, newEnd, changed, err := span(commit, n.thread.Point.File, line, end)
		if err != nil {
			addErr(err)
			continue
		}
		n.line, n.end, n.changed = start, newEnd, changed
	}
	return news, unmatched, errors.Join(errs...)
}

// reply returns the reply for n, or false when there's nothing new to say:
// the thread's lines didn't change, and nothing found the point more severe.
// The most severe finding says it, an escalation before a repeat, at the
// highest severity found.
func (n *threadNews) reply(events []findings.Event) (plannedReply, bool) {
	out := plannedReply{thread: n.thread, events: n.events}

	for _, i := range n.events {
		f := events[i].Finding
		if f.Escalates == nil && f.Line <= 0 {
			continue
		}
		if out.finding == nil || saysMore(f, out.finding) {
			out.finding = f
		}
	}
	for _, i := range n.events {
		if f := events[i].Finding; f != out.finding {
			out.others = append(out.others, f)
		}
	}

	var severity findings.Severity
	if out.finding != nil && out.finding.Escalates != nil {
		severity = out.finding.Severity
	}
	if n.still != nil {
		raised := n.still.raises() && (severity == "" || n.still.Severity.Raises(severity))
		if raised {
			severity = n.still.Severity
		}
		if raised || out.finding == nil {
			out.reason = n.still.Reason
		}
	}
	if (out.finding == nil && n.still == nil) || (severity == "" && !n.changed) {
		return plannedReply{}, false
	}

	out.said = said{Line: n.line, EndLine: n.end, Severity: severityName(severity)}
	if out.finding != nil {
		out.said.Line, out.said.EndLine = out.finding.Line, out.finding.EndLine
	}
	return out, true
}

// saysMore reports whether a reply is better written for f than for other:
// it's an escalation and other isn't, or it's more severe.
func saysMore(f, other *findings.Finding) bool {
	if escalates := f.Escalates != nil; escalates != (other.Escalates != nil) {
		return escalates
	}
	return f.Severity.Raises(other.Severity)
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
// the point's. The thread the check named (f.Thread) is the one, whatever
// else is open.
func threadOf(f, point findings.Finding, open []Thread, prior []findings.Finding, span Span) (*Thread, bool, error) {
	raised := 0
	for _, earlier := range prior {
		if samePoint(earlier, point) && !earlier.Fixed && earlier.Doubt == "" {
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
	if i := slices.IndexFunc(same, func(t Thread) bool { return f.Thread != "" && t.ID == f.Thread }); i >= 0 {
		same, byLine = same[i:i+1], false
	}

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
	return a.File == b.File && strings.EqualFold(findings.OneLine(a.Title), findings.OneLine(b.Title))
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
		if !slices.ContainsFunc(plan, func(planned plannedReply) bool { return slices.Contains(planned.events, i) }) {
			return false
		}
	}
	return true
}

// replyThreads are the threads Bark may reply on: the open ones, answered
// or not. One someone without write access resolved is left out: GitHub
// folds it, so nobody would see the reply.
func (h History) replyThreads() []Thread {
	return slices.DeleteFunc(slices.Concat(h.Threads, h.Answered), func(t Thread) bool {
		return t.resolved
	})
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

// stillBody is the reply for f, with record in it. A suggestion is shown as
// plain code: GitHub would apply it to the lines the thread was started on.
func stillBody(f findings.Finding, record said) string {
	var earlier findings.Severity
	if f.Escalates != nil {
		earlier = f.Escalates.Severity
	}

	f.Escalates = nil
	return stillStart(record, earlier) + commentBody(f, false)
}

// stillStart starts a reply with record in it: that the point is still
// there, where, and if record raises its severity, what it was earlier.
func stillStart(record said, earlier findings.Severity) string {
	// json.Marshal escapes < and >, so nothing can end the comment early.
	encoded, _ := json.Marshal(record)

	where := ""
	switch {
	case record.EndLine > record.Line && record.Line > 0:
		where = fmt.Sprintf(", now on lines %d-%d", record.Line, record.EndLine)
	case record.Line > 0:
		where = fmt.Sprintf(", now on line %d", record.Line)
	}

	head := record.Commit[:min(shortHash, len(record.Commit))]
	still := fmt.Sprintf("Still there after `%s`%s.", head, where)
	if record.Severity != "" {
		still = fmt.Sprintf("Still there at `%s`%s, and worse than first raised: %s, not %s.",
			head, where, record.Severity, severityName(earlier))
	}

	return stillMarker + string(encoded) + " -->\n" + still + "\n\n"
}
