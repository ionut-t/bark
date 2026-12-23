package prompt

import (
	"fmt"
	"strings"

	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

// NumberDiffLines prefixes every added and context line of a unified diff
// with its line number in the new file, so the model reads line numbers off
// the diff instead of counting from the hunk headers. Removed lines get a
// blank prefix of the same width; everything outside hunks is unchanged.
func NumberDiffLines(diff string) string {
	var b strings.Builder
	// newLine is the next new-side line number; oldLeft and newLeft are the
	// lines left in the current hunk on each side.
	var newLine, oldLeft, newLeft int

	lines := strings.SplitAfter(diff, "\n")
	for _, l := range lines {
		if h, ok := hunkheader.Parse(l); ok {
			newLine, oldLeft, newLeft = h.NewStart, h.OldCount, h.NewCount
			b.WriteString(l)
			continue
		}

		if oldLeft == 0 && newLeft == 0 {
			b.WriteString(l)
			continue
		}

		switch {
		case strings.HasPrefix(l, "-"):
			fmt.Fprintf(&b, "%6s %s", "", l)
			oldLeft--
		case strings.HasPrefix(l, "+"):
			fmt.Fprintf(&b, "%6d %s", newLine, l)
			newLine++
			newLeft--
		case strings.HasPrefix(l, " "), l == "\n":
			// A context line; some tools strip the space from blank ones.
			fmt.Fprintf(&b, "%6d %s", newLine, l)
			newLine++
			oldLeft--
			newLeft--
		default:
			// "\ No newline at end of file" and anything unexpected.
			b.WriteString(l)
		}
	}

	return b.String()
}
