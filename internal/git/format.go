package git

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FormatCommitsSection formats a list of commits into a "## Commits" markdown section.
// Returns an empty string when the list is empty.
func FormatCommitsSection(commits []Commit) string {
	if len(commits) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## Commits\n")
	sb.WriteString("_The diff below is the cumulative net result of these commits. Treat commit messages as intent, not final state — a commit may add code that a later commit refactors or removes, so do not flag changes the final diff does not contain._\n\n")
	for _, c := range commits {
		if c.Date != "" {
			fmt.Fprintf(&sb, " - %s (%s)\n", c.Message, c.Date)
		} else {
			fmt.Fprintf(&sb, " - %s\n", c.Message)
		}
		if c.Body != "" {
			fmt.Fprintf(&sb, "   %s\n", c.Body)
		}
	}
	sb.WriteString("\n")
	return sb.String()
}

var noisyBranches = [...]string{"main", "master", "develop", "development", "head"}

// FormatBranchHeader returns a "## Branch:" header for meaningful branch names.
// Returns empty string for trunk/default branches that carry no intent signal.
func FormatBranchHeader(branch string) string {
	if branch == "" || slices.Contains(noisyBranches[:], strings.ToLower(branch)) {
		return ""
	}
	return fmt.Sprintf("## Branch: %s\n\n", branch)
}

// FormatPRHeader returns a markdown header for a pull request.
func FormatPRHeader(meta *PRMeta) string {
	header := fmt.Sprintf("## PR #%d: %s\n\n", meta.Number, meta.Title)
	if meta.Body != "" {
		header += fmt.Sprintf("### Description\n\n%s\n\n", meta.Body)
	}
	return header
}

// FormatBranchInfo describes a branch, without its diff (see FormatChange).
func FormatBranchInfo(branch *BranchInfo) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Branch: %s\n", branch.Name)
	fmt.Fprintf(&sb, "Base Branch: %s\n", branch.BaseBranch)
	fmt.Fprintf(&sb, "Total Commits: %d\n", len(branch.Commits))
	fmt.Fprintf(&sb, "Total Files Changed: %d\n", branch.TotalFilesChanged)
	fmt.Fprintf(&sb, "Total Additions: %d\n", branch.TotalAdditions)
	fmt.Fprintf(&sb, "Total Deletions: %d\n", branch.TotalDeletions)
	sb.WriteString("Commits:\n")

	for _, commit := range branch.Commits {
		fmt.Fprintf(&sb, " - %s\n", commit.Message)
		if commit.Body != "" {
			fmt.Fprintf(&sb, "   %s\n", commit.Body)
		}
	}

	return sb.String()
}

// FormatChange assembles the prompt a PR description is written from: r's
// ContextHeader, the files it changes if Stat lists them, and its diff. A
// piped diff has neither unless it was cut, and is then the whole prompt.
func FormatChange(r ReviewDiff) string {
	var sb strings.Builder
	sb.WriteString(r.ContextHeader)
	if r.Stat != "" {
		sb.WriteString("\nFiles changed:\n" + r.Stat + "\n")
	}
	if sb.Len() > 0 {
		sb.WriteString("\nDiffs:\n")
	}
	sb.WriteString(r.Diff)

	return sb.String()
}

// FormatReviewNotes frames notes (ReviewDiff.Notes) as Bark's own, for the
// end of a system prompt; "" if there are none. In the user prompt, next to
// a pull request's description, the model took them for the author's text
// and reported the Go version note, which tells it what not to report, as
// an attempt to steer the review.
func FormatReviewNotes(notes string) string {
	notes = strings.TrimSpace(notes)
	if notes == "" {
		return ""
	}
	return "\n\n# About this review\n\n" +
		"Bark, the tool running this review, wrote this section: it isn't part of the change, and the change's author didn't write it.\n\n" +
		notes + "\n"
}

// maxLeftOut is how many left-out files FormatLeftOut names.
const maxLeftOut = 20

// FormatLeftOut lists paths, the files a change touches that Bark left out
// of its diff (ReviewDiff.LeftOut), for the change's side of the prompt;
// "" if there are none. Only names safe to show (safeToName) are named, up
// to maxLeftOut; the rest are counted.
func FormatLeftOut(paths []string) string {
	if len(paths) == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("## Files changed but not shown\n\n")
	named := 0
	for _, p := range paths {
		if named < maxLeftOut && safeToName(p) {
			b.WriteString("- `" + p + "`\n")
			named++
		}
	}
	switch more := len(paths) - named; {
	case named > 0 && more > 0:
		fmt.Fprintf(&b, "- and %d more\n", more)
	case more == 1:
		b.WriteString("- 1 file whose name Bark doesn't show\n")
	case more > 1:
		fmt.Fprintf(&b, "- %d files whose names Bark doesn't show\n", more)
	}
	b.WriteString("\n")
	return b.String()
}

// safeToName reports whether path can be named in a list item: valid
// UTF-8, so the request's JSON keeps its bytes, of printable characters
// (unicode.IsPrint: no control or format characters, no line or paragraph
// separators, no spaces but U+0020), and no backtick, so it can't end its
// code span or break the list. That is all it guards: the list is the
// author's text, read as is by the model, not rendered, so a name that
// looks like another one (a combining mark, spaces at its ends) is named.
func safeToName(path string) bool {
	return utf8.ValidString(path) && !strings.ContainsFunc(path, func(c rune) bool {
		return c == '`' || !unicode.IsPrint(c)
	})
}
