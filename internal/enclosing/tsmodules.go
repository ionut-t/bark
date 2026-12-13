package enclosing

import (
	"bytes"
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"
	"go.yaml.in/yaml/v3"
)

// TypeScript module resolution: a name a file imports is looked up in the
// file it is imported from, through relative paths, tsconfig path aliases
// (an Nx workspace's @org/models), workspace packages (a package.json
// name, linked by the importer's package.json) and barrel files (export *
// from), instead of by grep. That finds the right declaration of a common
// name like Project, and one imported under an alias.

// tsImport is a name a file imports: the module and the name it exports
// ("default", or "*" for import * as ns).
type tsImport struct{ source, name string }

// tsReexport is export { name as as } from 'source', or, if namespace,
// export * as as from 'source'.
type tsReexport struct {
	source, name, as string
	namespace        bool
}

// tsModule is what a TypeScript file imports and exports.
type tsModule struct {
	// decoded reports whether local names are decoded here (cl\u0069ent
	// as client), as in a declaration file, whose every name Bark reads
	// decoded; else as written: a repository file's names were decoded
	// before it was parsed (decodeTSNames).
	decoded   bool
	imports   map[string]tsImport // by local name
	reexports []tsReexport
	// exportAll are the modules of export * from.
	exportAll []string
	// localExports maps export { a as b } (without from) b to a.
	localExports map[string]string
	// defaultName is the declaration export default names.
	defaultName string
	// hasDefault reports whether the module declares a default export in
	// any form: export default (of a name, an anonymous declaration or an
	// expression), export { a as default }, or a re-export as default.
	hasDefault bool
	// values are the identifiers passed as values, by line: arguments,
	// array elements and property values, such as f in map(f) or { f }.
	values map[int][]call
}

// isTSValue reports whether n, an identifier, is passed as a value: an
// argument, an array element or a property's value.
func isTSValue(n *node, lang *gotreesitter.Language) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	switch p.Type(lang) {
	case "arguments", "array":
		return true
	case "pair":
		v := p.ChildByFieldName("value", lang)
		return v != nil && v.StartByte() == n.StartByte()
	}
	return false
}

// importedFunctions returns the functions line of f passes as values, such
// as f in map(f), { f } or canActivate: [guard]: names f imports from a module in
// the repository that declares a function of that name. Only imports are
// followed, so no name is searched for: a name used as a value is too
// often something else (a local, a constant) to look up by name.
func (r *related) importedFunctions(f *parsedFile, line int) []ref {
	if f.ts == nil {
		return nil
	}
	var out []ref
	for _, c := range f.ts.values[line] {
		if imp, ok := f.ts.imports[c.name]; !ok || imp.name == "*" || f.shadows(c.name, c.line, c.col) {
			continue
		}
		ds, _ := r.resolveImport(c, f)
		if slices.ContainsFunc(ds, func(d decl) bool { return d.callable && !d.isType }) {
			out = append(out, ref{c, f})
		}
	}
	return out
}

// readTSModule records n, a top-level import or export statement, in m.
func readTSModule(m *tsModule, n *node, lang *gotreesitter.Language, src []byte) {
	t := n.Type(lang)
	source := ""
	if s := n.ChildByFieldName("source", lang); s != nil {
		source = strings.Trim(s.Text(src), "'\"`")
	}
	// text returns the local name n spells: decoded, or as written; see
	// tsModule.decoded.
	text := func(n *node) string {
		if n == nil {
			return ""
		}
		if m.decoded {
			return tsIdent(n.Text(src))
		}
		return n.Text(src)
	}
	switch t {
	case "import_statement":
		if source == "" {
			return
		}
		for _, c := range descendants(n, lang, "import_clause") {
			for i := 0; i < c.NamedChildCount(); i++ {
				switch k := c.NamedChild(i); k.Type(lang) {
				case "identifier":
					m.imports[text(k)] = tsImport{source, "default"}
				case "namespace_import":
					if id := firstCode(k, lang); id != nil {
						m.imports[text(id)] = tsImport{source, "*"}
					}
				case "named_imports":
					for _, s := range descendants(k, lang, "import_specifier") {
						nameNode := s.ChildByFieldName("name", lang)
						name, ok := tsExportName(nameNode, lang, src)
						if !ok || name == "*" {
							continue // "*" would read as import * as: unknown
						}

						alias := text(s.ChildByFieldName("alias", lang))
						if alias == "" {
							alias = text(nameNode)
						}
						m.imports[alias] = tsImport{source, name}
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
			m.hasDefault = true
			if d := n.ChildByFieldName("declaration", lang); d != nil {
				m.defaultName = text(d.ChildByFieldName("name", lang))
			} else if v := n.ChildByFieldName("value", lang); v != nil && v.Type(lang) == "identifier" {
				m.defaultName = text(v)
			}
			return
		}
		clauses := descendants(n, lang, "export_clause")
		switch {
		case len(clauses) > 0:
			for _, s := range descendants(clauses[0], lang, "export_specifier") {
				// The name is a local binding, as written, unless from
				// names another module's export; as is this module's
				// export name.
				nameNode := s.ChildByFieldName("name", lang)
				exportName, ok := tsExportName(nameNode, lang, src)
				name := exportName
				if source == "" {
					name = text(nameNode)
					ok = ok && nameNode.Type(lang) != "string"
				}
				as, asOK := exportName, ok
				if a := s.ChildByFieldName("alias", lang); a != nil {
					as, asOK = tsExportName(a, lang, src)
				}

				if !ok || !asOK {
					// A name Bark can't read may be default: never the
					// module itself as a synthetic default.
					m.hasDefault = true
					continue
				}

				if as == "default" {
					m.hasDefault = true
				}

				if source != "" {
					m.reexports = append(m.reexports, tsReexport{source: source, name: name, as: as})
				} else {
					m.localExports[as] = name
				}
			}
		case source == "":
		case hasChild(n, lang, "namespace_export"):
			as, ok := tsExportName(firstCode(firstNamed(n, lang, "namespace_export"), lang), lang, src)

			if !ok || as == "default" {
				m.hasDefault = true
			}

			if ok {
				m.reexports = append(m.reexports, tsReexport{source: source, as: as, namespace: true})
			}
		default:
			m.exportAll = append(m.exportAll, source)
		}
	}
}

// tsExportName returns the module export name n spells, its escapes
// decoded: an identifier (d\u0065fault), or a string literal
// (export { a as "default" }). It reports false for one that isn't a
// valid name. A string's escapes are decoded only here: decodeTSNames
// leaves strings as written.
func tsExportName(n *node, lang *gotreesitter.Language, src []byte) (string, bool) {
	if n == nil {
		return "", false
	}

	if n.Type(lang) != "string" {
		text := n.Text(src)
		if !strings.Contains(text, "\\") {
			return text, true
		}
		return jsUnescape(text)
	}

	text := n.Text(src)
	if len(text) < 2 {
		return "", false
	}
	return jsUnescape(text[1 : len(text)-1])
}

// tsIdent returns the name the identifier text spells, its escapes
// (cl\u0069ent) decoded; text that doesn't decode is returned as it is,
// to match nothing it doesn't spell.
func tsIdent(text string) string {
	if !strings.Contains(text, "\\") {
		return text
	}
	if s, ok := jsUnescape(text); ok {
		return s
	}
	return text
}

// decodeTSNames returns src with the escapes of its identifiers
// (R\u0065dis, caf\u{e9}) decoded, and whether there were any: escapes
// leave the names the same, and only one spelling of each is then read.
// Escapes in strings, templates and comments stay. An escaped name that
// spells a keyword (\u0061sync) stays as written, as decoded it may read
// as the keyword: it isn't a name Bark reads. After a dot (r.g\u0065t()),
// it is decoded.
func decodeTSNames(root *node, lang *gotreesitter.Language, src []byte) ([]byte, bool) {
	if !bytes.Contains(src, []byte(`\u`)) {
		return nil, false
	}

	type span struct {
		start, end uint32
		name       string
	}

	var spans []span
	var walk func(n *node)
	walk = func(n *node) {
		if n.ChildCount() > 0 {
			for i := 0; i < n.ChildCount(); i++ {
				walk(n.Child(i))
			}
			return
		}
		if !strings.HasSuffix(n.Type(lang), "identifier") {
			return
		}

		text := n.Text(src)
		if !strings.Contains(text, `\`) {
			return
		}

		name, ok := jsUnescape(text)
		bare := strings.TrimPrefix(name, "#") // a private name: #c\u0061che
		p := n.Parent()
		member := p != nil && p.Type(lang) == "member_expression" // after a dot, never a keyword

		if ok && isIdent(bare) && (member || !jsKeywords[bare]) {
			spans = append(spans, span{n.StartByte(), n.EndByte(), name})
		}
	}

	walk(root)
	if len(spans) == 0 {
		return nil, false
	}

	var b bytes.Buffer
	last := uint32(0)
	for _, s := range spans {
		b.Write(src[last:s.start])
		b.WriteString(s.name)
		last = s.end
	}

	b.Write(src[last:])
	return b.Bytes(), true
}

// jsKeywords are JavaScript's and TypeScript's reserved words and the
// contextual keywords their grammars read as keywords in some places.
var jsKeywords = set("break", "case", "catch", "class", "const", "continue", "debugger", "default", "delete", "do",
	"else", "enum", "export", "extends", "false", "finally", "for", "function", "if", "import", "in", "instanceof",
	"new", "null", "return", "super", "switch", "this", "throw", "true", "try", "typeof", "var", "void", "while",
	"with", "yield", "await", "let", "static", "implements", "interface", "package", "private", "protected",
	"public", "async", "of", "get", "set", "as", "from", "type", "declare", "abstract", "readonly", "namespace",
	"module", "global", "keyof", "infer", "is", "asserts", "satisfies", "accessor", "override", "out", "unique",
	"any", "unknown", "never", "object", "symbol", "bigint", "number", "string", "boolean", "constructor", "using")

// firstCode returns n's first named child that isn't a comment, or nil.
func firstCode(n *node, lang *gotreesitter.Language) *node {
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

// jsUnescape decodes the escapes of s, a JavaScript string literal's
// content in strict mode code (a module). It reports false for a string
// strict mode rejects (an octal escape, a bad hex escape) and for one
// with a lone surrogate, which no module export name holds.
func jsUnescape(s string) (string, bool) {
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

// maxExportDepth caps how many module and name pairs a lookup visits
// through re-exports. It counts every file export * fans out to, not the
// length of a chain: a library's barrel of barrels visits hundreds
// (bitwarden's about 2,000). Cycles stop at the seen set.
const maxExportDepth = 2000

// resolveImport looks c up through from's imports: a name it imports, a
// name in a namespace it imports, or, if neither, a declaration in from
// itself. It reports false when it can't tell, for name-based lookup.
// TypeScript, JavaScript and Python follow imports; see pymodules.go.
func (r *related) resolveImport(c call, from *parsedFile) ([]decl, bool) {
	if from.ts == nil && from.py == nil {
		return nil, false
	}
	key := from.path + "\x00" + c.qualifier + "\x00" + c.name + "\x00" + string(rune('0'+c.kind))
	var local *pyImport
	if from.py != nil {
		var shadowed bool
		local, shadowed = from.pyLocal(c)
		if shadowed {
			return nil, false // a parameter or local: no import tells
		}
		if local != nil {
			key += "\x00" + local.module + "\x00" + local.name
		}
	}
	if res, ok := r.imported[key]; ok {
		return res, res != nil
	}
	res := r.resolveImportUncached(c, from, local)
	r.imported[key] = res
	return res, res != nil
}

func (r *related) resolveImportUncached(c call, from *parsedFile, local *pyImport) []decl {
	if from.py != nil {
		return r.resolvePyImport(c, from, local)
	}
	var source, name string
	if c.qualifier != "" {
		imp, ok := from.ts.imports[c.qualifier]
		if !ok {
			return r.objectMembers(exported(from, c.qualifier, refValue), c.name)
		}
		if imp.name != "*" {
			// A member of an imported object: api.fixtures().
			mod := r.resolveModule(from.path, imp.source)
			if mod == "" {
				return nil
			}
			return r.objectMembers(r.findExport(mod, imp.name, refValue, map[string]bool{}), c.name)
		}
		source, name = imp.source, c.name
	} else {
		imp, ok := from.ts.imports[c.name]
		if !ok {
			return exported(from, c.name, c.kind)
		}
		if imp.name == "*" {
			return nil
		}
		source, name = imp.source, imp.name
	}
	mod := r.resolveModule(from.path, source)
	if mod == "" {
		return nil
	}
	return r.findExport(mod, name, c.kind, map[string]bool{})
}

// objectMembers returns the declarations named name that are members of
// the top-level objects objs, in the files declaring them (through a
// barrel, not the file imported from).
func (r *related) objectMembers(objs []decl, name string) []decl {
	var out []decl
	for _, o := range objs {
		of := r.file(o.path, false)
		if of == nil {
			continue
		}
		for _, d := range of.decls {
			if d.owner == o.name && d.name == name && !o.isType {
				out = append(out, d)
			}
		}
	}
	return out
}

// exported returns f's top-level declarations named name, of the kind a
// reference of kind k can name.
func exported(f *parsedFile, name string, k refKind) []decl {
	var out []decl
	for _, d := range f.decls {
		if d.topLevel && d.name == name && (k != refType || d.isType) {
			out = append(out, d)
		}
	}
	return out
}

// findExport finds the declaration module p exports as name, through
// re-exports.
func (r *related) findExport(p, name string, k refKind, seen map[string]bool) []decl {
	if seen[p+"\x00"+name] || len(seen) > maxExportDepth {
		return nil
	}
	seen[p+"\x00"+name] = true
	f := r.file(p, false)
	if f == nil || f.ts == nil {
		return nil
	}
	if name == "default" {
		switch {
		case f.ts.defaultName != "":
			return r.findLocal(p, f, f.ts.defaultName, k, seen)
		case !f.ts.hasDefault:
			return nil
		}
		// Else export { a as default }, with or without from, below.
	}
	follow := func(source, name string) []decl {
		if mod := r.resolveModule(p, source); mod != "" {
			return r.findExport(mod, name, k, seen)
		}
		return nil
	}
	// An export list's name (export { Real as Thing }, with or without
	// from) is Thing whatever else the file calls so.
	if orig, ok := f.ts.localExports[name]; ok {
		return r.findLocal(p, f, orig, k, seen)
	}
	for _, re := range f.ts.reexports {
		if re.as == name {
			if re.namespace {
				return nil // a namespace, not a declaration
			}
			return follow(re.source, re.name)
		}
	}
	if ds := exported(f, name, k); len(ds) > 0 {
		return ds
	}
	if imp, ok := f.ts.imports[name]; ok && imp.name != "*" {
		return follow(imp.source, imp.name)
	}

	if name == "default" {
		return nil // export * re-exports no default
	}

	for _, src := range f.ts.exportAll {
		if ds := follow(src, name); len(ds) > 0 {
			return ds
		}
	}
	return nil
}

// findLocal finds what name refers to inside the module p, the file f: a
// top-level declaration, or a name it imports; never one of its export
// names (export { Fake as Local } doesn't rebind Local).
func (r *related) findLocal(p string, f *parsedFile, name string, k refKind, seen map[string]bool) []decl {
	if ds := exported(f, name, k); len(ds) > 0 {
		return ds
	}

	if imp, ok := f.ts.imports[name]; ok && imp.name != "*" {
		if mod := r.resolveModule(p, imp.source); mod != "" {
			return r.findExport(mod, imp.name, k, seen)
		}
	}

	return nil
}

// resolveModule returns the repository file an import of source from the
// file from refers to, or "".
func (r *related) resolveModule(from, source string) string {
	key := path.Dir(from) + "\x00" + source + "\x00" + moduleKind(from) // exports can differ by kind
	if p, ok := r.modulePaths[key]; ok {
		return p
	}
	var bases []string
	if strings.HasPrefix(source, ".") {
		bases = []string{path.Join(path.Dir(from), source)}
	} else {
		bases = r.tsconfig(path.Dir(from)).candidates(source)
	}
	p := ""
	for _, b := range bases {
		if p = r.moduleFile(b); p != "" {
			break
		}
	}

	if p == "" && !strings.HasPrefix(source, ".") {
		p = r.workspaceModule(from, source)
	}

	r.modulePaths[key] = p
	return p
}

// tsPackageImport reports whether an import of source from the file from
// names a package from outside the repository: a Node builtin, or a
// dependency the nearest package.json declaring it gets from a registry,
// with no package of its name in the repository. Without one, a package
// every package.json of the repository declaring it gets from a registry
// (hoisted in a monorepo) is one too. Anything else that
// doesn't resolve (a bundler's alias, a workspace package Bark can't link)
// can't be told.
func (r *related) tsPackageImport(from, source string) bool {
	if strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") || r.resolveModule(from, source) != "" {
		return false
	}

	if strings.HasPrefix(source, "node:") {
		return true
	}

	name, _ := splitPackage(source)
	if name == "" || len(r.workspacePackages()[name]) > 0 {
		return false
	}

	if nodeBuiltins[name] {
		return true
	}

	if _, spec, ok := r.nearestDependency(path.Dir(from), name); ok {
		return registrySpec(spec)
	}

	// Hoisted: a monorepo's other member declares it.
	return r.registryDeps[name]
}

// nodeBuiltins are Node's built-in modules that may be imported without
// the node: prefix.
var nodeBuiltins = set("assert", "async_hooks", "buffer", "child_process", "cluster", "console", "constants", "crypto",
	"dgram", "diagnostics_channel", "dns", "domain", "events", "fs", "http", "http2", "https", "inspector", "module", "net",
	"os", "path", "perf_hooks", "process", "punycode", "querystring", "readline", "repl", "stream", "string_decoder",
	"timers", "tls", "trace_events", "tty", "url", "util", "v8", "vm", "wasi", "worker_threads", "zlib")

// packageJSON is what module resolution reads from a package.json.
type packageJSON struct {
	Name, Version                string
	Types, Typings, Main, Module string
	Exports                      json.RawMessage
	Workspaces                   json.RawMessage
	Dependencies                 map[string]string
	DevDependencies              map[string]string
	PeerDependencies             map[string]string
	OptionalDependencies         map[string]string
	// exports is Exports decoded with objects in order (see decodeOrdered).
	exports any
	// invalid is set when the file can't be parsed.
	invalid bool
}

// dependency returns the version spec pj gives the package name, if it
// declares it. optionalDependencies override dependencies, as in npm.
func (pj *packageJSON) dependency(name string) (string, bool) {
	for _, deps := range []map[string]string{pj.OptionalDependencies, pj.Dependencies, pj.DevDependencies, pj.PeerDependencies} {
		if spec, ok := deps[name]; ok {
			return spec, true
		}
	}
	return "", false
}

// packageJSON reads dir's package.json, or returns nil without one.
func (r *related) packageJSON(dir string) *packageJSON {
	if pj, ok := r.packageJSONs[dir]; ok {
		return pj
	}
	var pj *packageJSON
	if src, err := r.read(path.Join(dir, "package.json")); err == nil {
		pj = &packageJSON{}
		var err error
		if err = json.Unmarshal(src, pj); err == nil {
			pj.exports, err = decodeOrdered(pj.Exports)
		}

		if err != nil {
			pj = &packageJSON{invalid: true}
		}
	}

	r.packageJSONs[dir] = pj
	return pj
}

// workspacePackages returns the directories of the repository's packages
// by package.json name, workspace members or not.
func (r *related) workspacePackages() map[string][]string {
	if r.workspace != nil {
		return r.workspace
	}

	r.workspace, r.registryDeps = map[string][]string{}, map[string]bool{}
	// Every package.json with a name or dependencies: a monorepo's root,
	// or an app's, often has no name.
	var paths []string
	for _, field := range []string{"name", "dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		found, _ := r.repo.Grep(r.ctx, field, "*package.json")
		paths = append(paths, found...)
	}

	slices.Sort(paths)
	for _, p := range slices.Compact(paths) {
		if path.Base(p) != "package.json" || strings.HasPrefix(p, "node_modules/") || strings.Contains(p, "/node_modules/") {
			continue
		}

		dir := path.Dir(p)
		pj := r.packageJSON(dir)
		if pj == nil {
			continue
		}

		if pj.Name != "" {
			r.workspace[pj.Name] = append(r.workspace[pj.Name], dir)
		}

		for _, deps := range []map[string]string{pj.OptionalDependencies, pj.Dependencies, pj.DevDependencies, pj.PeerDependencies} {
			for name, spec := range deps {
				fromRegistry, seen := r.registryDeps[name]
				r.registryDeps[name] = registrySpec(spec) && (fromRegistry || !seen)
			}
		}
	}

	return r.workspace
}

// registrySpec reports whether a package.json dependency's version spec
// installs the package from a registry: not workspace:, link:, file: or
// portal:, which name a directory or another member.
func registrySpec(spec string) bool {
	for _, proto := range []string{"workspace:", "link:", "file:", "portal:"} {
		if strings.HasPrefix(spec, proto) {
			return false
		}
	}

	return true
}

// workspaceModule resolves a bare import of source from the file from to
// a file of a workspace package, or "": see linkedPackage and
// packageEntry.
func (r *related) workspaceModule(from, source string) string {
	name, sub := splitPackage(source)
	if name == "" {
		return ""
	}

	d, spec, ok := r.nearestDependency(path.Dir(from), name)
	if !ok {
		return ""
	}

	if dir := r.linkedPackage(d, name, spec); dir != "" {
		return r.packageEntry(dir, sub, moduleKind(from))
	}

	return ""
}

// moduleKind is "import" for a file that is an ES module whatever the
// package's settings (.mts, .mjs), "require" for a CommonJS one (.cts,
// .cjs), and "" when that depends on package.json and tsconfig.
func moduleKind(p string) string {
	switch path.Ext(p) {
	case ".mts", ".mjs":
		return "import"
	case ".cts", ".cjs":
		return "require"
	}

	return ""
}

// nearestDependency finds the nearest package.json at or above dir that
// declares the package name: its directory and the version spec.
func (r *related) nearestDependency(dir, name string) (string, string, bool) {
	for d := dir; ; d = path.Dir(d) {
		pj := r.packageJSON(d)
		switch {
		case pj == nil:
		case pj.invalid:
			return "", "", false // can't tell what it declares
		case pj.Name == name:
			return "", "", false // the package importing itself
		default:
			if spec, ok := pj.dependency(name); ok {
				return d, spec, true
			}
		}

		if d == "." || d == "/" {
			return "", "", false
		}
	}
}

// linkedPackage returns the directory of the package that the package.json
// in dir links, declaring name with spec, or "". link: and file: name the
// directory. Otherwise both must be members of the same workspace (see
// workspaceRoot), and the spec workspace: with a path to the package, or
// workspace: (an alias, workspace:@org/kit@*, names another package), "*"
// or the package's own version, with exactly one member of that name.
// Anything else may install a published version instead, so it stays
// unknown.
func (r *related) linkedPackage(dir, name, spec string) string {
	for _, proto := range []string{"link:", "file:"} {
		if target, ok := strings.CutPrefix(spec, proto); ok {
			return r.packageDir(dir, target)
		}
	}

	version := spec
	ws, isWorkspace := strings.CutPrefix(spec, "workspace:")
	byPath := isWorkspace && (strings.HasPrefix(ws, ".") || strings.HasPrefix(ws, "/"))
	if isWorkspace && !byPath {
		if i := strings.LastIndex(ws, "@"); i > 0 {
			name = ws[:i] // an alias
		}
	}

	root, globs, ok := r.workspaceRoot(dir)
	if !ok || !workspaceMember(root, globs, dir) {
		return ""
	}

	if byPath {
		if p := r.packageDir(dir, ws); p != "" && workspaceMember(root, globs, p) {
			return p
		}

		return ""
	}

	found := ""
	for _, p := range r.workspacePackages()[name] {
		if workspaceMember(root, globs, p) {
			if found != "" {
				return "" // two members of that name
			}
			found = p
		}
	}

	if found == "" || isWorkspace || spec == "*" {
		return found
	}

	if v := r.packageJSON(found).Version; v != "" && v == version {
		return found
	}

	return ""
}

// packageDir returns the directory target, relative to dir, if it is in
// the repository and has a package.json, or "".
func (r *related) packageDir(dir, target string) string {
	p := path.Join(dir, target)
	if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(target) {
		return ""
	}

	if pj := r.packageJSON(p); pj == nil || pj.invalid {
		return ""
	}

	return p
}

// workspaceRoot finds the nearest directory at or above dir that sets up
// a workspace, and its package globs: pnpm-workspace.yaml's packages, or
// package.json's workspaces (npm, yarn). It reports false if there is none
// or Bark can't read it.
func (r *related) workspaceRoot(dir string) (string, []string, bool) {
	for d := dir; ; d = path.Dir(d) {
		if src, err := r.read(path.Join(d, "pnpm-workspace.yaml")); err == nil {
			globs, ok := pnpmWorkspacePackages(src)
			return d, globs, ok
		}

		if pj := r.packageJSON(d); pj != nil && (pj.invalid || len(pj.Workspaces) > 0) {
			if pj.invalid {
				return "", nil, false
			}

			var globs []string
			if json.Unmarshal(pj.Workspaces, &globs) != nil {
				var obj struct{ Packages []string }
				if json.Unmarshal(pj.Workspaces, &obj) != nil {
					return "", nil, false
				}
				globs = obj.Packages
			}

			return d, globs, true
		}

		if d == "." || d == "/" {
			return "", nil, false
		}
	}
}

// pnpmWorkspacePackages reads the packages globs of a pnpm-workspace.yaml.
// Without packages the workspace is the root package alone. It reports
// false if the file isn't YAML or packages isn't a list of globs.
func pnpmWorkspacePackages(src []byte) ([]string, bool) {
	var cfg struct {
		Packages []string `yaml:"packages"`
	}

	if yaml.Unmarshal(src, &cfg) != nil {
		return nil, false
	}

	return cfg.Packages, true
}

// workspaceMember reports whether the package in dir is a member of the
// workspace at root with globs: root itself, or a directory a glob
// matches and no "!" glob excludes.
func workspaceMember(root string, globs []string, dir string) bool {
	if dir == root {
		return true
	}

	rel := dir
	if root != "." {
		var ok bool
		if rel, ok = strings.CutPrefix(dir, root+"/"); !ok {
			return false
		}
	}

	member := false
	for _, g := range globs {
		neg, exclude := strings.CutPrefix(g, "!")
		if member && !exclude {
			continue // only an exclusion can change it now
		}

		match, ok := workspaceGlob(neg, rel)
		switch {
		case exclude && (match || !ok):
			return false // excluded, or can't tell
		case !exclude:
			member = member || match
		}
	}

	return member
}

// maxGlobSteps bounds the steps a workspace glob's {a,b} groups are
// expanded in; past it the glob can't be matched.
const maxGlobSteps = 1024

// workspaceGlob matches a workspace glob against a directory: * within a
// path segment, ** across any number of them, {a,b} either. A \ escapes
// the next character, as in path.Match. ok is false when the glob can't
// be matched: it's malformed, or too large.
func workspaceGlob(glob, dir string) (match, ok bool) {
	m := globMatch{dir: dir, steps: maxGlobSteps}
	match = m.braces(glob)
	return match, !m.failed
}

// globMatch matches one workspace glob against dir.
type globMatch struct {
	dir    string
	steps  int
	failed bool
}

// braces tries glob's {a,b} alternatives one at a time, until one
// matches, or the glob fails to match or runs out of steps.
func (m *globMatch) braces(glob string) bool {
	if m.steps--; m.steps < 0 {
		m.failed = true
		return false
	}

	start, end, alts, ok := braceGroup(glob)
	if !ok {
		m.failed = true
		return false
	}

	if start < 0 {
		match, ok := plainGlob(glob, m.dir)
		m.failed = !ok
		return match
	}

	for _, a := range alts {
		if m.braces(glob[:start]+a+glob[end:]) || m.failed {
			return !m.failed
		}
	}

	return false
}

// braceGroup finds glob's first {a,b} group, the leftmost one no other
// group holds: where it starts and ends (past the }), and its
// alternatives, or start -1. Escaped braces and commas, those in a
// character class, groups without a comma and a } alone are literal. ok
// is false for an unclosed {: matchers disagree on what it means. It
// reads glob once.
func braceGroup(glob string) (start, end int, alts []string, ok bool) {
	type group struct {
		start  int
		commas []int
	}

	var open []group
	found := group{start: -1}
	class := false

scan:
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '{':
			open = append(open, group{start: i})
		case c == ',' && len(open) > 0:
			top := &open[len(open)-1]
			top.commas = append(top.commas, i)
		case c == '}' && len(open) > 0:
			g := open[len(open)-1]
			open = open[:len(open)-1]
			if len(g.commas) > 0 && (found.start < 0 || g.start < found.start) {
				found, end = g, i+1
			}

			if len(open) == 0 && found.start >= 0 {
				break scan // no later group can hold it
			}
		}
	}

	switch {
	case len(open) > 0:
		return -1, 0, nil, false
	case found.start < 0:
		return -1, 0, nil, true
	}

	last := found.start + 1
	for _, c := range found.commas {
		alts, last = append(alts, glob[last:c]), c+1
	}

	return found.start, end, append(alts, glob[last:end-1]), true
}

// plainGlob matches a glob without {a,b} groups against a directory; ok
// is false for a malformed glob.
func plainGlob(glob, dir string) (match, ok bool) {
	segs := globSegments(glob)
	if len(segs) > 1 && segs[0] == "." {
		segs = segs[1:]
	}

	if len(segs) > 1 && segs[len(segs)-1] == "" {
		segs = segs[:len(segs)-1]
	}

	for _, g := range segs {
		if _, err := path.Match(g, ""); err != nil {
			return false, false // even where matching wouldn't reach
		}
	}

	var matchSegs func(g, d []string) bool
	matchSegs = func(g, d []string) bool {
		switch {
		case len(g) == 0:
			return len(d) == 0
		case g[0] == "**":
			return matchSegs(g[1:], d) || len(d) > 0 && matchSegs(g, d[1:])
		case len(d) == 0:
			return false
		}

		match, _ := path.Match(g[0], d[0])
		return match && matchSegs(g[1:], d[1:])
	}

	return matchSegs(segs, strings.Split(dir, "/")), true
}

// globSegments splits a glob at its separators, escaped ones included.
func globSegments(glob string) []string {
	var segs []string
	var seg strings.Builder
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		if c == '\\' && i+1 < len(glob) && glob[i+1] == '/' {
			c, i = '/', i+1
		}

		if c == '/' {
			segs = append(segs, seg.String())
			seg.Reset()
			continue
		}

		seg.WriteByte(c)
		if c == '\\' && i+1 < len(glob) {
			i++
			seg.WriteByte(glob[i])
		}
	}

	return append(segs, seg.String())
}

// packageEntry returns the file of the package in dir that the subpath
// sub ("." or "./x") of a bare import names, or "": by its exports, with
// TypeScript's conditions for an importer of kind (see moduleKind), else
// by types or main. An entry Bark can't map to a file (build output) stays
// unknown, as do a subpath exports leaves out and, for an importer of
// unknown kind, an entry that differs by kind.
func (r *related) packageEntry(dir, sub, kind string) string {
	pkg := r.packageJSON(dir)
	if target, star, ok := exportsEntry(pkg.exports, sub); ok {
		switch kind {
		case "import":
			return r.firstFile(dir, conditionTargets(target, star, importConditions))
		case "require":
			return r.firstFile(dir, conditionTargets(target, star, requireConditions))
		}

		esm := r.firstFile(dir, conditionTargets(target, star, importConditions))
		cjs := r.firstFile(dir, conditionTargets(target, star, requireConditions))
		switch {
		case esm == "":
			return cjs
		case cjs == "" || cjs == esm:
			return esm
		}

		return ""
	}

	if sub != "." {
		return r.firstFile(dir, []string{sub})
	}

	// types and main aren't held to exports' rules: "lib/" is a directory.
	var entries []string
	for _, e := range []string{pkg.Types, pkg.Typings, pkg.Main, pkg.Module} {
		if e != "" {
			entries = append(entries, e)
		}
	}

	if len(entries) == 0 {
		entries = []string{"index"} // only without an entry: one may be build output
	}

	for _, e := range entries {
		if path.IsAbs(e) {
			continue
		}

		// As tsc: "lib/" is a directory, "lib/." and "." files first.
		p := path.Join(dir, e)
		if strings.HasSuffix(e, "/") || p == "." {
			p = path.Join(p, "index")
		}

		f := r.sourceFile(p)
		if f == "" {
			continue
		}

		if inPackage(dir, f) {
			return f
		}

		return "" // tsc takes a file outside the package
	}

	return ""
}

// inPackage reports whether the file f is in the package in dir.
func inPackage(dir, f string) bool {
	if f == "" || f == ".." || strings.HasPrefix(f, "../") {
		return false
	}

	return dir == "." || strings.HasPrefix(f, dir+"/")
}

// firstFile returns the first file that one of targets, exports paths in
// the package in dir, names (see sourceFile).
func (r *related) firstFile(dir string, targets []string) string {
	for _, t := range targets {
		if p := packageTarget(dir, t); p != "" {
			if f := r.sourceFile(p); inPackage(dir, f) {
				return f
			}
		}
	}

	return ""
}

// sourceFile returns the file a package entry p names, a declaration file
// mapped back to its source next to it, or "".
func (r *related) sourceFile(p string) string {
	for _, ext := range [][]string{{".d.ts", ".ts", ".tsx"}, {".d.mts", ".mts"}, {".d.cts", ".cts"}} {
		if stem, ok := strings.CutSuffix(p, ext[0]); ok {
			for _, src := range ext[1:] {
				if f := r.moduleFile(stem + src); f != "" {
					return f
				}
			}
		}
	}

	return r.moduleFile(p)
}

// packageTarget joins a package's target path to its directory, or
// returns "" for a target TypeScript rejects: one that doesn't start with
// ./, or has an empty, ., .. or node_modules segment.
func packageTarget(dir, target string) string {
	rest, ok := strings.CutPrefix(target, "./")
	if !ok {
		return ""
	}

	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, "node_modules") {
			return ""
		}
	}

	return path.Join(dir, rest)
}

// splitPackage splits a bare module name into the package and the subpath
// its exports would list: "@org/devkit/testing" is "@org/devkit" and
// "./testing", "@org/devkit" is "@org/devkit" and ".".
func splitPackage(source string) (name, sub string) {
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

// The conditions TypeScript resolves exports with, for an importer that
// is an ES module and for a CommonJS one.
var (
	importConditions  = []string{"types", "import", "node", "default"}
	requireConditions = []string{"types", "require", "node", "default"}
)

// exportsEntry returns what a package.json's exports (decoded by
// decodeOrdered) maps the subpath sub ("." or "./x") to, with the text a
// pattern's * stands for, and false if there are no exports. A subpath
// exports leaves out, or maps to null, gives nil. Of the patterns, the
// longest before the * wins, then the longest, as in TypeScript.
func exportsEntry(exports any, sub string) (any, string, bool) {
	if exports == nil {
		return nil, "", false
	}

	obj, ok := exports.(jsonObject)
	isPaths := false
	for _, m := range obj {
		isPaths = isPaths || strings.HasPrefix(m.key, ".")
	}

	if !ok || !isPaths { // conditions or a path for "." alone
		if sub == "." {
			return exports, "", true
		}

		return nil, "", true
	}

	var best *jsonMember
	star := ""
	for i, m := range obj {
		if m.key == sub && !strings.Contains(m.key, "*") {
			return m.value, "", true
		}

		pre, suf, ok := strings.Cut(m.key, "*")
		if !ok || strings.Contains(suf, "*") || !strings.HasPrefix(sub, pre) || !strings.HasSuffix(sub, suf) || len(sub) < len(pre)+len(suf) {
			continue
		}

		if best == nil || len(pre) > strings.Index(best.key, "*") || len(pre) == strings.Index(best.key, "*") && len(m.key) > len(best.key) {
			best, star = &obj[i], sub[len(pre):len(sub)-len(suf)]
		}
	}

	if best == nil {
		return nil, "", true
	}

	return best.value, star, true
}

// conditionTargets returns the paths an exports value can resolve to, in
// the order TypeScript tries them: a path, each of a list, the matching
// conditions in the manifest's order. * becomes star.
func conditionTargets(v any, star string, conds []string) []string {
	switch t := v.(type) {
	case string:
		return []string{strings.ReplaceAll(t, "*", star)}
	case []any:
		var out []string
		for _, x := range t {
			out = append(out, conditionTargets(x, star, conds)...)
		}

		return out
	case jsonObject:
		var out []string
		for _, m := range t {
			if slices.Contains(conds, m.key) {
				out = append(out, conditionTargets(m.value, star, conds)...)
			}
		}

		return out
	}

	return nil
}

// jsonObject is a JSON object with its members in order.
type jsonObject []jsonMember

type jsonMember struct {
	key   string
	value any
}

// decodeOrdered decodes JSON like json.Unmarshal into an any, but objects
// as jsonObject, in order: exports conditions apply in the order written.
// Empty input is nil.
func decodeOrdered(src []byte) (any, error) {
	if len(bytes.TrimSpace(src)) == 0 {
		return nil, nil
	}

	dec := json.NewDecoder(bytes.NewReader(src))
	var value func() (any, error)
	value = func() (any, error) {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}

		switch tok {
		case json.Delim('{'):
			var obj jsonObject
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}

				v, err := value()
				if err != nil {
					return nil, err
				}

				obj = append(obj, jsonMember{k.(string), v})
			}

			_, err := dec.Token()
			return obj, err
		case json.Delim('['):
			arr := []any{}
			for dec.More() {
				v, err := value()
				if err != nil {
					return nil, err
				}

				arr = append(arr, v)
			}

			_, err := dec.Token()
			return arr, err
		}

		return tok, nil
	}

	return value()
}

// moduleFile returns the TypeScript or JavaScript file a module path
// without its extension names, or a directory's index file.
func (r *related) moduleFile(base string) string {
	if base == ".." || strings.HasPrefix(base, "../") {
		return ""
	}

	var cands []string
	switch ext := path.Ext(base); ext {
	case ".ts", ".tsx", ".mts", ".cts":
		cands = append(cands, base)
	case ".js", ".jsx":
		// ESM imports name the compiled file: './project.js'.
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".ts", stem+".tsx", base)
	case ".mjs":
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".mts", stem+".d.mts", base)
	case ".cjs":
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".cts", stem+".d.cts", base)
	}

	for _, ext := range []string{".ts", ".tsx", ".d.ts", "/index.ts", "/index.tsx", ".js", "/index.js"} {
		cands = append(cands, base+ext)
	}

	for _, c := range cands {
		if r.file(c, false) != nil {
			return c
		}
	}

	return ""
}

// tsPaths is the module resolution a tsconfig sets up.
type tsPaths struct {
	// base is the directory paths are relative to; baseURL, if set, also
	// resolves bare module names.
	base, baseURL string
	paths         map[string][]string
	// order is paths' patterns as written: between two with prefixes of
	// the same length, tsc takes the first.
	order []string
}

// candidates returns the paths, without extensions, a bare module name may
// be at: by the most specific matching paths pattern, then by baseUrl.
func (c tsPaths) candidates(source string) []string {
	var out []string
	best, star, bestLen := "", "", -1
	order := c.order
	if len(order) != len(c.paths) {
		order = slices.Sorted(maps.Keys(c.paths))
	}

	for _, pat := range order {
		if pat == source {
			best, star = pat, ""
			break
		}
		pre, suf, ok := strings.Cut(pat, "*")
		if ok && len(pre) > bestLen && strings.HasPrefix(source, pre) && strings.HasSuffix(source, suf) && len(source) >= len(pre)+len(suf) {
			best, star, bestLen = pat, source[len(pre):len(source)-len(suf)], len(pre)
		}
	}
	if best != "" {
		for _, t := range c.paths[best] {
			out = append(out, path.Join(c.base, strings.Replace(t, "*", star, 1)))
		}
	}
	if c.baseURL != "" {
		out = append(out, path.Join(c.baseURL, source))
	}
	return out
}

// tsconfig returns the module resolution for files in dir: from the
// nearest tsconfig.json or tsconfig.base.json at or above it that sets
// paths or baseUrl, following extends.
func (r *related) tsconfig(dir string) tsPaths {
	if c, ok := r.tsconfigs[dir]; ok {
		return c
	}
	var c tsPaths
	for d := dir; ; d = path.Dir(d) {
		found := false
		for _, name := range []string{"tsconfig.json", "tsconfig.base.json"} {
			if cfg, ok := r.loadTsconfig(path.Join(d, name), 0); ok && (len(cfg.paths) > 0 || cfg.baseURL != "") {
				c, found = cfg, true
				break
			}
		}
		if found || d == "." || d == "/" {
			break
		}
	}
	r.tsconfigs[dir] = c
	return c
}

// loadTsconfig reads the config at p and the configs it extends.
func (r *related) loadTsconfig(p string, depth int) (tsPaths, bool) {
	src, err := r.read(p)
	if err != nil || depth > 5 {
		return tsPaths{}, false
	}
	var cfg struct {
		Extends         json.RawMessage `json:"extends"`
		CompilerOptions struct {
			BaseURL *string             `json:"baseUrl"`
			Paths   map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
	}
	if json.Unmarshal(stripJSONC(src), &cfg) != nil {
		return tsPaths{}, false
	}
	var out tsPaths
	var parents []string
	if json.Unmarshal(cfg.Extends, &parents) != nil {
		var one string
		if json.Unmarshal(cfg.Extends, &one) == nil && one != "" {
			parents = []string{one}
		}
	}
	for _, e := range parents {
		if !strings.HasPrefix(e, ".") {
			continue // a package's config
		}
		ep := path.Join(path.Dir(p), e)
		parent, ok := r.loadTsconfig(ep, depth+1)
		if !ok && path.Ext(ep) != ".json" {
			parent, ok = r.loadTsconfig(ep+".json", depth+1)
		}
		if ok {
			if parent.baseURL != "" {
				out.baseURL = parent.baseURL
			}
			if parent.paths != nil {
				out.paths, out.base, out.order = parent.paths, parent.base, parent.order
			}
		}
	}
	dir := path.Dir(p)
	if b := cfg.CompilerOptions.BaseURL; b != nil {
		out.baseURL = path.Join(dir, *b)
	}

	if cfg.CompilerOptions.Paths != nil {
		out.paths, out.base, out.order = cfg.CompilerOptions.Paths, dir, pathsOrder(src)
	}

	if out.baseURL != "" {
		out.base = out.baseURL // paths are relative to baseUrl when set
	}

	return out, true
}

// pathsOrder returns the patterns of a tsconfig's compilerOptions.paths in
// the order written.
func pathsOrder(src []byte) []string {
	v, err := decodeOrdered(stripJSONC(src))
	if err != nil {
		return nil
	}

	member := func(v any, key string) any {
		obj, _ := v.(jsonObject)
		for _, m := range obj {
			if m.key == key {
				return m.value
			}
		}
		return nil
	}

	paths, _ := member(member(v, "compilerOptions"), "paths").(jsonObject)
	var out []string
	for _, m := range paths {
		out = append(out, m.key)
	}

	return out
}

// stripJSONC removes the comments and trailing commas tsconfig files allow.
func stripJSONC(src []byte) []byte {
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
