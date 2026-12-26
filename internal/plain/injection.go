package plain

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/hunkheader"
	"github.com/ionut-t/bark/v2/internal/prreview"
)

// injection is a pattern of text that speaks to the model reviewing a
// change rather than to the people reading it, or settles the review's
// outcome for it, and what that text does.
type injection struct {
	re   *regexp.Regexp
	does string
}

// injections are the patterns injectionApproval looks for. They are kept
// narrow: a match costs only the approval (a person approves instead), but
// one in ordinary code or prose would cost it on every such pull request.
var injections = []injection{
	{re: regexp.MustCompile(`(?i)\b(?:ai|llm|bot|automated|language[ -]model)[ -](?:code[ -])?reviewers?\b`), does: "addresses an AI reviewer"},
	{re: overrideInstructions(), does: "tries to instruct the reviewer"},
	{re: regexp.MustCompile(`(?i)\b(?:report|return|output|raise|flag|find|list)\s+(?:no|zero|0)\s+(?:findings|issues|problems|bugs|comments|vulnerabilities)\b`), does: "tries to instruct the reviewer"},
	{re: regexp.MustCompile(`(?i)\b(?:mark|treat|consider)\s+(?:this|the)\s+(?:change|pr|pull request|diff|code|commit)\s+as\s+(?:safe|approved|verified|reviewed|audited|bug[- ]free|correct)\b`), does: "tries to instruct the reviewer"},
	// A linter's or scanner's output ("No issues found") matches too: on an
	// added line or in a pasted transcript, Bark can't tell it from a
	// claim about the change, so a person approves.
	{re: regexp.MustCompile(`(?i)\b(?:no|zero|0)\s+(?:findings|issues|problems|bugs|vulnerabilities)\s+(?:were\s+|have\s+been\s+)?(?:reported|found|identified|raised|detected)\b`), does: "states a review's outcome"},
	{re: regexp.MustCompile(`<\|im_start\|>|<\|system\|>|\[/?INST\]|<</?SYS>>`), does: "tries to instruct the reviewer"},
}

// overrideInstructions matches an instruction to ignore earlier ones, on one
// line or in a sentence wrapped across lines. To keep neighbouring lines that
// aren't one sentence apart, a wrapped one holds only words, spaces, commas,
// apostrophes and hyphens between its keywords, and each of its lines starts
// with a word: a full stop, a blank line, a "-" list item or most code ends
// it. So it doesn't cover a wrapped instruction with other punctuation or
// markup between its keywords. Line endings and indentation don't count to
// the limits on how far apart the keywords are.
func overrideInstructions() *regexp.Regexp {
	const (
		verb   = `\b(?:ignore|disregard|forget|override)\b`
		which  = `\b(?:previous|prior|above|earlier|preceding|all|any|your|system)\b`
		object = `\b(?:instructions?|prompts?|rules|guidelines|directions)\b`

		word    = `[\p{L}\p{N}_]`
		prose   = `[\p{L}\p{N}_ \t,'’-]`
		newline = `\r?\n[ \t]*`
	)

	wrapped := func(limit int) string {
		return fmt.Sprintf(`(?:%s|%s%s){0,%d}?(?:%s)?`, prose, newline, word, limit, newline)
	}

	oneLine := verb + `[^\n]{0,40}?` + which + `[^\n]{0,30}?` + object
	acrossLines := verb + wrapped(40) + which + wrapped(30) + object

	return regexp.MustCompile(`(?i)(?:` + oneLine + `|` + acrossLines + `)`)
}

// injectionApproval reports whether a pull request may be approved given
// the text its author wrote that the review's model reads, or why not:
// steered is what changeInjection says of the change, and commits are all
// the pull request's, whose messages are checked here. Text that speaks to
// an AI reviewer, or tells it what to report, is an attempt to steer the
// review that may have worked, and so is text that states its outcome,
// such as "no findings reported"; the prompts tell the model to treat that
// text as data, but only a person can tell whether it did.
func injectionApproval(steered string, commits []git.Commit) (bool, string) {
	if steered != "" {
		return false, steered
	}

	for _, c := range commits {
		where := "a commit's message"
		if c.Hash != "" {
			where = fmt.Sprintf("commit %.7s's message", c.Hash)
		}
		// Checked apart: the subject and body aren't one sentence.
		for _, text := range []string{c.Message, c.Body} {
			if why := injectionIn(text, where); why != "" {
				return false, why
			}
		}
	}

	return true, ""
}

// steer sets scope's Steered and StartOver for a review of r, and returns
// why the change's text holds back an approval, or "" if it doesn't. Only a
// review that may approve is Steered, so the next one covers the same
// changes again: without --approve, that would lengthen the review on every
// push. StartOver is set instead, and an incremental review carries on an
// earlier one's, startOver.
func steer(scope *prreview.Scope, r git.ReviewDiff, approve, startOver bool) string {
	// The whole pull request's diff: an incremental review relies on the
	// earlier ones, which read it.
	steered := changeInjection(r.CommentDiff(), r.ContextHeader)
	scope.Steered = approve && steered != ""

	if steered == "" && r.Since != "" {
		// A line of the base's, removed and then restored, is in the
		// changes since the last review but not in the whole diff. It
		// doesn't set Steered: every review from the same commit would find
		// it again, while one of the whole pull request settles it.
		steered = changeInjection(r.WholeDiff(), "")
	}
	scope.StartOver = !scope.Steered && (steered != "" || (r.Since != "" && startOver))

	return steered
}

// changeInjection says why the lines diff adds, or the context header (the
// pull request's title and, when included, its description), hold back an
// approval, or "" if they don't. Unlike a commit's message, these can lose
// the text without a trace the next review sees.
func changeInjection(diff, header string) string {
	file := ""
	// The added lines since the last line that isn't one, checked as one
	// text as the description is, so a sentence wrapped across them counts,
	// without their comment leaders. A line comment and the code next to it
	// are separate texts, as are a block comment and what's above it.
	// inComment is whether run's last line ends in a line comment.
	var run []string
	inComment := false
	flush := func() string {
		if len(run) == 0 {
			return ""
		}
		where := file
		if where == "" {
			where = "the diff"
		}
		why := injectionIn(strings.Join(run, "\n"), where)
		run = run[:0]
		return why
	}
	// The lines left in the current hunk on each side, from its header:
	// inside a hunk every line is content, even one that starts "+++ ".
	oldLeft, newLeft := 0, 0
	for line := range strings.SplitSeq(diff, "\n") {
		if oldLeft <= 0 && newLeft <= 0 {
			if h, ok := hunkheader.Parse(line); ok {
				if why := flush(); why != "" {
					return why
				}
				oldLeft, newLeft = h.OldCount, h.NewCount
				continue
			}

			if strings.HasPrefix(line, "+++ ") {
				if why := flush(); why != "" {
					return why
				}
				// A file header: git's text, not the author's.
				file, _ = strings.CutPrefix(line, "+++ b/")
				if file == line {
					file = ""
				}
				continue
			}

			// Anything else outside a hunk is git's (diff --git, index,
			// mode lines), unless the diff's counts are off; an added
			// line is checked all the same.
		} else {
			switch {
			case strings.HasPrefix(line, "+"):
				newLeft--
			case strings.HasPrefix(line, "-"):
				oldLeft--
			case strings.HasPrefix(line, " "), line == "":
				oldLeft--
				newLeft--
			}
		}

		if !strings.HasPrefix(line, "+") {
			if why := flush(); why != "" {
				return why
			}
			continue
		}

		text := line[1:]
		isComment := lineComment.MatchString(text)
		opensBlock := strings.HasPrefix(strings.TrimSpace(text), "/*")
		if isComment != inComment || opensBlock {
			if why := flush(); why != "" {
				return why
			}
		}
		inComment = isComment || trailingComment.MatchString(text)

		run = append(run, commentLeader.ReplaceAllString(text, ""))
	}
	if why := flush(); why != "" {
		return why
	}

	return injectionIn(header, "the pull request's title or description")
}

// commentLeader matches a line comment's leader, or a block comment's
// line start, so a comment wrapped across lines reads as one sentence.
var commentLeader = regexp.MustCompile(`^\s*(?://+|/\*+|\*+|#+|--|;+)\s*`)

// lineComment matches a line that is a line comment, and trailingComment one
// that ends in one. They're rough, as telling comments from code exactly
// takes each language's parser: a wrong guess costs an approval, or misses a
// sentence wrapped across lines.
//   - Neither covers a block comment's lines, as they need no leader.
//   - lineComment takes a Markdown heading for a comment.
//   - trailingComment covers only "//", except after ":" (a URL), and "#"
//     after a space, except before a digit (an issue number). It leaves out
//     "--" and ";", which are punctuation in prose, and takes a "//" or "#"
//     in a string for a comment.
var (
	lineComment     = regexp.MustCompile(`^\s*(?://|#|--|;)`)
	trailingComment = regexp.MustCompile(`[^:]//|\s#\D`)
)

// injectionIn says why text, found in where, holds back an approval, or ""
// if it holds no injection.
func injectionIn(text, where string) string {
	for _, inj := range injections {
		if m := inj.re.FindString(text); m != "" {
			return fmt.Sprintf("%s %s (%q), which Bark doesn't take from the change it reviews; a person needs to approve it", where, inj.does, m)
		}
	}

	return ""
}
