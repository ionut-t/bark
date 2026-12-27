package check

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	postedOn = "c0ffee1234567890c0ffee1234567890c0ffee12"
	// beforeA is a.go when an earlier review raised a point on line 4;
	// fixedA is a.go now, with the point fixed.
	beforeA = "package a\n\nfunc f(m map[string]int) {\n\tm[\"x\"] = 1\n}\n"
	fixedA  = "package a\n\nfunc f(m map[string]int) {\n\tif m == nil {\n\t\treturn\n\t}\n\tm[\"x\"] = 1\n}\n"
)

func nilMapThread() Thread {
	return Thread{
		Point: findings.Finding{File: "a.go", Line: 4, EndLine: 4, Title: "Nil map", Body: "m may be nil. It panics.", Commit: postedOn},
		Line:  4, EndLine: 7,
		Before: beforeA,
	}
}

func threadInput(threads ...Thread) Input {
	return Input{Diff: diff, Files: map[string]string{"a.go": fixedA}, Threads: threads}
}

func TestPromptShowsOpenThreads(t *testing.T) {
	t.Parallel()

	gone := Thread{
		Point:  findings.Finding{File: "a.go", Line: 1, Title: "Package name", Body: "b", Commit: postedOn},
		Before: beforeA,
	}
	got := Prompt(threadInput(nilMapThread(), gone), nil)

	assert.NotContains(t, got, "## Findings", "no findings, no section")
	assert.Contains(t, got, "### a.go\n\n1\tpackage a\n", "the thread's file is shown")
	assert.Contains(t, got, "## Open threads\n\n")
	assert.Contains(t, got, "1. `a.go:4` Nil map: m may be nil. It panics.\n"+
		"   Then, at `c0ffee1`:\n"+
		"   ```\n"+
		"   4\t\tm[\"x\"] = 1\n"+
		"   ```\n"+
		"   Now: lines 4-7 of the new a.go.\n")
	assert.Contains(t, got, "2. `a.go:1` Package name: b\n"+
		"   Then, at `c0ffee1`:\n"+
		"   ```\n"+
		"   1\tpackage a\n"+
		"   ```\n"+
		"   Now: nothing is left of those lines.\n")
}

// A thread is fixed only when the check quotes code of the new file that
// wasn't there when the point was raised: positive evidence of a change
// that fixes it, never the code that was already there.
func TestApplyThreads(t *testing.T) {
	t.Parallel()

	threads := []Thread{
		nilMapThread(), nilMapThread(), nilMapThread(), nilMapThread(), nilMapThread(), nilMapThread(),
		nilMapThread(), nilMapThread(), nilMapThread(),
	}
	noBefore := nilMapThread()
	noBefore.Before = ""
	threads = append(threads, noBefore, nilMapThread())
	verdicts := parseThreadVerdicts(strings.Join([]string{
		`{"thread":1,"verdict":"fixed","evidence":"if m == nil {\n\t\treturn","reason":"f returns early on a nil map."}`,
		`{"thread":2,"verdict":"fixed","evidence":"m[\"x\"] = 1","reason":"Looks fine."}`,
		`{"thread":3,"verdict":"open","evidence":"if m == nil {","reason":"Still panics."}`,
		`{"thread":4,"verdict":"fixed","evidence":"if m != nil && ok {","reason":"Made up."}`,
		`{"thread":5,"verdict":"fixed","evidence":"if m == nil {"}`,
		`{"id":6,"verdict":"keep","evidence":"if m == nil {","reason":"A finding's verdict."}`,
		// An elided line isn't new code, whichever ellipsis marks it.
		`{"thread":7,"verdict":"fixed","evidence":"m[\"x\"] = 1\n…","reason":"Elided."}`,
		`{"thread":8,"verdict":"fixed","evidence":"m[\"x\"] = 1\n...","reason":"Elided."}`,
		// Thread 9 gets no verdict.
		`{"thread":10,"verdict":"fixed","evidence":"if m == nil {","reason":"Checked now."}`,
		`{"thread":3,"verdict":"open","evidence":"","reason":"  Still panics:\n m is written first.  "}`,
		// No line is new, but the write now comes after a block it didn't.
		`{"thread":11,"verdict":"fixed","evidence":"}\n\tm[\"x\"] = 1","reason":"The nil check comes first."}`,
	}, "\n"))

	fixed, open, _ := applyThreads(threadInput(threads...), nil, verdicts, "the check gave no verdict")
	assert.Equal(t, map[int]string{0: "f returns early on a nil map.", 10: "The nil check comes first."}, fixed)
	assert.Equal(t, map[int]string{
		1: alreadyThere,
		2: "Still panics:\n m is written first.",
		3: "the check called it fixed, but the code it quoted isn't in the code now",
		4: "the check called it fixed without a reason",
		5: "the check gave no verdict", // a finding's verdict isn't a thread's
		6: alreadyThere,
		7: alreadyThere,
		8: "the check gave no verdict",
		9: "the check called it fixed, but Bark couldn't read the code it was about then",
	}, open)
}

// elsewhereDiff fixes a point raised on b.go in another file: the lines
// the point was about didn't change.
const elsewhereDiff = `diff --git a/c.go b/c.go
--- a/c.go
+++ b/c.go
@@ -1,3 +1,6 @@
     1  package a
     2
     3  func load(path string) []byte {
     4 +	if path == "" {
     5 +		return nil
     6 +	}
       -	// TODO: check path
`

const fileB = "package a\n\nfunc use() { _ = load(\"\") }\n"

func elsewhereThread() Thread {
	return Thread{
		Point: findings.Finding{File: "b.go", Line: 3, EndLine: 3, Title: "Empty path", Body: "load gets an empty path.", Commit: postedOn},
		Line:  3, EndLine: 3,
		Before:    fileB,
		Elsewhere: true,
	}
}

// A thread whose lines didn't change is shown as such, and its file isn't
// sent: a fix, if there is one, is in the diff.
func TestPromptShowsThreadFixedElsewhere(t *testing.T) {
	t.Parallel()

	in := Input{Diff: elsewhereDiff, Files: map[string]string{"b.go": fileB}, Threads: []Thread{elsewhereThread()}}
	got := Prompt(in, nil)

	assert.NotContains(t, got, "### b.go", "the unchanged thread's file isn't sent")
	assert.Contains(t, got, "1. `b.go:3` Empty path: load gets an empty path.\n"+
		"   Then, at `c0ffee1`:\n"+
		"   ```\n"+
		"   3\tfunc use() { _ = load(\"\") }\n"+
		"   ```\n"+
		"   Now: line 3 of the new b.go, unchanged; a fix would be in lines the diff adds elsewhere.\n")
}

// A thread whose lines didn't change is fixed only by evidence quoted from
// lines the diff adds: code that is new, wherever it is.
func TestApplyThreadsFixedElsewhere(t *testing.T) {
	t.Parallel()

	threads := []Thread{elsewhereThread(), elsewhereThread(), elsewhereThread(), elsewhereThread(), elsewhereThread()}
	verdicts := parseThreadVerdicts(strings.Join([]string{
		`{"thread":1,"verdict":"fixed","evidence":"if path == \"\" {\n\t\treturn nil","reason":"load returns early on an empty path."}`,
		// A context line of the diff was already there.
		`{"thread":2,"verdict":"fixed","evidence":"func load(path string) []byte {","reason":"Context."}`,
		// A removed line isn't in the code now.
		`{"thread":3,"verdict":"fixed","evidence":"// TODO: check path","reason":"Removed."}`,
		// Code of the thread's own file that didn't change.
		`{"thread":4,"verdict":"fixed","evidence":"func use() { _ = load(\"\") }","reason":"Unchanged."}`,
		// One added line with one that isn't in the diff at all.
		`{"thread":5,"verdict":"fixed","evidence":"if path == \"\" {\nif path != \"\" {","reason":"Made up."}`,
	}, "\n"))

	in := Input{Diff: elsewhereDiff, Files: map[string]string{"b.go": fileB}, Threads: threads}
	fixed, open, _ := applyThreads(in, nil, verdicts, "the check gave no verdict")
	assert.Equal(t, map[int]string{0: "load returns early on an empty path."}, fixed)
	const notAdded = "the check called it fixed, but its code didn't change and the code it quoted isn't all in lines the diff adds"
	assert.Equal(t, map[int]string{1: notAdded, 2: notAdded, 3: notAdded, 4: notAdded}, open)
}

// A diff that adds no new code can't get a thread whose lines didn't change
// resolved, whichever of its lines the check quotes, so it isn't worth a call.
func TestAddsNewCode(t *testing.T) {
	t.Parallel()

	const header = "diff --git a/c.go b/c.go\n--- a/c.go\n+++ b/c.go\n@@ -1,3 +1,3 @@\n"
	tests := []struct {
		name, lines string
		want        bool
	}{
		{name: "adds a line", lines: "     1  package a\n     2 +const limit = 10\n", want: true},
		{name: "only removes", lines: "     1  package a\n       -const limit = 10\n"},
		{name: "moves a line", lines: "       -const limit = 10\n     1  package a\n     2 +const limit = 10\n"},
		{name: "indents a line", lines: "       -const limit = 10\n     1 +\tconst limit = 10\n"},
		{name: "changes a line", lines: "       -const limit = 10\n     1 +const limit = 20\n", want: true},
		{name: "removes a line's end", lines: "       -const limit = 10 // TODO\n     1 +const limit = 10\n", want: true},
		{name: "adds a brace and a blank line", lines: "     1 +}\n     2 +\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			diff := header + tt.lines
			assert.Equal(t, tt.want, AddsNewCode(diff))

			accepted := false
			for l := range strings.SplitSeq(tt.lines, "\n") {
				if len(l) < len(removedPrefix) {
					continue
				}
				in := Input{Diff: diff, Threads: []Thread{elsewhereThread()}}
				fixed, _, _ := applyThreads(in, nil, map[int]Verdict{1: {
					Thread:   1,
					Verdict:  "fixed",
					Evidence: l[len(removedPrefix):],
					Reason:   "Quoted.",
				}}, "")
				accepted = accepted || len(fixed) > 0
			}
			assert.Equal(t, tt.want, accepted, "applyThreads agrees")
		})
	}
}

// A numbered blank line quotes no code, even when its number is part of
// an added line.
func TestApplyThreadsFixedElsewhereNumberedBlank(t *testing.T) {
	t.Parallel()

	const diff = `diff --git a/c.go b/c.go
--- a/c.go
+++ b/c.go
@@ -1,1 +1,2 @@
     1  package a
     2 +const limit = 1000
`
	threads := []Thread{elsewhereThread(), elsewhereThread(), elsewhereThread()}
	verdicts := parseThreadVerdicts(strings.Join([]string{
		`{"thread":1,"verdict":"fixed","evidence":"100\t","reason":"A numbered blank."}`,
		`{"thread":2,"verdict":"fixed","evidence":"100  \n","reason":"A numbered blank."}`,
		`{"thread":3,"verdict":"fixed","evidence":"100\t\r\n","reason":"A numbered blank."}`,
	}, "\n"))

	in := Input{Diff: diff, Files: map[string]string{"b.go": fileB}, Threads: threads}
	fixed, open, _ := applyThreads(in, nil, verdicts, "the check gave no verdict")
	assert.Empty(t, fixed)
	assert.Len(t, open, 3)
}

func TestRunWithOnlyThreads(t *testing.T) {
	t.Parallel()

	events := []findings.Event{{Intro: "Hi."}, {Verdict: "Fine."}}
	calls := 0
	res, err := Run(context.Background(), fakeLLM{
		output: `{"thread":1,"verdict":"fixed","evidence":"if m == nil {","reason":"Checked now."}`, calls: &calls,
	}, threadInput(nilMapThread()), events, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, calls, "open threads are checked without findings")
	assert.Equal(t, events, res.Events)
	assert.Equal(t, map[int]string{0: "Checked now."}, res.Fixed)
	assert.Empty(t, res.Open)

	_, err = Run(context.Background(), fakeLLM{output: "Can't tell.", calls: &calls}, threadInput(nilMapThread()), events, nil)
	require.EqualError(t, err, "the check gave no verdict on any of the 1 open thread(s)")
}

// Threads and findings are checked in the same call.
func TestRunWithFindingsAndThreads(t *testing.T) {
	t.Parallel()

	events := []findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 5, Severity: findings.High, Title: "Other"}}}
	calls := 0
	res, err := Run(context.Background(), fakeLLM{
		output: `{"id":1,"verdict":"drop","reason":"No."}` + "\n" +
			`{"thread":1,"verdict":"fixed","evidence":"if m == nil {","reason":"Checked now."}`, calls: &calls,
	}, threadInput(nilMapThread()), events, nil)
	require.NoError(t, err)
	assert.Equal(t, 1, calls)
	assert.Equal(t, 1, res.Doubted)
	assert.Equal(t, map[int]string{0: "Checked now."}, res.Fixed)
}

func TestSystemExplainsOpenThreads(t *testing.T) {
	t.Parallel()

	assert.Contains(t, System(), `{"thread":1,"verdict":"fixed","evidence":"...","reason":"..."}`)
}

// When the check drops a finding as a repeat of a point and also calls
// that point's thread fixed, it contradicts itself: the thread stays open.
func TestRunKeepsThreadOpenWhenItsPointIsRaisedAgain(t *testing.T) {
	t.Parallel()

	in := threadInput(nilMapThread())
	in.Prior = []findings.Finding{{File: "a.go", Line: 4, Title: "nil  map", Body: "m may be nil.", Commit: postedOn}}
	events := []findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 7, Severity: findings.High, Title: "Map may be nil"}}}
	calls := 0
	res, err := Run(context.Background(), fakeLLM{
		output: `{"id":1,"verdict":"drop","reason":"Raised before (1): the same nil map."}` + "\n" +
			`{"thread":1,"verdict":"fixed","evidence":"if m == nil {","reason":"Checked now."}`, calls: &calls,
	}, in, events, nil)
	require.NoError(t, err)
	assert.NotEmpty(t, res.Events[0].Finding.RaisedBefore)
	assert.Empty(t, res.Fixed)
	assert.Equal(t, map[int]string{0: "the check called it fixed, but also set aside a new finding as a repeat of its point"}, res.Open)
}

func TestLinesOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		file       string
		start, end int
		want       string
	}{
		{"lines", "a\nb\nc\n", 2, 3, "2\tb\n3\tc\n"},
		{"past the end", "a\n", 1, 3, "1\ta\n"},
		{"empty file", "", 1, 1, ""},
		{"no start", "a\n", 0, 1, ""},
		{"start past the end", "a\n", 2, 2, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, linesOf(tt.file, tt.start, tt.end))
		})
	}
}

// A fix that reorders or removes code adds no line, so the lines quoted
// as evidence count when they're together in the new file and weren't in
// the old one. Lines quoted from all over, or a block that was already
// there, don't.
func TestNewCode(t *testing.T) {
	t.Parallel()

	before := "func f() {\n\ta()\n\tb()\n\tlog(x)\n\tc()\n}\n"
	after := "func f() {\n\tb()\n\n\ta()\n\tc()\n}\n"
	tests := []struct {
		name     string
		evidence string
		want     bool
	}{
		{"a new line", "d()", true},
		{"now next to the start", "func f() {\n\tb()", true},
		{"reordered", "b()\na()", true},
		{"reordered, across a blank line", "b()\n\na()", true},
		{"removed between", "a()\nc()", true},
		{"with line numbers", "4\ta()\n5\tc()", true},
		{"one line", "a()", false},
		{"already together", "c()\n}", false},
		{"not together now", "b()\nc()", false},
		{"elided between", "b()\n...\nc()", false},
		{"elided, one part new", "func f() {\n…\na()\nc()", true},
		{"only short lines", "}\n}", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, newCode(tt.evidence, before, after))
		})
	}
}

// The fix that made PR 155's "Non-atomic" thread fixed resolved the
// thread before replying: no line was new, only their order.
func TestNewCodeReorderedCalls(t *testing.T) {
	t.Parallel()

	before, err := os.ReadFile("testdata/resolve_before.go.txt")
	require.NoError(t, err)
	after, err := os.ReadFile("testdata/resolve_after.go.txt")
	require.NoError(t, err)

	evidence := `if _, err := run(ctx, nil, "api", "graphql", "-f", "query="+resolveMutation, "-f", "id="+t.ID); err != nil {
	errs = append(errs, fmt.Errorf("failed to resolve the thread of %q: %w", t.Point.Title, err))
	continue
}
if _, err := run(ctx, payload, "api", "--method", "POST",`
	assert.False(t, newLine(evidence, string(before)), "every line was there before")
	assert.True(t, newCode(evidence, string(before), string(after)))

	unchanged := `if err != nil {
	errs = append(errs, err)
	continue
}`
	assert.False(t, newCode(unchanged, string(before), string(after)))
}

// Removing text from the start or end of a line leaves a substring of the
// old line, so newLine rejects every quote from it. Matching a whole line
// of the new file that wasn't a whole line before lets the fix resolve its
// thread while still rejecting partial or unchanged quotes.
func TestNewCodeTrimmedLine(t *testing.T) {
	t.Parallel()

	const (
		paragraph = "Cache entries expire after one hour unless refreshed by a newer snapshot."
		before    = "## Cache layout\n\n" +
			paragraph + " Stale rows are cleared on reload.\n" +
			"- Retry failed reads once. Log every retry.\n" +
			"- Unchanged bullet.\n" +
			"\t// handle(x)\n" +
			"\tif ok { return err }\n" +
			"\tval := 1 // todo\n" +
			"\tx // short\n" +
			"12345678901234567890: obsolete\n" +
			"123: x obsolete\n" +
			"123: ... obsolete\n"
		after = "## Cache layout\n\n" +
			paragraph + "\n" +
			"- Retry failed reads once.\n" +
			"- Unchanged bullet.\n" +
			"Unchanged bullet.\n" +
			"\thandle(x)\n" +
			"\treturn err\n" +
			"  val := 1\n" +
			"\tx\n" +
			"12345678901234567890:\n" +
			"123: x\n" +
			"123: ...\n"
	)

	tests := []struct {
		name     string
		evidence string
		want     bool
	}{
		{"end removed, whole line", paragraph, true},
		{"end removed, only part of line", "unless refreshed by a newer snapshot.", false},
		{"end removed, with line number", "3\t" + paragraph, true},
		{"end removed, with diff marker", "+ " + paragraph, true},
		{"end removed, with partial context line", "Cache layout\n" + paragraph, true},
		{"start removed (uncommented)", "handle(x)", true},
		{"both ends removed", "return err", true},
		{"markdown bullet trimmed", "- Retry failed reads once.", true},
		{"markdown bullet trimmed, with line number", "4\t- Retry failed reads once.", true},
		{"markdown bullet trimmed, with diff marker", "+ - Retry failed reads once.", true},
		{"unchanged markdown bullet isn't stripped into added line", "- Unchanged bullet.", false},
		{"trimmed line with different indentation", "\tval := 1", true},
		{"trimmed to shorter than minEvidence", "x", false},
		{"unchanged heading", "## Cache layout", false},
		{"stripped to empty, raw whole line", "12345678901234567890:", true},
		{"stripped to empty, with line number", "10\t12345678901234567890:", true},
		{"stripped to empty, with diff marker", "+ 12345678901234567890:", true},
		{"stripped to short, raw whole line", "123: x", true},
		{"stripped to elided, raw whole line", "123: ...", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, newCode(tt.evidence, before, after))
		})
	}

	t.Run("trimmed line already exists elsewhere in before", func(t *testing.T) {
		t.Parallel()

		before := "func a() {\n\treturn err\n}\nfunc b() {\n\tif ok { return err }\n}\n"
		after := "func a() {\n\treturn err\n}\nfunc b() {\n\treturn err\n}\n"
		assert.False(t, newCode("return err", before, after), "alone it matches the line already in a")
		assert.True(t, newCode("func b() {\n\treturn err", before, after), "whole lines now adjacent in b")
		assert.False(t, newCode("func a() {\n\treturn err", before, after), "unchanged lines in a")
	})

	t.Run("partial context line doesn't hide newly adjacent whole pair", func(t *testing.T) {
		t.Parallel()

		before := "header alpha\nprefix payload value\nfooter note extra\n---\npayload value\nfooter note\n"
		after := "header alpha\npayload value\nfooter note extra\n---\npayload value\nfooter note\n"
		evidence := "header alpha\npayload value\nfooter note"
		assert.True(t, newCode(evidence, before, after))
		assert.False(t, newCode(evidence, before, before))
	})

	t.Run("partial quote of unchanged marker line isn't reinterpreted", func(t *testing.T) {
		t.Parallel()

		before := "- Retry failed reads once. Add jitter.\nRetry failed reads once. Old note.\n+ alpha beta gamma\nalpha beta extra\n"
		after := "- Retry failed reads once. Add jitter.\nRetry failed reads once.\n+ alpha beta gamma\nalpha beta\n"
		assert.False(t, newCode("- Retry failed reads once.", before, after))
		assert.False(t, newCode("1\t- Retry failed reads once.", before, after))
		assert.False(t, newCode("+ alpha beta", before, after))
		assert.True(t, newCode("Retry failed reads once.", before, after))
		assert.True(t, newCode("alpha beta", before, after))
	})

	t.Run("numbered partial quote keeps literal marker in adjacency check", func(t *testing.T) {
		t.Parallel()

		before := "header alpha\npayload value\n---\nother header\n- payload value extra\n"
		after := "header alpha\npayload value\n---\nheader alpha\n- payload value extra\n"
		assert.True(t, newCode("4\theader alpha\n5\t- payload value", before, after))
		assert.False(t, newCode("4\theader alpha\n5\t- payload value", before, before))
	})

	t.Run("numbered blank line doesn't break adjacency", func(t *testing.T) {
		t.Parallel()

		before := "const limit = 100\na()\nb()\nc()\n"
		after := "const limit = 100\na()\n\nc()\n"
		assert.True(t, newCode("2\ta()\n10\t\n4\tc()", before, after))
	})

	t.Run("indentation-only change is not new code", func(t *testing.T) {
		t.Parallel()

		before := "func f() {\n\treturn err\n}\n"
		after := "func f() {\n\t\treturn err\n}\n"
		assert.False(t, newCode("return err", before, after))
		assert.False(t, newCode("func f() {\n\t\treturn err", before, after))
	})
}

// Regression test for #296: a thread fixed by removing a sentence from the
// end of a one-line paragraph (or trimming a numeric key or numbered short
// bullet) resolves when the check quotes the whole trimmed line, and stays
// open when it quotes only part of it.
func TestApplyThreadsFixedByTrimmingLine(t *testing.T) {
	t.Parallel()

	const (
		kept   = "Cache entries expire after one hour unless refreshed by a newer snapshot."
		before = "## Cache layout\n\n" + kept + " Stale rows are cleared on reload.\n12345678901234567890: obsolete\n- x obsolete\n"
		now    = "## Cache layout\n\n" + kept + "\n12345678901234567890:\n- x\n"
	)
	thread := Thread{
		Point:   findings.Finding{File: "docs/cache.md", Line: 3, EndLine: 3, Title: "Drop stray sentence", Body: "Remove the last sentence.", Commit: postedOn},
		Line:    3,
		EndLine: 3,
		Before:  before,
	}
	in := Input{
		Diff:    diff,
		Files:   map[string]string{"docs/cache.md": now},
		Threads: []Thread{thread, thread, thread, thread},
	}
	verdicts := parseThreadVerdicts(strings.Join([]string{
		fmt.Sprintf(`{"thread":1,"verdict":"fixed","evidence":%q,"reason":"The sentence was removed from the paragraph."}`, kept),
		`{"thread":2,"verdict":"fixed","evidence":"unless refreshed by a newer snapshot.","reason":"The sentence was removed."}`,
		`{"thread":3,"verdict":"fixed","evidence":"12345678901234567890:","reason":"The obsolete suffix was removed."}`,
		`{"thread":4,"verdict":"fixed","evidence":"5\t- x","reason":"The obsolete text was removed from the bullet."}`,
	}, "\n"))

	fixed, open, _ := applyThreads(in, nil, verdicts, "the check gave no verdict")
	assert.Equal(t, map[int]string{
		0: "The sentence was removed from the paragraph.",
		2: "The obsolete suffix was removed.",
		3: "The obsolete text was removed from the bullet.",
	}, fixed)
	assert.Equal(t, map[int]string{1: alreadyThere}, open)
}

// A line of the check's answer that isn't valid JSON (here, quotes left
// unescaped in the evidence) is a verdict Bark can't read: what it says
// about the threads and findings left without one names that, not only
// that there was no verdict.
func TestRunNamesUnreadableVerdictLines(t *testing.T) {
	t.Parallel()

	unreadable := `{"thread":1,"verdict":"fixed","evidence":"strings.Cut(remote, ":")","reason":"Fixed."}`
	const why = "1 line of its answer couldn't be read as JSON"

	t.Run("threads", func(t *testing.T) {
		t.Parallel()

		events := []findings.Event{{Finding: &findings.Finding{File: "a.go", Line: 5, Title: "Other"}}}
		calls := 0
		res, err := Run(context.Background(), fakeLLM{output: `{"id":1,"verdict":"keep","reason":"Yes."}` + "\n  " + unreadable + "  ", calls: &calls},
			threadInput(nilMapThread()), events, nil)
		require.NoError(t, err)
		assert.Equal(t, map[int]string{0: "the check gave no verdict; " + why}, res.Open)
		assert.Equal(t, []string{unreadable}, res.Unreadable, "the lines are kept to show")
	})

	t.Run("findings", func(t *testing.T) {
		t.Parallel()

		events := []findings.Event{
			{Finding: &findings.Finding{File: "a.go", Line: 4, Title: "Nil map"}},
			{Finding: &findings.Finding{File: "a.go", Line: 3, Title: "Style"}},
		}
		calls := 0
		res, err := Run(context.Background(), fakeLLM{
			output: `{"id":1,"verdict":"keep","reason":"Yes."}` + "\n" + `{"id":2,"verdict":"drop","evidence":"x := "y"","reason":"No."}`, calls: &calls,
		}, input(), events, nil)
		require.NoError(t, err)
		assert.Equal(t, "it gave no verdict on this finding; "+why+".", res.Events[1].Finding.Unchecked)

		_, err = Run(context.Background(), fakeLLM{output: `{"id":1,"verdict":"keep","evidence":"m["x"]"}`, calls: &calls}, input(), events, nil)
		require.EqualError(t, err, "the check gave no verdict on any of the 2 finding(s); "+why)
	})

	t.Run("several lines", func(t *testing.T) {
		t.Parallel()

		calls := 0
		res, err := Run(context.Background(), fakeLLM{output: unreadable + "\n" + unreadable, calls: &calls},
			threadInput(nilMapThread()), []findings.Event{}, nil)
		require.EqualError(t, err, "the check gave no verdict on any of the 1 open thread(s); 2 lines of its answer couldn't be read as JSON")
		assert.Equal(t, []string{unreadable, unreadable}, res.Unreadable, "also when the check fails")
	})
}

// farFix builds a.go before and after a fix to a point raised on its
// line 4, the loop's condition, and the numbered diff between them: the
// fix changes that line and adds a helper far below it, past what the
// check is shown around the thread. b.go gets a line added too.
func farFix() (before, now, diff string) {
	const head = "package a\n\nfunc walk(x, inner decl) {\n"
	filler := strings.Repeat("\t_ = 0\n", 2000)
	before = head + "\tfor x.callable {\n" + filler + "}\n"
	now = head + "\tfor x.callable && x.encloses(inner) {\n" + filler + "}\n" +
		"\nfunc (d decl) encloses(o decl) bool {\n\treturn d.start < o.start && o.end <= d.end\n}\n"
	end := 4 + 2000 + 1 // the closing brace of walk
	diff = "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n" +
		"@@ -3,2 +3,2 @@\n" +
		"     3  func walk(x, inner decl) {\n" +
		"       -\tfor x.callable {\n" +
		"     4 +\tfor x.callable && x.encloses(inner) {\n" +
		fmt.Sprintf("@@ -%d,1 +%d,5 @@\n", end, end) +
		fmt.Sprintf("%6d  }\n", end) +
		fmt.Sprintf("%6d +\n", end+1) +
		fmt.Sprintf("%6d +func (d decl) encloses(o decl) bool {\n", end+2) +
		fmt.Sprintf("%6d +\treturn d.start < o.start && o.end <= d.end\n", end+3) +
		fmt.Sprintf("%6d +}\n", end+4) +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n" +
		"@@ -1,1 +1,2 @@\n" +
		"     1  package a\n" +
		"     2 +const limit = 100\n"
	return before, now, diff
}

// A thread whose lines changed is fixed by evidence from lines the diff
// adds to its file, though they are far from the thread and not in what
// the check is shown around it: a fix often lives in a new helper.
// Added lines of another file, or of its own file that were already there
// when the point was raised, don't count.
func TestApplyThreadsFixedInNewHelper(t *testing.T) {
	t.Parallel()

	before, now, diff := farFix()
	thread := Thread{
		Point: findings.Finding{File: "a.go", Line: 4, EndLine: 4, Title: "Infinite loop", Body: "The loop never ends.", Commit: postedOn},
		Line:  4, EndLine: 4,
		Before: before,
	}
	tests := []struct {
		name, evidence, open string
	}{
		{name: "the new helper", evidence: "func (d decl) encloses(o decl) bool {\n\treturn d.start < o.start && o.end <= d.end"},
		{name: "the thread's line and the new helper", evidence: "for x.callable && x.encloses(inner) {\n...\nreturn d.start < o.start && o.end <= d.end"},
		{name: "a line added to another file", evidence: "const limit = 100", open: "the check called it fixed, but the code it quoted isn't in the code now"},
		{name: "code that was already there", evidence: "func walk(x, inner decl) {\n\t_ = 0", open: alreadyThere},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			in := Input{Diff: diff, Files: map[string]string{"a.go": now}, Threads: []Thread{thread}}
			assertFixed(t, in, nil, tt.evidence, tt.open)
		})
	}
}

// A file the diff adds whole isn't sent in the files, but the check sees it
// in the diff: a fix quoted from it, when a finding points to it, counts as
// it did when the file was sent.
func TestApplyThreadsFixedInFileTheDiffAddsWhole(t *testing.T) {
	t.Parallel()

	newFile := []string{"package a", "", "func guard(m map[string]int) bool {", "\treturn m != nil", "}"}
	thread := nilMapThread()
	thread.DiffIsNew = true
	in := threadInput(thread)
	in.Diff = addedFileDiff("guard.go", newFile, len(newFile))
	in.Files["guard.go"] = strings.Join(newFile, "\n") + "\n"
	fs := []findings.Finding{{File: "guard.go", Line: 4, Title: "t"}}
	verdicts := parseThreadVerdicts(`{"thread":1,"verdict":"fixed","evidence":"func guard(m map[string]int) bool {\n\treturn m != nil","reason":"Guarded."}`)

	require.NotContains(t, Prompt(in, fs), "### guard.go")
	fixed, open, _ := applyThreads(in, fs, verdicts, "the check gave no verdict")
	assert.Equal(t, map[int]string{0: "Guarded."}, fixed)
	assert.Empty(t, open)

	// A diff that starts before the point was raised may add a file that
	// was already there then.
	in.Threads[0].DiffIsNew = false
	fixed, open, _ = applyThreads(in, fs, verdicts, "the check gave no verdict")
	assert.Empty(t, fixed)
	assert.Equal(t, map[int]string{0: notKnownNew}, open)
}

// Code quoted from another file than the thread's shows a fix only when
// the diff adds it and starts after the point was raised: the thread's own
// file as it was then can't say what was in the others.
func TestApplyThreadsEvidenceFromOtherFiles(t *testing.T) {
	t.Parallel()

	const otherDiff = `diff --git a/b.go b/b.go
--- a/b.go
+++ b/b.go
@@ -1,3 +1,5 @@
     1  package a
     2
     3  other := load()
     4 +guarded := check(other)
     5 +m["x"] = 1
`
	tests := []struct {
		name, evidence string
		diffIsNew      bool
		open           string
	}{
		{name: "unchanged line of another file", evidence: "other := load()", diffIsNew: true, open: notKnownNew},
		{name: "related code", evidence: "func caller() { f(nil) }", diffIsNew: true, open: notKnownNew},
		{name: "old line of its file and related code", evidence: "m[\"x\"] = 1\nfunc caller() { f(nil) }", diffIsNew: true, open: notKnownNew},
		{name: "old line of its file, added to another too", evidence: "m[\"x\"] = 1", diffIsNew: true, open: alreadyThere},
		{name: "lines of its file now together, around another's", evidence: "}\nother := load()\nm[\"x\"] = 1", diffIsNew: true, open: notKnownNew},
		{name: "line added to another file", evidence: "guarded := check(other)", diffIsNew: true},
		{name: "unchanged and added lines of another file", evidence: "3\tother := load()\n4\tguarded := check(other)", diffIsNew: true},
		{name: "line added to another file, maybe before the point", evidence: "guarded := check(other)", open: notKnownNew},
		{name: "new line of its file and related code", evidence: "if m == nil {\nfunc caller() { f(nil) }"},
		{name: "reordered lines of its file, numbered", evidence: "6\t}\n7\tm[\"x\"] = 1"},
		{name: "reordered lines of its file and related code", evidence: "}\nm[\"x\"] = 1\nfunc caller() { f(nil) }"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			thread := nilMapThread()
			thread.DiffIsNew = tt.diffIsNew
			in := threadInput(thread)
			in.Diff = otherDiff
			in.Files["b.go"] = "package a\n\nother := load()\nguarded := check(other)\nm[\"x\"] = 1\n"
			in.Related = []piece.Piece{{Path: "c.go", Start: 1, End: 1, Lines: []string{"func caller() { f(nil) }"}}}
			fs := []findings.Finding{{File: "b.go", Line: 3, Title: "t"}}

			assertFixed(t, in, fs, tt.evidence, tt.open)
		})
	}

	// The diff adds the line to b.go, but it isn't new code.
	t.Run("line moved from its file to another", func(t *testing.T) {
		t.Parallel()

		thread := nilMapThread()
		thread.Before = beforeA + "guarded := check(other)\n"
		thread.DiffIsNew = true
		in := threadInput(thread)
		in.Diff = otherDiff
		in.Files["b.go"] = "package a\n\nother := load()\nguarded := check(other)\nm[\"x\"] = 1\n"
		fs := []findings.Finding{{File: "b.go", Line: 3, Title: "t"}}

		assertFixed(t, in, fs, "guarded := check(other)", notKnownNew)
	})
}

// The check quotes code with its secrets masked, as it was sent, while the
// file as it was then isn't: a line with a secret that didn't change isn't
// new.
func TestApplyThreadsEvidenceWithMaskedSecret(t *testing.T) {
	t.Parallel()

	key := func(id string) string { return "const accessKey = \"AKIA" + id + "\"\n" }
	const masked = `const accessKey = "[REDACTED:aws-access-key-id]"`

	var body strings.Builder
	for i := range 70 {
		fmt.Fprintf(&body, "%064d\n", i)
	}
	pem := "var k = `-----BEGIN RSA PRIVATE " + "KEY-----\n" + body.String() + "-----END RSA PRIVATE " + "KEY-----`\n"

	tests := []struct {
		name, before, now, evidence, open string
	}{
		{
			name:   "unchanged secret",
			before: key("IOSFODNN7EXAMPLE"), now: key("IOSFODNN7EXAMPLE"),
			evidence: masked, open: alreadyThere,
		},
		{
			name:   "another secret, which looks the same masked",
			before: key("IOSFODNN7EXAMPLE"), now: key("IOSFODNN7EXAMPLF"),
			evidence: masked, open: alreadyThere,
		},
		{
			name:   "unchanged private key",
			before: pem, now: pem,
			evidence: "var k = `[REDACTED:private-key]", open: alreadyThere,
		},
		{
			name:   "secret read from the environment instead",
			before: key("IOSFODNN7EXAMPLE"), now: "var accessKey = os.Getenv(\"KEY\")\n",
			evidence: "var accessKey = os.Getenv(\"KEY\")",
		},
		{
			name:   "line removed before the secret",
			before: "const region = \"eu\"\nlog(accessKey)\n" + key("IOSFODNN7EXAMPLE"), now: "const region = \"eu\"\n" + key("IOSFODNN7EXAMPLE"),
			evidence: "const region = \"eu\"\n" + masked,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			thread := nilMapThread()
			thread.Before = beforeA + tt.before
			in := threadInput(thread)
			in.Files["a.go"] = fixedA + tt.now

			assertFixed(t, in, nil, tt.evidence, tt.open)
		})
	}

	// A long file is masked in parts. Where the part shown starts after a
	// private key does, the key's lines are masked if they look like a
	// key's on their own; with other text around them, they're masked only
	// in the whole file.
	quoted := strings.ReplaceAll(pem, "\n0", "\n> 0")
	for _, tt := range []struct{ name, pem, evidence string }{
		{"private key that starts before the lines shown", pem, "[REDACTED:private-key]"},
		{"private key with text around it that starts before the lines shown", quoted, fmt.Sprintf("> %064d", 60)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			thread := nilMapThread()
			thread.Before = tt.pem + strings.Repeat("\n", wholeFileLines) + beforeA
			thread.Line, thread.EndLine = 200, 200
			in := threadInput(thread)
			in.Files["a.go"] = tt.pem + strings.Repeat("\n", wholeFileLines) + fixedA

			assertFixed(t, in, nil, tt.evidence, alreadyThere)
		})
	}
}

// A line the diff adds may hold code that was already there: code is new
// only if it's not in what the diff removes either. That goes for a
// thread whose own code didn't change too.
func TestApplyThreadsEvidenceTheDiffAlsoRemoves(t *testing.T) {
	t.Parallel()

	secret := func(id string) string { return "const accessKey = \"AKIA" + id + "\"" }

	tests := []struct {
		name           string
		removed, added []string
		evidence, open string
	}{
		{
			name:     "part of a line whose comment changed",
			removed:  []string{"return check(other) // old comment"},
			added:    []string{"return check(other) // new comment"},
			evidence: "return check(other)",
			open:     notKnownNew,
		},
		{
			name:     "part of a line that changed, the part that did",
			removed:  []string{"return check(other)"},
			added:    []string{"return check(other) && other != nil"},
			evidence: "1\tother != nil",
		},
		{
			name:     "secret replaced by another of its kind",
			removed:  []string{secret("IOSFODNN7EXAMPLE")},
			added:    []string{secret("IOSFODNN7EXAMPLF")},
			evidence: `const accessKey = "[REDACTED:aws-access-key-id]"`,
			open:     notKnownNew,
		},
		{
			name:     "line that only moved or was indented",
			removed:  []string{"return check(other)"},
			added:    []string{"\treturn check(other)"},
			evidence: "return check(other)",
			open:     notKnownNew,
		},
		{
			name:     "whole line whose end was removed",
			removed:  []string{"return check(other) || true"},
			added:    []string{"return check(other)"},
			evidence: "return check(other)",
		},
		{
			name:     "old line with a new one",
			removed:  []string{"return check(other)"},
			added:    []string{"if other == nil {", "return check(other)"},
			evidence: "if other == nil {\nreturn check(other)",
		},
	}
	for _, tt := range tests {
		var d, now strings.Builder
		fmt.Fprintf(&d, "diff --git a/c.go b/c.go\n--- a/c.go\n+++ b/c.go\n@@ -1,%d +1,%d @@\n", len(tt.removed), len(tt.added))
		for _, l := range tt.removed {
			d.WriteString("       -" + l + "\n")
		}
		for i, l := range tt.added {
			fmt.Fprintf(&d, "%6d +%s\n", i+1, l)
			now.WriteString(l + "\n")
		}

		changed := nilMapThread()
		changed.DiffIsNew = true
		for name, thread := range map[string]Thread{"changed": changed, "elsewhere": elsewhereThread()} {
			t.Run(tt.name+"/"+name, func(t *testing.T) {
				t.Parallel()

				in := threadInput(thread)
				in.Diff = d.String()
				in.Files["c.go"] = now.String()
				fs := []findings.Finding{{File: "c.go", Line: 1, Title: "t"}}

				assertFixed(t, in, fs, tt.evidence, tt.open)
			})
		}
	}
}

// The old file is compared both masked and as it was, but its last line
// isn't next to its first one because of that.
func TestApplyThreadsLastLineMovedFirstInFileWithSecret(t *testing.T) {
	t.Parallel()

	key := "const accessKey = \"AKIA" + "IOSFODNN7EXAMPLE\"\n"
	thread := nilMapThread()
	thread.Before = "alpha()\n" + key + "omega()\n"
	in := threadInput(thread)
	in.Files["a.go"] = "omega()\nalpha()\n" + key

	assertFixed(t, in, nil, "omega()\nalpha()", "")
}

// assertFixed checks that the only thread of in, called fixed with
// evidence, is found fixed, or stays open because of open if it's set.
func assertFixed(t *testing.T, in Input, fs []findings.Finding, evidence, open string) {
	t.Helper()

	verdict, err := json.Marshal(Verdict{
		Thread:   1,
		Verdict:  "fixed",
		Evidence: evidence,
		Reason:   "Fixed now.",
	})
	require.NoError(t, err)

	gotFixed, gotOpen, _ := applyThreads(in, fs, parseThreadVerdicts(string(verdict)), "the check gave no verdict")
	if open == "" {
		assert.Equal(t, map[int]string{0: "Fixed now."}, gotFixed)
		assert.Empty(t, gotOpen)
		return
	}
	assert.Empty(t, gotFixed)
	assert.Equal(t, map[int]string{0: open}, gotOpen)
}

// gemma3:12b gave its thread verdicts in a JSON array too.
func TestParseThreadVerdictsFromJSONArray(t *testing.T) {
	t.Parallel()

	fixed := func(reason string) Verdict {
		return Verdict{Thread: 1, Verdict: "fixed", Evidence: "if m == nil {", Reason: reason}
	}
	const (
		finding = `{"id":1,"verdict":"drop","reason":"No."}`
		first   = `{"thread":1,"verdict":"open","reason":"first"}`
		later   = `{"thread":1,"verdict":"FIXED","evidence":"if m == nil {","reason":"Checked now."}`
	)
	tests := []struct{ name, output string }{
		{"one line", "[" + finding + "," + first + "," + later + "]"},
		{"pretty-printed in a fence", "```json\n[\n  " + finding + ",\n  " + first + ",\n  {\n    \"thread\": 1,\n" +
			"    \"verdict\": \"fixed\",\n    \"evidence\": \"if m == nil {\",\n    \"reason\": \"Checked now.\"\n  }\n]\n```"},
		{"prose around the array", "My verdicts:\n```json\n[" + finding + ",\n" + first + ",\n" + later + "]\n```\nDone."},
		{"JSON Lines", finding + "\n" + first + "\n" + later},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, map[int]Verdict{1: fixed("Checked now.")}, parseThreadVerdicts(tt.output))
		})
	}

	for file, threads := range map[string]map[int]string{
		"testdata/verdicts-array-pretty.txt":    {1: "fixed"},
		"testdata/verdicts-array-line-each.txt": {1: "fixed", 2: "fixed", 3: "open"},
	} {
		out, err := os.ReadFile(file)
		require.NoError(t, err)
		got := map[int]string{}
		for n, v := range parseThreadVerdicts(string(out)) {
			got[n] = v.Verdict
		}
		assert.Equal(t, threads, got, file)
	}
}

func TestRunReadsThreadVerdictsFromJSONArray(t *testing.T) {
	t.Parallel()

	output := "```json\n[\n  {\n    \"thread\": 1,\n    \"verdict\": \"fixed\",\n" +
		"    \"evidence\": \"if m == nil {\",\n    \"reason\": \"Checked now.\"\n  },\n" +
		"  {\n    \"thread\": 2,\n    \"verdict\": \"fixed\",\n    \"reason\": \"Trust me.\"\n  }\n]\n```"
	calls := 0
	res, err := Run(context.Background(), fakeLLM{output: output, calls: &calls},
		threadInput(nilMapThread(), nilMapThread()), []findings.Event{}, nil)
	require.NoError(t, err)
	assert.Equal(t, map[int]string{0: "Checked now."}, res.Fixed)
	assert.Equal(t, map[int]string{1: "the check called it fixed, but the code it quoted isn't in the code now"}, res.Open,
		"fixed still needs evidence")
	assert.Empty(t, res.Unreadable)
}

// A thread is still there only when the check quotes the code of its file
// that shows the problem now; otherwise it's just open.
func TestApplyThreadsStillThere(t *testing.T) {
	t.Parallel()

	elsewhere := nilMapThread()
	elsewhere.Elsewhere = true

	tests := []struct {
		name     string
		thread   Thread
		verdict  string
		want     map[int]Still
		wantOpen string
	}{
		{
			name:     "quotes the code now",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","severity":"High","evidence":"m[\"x\"] = 1","reason":" m is written. "}`,
			want:     map[int]Still{0: {Reason: "m is written.", Severity: findings.High}},
			wantOpen: "m is written.",
		},
		{
			name:     "severity off the scale",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","severity":"bad","evidence":"m[\"x\"] = 1","reason":"m is written."}`,
			want:     map[int]Still{0: {Reason: "m is written."}},
			wantOpen: "m is written.",
		},
		{
			name:     "code that isn't there",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","evidence":"m[\"gone\"] = 1","reason":"m is written."}`,
			wantOpen: "the check called it still there, but the code it quoted isn't in its file now",
		},
		{
			name:     "code of another file",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","evidence":"other := load()","reason":"m is written."}`,
			wantOpen: "the check called it still there, but the code it quoted isn't in its file now",
		},
		{
			name:     "no evidence",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","reason":"m is written."}`,
			wantOpen: "the check called it still there, but the code it quoted isn't in its file now",
		},
		{
			name:     "no reason",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"still","evidence":"m[\"x\"] = 1"}`,
			wantOpen: "the check called it still there without a reason",
		},
		{
			name:     "its code didn't change",
			thread:   elsewhere,
			verdict:  `{"thread":1,"verdict":"still","evidence":"m[\"x\"] = 1","reason":"m is written."}`,
			want:     map[int]Still{0: {Reason: "m is written."}},
			wantOpen: "m is written.",
		},
		{
			name:     "its code didn't change and wasn't shown",
			thread:   elsewhere,
			verdict:  `{"thread":1,"verdict":"still","evidence":"m[\"gone\"] = 1","reason":"m is written."}`,
			wantOpen: "m is written.",
		},
		{
			name:     "can't tell",
			thread:   nilMapThread(),
			verdict:  `{"thread":1,"verdict":"open","severity":"high","evidence":"m[\"x\"] = 1","reason":"Can't tell."}`,
			wantOpen: "Can't tell.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			in := threadInput(tt.thread)
			in.Files["b.go"] = "package a\n\nother := load()\n"
			fs := []findings.Finding{{File: "b.go", Line: 3}}

			fixed, open, still := applyThreads(in, fs, parseThreadVerdicts(tt.verdict), "the check gave no verdict")

			assert.Nil(t, fixed)
			assert.Equal(t, tt.want, still)
			assert.Equal(t, map[int]string{0: tt.wantOpen}, open)
		})
	}
}

func TestRunReportsThreadsStillThere(t *testing.T) {
	t.Parallel()

	calls := 0
	client := fakeLLM{
		calls:  &calls,
		output: `{"thread":1,"verdict":"still","severity":"high","evidence":"m[\"x\"] = 1","reason":"m is written."}`,
	}
	res, err := Run(t.Context(), client, threadInput(nilMapThread()), nil, nil)

	require.NoError(t, err)
	assert.Equal(t, map[int]Still{0: {Reason: "m is written.", Severity: findings.High}}, res.Still)
}

// The severity a point has now is what the check judges "worse" against.
func TestPromptShowsThreadSeverity(t *testing.T) {
	t.Parallel()

	thread := nilMapThread()
	thread.Point.Severity = findings.Low

	assert.Contains(t, Prompt(threadInput(thread), nil), "1. `a.go:4` [low] Nil map: m may be nil. It panics.\n")
}

// The check may keep a finding as new and then call the thread of the same
// problem still there. When it says they're the same, the finding is a
// repeat of the thread's point, not posted a second time.
func TestRunLinksFindingToThreadStillThere(t *testing.T) {
	t.Parallel()

	keep := func(severity string) string {
		return `{"id":1,"verdict":"keep","severity":"` + severity + `","evidence":"m[\"x\"] = 1","reason":"It panics."}`
	}
	still := func(finding string) string {
		return `{"thread":1,"verdict":"still","severity":"low","finding":` + finding + `,"evidence":"m[\"x\"] = 1","reason":"m is written."}`
	}

	tests := []struct {
		name        string
		finding     findings.Finding
		prior       []findings.Finding
		output      string
		wantRepeat  bool
		wantWorse   bool
		wantNoStill bool
	}{
		{
			name:       "same problem",
			output:     keep("low") + "\n" + still("1"),
			wantRepeat: true,
		},
		{
			name:       "number as a string",
			output:     keep("low") + "\n" + still(`"1"`),
			wantRepeat: true,
		},
		{
			name:      "same problem, now worse",
			output:    keep("high") + "\n" + still("1"),
			wantWorse: true,
		},
		{
			name:   "no finding named",
			output: keep("low") + "\n" + still("null"),
		},
		{
			name:   "not a number",
			output: keep("low") + "\n" + still(`"none"`),
		},
		{
			name:   "no such finding",
			output: keep("low") + "\n" + still("2"),
		},
		{
			name:    "a finding on other lines",
			finding: findings.Finding{File: "a.go", Line: 1},
			output:  keep("low") + "\n" + still("1"),
		},
		{
			name:    "a finding in another file",
			finding: findings.Finding{File: "b.go", Line: 7},
			output:  keep("low") + "\n" + still("1"),
		},
		{
			name:        "a thread that isn't still there",
			output:      keep("low") + "\n" + `{"thread":1,"verdict":"open","finding":1,"reason":"Can't tell."}`,
			wantNoStill: true,
		},
		{
			name:       "a point the reviews didn't record",
			prior:      []findings.Finding{{File: "a.go", Line: 4, Title: "Other"}},
			output:     keep("low") + "\n" + still("1"),
			wantRepeat: true,
		},
		{
			name: "another point with its title was dismissed",
			prior: []findings.Finding{
				{
					File:     "a.go",
					Line:     4,
					Title:    "Nil map",
					Severity: findings.Low,
				},
				{
					File:      "a.go",
					Line:      90,
					Title:     "Nil map",
					Severity:  findings.High,
					Dismissed: "👎",
				},
			},
			output:     keep("low") + "\n" + still("1"),
			wantRepeat: true,
		},
		{
			name:        "a thread verdict without a reason",
			output:      keep("low") + "\n" + `{"thread":1,"verdict":"still","finding":1,"evidence":"m[\"x\"] = 1"}`,
			wantNoStill: true,
		},
		{
			name:        "a thread verdict that quotes other code",
			output:      keep("low") + "\n" + `{"thread":1,"verdict":"still","finding":1,"evidence":"m[\"gone\"] = 1","reason":"m is written."}`,
			wantNoStill: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := tt.finding
			if f.File == "" {
				f.File, f.Line = "a.go", 7
			}
			f.Title, f.Severity = "Map may be nil", findings.Low
			thread := nilMapThread()
			thread.Point.Severity = findings.Low
			in := threadInput(thread)
			in.Prior = tt.prior
			if in.Prior == nil {
				in.Prior = []findings.Finding{{
					File:     "a.go",
					Line:     4,
					Title:    "Nil map",
					Severity: findings.Low,
					Commit:   postedOn,
				}}
			}
			calls := 0

			res, err := Run(t.Context(), fakeLLM{output: tt.output, calls: &calls}, in, []findings.Event{{Finding: &f}}, nil)

			require.NoError(t, err)
			got := res.Events[0].Finding
			assert.Equal(t, tt.wantRepeat, got.RaisedBefore != "")
			assert.Equal(t, tt.wantRepeat, got.Repeats != nil)
			assert.Equal(t, tt.wantWorse, got.Escalates != nil)
			assert.Empty(t, got.Doubt)
			assert.Empty(t, got.Dismissed)
			assert.Equal(t, !tt.wantNoStill, res.Still != nil)
			assert.Empty(t, res.Unreadable)
		})
	}
}

// The code of a thread whose lines didn't change is shown when a finding is
// in its file: what the check quotes from it can be verified like any other.
func TestApplyThreadsStillThereUnchanged(t *testing.T) {
	t.Parallel()

	thread := nilMapThread()
	thread.Elsewhere = true
	verdicts := parseThreadVerdicts(`{"thread":1,"verdict":"still","severity":"high","evidence":"m[\"x\"] = 1","reason":"m is written."}`)

	_, _, still := applyThreads(threadInput(thread), []findings.Finding{{File: "a.go", Line: 1}}, verdicts, "")
	assert.Equal(t, map[int]Still{0: {Reason: "m is written.", Severity: findings.High}}, still)
}

// Linking a finding to its thread names the thread, and doesn't bring back
// the suggestion the check found broken.
func TestRunLinkedFindingNamesItsThread(t *testing.T) {
	t.Parallel()

	thread := nilMapThread()
	thread.ID = "T1"
	thread.Point.Severity = findings.Low
	f := findings.Finding{
		File:       "a.go",
		Line:       7,
		Title:      "Map may be nil",
		Severity:   findings.Low,
		Suggestion: "x",
		Original:   "y",
	}
	calls := 0
	client := fakeLLM{
		calls: &calls,
		output: `{"id":1,"verdict":"keep","severity":"low","suggestion":"broken","evidence":"m[\"x\"] = 1","reason":"It panics."}` + "\n" +
			`{"thread":1,"verdict":"still","severity":"low","finding":1,"evidence":"m[\"x\"] = 1","reason":"m is written."}`,
	}

	res, err := Run(t.Context(), client, threadInput(thread), []findings.Event{{Finding: &f}}, nil)

	require.NoError(t, err)
	got := res.Events[0].Finding
	assert.NotEmpty(t, got.RaisedBefore)
	assert.Equal(t, "T1", got.Thread)
	assert.Empty(t, got.Suggestion)
	assert.Empty(t, got.Original)
}

// A finding the check already called a repeat gets the thread it named too,
// but only a thread of the point it repeats.
func TestRunRepeatNamesItsThread(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		severity      string
		title         string
		wantEscalated bool
		want          string
	}{
		{name: "repeat", severity: "low", title: "Nil map", want: "T1"},
		{name: "escalation", severity: "high", title: "Nil map", wantEscalated: true, want: "T1"},
		{name: "repeat of another point", severity: "low", title: "Other"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			thread := nilMapThread()
			thread.ID = "T1"
			in := threadInput(thread)
			in.Prior = []findings.Finding{{
				File:     "a.go",
				Line:     4,
				Title:    tt.title,
				Severity: findings.Low,
			}}
			f := findings.Finding{
				File:     "a.go",
				Line:     7,
				Title:    "Map may be nil",
				Severity: findings.Low,
			}
			calls := 0
			client := fakeLLM{
				calls: &calls,
				output: `{"id":1,"verdict":"drop","severity":"` + tt.severity + `","evidence":"m[\"x\"] = 1","reason":"Raised before (1): it panics."}` + "\n" +
					`{"thread":1,"verdict":"still","severity":"low","finding":1,"evidence":"m[\"x\"] = 1","reason":"m is written."}`,
			}

			res, err := Run(t.Context(), client, in, []findings.Event{{Finding: &f}}, nil)

			require.NoError(t, err)
			got := res.Events[0].Finding
			assert.Equal(t, tt.wantEscalated, got.Escalates != nil)
			assert.Equal(t, !tt.wantEscalated, got.RaisedBefore != "")
			assert.Equal(t, tt.want, got.Thread)
		})
	}
}

// A finding belongs to one thread: the first the check named it for.
func TestRunFindingKeepsItsFirstThread(t *testing.T) {
	t.Parallel()

	first, second := nilMapThread(), nilMapThread()
	first.ID, second.ID = "T1", "T2"
	still := func(thread string) string {
		return `{"thread":` + thread + `,"verdict":"still","severity":"low","finding":1,"evidence":"m[\"x\"] = 1","reason":"m is written."}`
	}

	for name, verdict := range map[string]string{
		"kept":   `{"id":1,"verdict":"keep","severity":"low","evidence":"m[\"x\"] = 1","reason":"It panics."}`,
		"repeat": `{"id":1,"verdict":"drop","severity":"low","evidence":"m[\"x\"] = 1","reason":"Raised before (1): it panics."}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			in := threadInput(first, second)
			in.Prior = []findings.Finding{
				{File: "a.go", Line: 4, Title: "Nil map", Severity: findings.Low},
				{File: "a.go", Line: 90, Title: "Nil map", Severity: findings.Low},
			}
			assert.Len(t, priorPoints(in.Prior), 1, "the check is shown one point for both")
			f := findings.Finding{
				File:     "a.go",
				Line:     7,
				Title:    "Map may be nil",
				Severity: findings.Low,
			}
			calls := 0
			client := fakeLLM{
				calls:  &calls,
				output: verdict + "\n" + still("1") + "\n" + still("2"),
			}

			res, err := Run(t.Context(), client, in, []findings.Event{{Finding: &f}}, nil)

			require.NoError(t, err)
			assert.Len(t, res.Still, 2, "both threads could take the finding")
			got := res.Events[0].Finding
			assert.NotEmpty(t, got.RaisedBefore)
			assert.Equal(t, "T1", got.Thread)
		})
	}
}
