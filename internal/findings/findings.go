// Package findings parses structured review output. The model streams JSON
// Lines: one object per finding, then a closing verdict. The parser turns
// each complete line into an Event as soon as it arrives, so a review can be
// rendered while it streams.
package findings

import (
	"encoding/json"
	"strings"
)

// Severity is how serious a finding is. The model is asked for one of the
// constants below, but a Finding keeps whatever it wrote (lowercased) so an
// odd value stays visible; code that compares severities should treat values
// outside the scale as Medium.
type Severity string

const (
	Critical Severity = "critical"
	High     Severity = "high"
	Medium   Severity = "medium"
	Low      Severity = "low"
)

// Finding is one issue in the reviewed diff. Every field except Remark is
// plain and neutral; Remark carries the reviewer persona's voice and is meant
// for people only.
// DoubtedEarlier is the Doubt of a point raised before that Bark's check
// doubted in the review that raised it. A later finding that repeats it
// isn't doubted for that: the check judges it afresh.
const DoubtedEarlier = "Bark's check doubted this point in an earlier review."

type Finding struct {
	File string `json:"file"`
	// Line is the first line of the issue in the new version of File, or 0
	// if the issue isn't tied to a line.
	Line int `json:"line,omitempty"`
	// EndLine is the last line of the issue when it spans several lines.
	EndLine  int      `json:"end_line,omitempty"`
	Severity Severity `json:"severity"`
	Category string   `json:"category"`
	Title    string   `json:"title"`
	Body     string   `json:"body"`
	// Original is the current text of Line..EndLine, copied by the model
	// when it writes a Suggestion, so the lines it replaces can be checked
	// against the diff.
	Original string `json:"original,omitempty"`
	// Suggestion is replacement code for Line..EndLine, exactly as it should
	// appear in the file.
	Suggestion string `json:"suggestion,omitempty"`
	Remark     string `json:"remark,omitempty"`
	// Repaired is true when the model's line wasn't valid JSON and Bark
	// fixed it. A broken line can be read more than one way, so a repaired
	// finding's fields, the suggestion in particular, may be cut short.
	Repaired bool `json:"-"`
	// Doubt is why Bark's check (a second model call that reads the full
	// files) didn't keep the finding. Empty if it was kept or not checked.
	Doubt string `json:"-"`
	// Unchecked is why Bark's check didn't check the finding: it gave no
	// verdict on it, or failed. Unlike a doubted one, an unchecked finding
	// isn't set aside: it's posted and counts for fail_on, with a note.
	Unchecked string `json:"-"`
	// RaisedBefore names the point an earlier review of the same pull
	// request raised that this finding repeats, as Bark's check found. Empty
	// if it isn't a repeat.
	RaisedBefore string `json:"-"`
	// RaisedAt is, on a repeat (RaisedBefore set), the severity the
	// earlier review raised that point at; empty if it recorded none.
	RaisedAt Severity `json:"-"`
	// Repeats is, on a repeat (RaisedBefore set), that earlier point.
	Repeats *Finding `json:"-"`
	// Thread is the id of the open thread whose point this finding repeats,
	// when Bark's check named the thread itself.
	Thread string `json:"-"`
	// Replied is true on a finding that repeats a point raised before
	// (RaisedBefore or Escalates set) once Bark said so in a reply on that
	// point's thread: the review doesn't show it again.
	Replied bool `json:"-"`
	// Escalates is, on a finding that repeats a point raised before on the
	// pull request at a higher severity, as Bark's check found, that earlier
	// point. Unlike a repeat, it isn't set aside: the problem is still there
	// and worse than what was posted, so it's posted again, with a note.
	Escalates *Finding `json:"-"`
	// Dismissed is set when someone dismissed a point on the pull request
	// (a 👎 or a "won't fix" reply on Bark's inline comment). On a point
	// raised before, it says how it was dismissed; on a new finding, it
	// names the dismissed point the finding repeats, as Bark's check found.
	// A finding that repeats a dismissed point isn't posted and doesn't
	// count for fail_on.
	Dismissed string `json:"-"`
	// SecretIDs tell the secrets a finding of Bark's own is about from
	// others of their kind, without holding them (see redact.Match.ID).
	// They stay in memory: a short secret could be guessed from its ID.
	SecretIDs []string `json:"-"`
	// Commit is, on a point raised before, the commit its review was
	// posted on, which its line numbers refer to; empty if unknown.
	Commit string `json:"-"`
	// Resolved is set on a point raised before whose inline comment's
	// thread was resolved on the pull request: by someone, or by Bark once
	// its check found the point fixed. It says which.
	Resolved string `json:"-"`
	// Fixed is true on a point raised before whose thread Bark resolved
	// because its check found the point fixed. Unlike a point someone
	// resolved, it no longer counts as raised before: a finding that makes
	// it again is a regression.
	Fixed bool `json:"-"`
}

// maxSentence is the most bytes FirstSentence returns, before the ellipsis.
const maxSentence = 240

// FirstSentence returns the first sentence of s on one line, cut at
// maxSentence bytes (on a rune boundary, with "…" added). It's how a finding
// is summed up where only a line fits: the points raised before that Bark's
// check is shown, and the findings a posted review records.
func FirstSentence(s string) string {
	s = OneLine(s)
	if i := strings.Index(s, ". "); i > 0 {
		s = s[:i+1]
	}
	if len(s) > maxSentence {
		s = strings.ToValidUTF8(s[:maxSentence], "") + "…"
	}
	return s
}

// SetAside reports whether Bark's check set f aside: doubted, or a repeat
// of a point raised or dismissed before.
func (f Finding) SetAside() bool {
	return f.Doubt != "" || f.RaisedBefore != "" || f.Dismissed != ""
}

// Event is one parsed line of output. Exactly one field is set: the
// persona's Intro, a Finding, the persona's Verdict, or Text for output that
// isn't a valid object (shown as is, so a model that ignores the format still
// produces a readable review).
type Event struct {
	Intro   string
	Finding *Finding
	Verdict string
	Text    string
}

// Parser turns streamed chunks into Events. It isn't safe for concurrent use.
type Parser struct {
	partial string
}

// Feed adds a chunk of output and returns the Events for every line it
// completes. An unfinished line is kept until a later chunk or Flush.
func (p *Parser) Feed(chunk string) []Event {
	p.partial += chunk

	var events []Event
	for {
		line, ok := nextLine(&p.partial)
		if !ok {
			return events
		}
		if e, ok := parseLine(line); ok {
			events = append(events, e)
		}
	}
}

// Flush returns the Event for any unfinished last line. Call it once the
// output ends.
func (p *Parser) Flush() []Event {
	line := p.partial
	p.partial = ""
	if e, ok := parseLine(line); ok {
		return []Event{e}
	}
	return nil
}

// Parse parses a complete output.
func Parse(output string) []Event {
	var p Parser
	return append(p.Feed(output), p.Flush()...)
}

// line is the union of the intro, finding and verdict objects.
type line struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Finding
}

// parseLine reports false for lines that carry nothing: blank lines, empty
// intros and verdicts, and the code fences models sometimes wrap JSON Lines
// in.
func parseLine(raw string) (Event, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "```") {
		return Event{}, false
	}

	var l line
	repaired := false
	if !strings.HasPrefix(s, "{") {
		return Event{Text: strings.TrimRight(raw, "\r")}, true
	}

	// Models sometimes close an inline code span or a fence right after the
	// object; backticks there carry nothing. Any other trailing text still
	// fails to parse.
	obj := s
	if t := strings.TrimRight(s, "` \t"); strings.HasSuffix(t, "}") {
		obj = t
	}

	if json.Unmarshal([]byte(obj), &l) != nil {
		// Models often leave code in a string half-escaped; try to fix it
		// before showing the line as text.
		l = line{}
		if json.Unmarshal([]byte(repair(obj)), &l) != nil {
			return Event{Text: strings.TrimRight(raw, "\r")}, true
		}
		repaired = true
	}

	switch l.Type {
	case "intro":
		intro := strings.TrimSpace(l.Text)
		return Event{Intro: intro}, intro != ""
	case "verdict":
		verdict := strings.TrimSpace(l.Text)
		return Event{Verdict: verdict}, verdict != ""
	}

	if l.Title == "" && l.Body == "" {
		return Event{Text: s}, true
	}
	f := normaliseFinding(l.Finding)
	f.Repaired = repaired
	return Event{Finding: &f}, true
}

func normaliseFinding(f Finding) Finding {
	f.Severity = normaliseSeverity(f.Severity)
	f.Title = CleanTitle(f.Title)
	if f.EndLine <= f.Line {
		f.EndLine = 0
	}
	return f
}

// normaliseSeverity lowercases s. A missing severity becomes Medium; any
// other value, even one outside the scale, is kept so it shows in the review.
func normaliseSeverity(s Severity) Severity {
	if v := Severity(strings.ToLower(strings.TrimSpace(string(s)))); v != "" {
		return v
	}
	return Medium
}
