package check

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/redact"
)

// Thread is an open thread of one of Bark's inline comments from an earlier
// review of the pull request, whose code changed since (or, if Elsewhere,
// didn't). The check says whether the point it raised is fixed, and Bark
// resolves it if so, or still there.
type Thread struct {
	// ID identifies the thread; a finding linked to it gets it (see
	// linkThreads).
	ID string
	// Point is what the comment raised: its file, title and body, and the
	// lines it covered (Line to EndLine) on Commit, the commit it was
	// posted on.
	Point findings.Finding
	// Line and EndLine are where those lines, or the lines that replaced
	// them, are in the new version of the file; 0 when nothing is left of
	// them.
	Line, EndLine int
	// Before is the file at Point.Commit. A thread is found fixed only
	// with evidence that wasn't in it (showsChange).
	Before string
	// Elsewhere is true when the lines the point was about didn't change:
	// a fix, if there is one, is elsewhere in the diff, which then holds
	// every change since the point was raised. Its file isn't shown, and
	// it is found fixed only with evidence from lines the diff adds.
	Elsewhere bool
	// DiffIsNew is true when the diff starts at Point.Commit or after it, so
	// every change in it was made since the point was raised. Otherwise code
	// quoted from another file doesn't show a fix: Before can't say whether
	// it was there.
	DiffIsNew bool
}

// Still is what the check says of a thread whose problem is still there.
type Still struct {
	// Reason says why it's still there.
	Reason string
	// Severity is how severe the problem is now, or "" if the check didn't
	// say.
	Severity findings.Severity
}

// at is where t's code is now, as a finding, so the check is shown the
// lines around it.
func (t Thread) at() findings.Finding {
	return findings.Finding{File: t.Point.File, Line: t.Line, EndLine: t.EndLine}
}

// shownFor is what the check is shown files for: the findings, and where
// the code of the open threads is now.
func shownFor(fs []findings.Finding, threads []Thread) []findings.Finding {
	if len(threads) == 0 {
		return fs
	}
	out := append([]findings.Finding(nil), fs...)
	for _, t := range threads {
		if !t.Elsewhere {
			out = append(out, t.at())
		}
	}
	return out
}

// writeThreads adds the open threads to the prompt: each point, the code
// it was about then, and where that code is now.
func writeThreads(b *strings.Builder, threads []Thread) {
	if len(threads) == 0 {
		return
	}
	b.WriteString("\n## Open threads\n\n" +
		"Earlier reviews of this pull request posted these points as inline comments, which are still open. " +
		"The code each was about has changed since, unless it says it's unchanged. Line numbers under \"Then\" are from the commit the point was raised on.\n\n")
	for i, t := range threads {
		p := t.Point
		severity := ""
		if p.Severity != "" {
			severity = fmt.Sprintf("[%s] ", p.Severity)
		}
		fmt.Fprintf(b, "%d. `%s` %s%s: %s\n", i+1, location(p), severity, findings.OneLine(p.Title), findings.OneLine(p.Body))
		if old := linesOf(t.Before, p.Line, max(p.EndLine, p.Line)); old != "" {
			fence := "```"
			for strings.Contains(old, fence) {
				fence += "`"
			}
			fmt.Fprintf(b, "   Then, at `%s`:\n   %s\n", p.Commit[:min(7, len(p.Commit))], fence)
			for l := range strings.SplitSeq(strings.TrimSuffix(old, "\n"), "\n") {
				fmt.Fprintf(b, "   %s\n", l)
			}
			fmt.Fprintf(b, "   %s\n", fence)
		}
		unchanged := ""
		if t.Elsewhere {
			unchanged = ", unchanged; a fix would be in lines the diff adds elsewhere"
		}
		switch {
		case t.Line <= 0:
			b.WriteString("   Now: nothing is left of those lines.\n")
		case t.EndLine > t.Line:
			fmt.Fprintf(b, "   Now: lines %d-%d of the new %s%s.\n", t.Line, t.EndLine, p.File, unchanged)
		default:
			fmt.Fprintf(b, "   Now: line %d of the new %s%s.\n", t.Line, p.File, unchanged)
		}
	}
}

// linesOf returns lines start..end of file, each after its number and a
// tab, or "" if file has none of them.
func linesOf(file string, start, end int) string {
	if file == "" || start <= 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSuffix(file, "\n"), "\n")
	var b strings.Builder
	for n := start; n <= min(end, len(lines)); n++ {
		fmt.Fprintf(&b, "%d\t%s\n", n, lines[n-1])
	}
	return b.String()
}

// parseThreadVerdicts reads the check's verdicts on open threads from its
// output (JSON Lines, or a JSON array; see eachVerdict), by thread number. A later verdict for the same
// thread replaces an earlier one.
func parseThreadVerdicts(output string) map[int]Verdict {
	out := map[int]Verdict{}
	eachVerdict(output, func(v Verdict) {
		if v.Thread > 0 {
			out[v.Thread] = v
		}
	})
	return out
}

// Why a thread the check called fixed stays open, when what it quoted
// doesn't show a change.
const (
	alreadyThere = "the check called it fixed, but the code it quoted was already there when the point was raised"
	notKnownNew  = "the check called it fixed, but Bark can't tell that any of the code it quoted is new since the point was raised"
)

// applyThreads returns the open threads of in that the verdicts find fixed,
// by index, with the check's reason, and why each other thread stays open.
// A thread is fixed only with a reason, and with evidence quoted from the
// new code the check was shown (the files, around fs and the threads, the
// related code, and the lines the diff adds to the thread's file, as a fix
// often adds a helper far from the thread) that changed since the point
// was raised (showsChange): the code that fixes it, not code that was
// already there. A thread whose lines didn't change (Thread.Elsewhere) is fixed
// only with evidence from lines the diff adds.
//
// still are the open threads the check found still there: with a reason, and
// with evidence quoted from the thread's file as it is now, not just because
// the check couldn't tell.
//
// noVerdict is the reason a thread the check gave no verdict on stays open.
func applyThreads(in Input, fs []findings.Finding, verdicts map[int]Verdict, noVerdict string) (fixed, open map[int]string, still map[int]Still) {
	if len(in.Threads) == 0 {
		return nil, nil, nil
	}

	shown := in.excerpts(fs)
	now := newCorpus("", shown, in.Related)
	added, removed := changedLines(in.Diff)
	// The files the diff adds whole aren't in the excerpts, but the check
	// sees them all in the diff.
	whole := addedWhole(in.Diff, in.Files)
	for _, p := range referencedFiles(shownFor(fs, in.Threads)) {
		if whole[p] {
			now = now.with(added[p])
		}
	}
	allAdded := joined(added)

	// inFile is the code the check was shown of the file at path now.
	inFile := func(path string) corpus {
		var own []excerpt
		for _, e := range shown {
			if e.path == path {
				own = append(own, e)
			}
		}
		return newCorpus("", own, nil).with(added[path])
	}

	fixed, open, still = map[int]string{}, map[int]string{}, map[int]Still{}
	for i, t := range in.Threads {
		v, ok := verdicts[i+1]
		reason := strings.TrimSpace(v.Reason)
		switch {
		case !ok:
			open[i] = noVerdict
		case v.Verdict == "still" && reason == "":
			open[i] = "the check called it still there without a reason"
		case v.Verdict == "still":
			if !inFile(t.Point.File).contains(v.Evidence) {
				if t.Elsewhere {
					// Its file may not have been shown.
					open[i] = reason
					continue
				}
				open[i] = "the check called it still there, but the code it quoted isn't in its file now"
				continue
			}
			open[i] = reason
			s := Still{Reason: reason}
			if severity := findings.Severity(v.Severity); isScale(severity) {
				s.Severity = severity
			}
			still[i] = s
		case v.Verdict != "fixed":
			if reason == "" {
				reason = "the check's verdict was " + v.Verdict
			}
			open[i] = reason
		case reason == "":
			open[i] = "the check called it fixed without a reason"
		case t.Before == "":
			open[i] = "the check called it fixed, but Bark couldn't read the code it was about then"
		case t.Elsewhere:
			switch {
			case !allAdded.contains(v.Evidence):
				open[i] = "the check called it fixed, but its code didn't change and the code it quoted isn't all in lines the diff adds"
			case !slices.ContainsFunc(strings.Split(v.Evidence, "\n"), func(l string) bool { return newInDiff(l, allAdded, removed) }):
				open[i] = notKnownNew
			default:
				fixed[i] = reason
			}
		case !now.with(added[t.Point.File]).contains(v.Evidence):
			open[i] = "the check called it fixed, but the code it quoted isn't in the code now"
		default:
			own, others := splitEvidence(v.Evidence, inFile(t.Point.File), now)
			switch {
			case t.showsChange(own, others, in.Files[t.Point.File], allAdded, removed):
				fixed[i] = reason
			case len(others) > 0:
				open[i] = notKnownNew
			default:
				open[i] = alreadyThere
			}
		}
	}
	return orNil(fixed), orNil(open), orNil(still)
}

// splitEvidence splits evidence into the part quoted from file, a thread's
// file as the check was shown it, and the lines quoted from the rest of
// shown, all the code the check was shown. An elision takes the place of
// each of those, so the lines around it aren't taken for lines that are
// together in file. Lines too short to say where they're from stay in own.
func splitEvidence(evidence string, file, shown corpus) (own string, others []string) {
	var kept []string
	for l := range strings.SplitSeq(evidence, "\n") {
		if file.contains(l) || !shown.contains(l) {
			kept = append(kept, l)
			continue
		}
		others = append(others, l)
		kept = append(kept, "...")
	}
	return strings.Join(kept, "\n"), others
}

// showsChange reports whether evidence of a fix shows code that changed
// since t's point was raised. own is the part quoted from t's file, now,
// which is compared with the file as it was (newCode). others are the lines
// quoted from other files, whose old content isn't known: one shows a
// change only if it's new in a diff that starts after the point was raised
// (newInDiff), and it wasn't in t's file then.
//
// Evidence has its secrets masked, as the check was sent the code, so now is
// masked too. Before is taken both masked and as it is: a private key's
// lines are masked in a whole file, but may not all be in an excerpt that
// starts after the key does. A secret replaced by another of its kind looks
// unchanged.
func (t Thread) showsChange(own string, others []string, now string, added, removed corpus) bool {
	before := t.Before
	if masked, matches := redact.Mask(before); len(matches) > 0 {
		// No code matches the line between the two, so the last line of
		// one isn't taken for the line before the first of the other.
		before += "\n\x00\n" + masked
	}
	now, _ = redact.Mask(now)

	if newCode(own, before, now) {
		return true
	}

	return t.DiffIsNew && slices.ContainsFunc(others, func(l string) bool {
		return newInDiff(l, added, removed) && newLine(l, before)
	})
}

// newInDiff reports whether a line of evidence shows code the diff adds and
// doesn't also remove, from any file: a whole added line that isn't a whole
// removed one (as when the end of a line is removed), or a part of an added
// line that isn't part of a removed one.
//
// It doesn't cover a line that was there when a point was raised, was
// removed before the diff starts, and is added back by it.
func newInDiff(evidence string, added, removed corpus) bool {
	text, whole, ok := matchLine(evidence, added.lines)
	if !ok || len(text) < minEvidence {
		return false
	}

	if whole {
		return !slices.Contains(removed.lines, text)
	}

	return !removed.has(text)
}

// removedPrefix is what NumberDiffLines puts before a removed line, and its
// diff marker.
const removedPrefix = "       -"

// changedLines returns the lines diff adds to each file, as NumberDiffLines
// numbers them (a number, a space, then "+"), and the lines it removes from
// any file, with secrets masked as in the prompt.
func changedLines(diff string) (added map[string]corpus, removed corpus) {
	added = map[string]corpus{}
	var file string
	diff, _ = redact.Mask(diff)

	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file = ""
			continue
		case strings.HasPrefix(l, "+++ "):
			file = diffs.NewFilePath(l)
			continue
		case strings.HasPrefix(l, removedPrefix):
			removed.add(l[len(removedPrefix):])
			continue
		}
		t := strings.TrimLeft(l, " ")
		i := 0
		for i < len(t) && t[i] >= '0' && t[i] <= '9' {
			i++
		}

		if i > 0 && strings.HasPrefix(t[i:], " +") {
			c := added[file]
			c.add(t[i+2:])
			added[file] = c
		}
	}

	return added, removed
}

// joined returns the lines diff adds to every file, from those changedLines
// returned for each.
func joined(added map[string]corpus) corpus {
	var all corpus
	for _, c := range added {
		all.lines = append(all.lines, c.lines...)
	}

	return all
}

// AddsNewCode reports whether diff, numbered by NumberDiffLines, adds a line
// that could show a thread whose lines didn't change (Thread.Elsewhere) is
// fixed. When it's false, applyThreads accepts no evidence for one, so
// checking it is a wasted call: the diff only removes or moves code, or adds
// lines too short to count (see newInDiff).
func AddsNewCode(diff string) bool {
	added, removed := changedLines(diff)

	return slices.ContainsFunc(joined(added).lines, func(l string) bool {
		return newInDiff(l, corpus{lines: []string{l}}, removed)
	})
}

// orNil returns m, or nil when it's empty.
func orNil[V any](m map[int]V) map[int]V {
	if len(m) == 0 {
		return nil
	}
	return m
}

// linkThreads makes each finding the check kept, but said reports the
// problem of a thread in still, a repeat of that thread's point, as if it
// had said "Raised before": it's set aside, or escalated if it's worse now.
// The check judges the findings before the threads, so it may see only then
// that they're the same. The finding must be on the thread's lines.
//
// The point is the thread's own, not one of priorPoints, which has one point
// for all with the same file and title: another's dismissal isn't its.
func linkThreads(in Input, fs []findings.Finding, outcomes []Outcome, verdicts, threads map[int]Verdict, still map[int]Still) {
	if len(still) == 0 {
		return
	}

	code := in.evidence(fs)
	for i, t := range in.Threads {
		number := int(threads[i+1].Finding)
		if _, ok := still[i]; !ok || number < 1 || number > len(fs) || !t.holds(fs[number-1]) {
			continue
		}
		outcome := outcomes[number-1]
		if point := cmp.Or(outcome.Repeats, outcome.Finding.Escalates); point != nil {
			// The check called it a repeat itself: the thread only says
			// which copy of that point it repeats, as priorPoints shows the
			// check one for all with a title. The first thread keeps it.
			if outcome.Finding.Thread == "" && priorKey(*point) == priorKey(t.Point) {
				outcomes[number-1].Finding.Thread = t.ID
			}
			continue
		}
		if !outcome.Kept || outcome.Unchecked {
			continue
		}
		linked := repeatOutcome(fs[number-1], verdicts[number], t.Point, code)
		linked.Finding.Thread = t.ID
		outcomes[number-1] = linked
	}
}

// holds reports whether f is on lines t's code is on now.
func (t Thread) holds(f findings.Finding) bool {
	return f.File == t.Point.File && t.Line > 0 && f.Line > 0 &&
		f.Line <= max(t.EndLine, t.Line) && t.Line <= max(f.EndLine, f.Line)
}

// withoutRepeated moves the fixed threads whose point a finding was
// dropped as a repeat of, by the verdicts, to open: the check can't find
// the point both fixed and raised again, so those threads stay open.
func withoutRepeated(fixed, open map[int]string, in Input, fs []findings.Finding, verdicts map[int]Verdict) (map[int]string, map[int]string) {
	if len(fixed) == 0 {
		return fixed, open
	}
	points := priorPoints(in.Prior)
	repeated := map[string]bool{}
	for i, f := range fs {
		if v, ok := verdicts[i+1]; ok && v.Verdict != "keep" {
			if p, ok := raisedBefore(v.Reason, f, points); ok {
				repeated[priorKey(p)] = true
			}
		}
	}
	for i := range fixed {
		if repeated[priorKey(in.Threads[i].Point)] {
			delete(fixed, i)
			if open == nil {
				open = map[int]string{}
			}
			open[i] = "the check called it fixed, but also set aside a new finding as a repeat of its point"
		}
	}
	return orNil(fixed), open
}

// newCode reports whether evidence shows code that changed since before:
// a line that wasn't part of before (newLine), a whole line of now that
// wasn't a whole line of before (as when a fix trims a line's start or
// end), or two or more lines that are together in now but weren't in
// before (as when a fix reorders code or removes a line). Lines elided
// with "..." split the evidence into parts, each judged on its own.
func newCode(evidence, before, now string) bool {
	if newLine(evidence, before) {
		return true
	}

	old, cur := codeLines(before), codeLines(now)
	var part, whole []string
	judgePart := func() bool {
		ok := len(part) >= 2 && hasLongLine(part) && together(part, cur) && !together(part, old)
		part = part[:0]
		return ok
	}

	judgeWhole := func() bool {
		ok := hasNewExactSubrange(whole, cur, old)
		whole = whole[:0]
		return ok
	}

	for raw := range strings.SplitSeq(evidence, "\n") {
		rawNorm := normalise(raw)
		if rawNorm == "" {
			continue
		}

		if elided(rawNorm) {
			if judgePart() || judgeWhole() {
				return true
			}
			continue
		}

		if text, isWhole, ok := matchLine(raw, cur); ok {
			if isWhole {
				if len(text) >= minEvidence && !slices.Contains(old, text) {
					return true
				}
				whole = append(whole, text)
			} else if judgeWhole() {
				return true
			}
			part = append(part, text)
			continue
		}

		l := normalise(stripEvidenceLine(raw))
		if elided(l) {
			if judgePart() || judgeWhole() {
				return true
			}
			continue
		}

		if l != "" {
			if judgeWhole() {
				return true
			}
			part = append(part, l)
		}
	}

	return judgePart() || judgeWhole()
}

func hasLongLine(lines []string) bool {
	return slices.ContainsFunc(lines, func(l string) bool { return len(l) >= minEvidence })
}

// hasNewExactSubrange reports whether any contiguous subrange of at least
// two whole lines in whole appears consecutively in cur and not in old.
func hasNewExactSubrange(whole, cur, old []string) bool {
	for i := 0; i+2 <= len(whole); i++ {
		curLen := longestExactPrefix(whole[i:], cur)
		if curLen < 2 || !hasLongLine(whole[i:i+curLen]) {
			continue
		}

		if longestExactPrefix(whole[i:i+curLen], old) < curLen {
			return true
		}
	}

	return false
}

// matchLine resolves raw against cur, returning the matched normalised
// text, whether it matched a whole line of cur, and whether it matched
// at all. It tries raw as written before stripping a line number or an
// added-line diff marker ("+ "), stopping at the first candidate that
// appears in cur so a literal marker (such as "- " on a Markdown bullet)
// isn't reinterpreted or lost.
func matchLine(raw string, cur []string) (text string, whole, ok bool) {
	if numberedBlank(raw) {
		return "", false, false
	}

	numStripped := stripEvidenceNumber(raw)

	candidates := []string{raw, numStripped, stripAddedMarker(numStripped)}
	var prev string
	for _, s := range candidates {
		l := normalise(s)
		if l == "" || l == prev {
			continue
		}

		prev = l

		if elided(l) {
			return "", false, false
		}

		if slices.Contains(cur, l) {
			return l, true, true
		}

		if containsSubstr(cur, l) {
			return l, false, true
		}
	}

	return "", false, false
}

func stripAddedMarker(l string) string {
	t := strings.TrimLeft(l, " \t")

	if len(t) > 1 && t[0] == '+' && (t[1] == ' ' || t[1] == '\t') {
		return t[1:]
	}

	return t
}

func containsSubstr(lines []string, s string) bool {
	for _, l := range lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// longestExactPrefix returns the length of the longest prefix of part
// that appears consecutively in lines.
func longestExactPrefix(part, lines []string) int {
	best := 0
	for i := 0; i+best < len(lines); i++ {
		k := 0
		for k < len(part) && i+k < len(lines) && lines[i+k] == part[k] {
			k++
		}

		if k > best {
			best = k
			if best == len(part) {
				return best
			}
		}
	}

	return best
}

// codeLines returns the lines of file that aren't blank, normalised.
func codeLines(file string) []string {
	var out []string
	for l := range strings.SplitSeq(file, "\n") {
		if l = normalise(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// together reports whether part is in lines one after the other, each a
// part of its line: models often quote a line only in part.
func together(part, lines []string) bool {
	for i := 0; i+len(part) <= len(lines); i++ {
		match := true
		for k, l := range part {
			if !strings.Contains(lines[i+k], l) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// newLine reports whether a line of evidence long enough to count isn't
// part of any line of before.
func newLine(evidence, before string) bool {
	var old corpus
	for l := range strings.SplitSeq(before, "\n") {
		old.add(l)
	}
	for l := range strings.SplitSeq(evidence, "\n") {
		l = normalise(stripEvidenceLine(l))
		if len(l) >= minEvidence && !elided(l) && !old.has(l) {
			return true
		}
	}
	return false
}
