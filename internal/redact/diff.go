package redact

import (
	"fmt"
	"strconv"
	"strings"
)

// Secret is a secret a diff adds.
type Secret struct {
	// File is the file's path on the new side.
	File string
	// Line is the line the secret starts on in the new version of File.
	Line int
	// Kind names the secret's shape (see Match.Kind).
	Kind string
}

// Added returns the secrets on the lines a unified diff adds, once for each
// line and kind, in the diff's order. Secrets on removed or context lines
// are left out: the change doesn't add them. So are generic ones (see
// Match.Generic), which are masked but may not be secrets.
func Added(diff string) []Secret {
	_, matches := Mask(diff)
	if len(matches) == 0 {
		return nil
	}
	added := addedLines(diff)
	var out []Secret
	seen := map[Secret]bool{}
	for _, m := range matches {
		at, ok := added[m.Line]
		if !ok || m.Generic {
			continue
		}
		s := Secret{File: at.file, Line: at.line, Kind: m.Kind}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// LeftOutWarning says which secrets whole, a diff, adds in the part missing
// from cut, which is whole cut to fit its limit, or "" if none. It is for
// when nothing else reports them: they're neither masked in a prompt nor
// findings.
func LeftOutWarning(whole, cut string) string {
	if whole == cut {
		return ""
	}

	kept := map[Secret]bool{}
	for _, s := range Added(cut) {
		kept[s] = true
	}

	var left []Match
	for _, s := range Added(whole) {
		if !kept[s] {
			left = append(left, Match{Kind: s.Kind, File: s.File})
		}
	}
	if len(left) == 0 {
		return ""
	}

	// Masked, as a file's path can hold a secret too.
	warning, _ := Mask(fmt.Sprintf("the part of the diff left out adds %d secret(s): %s", len(left), describe(left)))
	return warning
}

type newSide struct {
	file string
	line int
}

// addedLines maps the index of each line diff adds to its file and its
// line number in the new version of the file.
func addedLines(diff string) map[int]newSide {
	out := map[int]newSide{}
	var file string
	// next is the new-side number of the next added or context line;
	// left is how many new-side lines the hunk still has.
	var next, left int
	for i, l := range strings.Split(diff, "\n") {
		if m := hunkLine.FindStringSubmatch(l); m != nil {
			next, _ = strconv.Atoi(m[1])
			left = 1
			if m[2] != "" {
				left, _ = strconv.Atoi(m[2])
			}
			continue
		}
		if strings.HasPrefix(l, "diff --git ") {
			// A new file, even if the hunk's counts were wrong.
			left = 0
		}
		if left == 0 {
			if f, ok := fileOf(l); ok && !strings.HasPrefix(l, "### ") {
				file = f
			}
			continue
		}
		switch {
		case strings.HasPrefix(l, "+"):
			out[i] = newSide{file: file, line: next}
			next++
			left--
		case strings.HasPrefix(l, " "), l == "":
			next++
			left--
		}
	}
	return out
}
