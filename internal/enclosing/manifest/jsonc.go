package manifest

import "strings"

// StripJSONC removes the comments and trailing commas tsconfig files allow.
func StripJSONC(src []byte) []byte {
	return dropTrailingCommas(dropComments(src))
}

// scanJSON calls f for each byte outside strings with its index, and
// copies the rest; f returns how many bytes it consumed and what to write
// instead.
func scanJSON(src []byte, f func(i int) (n int, out []byte)) []byte {
	var b []byte
	inStr := false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case inStr:
			b = append(b, c)
			if c == '\\' && i+1 < len(src) {
				i++
				b = append(b, src[i])
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
			b = append(b, c)
		default:
			n, out := f(i)
			b = append(b, out...)
			i += n - 1
		}
	}
	return b
}

// dropComments removes the // and /* */ comments outside strings: a line
// comment up to its newline, a block comment as a single space.
func dropComments(src []byte) []byte {
	return scanJSON(src, func(i int) (int, []byte) {
		switch {
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '/':
			j := i
			for j < len(src) && src[j] != '\n' {
				j++
			}
			return j - i, nil
		case src[i] == '/' && i+1 < len(src) && src[i+1] == '*':
			j := i + 2
			for j+1 < len(src) && (src[j] != '*' || src[j+1] != '/') {
				j++
			}
			return min(j+2, len(src)) - i, []byte{' '}
		}
		return 1, src[i : i+1]
	})
}

// dropTrailingCommas removes the commas outside strings that only
// whitespace separates from a closing } or ].
func dropTrailingCommas(src []byte) []byte {
	return scanJSON(src, func(i int) (int, []byte) {
		if src[i] == ',' {
			j := i + 1
			for j < len(src) && strings.ContainsRune(" \t\r\n", rune(src[j])) {
				j++
			}
			if j < len(src) && (src[j] == '}' || src[j] == ']') {
				return 1, nil
			}
		}
		return 1, src[i : i+1]
	})
}
