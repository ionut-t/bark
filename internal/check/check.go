// Package check runs a second model call over the findings of a structured
// review and marks the ones that don't hold up against the code as doubted.
// The first pass sees the diff; the check also sees the new version of
// every file a finding points to (whole, or the lines around each finding
// for a long file) and related code from other files, and must quote the
// code a kept finding rests on. Doubted findings are set aside, not hidden, in case the check is
// wrong.
package check

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/ionut-t/bark/v2/internal/debuglog"
	"github.com/ionut-t/bark/v2/internal/enclosing"
	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/houserules"
	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/ionut-t/bark/v2/internal/prices"
	"github.com/ionut-t/bark/v2/internal/redact"
)

//go:embed check.md
var system string

// System returns the system prompt for the checking call.
func System() string { return system }

// Result is a review after the check.
type Result struct {
	// Events are the review's events, with Doubt set on every finding the
	// check didn't keep, and Unchecked on every one it gave no verdict on. A kept finding may have a new severity, or have
	// lost a suggestion the check found broken.
	Events []findings.Event
	// Checked is the number of findings the check gave a verdict on,
	// Doubted how many of those it doubted, and RaisedBefore how many it
	// found repeat a point raised before on the pull request (these have
	// RaisedBefore set instead of Doubt), and Dismissed how many it found
	// repeat a point dismissed on the pull request (Dismissed set instead).
	// Escalated is how many it found repeat a point raised before at a
	// lower severity: those are kept, with Escalates set.
	Checked, Doubted, RaisedBefore, Dismissed, Escalated int
	// Unchecked is the number of findings the check gave no verdict on;
	// they're kept as they are.
	Unchecked int
	// Fixed are the open threads of Input.Threads the check found fixed,
	// by index, with its reason.
	Fixed map[int]string
	// Open are the other threads of Input.Threads, by index, with why
	// they stay open: the check's reason, or why Bark didn't accept its
	// verdict.
	Open map[int]string
	// Still are the threads of Open whose problem the check found still
	// there, by index.
	Still map[int]Still
	// Usage is the check call's token usage, if the provider reported it
	// (also on a failed call, which may still be billed).
	Usage *llm.Usage
	// Unreadable are the lines of the check's answer that looked like a
	// verdict but couldn't be read as JSON (also when Run fails for want of
	// a verdict), trimmed.
	Unreadable []string
}

// Run checks the findings in events, and the open threads of in, with one
// call to client. Without either, it makes no call. If the call fails, or
// its answer has a verdict on none of the findings (an empty answer, say),
// or on none of the threads when there are no findings, the error is
// returned and events should be used as they are.
//
// in.Files should hold every file the findings point to that can be read;
// LoadFiles fills it.
//
// startLog, if not nil, is called with the prompts before the call and
// returns the BARK_DEBUG log to write the output to (or nil).
func Run(ctx context.Context, client llm.LLM, in Input, events []findings.Event, startLog func(system, prompt string) *debuglog.Log) (Result, error) {
	fs := findingsIn(events)
	if len(fs) == 0 && len(in.Threads) == 0 {
		return Result{Events: events}, nil
	}

	if in.ReviewPrompt == "" || !llm.SharesPrompts(client) {
		in.ReviewPrompt, in.ReviewCode, in.ReviewRelated = "", nil, nil
	}
	system := System() + git.FormatReviewNotes(in.Notes)
	resp, err := call(ctx, client, system, in, fs, startLog)
	if in.ReviewPrompt != "" && errors.Is(err, llm.ErrPromptTooLong) {
		// The review's prompt holds context the check's own layout leaves
		// out; without it, the check may fit.
		in.ReviewPrompt, in.ReviewCode, in.ReviewRelated = "", nil, nil
		resp, err = call(ctx, client, system, in, fs, startLog)
	}
	if err != nil {
		return Result{Usage: resp.Usage}, fmt.Errorf("error checking findings: %w", err)
	}

	verdicts, threadVerdicts := ParseVerdicts(resp.Content), parseThreadVerdicts(resp.Content)
	outcomes := Apply(in, fs, verdicts)
	// A verdict Bark couldn't read looks like none at all; say so.
	unreadable := eachVerdict(resp.Content, func(Verdict) {})
	unread := unreadableNote(len(unreadable))
	var noVerdict error
	switch {
	case len(fs) > 0 && !slices.ContainsFunc(outcomes, func(o Outcome) bool { return !o.Unchecked }):
		noVerdict = fmt.Errorf("the check gave no verdict on any of the %d finding(s)%s", len(fs), unread)
	case len(fs) == 0 && len(threadVerdicts) == 0:
		noVerdict = fmt.Errorf("the check gave no verdict on any of the %d open thread(s)%s", len(in.Threads), unread)
	}
	if noVerdict != nil {
		if resp.Truncated {
			noVerdict = fmt.Errorf("%w (its answer was cut off at the output limit)", noVerdict)
		}
		return Result{Usage: resp.Usage, Unreadable: unreadable}, noVerdict
	}
	res := Result{Events: make([]findings.Event, len(events)), Usage: resp.Usage, Unreadable: unreadable}
	fixed, open, still := applyThreads(in, fs, threadVerdicts, "the check gave no verdict"+unread)
	res.Still = still
	linkThreads(in, fs, outcomes, verdicts, threadVerdicts, still)
	res.Fixed, res.Open = withoutRepeated(fixed, open, in, fs, verdicts)
	i := 0
	for j, e := range events {
		if e.Finding != nil {
			o := outcomes[i]
			i++
			f := o.Finding
			if o.Unchecked {
				res.Unchecked++
				f.Unchecked = "it gave no verdict on this finding" + unread + "."
			} else {
				res.Checked++
			}
			switch {
			case o.Dismissed != "":
				res.Dismissed++
				f.Dismissed = o.Dismissed
			case o.RaisedBefore != "":
				res.RaisedBefore++
				f.RaisedBefore, f.RaisedAt, f.Repeats = o.RaisedBefore, o.RaisedAt, o.Repeats
			case f.Escalates != nil:
				res.Escalated++
			case !o.Kept:
				res.Doubted++
				f.Doubt = o.Reason
				if f.Doubt == "" {
					f.Doubt = "the check gave no reason"
				}
			}
			e.Finding = &f
		}
		res.Events[j] = e
	}
	return res, nil
}

// relatedToSend is in.Related without the pieces ReviewPrompt already shows,
// when the check sends it; Related itself stays whole, for the evidence.
func (in Input) relatedToSend() []piece.Piece {
	if in.ReviewPrompt == "" || len(in.ReviewRelated) == 0 {
		return in.Related
	}
	var out []piece.Piece
	for _, pc := range in.Related {
		if !slices.ContainsFunc(in.ReviewRelated, func(r piece.Piece) bool {
			return r.Path == pc.Path && r.Start == pc.Start && r.End == pc.End && slices.Equal(r.Lines, pc.Lines)
		}) {
			out = append(out, pc)
		}
	}
	return out
}

// call makes the check's call: with in.ReviewPrompt set, as a shared prompt
// before the check's own (see Input.ReviewPrompt).
func call(ctx context.Context, client llm.LLM, system string, in Input, fs []findings.Finding, startLog func(system, prompt string) *debuglog.Log) (llm.Response, error) {
	prompt := Prompt(in, fs)
	var log *debuglog.Log
	if startLog != nil {
		logged := prompt
		if in.ReviewPrompt != "" {
			logged = in.ReviewPrompt + "\n" + secondMessage + "\n" + prompt
		}
		log = startLog(system, logged)
	}
	ctx = log.Context(ctx)
	var resp llm.Response
	var err error
	if in.ReviewPrompt != "" {
		resp, err = llm.GenerateShared(ctx, client, system, in.ReviewPrompt, prompt)
	} else {
		resp, err = client.Generate(ctx, system, prompt)
	}
	log.Reason(resp.Reasoning)
	log.Write(resp.Content, resp.Usage)
	log.Finish(err)
	return resp, err
}

// LoadFiles reads every file the findings in events point to with read.
// Files that can't be read (deleted, binary or out of reach) are left out.
func LoadFiles(events []findings.Event, read func(path string) ([]byte, error)) map[string]string {
	return loadFiles(referencedFiles(findingsIn(events)), read)
}

func loadFiles(paths []string, read func(path string) ([]byte, error)) map[string]string {
	files := map[string]string{}
	for _, path := range paths {
		content, err := read(path)
		if err != nil || strings.IndexByte(string(content), 0) >= 0 {
			continue
		}
		files[path] = string(content)
	}
	return files
}

// Input is what the check needs besides the findings.
type Input struct {
	// Header is the author's context for the change: the branch, or the
	// pull request's title and description.
	Header string
	// Notes are Bark's own notes on the review (git.ReviewDiff.Notes),
	// which go in the system prompt, apart from the change.
	Notes string
	// Diff is the reviewed diff with new-side line numbers, as the first
	// pass saw it.
	Diff string
	// ReviewPrompt is the prompt the review was sent, which holds Header
	// and Diff. With a client that shares prompts (see llm.Sharer), Run
	// sends it whole as the check's first message, so the provider can read
	// it from the review's prompt cache, and Prompt leaves Header and Diff
	// out. Otherwise, or when the model can't take it (see
	// llm.ErrPromptTooLong), Run leaves it out.
	ReviewPrompt string
	// ReviewCode is the code in ReviewPrompt's context
	// (enclosing.Context.Code): when the check is sent ReviewPrompt,
	// evidence may quote it.
	ReviewCode []string
	// ReviewRelated is the related code ReviewPrompt shows
	// (enclosing.Context.Related): Prompt doesn't send a piece of Related
	// again that it shows the same.
	ReviewRelated []piece.Piece
	// Files maps a path to its full new-side content. Files that couldn't be
	// read are left out; their findings are checked against the diff alone.
	// Long files are cut to the lines around the findings (see excerpts).
	Files map[string]string
	// Related is code from other files around the findings: definitions of
	// what the findings' functions use, and their callers (see
	// enclosing.Related).
	Related []piece.Piece
	// Prior is what earlier reviews of the same pull request raised, oldest
	// first. The check drops a finding that repeats one of these points
	// (see priorPoints for what it's shown). A point with Dismissed set was
	// dismissed on the pull request; a repeat of it is marked Dismissed.
	Prior []findings.Finding
	// SameLines maps a finding, by its index among the findings, to a
	// dismissed point in Prior whose lines it's on, unchanged since. The
	// check is told, and decides whether it's the same problem.
	SameLines map[int]findings.Finding
	// HouseRules are the repository's own rules (see houserules.Rules.Text);
	// a finding that the change breaks one isn't a preference.
	HouseRules string
	// Instructions are the review instructions the reviewer followed
	// (.bark/review.md or --instructions); a finding of something they ask
	// to flag isn't a preference.
	Instructions string
	// Threads are open threads of Bark's inline comments whose code
	// changed since they were posted; the check says which are fixed
	// or still there. Their
	// files must be in Files, as the findings' are.
	Threads []Thread
}

// secondMessage separates, in the BARK_DEBUG log, the review's prompt the
// check was sent first from its own.
const secondMessage = "===== prompt, second message ====="

// reviewPromptIntro opens the check's own prompt when the review's prompt
// is sent before it.
const reviewPromptIntro = "The message above is the prompt the reviewer was given: the author's context, " +
	"the code context it had and, under \"Code to review\", the change as a diff " +
	"(every added and context line starts with its line number in the new file). " +
	"What follows is what you check its findings with.\n"

// Prompt builds the user prompt for checking fs. With in.ReviewPrompt set,
// it is the second message, after the review's prompt (see
// Input.ReviewPrompt): the header and diff are already there.
func Prompt(in Input, fs []findings.Finding) string {
	var b strings.Builder
	if in.ReviewPrompt != "" {
		b.WriteString(reviewPromptIntro)
	} else {
		if h := strings.TrimSpace(in.Header); h != "" {
			b.WriteString(h)
			b.WriteString("\n\n")
		}
		b.WriteString("## Diff\n\n")
		b.WriteString(in.Diff)
		if !strings.HasSuffix(in.Diff, "\n") {
			b.WriteString("\n")
		}
	}

	if ex := in.excerpts(fs); len(ex) > 0 {
		b.WriteString("\n## Files\n\nThe new version of each file the findings point to, with line numbers: " +
			"the whole file, or for a long file the lines around each finding. A file the diff adds whole isn't repeated here.\n")
		for _, e := range ex {
			e.write(&b)
		}
	}

	if rel := enclosing.FormatRelated(in.relatedToSend()); rel != "" {
		b.WriteString("\n")
		b.WriteString(rel)
	}

	if in.HouseRules != "" {
		b.WriteString("\n## House rules\n\nThe repository's own rules for contributors and coding agents.\n\n")
		b.WriteString(in.HouseRules)
		if !strings.HasSuffix(in.HouseRules, "\n") {
			b.WriteString("\n")
		}
	}

	if in.Instructions != "" {
		b.WriteString("\n## Review instructions\n\nThe instructions the reviewer followed: what this repository asks a review to look for.\n\n")
		b.WriteString(in.Instructions)
		if !strings.HasSuffix(in.Instructions, "\n") {
			b.WriteString("\n")
		}
	}

	if points := priorPoints(in.Prior); len(points) > 0 {
		b.WriteString("\n## Raised before on this pull request\n\n" +
			"Earlier reviews of this pull request already reported these points. Line numbers are from earlier commits.\n\n")
		for i, p := range points {
			dismissed := ""
			if p.Dismissed != "" {
				dismissed = " (dismissed on this pull request: won't fix)"
			}
			fmt.Fprintf(&b, "%d. `%s` %s: %s%s\n", i+1, location(p), oneLine(p.Title), findings.FirstSentence(p.Body), dismissed)
		}
	}

	numbers := map[string]int{}
	for i, p := range priorPoints(in.Prior) {
		numbers[priorKey(p)] = i + 1
	}
	if len(fs) > 0 {
		b.WriteString("\n## Findings\n\n")
	}
	for i, f := range fs {
		fmt.Fprintf(&b, "%d. %s\n", i+1, findingJSON(f))
		if p, ok := in.SameLines[i]; ok && numbers[priorKey(p)] > 0 {
			fmt.Fprintf(&b, "   Note: on the same lines as point %d (dismissed), which haven't changed since.\n", numbers[priorKey(p)])
		}
	}
	writeThreads(&b, in.Threads)
	return b.String()
}

// maxPriorPoints caps the points raised before that the check is shown, so
// a pull request with many review rounds doesn't make the prompt long.
const maxPriorPoints = 40

// priorPoints returns the points raised before that the check is shown and
// numbered by: each point once (the same file and title, in any case, is
// one point; its most recent copy is kept, dismissed if any copy was), the
// most recent maxPriorPoints. A point that a later review raised again at a
// higher severity (see Apply) takes that severity. A copy Bark resolved as
// fixed is left out: a
// finding that makes that point again is a regression, not a repeat. So is
// a copy the check doubted: it was never posted, so a finding that makes
// that point again is judged afresh and, if kept, posted with a thread.
func priorPoints(prior []findings.Finding) []findings.Finding {
	key := priorKey
	dismissed := map[string]string{}
	raised := map[string]findings.Severity{}
	for _, p := range prior {
		if p.Dismissed != "" {
			dismissed[key(p)] = p.Dismissed
		}

		// An escalation recorded with an off-scale severity is ignored here
		// and skipped in the dedup pass below, so it neither replaces the
		// earlier point's severity nor shadows the earlier point itself.
		if e := p.Escalates; e != nil && isScale(p.Severity) {
			k := key(findings.Finding{File: p.File, Title: e.Title})
			if raised[k] == "" || p.Severity.Raises(raised[k]) {
				raised[k] = p.Severity
			}
		}
	}
	seen := map[string]bool{}
	var out []findings.Finding
	for _, p := range slices.Backward(prior) {
		k := key(p)
		if p.File == "" || p.Fixed || p.Doubt != "" || (p.Escalates != nil && !isScale(p.Severity)) || seen[k] {
			continue
		}
		seen[k] = true
		if p.Dismissed == "" {
			p.Dismissed = dismissed[k]
		}
		if raised[k] != "" && raised[k].Raises(p.Severity) {
			p.Severity = raised[k]
		}
		out = append(out, p)
		if len(out) == maxPriorPoints {
			break
		}
	}
	slices.Reverse(out)
	return out
}

// priorKey identifies a point raised before: the same file and title, in
// any case, is one point.
func priorKey(p findings.Finding) string {
	return p.File + "\x00" + strings.ToLower(oneLine(p.Title))
}

// raisedBeforeRe matches the start of a drop reason that names the point
// raised before which the finding repeats (see check.md).
var raisedBeforeRe = regexp.MustCompile(`(?i)^\s*raised before\s*\((\d+)\)`)

// raisedBefore returns the point raised before that a drop reason names, if
// it's one of points and about the same file as f.
func raisedBefore(reason string, f findings.Finding, points []findings.Finding) (findings.Finding, bool) {
	m := raisedBeforeRe.FindStringSubmatch(reason)
	if m == nil {
		return findings.Finding{}, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n < 1 || n > len(points) || points[n-1].File != f.File {
		return findings.Finding{}, false
	}
	return points[n-1], true
}

// location is "file:line" or "file:line-end" for a point raised before.
func location(f findings.Finding) string {
	switch {
	case f.Line <= 0:
		return f.File
	case f.EndLine > f.Line:
		return fmt.Sprintf("%s:%d-%d", f.File, f.Line, f.EndLine)
	}
	return fmt.Sprintf("%s:%d", f.File, f.Line)
}

func referencedFiles(fs []findings.Finding) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range fs {
		if f.File != "" && !seen[f.File] {
			seen[f.File] = true
			out = append(out, f.File)
		}
	}
	sort.Strings(out)
	return out
}

// Limits on how much of the files the check sends, so a long file doesn't
// make the call slow, expensive or too big for the model. About 14 tokens
// per line of Go.
const (
	// wholeFileLines is the longest file sent whole.
	wholeFileLines = 1500
	// windowLines is how many lines before and after a finding are sent
	// from a file that isn't sent whole.
	windowLines = 150
	// maxSentLines caps the lines sent from all files together. Files that
	// don't fit are left out and their findings are checked against the
	// diff alone.
	maxSentLines = 4000
)

// excerpt is the part of a file the check is shown: ranges of 1-based,
// inclusive line numbers.
type excerpt struct {
	path   string
	lines  []string
	ranges [][2]int
}

func (e excerpt) write(b *strings.Builder) {
	fmt.Fprintf(b, "\n### %s\n\n", e.path)
	whole := len(e.ranges) == 1 && e.ranges[0] == [2]int{1, len(e.lines)}
	if !whole {
		fmt.Fprintf(b, "(%d lines; only the lines around the findings are shown)\n", len(e.lines))
	}
	for i, r := range e.ranges {
		if i > 0 || (!whole && r[0] > 1) {
			b.WriteString("...\n")
		}
		for n := r[0]; n <= r[1]; n++ {
			fmt.Fprintf(b, "%d\t%s\n", n, e.lines[n-1])
		}
	}
	if last := e.ranges[len(e.ranges)-1]; last[1] < len(e.lines) {
		b.WriteString("...\n")
	}
}

// excerpts picks what to show of the files fs and in's threads point to
// (see the package function excerpts), leaving out the files the diff adds
// whole: the diff already shows them in full, with line numbers.
func (in Input) excerpts(fs []findings.Finding) []excerpt {
	return excerpts(in.Files, shownFor(fs, in.Threads), addedWhole(in.Diff, in.Files))
}

// excerpts picks what to show of each file the findings point to, other
// than those in skip: the whole file up to wholeFileLines when it fits in
// what's left of maxSentLines, otherwise windowLines around each finding.
// Files are taken in path order; one whose windows don't fit in what's
// left of the budget either is left out.
func excerpts(files map[string]string, fs []findings.Finding, skip map[string]bool) []excerpt {
	var out []excerpt
	budget := maxSentLines
	for _, path := range referencedFiles(fs) {
		content, ok := files[path]
		if !ok || skip[path] {
			continue
		}
		lines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
		ranges := [][2]int{{1, len(lines)}}
		if len(lines) > wholeFileLines || len(lines) > budget {
			ranges = windows(fs, path, len(lines))
		}
		size := 0
		for _, r := range ranges {
			size += r[1] - r[0] + 1
		}
		if size > budget {
			continue
		}
		budget -= size
		out = append(out, excerpt{path: path, lines: lines, ranges: ranges})
	}
	return out
}

// addedWhole returns the paths in files that diff (with line numbers) adds
// whole: a new file, in one hunk, whose added lines are the file's lines.
// A new file the diff shows only part of, as when the diff limit cuts it,
// isn't one.
func addedWhole(diff string, files map[string]string) map[string]bool {
	out := map[string]bool{}
	var (
		file          string
		isNew, inHunk bool
		hunks         int
		lines         []string
		whole         = true
	)
	done := func() {
		content, ok := files[file]
		if ok && isNew && hunks == 1 && whole &&
			slices.Equal(lines, strings.Split(strings.TrimSuffix(content, "\n"), "\n")) {
			out[file] = true
		}
		file, isNew, inHunk, hunks, lines, whole = "", false, false, 0, nil, true
	}

	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			done()
		case !inHunk && l == "--- /dev/null":
			isNew = true
		case !inHunk && strings.HasPrefix(l, "+++ "):
			file = diffs.NewFilePath(l)
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
			hunks++
		case !inHunk || l == "" || strings.HasPrefix(l, "\\"):
			// A header line, the end of the diff, or "\ No newline at end
			// of file".
		default:
			if t := stripLineNumber(l); t != l && strings.HasPrefix(t, "+") {
				lines = append(lines, t[1:])
			} else {
				whole = false
			}
		}
	}
	done()
	return out
}

// windows returns the merged ranges within windowLines of the findings on
// path, in a file of n lines. Findings without a line get the top of the
// file.
func windows(fs []findings.Finding, path string, n int) [][2]int {
	var rs [][2]int
	for _, f := range fs {
		if f.File != path {
			continue
		}
		start, end := 1, 2*windowLines
		if f.Line > 0 {
			// A line past the end of the file (the model got it wrong, or
			// the file changed) gets the end of the file. Unclamped, start
			// would pass end and slicing the range would panic.
			first, last := min(f.Line, n), min(max(f.Line, f.EndLine), n)
			start, end = first-windowLines, last+windowLines
		}
		rs = append(rs, [2]int{max(start, 1), min(end, n)})
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })

	merged := rs[:1]
	for _, r := range rs[1:] {
		last := &merged[len(merged)-1]
		if r[0] <= last[1]+1 {
			last[1] = max(last[1], r[1])
			continue
		}
		merged = append(merged, r)
	}
	return merged
}

// findingJSON shows the model the neutral fields only; the persona's remark
// adds tone, not substance.
func findingJSON(f findings.Finding) string {
	original := ""
	if f.Suggestion != "" {
		original = f.Original
	}

	v := struct {
		File       string `json:"file"`
		Line       int    `json:"line,omitempty"`
		EndLine    int    `json:"end_line,omitempty"`
		Severity   string `json:"severity"`
		Category   string `json:"category,omitempty"`
		Title      string `json:"title"`
		Body       string `json:"body"`
		Original   string `json:"original,omitempty"`
		Suggestion string `json:"suggestion,omitempty"`
	}{
		File:       f.File,
		Line:       f.Line,
		EndLine:    f.EndLine,
		Severity:   string(f.Severity),
		Category:   f.Category,
		Title:      f.Title,
		Body:       f.Body,
		Original:   original,
		Suggestion: f.Suggestion,
	}

	out, _ := json.Marshal(v)
	return string(out)
}

// Verdict is the check's decision on one finding, or on one open thread.
type Verdict struct {
	ID int `json:"id"`
	// Thread is the number of the open thread a verdict is on, instead of
	// ID; its Verdict is "fixed", "still" or "open".
	Thread int `json:"thread"`
	// Finding is, on a thread still there, the number of the finding that
	// reports the same problem, or 0.
	Finding  findingNumber `json:"finding"`
	Verdict  string        `json:"verdict"`
	Severity string        `json:"severity"`
	// Suggestion is "ok" or "broken" for a kept finding (or a "Raised before" drop) with a suggestion.
	Suggestion string `json:"suggestion"`
	Evidence   string `json:"evidence"`
	Reason     string `json:"reason"`
}

// findingNumber is a finding's number, or 0 for anything that isn't one: it
// only adds to a verdict, so a bad one mustn't make the rest unreadable.
type findingNumber int

func (n *findingNumber) UnmarshalJSON(b []byte) error {
	i, err := strconv.Atoi(strings.Trim(string(b), `"`))
	if err != nil {
		i = 0
	}
	*n = findingNumber(i)
	return nil
}

// ParseVerdicts reads the check's output: JSON Lines, or a JSON array of
// verdicts (see eachVerdict). Lines that aren't verdicts are ignored; a
// later verdict for the same id replaces an earlier one.
func ParseVerdicts(output string) map[int]Verdict {
	out := map[int]Verdict{}
	eachVerdict(output, func(v Verdict) {
		if v.ID > 0 {
			out[v.ID] = v
		}
	})
	return out
}

// eachVerdict calls fn with each verdict of the check's output, in order,
// and returns what looked like one (a JSON object) but couldn't be read,
// trimmed.
//
// The output should be JSON Lines, but models also answer with a JSON
// array, on one line, pretty-printed or an object a line. So when the
// lines read no verdict, or leave some unread (as the lines of an array
// that end in a comma), a JSON array in the output is read instead, if
// there is one.
func eachVerdict(output string, fn func(Verdict)) (unreadable []string) {
	vs, unreadable := verdictLines(output)
	if len(vs) == 0 || len(unreadable) > 0 {
		avs, aunreadable, ok, arrayLine := verdictArray(output)
		switch {
		case ok:
			vs, unreadable = avs, aunreadable
		case len(vs) == 0 && len(unreadable) == 0 && arrayLine != "":
			// An array on one line, which the lines can't name.
			unreadable = []string{arrayLine}
		}
	}

	for _, v := range vs {
		fn(normalised(v))
	}

	return unreadable
}

// verdictLines reads the check's output as JSON Lines: each line that
// starts with "{" is a verdict. It returns the verdicts, in order, and the
// lines that couldn't be read, trimmed.
func verdictLines(output string) (vs []Verdict, unreadable []string) {
	for raw := range strings.SplitSeq(output, "\n") {
		s := strings.TrimSpace(raw)
		if !strings.HasPrefix(s, "{") {
			continue
		}

		var v Verdict
		if json.Unmarshal([]byte(s), &v) != nil && json.Unmarshal([]byte(escapeControl(s)), &v) != nil {
			unreadable = append(unreadable, s)
			continue
		}

		vs = append(vs, v)
	}

	return vs, unreadable
}

// verdictArray reads the first JSON array of objects in the check's
// output that starts a line (a fence or prose around it is skipped), and
// returns its verdicts, in order, and its objects that couldn't be read
// as one, on one line. ok is false without such an array; arrayLine is
// then the first line that starts one but couldn't be read, trimmed, or
// "".
func verdictArray(output string) (vs []Verdict, unreadable []string, ok bool, arrayLine string) {
	for i := 0; i < len(output); {
		end := strings.IndexByte(output[i:], '\n')
		if end < 0 {
			end = len(output)
		} else {
			end += i
		}
		line := strings.TrimSpace(output[i:end])
		if strings.HasPrefix(line, "[") {
			rest := strings.TrimLeft(output[i:], " \t")
			if elems, read := jsonArray(rest); read {
				vs, unreadable, ok = arrayVerdicts(elems)
				if ok {
					return vs, unreadable, true, ""
				}
			} else if arrayLine == "" && strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(line, "[")), "{") {
				arrayLine = line
			}
		}
		i = end + 1
	}
	return nil, nil, false, arrayLine
}

// jsonArray decodes the JSON array that s starts with, ignoring what
// follows it, and repairs raw control characters in its strings if it must.
func jsonArray(s string) ([]json.RawMessage, bool) {
	for _, s := range []string{s, escapeControl(s)} {
		var elems []json.RawMessage
		if json.NewDecoder(strings.NewReader(s)).Decode(&elems) == nil {
			return elems, true
		}
	}

	return nil, false
}

// arrayVerdicts reads the objects of an array as verdicts; ok is false
// when it has none.
func arrayVerdicts(elems []json.RawMessage) (vs []Verdict, unreadable []string, ok bool) {
	for _, e := range elems {
		if !bytes.HasPrefix(bytes.TrimSpace(e), []byte("{")) {
			continue
		}

		ok = true
		var v Verdict
		if json.Unmarshal(e, &v) != nil {
			var b bytes.Buffer
			if json.Compact(&b, e) != nil {
				b.Reset()
				b.Write(bytes.TrimSpace(e))
			}
			unreadable = append(unreadable, b.String())
			continue
		}
		vs = append(vs, v)
	}

	return vs, unreadable, ok
}

// normalised returns v with its verdict, severity and suggestion trimmed
// and in lower case.
func normalised(v Verdict) Verdict {
	v.Verdict = strings.ToLower(strings.TrimSpace(v.Verdict))
	v.Severity = strings.ToLower(strings.TrimSpace(v.Severity))
	v.Suggestion = strings.ToLower(strings.TrimSpace(v.Suggestion))
	return v
}

// unreadableNote says that n lines of the check's output looked like a
// verdict but couldn't be read, to follow "gave no verdict", or "" if none.
func unreadableNote(n int) string {
	switch n {
	case 0:
		return ""
	case 1:
		return "; 1 line of its answer couldn't be read as JSON"
	}
	return fmt.Sprintf("; %d lines of its answer couldn't be read as JSON", n)
}

// escapeControl escapes the control characters inside the strings of a
// JSON line. Models copy code with raw tabs into quoted evidence, which
// JSON doesn't allow.
func escapeControl(s string) string {
	var b strings.Builder
	inString, escaped := false, false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
		case inString && r == '\\':
			escaped = true
		case r == '"':
			inString = !inString
		case inString && r < 0x20:
			fmt.Fprintf(&b, "\\u%04x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Outcome is what happened to one finding.
type Outcome struct {
	Finding findings.Finding
	Kept    bool
	// Unchecked is true when the check gave no verdict for the finding; it
	// is kept, so a check that fails part way never hides a finding.
	Unchecked bool
	// Reason says why the finding was kept or dropped.
	Reason string
	// RaisedBefore is set when the finding was dropped as a repeat of a
	// point raised before: that point's title and location.
	RaisedBefore string
	// RaisedAt is that point's severity, if its review recorded one.
	RaisedAt findings.Severity
	// Repeats is that point.
	Repeats *findings.Finding
	// Dismissed is set instead of RaisedBefore when that point was
	// dismissed on the pull request.
	Dismissed string
}

// Apply decides each finding from the verdicts. A kept finding must come
// with evidence that appears in the diff or the files; otherwise it is
// dropped. A kept finding takes the check's severity, and loses its
// suggestion if the check found it broken.
//
// A finding dropped as a repeat of a point raised before is escalated (kept
// with Escalates set) only when the check itself gives a severity above the
// earlier point's and backs it with evidence from the code: what was posted
// understates it, and fail_on and the approval count it at the check's
// severity, with any broken suggestion stripped. Otherwise it stays a
// repeat, with its severity lowered to the check's or capped at the earlier
// point's. A repeat of a dismissed point stays dismissed, whatever its
// severity: someone decided not to fix it.
func Apply(in Input, fs []findings.Finding, verdicts map[int]Verdict) []Outcome {
	code := in.evidence(fs)
	points := priorPoints(in.Prior)
	out := make([]Outcome, len(fs))
	for i, f := range fs {
		v, ok := verdicts[i+1]
		switch {
		case !ok:
			out[i] = Outcome{Finding: f, Kept: true, Unchecked: true, Reason: "not checked"}
		case v.Verdict != "keep":
			out[i] = Outcome{Finding: f, Reason: v.Reason}
			if p, ok := raisedBefore(v.Reason, f, points); ok {
				out[i] = repeatOutcome(f, v, p, code)
			}
		case !code.contains(v.Evidence):
			out[i] = Outcome{Finding: f, Reason: "the check couldn't quote code that backs it"}
		default:
			if s := findings.Severity(v.Severity); isScale(s) {
				f.Severity = s
			}
			if v.Suggestion == "broken" {
				f.Suggestion, f.Original = "", ""
			}
			out[i] = Outcome{Finding: f, Kept: true, Reason: v.Reason}
		}
	}
	return out
}

// evidence is the code a verdict on one of findings may quote.
func (in Input) evidence(fs []findings.Finding) corpus {
	code := newCorpus(in.Diff, in.excerpts(fs), in.Related)
	if len(in.ReviewCode) > 0 {
		var review corpus
		review.addMasked(in.ReviewCode)
		code = code.with(review)
	}

	return code
}

// repeatOutcome is the outcome of a finding that repeats point, raised
// before, going by its verdict (see Apply). code is what the verdict's
// evidence is looked up in.
func repeatOutcome(finding findings.Finding, verdict Verdict, point findings.Finding, code corpus) Outcome {
	name := fmt.Sprintf("%s (`%s`)", oneLine(point.Title), location(point))
	if point.Dismissed != "" {
		return Outcome{Finding: finding, Reason: verdict.Reason, Dismissed: name}
	}

	severity := findings.Severity(verdict.Severity)
	backed := code.contains(verdict.Evidence)
	if isScale(severity) && severity.Raises(point.Severity) && backed {
		finding.Severity = severity
		if verdict.Suggestion == "broken" {
			finding.Suggestion, finding.Original = "", ""
		}
		point.Escalates = nil
		finding.Escalates = &point
		return Outcome{Finding: finding, Kept: true, Reason: verdict.Reason}
	}

	// A repeat takes the check's severity if it's no higher than the earlier
	// point's (raising the review's severity needs evidence), or only lowers
	// the finding's when the earlier point has no known severity; otherwise
	// it's capped at the earlier point's.
	if isScale(point.Severity) {
		withinEarlier := isScale(severity) && !severity.Raises(point.Severity)
		needsEvidence := severity.Raises(finding.Severity)

		if withinEarlier && (!needsEvidence || backed) {
			finding.Severity = severity
		} else if finding.Severity.Raises(point.Severity) {
			finding.Severity = point.Severity
		}
	} else if isScale(severity) && finding.Severity.Raises(severity) {
		finding.Severity = severity
	}

	return Outcome{
		Finding:      finding,
		Reason:       verdict.Reason,
		RaisedBefore: name,
		RaisedAt:     point.Severity,
		Repeats:      &point,
	}
}

func isScale(s findings.Severity) bool {
	switch s {
	case findings.Critical, findings.High, findings.Medium, findings.Low:
		return true
	}
	return false
}

// corpus is the code a verdict's evidence is looked up in: every line of the
// diff and of the files as the check was shown them, without line numbers,
// diff markers or surrounding whitespace. Secrets are masked, as they were
// in the prompt (see redact.Wrap), so evidence that quotes a placeholder is
// found.
type corpus struct {
	lines []string
}

func newCorpus(diff string, files []excerpt, related []piece.Piece) corpus {
	var c corpus
	diff, _ = redact.Mask(diff)
	for l := range strings.SplitSeq(diff, "\n") {
		l = stripLineNumber(l)
		c.add(l)
		// Without the diff marker too; the marker can't be told apart from
		// code that starts with "-" or "+" after the whitespace is gone.
		if l != "" && strings.ContainsAny(l[:1], "+-") {
			c.add(l[1:])
		}
	}
	for _, e := range files {
		for _, r := range e.ranges {
			c.addMasked(e.lines[r[0]-1 : r[1]])
		}
	}
	for _, pc := range related {
		c.addMasked(pc.Lines)
	}
	return c
}

// addMasked adds lines with their secrets masked, together, so a private
// key over several lines is masked whole.
func (c *corpus) addMasked(lines []string) {
	masked, _ := redact.Mask(strings.Join(lines, "\n"))
	for l := range strings.SplitSeq(masked, "\n") {
		c.add(l)
	}
}

func (c *corpus) add(l string) {
	if l = normalise(l); l != "" {
		c.lines = append(c.lines, l)
	}
}

// minEvidence is the shortest quoted line that counts as evidence; a lone
// "}" or ")" appears in every file and backs nothing.
const minEvidence = 3

// contains reports whether every line of evidence is part of some line of
// code, and at least one line is long enough to count. Models often trim a
// quoted line or quote only part of it, so a substring is enough. The raw
// and number-stripped normalised lines are tried before stripping diff
// markers so lines like "123456:", "123: x" or "10\t- x" still match.
func (c corpus) contains(evidence string) bool {
	found := false
	for raw := range strings.SplitSeq(evidence, "\n") {
		rawNorm := normalise(raw)
		if rawNorm == "" || elided(rawNorm) || numberedBlank(raw) {
			continue
		}

		if len(rawNorm) >= minEvidence && c.has(rawNorm) {
			found = true
			continue
		}

		numNorm := normalise(stripEvidenceNumber(raw))
		if numNorm != rawNorm && !elided(numNorm) && len(numNorm) >= minEvidence && c.has(numNorm) {
			found = true
			continue
		}

		l := normalise(stripEvidenceLine(raw))
		if l == "" || elided(l) || len(l) < minEvidence {
			continue
		}

		if !c.has(l) {
			return false
		}
		found = true
	}

	return found
}

// elided reports whether a line of evidence only marks lines the model
// left out.
func elided(l string) bool {
	return l == "..." || l == "…"
}

// with returns the lines of c and then of o, leaving c as it is.
func (c corpus) with(o corpus) corpus {
	return corpus{lines: append(slices.Clip(c.lines), o.lines...)}
}

func (c corpus) has(s string) bool {
	for _, l := range c.lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// stripLineNumber removes the line number NumberDiffLines puts before an
// added or context line, and the blank padding before a removed one.
func stripLineNumber(l string) string {
	t := strings.TrimLeft(l, " ")
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i > 0 && i < len(t) && t[i] == ' ' {
		return t[i+1:]
	}
	return t
}

// stripEvidenceLine removes a line number or diff marker the model copied
// along with the code despite being asked not to.
func stripEvidenceLine(l string) string {
	t := strings.TrimLeft(stripEvidenceNumber(l), " \t")
	if len(t) > 1 && (t[0] == '+' || t[0] == '-') && (t[1] == ' ' || t[1] == '\t') {
		t = t[1:]
	}
	return t
}

// numberedBlank reports whether a line of evidence is only a line number
// and whitespace (as normalise defines it, "\r" included): a quoted
// blank line, not code.
func numberedBlank(l string) bool {
	return normalise(stripEvidenceNumber(l)) == "" && strings.TrimFunc(l, func(r rune) bool {
		return (r >= '0' && r <= '9') || unicode.IsSpace(r)
	}) == ""
}

// stripEvidenceNumber removes a leading line number and its separator, if any.
func stripEvidenceNumber(l string) string {
	t := strings.TrimLeft(l, " ")
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i > 0 && i < len(t) && strings.ContainsRune("\t:| ", rune(t[i])) {
		return t[i+1:]
	}
	return l
}

// normalise collapses runs of whitespace so indentation and spacing
// differences don't matter.
func normalise(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// Review is a finished structured review to check.
type Review struct {
	Client     llm.LLM
	ReviewDiff git.ReviewDiff
	// Diff is the diff as the review saw it, with line numbers.
	Diff string
	// ReviewPrompt is the review's prompt, and ReviewCode and ReviewRelated
	// the code and related code in its context (see Input.ReviewPrompt).
	ReviewPrompt  string
	ReviewCode    []string
	ReviewRelated []piece.Piece
	// Persona, if set, is the reviewer's prompt; Revise then rewrites the
	// intro and verdict in its voice. Leave it empty when the review's own
	// intro and verdict have already been shown (streamed output).
	Persona string
	// ExtraFindings are findings Bark produced itself (such as hard-coded
	// secrets) that aren't sent to the check but stay in the review. Revise
	// includes them in its prompt so the rewritten intro and verdict account
	// for them, without triggering a rewrite on their own or duplicating
	// them in the returned events.
	ExtraFindings []findings.Event
	// Prior is what earlier reviews of the same pull request raised (see
	// Input.Prior); nil outside a pull request.
	Prior []findings.Finding
	// SameLines, if not nil, finds the findings on unchanged lines of a
	// dismissed point (see Input.SameLines).
	SameLines func([]findings.Finding) map[int]findings.Finding
	// HouseRules are the repository's own rules (see Input.HouseRules).
	HouseRules string
	// Instructions are the review instructions (see Input.Instructions).
	Instructions string
	// Threads are open threads to check for fixes (see Input.Threads).
	Threads []Thread
	// LogDir, Provider and Model are for the BARK_DEBUG log. OnLog, if not
	// nil, is told where the log is, or why it couldn't be started.
	LogDir, Provider, Model string
	OnLog                   func(path string, err error)
	// Pricing, if not nil, puts each call's cost in its BARK_DEBUG log.
	Pricing *prices.Pricing
}

// Run reads the files the findings in events point to and checks them (see
// the package function Run).
func (r Review) Run(ctx context.Context, events []findings.Event) (Result, error) {
	return Run(ctx, r.Client, r.input(ctx, findingsIn(events)), events, r.startLog("check"))
}

// input is the check's input for fs: the review's, with the files fs point
// to and code related to them.
func (r Review) input(ctx context.Context, fs []findings.Finding) Input {
	inDiff := findingsInDiff(fs, r.ReviewDiff.Diff)
	files := loadFiles(referencedFiles(shownFor(inDiff, r.Threads)), func(path string) ([]byte, error) {
		return r.ReviewDiff.NewSideFile(ctx, path)
	})
	in := Input{
		Header:        r.ReviewDiff.ContextHeader,
		Notes:         r.ReviewDiff.Notes,
		Diff:          r.Diff,
		ReviewPrompt:  r.ReviewPrompt,
		ReviewCode:    r.ReviewCode,
		ReviewRelated: r.ReviewRelated,
		Files:         files,
		Related:       related(ctx, r.ReviewDiff, r.ReviewDiff.Diff, inDiff, files),
		Prior:         r.Prior,
		HouseRules:    r.HouseRules,
		Instructions:  r.Instructions,
		Threads:       r.Threads,
	}
	if r.SameLines != nil {
		in.SameLines = r.SameLines(fs)
	}
	return in
}

// findingsInDiff returns the findings in fs whose file the diff changes.
// The file is written by the model, so it can be anything a prompt
// injection in the reviewed code asks for, such as "../../.aws/credentials"
// or a path that reaches another GitHub API endpoint. Only these findings'
// files are read; the others are checked against the diff alone, like
// findings in files that can't be read.
func findingsInDiff(fs []findings.Finding, diff string) []findings.Finding {
	changed := map[string]bool{}
	for _, p := range houserules.ChangedPaths(diff) {
		changed[p] = true
	}
	var out []findings.Finding
	for _, f := range fs {
		if changed[f.File] {
			out = append(out, f)
		}
	}
	return out
}

// relatedLines caps the related code the check is shown. Aimed at the
// findings, it was 14-120 lines on Bark's own pull requests.
const relatedLines = 300

// related finds code in other files around the lines fs point to (see
// enclosing.Related). Files the check is already shown are left out.
func related(ctx context.Context, repo piece.Repo, diff string, fs []findings.Finding, files map[string]string) []piece.Piece {
	focus := map[string][]int{}
	for _, f := range fs {
		if f.File == "" || f.Line <= 0 {
			continue
		}
		for l := f.Line; l <= max(f.Line, f.EndLine); l++ {
			focus[f.File] = append(focus[f.File], l)
		}
	}
	if len(focus) == 0 {
		return nil
	}
	skip := make(map[string]bool, len(files))
	for p := range files {
		skip[p] = true
	}
	return enclosing.Related(ctx, diff, repo, enclosing.RelatedOptions{MaxLines: relatedLines, Focus: focus, Skip: skip})
}

// Revises reports whether Revise would call the model for events: there's
// a persona to write in, and an intro or verdict that may rest on a finding
// the check doubted or lowered below minSeverity (NeedsRevision).
func (r Review) Revises(events []findings.Event, minSeverity findings.Severity) bool {
	return strings.TrimSpace(r.Persona) != "" && NeedsRevision(events, minSeverity)
}

// Revision is what Review.Revise did to a checked review's events.
type Revision struct {
	// Events are the review's events, with the intro and verdict rewritten
	// if Revised.
	Events []findings.Event

	// Revised reports whether the intro and verdict were rewritten.
	Revised bool

	// Usage is the rewrite call's token usage, or nil if it made none or
	// the provider reported none. A failed call may still report it.
	Usage *llm.Usage
}

// Revise rewrites the intro and verdict of a checked review in the
// persona's voice when the check doubted findings or lowered them below
// minSeverity (see the package function Revise). Without a persona, or
// with nothing doubted or dropped below minSeverity, it makes no call. On
// failure the events are returned unchanged, with the error.
func (r Review) Revise(ctx context.Context, events []findings.Event, minSeverity findings.Severity) (Revision, error) {
	if !r.Revises(events, minSeverity) {
		return Revision{Events: events}, nil
	}

	out, usage, err := Revise(ctx, r.Client, r.Persona, events, r.ExtraFindings, minSeverity, r.startLog("verdict"))
	return Revision{
		Events:  out,
		Revised: err == nil,
		Usage:   usage,
	}, err
}

func (r Review) startLog(kind string) func(system, prompt string) *debuglog.Log {
	return func(system, prompt string) *debuglog.Log {
		log, err := debuglog.Start(r.LogDir, kind, debuglog.Meta{
			Fields: []debuglog.Field{
				{Key: "provider", Value: r.Provider},
				{Key: "model", Value: r.Model},
			},
			System:  system,
			Prompt:  prompt,
			Pricing: r.Pricing,
		})
		if r.OnLog != nil && (err != nil || log != nil) {
			r.OnLog(log.Path(), err)
		}
		return log
	}
}

// Count returns the number of findings in events.
func Count(events []findings.Event) int {
	return len(findingsIn(events))
}

func findingsIn(events []findings.Event) []findings.Finding {
	var fs []findings.Finding
	for _, e := range events {
		if e.Finding != nil {
			fs = append(fs, *e.Finding)
		}
	}
	return fs
}
