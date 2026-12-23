package check

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prior is what earlier reviews of a pull request raised.
func prior() []findings.Finding {
	return []findings.Finding{
		{File: "a.go", Line: 3, Title: "Nil map write", Body: "m may be nil. It panics."},
		{File: "b.go", Line: 10, EndLine: 12, Title: "Ignored error", Body: "The error is dropped."},
	}
}

func TestPromptListsPointsRaisedBefore(t *testing.T) {
	t.Parallel()

	in := input()
	in.Prior = prior()
	fs := []findings.Finding{{File: "a.go", Line: 4, Severity: findings.High, Title: "t", Body: "b"}}

	got := Prompt(in, fs)

	assert.Contains(t, got, "\n## Raised before on this pull request\n\n"+
		"Earlier reviews of this pull request already reported these points. Line numbers are from earlier commits.\n\n"+
		"1. `a.go:3` Nil map write: m may be nil.\n"+
		"2. `b.go:10-12` Ignored error: The error is dropped.\n"+
		"\n## Findings\n\n")
	assert.NotContains(t, Prompt(input(), fs), "Raised before", "no section without earlier points")
}

// The same point raised in several earlier reviews is listed once, and
// only the most recent points are listed when there are many.
func TestPriorPoints(t *testing.T) {
	t.Parallel()

	dup := []findings.Finding{
		{File: "a.go", Line: 3, Title: "Nil map write"},
		{File: "a.go", Line: 5, Title: "nil map write"},
		{File: "b.go", Line: 3, Title: "Nil map write"},
	}
	got := priorPoints(dup)
	require.Len(t, got, 2)
	assert.Equal(t, 5, got[0].Line, "the most recent copy is kept")
	assert.Equal(t, "b.go", got[1].File)

	var many []findings.Finding
	for i := range maxPriorPoints + 5 {
		many = append(many, findings.Finding{File: "a.go", Line: i + 1, Title: fmt.Sprint("t", i)})
	}
	got = priorPoints(many)
	require.Len(t, got, maxPriorPoints)
	assert.Equal(t, 6, got[0].Line)
}

func TestApplyRaisedBefore(t *testing.T) {
	t.Parallel()

	in := input()
	in.Prior = prior()
	finding := findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Title: "t"}
	point := prior()[0]

	tests := []struct {
		name    string
		finding findings.Finding
		verdict Verdict
		want    Outcome
	}{
		{
			name:    "repeat of a point in the same file",
			finding: finding,
			verdict: Verdict{Verdict: "drop", Reason: "Raised before (1): the same nil map write."},
			want: Outcome{Finding: finding, Reason: "Raised before (1): the same nil map write.",
				RaisedBefore: "Nil map write (`a.go:3`)", Repeats: &point},
		},
		{
			name:    "prefix in another case and spacing",
			finding: finding,
			verdict: Verdict{Verdict: "drop", Reason: "  raised before(1) - same point"},
			want: Outcome{
				Finding:      finding,
				Reason:       "  raised before(1) - same point",
				RaisedBefore: "Nil map write (`a.go:3`)",
				Repeats:      &point,
			},
		},
		{
			name:    "a point in another file isn't the same point",
			finding: finding,
			verdict: Verdict{Verdict: "drop", Reason: "Raised before (2): ignored error."},
			want:    Outcome{Finding: finding, Reason: "Raised before (2): ignored error."},
		},
		{
			name:    "no such point",
			finding: finding,
			verdict: Verdict{Verdict: "drop", Reason: "Raised before (7)."},
			want:    Outcome{Finding: finding, Reason: "Raised before (7)."},
		},
		{
			name:    "a kept finding isn't a repeat",
			finding: finding,
			verdict: Verdict{Verdict: "keep", Evidence: "package a", Reason: "Raised before (1), but still wrong."},
			want:    Outcome{Finding: finding, Kept: true, Reason: "Raised before (1), but still wrong."},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Apply(in, []findings.Finding{tt.finding}, map[int]Verdict{1: tt.verdict})
			assert.Equal(t, []Outcome{tt.want}, got)
		})
	}
}

func TestRunMarksRaisedBefore(t *testing.T) {
	t.Parallel()

	in := input()
	in.Prior = prior()
	events := []findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Title: "Nil map"}},
		{Finding: &findings.Finding{File: "a.go", Line: 3, Severity: findings.Low, Title: "Style"}},
		{Verdict: "Bye."},
	}
	output := `{"id":1,"verdict":"drop","reason":"Raised before (1): same nil map."}` + "\n" +
		`{"id":2,"verdict":"drop","reason":"A preference."}`

	calls := 0
	res, err := Run(context.Background(), fakeLLM{output: output, calls: &calls}, in, events, nil)
	require.NoError(t, err)

	assert.Equal(t, 2, res.Checked)
	assert.Equal(t, 1, res.Doubted)
	assert.Equal(t, 1, res.RaisedBefore)
	point := prior()[0]
	assert.Equal(t, []findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Title: "Nil map",
			RaisedBefore: "Nil map write (`a.go:3`)", Repeats: &point}},
		{Finding: &findings.Finding{File: "a.go", Line: 3, Severity: findings.Low, Title: "Style", Doubt: "A preference."}},
		{Verdict: "Bye."},
	}, res.Events)
}

// Apply reads the reason prefix the system prompt asks for.
func TestSystemAsksForRaisedBeforePrefix(t *testing.T) {
	t.Parallel()

	assert.Contains(t, System(), `starts with "Raised before (N):"`)
	assert.True(t, strings.Contains(System(), "the points earlier reviews of this pull request raised"))
}

// Escalating a repeat needs evidence from the code, so the system prompt
// asks for it on "Raised before" drops too.
func TestSystemAsksForEvidenceOnRaisedBefore(t *testing.T) {
	t.Parallel()

	assert.Contains(t, System(), `Required when you keep a finding or drop one as "Raised before"`)
}

// Question 5 checks the suggestion (which never drops a finding), so
// "Raised before" applies to any finding that passes questions 1 to 4.
func TestSystemRaisedBeforeAfterQuestions1To4(t *testing.T) {
	t.Parallel()

	assert.Contains(t, System(), "passes questions 1 to 4")
}

// A repeat is still in the code: a verdict asking to fix it still holds, so
// it needs no rewrite, and a rewrite lists it as still open, not set aside.
func TestNeedsRevisionWithRaisedBefore(t *testing.T) {
	t.Parallel()

	repeat := findings.Event{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Again", RaisedBefore: "Earlier"}}

	assert.False(t, NeedsRevision([]findings.Event{repeat, {Verdict: "Fix it again."}}, ""))
	assert.True(t, NeedsRevision([]findings.Event{repeat, {Verdict: "Fix it again."}}, findings.High), "a repeat lowered below min_severity is hidden")
	assert.Contains(t, RevisePrompt([]findings.Event{repeat, {Verdict: "v"}}), "## Still open from earlier reviews\n\n- Again (b.go)\n")
}

// A point Bark's check found fixed, and Bark resolved, isn't a point
// raised before: a finding that makes it again is a regression, posted as
// new. A copy of the same point that's still open is listed.
func TestPriorPointsLeaveOutFixed(t *testing.T) {
	t.Parallel()

	got := priorPoints([]findings.Finding{
		{File: "a.go", Line: 3, Title: "Nil map write", Fixed: true, Resolved: "fixed in abc1234"},
		{File: "b.go", Line: 3, Title: "Ignored error", Resolved: "resolved on the pull request"},
	})
	require.Len(t, got, 1)
	assert.Equal(t, "b.go", got[0].File, "a point someone else resolved still counts")

	got = priorPoints([]findings.Finding{
		{File: "a.go", Line: 3, Title: "Nil map write"},
		{File: "a.go", Line: 9, Title: "Nil map write", Fixed: true},
	})
	require.Len(t, got, 1)
	assert.Equal(t, 3, got[0].Line, "the open copy is listed")
}

// A point Bark's check doubted was never posted, so it isn't a point
// raised before: a finding that makes it again is judged afresh and, if
// kept, posted with a thread that can be resolved or dismissed. A copy of
// the same point that was posted is still listed.
func TestPriorPointsLeaveOutDoubted(t *testing.T) {
	t.Parallel()

	got := priorPoints([]findings.Finding{
		{File: "a.go", Line: 3, Title: "Root wildcard", Doubt: findings.DoubtedEarlier},
		{File: "b.go", Line: 3, Title: "Ignored error"},
	})
	require.Len(t, got, 1)
	assert.Equal(t, "b.go", got[0].File)

	got = priorPoints([]findings.Finding{
		{File: "a.go", Line: 3, Title: "Nil map write"},
		{File: "a.go", Line: 9, Title: "Nil map write", Doubt: findings.DoubtedEarlier},
	})
	require.Len(t, got, 1)
	assert.Equal(t, 3, got[0].Line, "the posted copy is listed")

	in := input()
	in.Prior = []findings.Finding{{File: "a.go", Line: 3, Title: "Root wildcard", Body: "b", Doubt: findings.DoubtedEarlier}}
	assert.NotContains(t, Prompt(in, []findings.Finding{{File: "a.go", Line: 4, Severity: findings.High, Title: "t", Body: "b"}}), "Raised before")
}

// A point posted as a low nit that a later review finds at high severity
// is still there, and now worse: the review must post it, not set it aside
// as raised before while the approval counts it at high (N15).
func TestRunRepeatAtHigherSeverityIsPosted(t *testing.T) {
	t.Parallel()

	const prDiff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,4 @@\n package a\n \n+func f(m map[string]int) {\n+\tm[\"x\"] = 1\n"

	// The earlier review posted the point as a low readability nit.
	earlier := prreview.Build([]findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Low, Category: "readability",
			Title: "Comment reads like an instruction", Body: "The comment talks to the reviewer."}},
		{Verdict: "Fine."},
	}, prDiff)

	in := input()
	in.Prior = prreview.Recorded(earlier.Body)
	require.Len(t, in.Prior, 1)
	events := []findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Category: "security",
			Title: "Prompt injection in a comment", Body: "The comment tries to steer the reviewer."}},
		{Verdict: "Fix the injection."},
	}
	output := `{"id":1,"verdict":"drop","severity":"high","evidence":"m[\"x\"] = 1","reason":"Raised before (1): the same comment, at another severity."}`

	calls := 0
	res, err := Run(context.Background(), fakeLLM{output: output, calls: &calls}, in, events, nil)
	require.NoError(t, err)

	later := prreview.Build(res.Events, prDiff)
	blocking := findings.Blocking(res.Events, findings.Medium)

	assert.Equal(t, 1, res.Escalated)
	require.Len(t, blocking, 1, "the approval counts the repeat")
	assert.Equal(t, findings.High, blocking[0].Severity)
	require.Len(t, later.Comments, 1, "what the approval counts at high is posted, not only the earlier low nit")
	assert.Equal(t, "**[HIGH · security] Prompt injection in a comment**\n\n"+
		findings.EscalatedNote+" Comment reads like an instruction (`a.go:4`), raised as low\n\n"+
		"The comment tries to steer the reviewer.", later.Comments[0].Body)

	// The next review finds it again, at high, and names the low point:
	// that point is now high, so it's a plain repeat, not posted again.
	in.Prior = append(prreview.Recorded(earlier.Body), prreview.Recorded(later.Body)...)
	res, err = Run(context.Background(), fakeLLM{output: output, calls: &calls}, in, events, nil)
	require.NoError(t, err)
	assert.Equal(t, 0, res.Escalated)
	assert.Equal(t, 1, res.RaisedBefore)
	assert.Empty(t, prreview.Build(res.Events, prDiff).Comments)
}

func TestApplyRepeatAtAnotherSeverity(t *testing.T) {
	t.Parallel()

	point := findings.Finding{File: "a.go", Line: 3, Severity: findings.Medium, Title: "Nil map write"}
	tests := []struct {
		name      string
		earlier   func(findings.Finding) findings.Finding
		severity  findings.Severity
		escalated bool
		dismissed bool
	}{
		{name: "higher is posted again", severity: findings.High, escalated: true},
		{name: "critical over medium", severity: findings.Critical, escalated: true},
		{name: "the same severity is a repeat", severity: findings.Medium},
		{name: "a lower one is a repeat", severity: findings.Low},
		{name: "an earlier point without a severity is a repeat", severity: findings.Critical,
			earlier: func(p findings.Finding) findings.Finding { p.Severity = ""; return p }},
		{name: "an earlier severity off the scale is a repeat", severity: findings.Critical,
			earlier: func(p findings.Finding) findings.Finding { p.Severity = "urgent"; return p }},
		{name: "a dismissed point stays dismissed", severity: findings.Critical, dismissed: true,
			earlier: func(p findings.Finding) findings.Finding { p.Dismissed = "👎"; return p }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := input()
			p := point
			if tt.earlier != nil {
				p = tt.earlier(p)
			}
			in.Prior = []findings.Finding{p}
			f := findings.Finding{File: "a.go", Line: 4, Severity: tt.severity, Title: "Map may be nil"}
			drop := map[int]Verdict{
				1: {
					Verdict:  "drop",
					Severity: string(tt.severity),
					Evidence: `m["x"] = 1`,
					Reason:   "Raised before (1): the same nil map write.",
				},
			}

			got := Apply(in, []findings.Finding{f}, drop)[0]

			switch {
			case tt.escalated:
				want := f
				want.Escalates = &p
				assert.Equal(t, Outcome{Finding: want, Kept: true, Reason: drop[1].Reason}, got)
			case tt.dismissed:
				assert.False(t, got.Kept)
				assert.NotEmpty(t, got.Dismissed)
			default:
				assert.False(t, got.Kept)
				assert.Equal(t, "Nil map write (`a.go:3`)", got.RaisedBefore)
			}
		})
	}
}

// A point raised again at a higher severity takes it, so the next repeat
// at that severity isn't posted again; only a raise, never a cut.
func TestPriorPointsTakeRaisedSeverity(t *testing.T) {
	t.Parallel()

	prior := []findings.Finding{
		{File: "a.go", Line: 3, Severity: findings.Low, Title: "Nil map write"},
		{File: "b.go", Line: 3, Severity: findings.Low, Title: "Nil map write"},
		{File: "c.go", Line: 3, Severity: findings.Low, Title: "Ignored error"},
		{File: "d.go", Line: 3, Severity: findings.Low, Title: "Leaky handle"},
		{
			File:      "a.go",
			Line:      4,
			Severity:  findings.High,
			Title:     "Map may be nil",
			Escalates: &findings.Finding{File: "a.go", Title: "nil map write"},
		},
		{
			File:      "a.go",
			Line:      4,
			Severity:  findings.Medium,
			Title:     "Map is nil",
			Escalates: &findings.Finding{File: "a.go", Title: "Nil map write"},
		},
		{
			File:      "a.go",
			Line:      9,
			Severity:  findings.Medium,
			Title:     "Other",
			Escalates: &findings.Finding{File: "b.go", Title: "Nil map write"},
		},
		{
			File:      "c.go",
			Line:      4,
			Severity:  "urgent",
			Title:     "Dropped error",
			Escalates: &findings.Finding{File: "c.go", Title: "Ignored error"},
		},
		{
			File:      "d.go",
			Line:      4,
			Severity:  "urgent",
			Title:     "Leaky handle",
			Escalates: &findings.Finding{File: "d.go", Title: "Leaky handle"},
		},
	}

	got := priorPoints(prior)

	require.Len(t, got, 7)
	assert.Equal(t, findings.High, got[0].Severity, "raised to the highest severity it was raised at, never lowered")
	assert.Equal(t, findings.Low, got[1].Severity, "the same title in another file isn't raised")
	assert.Equal(t, findings.Low, got[2].Severity, "an escalation recorded with an off-scale severity is ignored")
	assert.True(t, findings.High.Raises(got[2].Severity), "a later repeat at high can still escalate")
	assert.Equal(t, "d.go", got[3].File)
	assert.Equal(t, findings.Low, got[3].Severity, "a same-title off-scale escalation doesn't shadow the earlier point")
	assert.True(t, findings.High.Raises(got[3].Severity), "a later repeat at high can still escalate")
}

// Escalation of a "Raised before" drop must use the check's own severity,
// verify evidence from the code, and strip a broken suggestion just like
// any kept finding. Without a higher severity from the check and valid
// evidence, it stays dropped as a repeat and doesn't fail fail_on above
// what was raised before.
func TestApplyEscalationJudgesSeverityEvidenceAndSuggestion(t *testing.T) {
	t.Parallel()

	earlier := findings.Finding{
		File:     "a.go",
		Line:     3,
		Severity: findings.Low,
		Title:    "Error ignored",
	}
	baseFinding := findings.Finding{
		File:       "a.go",
		Line:       4,
		Severity:   findings.High,
		Title:      "Error ignored",
		Original:   `m["x"] = 1`,
		Suggestion: "bad()",
	}

	tests := []struct {
		name           string
		reviewSeverity findings.Severity
		verdict        Verdict
		wantKept       bool
		wantSeverity   findings.Severity
		wantSuggestion string
		wantOriginal   string
	}{
		{
			name:           "escalates on check severity with evidence and ok suggestion",
			reviewSeverity: findings.Critical,
			verdict: Verdict{
				Verdict:    "drop",
				Severity:   "high",
				Suggestion: "ok",
				Evidence:   `m["x"] = 1`,
				Reason:     "Raised before (1): same error ignored.",
			},
			wantKept:       true,
			wantSeverity:   findings.High,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
		{
			name:           "escalates and strips broken suggestion",
			reviewSeverity: findings.High,
			verdict: Verdict{
				Verdict:    "drop",
				Severity:   "high",
				Suggestion: "broken",
				Evidence:   `m["x"] = 1`,
				Reason:     "Raised before (1): same error ignored.",
			},
			wantKept:     true,
			wantSeverity: findings.High,
		},
		{
			name:           "escalates when check raises above earlier even if review didn't",
			reviewSeverity: findings.Low,
			verdict: Verdict{
				Verdict:    "drop",
				Severity:   "high",
				Suggestion: "ok",
				Evidence:   `m["x"] = 1`,
				Reason:     "Raised before (1): same error ignored.",
			},
			wantKept:       true,
			wantSeverity:   findings.High,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
		{
			name:           "stays dropped when check gives no severity",
			reviewSeverity: findings.High,
			verdict: Verdict{
				Verdict:  "drop",
				Evidence: `m["x"] = 1`,
				Reason:   "Raised before (1): same error ignored.",
			},
			wantKept:       false,
			wantSeverity:   findings.Low,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
		{
			name:           "stays dropped when check gives off-scale severity",
			reviewSeverity: findings.High,
			verdict: Verdict{
				Verdict:  "drop",
				Severity: "urgent",
				Evidence: `m["x"] = 1`,
				Reason:   "Raised before (1): same error ignored.",
			},
			wantKept:       false,
			wantSeverity:   findings.Low,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
		{
			name:           "stays dropped when check rates at or below earlier severity",
			reviewSeverity: findings.High,
			verdict: Verdict{
				Verdict:  "drop",
				Severity: "low",
				Evidence: `m["x"] = 1`,
				Reason:   "Raised before (1): same error ignored.",
			},
			wantKept:       false,
			wantSeverity:   findings.Low,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
		{
			name:           "stays dropped without valid evidence from the code",
			reviewSeverity: findings.High,
			verdict: Verdict{
				Verdict:    "drop",
				Severity:   "high",
				Suggestion: "ok",
				Evidence:   "not in the file",
				Reason:     "Raised before (1): same error ignored.",
			},
			wantKept:       false,
			wantSeverity:   findings.Low,
			wantSuggestion: "bad()",
			wantOriginal:   `m["x"] = 1`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			in := input()
			in.Prior = []findings.Finding{earlier}
			f := baseFinding
			f.Severity = tt.reviewSeverity

			got := Apply(in, []findings.Finding{f}, map[int]Verdict{1: tt.verdict})[0]

			assert.Equal(t, tt.wantKept, got.Kept)
			assert.Equal(t, tt.wantSeverity, got.Finding.Severity)
			assert.Equal(t, tt.wantSuggestion, got.Finding.Suggestion)
			assert.Equal(t, tt.wantOriginal, got.Finding.Original)

			if tt.wantKept {
				assert.Equal(t, &earlier, got.Finding.Escalates)
				assert.Empty(t, got.RaisedBefore)
			} else {
				assert.Nil(t, got.Finding.Escalates)
				assert.Equal(t, "Error ignored (`a.go:3`)", got.RaisedBefore)
				assert.Equal(t, findings.Low, got.RaisedAt)
				assert.Empty(t, findings.Blocking([]findings.Event{{Finding: &got.Finding}}, findings.High))
			}
		})
	}
}

// When the earlier point has no known severity, escalation is refused so
// nothing new is posted; the check's severity may only lower the finding's,
// never raise it into blocking fail_on.
func TestApplyRepeatWithUnknownEarlierSeverity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		earlierSeverity findings.Severity
		reviewSeverity  findings.Severity
		checkSeverity   string
		wantSeverity    findings.Severity
	}{
		{
			name:            "check high with evidence on low finding stays low",
			earlierSeverity: "",
			reviewSeverity:  findings.Low,
			checkSeverity:   "high",
			wantSeverity:    findings.Low,
		},
		{
			name:            "check low on high finding lowers it to low",
			earlierSeverity: "",
			reviewSeverity:  findings.High,
			checkSeverity:   "low",
			wantSeverity:    findings.Low,
		},
		{
			name:            "off-scale earlier severity is also not raised by check",
			earlierSeverity: "urgent",
			reviewSeverity:  findings.Low,
			checkSeverity:   "high",
			wantSeverity:    findings.Low,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			in := input()
			in.Prior = []findings.Finding{
				{
					File:     "a.go",
					Line:     3,
					Severity: tt.earlierSeverity,
					Title:    "Error ignored",
				},
			}
			f := findings.Finding{
				File:     "a.go",
				Line:     4,
				Severity: tt.reviewSeverity,
				Title:    "Error ignored",
			}
			verdict := Verdict{
				Verdict:  "drop",
				Severity: tt.checkSeverity,
				Evidence: `m["x"] = 1`,
				Reason:   "Raised before (1): same error ignored.",
			}

			got := Apply(in, []findings.Finding{f}, map[int]Verdict{1: verdict})[0]

			assert.False(t, got.Kept)
			assert.Nil(t, got.Finding.Escalates)
			assert.Equal(t, "Error ignored (`a.go:3`)", got.RaisedBefore)
			assert.Equal(t, tt.wantSeverity, got.Finding.Severity)
			assert.Empty(t, findings.Blocking([]findings.Event{{Finding: &got.Finding}}, findings.High))
		})
	}
}
