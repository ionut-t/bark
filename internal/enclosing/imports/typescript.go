// Package imports holds the import and export models of Python and TypeScript
// files, and package.json exports resolution, shared by the related-code
// lookups and the library lookups.
package imports

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
)

type node = gotreesitter.Node

// nodeBuiltins are Node's built-in modules that may be imported without
// the node: prefix, their subpaths included.
var nodeBuiltins = sets.Of("assert", "assert/strict", "async_hooks", "buffer", "child_process", "cluster", "console", "constants", "crypto",
	"dgram", "diagnostics_channel", "dns", "dns/promises", "domain", "events", "fs", "fs/promises", "http", "http2", "https",
	"inspector", "inspector/promises", "module", "net",
	"os", "path", "path/posix", "path/win32", "perf_hooks", "process", "punycode", "querystring",
	"readline", "readline/promises", "repl", "stream", "stream/consumers", "stream/promises", "stream/web", "string_decoder",
	"sys", "timers", "timers/promises", "tls", "trace_events", "tty", "url", "util", "util/types", "v8", "vm", "wasi", "worker_threads", "zlib")

// IsNodeBuiltin reports whether an import of source is Node's to resolve,
// never a package's. Node compares the whole specifier: assert/strict is its
// own, and assert/build/assert a file of the installed package assert. Any
// node: name counts, even one Node doesn't have: it can't be a package.
func IsNodeBuiltin(source string) bool {
	return strings.HasPrefix(source, "node:") || nodeBuiltins[source]
}

// TSImport is a name a file imports: the module and the name it exports
// ("default", or "*" for import * as ns). Source is "" for a module whose
// path can't be read (see TSSource).
type TSImport struct{ Source, Name string }

// TSReexport is export { name as as } from 'source', or, if namespace,
// export * as as from 'source'.
type TSReexport struct {
	Source, Name, As string
	Namespace        bool
}

// TSModule is what a TypeScript file imports and exports.
type TSModule struct {
	// Decoded reports whether local names are decoded here (cl\u0069ent
	// as client), as in a declaration file, whose every name Bark reads
	// decoded; else as written: a repository file's names were decoded
	// before it was parsed (see respell).
	Decoded   bool
	Imports   map[string]TSImport // by local name
	Reexports []TSReexport
	// ExportAll are the modules of export * from.
	ExportAll []string
	// LocalExports maps export { a as b } (without from) b to a.
	LocalExports map[string]string
	// DefaultName is the declaration export default names.
	DefaultName string
	// HasDefault reports whether the module declares a default export in
	// any form: export default (of a name, an anonymous declaration or an
	// expression), export { a as default }, or a re-export as default.
	HasDefault bool
}

// ReadTSModule records n, a top-level import or export statement, in m.
func ReadTSModule(m *TSModule, n *node, lang *gotreesitter.Language, src []byte) {
	t := n.Type(lang)
	from := n.ChildByFieldName("source", lang)
	source := TSSource(from, src)
	// text returns the local name n spells: decoded, or as written; see
	// TSModule.Decoded.
	text := func(n *node) string {
		if n == nil {
			return ""
		}
		if m.Decoded {
			return TSIdent(n.Text(src))
		}
		return n.Text(src)
	}
	switch t {
	case "import_statement":
		if from == nil {
			return
		}
		for _, c := range syntax.Descendants(n, lang, "import_clause") {
			for i := 0; i < c.NamedChildCount(); i++ {
				switch k := c.NamedChild(i); k.Type(lang) {
				case "identifier":
					m.Imports[text(k)] = TSImport{source, "default"}
				case "namespace_import":
					if id := syntax.FirstCode(k, lang); id != nil {
						m.Imports[text(id)] = TSImport{source, "*"}
					}
				case "named_imports":
					for _, s := range syntax.Descendants(k, lang, "import_specifier") {
						nameNode := s.ChildByFieldName("name", lang)
						name, ok := TSExportName(nameNode, lang, src)
						if !ok || name == "*" {
							continue // "*" would read as import * as: unknown
						}

						alias := text(s.ChildByFieldName("alias", lang))
						if alias == "" {
							alias = text(nameNode)
						}
						m.Imports[alias] = TSImport{source, name}
					}
				}
			}
		}
	case "export_statement":
		isDefault := false
		for i := 0; i < n.ChildCount(); i++ {
			if c := n.Child(i); !c.IsNamed() && c.Text(src) == "default" {
				isDefault = true
			}
		}
		if isDefault {
			m.HasDefault = true
			if d := n.ChildByFieldName("declaration", lang); d != nil {
				m.DefaultName = text(d.ChildByFieldName("name", lang))
			} else if v := n.ChildByFieldName("value", lang); v != nil && v.Type(lang) == "identifier" {
				m.DefaultName = text(v)
			}
			return
		}
		clauses := syntax.Descendants(n, lang, "export_clause")
		switch {
		case len(clauses) > 0:
			for _, s := range syntax.Descendants(clauses[0], lang, "export_specifier") {
				// The name is a local binding, as written, unless from
				// names another module's export; as is this module's
				// export name.
				nameNode := s.ChildByFieldName("name", lang)
				exportName, ok := TSExportName(nameNode, lang, src)
				name := exportName
				if from == nil {
					name = text(nameNode)
					ok = ok && nameNode.Type(lang) != "string"
				}
				as, asOK := exportName, ok
				if a := s.ChildByFieldName("alias", lang); a != nil {
					as, asOK = TSExportName(a, lang, src)
				}

				if !ok || !asOK {
					// A name Bark can't read may be default: never the
					// module itself as a synthetic default.
					m.HasDefault = true
					continue
				}

				if as == "default" {
					m.HasDefault = true
				}

				if from != nil {
					m.Reexports = append(m.Reexports, TSReexport{Source: source, Name: name, As: as})
				} else {
					m.LocalExports[as] = name
				}
			}
		case from == nil:
		case syntax.HasChild(n, lang, "namespace_export"):
			as, ok := TSExportName(syntax.FirstCode(syntax.FirstNamed(n, lang, "namespace_export"), lang), lang, src)

			if !ok || as == "default" {
				m.HasDefault = true
			}

			if ok {
				m.Reexports = append(m.Reexports, TSReexport{Source: source, As: as, Namespace: true})
			}
		default:
			m.ExportAll = append(m.ExportAll, source)
		}
	}
}

// TSSource returns the module path the string literal n spells, its quotes
// cut and its escapes decoded. It returns "", which names no module, without
// a literal or for one that doesn't decode.
func TSSource(n *node, src []byte) string {
	if n == nil {
		return ""
	}

	source, _ := unquote(n.Text(src))

	return source
}

// TSExportName returns the module export name n spells, its escapes
// decoded: an identifier (d\u0065fault), or a string literal
// (export { a as "default" }). It reports false for one that isn't a
// valid name. A string's escapes are decoded only here: parse decodes
// only identifiers.
func TSExportName(n *node, lang *gotreesitter.Language, src []byte) (string, bool) {
	if n == nil {
		return "", false
	}

	if n.Type(lang) != "string" {
		text := n.Text(src)
		if !strings.Contains(text, "\\") {
			return text, true
		}
		return JSUnescape(text)
	}

	return unquote(n.Text(src))
}

// unquote returns the value of the JavaScript string literal text, or false
// for one that doesn't decode.
func unquote(text string) (string, bool) {
	if len(text) < 2 {
		return "", false
	}

	return JSUnescape(text[1 : len(text)-1])
}

// TSIdent returns the name the identifier text spells, its escapes
// (cl\u0069ent) decoded; text that doesn't decode is returned as it is,
// to match nothing it doesn't spell.
func TSIdent(text string) string {
	if !strings.Contains(text, "\\") {
		return text
	}
	if s, ok := JSUnescape(text); ok {
		return s
	}
	return text
}

// JSUnescape decodes the escapes of s, a JavaScript string literal's
// content in strict mode code (a module). It reports false for a string
// strict mode rejects (an octal escape, a bad hex escape) and for one
// with a lone surrogate, which no module export name holds.
func JSUnescape(s string) (string, bool) {
	var units []uint16
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r != '\\' {
			units = utf16.AppendRune(units, r)
			continue
		}
		if i >= len(s) {
			return "", false
		}
		r, size = utf8.DecodeRuneInString(s[i:])
		i += size
		switch r {
		case '\n', '\u2028', '\u2029':
		case '\r':
			if i < len(s) && s[i] == '\n' {
				i++
			}
		case 'b':
			units = append(units, '\b')
		case 'f':
			units = append(units, '\f')
		case 'n':
			units = append(units, '\n')
		case 'r':
			units = append(units, '\r')
		case 't':
			units = append(units, '\t')
		case 'v':
			units = append(units, '\v')
		case '0':
			if i < len(s) && s[i] >= '0' && s[i] <= '9' {
				return "", false
			}
			units = append(units, 0)
		case '1', '2', '3', '4', '5', '6', '7', '8', '9':
			return "", false
		case 'x':
			v, err := strconv.ParseUint(s[i:min(i+2, len(s))], 16, 8)
			if err != nil || i+2 > len(s) {
				return "", false
			}
			units = append(units, uint16(v))
			i += 2
		case 'u':
			var hex string
			if strings.HasPrefix(s[i:], "{") {
				end := strings.IndexByte(s[i:], '}')
				if end < 2 {
					return "", false
				}
				hex, i = s[i+1:i+end], i+end+1
			} else {
				if i+4 > len(s) {
					return "", false
				}
				hex, i = s[i:i+4], i+4
			}
			v, err := strconv.ParseUint(hex, 16, 32)
			if err != nil || v > unicode.MaxRune || strings.ContainsAny(hex, "+-") {
				return "", false
			}
			if v > 0xFFFF {
				units = utf16.AppendRune(units, rune(v))
			} else {
				units = append(units, uint16(v))
			}
		default:
			units = utf16.AppendRune(units, r)
		}
	}

	// A lone surrogate: a high one not followed by a low one, or a low one
	// on its own.
	for i := 0; i < len(units); i++ {
		switch u := rune(units[i]); {
		case u >= 0xD800 && u < 0xDC00:
			if i+1 >= len(units) || units[i+1] < 0xDC00 || units[i+1] > 0xDFFF {
				return "", false
			}
			i++
		case u >= 0xDC00 && u <= 0xDFFF:
			return "", false
		}
	}
	return string(utf16.Decode(units)), true
}

// SplitPackage splits a bare module name into the package and the subpath
// its exports would list: "@org/devkit/testing" is "@org/devkit" and
// "./testing", "@org/devkit" is "@org/devkit" and ".".
func SplitPackage(source string) (name, sub string) {
	parts := strings.SplitN(source, "/", 3)
	n := 1

	if strings.HasPrefix(source, "@") {
		if len(parts) < 2 {
			return "", ""
		}
		n = 2
	}

	name = strings.Join(parts[:min(n, len(parts))], "/")
	if rest := strings.TrimPrefix(source, name); rest != "" {
		return name, "." + rest
	}

	return name, "."
}
