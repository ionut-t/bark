// Package imports holds the import and export models of Python and TypeScript
// files, package.json exports resolution, and the tree-sitter helpers reading
// them, shared by the related-code lookups and the library lookups.
package imports

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/odvcencio/gotreesitter"
)

type node = gotreesitter.Node

// Descendants returns the nodes of the types below n, outermost first.
func Descendants(n *node, lang *gotreesitter.Language, types ...string) []*node {
	if n == nil {
		return nil
	}
	var out []*node
	var walk func(n *node)
	walk = func(n *node) {
		for i := 0; i < n.ChildCount(); i++ {
			c := n.Child(i)
			for _, t := range types {
				if c.Type(lang) == t {
					out = append(out, c)
				}
			}
			walk(c)
		}
	}
	walk(n)
	return out
}

func HasChild(n *node, lang *gotreesitter.Language, t string) bool {
	for i := 0; i < n.NamedChildCount(); i++ {
		if n.NamedChild(i).Type(lang) == t {
			return true
		}
	}
	return false
}

// FirstNamed returns n's first named child of type t.
func FirstNamed(n *node, lang *gotreesitter.Language, t string) *node {
	for i := 0; i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Type(lang) == t {
			return c
		}
	}
	return nil
}

// FirstCode returns n's first named child that isn't a comment, or nil.
func FirstCode(n *node, lang *gotreesitter.Language) *node {
	if n == nil {
		return nil
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Type(lang) != "comment" {
			return c
		}
	}
	return nil
}

// HasToken reports whether n has an unnamed child of type tok, such as :=.
func HasToken(n *node, tok string, lang *gotreesitter.Language) bool {
	for i := 0; i < n.ChildCount(); i++ {
		if c := n.Child(i); !c.IsNamed() && c.Type(lang) == tok {
			return true
		}
	}
	return false
}

// RustPathSegments splits a Rust path node into its identifier segments
// (unwrapping turbofish generic_type wrappers) and reports whether it
// starts with "::".
func RustPathSegments(n *node, lang *gotreesitter.Language, src []byte) (segs []string, leading, ok bool) {
	if n == nil {
		return nil, false, false
	}
	switch n.Type(lang) {
	case "identifier", "type_identifier", "self", "super", "crate":
		return []string{n.Text(src)}, false, true
	case "generic_type":
		return RustPathSegments(n.ChildByFieldName("type", lang), lang, src)
	case "scoped_identifier", "scoped_type_identifier":
		name := n.ChildByFieldName("name", lang)
		if name == nil || !IsIdent(name.Text(src)) {
			return nil, false, false
		}
		p := n.ChildByFieldName("path", lang)
		if p == nil {
			// Leading "::", e.g. ::serde_json.
			return []string{name.Text(src)}, true, true
		}
		ps, lead, ok := RustPathSegments(p, lang, src)
		if !ok {
			return nil, false, false
		}
		return append(ps, name.Text(src)), lead, true
	default:
		return nil, false, false
	}
}

// IdentStart and IdentChars are, for a character class, the characters
// a name may start with and hold past its first, other than _ and $, as
// Unicode's ID_Start and ID_Continue have them: letters of any script
// (café, école), and past the first combining marks, digits, connectors
// such as _ and the like (caf·e), with JavaScript's join controls (U+200C,
// U+200D). A JavaScript name may hold $ (flag$, $el), no other language's
// grammar gives one.
var (
	IdentStart = `\p{L}\p{Nl}` + classOf(unicode.Other_ID_Start)
	IdentChars = IdentStart + `\p{Mn}\p{Mc}\p{Nd}\p{Pc}\x{200C}\x{200D}` + classOf(unicode.Other_ID_Continue)
	IdentPat   = `[` + IdentStart + `_$][` + IdentChars + `$]*`
)

// classOf returns t's characters as the ranges of a character class.
func classOf(t *unicode.RangeTable) string {
	var b strings.Builder
	add := func(lo, hi, stride uint32) {
		for c := lo; c <= hi; c += stride {
			end := c
			if stride == 1 {
				end = hi
			}
			fmt.Fprintf(&b, `\x{%X}-\x{%X}`, c, end)
			if stride == 1 {
				break
			}
		}
	}
	for _, r := range t.R16 {
		add(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
	}
	for _, r := range t.R32 {
		add(r.Lo, r.Hi, r.Stride)
	}
	return b.String()
}

var identRe = regexp.MustCompile(`^` + IdentPat + `$`)

// IsIdent reports whether s is an identifier, one letter included.
func IsIdent(s string) bool {
	return identRe.MatchString(s)
}

// IsASCII reports whether s is all ASCII.
func IsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}
