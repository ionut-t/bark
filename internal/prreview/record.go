package prreview

import (
	"encoding/json"
	"regexp"
	"strings"

	"github.com/ionut-t/bark/v2/internal/findings"
)

// recordStart opens the hidden block at the end of a posted review that
// lists its findings, so a later review of the same pull request knows what
// was raised (see Recorded). The block is an HTML comment, which GitHub
// doesn't show.
const recordStart = "<!-- bark-findings v1"

// recorded is one finding as kept in a review's hidden block: enough to
// tell whether a later finding makes the same point.
type recorded struct {
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	EndLine int    `json:"end_line,omitempty"`
	Title   string `json:"title"`
	Body    string `json:"body,omitempty"`
	// Severity is the finding's severity, so a later finding that repeats
	// it at a higher one is posted again (see check.Apply). Reviews posted
	// before Bark recorded it have none.
	Severity string `json:"severity,omitempty"`
	// Raises is the title of the point raised before, in the same file,
	// that this finding repeated at a higher severity: that point is now
	// as severe as this one.
	Raises string `json:"raises,omitempty"`
	// Dismissed was set on a finding set aside as a repeat of a point
	// dismissed on the pull request. Bark no longer records repeats (see
	// record), but still reads it from reviews that did.
	Dismissed string `json:"dismissed,omitempty"`
	// Doubted is true when Bark's check doubted the finding, so it wasn't
	// posted as a point to fix.
	Doubted bool `json:"doubted,omitempty"`
}

// reviewedCommits is the line of the hidden block that names the commit
// the next review can start from and the pull request's merge base then.
// Bark versions that don't know it skip it, as it has no file or title.
type reviewedCommits struct {
	Head string `json:"head"`
	Base string `json:"base,omitempty"`
	// StartOver is Scope.StartOver.
	StartOver bool `json:"start_over,omitempty"`
}

// record renders the hidden block for every finding in events, posted or
// doubted, one JSON object per line, and the commits of scope the next
// review can start from, if any. Without either the block is still written,
// empty: recordBlock reads the last one in the body, which would otherwise
// be one the review's text quotes from the change.
//
// Findings set aside as repeats of a point raised before, or of a
// dismissed one, are left out: that point is already recorded (and its
// dismissal is read again from the pull request), while the model gives
// a repeat a new title on every re-run, so recording it would add a point
// each time and make the repeat harder for the check to match. So are
// findings Bark replied about on the earlier point's thread: the reply
// records what's new (see said).
func record(events []findings.Event, scope Scope) string {
	var b strings.Builder
	b.WriteString(recordStart + "\n")

	if head := scope.recordedHead(); head != "" {
		line, _ := json.Marshal(reviewedCommits{Head: head, Base: scope.Base, StartOver: scope.StartOver})
		b.Write(line)
		b.WriteByte('\n')
	}

	for _, e := range events {
		f := e.Finding
		if f == nil || f.RaisedBefore != "" || f.Dismissed != "" || f.Replied {
			continue
		}

		// json.Marshal escapes < and >, so no title or body can end the
		// comment early.
		r := recorded{
			File: f.File, Line: f.Line, EndLine: f.EndLine, Title: f.Title,
			Body: findings.FirstSentence(f.Body), Severity: string(f.Severity), Doubted: f.Doubt != "",
		}
		if f.Escalates != nil {
			r.Raises = f.Escalates.Title
		}
		line, err := json.Marshal(r)
		if err != nil {
			continue
		}
		b.Write(line)
		b.WriteByte('\n')
	}

	b.WriteString("-->\n")
	return b.String()
}

// recordBlock returns the hidden block of a review body Bark posted, or ""
// if it has none.
func recordBlock(body string) string {
	// The block is the last thing in the body; the text above it could
	// quote recordStart. Reviews posted before record always wrote the block
	// may lack it, so for those a quoted one is still read.
	_, after, ok := strings.CutLast(body, recordStart)
	if !ok {
		return ""
	}

	block, _, _ := strings.Cut(after, "-->")
	return block
}

var commitHash = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// RecordedScope returns the commits the hidden block of the review with
// body records: the one the next review can start from (Head) and the pull
// request's merge base then (Base, if known), with StartOver. It's zero if
// the block records none, as in reviews posted before Bark recorded them.
func RecordedScope(body string) Scope {
	for line := range strings.SplitSeq(recordBlock(body), "\n") {
		var c reviewedCommits
		// They're read back into git commands: take only hashes.
		if json.Unmarshal([]byte(strings.TrimSpace(line)), &c) == nil && commitHash.MatchString(c.Head) {
			s := Scope{Head: c.Head, StartOver: c.StartOver}
			if commitHash.MatchString(c.Base) {
				s.Base = c.Base
			}
			return s
		}
	}
	return Scope{}
}

// Recorded returns the findings listed in the hidden block of a review
// body Bark posted. Reviews posted before Bark recorded findings have none.
func Recorded(body string) []findings.Finding {
	var out []findings.Finding
	for line := range strings.SplitSeq(recordBlock(body), "\n") {
		line = strings.TrimSpace(line)
		var r recorded
		if line == "" || json.Unmarshal([]byte(line), &r) != nil || r.File == "" || r.Title == "" {
			continue
		}
		f := findings.Finding{
			File: r.File, Line: r.Line, EndLine: r.EndLine, Title: findings.CleanTitle(r.Title), Body: r.Body,
			Severity: findings.Severity(strings.ToLower(strings.TrimSpace(r.Severity))), Dismissed: r.Dismissed,
		}
		if r.Raises != "" {
			f.Escalates = &findings.Finding{File: r.File, Title: findings.CleanTitle(r.Raises)}
		}
		if r.Doubted {
			f.Doubt = findings.DoubtedEarlier
		}
		out = append(out, f)
	}
	return out
}
