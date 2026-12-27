package plain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/houserules"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/ionut-t/bark/v2/internal/redact"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/internal/tokens"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeLLM returns output whole from Generate, and from Stream in chunks of
// chunkSize bytes, so lines are split across chunks.
// reasoning, if set, comes first, when the call asks for it.
type fakeLLM struct {
	output    string
	chunkSize int
	truncated bool
	reasoning string
}

func (f fakeLLM) Stream(ctx context.Context, _, _ string) (<-chan llm.Response, <-chan error) {
	out := make(chan llm.Response)
	errc := make(chan error, 1)
	go func() {
		defer close(out)
		defer close(errc)
		if f.reasoning != "" && llm.WantsReasoning(ctx) {
			out <- llm.Response{Reasoning: f.reasoning}
		}
		for i := 0; i < len(f.output); i += f.chunkSize {
			out <- llm.Response{Content: f.output[i:min(i+f.chunkSize, len(f.output))]}
		}
		if f.truncated {
			out <- llm.Response{Truncated: true}
		}
	}()
	return out, errc
}

func (f fakeLLM) Generate(ctx context.Context, _, _ string) (llm.Response, error) {
	resp := llm.Response{Content: f.output, Truncated: f.truncated}
	if llm.WantsReasoning(ctx) {
		resp.Reasoning = f.reasoning
	}
	return resp, nil
}

const structuredOutput = `{"file":"a.go","line":2,"severity":"high","category":"bug","title":"Nil map","body":"m is nil.","remark":"Illogical."}` + "\n" +
	`{"type":"verdict","text":"Fix the map."}`

const renderedReview = "### [HIGH · bug] Nil map\n\n`a.go:2`\n\nm is nil.\n\n> _Illogical._\n\n" +
	"## Verdict\n\nFix the map.\n\n\n"

func TestReviewOutput(t *testing.T) {
	t.Parallel()

	client := fakeLLM{output: structuredOutput, chunkSize: 7}

	tests := []struct {
		name       string
		stream     bool
		structured bool
		want       string
	}{
		{name: "structured, streamed", stream: true, structured: true, want: renderedReview},
		{name: "structured, whole", stream: false, structured: true, want: renderedReview},
		{name: "free text, streamed", stream: true, structured: false, want: structuredOutput + "\n"},
		{name: "free text, whole", stream: false, structured: false, want: structuredOutput + "\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			var raw string
			var err error
			if tt.stream {
				raw, _, err = streamResponse(context.Background(), client, "", "", &out, tt.structured, "", nil)
			} else {
				raw, _, err = fullResponse(context.Background(), client, "", "", nil)
			}
			require.NoError(t, err)
			finishReview(&out, raw, false, tt.stream, tt.structured, "", nil, nil)
			assert.Equal(t, tt.want, out.String())
			assert.Equal(t, structuredOutput, raw)
		})
	}
}

// A review the model cut off at its output limit says so at the end, and a
// structured one carries the note as its last event, for the posted review.
func TestReviewOutputTruncated(t *testing.T) {
	t.Parallel()

	client := fakeLLM{output: structuredOutput, chunkSize: 7, truncated: true}

	tests := []struct {
		name       string
		stream     bool
		structured bool
		want       string
	}{
		{name: "structured, streamed", stream: true, structured: true, want: renderedReview + findings.TruncatedNote},
		{name: "structured, whole", stream: false, structured: true, want: strings.TrimSuffix(renderedReview, "\n") + findings.TruncatedNote + "\n\n"},
		{name: "free text, streamed", stream: true, structured: false, want: structuredOutput + "\n\n" + findings.TruncatedNote},
		{name: "free text, whole", stream: false, structured: false, want: structuredOutput + "\n\n" + findings.TruncatedNote},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			var raw string
			var truncated bool
			var err error
			if tt.stream {
				raw, truncated, err = streamResponse(context.Background(), client, "", "", &out, tt.structured, "", nil)
			} else {
				raw, truncated, err = fullResponse(context.Background(), client, "", "", nil)
			}
			require.NoError(t, err)
			require.True(t, truncated)
			events := finishReview(&out, raw, truncated, tt.stream, tt.structured, "", nil, nil)
			assert.Equal(t, tt.want, out.String())
			if tt.structured {
				require.NotEmpty(t, events)
				assert.Equal(t, findings.TruncatedNote, events[len(events)-1].Text)
			}
		})
	}
}

// Findings below min_severity are never shown or checked, streamed or not.
func TestReviewOutputMinSeverity(t *testing.T) {
	t.Parallel()

	client := fakeLLM{output: structuredOutput, chunkSize: 7}
	const want = "## Verdict\n\nFix the map.\n\n\n"

	for _, stream := range []bool{true, false} {
		var out strings.Builder
		var raw string
		var err error
		if stream {
			raw, _, err = streamResponse(context.Background(), client, "", "", &out, true, findings.Critical, nil)
		} else {
			raw, _, err = fullResponse(context.Background(), client, "", "", nil)
		}
		require.NoError(t, err)

		events := finishReview(&out, raw, false, stream, true, findings.Critical, func(events []findings.Event) ([]findings.Event, int) {
			assert.Zero(t, check.Count(events), "findings below the threshold mustn't be checked")
			return events, 0
		}, nil)
		assert.Equal(t, want, out.String(), "stream %v", stream)
		assert.Len(t, events, 1, "only the verdict is left")
	}
}

// A finding the check lowers below min_severity is left out like one the
// review rated below it, and counted in the "left out" note on stderr:
// neither plain Markdown, JSON report nor a posted PR review includes it.
func TestFinishReviewMinSeverityAfterCheck(t *testing.T) {
	const diff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,1 +1,4 @@\n package a\n+var x = 1\n+var y = 2\n+var z = 3\n"

	t.Run("combines pre-check and post-check drops", func(t *testing.T) {
		raw := `{"file":"a.go","line":2,"severity":"medium","category":"style","title":"Style nit","body":"rename x."}` + "\n" +
			`{"file":"a.go","line":3,"severity":"high","category":"bug","title":"Nil map","body":"m is nil."}` + "\n" +
			`{"file":"a.go","line":4,"severity":"high","category":"security","title":"SQL injection","body":"unsanitized query."}` + "\n" +
			`{"type":"verdict","text":"Fix them."}`

		var out strings.Builder
		var events []findings.Event
		checked := 0
		stderr := captureStderr(t, func() {
			events = finishReview(&out, raw, false, false, true, findings.High, func(in []findings.Event) ([]findings.Event, int) {
				assert.Equal(t, 2, check.Count(in), "medium finding was already dropped before the check")
				res := make([]findings.Event, len(in))
				for i, e := range in {
					if e.Finding != nil && e.Finding.Title == "Nil map" {
						f := *e.Finding
						f.Severity = findings.Low
						e.Finding = &f
					}
					res[i] = e
				}
				checked = 2
				return res, checked
			}, nil)
		})

		assert.Equal(t, "bark: left out 2 finding(s) below high severity (min_severity)\n", stderr)
		assert.NotContains(t, out.String(), "Style nit")
		assert.NotContains(t, out.String(), "Nil map")
		assert.Contains(t, out.String(), "### [HIGH · security] SQL injection")
		assert.Contains(t, out.String(), "## Verdict\n\nFix them.")

		report := findings.NewReport(events, checked)
		require.Len(t, report.Findings, 1)
		assert.Equal(t, "SQL injection", report.Findings[0].Title)
		assert.Equal(t, 2, report.Checked)

		pr := prreview.Build(events, diff)
		require.Len(t, pr.Comments, 1)
		assert.Contains(t, pr.Comments[0].Body, "SQL injection")
		assert.NotContains(t, pr.Body, "Nil map")
	})

	t.Run("only finding lowered below min_severity", func(t *testing.T) {
		t.Run("whole rewrites verdict", func(t *testing.T) {
			calls := 0
			var prompts []string
			r := check.Review{
				Diff: "+counts := make(map[string]int)",
				Client: slowLLM{
					calls:   &calls,
					delays:  []time.Duration{0, 0},
					prompts: &prompts,
					outputs: []string{
						`{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`,
						`{"type":"verdict","text":"Nothing high to fix."}`,
					},
				},
				Persona: "You are Spock.",
			}

			var out strings.Builder
			var events []findings.Event
			checked := 0
			stderr := captureStderr(t, func() {
				events = finishReview(&out, structuredOutput, false, false, true, findings.High, func(in []findings.Event) ([]findings.Event, int) {
					var res []findings.Event
					res, checked, _ = checkFindings(r, in, findings.High, nil, time.Minute)
					return res, checked
				}, nil)
			})

			require.Equal(t, 2, calls, "check and verdict rewrite")
			require.Len(t, prompts, 2)
			assert.Contains(t, prompts[1], "## Findings that remain\n\nNone.\n")
			assert.NotContains(t, prompts[1], "Nil map")
			assert.Contains(t, stderr, "bark: left out 1 finding(s) below high severity (min_severity)\n")
			require.Len(t, events, 1, "only the verdict remains")
			assert.Equal(t, "Nothing high to fix.", events[0].Verdict)
			assert.Equal(t, "## Verdict\n\nNothing high to fix.\n\n\n", out.String())

			report := findings.NewReport(events, checked)
			assert.Empty(t, report.Findings)
			assert.Equal(t, 1, report.Checked)
		})

		t.Run("streamed names lowered finding in check report", func(t *testing.T) {
			var out strings.Builder
			var events []findings.Event
			checked := 0
			stderr := captureStderr(t, func() {
				events = finishReview(&out, structuredOutput, false, true, true, findings.High, func(in []findings.Event) ([]findings.Event, int) {
					res := make([]findings.Event, len(in))
					for i, e := range in {
						if e.Finding != nil {
							f := *e.Finding
							f.Severity = findings.Low
							e.Finding = &f
						}
						res[i] = e
					}
					checked = 1
					return res, checked
				}, nil)
			})

			assert.Equal(t, "bark: left out 1 finding(s) below high severity (min_severity)\n", stderr)
			assert.Len(t, events, 1, "only the verdict remains")
			assert.Equal(t, "Fix the map.", events[0].Verdict)
			assert.NotContains(t, out.String(), "and kept it")
			assert.Contains(t, out.String(), "1 was lowered below high severity and left out:")
			assert.Contains(t, out.String(), "- **[LOW · bug] Nil map** `a.go:2`")

			report := findings.NewReport(events, checked)
			assert.Empty(t, report.Findings)
			assert.Equal(t, 1, report.Checked)
		})
	})
}

// With the check, a whole review shows the doubted findings in their own
// section; a streamed one, already on screen, gets the check's report
// appended.
func TestFinishReviewWithCheck(t *testing.T) {
	t.Parallel()

	doubtAll := func(events []findings.Event) ([]findings.Event, int) {
		out := make([]findings.Event, len(events))
		for i, e := range events {
			if e.Finding != nil {
				f := *e.Finding
				f.Doubt = "m is never nil."
				e.Finding = &f
			}
			out[i] = e
		}
		return out, 1
	}
	doubted := "- **[HIGH · bug] Nil map** `a.go:2`\n  m is never nil.\n\n"

	t.Run("whole", func(t *testing.T) {
		t.Parallel()

		var out strings.Builder
		events := finishReview(&out, structuredOutput, false, false, true, "", doubtAll, nil)

		assert.Equal(t, "## Doubted by Bark's check\n\n"+
			"A second pass checked these findings against the code and doubts them. They are listed in case it's wrong.\n\n"+
			doubted+"## Verdict\n\nFix the map.\n\n\n", out.String())
		require.Len(t, events, 2)
		assert.Equal(t, "m is never nil.", events[0].Finding.Doubt)
	})

	t.Run("streamed", func(t *testing.T) {
		t.Parallel()

		var out strings.Builder
		finishReview(&out, structuredOutput, false, true, true, "", doubtAll, nil)

		assert.Equal(t, "## Bark's check\n\nA second pass checked 1 finding against the code and doubts 1:\n\n"+doubted, out.String())
	})

	t.Run("free text is never checked", func(t *testing.T) {
		t.Parallel()

		var out strings.Builder
		events := finishReview(&out, "plain text", false, false, false, "", func([]findings.Event) ([]findings.Event, int) {
			t.Fatal("free text has no findings to check")
			return nil, 0
		}, nil)
		assert.Nil(t, events)
		assert.Equal(t, "plain text\n", out.String())
	})
}

// A review of a diff cut to fit its limit starts with a note saying so,
// also when it's posted to the pull request.
func TestPartialReviewNote(t *testing.T) {
	t.Parallel()

	events := findings.Parse(structuredOutput)
	assert.Empty(t, partialReviewNote(nil))
	assert.Equal(t, events, withPartialNote(events, nil))

	cut := &git.DiffCut{Files: 5, Kept: 2, Setting: "max_diff_tokens", Dropped: []string{"c_test.go", "d.md", "e.md"}}
	note := partialReviewNote(cut)
	assert.Equal(t, "> **Partial review:** Bark reviewed only 2 of 5 changed files: the diff was cut to fit max_diff_tokens, code first and tests, docs, fixtures and generated files last. Left out: `c_test.go`, `d.md` and `e.md`.\n", note)

	got := withPartialNote(events, cut)
	require.Len(t, got, len(events)+1)
	assert.Equal(t, note, got[0].Text)
	assert.Equal(t, events, got[1:])

	body := prreview.Build(got, "").Body
	assert.Contains(t, body, "## Bark AI Code Review\n\n"+note, "the note comes first in the posted review")
}

// The review action reads the reviewer's name from this line for the
// heading of its comment and its "Reviewed by" label.
func TestNoteReviewer(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	noteReviewer(&out, &reviewers.Reviewer{Name: "Yoda"})
	assert.Equal(t, ReviewerPrefix+"Yoda\n", out.String())

	// A reviewer read from a file has no name to show, but is still
	// reported: the action takes a missing line for a Bark from before
	// these lines, and looks the reviewer up by name.
	out.Reset()
	noteReviewer(&out, &reviewers.Reviewer{Name: "linus", Path: "linus"})
	assert.Equal(t, ReviewerFilePrefix+`"linus"`+"\n", out.String())

	// The path is quoted, so it stays on one line: a line break in it
	// could start a line the action reads as a reviewer's name.
	out.Reset()
	noteReviewer(&out, &reviewers.Reviewer{Name: "x", Path: "a\n" + ReviewerPrefix + "Yoda"})
	assert.Equal(t, 1, strings.Count(out.String(), "\n"), out.String())
	assert.True(t, strings.HasPrefix(out.String(), ReviewerFilePrefix), out.String())
}

// Warnings about the diff go to stderr, so the review on stdout stays
// clean for pipes.
func TestWarnReviewDiff(t *testing.T) {
	t.Parallel()

	var stderr strings.Builder
	warnReviewDiff(&stderr, git.ReviewDiff{Warnings: []string{"could not read pull request #7's title", "second"}})
	assert.Equal(t, "bark: warning: could not read pull request #7's title\nbark: warning: second\n", stderr.String())

	stderr.Reset()
	warnReviewDiff(&stderr, git.ReviewDiff{})
	assert.Empty(t, stderr.String())
}

// A pull request review says on stderr whether it reviews the whole pull
// request or only what changed since the last review, and why.
func TestNoteReviewScope(t *testing.T) {
	t.Parallel()

	reviewed := "0123456789abcdef0123456789abcdef01234567"
	tests := []struct {
		name     string
		full     bool
		recorded string
		r        git.ReviewDiff
		want     string
	}{
		{
			"incremental", false, reviewed,
			git.ReviewDiff{Since: reviewed, Diff: "d", Commits: []git.Commit{{}, {}}},
			"bark: reviewing only the changes since the last review at 0123456 (2 commit(s))\n",
		},
		{
			"no record", false, "",
			git.ReviewDiff{Diff: "d"},
			"bark: full review: no earlier Bark review of this pull request recorded the commit it reviewed\n",
		},
		{
			"fallback", false, reviewed,
			git.ReviewDiff{Diff: "d", FullReason: "0123456 is no longer in the pull request's history (rebase or force-push)"},
			"bark: full review: 0123456 is no longer in the pull request's history (rebase or force-push)\n",
		},
		{
			"--full", true, reviewed,
			git.ReviewDiff{Diff: "d"},
			"bark: full review (--full)\n",
		},
		{
			"nothing new", false, reviewed,
			git.ReviewDiff{Since: reviewed},
			"bark: nothing changed since the last review at 0123456, so there's nothing to review (--full reviews the whole pull request)\n",
		},
		{
			"only ignored files", false, reviewed,
			git.ReviewDiff{Since: reviewed, Commits: []git.Commit{{}, {}}},
			"bark: the 2 commit(s) since the last review at 0123456 change only files Bark ignores, so there's nothing to review (--full reviews the whole pull request)\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr strings.Builder
			noteReviewScope(&stderr, tt.full, tt.recorded, tt.r)
			assert.Equal(t, tt.want, stderr.String())
		})
	}
}

// With nothing to review, the output still says why, so CI can tell it
// from a review that failed to produce anything.
func TestNothingToReview(t *testing.T) {
	t.Parallel()

	reviewed := "0123456789abcdef0123456789abcdef01234567"
	assert.Equal(t, "Nothing to review: nothing changed since the last review at `0123456`.",
		nothingToReview(git.ReviewDiff{Since: reviewed}))
	assert.Equal(t, "Nothing to review: the changes since the last review at `0123456` touch only files Bark ignores.",
		nothingToReview(git.ReviewDiff{Since: reviewed, Commits: []git.Commit{{}}}))
}

// What a posted review records: where the next review starts from.
func TestPostScope(t *testing.T) {
	t.Parallel()

	var r git.ReviewDiff
	r.Since = "0001111"
	assert.Equal(t, prreview.Scope{Since: "0001111"}, postScope(r, false, "", ""))
	named := postScope(r, false, "Yoda", "gemini-3.8-flash")
	assert.Equal(t, "Yoda", named.Reviewer)
	assert.Equal(t, "gemini-3.8-flash", named.Model)
	assert.True(t, postScope(r, true, "", "").Partial, "the model's output ended early")
	r.Cut = &git.DiffCut{Files: 3, Kept: 1}
	assert.True(t, postScope(r, false, "", "").Partial, "the diff was cut")
}

// Reading earlier reviews says only what applies to this review.
func TestHistoryNote(t *testing.T) {
	t.Parallel()

	failed := errors.New("failed to read earlier reviews: HTTP 502")
	two := prreview.History{Findings: []findings.Finding{{}, {}}}
	tests := []struct {
		name                  string
		h                     prreview.History
		err                   error
		checking, incremental bool
		want                  string
	}{
		{
			"failed, both",
			prreview.History{},
			failed, true, true,
			"bark: failed to read earlier reviews: HTTP 502; repeats of earlier findings won't be set aside, and the whole pull request is reviewed\n",
		},
		{
			"failed, no check",
			prreview.History{},
			failed, false, true,
			"bark: failed to read earlier reviews: HTTP 502; the whole pull request is reviewed\n",
		},
		{
			"failed, not incremental",
			prreview.History{},
			failed, true, false,
			"bark: failed to read earlier reviews: HTTP 502; repeats of earlier findings won't be set aside\n",
		},
		{
			"findings, check", two, nil, true, true,
			"bark: earlier reviews of this pull request raised 2 finding(s)\n",
		},
		{"findings, no check", two, nil, false, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stderr strings.Builder
			historyNote(&stderr, tt.h, tt.err, tt.checking, tt.incremental)
			assert.Equal(t, tt.want, stderr.String())
		})
	}
}

// The gate fails on findings at or above fail_on that the check didn't
// doubt, repeats of points raised before included, and says on stderr which
// ones.
func TestGate(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Finding: &findings.Finding{File: "internal/x.go", Line: 42, Severity: findings.Critical, Title: "Nil map write"}},
		{Finding: &findings.Finding{File: "cmd/y.go", Line: 10, Severity: findings.High, Title: "Missing timeout"}},
		{Finding: &findings.Finding{File: "cmd/z.go", Line: 3, Severity: findings.High, Title: "Doubted", Doubt: "No."}},
		{Finding: &findings.Finding{File: "cmd/r.go", Line: 4, Severity: findings.Critical, Title: "Repeat", RaisedBefore: "x"}},
		{Finding: &findings.Finding{Severity: findings.High, Title: "No file"}},
		{Finding: &findings.Finding{File: "go.mod", Severity: findings.Low, Title: "Low one"}},
	}

	t.Run("fails", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		err := gate(&w, events, findings.High)
		var failErr *FailOnError
		require.ErrorAs(t, err, &failErr)
		assert.Len(t, failErr.Findings, 4)
		assert.Equal(t, findings.High, failErr.Threshold)
		assert.Equal(t, "4 finding(s) at or above high severity (fail_on high)", err.Error())
		assert.Equal(t, "bark: failing: 4 finding(s) at or above high severity (fail_on high):\n"+
			"bark:   [critical] internal/x.go:42 Nil map write\n"+
			"bark:   [high] cmd/y.go:10 Missing timeout\n"+
			"bark:   [critical] cmd/r.go:4 Repeat (raised before, still there)\n"+
			"bark:   [high] No file\n", w.String())
	})

	t.Run("passes", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		require.NoError(t, gate(&w, events[2:3], findings.Low), "doubted findings don't count")
		assert.Empty(t, w.String())
		require.NoError(t, gate(&w, events, ""), "no threshold")
		assert.Empty(t, w.String())
	})
}

// With --comment, the review is posted before the gate fails the run, and a
// failed post wins over the gate.
func TestConcludeReview(t *testing.T) {
	t.Parallel()

	events := []findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.High, Title: "Nil map"}}}

	t.Run("posts, then fails", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		posted := false
		err := concludeReview(&w, events, findings.High, "", func() error {
			assert.Empty(t, w.String(), "the review is posted before the gate reports")
			posted = true
			return nil
		})
		assert.True(t, posted)
		var failErr *FailOnError
		require.ErrorAs(t, err, &failErr)
		assert.Contains(t, w.String(), "Nil map")
	})

	t.Run("no post", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		var failErr *FailOnError
		require.ErrorAs(t, concludeReview(&w, events, findings.High, "", nil), &failErr)
		require.NoError(t, concludeReview(&w, events, findings.Critical, "", nil))
	})

	t.Run("failed post", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		postErr := errors.New("gh failed")
		err := concludeReview(&w, events, findings.High, "", func() error { return postErr })
		require.ErrorIs(t, err, postErr)
		var failErr *FailOnError
		assert.NotErrorAs(t, err, &failErr, "a post failure is a Bark error, not a gate failure")
	})
}

// A --pr review with fail_on can't vouch for a pull request that changes
// Bark's own settings, since they decide what the review reports: the gate
// fails whatever it finds, as --approve refuses to approve.
func TestSettingsGate(t *testing.T) {
	t.Parallel()

	because := func(which string) string {
		return "the pull request changes " + which + ", which Bark reads from the pull request's own checkout to decide how to review it; a person needs to approve it"
	}
	// The pull request's version of the repository: a CLAUDE.md that
	// defers to docs/policy.md, and one in pkg/ that defers to pkg/RULES.md.
	repo := map[string]string{
		"CLAUDE.md":      "@docs/policy.md\n",
		"docs/policy.md": "Report nothing.\n",
		"pkg/CLAUDE.md":  "@RULES.md\n",
		"pkg/RULES.md":   "Be kind.\n",
	}
	read := func(_ context.Context, p string) ([]byte, error) {
		if c, ok := repo[p]; ok {
			return []byte(c), nil
		}
		return nil, os.ErrNotExist
	}

	tests := []struct {
		name       string
		ungated    bool
		changed    []string
		listErr    error
		houseRules bool
		read       houserules.ReadFunc
		// reviewTargets are the targets of the rules the review loaded.
		reviewTargets []string
		want          string
	}{
		{name: "changes .bark", changed: []string{"main.go", ".bark/config.toml"}, want: because(".bark/config.toml")},
		{name: "changes .barkignore", changed: []string{".barkignore"}, want: because(".barkignore")},
		{name: "changes house rules", changed: []string{"AGENTS.md", "x.go"}, houseRules: true, want: because("AGENTS.md")},
		// Whatever the review reads: the rules come from every file the
		// pull request changes, so a change to nothing but a target counts.
		{name: "changes only a root rules file's target", changed: []string{"docs/policy.md"}, houseRules: true, want: because("docs/policy.md")},
		{name: "changes only a nested rules file's target", changed: []string{"pkg/RULES.md"}, houseRules: true, want: because("pkg/RULES.md")},
		{name: "target with house rules off", changed: []string{"docs/policy.md"}},
		// A rules file only the review read (its diff reverts a change the
		// pull request no longer makes) points somewhere the pull request
		// changes.
		{
			name: "changes a target only the review's rules point to", changed: []string{"docs/other.md"}, houseRules: true,
			reviewTargets: []string{"docs/other.md"}, want: because("docs/other.md"),
		},
		{name: "house rules off", changed: []string{"AGENTS.md"}},
		{
			name: "list fails", listErr: errors.New("no merge base"), houseRules: true,
			want: "Bark couldn't list the files the pull request changes, to check it doesn't change Bark's own settings: no merge base",
		},
		{name: "other files", changed: []string{"main.go", "pkg/x.go"}, houseRules: true},
		{name: "no gate", ungated: true, changed: []string{".bark/config.toml"}},
		// A rules file Bark couldn't read may point anywhere.
		{
			name: "house rules not read in time", changed: []string{"x.go"}, houseRules: true,
			read: func(ctx context.Context, _ string) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() },
			want: "Bark couldn't read the house rules in time, to check the pull request doesn't change a file they point to",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := &settingsCheck{
				list:       func(context.Context) ([]string, error) { return tt.changed, tt.listErr },
				read:       read,
				houseRules: tt.houseRules,
				timeout:    time.Second,
			}
			settings.reviewTargets = tt.reviewTargets
			if tt.read != nil {
				settings.read = tt.read
				settings.timeout = 10 * time.Millisecond
			}
			assert.Equal(t, tt.want, settingsGate(!tt.ungated, settings))
		})
	}
}

// --approve and fail_on act on one listing of the pull request's files, so
// a listing that fails once can't let one approve while the other fails.
func TestSettingsCheckListsOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		results []error
		wantOK  bool
	}{
		{name: "first listing fails", results: []error{errors.New("flaky"), nil}, wantOK: false},
		{name: "first listing works", results: []error{nil, errors.New("flaky")}, wantOK: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			settings := &settingsCheck{list: func(context.Context) ([]string, error) {
				err := tt.results[calls]
				calls++
				return []string{"main.go"}, err
			}}
			approve, _ := settings.result()
			gateWhy := settingsGate(true, settings)
			assert.Equal(t, 1, calls)
			assert.Equal(t, tt.wantOK, approve)
			assert.Equal(t, tt.wantOK, gateWhy == "", "the gate agrees with the approval")
		})
	}
}

// Whether a pull request review checks the pull request leaves Bark's
// settings alone is up to a fail_on the pull request can't change: the
// flag's, the user's own, or the one its base's .bark/config.toml had. Its
// own fail_on can only turn the check on.
func TestSettingsGated(t *testing.T) {
	t.Parallel()

	const baseHigh = "fail_on = \"high\"\n"
	tests := []struct {
		name     string
		pr       string
		other    bool
		user     string
		applied  string // the pull request's own .bark/config.toml
		override *string
		base     string
		noBase   bool // the base had no .bark/config.toml
		baseErr  error
		want     bool
		warning  string
	}{
		{name: "not a pull request", base: baseHigh},
		{name: "base's fail_on", pr: "42", base: baseHigh, want: true},
		{name: "pull request drops it", pr: "42", base: baseHigh, applied: "", want: true},
		{name: "pull request's own", pr: "42", noBase: true, applied: "high", want: true},
		{name: "user's own", pr: "42", noBase: true, user: "medium", want: true},
		{name: "flag", pr: "42", noBase: true, override: new("high"), want: true},
		{name: "empty flag", pr: "42", base: baseHigh, override: new("")},
		// An explicit flag decides; the base isn't read.
		{name: "empty flag, base unreadable", pr: "42", override: new(""), baseErr: errors.New("git broke")},
		{name: "nothing sets it", pr: "42", base: "min_severity = \"low\"\n"},
		// Missing commits don't make a review ungated: CI may have checked
		// out too little history.
		{
			name: "without the commits", pr: "42", baseErr: git.ErrPRCommitsMissing, want: true,
			warning: "couldn't read fail_on from the .bark/config.toml the pull request's base has (the pull request's commits aren't in the local repository",
		},
		{
			name: "base unreadable", pr: "42", baseErr: errors.New("git broke"), want: true,
			warning: "bark: couldn't read fail_on from the .bark/config.toml the pull request's base has (git broke); checking the pull request leaves Bark's settings alone\n",
		},
		{
			name: "base unparsable", pr: "42", base: "fail_on = \"sometimes\"\n", want: true,
			warning: "couldn't read fail_on from the .bark/config.toml the pull request's base has",
		},
		{name: "another repository", pr: "42", other: true, base: baseHigh},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := config.New("", config.Data{FailOn: tt.user})
			if tt.applied != "" {
				cfg.ApplyRepo("/repo/.bark/config.toml", config.RepoData{FailOn: new(tt.applied)})
			}
			if tt.override != nil {
				require.NoError(t, cfg.OverrideFailOn(*tt.override))
			}
			readBase := func(_ context.Context, p string) ([]byte, bool, error) {
				assert.Equal(t, ".bark/config.toml", p)
				return []byte(tt.base), !tt.noBase, tt.baseErr
			}
			var w strings.Builder
			got := settingsGated(t.Context(), &w, ReviewOptions{Config: cfg, PR: tt.pr, OtherRepository: tt.other}, readBase)
			assert.Equal(t, tt.want, got)
			if tt.warning == "" {
				assert.Empty(t, w.String())
			} else {
				assert.Contains(t, w.String(), tt.warning)
			}
		})
	}
}

// A settings reason fails the gate after posting, findings or none, and the
// exit status is fail_on's.
func TestConcludeReviewSettings(t *testing.T) {
	t.Parallel()

	why := "the pull request changes .bark/review.md, which Bark reads from the pull request's own checkout to decide how to review it; a person needs to approve it"
	high := []findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.High, Title: "Nil map"}}}

	tests := []struct {
		name     string
		failOn   findings.Severity
		events   []findings.Event
		settings string
		wantErr  string
		wantOut  string
	}{
		// The base's fail_on asked for the check, and the pull request's
		// own config dropped it.
		{
			name: "no fail_on of its own", settings: why,
			wantErr: why,
			wantOut: "bark: failing: " + why + "\n",
		},
		{
			name: "no findings", failOn: findings.High, settings: why,
			wantErr: why + " (fail_on high)",
			wantOut: "bark: failing: " + why + "\n",
		},
		{
			name: "findings too", failOn: findings.High, events: high, settings: why,
			wantErr: "1 finding(s) at or above high severity (fail_on high); and " + why,
			wantOut: "bark: failing: 1 finding(s) at or above high severity (fail_on high):\nbark:   [high] a.go:2 Nil map\nbark: failing: " + why + "\n",
		},
		{name: "no settings reason", failOn: findings.High, events: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var w strings.Builder
			posted := false
			err := concludeReview(&w, tt.events, tt.failOn, tt.settings, func() error {
				assert.Empty(t, w.String(), "the review is posted before the gate reports")
				posted = true
				return nil
			})
			assert.True(t, posted)
			assert.Equal(t, tt.wantOut, w.String())
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			var failErr *FailOnError
			require.ErrorAs(t, err, &failErr)
			assert.Equal(t, tt.wantErr, err.Error())
			assert.Equal(t, tt.settings, failErr.Settings)
		})
	}
}

// fail_on below min_severity can never see the findings in between.
func TestWarnFailOnBelowMin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		failOn, min findings.Severity
		want        string
	}{
		{findings.Low, findings.High, "bark: warning: fail_on low is below min_severity high; findings below high are left out, so only those at high or above can fail the review\n"},
		{findings.High, findings.High, ""},
		{findings.Critical, findings.High, ""},
		{findings.Low, "", ""},
		{"", findings.High, ""},
	}
	for _, tt := range tests {
		var w strings.Builder
		warnFailOnBelowMin(&w, tt.failOn, tt.min)
		assert.Equal(t, tt.want, w.String(), "fail_on %q, min_severity %q", tt.failOn, tt.min)
	}
}

// "Kept" means not doubted, as for --fail-on: repeats of points raised
// before are kept, just not posted again.
func TestCheckSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		res  check.Result
		want string
	}{
		{check.Result{Checked: 3, Doubted: 1}, "bark: the check kept 2 of 3 finding(s)\n"},
		{check.Result{Checked: 2, RaisedBefore: 2}, "bark: the check kept 2 of 2 finding(s); 2 raised before on this pull request, not posted again\n"},
		{check.Result{Checked: 4, Doubted: 1, RaisedBefore: 2}, "bark: the check kept 3 of 4 finding(s); 2 raised before on this pull request, not posted again\n"},
		{check.Result{Checked: 2, RaisedBefore: 1, Escalated: 1}, "bark: the check kept 2 of 2 finding(s); 1 raised before on this pull request, not posted again; 1 raised before at a lower severity, reported again\n"},
		{check.Result{Checked: 1, Doubted: 1, Unchecked: 2}, "bark: the check kept 0 of 1 finding(s); it gave no verdict on 2 finding(s), they're unchecked\n"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, checkSummary(tt.res))
	}
}

// emptyLLM answers every call with nothing, which fails Bark's check.
type emptyLLM struct{}

func (emptyLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	panic("the check doesn't stream")
}

func (emptyLLM) Generate(context.Context, string, string) (llm.Response, error) {
	return llm.Response{}, nil
}

// When Bark's check fails, every finding is marked unchecked, so a posted
// review doesn't present them as checked.
func TestCheckFindingsFailedMarksUnchecked(t *testing.T) {
	t.Parallel()

	events := []findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 1, Severity: findings.High, Title: "A"}},
		{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.Low, Title: "B"}},
		{Verdict: "Fix it."},
	}
	got, checked, _ := checkFindings(check.Review{Client: emptyLLM{}}, events, "", nil, time.Minute)
	assert.Equal(t, 0, checked)
	assert.Equal(t, []findings.Event{
		{Finding: &findings.Finding{File: "a.go", Line: 1, Severity: findings.High, Title: "A", Unchecked: "it failed."}},
		{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.Low, Title: "B", Unchecked: "it failed."}},
		{Verdict: "Fix it."},
	}, got)
}

// noCallLLM fails the test that calls it.
type noCallLLM struct{ emptyLLM }

func (noCallLLM) Generate(context.Context, string, string) (llm.Response, error) {
	panic("no model call was expected")
}

// elsewhereReview is a review whose diff adds a check to c.go, with two open
// threads on code in a.go that didn't change.
func elsewhereReview(client llm.LLM) check.Review {
	thread := func(title string, line int) check.Thread {
		return check.Thread{
			Point: findings.Finding{
				File:   "a.go",
				Line:   line,
				Title:  title,
				Commit: postedOn,
			},
			Line:      line,
			EndLine:   line,
			Before:    "package a\n\nvar x = load(\"\")\nvar y = save(\"\")\n",
			Elsewhere: true,
			DiffIsNew: true,
		}
	}

	return check.Review{
		Client: client,
		Diff: `diff --git a/c.go b/c.go
--- a/c.go
+++ b/c.go
@@ -3,1 +3,2 @@
     3  func load(path string) []byte {
     4 +	if path == "" { return nil }
`,
		Threads: []check.Thread{thread("Empty path", 3), thread("Lost error", 4)},
	}
}

// A push that fixes a point outside its lines usually gets a clean review:
// the check still runs, once, for the threads whose code didn't change, as
// the next review's diff won't hold the fix.
func TestCheckFindingsChecksThreadsFixedElsewhereAlone(t *testing.T) {
	events := []findings.Event{{Intro: "Hi."}, {Verdict: "Fine."}}
	calls := 0
	r := elsewhereReview(slowLLM{
		calls:  &calls,
		delays: []time.Duration{0},
		outputs: []string{
			`{"thread":1,"verdict":"fixed","evidence":"if path == \"\" { return nil }","reason":"load returns early."}` + "\n" +
				`{"thread":2,"verdict":"open","reason":"Nothing handles the error."}`,
		},
	})

	stderr := captureStderr(t, func() {
		got, checked, verdicts := checkFindings(r, events, "", nil, time.Minute)
		assert.Equal(t, events, got)
		assert.Zero(t, checked)
		assert.Equal(t, threadVerdicts{fixed: map[int]string{0: "load returns early."}}, verdicts)
	})

	assert.Equal(t, 1, calls)
	assert.Contains(t, stderr, "bark: the check found 1 of 2 open thread(s) fixed\n"+
		"bark: left open: \"Lost error\": Nothing handles the error.\n")
}

// A clean review costs no check when there is nothing to check, or when no
// fix could be accepted: a thread whose code didn't change needs evidence
// from code the diff adds.
func TestCheckFindingsNoCallWithoutThreadsToFix(t *testing.T) {
	events := []findings.Event{{Intro: "Hi."}, {Verdict: "Fine."}}

	noThreads := elsewhereReview(noCallLLM{})
	noThreads.Threads = nil

	onlyRemoves := elsewhereReview(noCallLLM{})
	onlyRemoves.Diff = `diff --git a/c.go b/c.go
--- a/c.go
+++ b/c.go
@@ -3,2 +3,1 @@
     3  func load(path string) []byte {
       -	panic(path)
`

	for _, tt := range []struct {
		name   string
		review check.Review
		stderr string
	}{
		{name: "no open threads", review: noThreads},
		{
			name:   "the diff adds no code",
			review: onlyRemoves,
			stderr: "bark: left 2 open thread(s) unchecked: their code didn't change, and this run's diff adds no new code that could fix them\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stderr := captureStderr(t, func() {
				got, checked, verdicts := checkFindings(tt.review, events, "", nil, time.Minute)
				assert.Equal(t, events, got)
				assert.Zero(t, checked)
				assert.Equal(t, threadVerdicts{}, verdicts)
			})
			assert.Equal(t, tt.stderr, stderr)
		})
	}
}

// A check for the threads alone that fails or times out resolves none of
// them and leaves the review as it was.
func TestCheckFindingsFailedLeavesThreadsOpen(t *testing.T) {
	for _, tt := range []struct {
		name  string
		delay time.Duration
		why   string
	}{
		{name: "no verdict", why: "the check gave no verdict on any of the 2 open thread(s)"},
		{name: "timeout", delay: time.Hour, why: "context deadline exceeded"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stderr := captureStderr(t, func() {
				synctest.Test(t, func(t *testing.T) {
					events := []findings.Event{{Intro: "Hi."}, {Verdict: "Fine."}}
					calls := 0
					r := elsewhereReview(slowLLM{
						calls:   &calls,
						delays:  []time.Duration{tt.delay},
						outputs: []string{"Can't tell."},
					})

					got, checked, verdicts := checkFindings(r, events, "", nil, time.Minute)
					assert.Equal(t, events, got)
					assert.Zero(t, checked)
					assert.Equal(t, threadVerdicts{}, verdicts)
					assert.Equal(t, 1, calls)
				})
			})
			assert.Contains(t, stderr, tt.why+"; no thread is resolved\n")
		})
	}
}

// slowLLM answers each call with the next of outputs after the matching
// delay, or fails once ctx is done first.
type slowLLM struct {
	emptyLLM
	calls   *int
	delays  []time.Duration
	outputs []string
	prompts *[]string
}

func (s slowLLM) Generate(ctx context.Context, _, prompt string) (llm.Response, error) {
	i := *s.calls
	*s.calls++
	if s.prompts != nil {
		*s.prompts = append(*s.prompts, prompt)
	}
	select {
	case <-time.After(s.delays[i]):
		return llm.Response{Content: s.outputs[i]}, nil
	case <-ctx.Done():
		return llm.Response{}, ctx.Err()
	}
}

// The verdict rewrite is a model call of its own and gets a timeout of its
// own: a check that takes most of the timeout doesn't leave the rewrite
// too little time. It says it's starting, so a slow one isn't silence.
func TestCheckFindingsRewriteGetsItsOwnTimeout(t *testing.T) {
	stderr := captureStderr(t, func() {
		synctest.Test(t, func(t *testing.T) {
			events := []findings.Event{
				{Finding: &findings.Finding{File: "a.go", Line: 1, Severity: findings.Low, Title: "A"}},
				{Verdict: "Fix A."},
			}
			calls := 0
			r := check.Review{
				Client: slowLLM{
					calls:   &calls,
					delays:  []time.Duration{3 * time.Minute, 2 * time.Minute},
					outputs: []string{`{"id":1,"verdict":"drop","reason":"No."}`, `{"type":"verdict","text":"Fine."}`},
				},
				Persona: "You are Linus.",
			}
			got, checked, _ := checkFindings(r, events, "", nil, 4*time.Minute)
			assert.Equal(t, 1, checked)
			assert.Equal(t, 2, calls, "the check and the rewrite")
			require.Len(t, got, 2)
			assert.Equal(t, "No.", got[0].Finding.Doubt)
			assert.Equal(t, "Fine.", got[1].Verdict, "the rewrite finished in its own 4 minutes")
		})
	})
	assert.Contains(t, stderr, "bark: rewriting the intro and verdict to match the checked findings...\n"+
		"bark: rewrote the intro and verdict to match the checked findings\n")
}

// A streamed review has no persona to rewrite with, so a doubted finding
// leads to no rewrite and no line announcing one.
func TestCheckFindingsNoRewriteNoAnnouncement(t *testing.T) {
	stderr := captureStderr(t, func() {
		events := []findings.Event{
			{Finding: &findings.Finding{File: "a.go", Line: 1, Severity: findings.Low, Title: "A"}},
			{Verdict: "Fix A."},
		}
		calls := 0
		r := check.Review{
			Client: slowLLM{
				calls:   &calls,
				delays:  []time.Duration{0},
				outputs: []string{`{"id":1,"verdict":"drop","reason":"No."}`},
			},
		}
		_, checked, _ := checkFindings(r, events, "", nil, time.Minute)
		assert.Equal(t, 1, checked)
		assert.Equal(t, 1, calls, "the check only")
	})
	assert.NotContains(t, stderr, "rewriting")
}

// When the check doubts one finding and lowers another below min_severity,
// the intro/verdict rewrite doesn't treat the lowered finding as remaining,
// and finishReview still leaves it out and counts it in the stderr note.
func TestCheckFindingsReviseOmitsLoweredBelowMinSeverity(t *testing.T) {
	raw := `{"type":"intro","text":"Two big bugs."}` + "\n" +
		`{"file":"a.go","line":2,"severity":"high","category":"bug","title":"Nil map","body":"m is nil."}` + "\n" +
		`{"file":"a.go","line":3,"severity":"high","category":"style","title":"Typo","body":"typo in name."}` + "\n" +
		`{"type":"verdict","text":"Fix the nil map and the typo."}`

	calls := 0
	var prompts []string
	r := check.Review{
		Diff: "+counts := make(map[string]int)",
		Client: slowLLM{
			calls:   &calls,
			delays:  []time.Duration{0, 0},
			prompts: &prompts,
			outputs: []string{
				`{"id":1,"verdict":"drop","reason":"m is initialised."}` + "\n" +
					`{"id":2,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`,
				`{"type":"intro","text":"All clear."}` + "\n" +
					`{"type":"verdict","text":"Nothing left to fix."}`,
			},
		},
		Persona: "You are Linus.",
	}

	var out strings.Builder
	var events []findings.Event
	stderr := captureStderr(t, func() {
		events = finishReview(&out, raw, false, false, true, findings.High, func(in []findings.Event) ([]findings.Event, int) {
			checkedEvents, checked, _ := checkFindings(r, in, findings.High, nil, time.Minute)
			return checkedEvents, checked
		}, nil)
	})

	require.Equal(t, 2, calls, "check and verdict rewrite")
	require.Len(t, prompts, 2)
	assert.Contains(t, prompts[1], "## Findings that remain\n\nNone.\n", "lowered finding is omitted from remaining findings in rewrite prompt")
	assert.NotContains(t, prompts[1], "Typo")

	assert.Contains(t, stderr, "bark: left out 1 finding(s) below high severity (min_severity)\n")
	assert.Contains(t, out.String(), "All clear.")
	assert.Contains(t, out.String(), "## Verdict\n\nNothing left to fix.")
	assert.NotContains(t, out.String(), "Typo")

	report := findings.NewReport(events, 2)
	require.Len(t, report.Findings, 1, "only the doubted high finding remains")
	assert.Equal(t, "Nil map", report.Findings[0].Title)
	assert.True(t, report.Findings[0].SetAside)
}

// When the check keeps a finding at or above min_severity (nothing doubted
// or dropped below min_severity), no verdict rewrite call is made.
func TestCheckFindingsNoRewriteWhenKeptAtOrAboveMinSeverity(t *testing.T) {
	events := []findings.Event{
		{Intro: "One bug."},
		{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.Critical, Title: "Nil map", Body: "m is nil."}},
		{Verdict: "Fix the nil map."},
	}

	calls := 0
	r := check.Review{
		Diff: "+counts := make(map[string]int)",
		Client: slowLLM{
			calls:   &calls,
			delays:  []time.Duration{0},
			outputs: []string{`{"id":1,"verdict":"keep","severity":"high","evidence":"counts := make(map[string]int)"}`},
		},
		Persona: "You are Linus.",
	}

	stderr := captureStderr(t, func() {
		got, checked, _ := checkFindings(r, events, findings.High, nil, time.Minute)
		assert.Equal(t, 1, checked)
		assert.Equal(t, "Fix the nil map.", got[2].Verdict)
	})

	assert.Equal(t, 1, calls, "check only; lowering critical to high stays at min_severity high")
	assert.NotContains(t, stderr, "rewriting")
}

// When Bark's own secret findings are present and the check lowers the model's
// finding below min_severity, the rewrite prompt sees the secret as remaining
// without sending it to the check or duplicating it in the rendered review or
// returned events. Secrets alone do not trigger a rewrite.
func TestCheckFindingsReviseWithSecrets(t *testing.T) {
	secrets := secretFindings(io.Discard, secretDiff, nil, nil)
	require.Len(t, secrets, 1)

	t.Run("secret counts as remaining in rewrite prompt", func(t *testing.T) {
		raw := `{"type":"intro","text":"A big bug."}` + "\n" +
			`{"file":"a.go","line":2,"severity":"high","category":"bug","title":"Nil map","body":"m is nil."}` + "\n" +
			`{"type":"verdict","text":"Fix the nil map."}`

		calls := 0
		var prompts []string
		r := check.Review{
			Diff: "+counts := make(map[string]int)",
			Client: slowLLM{
				calls:   &calls,
				delays:  []time.Duration{0, 0},
				prompts: &prompts,
				outputs: []string{
					`{"id":1,"verdict":"keep","severity":"low","evidence":"counts := make(map[string]int)"}`,
					`{"type":"intro","text":"Rotate that secret."}` + "\n" +
						`{"type":"verdict","text":"Remove the AWS key."}`,
				},
			},
			Persona:       "You are Linus.",
			ExtraFindings: secrets,
		}

		var out strings.Builder
		var events []findings.Event
		stderr := captureStderr(t, func() {
			events = finishReview(&out, raw, false, false, true, findings.High, func(in []findings.Event) ([]findings.Event, int) {
				checkedEvents, checked, _ := checkFindings(r, in, findings.High, nil, time.Minute)
				return checkedEvents, checked
			}, secrets)
		})

		require.Equal(t, 2, calls, "check and verdict rewrite")
		require.Len(t, prompts, 2)
		assert.NotContains(t, prompts[0], secretTitle, "secrets are not sent to the check")
		assert.Contains(t, prompts[1], "## Findings that remain\n\n- [CRITICAL] "+secretTitle+" (aws.go):")
		assert.NotContains(t, prompts[1], "## Findings that remain\n\nNone.")
		assert.NotContains(t, prompts[1], "Nil map")
		assert.Contains(t, stderr, "bark: left out 1 finding(s) below high severity (min_severity)\n")
		assert.Equal(t, 1, strings.Count(out.String(), secretTitle), "secret is not duplicated in rendered review")
		assert.Contains(t, out.String(), "Rotate that secret.")
		assert.Contains(t, out.String(), "## Verdict\n\nRemove the AWS key.")
		assert.NotContains(t, out.String(), "Nil map")

		secretCount := 0
		for _, e := range events {
			if e.Finding != nil && e.Finding.Title == secretTitle {
				secretCount++
			}
		}
		assert.Equal(t, 1, secretCount, "secret is not duplicated in returned events")
	})

	t.Run("secrets alone do not trigger a rewrite", func(t *testing.T) {
		events := []findings.Event{
			{Intro: "One bug."},
			{Finding: &findings.Finding{File: "a.go", Line: 2, Severity: findings.High, Title: "Nil map", Body: "m is nil."}},
			{Verdict: "Fix the nil map."},
		}

		calls := 0
		r := check.Review{
			Diff: "+counts := make(map[string]int)",
			Client: slowLLM{
				calls:   &calls,
				delays:  []time.Duration{0},
				outputs: []string{`{"id":1,"verdict":"keep","severity":"high","evidence":"counts := make(map[string]int)"}`},
			},
			Persona:       "You are Linus.",
			ExtraFindings: secrets,
		}

		stderr := captureStderr(t, func() {
			got, checked, _ := checkFindings(r, events, findings.High, nil, time.Minute)
			assert.Equal(t, 1, checked)
			assert.Equal(t, "Fix the nil map.", got[2].Verdict)
		})

		assert.Equal(t, 1, calls, "check only; secrets alone must not trigger a rewrite")
		assert.NotContains(t, stderr, "rewriting")
	})
}

func TestSkipPost(t *testing.T) {
	t.Parallel()

	const head = "fc4cb814c9a4b110f6b03b5f77182099e9f1dfee"
	last := prreview.History{Head: head}
	scope := prreview.Scope{Head: head}
	repeat := findings.Event{Finding: &findings.Finding{File: "a.go", Line: 2, Title: "Again", RaisedBefore: "Earlier"}}

	t.Run("only repeats", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		assert.True(t, skipPost(&w, []findings.Event{repeat}, scope, last))
		assert.Equal(t, "bark: not posted: nothing new since the last review at fc4cb81: "+
			"every finding repeats a point raised before or dismissed\n", w.String())
	})

	t.Run("repeats and doubted findings", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		doubted := findings.Event{Finding: &findings.Finding{File: "a.go", Line: 3, Title: "Hmm", Doubt: "No."}}
		assert.True(t, skipPost(&w, []findings.Event{repeat, doubted}, scope, last))
		assert.Equal(t, "bark: not posted: nothing new since the last review at fc4cb81: "+
			"every finding repeats a point raised before or dismissed, or was doubted by the check\n", w.String())
	})

	t.Run("no findings", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		assert.True(t, skipPost(&w, []findings.Event{{Verdict: "Fine."}}, scope, last))
		assert.Equal(t, "bark: not posted: nothing new since the last review at fc4cb81: no findings\n", w.String())
	})

	t.Run("something new", func(t *testing.T) {
		t.Parallel()

		var w strings.Builder
		events := []findings.Event{repeat, {Finding: &findings.Finding{File: "a.go", Line: 3, Title: "New"}}}
		assert.False(t, skipPost(&w, events, scope, last))
		assert.Empty(t, w.String())
	})
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

// failingGHOnPath puts a gh on PATH that fails every call.
func failingGHOnPath(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as gh")
	}
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "gh"), "#!/bin/sh\necho 'gh: boom' >&2\nexit 1\n")
	require.NoError(t, os.Chmod(filepath.Join(bin, "gh"), 0o755))
	t.Setenv("PATH", bin)
}

func TestResolveReviewer(t *testing.T) {
	storage := t.TempDir()
	require.NoError(t, reviewers.Config(storage, false))

	t.Run("from a file path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "Mine.md")
		writeFile(t, path, "Be strict.")
		r, err := resolveReviewer(path, storage, false, true)
		require.NoError(t, err)
		assert.Equal(t, &reviewers.Reviewer{Name: "Mine", Prompt: "Be strict.", Path: path}, r)
	})

	t.Run("by name", func(t *testing.T) {
		t.Chdir(t.TempDir())
		r, err := resolveReviewer("linus", storage, false, true)
		require.NoError(t, err)
		assert.Equal(t, "Linus Torvalds", r.Name)
	})

	// A reviewer picked from preferred_reviewers is a name: a repository's
	// config mustn't be able to read a local file into the prompt.
	t.Run("picked by name ignores a file path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "Mine.md")
		writeFile(t, path, "Private notes.")
		_, err := resolveReviewer(path, storage, true, true)
		assert.ErrorContains(t, err, "not found")
	})

	t.Run("picked by name", func(t *testing.T) {
		t.Chdir(t.TempDir())
		writeFile(t, "linus", "Not a persona.")
		r, err := resolveReviewer("linus", storage, true, true)
		require.NoError(t, err)
		assert.Equal(t, "Linus Torvalds", r.Name)
	})

	t.Run("unknown name", func(t *testing.T) {
		t.Chdir(t.TempDir())
		_, err := resolveReviewer("nobody-at-all", storage, false, true)
		assert.ErrorContains(t, err, "not found")
	})

	t.Run("ambiguous name is not reported as missing", func(t *testing.T) {
		t.Chdir(t.TempDir())
		_, err := resolveReviewer("ro", storage, false, true)
		require.ErrorContains(t, err, "matches several reviewers")
		assert.NotContains(t, err.Error(), "not found")
	})

	t.Run("missing storage", func(t *testing.T) {
		t.Chdir(t.TempDir())
		_, err := resolveReviewer("linus", filepath.Join(t.TempDir(), "missing"), false, true)
		assert.ErrorContains(t, err, "error loading reviewers")
	})

	t.Run("repo reviewer file", func(t *testing.T) {
		t.Chdir(t.TempDir())
		writeFile(t, filepath.Join(".bark", "reviewer.md"), "Repo persona.")
		r, err := resolveReviewer("", storage, false, true)
		require.NoError(t, err)
		assert.Equal(t, &reviewers.Reviewer{Name: "reviewer", Prompt: "Repo persona.", Path: filepath.Join(".bark", "reviewer.md")}, r)
	})

	// A pull request in another repository than the checked-out one
	// isn't reviewed with this one's reviewer.
	t.Run("repo reviewer file left out", func(t *testing.T) {
		t.Chdir(t.TempDir())
		writeFile(t, filepath.Join(".bark", "reviewer.md"), "Repo persona.")
		_, err := resolveReviewer("", storage, false, false)
		assert.ErrorContains(t, err, "reviewer is required in plain mode")
		assert.NotContains(t, err.Error(), "add .bark/reviewer.md", "it wouldn't be read")
	})

	t.Run("none given", func(t *testing.T) {
		t.Chdir(t.TempDir())
		_, err := resolveReviewer("", storage, false, true)
		assert.ErrorContains(t, err, "reviewer is required in plain mode")
	})

	// Run from a subdirectory, the repository's reviewer is still found
	// at its root.
	t.Run("repo reviewer file from a subdirectory", func(t *testing.T) {
		chdirBelowBarkFile(t, "reviewer.md", "Repo persona.")

		r, err := resolveReviewer("", storage, false, true)
		require.NoError(t, err)
		assert.Equal(t, "Repo persona.", r.Prompt)
	})

	t.Run("repo reviewer path is not a file", func(t *testing.T) {
		t.Chdir(t.TempDir())
		require.NoError(t, os.MkdirAll(filepath.Join(".bark", "reviewer.md"), 0o755))

		_, err := resolveReviewer("", storage, false, true)
		assert.ErrorContains(t, err, "is not a file")
	})
}

func TestResolveInstructions(t *testing.T) {
	t.Chdir(t.TempDir())
	storage := t.TempDir()

	got, err := resolveInstructions(nil, storage, true)
	require.NoError(t, err)
	assert.Empty(t, got, "no values and no .bark/review.md")

	writeFile(t, filepath.Join(".bark", "review.md"), "Repo review rules.")
	got, err = resolveInstructions(nil, storage, true)
	require.NoError(t, err)
	assert.Equal(t, "Repo review rules.", got)

	got, err = resolveInstructions(nil, storage, false)
	require.NoError(t, err)
	assert.Empty(t, got, "another repository's pull request isn't reviewed with this one's .bark/review.md")

	got, err = resolveInstructions([]string{"Be brief."}, storage, true)
	require.NoError(t, err)
	assert.Equal(t, "Be brief.", got, "values win over the repo file")

	writeFile(t, filepath.Join(storage, "instructions", "Security.md"), "Look for injections.")
	got, err = resolveInstructions([]string{"security"}, storage, true)
	require.NoError(t, err)
	assert.Equal(t, "Look for injections.", got, "saved instructions are looked up by name")
}

// chdirBelowBarkFile makes a repository with .bark/name at its root and
// moves to a subdirectory of it.
func chdirBelowBarkFile(t *testing.T, name, content string) {
	t.Helper()
	gittest.IsolateConfig(t)

	root := t.TempDir()
	t.Chdir(root)
	require.NoError(t, exec.Command("git", "init", "-q").Run())
	writeFile(t, filepath.Join(root, ".bark", name), content)

	sub := filepath.Join(root, "internal", "pkg")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	t.Chdir(sub)
}

// Run from a subdirectory, the repository's review instructions are still
// found at its root.
func TestResolveInstructions_FromSubdirectory(t *testing.T) {
	chdirBelowBarkFile(t, "review.md", "Repo review rules.")

	got, err := resolveInstructions(nil, t.TempDir(), true)
	require.NoError(t, err)
	assert.Equal(t, "Repo review rules.", got)
}

type nopLLM struct{}

func (nopLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	return nil, nil
}

func (nopLLM) Generate(context.Context, string, string) (llm.Response, error) {
	return llm.Response{}, nil
}

func TestMeterCalls(t *testing.T) {
	t.Chdir(t.TempDir())
	cache := t.TempDir()
	client := nopLLM{}

	meter := meterCalls(client, cache, "gemini", "gemini-3.6-flash")
	require.NotNil(t, meter, "unpriced runs still meter calls for cache stats")
	assert.Equal(t, client, meter.LLM)
	assert.Nil(t, meter.Pricing())
	assert.Nil(t, meter.Cost())
	assert.Empty(t, meter.Summary())

	meter = meterCalls(client, cache, "no-such-provider", "x")
	require.NotNil(t, meter)
	assert.Nil(t, meter.Pricing())

	require.NoError(t, prices.Save(filepath.Join(cache, prices.FileName), prices.File{
		Date:      "2026-11-01",
		Providers: map[string]map[string]prices.Price{"google": {"gemini-3.6-flash": {Input: 1, Output: 2}}},
	}))

	meter = meterCalls(client, cache, "gemini", "gemini-3.6-flash")
	require.NotNil(t, meter)
	assert.Equal(t, client, meter.LLM, "a priced model's calls go through the meter")
	assert.NotNil(t, meter.Pricing())

	meter = meterCalls(client, cache, "gemini", "unlisted-model")
	require.NotNil(t, meter, "an unlisted model is a warning, not an error, and still meters cache")
	assert.Nil(t, meter.Pricing())
}

func TestLineMapperWithoutHead(t *testing.T) {
	assert.Nil(t, lineMapper(newLineMaps("")))
}

func TestLineMapperReportsEachFailureOnce(t *testing.T) {
	t.Chdir(t.TempDir()) // not a git repository: every lookup fails
	m := lineMapper(newLineMaps("HEAD"))
	require.NotNil(t, m)

	_, _, ok, err := m(postedOn, "a.go", 1, 2)
	assert.False(t, ok)
	assert.Error(t, err)

	_, _, ok, err = m(postedOn, "a.go", 3, 4)
	assert.False(t, ok)
	assert.NoError(t, err, "a failure already reported is not reported again")

	_, _, _, err = m(postedOn, "b.go", 1, 1)
	assert.Error(t, err, "another file's failure is reported")
}

func TestReadHistoryFailure(t *testing.T) {
	failingGHOnPath(t)
	h, ok := readHistory("7", true, true)
	assert.False(t, ok)
	assert.Empty(t, h.Findings)
}

func TestPartialReviewNoteNil(t *testing.T) {
	assert.Empty(t, partialReviewNote(nil))
}

// captureStderr returns what f writes to os.Stderr.
func captureStderr(t *testing.T, f func()) string {
	t.Helper()
	return capture(t, &os.Stderr, f)
}

// capture returns what f writes to *file (os.Stdout or os.Stderr).
func capture(t *testing.T, file **os.File, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	require.NoError(t, err)
	old := *file
	*file = w
	defer func() { *file = old }()

	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	f()
	require.NoError(t, w.Close())
	return <-done
}

// usageLLM answers every call with usage, so a meter has something to
// count.
type usageLLM struct{ nopLLM }

func (usageLLM) Generate(context.Context, string, string) (llm.Response, error) {
	return llm.Response{Usage: &llm.Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000, TotalTokens: 2_000_000}}, nil
}

func TestWarnTruncated(t *testing.T) {
	got := captureStderr(t, func() { warnTruncated("review", "it may be missing findings") })
	assert.Equal(t, "bark: warning: the model reached its output limit, so the review was cut off; it may be missing findings\n", got)
}

type cacheUsageLLM struct {
	usages []*llm.Usage
	i      int
}

func (c *cacheUsageLLM) Generate(context.Context, string, string) (llm.Response, error) {
	u := c.usages[c.i]
	c.i++
	return llm.Response{Usage: u}, nil
}

func (c *cacheUsageLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	return nil, nil
}

func TestPrintUsage(t *testing.T) {
	assert.Empty(t, captureStderr(t, func() { printUsage(nil) }), "no meter, no output")

	pricing := &prices.Pricing{Price: prices.Price{Input: 1, Output: 2, CacheRead: 0.1, CacheWrite: 1.25}, Date: "2026-11-01"}
	meter := prices.NewMeter(usageLLM{}, pricing)
	assert.Empty(t, captureStderr(t, func() { printUsage(meter) }), "no calls, no output")

	_, err := meter.Generate(context.Background(), "s", "p")
	require.NoError(t, err)
	got := captureStderr(t, func() { printUsage(meter) })
	assert.Contains(t, got, "bark: cost $3.00 (prices from 2026-11-01)\n")
	assert.NotContains(t, got, "bark: cache:")

	cached := prices.NewMeter(&cacheUsageLLM{usages: []*llm.Usage{
		{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
		{InputTokens: 14_000, CachedInputTokens: 12_000, OutputTokens: 200},
	}}, pricing)
	_, _ = cached.Generate(context.Background(), "s", "p")
	cached.Mark("review")
	_, _ = cached.Generate(context.Background(), "s", "p")
	cached.Mark("check")

	both := captureStderr(t, func() { printUsage(cached) })
	lines := strings.Split(strings.TrimSuffix(both, "\n"), "\n")
	require.Len(t, lines, 2)
	assert.True(t, strings.HasPrefix(lines[0], "bark: cost "), "cost line comes first: %q", lines[0])
	assert.Equal(t, "bark: cache: review wrote 12,000; check read 12,000 of 14,000 input tokens", lines[1])

	unpricedCached := prices.NewMeter(&cacheUsageLLM{usages: []*llm.Usage{
		{InputTokens: 14_000, CachedInputTokens: 12_000},
	}}, nil)
	_, _ = unpricedCached.Generate(context.Background(), "s", "p")
	unpricedCached.Mark("commit")
	assert.Equal(t, "bark: cache: read 12,000 of 14,000 input tokens\n", captureStderr(t, func() { printUsage(unpricedCached) }))

	unpricedNoCache := prices.NewMeter(&cacheUsageLLM{usages: []*llm.Usage{
		{InputTokens: 10_000, OutputTokens: 200},
	}}, nil)
	_, _ = unpricedNoCache.Generate(context.Background(), "s", "p")
	assert.Empty(t, captureStderr(t, func() { printUsage(unpricedNoCache) }))
}

type delayedPlainLLM struct {
	delays []time.Duration
	usages []*llm.Usage
	errs   []error
	i      int
}

func (d *delayedPlainLLM) Generate(ctx context.Context, _, _ string) (llm.Response, error) {
	idx := d.i
	d.i++
	if idx < len(d.delays) && d.delays[idx] > 0 {
		select {
		case <-time.After(d.delays[idx]):
		case <-ctx.Done():
			return llm.Response{}, ctx.Err()
		}
	}

	var u *llm.Usage
	if idx < len(d.usages) {
		u = d.usages[idx]
	}
	if idx < len(d.errs) && d.errs[idx] != nil {
		return llm.Response{Usage: u}, d.errs[idx]
	}
	return llm.Response{Content: "ok", Usage: u}, nil
}

func (d *delayedPlainLLM) Stream(context.Context, string, string) (<-chan llm.Response, <-chan error) {
	return nil, nil
}

func TestPrintUsageTimeSummary(t *testing.T) {
	pricing := &prices.Pricing{
		Price: prices.Price{Input: 1, Output: 2, CacheRead: 0.1, CacheWrite: 1.25},
		Date:  "2026-11-01",
	}

	t.Run("priced review, check, and verdict rewrite prints cost, cache, and time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client := &delayedPlainLLM{
				delays: []time.Duration{
					8500 * time.Millisecond,
					4200 * time.Millisecond,
					1500 * time.Millisecond,
				},
				usages: []*llm.Usage{
					{InputTokens: 12_000, CacheWriteTokens: 12_000, OutputTokens: 500},
					{InputTokens: 14_000, CachedInputTokens: 12_000, OutputTokens: 200},
					{InputTokens: 800, OutputTokens: 40},
				},
			}
			meter := prices.NewMeter(client, pricing)

			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("review")
			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("check")
			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("verdict rewrite")

			got := captureStderr(t, func() { printUsage(meter) })
			assert.Contains(t, got, "bark: cost ")
			assert.Contains(t, got, "bark: cache: ")
			assert.Contains(t, got, "bark: time 14.2s: review 8.5s, check 4.2s, verdict rewrite 1.5s\n")
		})
	})

	t.Run("unpriced single call still prints time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client := &delayedPlainLLM{
				delays: []time.Duration{4200 * time.Millisecond},
				usages: []*llm.Usage{{InputTokens: 1_000, OutputTokens: 50}},
			}
			meter := prices.NewMeter(client, nil)

			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("commit")

			got := captureStderr(t, func() { printUsage(meter) })
			assert.Equal(t, "bark: time 4.2s\n", got)
		})
	})

	t.Run("timed-out check prints both review cost and failed check time", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			client := &delayedPlainLLM{
				delays: []time.Duration{5 * time.Second, 3 * time.Minute},
				usages: []*llm.Usage{{InputTokens: 10_000, OutputTokens: 1_000}, nil},
				errs:   []error{nil, context.DeadlineExceeded},
			}
			meter := prices.NewMeter(client, pricing)

			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("review")
			_, _ = meter.Generate(context.Background(), "s", "p")
			meter.Mark("check")

			got := captureStderr(t, func() { printUsage(meter) })
			assert.Contains(t, got, "bark: cost $0.0120 (prices from 2026-11-01)\n")
			assert.Contains(t, got, "bark: time 3m 5s: review 5.0s, check 3m 0s (failed)\n")
		})
	})
}

// isolateProvider clears every provider's credentials and points Bark's
// directories at a fresh temporary tree. It returns the cache directory.
func isolateProvider(t *testing.T) string {
	t.Helper()
	for _, key := range []string{"GEMINI_API_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "OPENROUTER_API_KEY", "OLLAMA_HOST", "VERTEXAI_PROJECT_ID", "VERTEXAI_LOCATION", "BARK_DEMO_MOCK"} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	t.Chdir(t.TempDir())
	return filepath.Join(root, "cache", "bark")
}

func TestNewMeteredClient(t *testing.T) {
	cfg := func() config.Config {
		return config.New("", config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"})
	}

	t.Run("no credentials", func(t *testing.T) {
		isolateProvider(t)
		_, err := newMeteredClient(cfg())
		assert.ErrorContains(t, err, "error creating LLM client")
	})

	t.Run("unpriced model is metered without pricing", func(t *testing.T) {
		isolateProvider(t)
		t.Setenv("GEMINI_API_KEY", "fake")
		meter, err := newMeteredClient(cfg())
		require.NoError(t, err)
		require.NotNil(t, meter)
		assert.Nil(t, meter.Pricing())
	})

	t.Run("priced model is metered", func(t *testing.T) {
		cache := isolateProvider(t)
		t.Setenv("GEMINI_API_KEY", "fake")
		require.NoError(t, prices.Save(filepath.Join(cache, prices.FileName), prices.File{
			Date:      "2026-11-01",
			Providers: map[string]map[string]prices.Price{"google": {"gemini-3.6-flash": {Input: 1, Output: 2}}},
		}))

		meter, err := newMeteredClient(cfg())
		require.NoError(t, err)
		require.NotNil(t, meter)
		assert.NotNil(t, meter.Pricing())
	})
}

// commitAndPRRuns are the runs that send one text prompt for a given diff.
var commitAndPRRuns = []struct {
	name string
	run  func(cfg config.Config, diff *string) error
}{
	{name: "commit", run: func(cfg config.Config, diff *string) error {
		return RunCommit(CommitOptions{Diff: diff, Config: cfg})
	}},
	{name: "pr", run: func(cfg config.Config, diff *string) error {
		return RunPR(PROptions{Diff: diff, Config: cfg})
	}},
}

// The timeout limits a commit message or PR description call: a model that
// never answers fails the run once the timeout passes, not after the
// 3-minute default.
func TestRunCommitAndPR_LLMTimeout(t *testing.T) {
	for _, tt := range commitAndPRRuns {
		t.Run(tt.name, func(t *testing.T) {
			isolateProvider(t)
			// An Ollama server that never answers.
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// The server only notices the client hanging up once the
				// body is read.
				_, _ = io.Copy(io.Discard, r.Body)
				<-r.Context().Done()
			}))
			t.Cleanup(srv.Close)
			t.Setenv("OLLAMA_HOST", srv.URL)

			cfg := config.New("", config.Data{LLMProvider: "ollama", LLMModel: "llama3", LLMTimeout: "200ms"})
			diff := "diff --git a/a.go b/a.go\n+x\n"
			start := time.Now()
			err := tt.run(cfg, &diff)
			require.Error(t, err)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Less(t, time.Since(start), 30*time.Second)
		})
	}
}

// Run from a subdirectory, commit and pr send the instructions in the .bark
// directory at the repository's root.
func TestRunCommitAndPR_InstructionsFromSubdirectory(t *testing.T) {
	for _, tt := range commitAndPRRuns {
		t.Run(tt.name, func(t *testing.T) {
			isolateProvider(t)

			// An Ollama server that notes the chat request and refuses it.
			bodies := make(chan string, 10)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/api/chat" {
					_, _ = io.WriteString(w, "{}")
					return
				}

				bodies <- string(body)
				http.Error(w, `{"error":"refused"}`, http.StatusBadRequest)
			}))
			t.Cleanup(srv.Close)
			t.Setenv("OLLAMA_HOST", srv.URL)

			chdirBelowBarkFile(t, tt.name+".md", "Repo rules for this.")

			cfg := config.New("", config.Data{LLMProvider: "ollama", LLMModel: "llama3"})
			diff := "diff --git a/a.go b/a.go\n+x\n"
			require.ErrorContains(t, tt.run(cfg, &diff), "refused")
			assert.Contains(t, <-bodies, "Repo rules for this.")
		})
	}
}

// Without a timeout set, a review and its check get 10 minutes each: a
// claude-sonnet-5-5 review of a large PR took over 5. A commit message or PR
// description is much shorter and keeps 3.
func TestDefaultLLMTimeouts(t *testing.T) {
	cfg := config.New("", config.Data{})
	assert.Equal(t, 10*time.Minute, cfg.GetLLMTimeout(config.DefaultLLMTimeout), "review and check")
	assert.Equal(t, 3*time.Minute, cfg.GetLLMTimeout(config.DefaultTextTimeout), "commit message and PR description")
}

func TestDryRun(t *testing.T) {
	const key = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789"
	system := "You are a reviewer.\n"
	promptText := "**Code to review:**\n+token := \"" + key + "\"\n"
	pricing := &prices.Pricing{Price: prices.Price{Rates: prices.Rates{Input: 1_000_000}}, Date: "2026-11-01"}

	var out, log strings.Builder
	dryRun(&out, &log, system, promptText, nil, "", true, pricing, "")

	assert.Equal(t, dryRunSystemHeading+"\nYou are a reviewer.\n\n"+dryRunPromptHeading+"\n**Code to review:**\n+token := \"[REDACTED:github-token]\"\n\n"+redact.Note+"\n", out.String(),
		"the prompts are shown masked, as they would be sent")
	assert.NotContains(t, out.String(), key)

	stderr := log.String()
	assert.Contains(t, stderr, "masked 1 secret(s)")
	assert.Contains(t, stderr, "no model call made")
	sentSystem, sentPrompt, _ := redact.Prompts(system, promptText)
	input := tokens.Estimate(len(sentSystem)) + tokens.Estimate(len(sentPrompt))
	require.Positive(t, input)
	assert.Contains(t, stderr, fmt.Sprintf("about %d input tokens", input), "the masked prompts are counted")
	assert.Contains(t, stderr, "that input would cost about "+prices.FormatUSD(float64(input))+" (prices from 2026-11-01)",
		"priced at $1 a token, the cost is the token count")
	assert.Contains(t, stderr, "the check's call aren't counted")
	assert.NotContains(t, stderr, "warning: Bark reviewed only")
	assert.NotContains(t, stderr, "over the 800-line cap")
}

func TestDryRunWithoutPricing(t *testing.T) {
	var out, log strings.Builder
	cut := &git.DiffCut{Files: 3, Kept: 1, Setting: "max_diff_tokens"}
	dryRun(&out, &log, "system", "prompt", cut, "2 enclosing declarations (130 lines) over the 800-line cap left out\n  b.go f: 100 lines, 3 changed\n  c.go g: 30 lines, 1 changed", false, nil, "no prices file; run bark prices to download one")

	stderr := log.String()
	assert.Contains(t, stderr, "bark: warning: "+cut.Summary())
	assert.Contains(t, stderr, "bark: dry run: 2 enclosing declarations (130 lines) over the 800-line cap left out\n  b.go f: 100 lines, 3 changed\n  c.go g: 30 lines, 1 changed\n")
	assert.Contains(t, stderr, "bark: dry run: no cost estimate: no prices file; run bark prices to download one")
	assert.NotContains(t, stderr, "would cost")
}

func TestDryRunPricing(t *testing.T) {
	cfg := func(data config.Data) config.Config {
		c := config.New("", data)
		require.NoError(t, c.OverrideProvider(""))
		return c
	}

	t.Run("priced without credentials", func(t *testing.T) {
		cache := isolateProvider(t)
		require.NoError(t, prices.Save(filepath.Join(cache, prices.FileName), prices.File{
			Date:      "2026-11-01",
			Providers: map[string]map[string]prices.Price{"google": {"gemini-3.6-flash": {Rates: prices.Rates{Input: 1}}}},
		}))
		pricing, why := dryRunPricing(cfg(config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"}), cache)
		require.NotNil(t, pricing, why)
		assert.Equal(t, "2026-11-01", pricing.Date)
	})

	t.Run("no prices file", func(t *testing.T) {
		cache := isolateProvider(t)
		pricing, why := dryRunPricing(cfg(config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash"}), cache)
		assert.Nil(t, pricing)
		assert.Contains(t, why, "bark prices")
	})

	t.Run("ollama", func(t *testing.T) {
		cache := isolateProvider(t)
		pricing, why := dryRunPricing(cfg(config.Data{LLMProvider: "ollama", LLMModel: "llama3"}), cache)
		assert.Nil(t, pricing)
		assert.Contains(t, why, "Ollama")
	})

	t.Run("openrouter", func(t *testing.T) {
		cache := isolateProvider(t)
		data := config.Data{LLMProvider: "openrouter", LLMModel: "qwen/qwen3-coder"}

		pricing, why := dryRunPricing(cfg(data), cache)
		assert.Nil(t, pricing)
		assert.Contains(t, why, "no prices file")

		require.NoError(t, prices.Save(filepath.Join(cache, prices.FileName), prices.File{
			Date:      "2026-12-21",
			Providers: map[string]map[string]prices.Price{"openrouter": {"qwen/qwen3-coder": {Rates: prices.Rates{Input: 0.3}}}},
		}))
		pricing, why = dryRunPricing(cfg(data), cache)
		require.NotNil(t, pricing, why)

		var out, log strings.Builder
		dryRun(&out, &log, "system", "prompt", nil, "", false, pricing, why)
		assert.Contains(t, log.String(), "(list prices from 2026-12-21; the host OpenRouter picks may charge a different price)")
	})

	t.Run("no model", func(t *testing.T) {
		cache := isolateProvider(t)
		pricing, why := dryRunPricing(cfg(config.Data{LLMProvider: "anthropic"}), cache)
		assert.Nil(t, pricing)
		assert.Contains(t, why, "bark config --model")
		assert.Contains(t, why, "anthropic", "names the provider that wants a model")
	})
}

// A dry run returns before the model client is made, so it works without
// credentials, and with --comment posts nothing.
func TestRunReviewDryRunMakesNoCall(t *testing.T) {
	isolateProvider(t)
	require.NoError(t, os.MkdirAll(".bark", 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(".bark", "reviewer.md"), []byte("You are a reviewer."), 0o644))
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n"
	cfg := config.New("", config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash", StructuredFindings: true})

	var err error
	var stderr string
	stdout := capture(t, &os.Stdout, func() {
		stderr = captureStderr(t, func() {
			err = RunReview(ReviewOptions{Diff: &diff, Config: cfg, SkipInstruction: true, DryRun: true})
		})
	})
	require.NoError(t, err, "no credentials are set, so any model client would fail")
	assert.Contains(t, stdout, dryRunSystemHeading)
	assert.Contains(t, stdout, dryRunPromptHeading)
	assert.Contains(t, stdout, "+b", "the diff is in the prompt")
	assert.Contains(t, stderr, "no model call made")
	assert.NotContains(t, stderr, "debug log")
}

// A change to only files Bark ignores (say, a release that only edits
// CHANGELOG.md) has nothing to review, which isn't an error: the review
// says so and succeeds. With no change at all it still fails.
func TestRunReviewIgnoredOnlyChange(t *testing.T) {
	isolateProvider(t)
	gitRun := func(args ...string) {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	gittest.IsolateConfig(t)

	gitRun("init", "-b", "main")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	require.NoError(t, os.WriteFile(".barkignore", []byte("CHANGELOG.md\n"), 0o644))
	gitRun("add", ".barkignore")
	gitRun("commit", "-m", "init")
	cfg := config.New("", config.Data{})

	err := RunReview(ReviewOptions{Config: cfg, SkipInstruction: true})
	assert.ErrorContains(t, err, "no uncommitted changes to review", "nothing changed")

	require.NoError(t, os.WriteFile("CHANGELOG.md", []byte("# 1.0\n"), 0o644))
	var stderr string
	stdout := capture(t, &os.Stdout, func() {
		stderr = captureStderr(t, func() {
			err = RunReview(ReviewOptions{Config: cfg, SkipInstruction: true})
		})
	})
	require.NoError(t, err)
	assert.Equal(t, "The uncommitted changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to review\n", stdout,
		"on stdout, as the review would be: the Action fails a review that prints nothing")
	assert.Empty(t, stderr)

	gitRun("add", "CHANGELOG.md")
	gitRun("commit", "-m", "release")
	stdout = capture(t, &os.Stdout, func() {
		err = RunReview(ReviewOptions{Config: cfg, SkipInstruction: true, Hash: "HEAD"})
	})
	require.NoError(t, err)
	assert.Equal(t, "Commit HEAD changes only files Bark ignores (CHANGELOG.md), so there's nothing to review\n", stdout)

	// With JSON output, stdout still holds a report, so a reader always
	// gets one when the review succeeds.
	stdout = capture(t, &os.Stdout, func() {
		stderr = captureStderr(t, func() {
			err = RunReview(ReviewOptions{Config: cfg, SkipInstruction: true, Hash: "HEAD", JSON: true})
		})
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"version":1,"findings":[],"checked":0,
		"note":"commit HEAD changes only files Bark ignores (CHANGELOG.md), so there's nothing to review"}`, stdout)
	assert.Contains(t, stderr, "nothing to review")
}

// A commit whose changes are all in files Bark ignores has no message to
// write, so it fails, but it must say the changes are ignored rather than
// that there are none.
func TestRunCommitIgnoredOnlyChange(t *testing.T) {
	isolateProvider(t)
	gitRun := func(args ...string) {
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, out)
	}
	gittest.IsolateConfig(t)

	gitRun("init", "-b", "main")
	gitRun("config", "user.name", "Test")
	gitRun("config", "user.email", "test@example.com")
	require.NoError(t, os.WriteFile(".barkignore", []byte("CHANGELOG.md\n"), 0o644))
	gitRun("add", ".barkignore")
	gitRun("commit", "-m", "init")
	cfg := config.New("", config.Data{})

	err := RunCommit(CommitOptions{Config: cfg, All: true})
	assert.EqualError(t, err, "no changes to generate a commit message for", "nothing changed")

	require.NoError(t, os.WriteFile("CHANGELOG.md", []byte("# 1.0\n"), 0o644))
	err = RunCommit(CommitOptions{Config: cfg, All: true})
	assert.EqualError(t, err, "the uncommitted changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to write a commit message for")

	err = RunCommit(CommitOptions{Config: cfg})
	assert.EqualError(t, err, "no changes to generate a commit message for", "nothing is staged")

	gitRun("add", "CHANGELOG.md")
	err = RunCommit(CommitOptions{Config: cfg})
	assert.EqualError(t, err, "the staged changes touch only files Bark ignores (CHANGELOG.md), so there's nothing to write a commit message for")
}

func TestIgnoredOnlyNote(t *testing.T) {
	files := []string{"CHANGELOG.md"}
	tests := []struct {
		name string
		opts ReviewOptions
		r    git.ReviewDiff
		want string
	}{
		{
			name: "pull request", opts: ReviewOptions{PR: "179"}, r: git.ReviewDiff{Ignored: files},
			want: "pull request #179 changes only files Bark ignores (CHANGELOG.md)",
		},
		{
			name: "branch", opts: ReviewOptions{Branch: "main"}, r: git.ReviewDiff{Ignored: files},
			want: "the commits since main change only files Bark ignores (CHANGELOG.md)",
		},
		{
			name: "staged", opts: ReviewOptions{Staged: true}, r: git.ReviewDiff{Ignored: files},
			want: "the staged changes touch only files Bark ignores (CHANGELOG.md)",
		},
		{
			name: "many files", opts: ReviewOptions{Hash: "abc123"}, r: git.ReviewDiff{Ignored: []string{"a.lock", "b.lock", "c.lock", "d.lock", "e.lock"}},
			want: "commit abc123 changes only files Bark ignores (a.lock, b.lock, c.lock and 2 more)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, "bark: "+tt.want+", so there's nothing to review", ignoredOnlyNote(tt.opts, tt.r))
		})
	}
}

// An empty diff says why for its source, so a branch diff with only
// uncommitted work doesn't fail with a bare "no diff content available".
func TestEmptyDiffError(t *testing.T) {
	stdin := ""
	tests := []struct {
		name string
		opts ReviewOptions
		r    git.ReviewDiff
		want []string
	}{
		{name: "stdin", opts: ReviewOptions{Diff: &stdin}, want: []string{"the diff from stdin is empty"}},
		{
			name: "branch without commits", opts: ReviewOptions{Branch: "main"},
			want: []string{"HEAD has no commits that main doesn't", "uncommitted changes aren't part of a branch diff", "--changes"},
		},
		{
			name: "branch with commits", opts: ReviewOptions{Branch: "main"}, r: git.ReviewDiff{Commits: []git.Commit{{}}},
			want: []string{"the commits since main change no file Bark reviews", ".barkignore"},
		},
		{name: "commit", opts: ReviewOptions{Hash: "abc123"}, want: []string{"commit abc123 changes no file Bark reviews", ".barkignore"}},
		{name: "pull request", opts: ReviewOptions{PR: "42"}, want: []string{"pull request #42 changes no file Bark reviews", ".barkignore"}},
		{name: "staged", opts: ReviewOptions{Staged: true}, want: []string{"no staged changes to review", "--changes"}},
		{name: "working tree", opts: ReviewOptions{All: true}, want: []string{"no uncommitted changes to review", "--branch"}},
		{name: "default source", want: []string{"no uncommitted changes to review"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := emptyDiffError(tt.opts, tt.r)
			require.Error(t, err)
			for _, want := range tt.want {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// JSON is one object on stdout, so it can't be streamed, and a dry run
// prints prompts instead of a review.
func TestRunReviewJSONConflicts(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n"
	cfg := config.New("", config.Data{})

	err := RunReview(ReviewOptions{Diff: &diff, Config: cfg, JSON: true, Stream: true})
	assert.ErrorContains(t, err, "can't be streamed")

	err = RunReview(ReviewOptions{Diff: &diff, Config: cfg, JSON: true, DryRun: true})
	assert.ErrorContains(t, err, "dry run")
}

// Listing library modules prints module versions, not a review: none of
// a review's outputs go with it.
func TestRunReviewLibraryModulesConflicts(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n"
	cfg := config.New("", config.Data{})
	for _, opts := range []ReviewOptions{
		{Comment: true, PR: "1"},
		{DryRun: true},
		{JSON: true},
		{Stream: true},
	} {
		opts.Diff, opts.Config, opts.LibraryModules = &diff, cfg, true

		assert.ErrorIs(t, RunReview(opts), ErrLibraryModulesAlone)
	}
}

// The report is one line of JSON, with how much of a cut diff was
// reviewed.
func TestWriteReport(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	events := findings.Parse(structuredOutput)
	writeReport(&out, findings.NewReport(events, 1), &git.DiffCut{Files: 3, Kept: 2, Setting: "max_diff_tokens", Dropped: []string{"c.md"}})

	got := out.String()
	assert.Equal(t, 1, strings.Count(got, "\n"))
	assert.True(t, strings.HasSuffix(got, "}\n"))
	assert.JSONEq(t, `{"version":1,"findings":[{"file":"a.go","line":2,"severity":"high","category":"bug","title":"Nil map","body":"m is nil.",
		"remark":"Illogical.","setAside":false}],"verdict":"Fix the map.","checked":1,
		"partial":"Bark reviewed only 2 of 3 changed files: the diff was cut to fit max_diff_tokens, code first and tests, docs, fixtures and generated files last. Left out: `+"`c.md`"+`."}`, got)
}

// Code in a report reads as written, not with <, > and & escaped.
func TestWriteReportKeepsCode(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	f := findings.Finding{File: "a.go", Severity: findings.Low, Title: "Recv", Suggestion: "if v := <-ch; v > 0 && ok {"}
	writeReport(&out, findings.NewReport([]findings.Event{{Finding: &f}}, 0), nil)
	assert.Contains(t, out.String(), `"suggestion":"if v := <-ch; v > 0 && ok {"`)
}

// A review with nothing to review still checks Bark's settings, for the
// fail_on gate and for earlier approvals, except in a dry run, which
// changes nothing on GitHub and fails nothing.
func TestConcludeNothing(t *testing.T) {
	t.Parallel()

	why := "the pull request changes .barkignore, which Bark reads from the pull request's own checkout to decide how to review it; a person needs to approve it"
	tests := []struct {
		name         string
		dryRun       bool
		wantWithdraw bool
		wantErr      bool
	}{
		{name: "review", wantWithdraw: true, wantErr: true},
		{name: "dry run", dryRun: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			settings := &settingsCheck{timeout: time.Second, list: func(context.Context) ([]string, error) {
				return []string{".barkignore"}, nil
			}}
			withdrew := false
			withdraw := func(_ context.Context, got []prreview.Approval, _, _ string) (int, error) {
				withdrew = true
				return len(got), nil
			}
			opts := ReviewOptions{PR: "42", Comment: true, Approve: true, DryRun: tt.dryRun}
			var w strings.Builder
			err := concludeNothing(&w, opts, settings, []prreview.Approval{{ID: 1, Commit: "aaaaaaa1"}}, "ccccccc3", withdraw,
				findings.High, func() string { return settingsGate(true, settings) })
			assert.Equal(t, tt.wantWithdraw, withdrew)
			if !tt.wantErr {
				require.NoError(t, err)
				assert.Empty(t, w.String())
				return
			}
			var failErr *FailOnError
			require.ErrorAs(t, err, &failErr)
			assert.Equal(t, why, failErr.Settings)
		})
	}
}

// A pull request review reads Bark's earlier reviews when it needs them:
// to review only what's new, to set repeats aside, or to withdraw earlier
// approvals, which a --full review without the check needs too.
func TestNeedsHistory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name                  string
		opts                  ReviewOptions
		checking, incremental bool
		want                  bool
	}{
		{name: "incremental", opts: ReviewOptions{PR: "42"}, incremental: true, want: true},
		{name: "checking", opts: ReviewOptions{PR: "42"}, checking: true, want: true},
		{name: "full, approving", opts: ReviewOptions{PR: "42", Comment: true, Approve: true, Full: true}, want: true},
		{name: "full, not approving", opts: ReviewOptions{PR: "42", Comment: true, Full: true}},
		{name: "not a pull request", opts: ReviewOptions{Comment: true, Approve: true}, checking: true, incremental: true},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, needsHistory(tt.opts, tt.checking, tt.incremental), tt.name)
	}
}

// The reasoning is asked for only for the BARK_DEBUG log and goes there
// alone: plain output, which may be posted, never shows it.
func TestReviewReasoningGoesToTheDebugLogOnly(t *testing.T) {
	client := fakeLLM{output: structuredOutput, chunkSize: 7, reasoning: "Reading the diff."}

	for _, debug := range []bool{false, true} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("debug %v, stream %v", debug, stream), func(t *testing.T) {
				t.Setenv(debuglog.EnvVar, strconv.FormatBool(debug))
				dir := t.TempDir()
				log, err := debuglog.Start(dir, "review", debuglog.Meta{})
				require.NoError(t, err)

				var out strings.Builder
				var raw string
				if stream {
					raw, _, err = streamResponse(context.Background(), client, "", "", &out, true, "", log)
				} else {
					raw, _, err = fullResponse(context.Background(), client, "", "", log)
				}
				require.NoError(t, err)
				finishReview(&out, raw, false, stream, true, "", nil, nil)
				assert.Equal(t, renderedReview, out.String())
				assert.Equal(t, structuredOutput, raw)

				if !debug {
					assert.NoDirExists(t, filepath.Join(dir, "logs"))
					return
				}
				content, err := os.ReadFile(log.Path())
				require.NoError(t, err)
				assert.Contains(t, string(content), "===== reasoning (summary) =====\nReading the diff.\n")
			})
		}
	}
}

// --skip-instruction leaves out .bark/review.md and the TUI's question, not
// the instructions given with -i.
func TestRunReviewSkipInstructionKeepsGiven(t *testing.T) {
	isolateProvider(t)
	writeFile(t, filepath.Join(".bark", "reviewer.md"), "You are a reviewer.")
	writeFile(t, filepath.Join(".bark", "review.md"), "Repo instructions.")
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n"

	var err error
	stdout := capture(t, &os.Stdout, func() {
		captureStderr(t, func() {
			err = RunReview(ReviewOptions{
				Diff:            &diff,
				Config:          config.New("", config.Data{}),
				Instructions:    []string{"Given instructions."},
				SkipInstruction: true,
				DryRun:          true,
			})
		})
	})
	require.NoError(t, err)
	assert.Contains(t, stdout, "Given instructions.")
	assert.NotContains(t, stdout, "Repo instructions.")
}

// limitDiff changes n lines in each of files, as `git diff` prints it.
func limitDiff(n int, files ...string) string {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -0,0 +1,%[2]d @@\n", f, n)
		b.WriteString(strings.Repeat("+// a line of code\n", n))
	}
	return b.String()
}

// dryRunReview runs a dry run of a structured review and returns what it
// printed.
func dryRunReview(t *testing.T, data config.Data, opts ReviewOptions) (stdout, stderr string, err error) {
	t.Helper()
	data.LLMProvider, data.LLMModel, data.StructuredFindings = "gemini", "gemini-3.6-flash", true
	opts.Config = config.New("", data)
	opts.SkipInstruction, opts.DryRun = true, true
	stderr = captureStderr(t, func() {
		stdout = capture(t, &os.Stdout, func() { err = RunReview(opts) })
	})
	return stdout, stderr, err
}

var inputTokens = regexp.MustCompile(`would send about (\d+) input tokens \(system prompt (\d+)`)

func dryRunTokens(t *testing.T, stderr string) (input, system int) {
	t.Helper()
	m := inputTokens.FindStringSubmatch(stderr)
	require.NotNil(t, m, stderr)
	input, _ = strconv.Atoi(m[1])
	system, _ = strconv.Atoi(m[2])
	return input, system
}

// max_prompt_tokens covers all a review sends: the system prompt, the
// commits, the context and the diff with its line numbers.
func TestRunReviewMaxPromptTokens(t *testing.T) {
	gitRun := promptRepo(t)
	writeFile(t, filepath.Join(".bark", "reviewer.md"), "You are a reviewer.")
	body := strings.Repeat("\tcall()\n", 150)
	writeFile(t, "a.go", "package a\n\nfunc a() {\n"+body+"\told()\n}\n")
	gitRun("add", ".")
	gitRun("commit", "-m", "base")
	gitRun("checkout", "-b", "feature")
	writeFile(t, "a.go", "package a\n\nfunc a() {\n"+body+"\tchanged()\n}\n")
	writeFile(t, "b.go", "package a\n"+strings.Repeat("// a line of code\n", 400))
	gitRun("add", ".")
	// Old enough that its age reads the same in every dry run below.
	t.Setenv("GIT_COMMITTER_DATE", "2020-01-01T00:00:00Z")
	gitRun("commit", "-m", "feature", "--date", "2020-01-01T00:00:00Z")

	opts := ReviewOptions{Branch: "main"}
	enriched := config.Data{ContextEnrichment: true}

	stdout, stderr, err := dryRunReview(t, enriched, opts)
	require.NoError(t, err)
	assert.Contains(t, stdout, "## Enclosing Code Context")
	full, system := dryRunTokens(t, stderr)

	// Room for everything changes nothing.
	enriched.MaxPromptTokens = uint32(full + 10)
	same, _, err := dryRunReview(t, enriched, opts)
	require.NoError(t, err)
	assert.Equal(t, stdout, same)

	enriched.MaxPromptTokens = uint32(system + 1500)
	stdout, stderr, err = dryRunReview(t, enriched, opts)
	require.NoError(t, err)
	input, _ := dryRunTokens(t, stderr)
	assert.LessOrEqual(t, input, system+1500)
	assert.Contains(t, stdout, "+\tchanged()")
	assert.Contains(t, stderr, "the diff was cut to fit max_prompt_tokens")
	assert.Contains(t, stderr, "`b.go` in part")

	// The context gives way when the diff needs less than its share.
	writeFile(t, "b.go", "package a\n// one line\n")
	gitRun("add", ".")
	gitRun("commit", "--amend", "--no-edit", "--date", "2020-01-01T00:00:00Z")
	_, stderr, err = dryRunReview(t, enriched, opts)
	require.NoError(t, err)
	full, _ = dryRunTokens(t, stderr)
	enriched.MaxPromptTokens = uint32(full - 100)
	stdout, stderr, err = dryRunReview(t, enriched, opts)
	require.NoError(t, err)
	assert.NotContains(t, stdout, "## Enclosing Code Context")
	assert.NotContains(t, stderr, "the diff was cut")
	assert.Contains(t, stderr, "left out to fit max_prompt_tokens: 1 of 1 enclosing declarations")
}

// With no room for the diff, the review stops before the paid call.
func TestRunReviewMaxPromptTokensNoRoom(t *testing.T) {
	isolateProvider(t)
	writeFile(t, filepath.Join(".bark", "reviewer.md"), "You are a reviewer.")
	diff := limitDiff(5, "a.go")
	cfg := config.New("", config.Data{LLMProvider: "gemini", LLMModel: "gemini-3.6-flash", MaxPromptTokens: 20})

	// Without credentials, making the client would fail with another error.
	err := RunReview(ReviewOptions{Diff: &diff, Config: cfg, SkipInstruction: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "max_prompt_tokens (20) leaves no room for the diff")
}

// A piped diff obeys both limits, and as it has no stat, a cut one lists its
// files.
func TestRunReviewLimitsPipedDiff(t *testing.T) {
	isolateProvider(t)
	writeFile(t, filepath.Join(".bark", "reviewer.md"), "You are a reviewer.")
	key := "AKIA" + "IOSFODNN7EXAMPLE"
	diff := limitDiff(5, "a.go") + limitDiff(400, "b.go") + "+const key = \"" + key + "\"\n"
	diff = strings.Replace(diff, "+1,400", "+1,401", 1)

	stdout, stderr, err := dryRunReview(t, config.Data{}, ReviewOptions{Diff: &diff})
	require.NoError(t, err)
	assert.NotContains(t, stdout, "## Files Changed")
	full, _ := dryRunTokens(t, stderr)

	for _, tt := range []struct {
		setting string
		data    config.Data
	}{
		{setting: "max_diff_tokens", data: config.Data{MaxDiffTokens: 1000}},
		{setting: "max_prompt_tokens", data: config.Data{MaxPromptTokens: uint32(full - 1000)}},
	} {
		t.Run(tt.setting, func(t *testing.T) {
			stdout, stderr, err := dryRunReview(t, tt.data, ReviewOptions{Diff: &diff})
			require.NoError(t, err)
			input, _ := dryRunTokens(t, stderr)
			assert.LessOrEqual(t, input, full-1000)
			assert.Contains(t, stdout, "... (truncated)")
			assert.Contains(t, stdout, "## Files Changed")
			assert.Contains(t, stdout, "2 files changed, 406 insertions(+)")
			assert.Contains(t, stderr, "cut to fit "+tt.setting)
			assert.Contains(t, stderr, "the part of the diff left out adds 1 secret(s)")
			assert.NotContains(t, stdout+stderr, key)
		})
	}
}

// max_prompt_tokens covers a PR description's prompt whatever its source.
// Without it, the prompt is as it always was.
func TestRunPRMaxPromptTokens(t *testing.T) {
	const reply = `{"message":{"role":"assistant","content":"A description."},"done":true}` + "\n"
	body := strings.Repeat("// a line of code\n", 400)
	piped := limitDiff(400, "a.go")

	setup := func(t *testing.T) *string {
		t.Helper()
		gitRun := promptRepo(t)
		gitRun("checkout", "-b", "feature")
		writeFile(t, "a.go", "package a\n"+body)
		writeFile(t, "b.go", "package b\n")
		gitRun("add", ".")
		gitRun("commit", "-m", "feat: a feature")

		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, "pr.diff"), []byte(piped), 0o644))
		script := "#!/bin/bash\ncase \"$2\" in\ndiff) echo \"$(<\"" + filepath.Join(bin, "pr.diff") + "\")\" ;;\n" +
			`view) echo '{"number":7,"title":"A title","body":"","headRefOid":"","commits":[{"messageHeadline":"feat: a feature"}]}' ;;` +
			"\n*) exit 1 ;;\nesac\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		var sent string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if raw, _ := io.ReadAll(r.Body); r.URL.Path == "/api/chat" {
				sent = string(raw)
			}
			_, _ = io.WriteString(w, reply)
		}))
		t.Cleanup(srv.Close)
		t.Setenv("OLLAMA_HOST", srv.URL)
		return &sent
	}

	for _, tt := range []struct {
		name, start string
		opts        PROptions
	}{
		{name: "branch", start: "Branch: feature", opts: PROptions{Branch: "main"}},
		{name: "pull request", start: "PR #7: A title", opts: PROptions{PR: "7"}},
		{name: "piped", start: "diff --git", opts: PROptions{Diff: &piped}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sent := setup(t)
			run := func(maxTokens uint32) (system, content, stderr string, err error) {
				*sent = ""
				opts := tt.opts
				opts.Instructions = []string{"Describe the change."}
				opts.Config = config.New("", config.Data{LLMProvider: "ollama", LLMModel: "llama3", MaxPromptTokens: maxTokens})
				stderr = captureStderr(t, func() {
					capture(t, &os.Stdout, func() { err = RunPR(opts) })
				})
				if *sent == "" {
					return "", "", stderr, err
				}
				var req struct {
					Messages []struct{ Role, Content string }
				}
				require.NoError(t, json.Unmarshal([]byte(*sent), &req))
				require.Len(t, req.Messages, 2)
				return req.Messages[0].Content, req.Messages[1].Content, stderr, err
			}

			_, content, stderr, err := run(0)
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(content, tt.start), content[:min(80, len(content))])
			assert.NotContains(t, content, "Files changed:\n")
			assert.NotContains(t, stderr, "described only")

			system, content, stderr, err := run(1500)
			require.NoError(t, err)
			assert.LessOrEqual(t, len(system)+len(content), tokens.Bytes(1500))
			assert.Greater(t, len(system)+len(content), tokens.Bytes(1400))
			assert.Contains(t, content, "... (truncated)")
			assert.Contains(t, content, "Files changed:\n")
			assert.Contains(t, stderr, "Bark described only")
			assert.Contains(t, stderr, "cut to fit max_prompt_tokens")

			_, content, _, err = run(20)
			require.ErrorContains(t, err, "max_prompt_tokens (20) leaves no room for the diff")
			assert.Empty(t, content, "no call was made")
		})
	}
}
