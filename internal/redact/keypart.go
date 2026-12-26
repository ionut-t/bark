package redact

import (
	"regexp"
	"strings"

	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

var (
	// keyTextRE matches a line, after its linePrefix, that holds nothing but
	// base64 (its first group), which may be a quoted string of a list or a
	// concatenation. A PGP key's checksum starts with "=". It doesn't cover a
	// line with a comment marker or other code around the base64.
	keyTextRE = regexp.MustCompile("^\\s*(?:\\+\\s+)?[\"'`]?" + `(=?[A-Za-z0-9+/]+={0,2})(?:\\r)?(?:\\n)?` + "[\"'`]?" + `[\s+,;.)\]}\\]*$`)
	// pemEdgeRE matches the first or last line of any PEM block, and which
	// it is.
	pemEdgeRE = regexp.MustCompile(`-----(BEGIN|END) [A-Z0-9 ]+-----`)

	lowerRE = regexp.MustCompile(`[a-z]`)
	upperRE = regexp.MustCompile(`[A-Z]`)
	digitRE = regexp.MustCompile(`[0-9]`)
)

// PEM, OpenSSH and PGP wrap a key's body at 64 to 76 characters. The least is
// one lower, as linePrefix takes a "+" the base64 starts with for a marker.
const (
	minKeyLine = 63
	maxKeyLine = 76
)

// keyText returns the base64 l holds if it holds nothing else, or "".
func keyText(l string) string {
	m := keyTextRE.FindStringSubmatch(l[len(linePrefix.FindString(l)):])
	if m == nil {
		return ""
	}

	return m[1]
}

// cutKeyEnd cuts a line that holds the end of a key's body and its END line in
// one string, joined by an escaped newline, before the END line. It returns
// "" for any other line, such as code that holds only an END line.
func cutKeyEnd(l string) (tail, end string) {
	loc := pemEndRE.FindStringIndex(l)
	if loc == nil || !strings.HasSuffix(l[:loc[0]], `\n`) || keyText(l[:loc[0]]) == "" {
		return "", ""
	}

	return l[:loc[0]], l[loc[0]:]
}

// isFullKeyLine reports whether text, from keyText, looks like a full line of
// a key's body. A line that long almost always has upper and lower case
// letters and digits, unlike a hash in hex or a long name.
func isFullKeyLine(text string) bool {
	return len(text) >= minKeyLine && len(text) <= maxKeyLine &&
		lowerRE.MatchString(text) && upperRE.MatchString(text) && digitRE.MatchString(text)
}

// maskKeyParts masks, in place, the parts of private keys whose BEGIN line
// isn't above them in the same hunk or excerpt, and returns a Match for each.
// Lines of a key that has one must be masked already.
//
// A part is a run of lines of base64 that has a full line of a key's body, or
// that a key's END line follows. A run next to the BEGIN or END line of
// something else, such as a certificate, isn't one; the headers of a PGP
// block, between its BEGIN line and the base64, hide it. Without those lines a
// certificate's base64 can't be told from a key's, so it's masked too, and
// every match is Generic. A key's short last line is missed when neither a
// full line nor the END line is next to it.
func maskKeyParts(lines []string, at []position) []Match {
	var matches []Match

	for i := 0; i < len(lines); {
		start := i
		full := false
		var text strings.Builder

		// Git repeats a line from above the hunk in its header, and a line
		// of a key can be the one it picks.
		if header, ok := hunkheader.Parse(lines[i]); ok {
			i++
			t := keyText(header.After)
			if !isFullKeyLine(t) {
				continue
			}
			full = true
			text.WriteString(t)
		}

		for ; i < len(lines) && (i == start || !at[i].boundary); i++ {
			if tail, _ := cutKeyEnd(lines[i]); tail != "" {
				full = true
				text.WriteString(keyText(tail))
				i++
				break
			}

			t := keyText(lines[i])
			if t == "" && (i == start || !isNoNewline(lines[i])) {
				break
			}
			full = full || isFullKeyLine(t)
			text.WriteString(t)
		}

		if i == start {
			i++
			continue
		}

		if !isKeyPart(lines, at, start, i, full) {
			continue
		}

		for j := start; j < i; j++ {
			lines[j] = maskKeyLine(lines[j])
		}
		matches = append(matches, Match{
			Kind:    privateKey,
			File:    at[start].file,
			ID:      id(text.String()),
			Line:    start,
			Generic: true,
		})
	}

	return matches
}

// isKeyPart reports whether the run of base64 in lines[start:end] is part of
// a private key (see maskKeyParts). full says whether it has a full line of
// a key's body, or ends in one string with the key's END line.
func isKeyPart(lines []string, at []position, start, end int, full bool) bool {
	if start > 0 && !at[start].boundary {
		if m := pemEdgeRE.FindStringSubmatch(lines[start-1]); m != nil && m[1] == "BEGIN" {
			return false
		}
	}

	if end < len(lines) && !at[end].boundary {
		if pemEndRE.MatchString(lines[end]) {
			return true
		}
		if m := pemEdgeRE.FindStringSubmatch(lines[end]); m != nil && m[1] == "END" {
			return false
		}
	}

	return full
}

// maskKeyLine is maskBody for a line of a run, which may also be a hunk's
// header (only the text after its ranges is masked) or git's no newline line
// (kept), or end with the key's END line (kept too).
func maskKeyLine(l string) string {
	if isNoNewline(l) {
		return l
	}
	if tail, end := cutKeyEnd(l); tail != "" {
		return maskBody(tail) + end
	}
	if header, ok := hunkheader.Parse(l); ok {
		return strings.TrimSuffix(l, header.After) + maskBody(header.After)
	}

	return maskBody(l)
}
