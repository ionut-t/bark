package enclosing

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/hunkheader"
)

// deletedAboveLines returns, per file, the new-side lines that only
// deletions map to (the line after each block of deleted lines, as in
// ModifiedLinesFromDiff), with no added line there. A block whose last
// statement is only a decorator or attribute (@cache, @Component({...}),
// #[inline]) maps to false: it belonged to the declaration on the line after
// it, and changes how that declaration is called.
func deletedAboveLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var file string
	line := -1
	// lost is set after a hunk header that doesn't parse: nothing is
	// recorded until the next file.
	lost := false
	// stmt is the current deleted block's last statement: its lines from
	// one that starts outside brackets, joined; depth its open brackets.
	var stmt strings.Builder
	depth := 0
	reset := func() { stmt.Reset(); depth = 0 }
	var syntax lexSyntax
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case startsFileSection(l):
			file, line, lost = "", -1, false
			reset()
		case lost:
		case line == -1 && strings.HasPrefix(l, "+++ "):
			file = diffs.NewFilePath(l)
			syntax = syntaxOf(file)
		case strings.HasPrefix(l, "@@"):
			reset()
			h, ok := hunkheader.Parse(l)
			if !ok || h.Overflow {
				lost = true
				continue
			}

			// The line before the hunk, as in ModifiedLinesFromDiff.
			line = h.NewStart
			if h.NewCount > 0 {
				line--
			}
		case file == "" || line < 0:
		case strings.HasPrefix(l, "-"):
			if t := strings.TrimSpace(l[1:]); t != "" {
				if depth == 0 {
					stmt.Reset()
				}
				stmt.WriteString(t)
				stmt.WriteByte('\n')
				depth = max(0, depth+bracketDepth(t, syntax))
			}
			if out[file] == nil {
				out[file] = map[int]bool{}
			}
			out[file][line+1] = !annotationOnly(stmt.String(), syntax)
		case strings.HasPrefix(l, "+"):
			line++
			reset()
			if out[file] != nil {
				delete(out[file], line) // a deletion replaced by this line
			}
		case strings.HasPrefix(l, " "):
			line++
			reset()
		}
	}
	return out
}

// lexSyntax is how a language writes comments and strings, for scanning
// a deleted line's brackets without its file's parse tree.
type lexSyntax struct {
	hashComments bool // Python: # starts a comment, not // or /* */
	rustChars    bool // Rust: ' starts a char ('(', '\\'') or a lifetime ('a)
}

func syntaxOf(file string) lexSyntax {
	switch path.Ext(file) {
	case ".py", ".pyi":
		return lexSyntax{hashComments: true}
	case ".rs":
		return lexSyntax{rustChars: true}
	}
	return lexSyntax{}
}

// code calls visit with each byte of s, and its index, that is code: not
// in a string or comment. A string's or char's opening quote is visited, as
// code that is there, so the string inside is never read as brackets. A
// string or comment ends with its line, so a
// multi-line one is misread; that can only make a block look like more than
// an annotation (see annotationOnly), never less.
func (x lexSyntax) code(s string, visit func(i int, c byte)) {
	var quote byte // the open string's quote
	comment := 0   // 1 in a line comment, 2 in a block comment
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\n':
			quote = 0
			if comment == 1 {
				comment = 0
			}
		case comment == 1:
		case comment == 2:
			if c == '*' && i+1 < len(s) && s[i+1] == '/' {
				comment = 0
				i++
			}
		case quote != 0:
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
		case c == '\'' && x.rustChars:
			visit(i, c)
			i += rustChar(s[i:]) // a lifetime is code, and no bracket
		case c == '"' || c == '`' || c == '\'':
			visit(i, c)
			quote = c
		case x.hashComments && c == '#':
			comment = 1
		case !x.hashComments && c == '/' && i+1 < len(s) && (s[i+1] == '/' || s[i+1] == '*'):
			comment = 1
			if s[i+1] == '*' {
				comment = 2
			}
			i++
		default:
			visit(i, c)
		}
	}
}

// rustChar returns how many bytes after the ' that starts s a Rust char
// literal takes ('(' 2, '\” 3, '\u{28}' 7), or 0 for a lifetime ('a) or a
// quote that doesn't close on its line.
func rustChar(s string) int {
	line, _, _ := strings.Cut(s, "\n") // a char literal never spans lines
	if strings.HasPrefix(line, "'\\") {
		if len(line) > 3 {
			if end := strings.IndexByte(line[3:], '\''); end >= 0 {
				return end + 3
			}
		}

		return 0
	}

	_, n := utf8.DecodeRuneInString(line[1:])
	if n > 0 && 1+n < len(line) && line[1+n] == '\'' {
		return n + 1
	}

	return 0
}

// bracketDepth returns how many more brackets s opens than it closes, in
// its code.
func bracketDepth(s string, x lexSyntax) int {
	n := 0
	x.code(s, func(_ int, c byte) {
		switch c {
		case '(', '[', '{':
			n++
		case ')', ']', '}':
			n--
		}
	})
	return n
}

// annotationOnly reports whether s is a decorator (@name, @a.b(...)) or a
// Rust attribute (#[...]) and nothing else, such as the field or function
// it decorates.
func annotationOnly(s string, x lexSyntax) bool {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "#["):
		s = s[1:]
	case strings.HasPrefix(s, "@"):
		name := strings.IndexFunc(s[1:], func(c rune) bool {
			return c != '.' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
		})
		if len(s) == 1 || name == 0 {
			return false
		}
		if name < 0 {
			return true // @name alone
		}
		s = s[1+name:]
		first := -1 // the first code after the name

		x.code(s, func(i int, c byte) {
			if first < 0 && !unicode.IsSpace(rune(c)) {
				first = i
			}
		})

		if first < 0 {
			return true // @name and a comment
		}

		if s[first] != '(' {
			return false
		}

		s = s[first:]
	default:
		return false
	}
	// s starts with the bracket that opens the arguments: they must close
	// with nothing but comments after them.
	depth, closed, more := 0, false, false
	x.code(s, func(_ int, c byte) {
		switch {
		case closed:
			more = more || !unicode.IsSpace(rune(c))
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			closed = depth == 0
		}
	})
	return closed && !more
}
