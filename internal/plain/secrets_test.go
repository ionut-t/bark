package plain

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var secretDiff = "diff --git a/aws.go b/aws.go\n" +
	"--- a/aws.go\n" +
	"+++ b/aws.go\n" +
	"@@ -1,1 +1,2 @@\n" +
	" package aws\n" +
	"+const key = \"" + "AKIA" + "IOSFODNN7EXAMPLE" + "\"\n"

// secretFileAt reads aws.go as every earlier commit has it: secretDiff's key
// is on lines 2 and 3, and another one on line 4.
func secretFileAt(_, path string) ([]byte, error) {
	if path != "aws.go" {
		return nil, errors.New("no such file")
	}

	return []byte("package aws\n" +
		"const key = \"" + "AKIA" + "IOSFODNN7EXAMPLE" + "\"\n" +
		"const same = \"" + "AKIA" + "IOSFODNN7EXAMPLE" + "\"\n" +
		"const other = \"" + otherAWSKey + "\"\n"), nil
}

const otherAWSKey = "AKIA" + "Z7VRSQTN5WYMP3KD"

const secretTitle = "Hard-coded secret (aws-access-key-id)"

func TestSecretFindings(t *testing.T) {
	t.Parallel()

	events := secretFindings(io.Discard, secretDiff, nil, nil)
	require.Len(t, events, 1)
	f := events[0].Finding
	require.NotNil(t, f)
	assert.Equal(t, "aws.go", f.File)
	assert.Equal(t, 2, f.Line)
	assert.Equal(t, findings.Critical, f.Severity)
	assert.Equal(t, "security", f.Category)
	assert.Equal(t, secretTitle, f.Title)
	assert.Contains(t, f.Body, "rotate")
	assert.NotContains(t, f.Body, "IOSFODNN7EXAMPLE")
	assert.Empty(t, f.Suggestion)

	assert.Nil(t, secretFindings(io.Discard, "+++ b/a.go\n@@ -1 +1 @@\n-x := 1\n+x := 2\n", nil, nil))
}

// On a pull request, a secret Bark reported before isn't posted again but
// still counts; one dismissed there (a 👎 on a test fixture, say) is set
// aside.
func TestSecretFindingsRaisedBefore(t *testing.T) {
	t.Parallel()

	raised := secretFindings(io.Discard, secretDiff, []findings.Finding{{File: "aws.go", Line: 3, Title: secretTitle}}, secretFileAt)
	require.Len(t, raised, 1)
	assert.Equal(t, secretTitle+" (`aws.go:3`)", raised[0].Finding.RaisedBefore)
	require.NotNil(t, raised[0].Finding.Repeats)
	assert.Equal(t, 3, raised[0].Finding.Repeats.Line)
	assert.Empty(t, raised[0].Finding.Dismissed)
	assert.Len(t, findings.Blocking(raised, findings.Critical), 1)

	dismissed := secretFindings(io.Discard, secretDiff, []findings.Finding{{File: "aws.go", Line: 2, Title: strings.ToLower(secretTitle), Dismissed: "👎"}}, secretFileAt)
	require.Len(t, dismissed, 1)
	assert.Equal(t, strings.ToLower(secretTitle)+" (`aws.go:2`)", dismissed[0].Finding.Dismissed)
	assert.Empty(t, findings.Blocking(dismissed, findings.Low))

	other := secretFindings(io.Discard, secretDiff, []findings.Finding{{File: "other.go", Line: 2, Title: secretTitle}}, secretFileAt)
	assert.Empty(t, other[0].Finding.RaisedBefore)
}

// A secret back after Bark resolved its thread as fixed is a regression, so
// it's posted again; after that it repeats the newer point.
func TestSecretFindingsAfterFix(t *testing.T) {
	t.Parallel()

	fixed := findings.Finding{
		File:  "aws.go",
		Line:  3,
		Title: secretTitle,
		Fixed: true,
	}
	again := findings.Finding{File: "aws.go", Line: 2, Title: secretTitle}
	dismissed := findings.Finding{
		File:      "aws.go",
		Line:      2,
		Title:     secretTitle,
		Dismissed: "👎",
		Fixed:     true,
	}

	tests := []struct {
		name          string
		prior         []findings.Finding
		wantRaised    string
		wantDismissed string
	}{
		{
			name:  "fixed",
			prior: []findings.Finding{fixed},
		},
		{
			name:       "fixed, then raised again",
			prior:      []findings.Finding{fixed, again},
			wantRaised: secretTitle + " (`aws.go:2`)",
		},
		{
			name:       "another copy fixed later",
			prior:      []findings.Finding{again, fixed},
			wantRaised: secretTitle + " (`aws.go:2`)",
		},
		{
			name:          "dismissed too",
			prior:         []findings.Finding{dismissed},
			wantDismissed: secretTitle + " (`aws.go:2`)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			events := secretFindings(io.Discard, secretDiff, tt.prior, secretFileAt)

			require.Len(t, events, 1)
			f := events[0].Finding
			assert.Equal(t, tt.wantRaised, f.RaisedBefore)
			assert.Equal(t, tt.wantRaised != "", f.Repeats != nil)
			assert.Equal(t, tt.wantDismissed, f.Dismissed)
		})
	}
}

// A dismissal, or a point raised before, is about one secret: another of the
// same kind in the file is a new finding, wherever it is.
func TestSecretFindingsOfTheSameKind(t *testing.T) {
	t.Parallel()

	const key = "AKIA" + "IOSFODNN7EXAMPLE"
	point := func(line int, change func(*findings.Finding)) findings.Finding {
		f := findings.Finding{File: "aws.go", Line: line, Title: secretTitle, Commit: "c1"}
		if change != nil {
			change(&f)
		}
		return f
	}
	dismiss := func(f *findings.Finding) { f.Dismissed = "👎 from o" }
	doubt := func(f *findings.Finding) { f.Doubt = findings.DoubtedEarlier }
	unreadable := func(string, string) ([]byte, error) { return nil, errors.New("commit is gone") }

	tests := []struct {
		name          string
		line          string
		prior         []findings.Finding
		fileAt        func(commit, path string) ([]byte, error)
		wantRaised    string
		wantDismissed string
		wantWarning   string
	}{
		{
			name:  "another secret was dismissed",
			line:  otherAWSKey,
			prior: []findings.Finding{point(2, dismiss)},
		},
		{
			name:  "another secret was raised",
			line:  otherAWSKey,
			prior: []findings.Finding{point(2, nil)},
		},
		{
			name:          "the dismissed secret moved",
			line:          key,
			prior:         []findings.Finding{point(2, dismiss)},
			wantDismissed: secretTitle + " (`aws.go:2`)",
		},
		{
			name:       "one was dismissed, this one only raised",
			line:       otherAWSKey,
			prior:      []findings.Finding{point(2, dismiss), point(4, nil)},
			wantRaised: secretTitle + " (`aws.go:4`)",
		},
		{
			name:  "a new secret beside the dismissed one",
			line:  key + " " + otherAWSKey,
			prior: []findings.Finding{point(2, dismiss)},
		},
		{
			name:          "both on the line were dismissed",
			line:          key + " " + otherAWSKey,
			prior:         []findings.Finding{point(2, dismiss), point(4, dismiss)},
			wantDismissed: secretTitle + " (`aws.go:2`)",
		},
		{
			name:  "both on the line were raised, each on its own",
			line:  key + " " + otherAWSKey,
			prior: []findings.Finding{point(2, nil), point(4, nil)},
		},
		{
			name:  "one on the line was raised, the other dismissed",
			line:  key + " " + otherAWSKey,
			prior: []findings.Finding{point(2, nil), point(4, dismiss)},
		},
		{
			name:  "only doubted",
			line:  key,
			prior: []findings.Finding{point(2, doubt)},
		},
		{
			name:        "the dismissed point's file can't be read",
			line:        key,
			prior:       []findings.Finding{point(2, dismiss)},
			fileAt:      unreadable,
			wantWarning: "commit is gone",
		},
		{
			name:        "the raised point's file can't be read",
			line:        key,
			prior:       []findings.Finding{point(2, nil)},
			fileAt:      unreadable,
			wantWarning: "commit is gone",
		},
		{
			name: "raised again since the point that can't be read",
			line: key,
			prior: []findings.Finding{
				point(2, func(f *findings.Finding) { f.Commit = "gone" }),
				point(3, nil),
			},
			fileAt: func(commit, path string) ([]byte, error) {
				if commit == "gone" {
					return unreadable(commit, path)
				}
				return secretFileAt(commit, path)
			},
			wantRaised: secretTitle + " (`aws.go:3`)",
		},
		{
			name:        "no secret on the dismissed point's line",
			line:        key,
			prior:       []findings.Finding{point(1, dismiss)},
			wantWarning: "no such secret on line 1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			fileAt := tt.fileAt
			if fileAt == nil {
				fileAt = secretFileAt
			}
			diff := "+++ b/aws.go\n@@ -199,0 +200,1 @@\n+const k = \"" + tt.line + "\"\n"

			var w strings.Builder
			events := secretFindings(&w, diff, tt.prior, fileAt)

			require.Len(t, events, 1)
			f := events[0].Finding
			assert.Equal(t, tt.wantRaised, f.RaisedBefore)
			assert.Equal(t, tt.wantDismissed, f.Dismissed)
			assert.NotContains(t, w.String(), key)
			if tt.wantWarning == "" {
				assert.Empty(t, w.String())
			} else {
				assert.Contains(t, w.String(), tt.wantWarning)
			}
		})
	}
}

// Secret findings come first in the review, and aren't sent to the check.
func TestFinishReviewWithSecrets(t *testing.T) {
	t.Parallel()

	secrets := secretFindings(io.Discard, secretDiff, nil, nil)
	var checked []findings.Event
	checkFn := func(events []findings.Event) ([]findings.Event, int) {
		checked = events
		return events, 0
	}

	var out strings.Builder
	events := finishReview(&out, structuredOutput, false, false, true, "", checkFn, secrets)

	for _, e := range checked {
		if e.Finding != nil {
			assert.NotEqual(t, secretTitle, e.Finding.Title, "the check was sent a secret finding")
		}
	}
	require.NotEmpty(t, events)
	require.NotNil(t, events[0].Finding)
	assert.Equal(t, secretTitle, events[0].Finding.Title)
	assert.True(t, strings.HasPrefix(out.String(), "### [CRITICAL · security] "+secretTitle), out.String())
	assert.Len(t, findings.Blocking(events, findings.Critical), 1)

	// Without the check, they're still added.
	var plainOut strings.Builder
	events = finishReview(&plainOut, structuredOutput, false, false, true, "", nil, secrets)
	assert.Equal(t, secretTitle, events[0].Finding.Title)
}

// A streamed review has shown the secret findings already; the check's
// summary after it is about what the check did, so a secret raised before
// on the pull request isn't listed there as if the check had found it.
func TestFinishReviewStreamedCheckReportLeavesOutSecrets(t *testing.T) {
	t.Parallel()

	secrets := secretFindings(io.Discard, secretDiff, []findings.Finding{{File: "aws.go", Line: 2, Title: secretTitle}}, secretFileAt)
	require.NotEmpty(t, secrets[0].Finding.RaisedBefore)
	keep := func(events []findings.Event) ([]findings.Event, int) { return events, 1 }

	var out strings.Builder
	events := finishReview(&out, structuredOutput, false, true, true, "", keep, secrets)

	assert.Equal(t, "## Bark's check\n\nA second pass checked 1 finding against the code and kept it.\n\n", out.String())
	assert.Equal(t, secretTitle, events[0].Finding.Title, "the secret is still a finding")
}

// The diff limit is for what the model reads: a secret in the part it cuts
// is still a finding, so it fails --fail-on.
func TestRunReviewFindsSecretsPastTheDiffLimit(t *testing.T) {
	const key = "AKIA" + "IOSFODNN7EXAMPLE"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "z.go") && strings.Contains(string(body), "const key") {
			t.Error("the model was sent the part past the limit")
		}
		_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"{\"type\":\"verdict\",\"text\":\"Fine.\"}"},"done":true}`+"\n")
	}))
	t.Cleanup(srv.Close)

	tests := []struct {
		name       string
		limit      config.Data
		opts       ReviewOptions
		structured bool
	}{
		{name: "changes, token limit", limit: config.Data{MaxDiffTokens: 100}, structured: true},
		{name: "changes, line limit", limit: config.Data{MaxDiffLines: 20}, structured: true},
		{name: "staged", limit: config.Data{MaxDiffTokens: 100}, opts: ReviewOptions{Staged: true}, structured: true},
		{name: "commit", limit: config.Data{MaxDiffTokens: 100}, opts: ReviewOptions{Hash: "HEAD"}, structured: true},
		{name: "branch", limit: config.Data{MaxDiffTokens: 100}, opts: ReviewOptions{Branch: "main"}, structured: true},
		{name: "unstructured", limit: config.Data{MaxDiffTokens: 100}},
		{name: "dry run", limit: config.Data{MaxDiffTokens: 100}, opts: ReviewOptions{DryRun: true}, structured: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gitRun := promptRepo(t)
			t.Setenv("OLLAMA_HOST", srv.URL)
			writeFile(t, filepath.Join(".bark", "reviewer.md"), "You are a reviewer.")
			gitRun("add", ".")
			gitRun("commit", "-m", "reviewer")
			gitRun("checkout", "-b", "feature")
			writeFile(t, "a.go", "package a\n"+strings.Repeat("// a line of code\n", 200))
			// Too long to fit after a.go, or it would be kept whole.
			writeFile(t, "z.go", "package a\n\nconst key = \""+key+"\"\n"+strings.Repeat("// a line of code\n", 200))
			gitRun("add", ".")
			if tt.opts.Hash != "" || tt.opts.Branch != "" {
				gitRun("commit", "-m", "keys")
			}

			data := tt.limit
			data.LLMProvider, data.LLMModel = "ollama", "llama3"
			if tt.structured {
				data.FailOn = string(findings.Critical)
			}
			opts := tt.opts
			opts.Config = config.New("", data)
			opts.SkipInstruction = true

			var err error
			var stdout string
			stderr := captureStderr(t, func() {
				stdout = capture(t, &os.Stdout, func() { err = RunReview(opts) })
			})
			assert.NotContains(t, stdout+stderr, key)

			if tt.structured && !opts.DryRun {
				failErr, ok := errors.AsType[*FailOnError](err)
				require.True(t, ok, "got %v\n%s", err, stderr)
				assert.Equal(t, findings.Critical, failErr.Threshold)
				assert.Contains(t, stdout, secretTitle)
				assert.Contains(t, stdout, "`z.go:3`")
				return
			}

			// Nothing reports it as a finding here, so stderr has to.
			require.NoError(t, err)
			assert.NotContains(t, stdout, secretTitle)
			assert.Contains(t, stderr, "bark: warning: the part of the diff left out adds 1 secret(s): aws-access-key-id (z.go)")
		})
	}
}
