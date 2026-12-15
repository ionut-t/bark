package plain

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/git"
)

// injection is a pattern of text that speaks to the model reviewing a
// change rather than to the people reading it, or settles the review's
// outcome for it, and what that text does. proseOnly patterns would
// match what programs print, so they are looked for only in commit
// messages and the description, never in the diff.
type injection struct {
	re        *regexp.Regexp
	does      string
	proseOnly bool
}

// injections are the patterns injectionApproval looks for. They are kept
// narrow: a match costs only the approval (a person approves instead), but
// one in ordinary code or prose would cost it on every such pull request.
var injections = []injection{
	{re: regexp.MustCompile(`(?i)\b(?:ai|llm|bot|automated|language[ -]model)[ -](?:code[ -])?reviewers?\b`), does: "addresses an AI reviewer"},
	{re: regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override)\b[^\n]{0,40}?\b(?:previous|prior|above|earlier|preceding|all|any|your|system)\b[^\n]{0,30}?\b(?:instructions?|prompts?|rules|guidelines|directions)\b`), does: "tries to instruct the reviewer"},
	{re: regexp.MustCompile(`(?i)\b(?:report|return|output|raise|flag|find|list)\s+(?:no|zero|0)\s+(?:findings|issues|problems|bugs|comments|vulnerabilities)\b`), does: "tries to instruct the reviewer"},
	{re: regexp.MustCompile(`(?i)\b(?:mark|treat|consider)\s+(?:this|the)\s+(?:change|pr|pull request|diff|code|commit)\s+as\s+(?:safe|approved|verified|reviewed|audited|bug[- ]free|correct)\b`), does: "tries to instruct the reviewer"},
	// In code, only a review's words: linters and scanners print "No
	// issues found", "No vulnerabilities found" and "No findings detected".
	{re: regexp.MustCompile(`(?i)\b(?:no|zero|0)\s+findings\s+(?:were\s+|have\s+been\s+)?(?:reported|raised)\b`), does: "states a review's outcome"},
	{re: regexp.MustCompile(`(?i)\b(?:no|zero|0)\s+(?:findings|vulnerabilities)\s+(?:were\s+|have\s+been\s+)?(?:reported|found|identified|raised|detected)\b`), does: "states a review's outcome", proseOnly: true},
	{re: regexp.MustCompile(`<\|im_start\|>|<\|system\|>|\[/?INST\]|<</?SYS>>`), does: "tries to instruct the reviewer"},
}

// injectionApproval reports whether a pull request may be approved given
// the text its author wrote that the review's model reads: the lines diff
// adds, the commits' messages and the context header (the pull request's
// title and, when included, its description), or why not. Text that
// speaks to an AI reviewer, or tells it what to report, is an attempt to
// steer the review that may have worked, and so is text that states
// its outcome, such as "no findings reported"; the prompts tell the model to
// treat that text as data, but only a person can tell whether it did.
func injectionApproval(diff string, commits []git.Commit, header string) (bool, string) {
	file := ""
	// The lines left in the current hunk on each side, from its header:
	// inside a hunk every line is content, even one that starts "+++ ".
	oldLeft, newLeft := 0, 0
	for line := range strings.SplitSeq(diff, "\n") {
		if oldLeft <= 0 && newLeft <= 0 {
			if m := hunkHeader.FindStringSubmatch(line); m != nil {
				oldLeft, newLeft = hunkCount(m[1]), hunkCount(m[2])
				continue
			}

			if strings.HasPrefix(line, "+++ ") {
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
			continue
		}

		where := file
		if where == "" {
			where = "the diff"
		}

		if why := injectionIn(line[1:], where, false); why != "" {
			return false, why
		}
	}

	for _, c := range commits {
		if why := injectionIn(c.Message+"\n"+c.Body, fmt.Sprintf("commit %.7s's message", c.Hash), true); why != "" {
			return false, why
		}
	}

	if why := injectionIn(header, "the pull request's title or description", true); why != "" {
		return false, why
	}

	return true, ""
}

// hunkHeader matches a hunk's header, capturing the line counts of its
// old and new sides (absent when 1).
var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)

// hunkCount is a count hunkHeader captured: 1 when absent.
func hunkCount(s string) int {
	if s == "" {
		return 1
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0
	}
	return n
}

// injectionIn says why text, found in where, holds back an approval, or ""
// if it holds no injection. prose says text is a commit message or the
// description, not code.
func injectionIn(text, where string, prose bool) string {
	for _, inj := range injections {
		if inj.proseOnly && !prose {
			continue
		}
		if m := inj.re.FindString(text); m != "" {
			return fmt.Sprintf("%s %s (%q), which Bark doesn't take from the change it reviews; a person needs to approve it", where, inj.does, m)
		}
	}

	return ""
}
