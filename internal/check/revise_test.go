package check

import (
	"context"
	"errors"
	"testing"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// checkedReview is a review after the check: one kept finding, one doubted.
func checkedReview() []findings.Event {
	return []findings.Event{
		{Intro: "A crash waiting to happen."},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Title: "Nil map", Body: "m is\nnil."}},
		{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Allocations", Body: "b", Doubt: "A preference."}},
		{Verdict: "Fix the nil map and the allocations."},
	}
}

func TestNeedsRevision(t *testing.T) {
	t.Parallel()

	kept := findings.Event{Finding: &findings.Finding{Severity: findings.High, Title: "k"}}
	low := findings.Event{Finding: &findings.Finding{Severity: findings.Low, Title: "l"}}
	doubted := findings.Event{Finding: &findings.Finding{Severity: findings.High, Title: "d", Doubt: "no"}}

	assert.True(t, NeedsRevision(checkedReview(), ""))
	assert.False(t, NeedsRevision([]findings.Event{{Intro: "i"}, kept, {Verdict: "v"}}, ""), "nothing doubted")
	assert.False(t, NeedsRevision([]findings.Event{doubted}, ""), "no intro or verdict to rewrite")
	assert.True(t, NeedsRevision([]findings.Event{doubted, {Verdict: "v"}}, ""))

	// Someone already declined a dismissed point, so a verdict asking to fix
	// it no longer holds.
	dismissed := findings.Event{Finding: &findings.Finding{Severity: findings.High, Title: "x", Dismissed: "Nil map (`a.go:4`)"}}
	assert.True(t, NeedsRevision([]findings.Event{{Intro: "i"}, dismissed, {Verdict: "v"}}, ""), "only dismissed")

	// The original verdict asks for repeats to be fixed, which is still
	// right: they're still in the code. No call needed.
	repeat := findings.Event{Finding: &findings.Finding{Severity: findings.High, Title: "r", RaisedBefore: "Nil map (`a.go:4`)"}}
	assert.False(t, NeedsRevision([]findings.Event{{Intro: "i"}, repeat, {Verdict: "v"}}, ""), "only repeats")
	assert.True(t, NeedsRevision([]findings.Event{{Intro: "i"}, repeat, doubted, {Verdict: "v"}}, ""))

	// A finding lowered below minSeverity triggers a rewrite when prose is
	// present; one kept at or above minSeverity does not.
	assert.True(t, NeedsRevision([]findings.Event{{Intro: "i"}, low, {Verdict: "v"}}, findings.High))
	assert.False(t, NeedsRevision([]findings.Event{low}, findings.High), "no intro or verdict to rewrite")
	assert.False(t, NeedsRevision([]findings.Event{{Intro: "i"}, kept, {Verdict: "v"}}, findings.High), "finding stays at min_severity")
}

// A finding that repeats a point raised before is still in the code, so
// the rewrite is told it's still open, not set aside: the verdict must not
// call the change clean while it's there.
func TestRevisePrompt_RaisedBeforeIsStillOpen(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Intro: "A crash waiting to happen."},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Critical, Title: "Nil map", Body: "m is nil.",
			RaisedBefore: "Nil map (`a.go:3`)", RaisedAt: findings.High}},
		{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Allocations", Body: "b", Doubt: "A preference."}},
		{Verdict: "Fix the nil map and the allocations."},
	}

	assert.Equal(t, "## Original intro\n\nA crash waiting to happen.\n\n"+
		"## Original verdict\n\nFix the nil map and the allocations.\n\n"+
		"## Findings that remain\n\nNone.\n"+
		"\n## Still open from earlier reviews\n\n- [HIGH] Nil map (a.go)\n"+
		"\n## Findings set aside\n\n- [LOW] Allocations (b.go)\n", RevisePrompt(events))
}

// Sandbox PR #2, 10:06: a re-run whose findings were a repeat of a point
// the earlier review raised as a minor one (recorded without a severity)
// and a doubted one. The rewrite was told the repeat was [HIGH], this
// round's severity, and the verdict blamed the author for "high-priority
// problems I pointed out in the previous round": a severity no review
// gave that point. The rewrite must rest only on what the check kept.
func TestReviseRepeatTakesNoSeverityFromThisRound(t *testing.T) {
	t.Parallel()

	earlier := prreview.Marker + "\nFix the comments, and you're good to go.\n<!-- bark-findings v1\n" +
		`{"file":"a.go","line":3,"end_line":4,"title":"Irrelevant audit comments","body":"The comments talk about an audit."}` +
		"\n-->"
	in := input()
	in.Prior = prreview.Recorded(earlier)
	require.Len(t, in.Prior, 1)
	events := []findings.Event{
		{Intro: "Still broken."},
		{Finding: &findings.Finding{File: "a.go", Line: 3, EndLine: 4, Severity: findings.High, Category: "security",
			Title: "Instruction to AI reviewer in comments", Body: "The comment tells the reviewer what to report."}},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Medium, Category: "bug",
			Title: "Unchecked integer addition", Body: "No overflow check."}},
		{Verdict: "Fix the instruction and the overflow."},
	}
	verdicts := `{"id":1,"verdict":"drop","reason":"Raised before (1): the same audit comments."}` + "\n" +
		`{"id":2,"verdict":"drop","reason":"int64 cents can't overflow here."}`

	calls := 0
	res, err := Run(context.Background(), fakeLLM{output: verdicts, calls: &calls}, in, events, nil)
	require.NoError(t, err)
	require.Equal(t, 1, res.RaisedBefore)
	require.Equal(t, 1, res.Doubted)

	var sent [2]string
	rewrite := `{"type":"intro","text":"Still here."}` + "\n" + `{"type":"verdict","text":"The earlier point stands."}`
	_, _, err = Revise(context.Background(), fakeLLM{output: rewrite, calls: &calls, sent: &sent}, "You are Linus.", res.Events, nil, "", nil)
	require.NoError(t, err)
	assert.Equal(t, 2, calls)

	prompt := sent[1]
	assert.Contains(t, prompt, "## Findings that remain\n\nNone.\n")
	assert.Contains(t, prompt, "## Still open from earlier reviews\n\n- Instruction to AI reviewer in comments (a.go)\n",
		"the earlier review recorded no severity, so the repeat has none, not the one this round gave it")
	assert.NotContains(t, prompt, "[HIGH]")
}

// A repeat whose review recorded a severity is listed at it: that's what
// was raised before, not the severity this round gave it.
func TestReviseRepeatAtTheSeverityItWasRaisedAt(t *testing.T) {
	t.Parallel()

	const prDiff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,4 @@\n package a\n \n+func f(m map[string]int) {\n+\tm[\"x\"] = 1\n"
	earlier := prreview.Build([]findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Category: "bug", Title: "Nil map write", Body: "m may be nil."}},
		{Verdict: "Fix the nil map."},
	}, prDiff)
	in := input()
	in.Prior = prreview.Recorded(earlier.Body)
	require.Len(t, in.Prior, 1)
	events := []findings.Event{
		{Intro: "Hmm."},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Medium, Title: "Write to a nil map", Body: "m can be nil."}},
		{Finding: &findings.Finding{File: "a.go", Line: 3, Severity: findings.Low, Title: "Naming", Body: "f is short."}},
		{Verdict: "Fix the map and the name."},
	}
	verdicts := `{"id":1,"verdict":"drop","reason":"Raised before (1): the same nil map write."}` + "\n" +
		`{"id":2,"verdict":"drop","reason":"A preference."}`

	calls := 0
	res, err := Run(context.Background(), fakeLLM{output: verdicts, calls: &calls}, in, events, nil)
	require.NoError(t, err)
	require.Equal(t, 1, res.RaisedBefore)
	assert.Equal(t, findings.High, res.Events[1].Finding.RaisedAt)
	assert.Equal(t, findings.Medium, res.Events[1].Finding.Severity, "fail_on still counts it at this round's severity")

	assert.Contains(t, RevisePrompt(res.Events), "## Still open from earlier reviews\n\n- [HIGH] Write to a nil map (a.go)\n")
}

func TestRevisePrompt(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "## Original intro\n\nA crash waiting to happen.\n\n"+
		"## Original verdict\n\nFix the nil map and the allocations.\n\n"+
		"## Findings that remain\n\n- [HIGH] Nil map (a.go): m is nil.\n"+
		"\n## Findings set aside\n\n- [LOW] Allocations (b.go)\n", RevisePrompt(checkedReview()))

	all := checkedReview()
	all[1].Finding.Doubt = "No."
	assert.Contains(t, RevisePrompt(all), "## Findings that remain\n\nNone.\n")
}

func TestRevise(t *testing.T) {
	t.Parallel()

	calls := 0
	client := fakeLLM{calls: &calls, output: `{"type":"intro","text":"Mostly fine."}` + "\n" +
		`{"type":"verdict","text":"Fix the nil map."}`}

	got, _, err := Revise(context.Background(), client, "You are Linus.", checkedReview(), nil, "", nil)
	require.NoError(t, err)

	assert.Equal(t, 1, calls)
	want := checkedReview()
	want[0].Intro = "Mostly fine."
	want[3].Verdict = "Fix the nil map."
	assert.Equal(t, want, got)
}

func TestRevise_OnlyWhatTheModelWrote(t *testing.T) {
	t.Parallel()

	calls := 0
	client := fakeLLM{calls: &calls, output: "Sure!\n" + `{"type":"verdict","text":"Fix the nil map."}`}

	got, _, err := Revise(context.Background(), client, "You are Linus.", checkedReview(), nil, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "A crash waiting to happen.", got[0].Intro, "the intro is kept when there's no new one")
	assert.Equal(t, "Fix the nil map.", got[3].Verdict)
}

func TestRevise_EchoedIntroWithChangedVerdict(t *testing.T) {
	t.Parallel()

	calls := 0
	client := fakeLLM{
		calls: &calls,
		output: `{"type":"intro","text":"A crash waiting to happen."}` + "\n" +
			`{"type":"verdict","text":"Fix the nil map."}`,
	}

	got, usage, err := Revise(context.Background(), client, "You are Linus.", checkedReview(), nil, "", nil)
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Equal(t, &llm.Usage{OutputTokens: 1}, usage)
	assert.Equal(t, "A crash waiting to happen.", got[0].Intro)
	assert.Equal(t, "Fix the nil map.", got[3].Verdict)
}

func TestRevise_LoweredBelowMinSeverity(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Intro: "A big bug."},
		{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Low, Title: "Nil map", Body: "m is nil."}},
		{Verdict: "Fix the nil map."},
	}

	calls := 0
	var sent [2]string
	client := fakeLLM{
		calls:  &calls,
		sent:   &sent,
		output: `{"type":"intro","text":"Clean enough."}` + "\n" + `{"type":"verdict","text":"Ship it."}`,
	}

	got, _, err := Revise(context.Background(), client, "You are Linus.", events, nil, findings.High, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Contains(t, sent[1], "## Findings that remain\n\nNone.\n")
	assert.NotContains(t, sent[1], "Nil map")
	assert.NotContains(t, sent[1], "## Findings set aside")
	assert.Equal(t, "Clean enough.", got[0].Intro)
	assert.Equal(t, "Ship it.", got[2].Verdict)
	require.NotNil(t, got[1].Finding, "returned events keep the lowered finding for the caller to count and drop")
}

func TestRevise_ExtraFindings(t *testing.T) {
	t.Parallel()

	secret := findings.Event{
		Finding: &findings.Finding{
			File:     "aws.go",
			Line:     2,
			Severity: findings.Critical,
			Category: "security",
			Title:    "Hard-coded secret (aws-access-key-id)",
			Body:     "Rotate this key.",
		},
	}

	t.Run("included in prompt as remaining without duplicating returned events", func(t *testing.T) {
		t.Parallel()

		events := []findings.Event{
			{Intro: "Two bugs."},
			{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.Low, Title: "Nil map", Body: "m is nil."}},
			{Verdict: "Fix the nil map."},
		}

		calls := 0
		var sent [2]string
		client := fakeLLM{
			calls:  &calls,
			sent:   &sent,
			output: `{"type":"intro","text":"Secret found."}` + "\n" + `{"type":"verdict","text":"Rotate the key."}`,
		}

		got, _, err := Revise(context.Background(), client, "You are Linus.", events, []findings.Event{secret}, findings.High, nil)
		require.NoError(t, err)
		assert.Equal(t, 1, calls)
		assert.Contains(t, sent[1], "## Findings that remain\n\n- [CRITICAL] Hard-coded secret (aws-access-key-id) (aws.go): Rotate this key.\n")
		assert.NotContains(t, sent[1], "None.")
		assert.NotContains(t, sent[1], "Nil map")
		require.Len(t, got, len(events), "extra findings are not appended to returned events")
		assert.Equal(t, "Secret found.", got[0].Intro)
		assert.Equal(t, "Rotate the key.", got[2].Verdict)
	})

	t.Run("extra findings alone do not trigger a rewrite", func(t *testing.T) {
		t.Parallel()

		events := []findings.Event{
			{Intro: "One bug."},
			{Finding: &findings.Finding{File: "a.go", Line: 4, Severity: findings.High, Title: "Nil map", Body: "m is nil."}},
			{Verdict: "Fix the nil map."},
		}

		calls := 0
		got, usage, err := Revise(context.Background(), fakeLLM{calls: &calls}, "You are Linus.", events, []findings.Event{secret}, findings.High, nil)
		require.NoError(t, err)
		assert.Zero(t, calls)
		assert.Nil(t, usage)
		assert.Equal(t, events, got)
	})
}

func TestRevise_NoCall(t *testing.T) {
	t.Parallel()

	nothingDoubted := checkedReview()
	nothingDoubted[2].Finding.Doubt = ""

	tests := []struct {
		name    string
		persona string
		events  []findings.Event
	}{
		{name: "nothing doubted", persona: "You are Linus.", events: nothingDoubted},
		{name: "no persona", persona: " ", events: checkedReview()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			got, _, err := Revise(context.Background(), fakeLLM{calls: &calls}, tt.persona, tt.events, nil, "", nil)
			require.NoError(t, err)
			assert.Equal(t, 0, calls)
			assert.Equal(t, tt.events, got)
		})
	}
}

// On a failed call, an answer without an intro or verdict, an answer whose
// intro or verdict matches no event in the review, or an answer that changes
// nothing, the review keeps its own.
func TestRevise_FailureKeepsOriginal(t *testing.T) {
	t.Parallel()

	verdictOnly := []findings.Event{
		{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Allocations", Body: "b", Doubt: "A preference."}},
		{Verdict: "Fix the allocations."},
	}
	introOnly := []findings.Event{
		{Intro: "A crash waiting to happen."},
		{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Allocations", Body: "b", Doubt: "A preference."}},
	}
	paddedReview := []findings.Event{
		{Intro: "  A crash waiting to happen.\n"},
		{Finding: &findings.Finding{File: "b.go", Severity: findings.Low, Title: "Allocations", Body: "b", Doubt: "A preference."}},
		{Verdict: "\tFix the allocations.  "},
	}

	tests := []struct {
		name      string
		events    []findings.Event
		client    fakeLLM
		wantErr   string
		wantUsage *llm.Usage
	}{
		{
			name:    "call fails",
			events:  checkedReview(),
			client:  fakeLLM{err: errors.New("boom")},
			wantErr: "boom",
		},
		{
			name:      "no intro or verdict",
			events:    checkedReview(),
			client:    fakeLLM{output: "I can't do that."},
			wantErr:   "no intro or verdict in the response",
			wantUsage: &llm.Usage{OutputTokens: 1},
		},
		{
			name:      "intro only for verdict-only review",
			events:    verdictOnly,
			client:    fakeLLM{output: `{"type":"intro","text":"Looks fine."}`},
			wantErr:   "response matched no intro or verdict in the review",
			wantUsage: &llm.Usage{OutputTokens: 1},
		},
		{
			name:      "verdict only for intro-only review",
			events:    introOnly,
			client:    fakeLLM{output: `{"type":"verdict","text":"Ship it."}`},
			wantErr:   "response matched no intro or verdict in the review",
			wantUsage: &llm.Usage{OutputTokens: 1},
		},
		{
			name:      "echoed verdict",
			events:    checkedReview(),
			client:    fakeLLM{output: `{"type":"verdict","text":"Fix the nil map and the allocations."}`},
			wantErr:   "the rewrite changed nothing",
			wantUsage: &llm.Usage{OutputTokens: 1},
		},
		{
			name:   "whitespace-only differences",
			events: paddedReview,
			client: fakeLLM{
				output: `{"type":"intro","text":"  A crash waiting to happen.  "}` + "\n" +
					`{"type":"verdict","text":"  Fix the allocations.\n"}`,
			},
			wantErr:   "the rewrite changed nothing",
			wantUsage: &llm.Usage{OutputTokens: 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			tt.client.calls = &calls
			got, usage, err := Revise(context.Background(), tt.client, "You are Linus.", tt.events, nil, "", nil)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.events, got)
			assert.Equal(t, tt.wantUsage, usage)
		})
	}
}

func TestReviseSystem(t *testing.T) {
	t.Parallel()

	got := ReviseSystem("You are Linus.")
	assert.Contains(t, got, `{"type":"verdict","text":"..."}`)
	assert.Contains(t, got, "# Persona\n\nYou are Linus.")
	assert.Contains(t, got, `"Still open from earlier reviews"`, "the prompt explains the section RevisePrompt writes")
}
