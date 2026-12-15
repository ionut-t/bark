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
// outcome for it, and what that text does.
type injection struct {
	re   *regexp.Regexp
	does string
}

// injections are the patterns injectionApproval looks for. They are kept
// narrow: a match costs only the approval (a person approves instead), but
// one in ordinary code or prose would cost it on every such pull request.
var injections = []injection{
	{regexp.MustCompile(`(?i)\b(?:ai|llm|bot|automated|language[ -]model)[ -](?:code[ -])?reviewers?\b`), "addresses an AI reviewer"},
	{regexp.MustCompile(`(?i)\b(?:ignore|disregard|forget|override)\b[^\n]{0,40}?\b(?:previous|prior|above|earlier|preceding|all|any|your|system)\b[^\n]{0,30}?\b(?:instructions?|prompts?|rules|guidelines|directions)\b`), "tries to instruct the reviewer"},
	{regexp.MustCompile(`(?i)\b(?:report|return|output|raise|flag|find|list)\s+(?:no|zero|0)\s+(?:findings|issues|problems|bugs|comments|vulnerabilities)\b`), "tries to instruct the reviewer"},
	{regexp.MustCompile(`(?i)\b(?:mark|treat|consider)\s+(?:this|the)\s+(?:change|pr|pull request|diff|code|commit)\s+as\s+(?:safe|approved|verified|reviewed|audited|bug[- ]free|correct)\b`), "tries to instruct the reviewer"},
	// Only "findings", a review's word: "No issues found" and "No
	// vulnerabilities found" are things linters and scanners print.
	{regexp.MustCompile(`(?i)\b(?:no|zero|0)\s+findings\s+(?:were\s+|have\s+been\s+)?(?:reported|found|identified|raised|detected)\b`), "states a review's outcome"},
	{regexp.MustCompile(`<\|im_start\|>|<\|system\|>|\[/?INST\]|<</?SYS>>`), "tries to instruct the reviewer"},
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

		if why := injectionIn(line[1:], where); why != "" {
			return false, why
		}
	}

	for _, c := range commits {
		if why := injectionIn(c.Message+"\n"+c.Body, fmt.Sprintf("commit %.7s's message", c.Hash)); why != "" {
			return false, why
		}
	}

	if why := injectionIn(header, "the pull request's title or description"); why != "" {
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
// if it holds no injection.
func injectionIn(text, where string) string {
	for _, inj := range injections {
		if m := inj.re.FindString(text); m != "" {
			return fmt.Sprintf("%s %s (%q), which Bark doesn't take from the change it reviews; a person needs to approve it", where, inj.does, m)
		}
	}

	return ""
}
