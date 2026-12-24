package redact

import (
	"fmt"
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

	at := positions(strings.Split(diff, "\n"))
	var out []Secret
	seen := map[Secret]bool{}
	for _, m := range matches {
		p := at[m.Line]
		if p.added == 0 || m.Generic {
			continue
		}

		s := Secret{File: p.file, Line: p.added, Kind: m.Kind}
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
