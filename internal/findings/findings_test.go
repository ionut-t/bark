package findings

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		output string
		want   []Event
	}{
		{
			name:   "finding and verdict",
			output: `{"file":"a.go","line":3,"end_line":5,"severity":"high","category":"bug","title":"T","body":"B","suggestion":"x := 1","remark":"R"}` + "\n" + `{"type":"verdict","text":" Fine. "}` + "\n",
			want: []Event{
				{Finding: &Finding{File: "a.go", Line: 3, EndLine: 5, Severity: High, Category: "bug", Title: "T", Body: "B", Suggestion: "x := 1", Remark: "R"}},
				{Verdict: "Fine."},
			},
		},
		{
			name:   "intro, finding and verdict",
			output: `{"type":"intro","text":" What is this? "}` + "\n" + `{"file":"a.go","severity":"low","title":"T"}` + "\n" + `{"type":"verdict","text":"No."}`,
			want: []Event{
				{Intro: "What is this?"},
				{Finding: &Finding{File: "a.go", Severity: Low, Title: "T"}},
				{Verdict: "No."},
			},
		},
		{
			name:   "empty intro is skipped",
			output: `{"type":"intro","text":""}`,
			want:   nil,
		},
		{
			name:   "last line without newline",
			output: `{"type":"verdict","text":"ok"}`,
			want:   []Event{{Verdict: "ok"}},
		},
		{
			name:   "code fences and blank lines are skipped",
			output: "```jsonl\n\n" + `{"type":"verdict","text":"ok"}` + "\r\n```\n",
			want:   []Event{{Verdict: "ok"}},
		},
		{
			name:   "severity is lowercased, unknown values are kept and a missing one becomes medium",
			output: `{"file":"a.go","severity":"HIGH","title":"A"}` + "\n" + `{"file":"a.go","severity":" Nuclear ","title":"B"}` + "\n" + `{"file":"a.go","title":"C"}`,
			want: []Event{
				{Finding: &Finding{File: "a.go", Severity: High, Title: "A"}},
				{Finding: &Finding{File: "a.go", Severity: "nuclear", Title: "B"}},
				{Finding: &Finding{File: "a.go", Severity: Medium, Title: "C"}},
			},
		},
		{
			name:   "end_line not after line is dropped",
			output: `{"file":"a.go","line":4,"end_line":4,"severity":"low","title":"A"}`,
			want:   []Event{{Finding: &Finding{File: "a.go", Line: 4, Severity: Low, Title: "A"}}},
		},
		{
			name:   "empty verdict is skipped",
			output: `{"type":"verdict","text":"  "}`,
			want:   nil,
		},
		{
			name:   "free text is kept as text",
			output: "## Review\nLooks fine to me.\r\n",
			want:   []Event{{Text: "## Review"}, {Text: "Looks fine to me."}},
		},
		{
			name:   "invalid JSON is kept as text",
			output: `{"file":"a.go","title":` + "\n",
			want:   []Event{{Text: `{"file":"a.go","title":`}},
		},
		{
			name:   "a stray backtick after an intro, a finding or a verdict is ignored",
			output: `{"type":"intro","text":"Hi."}` + "`\n" + `{"file":"a.go","severity":"low","title":"T"}` + "`\n" + `{"type":"verdict","text":"ok"}` + "`",
			want: []Event{
				{Intro: "Hi."},
				{Finding: &Finding{File: "a.go", Severity: Low, Title: "T"}},
				{Verdict: "ok"},
			},
		},
		{
			name:   "backticks and spaces after the object are ignored",
			output: `{"type":"verdict","text":"ok"}` + " ``` \r\n",
			want:   []Event{{Verdict: "ok"}},
		},
		{
			name:   "other text after the object is kept as text",
			output: `{"type":"intro","text":"Hi."} and more` + "\n" + `{"type":"verdict","text":"ok"}` + "`x\n" + `{"type":"verdict","text":"ok"}.` + "`",
			want: []Event{
				{Text: `{"type":"intro","text":"Hi."} and more`},
				{Text: `{"type":"verdict","text":"ok"}` + "`x"},
				{Text: `{"type":"verdict","text":"ok"}.` + "`"},
			},
		},
		{
			name:   "object without title or body is kept as text",
			output: `{"foo":1}`,
			want:   []Event{{Text: `{"foo":1}`}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, Parse(tt.output))
		})
	}
}

// Chunk boundaries must not matter: feeding the output in any split gives the
// same events as parsing it whole.
func TestParserFeedAcrossChunks(t *testing.T) {
	t.Parallel()

	output := `{"file":"a.go","line":1,"severity":"low","title":"A","body":"x"}` + "\n" +
		"stray text\n" +
		`{"type":"verdict","text":"done"}`
	want := Parse(output)
	require.Len(t, want, 3)

	for size := 1; size <= len(output); size++ {
		var p Parser
		var got []Event
		for i := 0; i < len(output); i += size {
			got = append(got, p.Feed(output[i:min(i+size, len(output))])...)
		}
		got = append(got, p.Flush()...)
		require.Equal(t, want, got, "chunk size %d", size)
	}
}

// A stray backtick after a line parses like the clean line, in any split.
func TestParserFeedTrailingBacktick(t *testing.T) {
	t.Parallel()

	clean := `{"type":"intro","text":"Hi."}` + "\n" +
		`{"file":"a.go","line":1,"severity":"low","title":"A","body":"x"}` + "\n" +
		`{"type":"verdict","text":"done"}`
	want := Parse(clean)
	require.Len(t, want, 3)

	output := strings.ReplaceAll(clean, "}\n", "}`\n") + "`"
	for size := 1; size <= len(output); size++ {
		var p Parser
		var got []Event
		for i := 0; i < len(output); i += size {
			got = append(got, p.Feed(output[i:min(i+size, len(output))])...)
		}
		got = append(got, p.Flush()...)
		require.Equal(t, want, got, "chunk size %d", size)
	}
}

// A line is reported as soon as its newline arrives, not at the end.
func TestParserFeedEmitsCompleteLines(t *testing.T) {
	t.Parallel()

	var p Parser
	assert.Empty(t, p.Feed(`{"file":"a.go","severity":"low",`))
	assert.Equal(t, []Event{{Finding: &Finding{File: "a.go", Severity: Low, Title: "A"}}}, p.Feed(`"title":"A"}`+"\n{"))
	assert.Equal(t, []Event{{Text: "{"}}, p.Flush())
	assert.Empty(t, p.Flush())
}

func TestMarkdown(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		events []Event
		want   string
	}{
		{
			name: "full finding",
			events: []Event{{Finding: &Finding{
				File: "cmd/review.go", Line: 3, EndLine: 4, Severity: High, Category: "bug",
				Title: "Nil map write", Body: "m is nil.", Suggestion: "m := map[string]int{}\n", Remark: "Illogical.",
			}}},
			want: "### [HIGH · bug] Nil map write\n\n" +
				"`cmd/review.go:3-4`\n\n" +
				"m is nil.\n\n" +
				"```go\nm := map[string]int{}\n```\n\n" +
				"> _Illogical._\n\n",
		},
		{
			name:   "finding without line or category",
			events: []Event{{Finding: &Finding{File: "README", Severity: Low, Title: "Typo"}}},
			want:   "### [LOW] Typo\n\n`README`\n\n",
		},
		{
			name:   "suggestion containing a fence gets a longer fence",
			events: []Event{{Finding: &Finding{File: "a.md", Line: 1, Severity: Low, Title: "T", Suggestion: "```go\n```"}}},
			want:   "### [LOW] T\n\n`a.md:1`\n\n````markdown\n```go\n```\n````\n\n",
		},
		{
			name:   "intro",
			events: []Event{{Intro: "Oh dear.\n\nWhere to start."}},
			want:   "Oh dear.\n\nWhere to start.\n\n",
		},
		{
			name:   "unknown severity is shown as written",
			events: []Event{{Finding: &Finding{File: "a.go", Severity: "nuclear", Category: "bug", Title: "T"}}},
			want:   "### [NUCLEAR · bug] T\n\n`a.go`\n\n",
		},
		{
			name:   "verdict and text",
			events: []Event{{Text: "raw"}, {Verdict: "Ship it."}},
			want:   "raw\n## Verdict\n\nShip it.\n\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, Markdown(tt.events))
		})
	}
}

// Rendering batch by batch must equal rendering everything at once, since the
// TUI and --stream append each batch as it arrives.
func TestMarkdownIsAppendable(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Intro: "i"},
		{Finding: &Finding{File: "a.go", Line: 1, Severity: Low, Title: "A"}},
		{Text: "x"},
		{Verdict: "v"},
	}
	var b strings.Builder
	for _, e := range events {
		b.WriteString(Markdown([]Event{e}))
	}
	assert.Equal(t, Markdown(events), b.String())
}

func TestMarkdownMovesDoubtedFindingsBeforeVerdict(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Intro: "i"},
		{Finding: &Finding{File: "a.go", Line: 1, Severity: High, Category: "bug", Title: "Kept"}},
		{Finding: &Finding{File: "b.go", Line: 2, EndLine: 3, Severity: Low, Category: "design", Title: "Doubted",
			Body: "b", Doubt: "A preference,\n  not a defect."}},
		{Finding: &Finding{Severity: Medium, Title: "Nowhere", Doubt: "Can't happen."}},
		{Verdict: "v"},
	}

	want := "i\n\n" +
		"### [HIGH · bug] Kept\n\n`a.go:1`\n\n" +
		"## Doubted by Bark's check\n\n" +
		"A second pass checked these findings against the code and doubts them. They are listed in case it's wrong.\n\n" +
		"- **[LOW · design] Doubted** `b.go:2-3`\n  A preference, not a defect.\n" +
		"- **[MEDIUM] Nowhere**\n  Can't happen.\n\n" +
		"## Verdict\n\nv\n\n"
	assert.Equal(t, want, Markdown(events))
}

func TestMarkdownDoubtedFindingsWithoutVerdict(t *testing.T) {
	t.Parallel()

	got := Markdown([]Event{{Finding: &Finding{File: "a.go", Severity: Low, Title: "T", Doubt: "No."}}})
	assert.True(t, strings.HasPrefix(got, "## Doubted by Bark's check\n\n"))
	assert.True(t, strings.HasSuffix(got, "- **[LOW] T** `a.go`\n  No.\n\n"))
}

func TestCheckReport(t *testing.T) {
	t.Parallel()

	kept := Event{Finding: &Finding{File: "a.go", Line: 1, Severity: High, Title: "Kept"}}
	doubted := Event{Finding: &Finding{File: "b.go", Line: 2, Severity: Low, Title: "Doubted", Doubt: "No."}}

	tests := []struct {
		name    string
		events  []Event
		checked int
		want    string
	}{
		{name: "nothing checked", events: []Event{kept}, checked: 0, want: ""},
		{name: "one kept", events: []Event{kept}, checked: 1,
			want: "## Bark's check\n\nA second pass checked 1 finding against the code and kept it.\n\n"},
		{name: "all kept", events: []Event{kept, kept}, checked: 2,
			want: "## Bark's check\n\nA second pass checked 2 findings against the code and kept them all.\n\n"},
		{name: "some doubted", events: []Event{{Intro: "i"}, kept, doubted, {Verdict: "v"}}, checked: 2,
			want: "## Bark's check\n\nA second pass checked 2 findings against the code and doubts 1:\n\n" +
				"- **[LOW] Doubted** `b.go:2`\n  No.\n\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, CheckReport(tt.events, tt.checked, ""))
		})
	}
}

func TestCheckReportWithLoweredBelowMinSeverity(t *testing.T) {
	t.Parallel()

	kept := Event{Finding: &Finding{File: "a.go", Line: 1, Severity: High, Title: "Kept"}}
	lowered := Event{Finding: &Finding{File: "b.go", Line: 2, Severity: Low, Category: "bug", Title: "Nil map"}}
	loweredMed := Event{Finding: &Finding{File: "c.go", Line: 3, Severity: Medium, Title: "Minor"}}
	doubted := Event{Finding: &Finding{File: "d.go", Line: 4, Severity: High, Title: "Doubted", Doubt: "No."}}

	assert.Equal(t, "## Bark's check\n\nA second pass checked 1 finding against the code. "+
		"1 was lowered below high severity and left out:\n\n"+
		"- **[LOW · bug] Nil map** `b.go:2`\n\n",
		CheckReport([]Event{lowered}, 1, High))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 2 findings against the code. "+
		"2 were lowered below high severity and left out:\n\n"+
		"- **[LOW · bug] Nil map** `b.go:2`\n"+
		"- **[MEDIUM] Minor** `c.go:3`\n\n",
		CheckReport([]Event{lowered, loweredMed}, 2, High))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 3 findings against the code and doubts 1:\n\n"+
		"- **[HIGH] Doubted** `d.go:4`\n  No.\n\n"+
		"1 was lowered below high severity and left out:\n\n"+
		"- **[LOW · bug] Nil map** `b.go:2`\n\n",
		CheckReport([]Event{kept, doubted, lowered}, 3, High))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 1 finding against the code and kept it.\n\n",
		CheckReport([]Event{kept}, 1, High))

	loweredRepeat := Event{
		Finding: &Finding{
			File:         "c.go",
			Line:         3,
			Severity:     Low,
			Title:        "Again",
			RaisedBefore: "Earlier (`c.go:3`)",
		},
	}
	highRepeat := Event{
		Finding: &Finding{
			File:         "c.go",
			Line:         5,
			Severity:     High,
			Title:        "Still high",
			RaisedBefore: "Earlier high (`c.go:5`)",
		},
	}
	loweredDismissed := Event{
		Finding: &Finding{
			File:      "d.go",
			Line:      4,
			Severity:  Low,
			Title:     "Won't fix",
			Dismissed: "Earlier (`d.go:4`)",
		},
	}

	assert.Equal(t, "## Bark's check\n\nA second pass checked 2 findings against the code. "+
		"1 was raised before on this pull request:\n\n"+
		"- **[LOW] Again** `c.go:3`\n  Same point as: Earlier (`c.go:3`); also left out below high severity\n\n",
		CheckReport([]Event{kept, loweredRepeat}, 2, High))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 2 findings against the code. "+
		"1 was raised before on this pull request:\n\n"+
		"- **[HIGH] Still high** `c.go:5`\n  Same point as: Earlier high (`c.go:5`)\n\n",
		CheckReport([]Event{kept, highRepeat}, 2, High))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 2 findings against the code. "+
		"1 was dismissed on this pull request:\n\n"+
		"- **[LOW] Won't fix** `d.go:4`\n  Dismissed point: Earlier (`d.go:4`); also left out below high severity\n\n",
		CheckReport([]Event{kept, loweredDismissed}, 2, High))
}

func TestMarkdownMovesRaisedBeforeFindingsBeforeVerdict(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Intro: "i"},
		{Finding: &Finding{File: "a.go", Line: 1, Severity: High, Category: "bug", Title: "Kept"}},
		{Finding: &Finding{File: "b.go", Line: 2, Severity: Low, Title: "Doubted", Doubt: "No."}},
		{Finding: &Finding{File: "c.go", Line: 89, Severity: Medium, Category: "error-handling", Title: "Ignored error",
			RaisedBefore: "Ignored JSON unmarshal error (`c.go:88`)"}},
		{Verdict: "v"},
	}

	want := "i\n\n" +
		"### [HIGH · bug] Kept\n\n`a.go:1`\n\n" +
		"## Doubted by Bark's check\n\n" +
		"A second pass checked these findings against the code and doubts them. They are listed in case it's wrong.\n\n" +
		"- **[LOW] Doubted** `b.go:2`\n  No.\n\n" +
		"## Raised before on this pull request\n\n" +
		"An earlier review of this pull request already raised these, so they aren't repeated as findings.\n\n" +
		"- **[MEDIUM · error-handling] Ignored error** `c.go:89`\n  Same point as: Ignored JSON unmarshal error (`c.go:88`)\n\n" +
		"## Verdict\n\nv\n\n"
	assert.Equal(t, want, Markdown(events))
}

func TestCheckReportWithRaisedBefore(t *testing.T) {
	t.Parallel()

	kept := Event{Finding: &Finding{File: "a.go", Line: 1, Severity: High, Title: "Kept"}}
	doubted := Event{Finding: &Finding{File: "b.go", Line: 2, Severity: Low, Title: "Doubted", Doubt: "No."}}
	repeat := Event{Finding: &Finding{File: "c.go", Line: 3, Severity: Low, Title: "Again", RaisedBefore: "Earlier (`c.go:3`)"}}

	assert.Equal(t, "## Bark's check\n\nA second pass checked 2 findings against the code. "+
		"1 was raised before on this pull request:\n\n"+
		"- **[LOW] Again** `c.go:3`\n  Same point as: Earlier (`c.go:3`)\n\n",
		CheckReport([]Event{kept, repeat}, 2, ""))

	assert.Equal(t, "## Bark's check\n\nA second pass checked 3 findings against the code and doubts 1:\n\n"+
		"- **[LOW] Doubted** `b.go:2`\n  No.\n\n"+
		"1 was raised before on this pull request:\n\n"+
		"- **[LOW] Again** `c.go:3`\n  Same point as: Earlier (`c.go:3`)\n\n",
		CheckReport([]Event{kept, doubted, repeat}, 3, ""))
}

func TestFindingSetAside(t *testing.T) {
	t.Parallel()

	assert.False(t, Finding{Title: "t"}.SetAside())
	assert.True(t, Finding{Doubt: "no"}.SetAside())
	assert.True(t, Finding{RaisedBefore: "earlier"}.SetAside())
	assert.False(t, Finding{Unchecked: "it failed."}.SetAside(), "an unchecked finding is posted as usual")
}

// A finding Bark's check didn't check stays where it is, in both renderings,
// with a note saying so.
func TestMarkdownUnchecked(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Finding: &Finding{File: "a.go", Line: 2, Severity: High, Title: "Nil map", Body: "b", Unchecked: "it gave no verdict on this finding."}},
		{Verdict: "Fix it."},
	}
	want := "### [HIGH] Nil map\n\n" +
		"> **Not checked by Bark's check:** it gave no verdict on this finding.\n\n" +
		"`a.go:2`\n\nb\n\n" +
		"## Verdict\n\nFix it.\n\n"
	assert.Equal(t, want, Markdown(events))
	assert.Equal(t, want, MarkedMarkdown(events))
}

// A finding that repeats a point raised before at a lower severity isn't
// set aside: it stays where it is, in both renderings, with a note.
func TestMarkdownEscalated(t *testing.T) {
	t.Parallel()

	f := Finding{File: "a.go", Line: 2, Severity: High, Title: "Prompt injection", Body: "b",
		Escalates: &Finding{File: "a.go", Line: 3, EndLine: 4, Severity: Low, Title: "Odd comment"}}
	assert.False(t, f.SetAside())
	events := []Event{{Finding: &f}, {Verdict: "Fix it."}}
	want := "### [HIGH] Prompt injection\n\n" +
		"> **Raised before at a lower severity:** Odd comment (`a.go:3-4`), raised as low\n\n" +
		"`a.go:2`\n\nb\n\n" +
		"## Verdict\n\nFix it.\n\n"
	assert.Equal(t, want, Markdown(events))
	assert.Equal(t, want, MarkedMarkdown(events))
	assert.Empty(t, Escalated(Finding{Title: "t"}))
}

func TestMarkUnchecked(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Intro: "Hi."},
		{Finding: &Finding{Title: "A"}},
		{Finding: &Finding{Title: "B"}},
		{Verdict: "Bye."},
	}
	got := MarkUnchecked(events, "it failed.")
	assert.Equal(t, []Event{
		{Intro: "Hi."},
		{Finding: &Finding{Title: "A", Unchecked: "it failed."}},
		{Finding: &Finding{Title: "B", Unchecked: "it failed."}},
		{Verdict: "Bye."},
	}, got)
	assert.Empty(t, events[1].Finding.Unchecked, "the events passed in are left alone")
}

func TestFirstSentence(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("a", 300)
	tests := []struct {
		name, in, want string
	}{
		{name: "first of several", in: "m may be nil. It panics.", want: "m may be nil."},
		{name: "one sentence", in: "m may be nil.", want: "m may be nil."},
		{name: "joined onto one line", in: "m may\n  be nil.\nIt panics.", want: "m may be nil."},
		{name: "empty", in: "", want: ""},
		{name: "cut when long", in: long, want: strings.Repeat("a", maxSentence) + "…"},
		{name: "cut on a rune boundary", in: strings.Repeat("a", maxSentence-1) + "é and more", want: strings.Repeat("a", maxSentence-1) + "…"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, FirstSentence(tt.in))
		})
	}
}

// MarkedMarkdown keeps every finding where it was and marks the ones Bark's
// check set aside under their heading, so a review already shown can be
// marked without anything in it moving.
func TestMarkedMarkdown(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Finding: &Finding{File: "a.go", Line: 2, Severity: High, Title: "Nil map", Body: "b", Doubt: "m is\nnever nil."}},
		{Finding: &Finding{File: "b.go", Severity: Low, Title: "Typo", Body: "t"}},
		{Finding: &Finding{File: "c.go", Line: 7, Severity: Low, Title: "Name", Body: "n", RaisedBefore: "Rename x (`c.go:7`)"}},
		{Verdict: "Fix it."},
	}

	assert.Equal(t, "### [HIGH] Nil map\n\n"+
		"> **Doubted by Bark's check:** m is never nil.\n\n"+
		"`a.go:2`\n\nb\n\n"+
		"### [LOW] Typo\n\n`b.go`\n\nt\n\n"+
		"### [LOW] Name\n\n"+
		"> **Raised before on this pull request:** Rename x (`c.go:7`)\n\n"+
		"`c.go:7`\n\nn\n\n"+
		"## Verdict\n\nFix it.\n\n", MarkedMarkdown(events))
}

// Without anything set aside, MarkedMarkdown is the review as it streamed.
func TestMarkedMarkdownMatchesMarkdown(t *testing.T) {
	t.Parallel()

	events := []Event{
		{Intro: "Hi."},
		{Finding: &Finding{File: "b.go", Severity: Low, Title: "Typo", Body: "t", Remark: "Tsk."}},
		{Text: "stray"},
		{Verdict: "Fine."},
	}
	assert.Equal(t, Markdown(events), MarkedMarkdown(events))
}

// Models sometimes put their own severity tag in a finding's title, on top
// of the severity field; Bark's heading already shows it.
func TestCleanTitle(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"[major] Non-atomic reply", "Non-atomic reply"},
		{"[Minor]  Missing ellipsis", "Missing ellipsis"},
		{"[HIGH · bug] Nil map", "Nil map"},
		{"[high][bug] Nil map", "Nil map"},
		{"[critical: security] Token leak", "Token leak"},
		{"(nit) Typo", "Typo"},
		{"[WIP] Not a severity", "[WIP] Not a severity"},
		{"[]byte escapes", "[]byte escapes"},
		{"Nil map [major]", "Nil map [major]"},
		{"[major]", "[major]"},
		{"  Spaced  ", "Spaced"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, CleanTitle(tt.in))
		})
	}
}

func TestParseCleansTitle(t *testing.T) {
	t.Parallel()

	events := Parse(`{"file":"a.go","line":1,"severity":"low","title":"[minor] Missing ellipsis","body":"b"}`)
	require.Len(t, events, 1)
	require.NotNil(t, events[0].Finding)
	assert.Equal(t, "Missing ellipsis", events[0].Finding.Title)
}
