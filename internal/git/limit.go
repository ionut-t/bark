package git

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/tokens"
)

// truncatedMarker ends a diff that was cut to fit its limit.
const truncatedMarker = "... (truncated)\n"

// DiffLimit caps how much of a diff is sent to a model. A zero field sets
// no limit; with both set, the diff stops at whichever is reached first.
type DiffLimit struct {
	// Tokens is the deprecated max_diff_tokens setting, an estimate from
	// the diff's size (see tokens.CharsPerToken).
	Tokens uint32
	// Lines is the line-count limit of the deprecated max_diff_lines
	// setting. A line can be any length, so a line count says little about
	// how much of the model's context a diff takes.
	Lines uint32
}

// LimitSettings are the settings a DiffLimit is read from; config.Config
// has them.
type LimitSettings interface {
	GetMaxDiffTokens() uint32
	GetMaxDiffLines() uint32
}

// LimitFrom returns the diff limit s sets.
func LimitFrom(s LimitSettings) DiffLimit {
	return DiffLimit{Tokens: s.GetMaxDiffTokens(), Lines: s.GetMaxDiffLines()}
}

// DiffCut says how much of a diff was kept when it was cut to fit its
// limit.
type DiffCut struct {
	// Files is the number of files the whole diff changes, and Kept the
	// number the cut diff shows, whole or in part. If Partial, the diff
	// ends inside the last one it shows.
	Files, Kept int
	Partial     bool
	// PartialFile is the path of the file cut in part, if Partial and the
	// diff says.
	PartialFile string
	// Dropped are the paths of the files left out, by rank (see
	// pathTier); "" for a file whose path the diff doesn't say.
	Dropped []string
	// Setting names the setting whose limit cut the diff: with both set,
	// the one the first file that didn't fit reached.
	Setting string
}

// maxNamedFiles caps how many left-out files Summary names.
const maxNamedFiles = 10

// Summary tells the user how much of the change was reviewed, and which
// files were left out.
func (c DiffCut) Summary() string {
	return c.summary("reviewed")
}

// DescribedSummary is Summary for a PR description.
func (c DiffCut) DescribedSummary() string {
	return c.summary("described")
}

// summary is Summary, with done for what Bark did with the diff.
func (c DiffCut) summary(done string) string {
	switch c.Files {
	case 0:
		return "Bark " + done + " only part of the diff: it was cut to fit " + c.Setting + "."
	case 1:
		return "Bark " + done + " only part of the 1 changed file: the diff was cut to fit " + c.Setting + "."
	}
	s := fmt.Sprintf("Bark %s only %d of %d changed files", done, c.Kept, c.Files)
	if c.Partial {
		if c.PartialFile != "" {
			s += ", `" + c.PartialFile + "` in part"
		} else {
			s += ", one of them in part"
		}
	}
	s += ": the diff was cut to fit " + c.Setting + ", code first and tests, docs, fixtures and generated files last."
	if names := nameFiles(c.Dropped); names != "" {
		s += " Left out: " + names + "."
	}
	return s
}

// nameFiles lists up to maxNamedFiles of paths, and how many more there
// are. Paths that are "" are only counted.
func nameFiles(paths []string) string {
	var named []string
	for _, p := range paths {
		if p != "" && len(named) < maxNamedFiles {
			named = append(named, "`"+p+"`")
		}
	}
	more := len(paths) - len(named)
	switch {
	case len(named) == 0:
		return ""
	case more > 0:
		return strings.Join(named, ", ") + fmt.Sprintf(" and %d more", more)
	case len(named) == 1:
		return named[0]
	}
	return strings.Join(named[:len(named)-1], ", ") + " and " + named[len(named)-1]
}

// fileHeader starts each file's part of a diff.
const fileHeader = "diff --git "

// diffBudget tracks how much of a diff has been kept against its limit.
type diffBudget struct {
	// maxLines and maxBytes are the limit; 0 sets none.
	maxLines, maxBytes int
	lines, bytes       int
	// maxShown limits, unless 0, what the prompt shows of the diff, in
	// bytes: a line counts as long as render makes it.
	maxShown, shown int
	// render returns a file's section as the prompt shows it, line for
	// line; nil shows it as it is.
	render func(string) string
	// hit names the setting whose limit stopped the diff.
	hit string
}

func newDiffBudget(limit DiffLimit) diffBudget {
	b := diffBudget{maxLines: int(limit.Lines)}
	if limit.Tokens > 0 {
		b.maxBytes = tokens.Bytes(limit.Tokens)
	}
	return b
}

// half returns b with half of its room left. It rounds up, so a limit never
// becomes 0, which sets none.
func (b diffBudget) half() diffBudget {
	if b.maxLines > 0 {
		b.maxLines -= (b.maxLines - b.lines) / 2
	}
	if b.maxBytes > 0 {
		b.maxBytes -= (b.maxBytes - b.bytes) / 2
	}
	if b.maxShown > 0 {
		b.maxShown -= (b.maxShown - b.shown) / 2
	}
	return b
}

// take returns the part of line (with its newline, if it has one) to keep,
// and whether the diff stops here. shown is how long the prompt shows line.
// Whole lines are kept, except a first line longer than the whole token
// budget: that is cut, so the diff isn't empty.
func (b *diffBudget) take(line string, shown int) (string, bool) {
	if b.maxLines > 0 && b.lines >= b.maxLines {
		b.hit = "max_diff_lines"
		return "", true
	}

	if b.maxBytes > 0 && b.bytes+len(line) > b.maxBytes {
		b.hit = "max_diff_tokens"
		if b.bytes > 0 {
			return "", true
		}
		// Dropping a rune cut in half keeps the prompt valid UTF-8.
		return strings.ToValidUTF8(line[:b.maxBytes-1], "") + "\n", true
	}

	if b.maxShown > 0 && b.shown+shown > b.maxShown {
		// Never cut inside a line: a prompt with no room for a change is an
		// error (see FitPrompt).
		b.hit = "max_prompt_tokens"
		return "", true
	}

	b.lines++
	b.bytes += len(line)
	b.shown += shown
	return line, false
}

// takeAll takes text line by line. It returns the part to keep, and whether
// that is all of it.
func (b *diffBudget) takeAll(text string) (string, bool) {
	var rendered []string
	if b.maxShown > 0 && b.render != nil {
		rendered = strings.SplitAfter(b.render(text), "\n")
	}

	end, i := 0, 0
	for line := range strings.Lines(text) {
		shown := len(line)
		if i < len(rendered) {
			shown = len(rendered[i])
		}
		i++

		kept, stop := b.take(line, shown)
		if stop {
			return text[:end] + kept, false
		}
		end += len(line)
	}
	return text, true
}

// takeStart takes the start of text, a file's section that doesn't fit, and
// returns it. It doesn't end between a change's removed and added lines, which
// would read as a deletion: the removed lines go too.
func (b *diffBudget) takeStart(text string) string {
	start := *b
	kept, _ := b.takeAll(text)
	together := dropHalfChange(kept, text)
	if together == kept {
		return kept
	}

	// The lines that go don't count.
	hit := b.hit
	*b = start
	b.takeAll(together)
	b.hit = hit
	return together
}

// takeAnyStart is takeStart for when nothing else fits. FitPrompt fails if it
// shows no change, but max_diff_tokens and max_diff_lines can't, so they show
// even half of one.
func (b *diffBudget) takeAnyStart(text string) string {
	start := *b
	if together := b.takeStart(text); showsChange(together) || b.hit == "max_prompt_tokens" {
		return together
	}

	*b = start
	kept, _ := b.takeAll(text)
	return kept
}

// dropHalfChange returns kept, the start of text, without the removed lines
// it ends with if text replaces them: if added lines follow them.
func dropHalfChange(kept, text string) string {
	rest, ok := strings.CutPrefix(text, kept)
	if !ok || !showsChange(kept) {
		return kept
	}

	// "\ No newline at end of file" goes with the line before it.
	removed := func(line string) bool { return line[0] == '-' || line[0] == '\\' }

	replaced := false
	for line := range strings.Lines(rest) {
		if !removed(line) {
			replaced = line[0] == '+'
			break
		}
	}
	if !replaced {
		return kept
	}

	for kept != "" {
		start := strings.LastIndexByte(kept[:len(kept)-1], '\n') + 1
		if !removed(kept[start:]) {
			break
		}
		kept = kept[:start]
	}

	return kept
}

// truncateDiff cuts diff to limit, at a line end, and marks the cut. The
// cut is nil if the whole diff fits, and the diff is then as it was.
//
// A diff that doesn't fit has its files ranked first (see pathTier), so code
// is kept before tests, docs, fixtures and generated files. In each tier,
// every file that still fits is kept whole, also after one that doesn't. But
// the first one that doesn't fit, and would show a change in half of the room
// left, holds that half, so smaller files can't push out most of a big one.
// What the whole files leave of all the room then goes to the first file that
// can show a change in it, before any later tier. Only one file is cut in
// part (see takeStart), and it comes last, right before the mark.
func truncateDiff(diff string, limit DiffLimit) (string, *DiffCut) {
	return cutDiff(diff, newDiffBudget(limit))
}

// cutDiff is truncateDiff with a budget nothing is taken from yet.
func cutDiff(diff string, limit diffBudget) (string, *DiffCut) {
	if diff == "" || limit.maxLines == 0 && limit.maxBytes == 0 && limit.maxShown == 0 {
		return diff, nil
	}
	budget := limit
	if _, fits := budget.takeAll(diff); fits {
		return diff, nil
	}
	if limit.maxShown > 0 {
		// The mark counts too. FitPrompt leaves room for it.
		limit.maxShown -= len(truncatedMarker)
	}

	head, files := rankFiles(diff)
	cut := &DiffCut{Files: len(files)}

	budget = limit
	if _, fits := budget.takeAll(head); !fits {
		budget = limit
		keptHead := budget.takeAnyStart(head)
		cut.Partial, cut.Setting = true, budget.hit
		for _, f := range files {
			cut.Dropped = append(cut.Dropped, f.path)
		}
		return keptHead + truncatedMarker, cut
	}

	whole := make([]bool, len(files))
	partial, partialText := -1, ""
	for start := 0; start < len(files); {
		// held is the room kept for a file that doesn't fit. The budget
		// counts it as taken while the rest of the tier is packed.
		var held diffBudget
		holds := false

		end := start
		for ; end < len(files) && files[end].tier == files[start].tier; end++ {
			// A copy, so a file that doesn't fit takes nothing.
			try := budget
			if _, whole[end] = try.takeAll(files[end].text); whole[end] {
				budget = try
				continue
			}
			if cut.Setting == "" {
				cut.Setting = try.hit
			}

			if partial < 0 && !holds {
				half := budget.half()
				if kept := half.takeStart(files[end].text); showsChange(kept) {
					// The file holds no more than it would take of all the
					// room, which is less if it stops at a long line.
					try = budget
					try.takeStart(files[end].text)
					holds = true
					held.lines = min(try.lines-budget.lines, budget.maxLines-half.maxLines)
					held.bytes = min(try.bytes-budget.bytes, budget.maxBytes-half.maxBytes)
					held.shown = min(try.shown-budget.shown, budget.maxShown-half.maxShown)
					budget.lines += held.lines
					budget.bytes += held.bytes
					budget.shown += held.shown
				}
			}
		}

		budget.lines -= held.lines
		budget.bytes -= held.bytes
		budget.shown -= held.shown

		for i := start; i < end && partial < 0; i++ {
			if whole[i] {
				continue
			}
			try := budget
			if kept := try.takeStart(files[i].text); showsChange(kept) {
				budget = try
				partial, partialText = i, kept
			}
		}

		start = end
	}

	if partial < 0 && !slices.Contains(whole, true) && len(files) > 0 {
		// A file's header says more than an empty diff.
		if kept := budget.takeAnyStart(files[0].text); kept != "" {
			partial, partialText = 0, kept
		}
	}

	var out strings.Builder
	out.WriteString(head)
	for i, f := range files {
		switch {
		case whole[i]:
			cut.Kept++
			out.WriteString(f.text)
		case i == partial:
			cut.Kept++
			cut.Partial, cut.PartialFile = true, f.path
		default:
			cut.Dropped = append(cut.Dropped, f.path)
		}
	}
	out.WriteString(partialText)
	out.WriteString(truncatedMarker)
	return out.String(), cut
}

// Short is a few words on how much of the diff was kept, for a status line.
func (c DiffCut) Short() string {
	kept := "cut diff"
	if c.Files > 0 {
		kept = fmt.Sprintf("%d of %d files", c.Kept, c.Files)
		if c.Partial {
			kept += ", 1 in part"
		}
	}
	return "Partial: " + kept + " (" + c.Setting + ")"
}

// showsChange reports whether section, the start of a file's section of a
// diff, reaches an added or removed line.
func showsChange(section string) bool {
	hunks := false
	for line := range strings.Lines(section) {
		switch {
		case strings.HasPrefix(line, "@@"):
			hunks = true
		case hunks && (line[0] == '+' || line[0] == '-'):
			return true
		}
	}
	return false
}

// FitPrompt cuts r's diff to at most size bytes as a prompt shows it (render,
// which must keep one line for each of the diff's; nil shows the diff as it
// is), and to the limit it was loaded with. It starts from the whole diff
// each time, so a larger size gives back what a smaller one cut. If size has
// no room to show a change, r stays as it was and it returns false.
func (r *ReviewDiff) FitPrompt(size int, render func(string) string) bool {
	if size <= len(truncatedMarker) {
		return false
	}

	budget := newDiffBudget(r.limit)
	budget.maxShown, budget.render = size, render

	whole := r.WholeDiff()
	diff, cut := cutDiff(whole, budget)
	if diff == truncatedMarker || showsChange(r.Diff) && !showsChange(diff) {
		return false
	}

	if cut != nil && r.Cut == nil && len(r.pathsArgs) == 0 && r.prPathsRead {
		r.keepPathsDiff(whole)
	}
	r.setCut(diff, whole, cut)
	return true
}

// contextHunk starts each hunk of a patch from diff -c.
const contextHunk = "\n***************\n"

// StatFromDiff sets Stat from the diff if it is empty: a piped diff has none,
// and without it a cut diff doesn't say which files are missing.
func (r *ReviewDiff) StatFromDiff() {
	if r.Stat != "" {
		return
	}

	head, files := splitFiles(r.WholeDiff())
	meta := PRMeta{ChangedFiles: len(files)}
	for _, f := range files {
		name := f.path
		if !safeToName(name) {
			// Also "", for a section that doesn't say.
			name = strconv.Quote(name)
		}
		added, deleted := changedLines(f.text)
		meta.Files = append(meta.Files, PRFile{Path: name, Additions: added, Deletions: deleted})
	}
	r.Stat = formatPRFileStat(&meta, ignoreRules{})

	// Such as a patch from diff -u, whose "---" and "+++" lines also look like
	// changed ones, or from diff -c. Bark doesn't guess its files.
	if showsChange(head) || strings.Contains(head, contextHunk) || len(files) == 0 && strings.TrimSpace(head) != "" {
		if r.Stat != "" {
			r.Stat += "\n"
		}
		r.Stat += " (part of this diff has no \"diff --git\" headers, so the files it changes can't be listed; some may be left out below)"
	}
}

// changedLines counts the lines section, a file's section of a diff, adds
// and removes.
func changedLines(section string) (added, deleted int) {
	hunks := false
	for line := range strings.Lines(section) {
		switch {
		case strings.HasPrefix(line, "@@"):
			hunks = true
		case hunks && line[0] == '+':
			added++
		case hunks && line[0] == '-':
			deleted++
		}
	}
	return added, deleted
}

// PipedDiff is the ReviewDiff of a diff that comes from stdin, cut to limit.
// Nothing says which version of the repository it belongs to, so it has no
// files to read.
func PipedDiff(diff string, limit DiffLimit) ReviewDiff {
	var r ReviewDiff
	r.setDiff(diff, limit)
	if r.Cut != nil {
		r.StatFromDiff()
	}
	return r
}
