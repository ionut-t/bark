package redact

import (
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

// The parts of the patterns below.
const (
	// commentStart is an optional comment marker, with the space around it.
	commentStart = `\s*(?:(?://+|#+|\*|--?|;+)\s*)?`
	quote        = "[\"'`]?"
	// keyLineStart is what can be before the base64 on a line of a key, after
	// its linePrefix: a comment marker, a concatenation's "+" and a quote.
	keyLineStart = commentStart + `(?:\+\s+)?` + quote
	// keyLineEnd is what can be after it: a "\r" cut from its "\n", a quote,
	// and what closes or continues a list or a concatenation.
	keyLineEnd = `(?:\\r)?` + quote + `[\s+,;.)\]}\\]*$`

	// escapedNewline has the space around it: a key in a string can be indented.
	escapedNewline = `(?:\s*(?:\\r)?\\n\s*)`
	// base64Line is a line of a key's body. A PGP key's checksum starts with "=".
	base64Line  = `=?[A-Za-z0-9+/]+={0,2}`
	base64Lines = base64Line + `(?:` + escapedNewline + `+` + base64Line + `)*`
)

var (
	// keyTextRE matches a line, after its linePrefix, that holds nothing but
	// base64 (its first group), which may be commented out or a quoted
	// string of a list or a concatenation, with escaped newlines in it. It
	// doesn't cover a line with any other text around the base64.
	keyTextRE = regexp.MustCompile(`^` + keyLineStart + escapedNewline + `*(` + base64Lines + `)` + escapedNewline + `*` + keyLineEnd)
	// keyEndRE matches a private key's END line that is all its line holds,
	// or the start of it, unlike one in code (end = "-----END …"). It has
	// the linePrefix, which on its own takes the first "-" for a marker.
	keyEndRE = regexp.MustCompile(linePrefix.String() + keyLineStart + pemEndRE.String())
	// pemEdgeRE matches the first or last line of any PEM block, and which
	// it is.
	pemEdgeRE = regexp.MustCompile(`-----(BEGIN|END) [A-Z0-9 ]+-----`)
	// blankRE matches a blank line, numbered or not, and armorHeaderRE,
	// after a linePrefix, a header between a PGP block's BEGIN line and its
	// base64. Either may be commented out.
	blankRE       = regexp.MustCompile(`^\s*(?:\d+\s+)?[+-]?` + commentStart + `$`)
	armorHeaderRE = regexp.MustCompile(`^` + commentStart + `[A-Za-z-]+: `)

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

// afterPrefix returns l without its linePrefix.
func afterPrefix(l string) string { return l[len(linePrefix.FindString(l)):] }

// keyText returns the lines of base64 l holds if it holds nothing else: one,
// or more if they're joined by escaped newlines.
func keyText(l string) []string {
	m := keyTextRE.FindStringSubmatch(afterPrefix(l))
	if m == nil {
		return nil
	}

	text := strings.Split(strings.ReplaceAll(m[1], `\r`, ""), `\n`)
	for i, t := range text {
		text[i] = strings.TrimSpace(t)
	}

	return text
}

// cutKeyEnd cuts a line that holds the end of a key's body and its END line in
// one string, joined by an escaped newline, before the END line. It returns
// "" for any other line, such as code that holds only an END line.
func cutKeyEnd(l string) (tail, end string) {
	loc := pemEndRE.FindStringIndex(l)
	if loc == nil || !strings.HasSuffix(strings.TrimRight(l[:loc[0]], " \t"), `\n`) || keyText(l[:loc[0]]) == nil {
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
// something else, such as a certificate, isn't one, unless it ends in one
// string with a key's END line. Without those lines a certificate's base64
// can't be told from a key's, so it's masked too, and every match is Generic.
// A key's short last line is missed when neither a full line nor the END line
// is next to it.
func maskKeyParts(lines []string, at []position) []Match {
	var matches []Match

	add := func(line int, text string) {
		matches = append(matches, Match{
			Kind:    privateKey,
			File:    at[line].file,
			ID:      id(text),
			Line:    line,
			Generic: true,
		})
	}

	for i := 0; i < len(lines); {
		// Git repeats a line from above the hunk in its header, and a line
		// of a key can be the one it picks. It may be from far above, so it
		// says nothing about the lines below.
		if header, ok := hunkheader.Parse(lines[i]); ok {
			if text, certain, _ := readKeyLine(header.After); certain {
				lines[i] = strings.TrimSuffix(lines[i], header.After) + maskKeyLine(header.After)
				add(i, text)
			}
			i++
			continue
		}

		start := i
		certain, ended := false, false
		var run strings.Builder

		for ; i < len(lines) && !ended && (i == start || !at[i].boundary); i++ {
			text, sure, end := readKeyLine(lines[i])
			if text == "" && (i == start || !isNoNewline(lines[i])) {
				break
			}
			certain, ended = certain || sure, end
			run.WriteString(text)
		}

		if i == start {
			i++
			continue
		}

		if ended || isKeyPart(lines, at, start, i, certain) {
			for j := start; j < i; j++ {
				lines[j] = maskKeyLine(lines[j])
			}
			add(start, run.String())
		}
	}

	return matches
}

// readKeyLine returns the base64 on l, or "" if l can't be a line of a key's
// body. certain says whether l is enough to be one on its own: it has a full
// line of it, or ends it. ended says whether the key's END line is in the same
// string, after the base64.
func readKeyLine(l string) (base64 string, certain, ended bool) {
	if tail, _ := cutKeyEnd(l); tail != "" {
		l, ended = tail, true
	}
	text := keyText(l)

	return strings.Join(text, ""), ended || slices.ContainsFunc(text, isFullKeyLine), ended
}

// isKeyPart reports whether the run of base64 in lines[start:end] is part of
// a private key (see maskKeyParts). certain says whether one of its lines is
// certain enough on its own (see readKeyLine).
func isKeyPart(lines []string, at []position, start, end int, certain bool) bool {
	first := start
	for first > 0 && !at[first].boundary && (blankRE.MatchString(lines[first-1]) || armorHeaderRE.MatchString(afterPrefix(lines[first-1]))) {
		first--
	}
	// The text of a hunk's header may be from far above.
	if first > 0 && !at[first].boundary && !at[first-1].boundary {
		if m := pemEdgeRE.FindStringSubmatch(lines[first-1]); m != nil && m[1] == "BEGIN" {
			return false
		}
	}

	for end < len(lines) && !at[end].boundary && blankRE.MatchString(lines[end]) {
		end++
	}
	if end < len(lines) && !at[end].boundary {
		if keyEndRE.MatchString(lines[end]) {
			return true
		}
		if m := pemEdgeRE.FindStringSubmatch(lines[end]); m != nil && m[1] == "END" && !pemEndRE.MatchString(lines[end]) {
			return false
		}
	}

	return certain
}

// maskKeyLine masks the base64 on a line of a run, or in the text of a hunk's
// header. Git's no newline line, the key's END line and escaped newlines stay.
func maskKeyLine(l string) string {
	if isNoNewline(l) {
		return l
	}

	body, end := cutKeyEnd(l)
	if body == "" {
		body = l
	}

	// Apart, or the "n" of an escaped newline would count as base64.
	parts := strings.Split(body, `\n`)
	for i, part := range parts {
		parts[i] = maskBody(part)
	}

	return strings.Join(parts, `\n`) + end
}
