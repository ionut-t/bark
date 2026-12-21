package enclosing

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
)

// Angular templates: a component's template calls its methods and reads
// its getters by bare name ((click)="save()", {{ title }}), in a file
// templateUrl names or inline. The template is then a caller of the
// member, which grep, searching code files, never finds.

// componentTemplate is an Angular component's template: the file
// templateUrl names, or the inline template's text and the lines it spans.
type componentTemplate struct {
	url        string // repository path; "" for an inline template
	text       string
	start, end int // an inline template's lines in its file
}

// readComponentTemplate returns the template of the TypeScript class n,
// declared in the file at p, from its @Component decorator: nil if it has
// none, or an inline one with substitutions (${...}), which can't be read.
func readComponentTemplate(n *node, lang *gotreesitter.Language, src []byte, p string) *componentTemplate {
	var decorators []*node
	for _, holder := range []*node{n, n.Parent()} {
		if holder == nil || (holder != n && holder.Type(lang) != "export_statement") {
			continue
		}

		for i := 0; i < holder.ChildCount(); i++ {
			if holder.FieldNameForChild(i, lang) == "decorator" {
				decorators = append(decorators, holder.Child(i))
			}
		}
	}

	for _, dec := range decorators {
		if dec.NamedChildCount() == 0 {
			continue
		}

		c := dec.NamedChild(0)
		fn := c.ChildByFieldName("function", lang)
		args := c.ChildByFieldName("arguments", lang)

		if c.Type(lang) != "call_expression" || fn == nil || fn.Text(src) != "Component" || args == nil || args.NamedChildCount() == 0 {
			continue
		}

		obj := args.NamedChild(0)
		if obj.Type(lang) != "object" {
			continue
		}

		for i := 0; i < obj.NamedChildCount(); i++ {
			pair := obj.NamedChild(i)
			key, v := pair.ChildByFieldName("key", lang), pair.ChildByFieldName("value", lang)
			if pair.Type(lang) != "pair" || key == nil || v == nil {
				continue
			}

			text := v.Text(src)
			switch {
			case key.Text(src) == "templateUrl" && v.Type(lang) == "string":
				return &componentTemplate{url: path.Join(path.Dir(p), strings.Trim(text, `'"`))}
			case key.Text(src) == "template" && (v.Type(lang) == "string" || v.Type(lang) == "template_string"):
				if imports.HasChild(v, lang, "template_substitution") || len(text) < 2 {
					return nil
				}
				return &componentTemplate{text: text[1 : len(text)-1], start: int(v.StartPoint().Row) + 1, end: int(v.EndPoint().Row) + 1}
			}
		}
	}

	return nil
}

var (
	// templateInterpolation is {{ expression }}.
	templateInterpolation = regexp.MustCompile(`\{\{([\s\S]*?)\}\}`)
	// templateBinding is a bound attribute and its expression: [x]="...",
	// (x)="...", [(x)]="...", *ngIf="...", bind-x, on-x, bindon-x.
	templateBinding = regexp.MustCompile(`(?:^|\s)(?:\[\(?[^\]\s=()]+\)?\]|\([^)\s=]+\)|\*[\w.-]+|(?:bind|on|bindon)-[\w.-]+)\s*=\s*(?:"([^"]*)"|'([^']*)')`)
	// templateBlock is a control flow block's opening: @if (, @for (.
	templateBlock = regexp.MustCompile(`@(?:if|else\s+if|for|switch|case|defer)\s*\(`)
	// templateLet is @let name = expression;
	templateLet = regexp.MustCompile(`@let\s+` + imports.IdentPat + `\s*=([^;]*);`)
)

// templateRefs returns the lines (1-based) of text, an Angular template,
// whose expressions name the component member name: a bare name, or on
// this. Not a property of another value (form.save), a pipe (| save), an
// object key ({ save: x }), or text outside expressions. A template that
// declares a local of the name (#save, let save, as save, @for (save of,
// @let save) can't be told apart: none.
func templateRefs(text, name string) []int {
	q := regexp.QuoteMeta(name)
	local := regexp.MustCompile(`(?:#|\blet-|\bref-|\blet\s+|\bas\s+|@for\s*\(\s*|@let\s+)` + q + `(?:[^` + imports.IdentChars + `$]|$)`)
	if local.MatchString(text) {
		return nil
	}

	var out []int
	for _, sp := range templateExpressions(text) {
		expr := blankStrings(text[sp[0]:sp[1]])
		for i := 0; ; i++ {
			at := strings.Index(expr[i:], name)
			if at < 0 {
				break
			}

			i += at
			if isTemplateRef(expr, i, len(name)) {
				line := 1 + strings.Count(text[:sp[0]+i], "\n")
				if !slices.Contains(out, line) {
					out = append(out, line)
				}
			}
		}
	}

	slices.Sort(out)
	return out
}

// templateExpressions returns the byte ranges [start, end) of the
// expressions in text: interpolations, bound attributes' values, control
// flow blocks' parameters and @let values.
func templateExpressions(text string) [][2]int {
	var out [][2]int
	for _, m := range templateInterpolation.FindAllStringSubmatchIndex(text, -1) {
		out = append(out, [2]int{m[2], m[3]})
	}

	for _, m := range templateBinding.FindAllStringSubmatchIndex(text, -1) {
		if m[2] >= 0 {
			out = append(out, [2]int{m[2], m[3]})
		} else {
			out = append(out, [2]int{m[4], m[5]})
		}
	}

	for _, m := range templateLet.FindAllStringSubmatchIndex(text, -1) {
		out = append(out, [2]int{m[2], m[3]})
	}

	for _, m := range templateBlock.FindAllStringIndex(text, -1) {
		depth, quote := 1, byte(0)
		for i := m[1]; i < len(text); i++ {
			c := text[i]
			switch {
			case quote != 0 && c == '\\':
				i++ // an escaped character: 'it\'s'
			case quote != 0:
				if c == quote {
					quote = 0
				}
			case c == '\'' || c == '"':
				quote = c
			case c == '(':
				depth++
			case c == ')':
				depth--
			}

			if depth == 0 {
				out = append(out, [2]int{m[1], i})
				break
			}
		}
	}

	return out
}

// blankStrings returns expr with the text of its string literals blanked.
func blankStrings(expr string) string {
	b := []byte(expr)
	var quote byte

	for i := 0; i < len(b); i++ {
		switch c := b[i]; {
		case quote != 0 && c == '\\':
			b[i] = ' ' // an escape and its character: 'it\'s'
			if i+1 < len(b) {
				i++
				b[i] = ' '
			}
		case quote != 0 && c == quote:
			quote = 0
		case quote != 0:
			b[i] = ' '
		case c == '\'' || c == '"' || c == '`':
			quote = c
		}
	}

	return string(b)
}

// isTemplateRef reports whether the n bytes of expr at i are a reference to
// a member of the component: a whole name, bare or on this, and not a
// pipe's name or an object's key.
func isTemplateRef(expr string, i, n int) bool {
	before, _ := utf8.DecodeLastRuneInString(expr[:i])
	after, _ := utf8.DecodeRuneInString(expr[i+n:])
	if identRune(before) || identRune(after) {
		return false
	}
	prev := strings.TrimRight(expr[:i], " \t\r\n")
	next := strings.TrimLeft(expr[i+n:], " \t\r\n")

	switch {
	case strings.HasSuffix(prev, "."):
		// x.save, x?.save: another value's; this.save is the component's.
		owner := strings.TrimRight(strings.TrimSuffix(prev, "."), " \t\r\n")
		last, _ := utf8.DecodeLastRuneInString(strings.TrimSuffix(owner, "this"))
		return strings.HasSuffix(owner, "this") && !identRune(last)
	case strings.HasSuffix(prev, "|") && !strings.HasSuffix(prev, "||"):
		return false // a pipe
	case strings.HasPrefix(next, ":") && !strings.HasPrefix(next, "::"):
		// { save: x }, a key; a ternary's branch (c ? save : x) isn't.
		return prev != "" && !strings.HasSuffix(prev, "{") && !strings.HasSuffix(prev, ",") && !strings.HasSuffix(prev, ";")
	}

	return true
}

// templateCaller returns the template of the component that declares the
// method d, as a calling site: the file it is in, the declaration that
// stands for it, and its lines that name d. ok is false when d isn't a
// component's member, or its template doesn't name it.
func (r *related) templateCaller(d decl) (f *parsedFile, enc decl, lines []int, ok bool) {
	from := r.files[d.path]
	// A template reads a getter, never a setter of the name.
	if from == nil || from.ts == nil || d.owner == "" || d.name == "constructor" || d.setter {
		return nil, decl{}, nil, false
	}

	cls, found := from.enclosingType(d.start)
	if !found || cls.name != d.owner || cls.template == nil {
		return nil, decl{}, nil, false
	}

	t := cls.template
	name := cls.name + " template"
	if t.url == "" {
		for _, l := range templateRefs(t.text, d.name) {
			lines = append(lines, t.start+l-1)
		}

		return from, decl{name: name, path: d.path, start: t.start, end: t.end}, lines, len(lines) > 0
	}

	f = r.files[t.url]
	if f == nil {
		src, err := r.read(t.url)
		if err != nil {
			return nil, decl{}, nil, false
		}

		f = &parsedFile{path: t.url, lines: strings.Split(strings.TrimSuffix(string(src), "\n"), "\n")}
		r.files[t.url] = f
	}

	lines = templateRefs(strings.Join(f.lines, "\n"), d.name)
	return f, decl{name: name, path: t.url, start: 1, end: len(f.lines)}, lines, len(lines) > 0
}
