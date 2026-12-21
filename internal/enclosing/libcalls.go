package enclosing

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/odvcencio/gotreesitter"
)

// LibraryCall is a call on a changed line of a function from outside the
// repository: one an import of a package binds, or a method of a value
// whose type is a package's. Related shows nothing for these.
type LibraryCall struct {
	Path string
	Line int
	// Call is the call as written, qualifier included (klog.NewContext,
	// mu.RLock).
	Call string
	// Lang is "go", "ts", "python" or "rust".
	Lang string
	// Package is what the import names: a Go import path, a TypeScript
	// module specifier, a Python module. Empty for a method whose
	// receiver is known to be outside the repository, but not whose.
	Package string
	// Method reports a method of a value of the package's type, not a
	// function the import binds.
	Method bool
	// Type is the name of that type in Package (Logger for a klog.Logger
	// receiver), when the receiver has one type: "" otherwise.
	Type string
	// rustPath is the resolved module/item path inside Package (without
	// the leading crate identifier), used by librsdocs.go.
	rustPath string
	// rustStructLit reports a Rust struct_expression call site.
	rustStructLit bool
	// imports are what the calling file's imports bind, file-wide, the
	// names a TypeScript or Python call is looked up by: each dotted
	// prefix of Call, and Type. A name no import binds, or (Python) two
	// bind differently, isn't there.
	imports map[string]libraryImport
}

// libraryImport is what an import binds a name to: module is a Python
// module or a TypeScript module specifier, and name what it imports from
// it: "" for Python's import a.b, "*" for a TypeScript namespace import,
// "default" for a default one.
type libraryImport struct{ module, name string }

// imported returns what the calling file's imports bind name to, one of
// the names c is looked up by (see imports).
func (c LibraryCall) imported(name string) (libraryImport, bool) {
	imp, ok := c.imports[name]
	return imp, ok
}

// LibraryCalls returns the calls on the diff's added and modified lines
// of functions from outside the repository, by the tests Related uses to
// leave them out (see packageImport, pyOutsideModule and inRepo). A call
// whose receiver's type can't be told isn't one.
func LibraryCalls(ctx context.Context, diff string, repo piece.Repo) []LibraryCall {
	return newLibraryLookup(ctx, diff, repo).libraryCalls(diff)
}

func newLibraryLookup(ctx context.Context, diff string, repo piece.Repo) *related {
	return &related{
		ctx: ctx, repo: repo, diffFiles: changedFiles(diff), files: map[string]*parsedFile{}, greps: map[string][]string{},
		imported: map[string][]decl{}, modulePaths: map[string]string{}, tsconfigs: map[string]tsPaths{},
		packageJSONs: map[string]*manifest.PackageJSON{},
		ignored:      func(string) bool { return false },
	}
}

func (r *related) libraryCalls(diff string) []LibraryCall {
	targets := addedLines(diff)
	for p, ls := range ModifiedLinesFromDiff(diff) {
		if targets[p] == nil {
			targets[p] = map[int]bool{}
		}
		for _, l := range ls {
			targets[p][l] = true
		}
	}
	above := deletedAboveLines(diff)

	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var out []LibraryCall
	goTargets := map[string]map[int]bool{}
	for _, p := range paths {
		f := r.file(p, true)
		if f == nil {
			continue
		}

		lines := targets[p]
		if len(above[p]) > 0 {
			// As Related: a declaration's first line after lines deleted
			// above it is unchanged.
			lines = maps.Clone(lines)
			for _, d := range f.decls {
				if above[p][d.start] {
					delete(lines, d.start)
				}
			}
		}

		if f.spec.family == famGo {
			goTargets[p] = lines
			continue
		}

		for _, l := range sortedLines(lines) {
			for _, c := range f.uses[l] {
				if c.kind != refCall {
					continue
				}
				if lc, ok := r.libraryCall(f, c); ok {
					lc.Path, lc.Line = p, l
					lc.imports = callImports(f, lc)
					out = append(out, lc)
				}
			}
		}
	}

	if len(goTargets) > 0 {
		dirs, tests := goTargetDirs(goTargets)

		if g := r.goTypesFor(dirs, tests); g != nil {
			for _, p := range slices.Sorted(maps.Keys(goTargets)) {
				out = append(out, goLibraryCalls(g, p, goTargets[p])...)
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Line < out[j].Line
	})

	return out
}

// libraryCall reports whether c, a call in f, calls a function from
// outside the repository, and which package's.
func (r *related) libraryCall(f *parsedFile, c call) (LibraryCall, bool) {
	written := c.name
	if c.qualifier != "" {
		written = c.qualifier + "." + c.name
	}

	switch {
	case f.ts != nil:
		name := c.name
		if c.qualifier != "" {
			name, _, _ = strings.Cut(c.qualifier, ".")
		}
		if imp, ok := f.ts.imports[name]; ok && (c.line == 0 || !f.shadows(name, c.line, c.col)) && r.tsPackageImport(f.path, imp.source) {
			// A member of an imported value (express().get) is still the
			// package's.
			return LibraryCall{Call: written, Lang: "ts", Package: imp.source, Method: c.qualifier != "" && imp.name != "*"}, true
		}
	case f.py != nil:
		if module, ok := r.pyOutsideModule(c, f); ok {
			return LibraryCall{Call: written, Lang: "python", Package: module, Method: c.qualifier != "" && r.methodCall(f, c, c.line)}, true
		}
	case f.rs != nil:
		return r.rustLibraryCall(f, c)
	default:
		return LibraryCall{}, false
	}

	if c.qualifier == "" || c.line == 0 || !r.methodCall(f, c, c.line) {
		return LibraryCall{}, false
	}

	types, ok := r.receiverTypes(f, c.line, c.col, c.qualifier)
	if !ok || len(types) == 0 {
		return LibraryCall{}, false
	}

	// Only a receiver all of whose types are outside: a repository type
	// may declare the method.
	pkg, typ := "", ""
	for i, t := range types {
		if !r.outside(t) {
			return LibraryCall{}, false
		}
		p := r.typePackage(t)
		switch name := t.c.name; {
		case i == 0:
			if p != "" && name != outsideType {
				pkg, typ = p, name
			}
		case name != typ || p != pkg:
			// More than one type, or one of two packages: which declares
			// the method can't be told.
			pkg, typ = "", ""
		}
	}

	return LibraryCall{Call: written, Lang: langOf(f), Package: pkg, Method: true, Type: typ}, true
}

// callImports returns what f's imports bind the names c, a call in f, is
// looked up by: each dotted prefix of the call, and its receiver's type.
// It returns nil for a file that is neither TypeScript nor Python.
func callImports(f *parsedFile, c LibraryCall) map[string]libraryImport {
	var lookup func(name string) (libraryImport, bool)
	switch {
	case f.ts != nil:
		lookup = func(name string) (libraryImport, bool) {
			imp, ok := f.ts.imports[name]
			return libraryImport{module: imp.source, name: imp.name}, ok
		}
	case f.py != nil:
		lookup = func(name string) (libraryImport, bool) {
			imp, ok := f.py.imported(name)
			return libraryImport(imp), ok
		}
	default:
		return nil
	}

	var names []string
	if c.Type != "" {
		names = append(names, c.Type)
	}
	parts := strings.Split(c.Call, ".")
	for k := 1; k <= len(parts); k++ {
		names = append(names, strings.Join(parts[:k], "."))
	}

	out := map[string]libraryImport{}
	for _, name := range names {
		if imp, ok := lookup(name); ok {
			out[name] = imp
		}
	}

	return out
}

// typePackage returns the package an import of t's file binds t to (the
// ini of *ini.File, the module of a Python or TypeScript import), or "".
func (r *related) typePackage(t ref) string {
	name := t.c.name
	if t.c.qualifier != "" {
		name, _, _ = strings.Cut(t.c.qualifier, ".")
	}

	switch {
	case t.from.ts != nil:
		if imp, ok := t.from.ts.imports[name]; ok {
			return imp.source
		}
	case t.from.py != nil:
		if imp, ok := t.from.py.imported(name); ok {
			return imp.module
		}
	}

	return ""
}

func langOf(f *parsedFile) string {
	switch {
	case f.ts != nil:
		return "ts"
	default:
		return "python"
	}
}

// Rust use, path and shadow tracking for LibraryCalls and Related.

// rustUse is a binding created by a Rust use declaration in scope.
type rustUse struct {
	modScope     scope // zero scope means file root module
	scope        scope // equals modScope at the module's root
	segments     []string
	leadingColon bool
}

// rustGlob is a wildcard use declaration (use a::*) in scope. When
// superDepth > 0, the glob is a relative super::...::* chain of that
// depth (e.g. 1 for use super::*); 0 means an opaque glob from a crate
// or another module path.
type rustGlob struct {
	modScope   scope // zero scope means file root module
	scope      scope // equals modScope at the module's root
	superDepth int
}

// rustShadow is an item or local binding that shadows a Rust name in scope
// starting at from (zero means the whole scope).
type rustShadow struct {
	modScope  scope // zero scope means file root module
	scope     scope // equals modScope at the module's root
	from      pos   // zero means whole scope
	isTypeMod bool
	isValue   bool
}

// rustModule holds the use declarations, globs, local/item shadows, and
// inline mod ranges collected from a single Rust file.
type rustModule struct {
	uses       map[string][]rustUse
	globs      []rustGlob
	shadows    map[string][]rustShadow
	inlineMods []scope
	// fns are the bodies of the file's function items, and locals the
	// bindings in them whose type is written (see rsreceivers.go).
	fns    []scope
	locals []rustLocal
	// structs are the file's struct items, with the types of their
	// fields.
	structs []rustStruct
}

// newRustModule returns an empty rustModule ready for recording.
func newRustModule() *rustModule {
	return &rustModule{
		uses:    map[string][]rustUse{},
		shadows: map[string][]rustShadow{},
	}
}

// enclosingInlineMod returns the innermost inline mod { ... } scope
// containing p, or the zero scope for the file root module.
func (m *rustModule) enclosingInlineMod(p pos) scope {
	var best scope
	if p.line == 0 {
		return best
	}
	for _, s := range m.inlineMods {
		if s.contains(p) && (best == (scope{}) || s.inside(best)) {
			best = s
		}
	}
	return best
}

// parentInlineMod returns the enclosing module scope of inline module ms
// within the same file, or false when ms is the file root (whose parent
// lives in another file).
func (m *rustModule) parentInlineMod(ms scope) (scope, bool) {
	if ms == (scope{}) {
		return scope{}, false
	}
	var best scope
	for _, s := range m.inlineMods {
		if s == ms || !s.contains(ms.start) || !s.contains(ms.end) {
			continue
		}
		if best == (scope{}) || s.inside(best) {
			best = s
		}
	}
	return best, true
}

// superTarget walks depth parentInlineMod hops from ms, returning false if
// the chain escapes the current file.
func (m *rustModule) superTarget(ms scope, depth int) (scope, bool) {
	if depth <= 0 {
		return scope{}, false
	}
	var ok bool
	for range depth {
		ms, ok = m.parentInlineMod(ms)
		if !ok {
			return scope{}, false
		}
	}
	return ms, true
}

// rustSuperGlobDepth returns the number of segments in a relative
// super::...::* wildcard path, or 0 for any other glob.
func rustSuperGlobDepth(segs []string, leading bool) int {
	if leading || len(segs) == 0 {
		return 0
	}
	for _, seg := range segs {
		if seg != "super" {
			return 0
		}
	}
	return len(segs)
}

// addUse records that local is bound to segs by a use declaration in sc
// within module ms.
func (m *rustModule) addUse(ms, sc scope, local string, segs []string, leadingColon bool) {
	if local == "" || local == "_" || len(segs) == 0 {
		return
	}
	m.uses[local] = append(m.uses[local], rustUse{
		modScope:     ms,
		scope:        sc,
		segments:     slices.Clone(segs),
		leadingColon: leadingColon,
	})
}

// addShadow records that name is shadowed in sc within module ms starting
// at from, in the type/module namespace (isTypeMod) and/or value
// namespace (isValue).
func (m *rustModule) addShadow(ms, sc scope, from pos, name string, isTypeMod, isValue bool) {
	if name == "" || name == "_" {
		return
	}
	m.shadows[name] = append(m.shadows[name], rustShadow{
		modScope:  ms,
		scope:     sc,
		from:      from,
		isTypeMod: isTypeMod,
		isValue:   isValue,
	})
}

// readRustPath reads a Rust scoped_identifier or scoped_type_identifier
// into a call with clean "::"-separated segments (turbofish type
// arguments unwrapped) and leading "::" preserved in qualifier.
func readRustPath(n *node, lang *gotreesitter.Language, src []byte) (call, bool) {
	segs, leading, ok := rustPathSegments(n, lang, src)
	if !ok || len(segs) < 2 {
		return call{}, false
	}
	q := strings.Join(segs[:len(segs)-1], "::")
	if leading {
		q = "::" + q
	}
	return call{
		qualifier: q,
		name:      segs[len(segs)-1],
		path:      true,
	}, true
}

// rustPathSegments splits a Rust path node into its identifier segments
// (unwrapping turbofish generic_type wrappers) and reports whether it
// starts with "::".
func rustPathSegments(n *node, lang *gotreesitter.Language, src []byte) (segs []string, leading, ok bool) {
	if n == nil {
		return nil, false, false
	}
	switch n.Type(lang) {
	case "identifier", "type_identifier", "self", "super", "crate":
		return []string{n.Text(src)}, false, true
	case "generic_type":
		return rustPathSegments(n.ChildByFieldName("type", lang), lang, src)
	case "scoped_identifier", "scoped_type_identifier":
		name := n.ChildByFieldName("name", lang)
		if name == nil || !isIdent(name.Text(src)) {
			return nil, false, false
		}
		p := n.ChildByFieldName("path", lang)
		if p == nil {
			// Leading "::", e.g. ::serde_json.
			return []string{name.Text(src)}, true, true
		}
		ps, lead, ok := rustPathSegments(p, lang, src)
		if !ok {
			return nil, false, false
		}
		return append(ps, name.Text(src)), lead, true
	default:
		return nil, false, false
	}
}

// readRustNode records inline mod ranges, use declarations, and shadowing
// items or bindings from n into f.rs, scoped to its enclosing module.
func readRustNode(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	rs := f.rs
	ms := rs.enclosingInlineMod(startPos(n))
	if t == "mod_item" && n.ChildByFieldName("body", lang) != nil {
		rs.inlineMods = append(rs.inlineMods, scopeOf(n))
	}

	itemScope := func() (scope, bool) {
		p := f.parent(n)
		if p == nil {
			return scope{}, false
		}
		switch p.Type(lang) {
		case "source_file":
			return scope{}, true
		case "declaration_list":
			if mod := f.parent(p); mod != nil && mod.Type(lang) == "mod_item" {
				return scopeOf(mod), true
			}
			return scope{}, false
		case "block":
			return scopeOf(p), true
		default:
			return scope{}, false
		}
	}

	switch t {
	case "use_declaration":
		sc, ok := itemScope()
		if !ok {
			return
		}
		if arg := n.ChildByFieldName("argument", lang); arg != nil {
			readRustUse(rs, ms, sc, arg, nil, false, lang, src)
		}

	case "mod_item", "enum_item", "union_item", "trait_item", "type_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, false)
			}
		}

	case "extern_crate_declaration":
		sc, ok := itemScope()
		if !ok {
			return
		}
		nameNode := n.ChildByFieldName("name", lang)
		if nameNode == nil {
			return
		}
		crateName := nameNode.Text(src)
		local := crateName
		if aliasNode := n.ChildByFieldName("alias", lang); aliasNode != nil {
			local = aliasNode.Text(src)
		}
		if local == "" || local == "_" {
			return
		}
		if crateName == "self" {
			rs.addShadow(ms, sc, pos{}, local, true, false)
			return
		}
		if !isIdent(crateName) {
			return
		}
		rs.addUse(ms, sc, local, []string{crateName}, true)

	case "struct_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, true)
			}
		}

	case "function_item", "const_item", "static_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), false, true)
			}
		}

	case "type_parameter":
		if sc, ok := rustEnclosingItemScope(f, n, lang); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, false)
			}
		}

	case "const_parameter":
		if sc, ok := rustEnclosingItemScope(f, n, lang); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), false, true)
			}
		}

	case "parameter":
		if p := f.parent(n); p != nil {
			switch p.Type(lang) {
			case "parameters":
				if fn := f.parent(p); fn != nil && fn.Type(lang) == "function_item" {
					if body := fn.ChildByFieldName("body", lang); body != nil {
						sc := scopeOf(body)
						for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
							rs.addShadow(ms, sc, pos{}, name, false, true)
						}
					}
				}
			case "closure_parameters":
				if cl := f.parent(p); cl != nil {
					if body := cl.ChildByFieldName("body", lang); body != nil {
						sc := scopeOf(body)
						for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
							rs.addShadow(ms, sc, pos{}, name, false, true)
						}
					}
				}
			}
		}

	case "closure_parameters":
		cl := f.parent(n)
		if cl == nil {
			return
		}
		body := cl.ChildByFieldName("body", lang)
		if body == nil {
			return
		}
		sc := scopeOf(body)
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.Type(lang) == "parameter" || c.IsExtra() {
				continue
			}
			for _, name := range rustPatternNames(c, lang, src) {
				rs.addShadow(ms, sc, pos{}, name, false, true)
			}
		}

	case "let_declaration":
		if p := f.parent(n); p != nil && p.Type(lang) == "block" {
			sc := scopeOf(p)
			from := endPos(n)
			for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
				rs.addShadow(ms, sc, from, name, false, true)
			}
		}

	case "for_expression":
		if body := n.ChildByFieldName("body", lang); body != nil {
			sc := scopeOf(body)
			for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
				rs.addShadow(ms, sc, pos{}, name, false, true)
			}
		}

	case "let_condition":
		p := f.parent(n)
		for p != nil && p.Type(lang) == "let_chain" {
			p = f.parent(p)
		}
		if p != nil {
			var body *node
			switch p.Type(lang) {
			case "if_expression":
				body = p.ChildByFieldName("consequence", lang)
			case "while_expression":
				body = p.ChildByFieldName("body", lang)
			}
			if body != nil {
				// Start after the let_condition so later && operands in a
				// let_chain and the body are shadowed, but not its own
				// initializer or the else branch.
				sc := scope{start: endPos(n), end: endPos(body)}
				for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
					rs.addShadow(ms, sc, pos{}, name, false, true)
				}
			}
		}

	case "match_arm":
		if pat := n.ChildByFieldName("pattern", lang); pat != nil {
			sc := scopeOf(n)
			from := endPos(pat)
			for _, name := range rustPatternNames(pat, lang, src) {
				rs.addShadow(ms, sc, from, name, false, true)
			}
		}
	}
}

// rustEnclosingItemScope returns the scope of the innermost item around n
// that owns generic type or const parameters.
func rustEnclosingItemScope(f *parsedFile, n *node, lang *gotreesitter.Language) (scope, bool) {
	for p := f.parent(n); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "function_item", "impl_item", "struct_item", "enum_item", "union_item", "trait_item", "type_item":
			return scopeOf(p), true
		}
	}
	return scope{}, false
}

// readRustUse expands a Rust use tree n under prefix and leading into
// rs.uses and rs.globs for scope sc within module ms.
func readRustUse(rs *rustModule, ms, sc scope, n *node, prefix []string, leading bool, lang *gotreesitter.Language, src []byte) {
	if n == nil {
		return
	}
	switch n.Type(lang) {
	case "identifier":
		name := n.Text(src)
		segs := append(slices.Clone(prefix), name)
		rs.addUse(ms, sc, name, segs, leading)

	case "self":
		if len(prefix) > 0 {
			rs.addUse(ms, sc, prefix[len(prefix)-1], prefix, leading)
		}

	case "crate", "super":
		segs := append(slices.Clone(prefix), n.Text(src))
		rs.addUse(ms, sc, n.Text(src), segs, leading)

	case "scoped_identifier":
		ps, lead, ok := rustPathSegments(n, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		if len(segs) > 1 && segs[len(segs)-1] == "self" {
			segs = segs[:len(segs)-1]
		}
		rs.addUse(ms, sc, segs[len(segs)-1], segs, leading || lead)

	case "use_as_clause":
		aliasNode := n.ChildByFieldName("alias", lang)
		pathNode := n.ChildByFieldName("path", lang)
		if aliasNode == nil || pathNode == nil {
			return
		}
		alias := aliasNode.Text(src)
		if alias == "_" {
			return
		}
		if pathNode.Type(lang) == "self" {
			if len(prefix) > 0 {
				rs.addUse(ms, sc, alias, prefix, leading)
			}
			return
		}
		ps, lead, ok := rustPathSegments(pathNode, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		rs.addUse(ms, sc, alias, segs, leading || lead)

	case "use_list":
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() {
				continue
			}
			readRustUse(rs, ms, sc, c, prefix, leading, lang, src)
		}

	case "scoped_use_list":
		list := n.ChildByFieldName("list", lang)
		if list == nil {
			return
		}
		p := n.ChildByFieldName("path", lang)
		if p == nil {
			// Leading "::" use list: use ::{a::b, c::*};
			readRustUse(rs, ms, sc, list, prefix, true, lang, src)
			return
		}
		ps, lead, ok := rustPathSegments(p, lang, src)
		if !ok {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		readRustUse(rs, ms, sc, list, segs, leading || lead, lang, src)

	case "use_wildcard":
		segs := slices.Clone(prefix)
		lead := leading
		okPath := true
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() {
				continue
			}
			ps, pLead, ok := rustPathSegments(c, lang, src)
			if !ok {
				okPath = false
			} else {
				segs = append(segs, ps...)
				lead = lead || pLead
			}
			break
		}
		depth := 0
		if okPath {
			depth = rustSuperGlobDepth(segs, lead)
		}
		rs.globs = append(rs.globs, rustGlob{
			modScope:   ms,
			scope:      sc,
			superDepth: depth,
		})
	}
}

// rustPatternNames returns the local value identifiers bound by a Rust
// pattern node, ignoring "_" and type paths.
func rustPatternNames(n *node, lang *gotreesitter.Language, src []byte) []string {
	if n == nil {
		return nil
	}
	switch n.Type(lang) {
	case "identifier", "shorthand_field_identifier":
		if name := n.Text(src); name != "_" {
			return []string{name}
		}
		return nil
	case "scoped_identifier", "const_block", "integer_literal", "float_literal", "string_literal", "raw_string_literal", "char_literal", "boolean_literal", "remaining_field_pattern":
		return nil
	case "struct_pattern", "tuple_struct_pattern":
		typeNode := n.ChildByFieldName("type", lang)
		var out []string
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() || (typeNode != nil && c.StartByte() == typeNode.StartByte()) {
				continue
			}
			out = append(out, rustPatternNames(c, lang, src)...)
		}
		return out
	case "field_pattern":
		if p := n.ChildByFieldName("pattern", lang); p != nil {
			return rustPatternNames(p, lang, src)
		}
		return rustPatternNames(n.ChildByFieldName("name", lang), lang, src)
	case "captured_pattern":
		var out []string
		out = append(out, rustPatternNames(n.ChildByFieldName("name", lang), lang, src)...)
		out = append(out, rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src)...)
		return out
	case "match_pattern", "tuple_pattern", "mut_pattern", "ref_pattern", "reference_pattern", "slice_pattern", "or_pattern", "parenthesized_expression":
		var out []string
		for i := 0; i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); !c.IsExtra() {
				out = append(out, rustPatternNames(c, lang, src)...)
			}
		}
		return out
	default:
		return nil
	}
}

// rustPreludeTraitMethods are methods of prelude traits often called as
// T::method(...) without naming the trait; left out because they are
// trait methods, not inherent associated functions.
var rustPreludeTraitMethods = set(
	"from", "try_from", "into", "try_into",
	"default", "clone", "clone_from",
	"from_iter", "into_iter",
	"eq", "ne", "cmp", "partial_cmp",
	"to_owned", "to_string",
	"as_ref", "as_mut", "drop",
)

// rustRepoPrefixes are Rust path roots that always refer to the current
// crate or module, never an external dependency.
var rustRepoPrefixes = set("crate", "self", "super", "Self")

// rustStdRelatedCrates are Rust standard library roots whose calls
// Related leaves out (LibraryCalls still omits all standard crates).
// proc_macro and test are left out so local test modules aren't hidden.
var rustStdRelatedCrates = set("std", "core", "alloc")

// maxRustAliasHops caps how many chained use aliases are followed.
const maxRustAliasHops = 8

// rustLibraryCall reports whether c, a Rust call in f, calls a function
// or associated function of a crates.io crate.
func (r *related) rustLibraryCall(f *parsedFile, c call) (LibraryCall, bool) {
	lc, exact, _ := r.resolveRustCall(f, c)
	return lc, exact
}

// rustExcludedFromRelated reports whether Related must leave out Rust call
// c: either it resolves to a crates.io library call or a standard-library
// root (std, core, alloc), or it is an unprefixed path call (or
// crate/std-rooted use target) starting with one that an in-scope glob
// made unknown.
func (r *related) rustExcludedFromRelated(f *parsedFile, c call) bool {
	_, _, excludeRelated := r.resolveRustCall(f, c)
	return excludeRelated
}

// rustIsExcludedRoot reports whether root names a crates.io dependency
// of from's package or a standard-library root (std, core, alloc) that
// Related leaves out.
func (r *related) rustIsExcludedRoot(from, root string) bool {
	if rustStdRelatedCrates[root] {
		return r.cargoAllowsStdRoot(from)
	}
	_, ok := r.cargoCrate(from, root)
	return ok
}

// resolveRustCall classifies Rust call c in f. exact is true when c is a
// confirmed crates.io library call. excludeRelated is true when Related
// must leave c out: confirmed crates.io library calls, calls whose root
// resolves to std/core/alloc, and unprefixed path calls or use targets
// starting with a crates.io dependency or std/core/alloc root that an
// in-scope glob prevented from resolving exactly.
func (r *related) resolveRustCall(f *parsedFile, c call) (lc LibraryCall, exact, excludeRelated bool) {
	if f.rs == nil {
		return LibraryCall{}, false, false
	}
	p := pos{c.line, c.col}
	ms := f.rs.enclosingInlineMod(p)
	// Method calls (x.f()) are unknown: Rust values aren't typed.
	if c.qualifier != "" && !c.path {
		return LibraryCall{}, false, false
	}

	written := c.name
	var segments []string
	leadingColon := false
	if c.qualifier != "" {
		written = c.qualifier + "::" + c.name
		q := c.qualifier
		if rest, ok := strings.CutPrefix(q, "::"); ok {
			leadingColon = true
			q = rest
		}
		segments = append(strings.Split(q, "::"), c.name)
	} else {
		segments = []string{c.name}
	}

	for _, s := range segments {
		if !isIdent(s) {
			return LibraryCall{}, false, false
		}
	}

	var resolved []string
	usedLeading := leadingColon
	if leadingColon {
		if len(segments) < 2 {
			return LibraryCall{}, false, false
		}
		resolved = segments
	} else {
		first := segments[0]
		if rustRepoPrefixes[first] {
			return LibraryCall{}, false, false
		}
		wantValue := len(segments) == 1 && !c.structLit

		res, lead, useScope, fromUse, globBlocked, ok := f.rs.resolveFirst(ms, first, p, wantValue)
		if !ok {
			if globBlocked && !wantValue && r.rustIsExcludedRoot(f.path, first) {
				return LibraryCall{}, false, true
			}
			return LibraryCall{}, false, false
		}
		if fromUse {
			usedLeading = lead
			resolved = append(slices.Clone(res), segments[1:]...)
			seen := map[string]bool{first: true}
			hops := 0
			for !usedLeading && len(resolved) > 0 {
				cur := resolved[0]
				if rustRepoPrefixes[cur] {
					break
				}
				nextSegs, nextLead, nextScope, nextFromUse, aliasGlobBlocked, ok := f.rs.resolveUseAlias(ms, useScope, cur)
				if !ok {
					if aliasGlobBlocked && len(resolved) >= 2 && r.rustIsExcludedRoot(f.path, cur) {
						return LibraryCall{}, false, true
					}
					return LibraryCall{}, false, false
				}
				if !nextFromUse {
					break
				}
				if len(nextSegs) == 1 && nextSegs[0] == cur {
					usedLeading = usedLeading || nextLead
					break
				}
				if seen[cur] || hops >= maxRustAliasHops {
					return LibraryCall{}, false, false
				}
				seen[cur] = true
				hops++
				resolved = append(slices.Clone(nextSegs), resolved[1:]...)
				usedLeading = nextLead
				useScope = nextScope
			}
		} else {
			resolved = segments
		}
	}

	if len(resolved) < 2 {
		return LibraryCall{}, false, false
	}
	crateIdent := resolved[0]
	if rustRepoPrefixes[crateIdent] {
		return LibraryCall{}, false, false
	}

	// A module/type item of the same name at the enclosing module's root
	// shadows a crate or std path unless written with a leading "::".
	if !usedLeading && f.rs.hasModRootTypeMod(ms, crateIdent) {
		return LibraryCall{}, false, false
	}

	if rustStdCrates[crateIdent] {
		return LibraryCall{}, false, rustStdRelatedCrates[crateIdent] && r.cargoAllowsStdRoot(f.path)
	}

	pkg, ok := r.cargoCrate(f.path, crateIdent)
	if !ok {
		return LibraryCall{}, false, false
	}

	typ := ""
	if len(resolved) >= 3 && capitalized(resolved[len(resolved)-2]) && !capitalized(resolved[len(resolved)-1]) {
		typ = resolved[len(resolved)-2]
		if rustPreludeTraitMethods[resolved[len(resolved)-1]] {
			return LibraryCall{}, false, false
		}
	}

	return LibraryCall{
		Call:          written,
		Lang:          "rust",
		Package:       pkg,
		Method:        false,
		Type:          typ,
		rustPath:      strings.Join(resolved[1:], "::"),
		rustStructLit: c.structLit,
	}, true, true
}

// rustScopeContains reports whether p lies within sc (a zero scope
// covers the whole file).
func rustScopeContains(sc scope, p pos) bool {
	if sc == (scope{}) {
		return true
	}
	if p.line == 0 {
		return false
	}
	return sc.contains(p)
}

// rustScopeStrictlyInside reports whether inner is strictly nested inside
// outer, treating a zero scope as the enclosing file top level.
func rustScopeStrictlyInside(inner, outer scope) bool {
	if outer == (scope{}) {
		return inner != (scope{})
	}
	if inner == (scope{}) || inner == outer {
		return false
	}
	return outer.contains(inner.start) && outer.contains(inner.end)
}

// rustScopeEncloses reports whether outer equals or encloses inner.
func rustScopeEncloses(outer, inner scope) bool {
	return outer == inner || rustScopeStrictlyInside(inner, outer)
}

// hasModRootTypeMod reports whether name is declared as a type or module
// at the root of module ms, shadowing a crate of the same name.
func (m *rustModule) hasModRootTypeMod(ms scope, name string) bool {
	for _, s := range m.shadows[name] {
		if s.modScope == ms && s.scope == ms && s.isTypeMod {
			return true
		}
	}
	return false
}

const (
	rustGlobActive uint8 = 1
	rustGlobAbsent uint8 = 2
)

// globMayProvide reports whether wildcard use g could introduce name in
// the requested namespace. Opaque globs (crate globs or super::* chains
// that escape the file) always return true; same-file super::...::*
// globs return true only when the target parent module declares, imports,
// or transitively glob-imports something that could provide name.
// state tracks active recursion frames (cycle guard) and modules already
// proved unable to provide name (avoiding exponential re-walks).
func (m *rustModule) globMayProvide(g rustGlob, name string, wantValue bool, state map[scope]uint8) bool {
	if g.superDepth <= 0 {
		return true
	}
	target, ok := m.superTarget(g.modScope, g.superDepth)
	if !ok {
		return true
	}
	switch state[target] {
	case rustGlobActive:
		return true
	case rustGlobAbsent:
		return false
	}
	state[target] = rustGlobActive

	for _, s := range m.shadows[name] {
		if s.modScope != target || s.scope != target {
			continue
		}
		if (wantValue && s.isValue) || (!wantValue && s.isTypeMod) {
			return true
		}
	}

	for _, u := range m.uses[name] {
		if u.modScope == target && u.scope == target {
			return true
		}
	}

	for _, pg := range m.globs {
		if pg.modScope == target && pg.scope == target && m.globMayProvide(pg, name, wantValue, state) {
			return true
		}
	}

	state[target] = rustGlobAbsent
	return false
}

// resolveFirst resolves the leading identifier of a Rust path at p within
// module ms. It returns (useSegments, leadingColon, useScope, fromUse,
// globBlocked, ok). ok is false when shadowed, ambiguous, or possibly
// introduced by an in-scope glob use; globBlocked is true only in the
// glob case.
func (m *rustModule) resolveFirst(ms scope, name string, p pos, wantValue bool) (segs []string, leading bool, useScope scope, fromUse, globBlocked, ok bool) {
	// Innermost matching shadow in ms.
	hasShadow := false
	var shadowScope scope
	for _, s := range m.shadows[name] {
		if s.modScope != ms {
			continue
		}
		matchNS := (wantValue && s.isValue) || (!wantValue && s.isTypeMod)
		if !matchNS || !rustScopeContains(s.scope, p) {
			continue
		}
		if s.from != (pos{}) && (p.line == 0 || !s.from.atOrBefore(p)) {
			continue
		}
		if !hasShadow || rustScopeStrictlyInside(s.scope, shadowScope) {
			shadowScope = s.scope
			hasShadow = true
		}
	}

	// Innermost matching explicit use(s) in ms.
	var bestUses []rustUse
	for _, u := range m.uses[name] {
		if u.modScope != ms || !rustScopeContains(u.scope, p) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(u.scope, useScope) {
			useScope = u.scope
			bestUses = []rustUse{u}
		} else if u.scope == useScope {
			bestUses = append(bestUses, u)
		}
	}

	// Shadow at same or inner scope beats explicit use.
	if hasShadow && (len(bestUses) == 0 || !rustScopeStrictlyInside(useScope, shadowScope)) {
		return nil, false, scope{}, false, false, false
	}

	// Any in-scope glob that could supply name without an explicit use (or
	// strictly inside the explicit use's scope) makes both unqualified and
	// unprefixed path calls unknown.
	globState := map[scope]uint8{ms: rustGlobActive}
	for _, g := range m.globs {
		if g.modScope != ms || !rustScopeContains(g.scope, p) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(g.scope, useScope) {
			if m.globMayProvide(g, name, wantValue, globState) {
				return nil, false, scope{}, false, true, false
			}
		}
	}

	if len(bestUses) == 0 {
		return nil, false, scope{}, false, false, true
	}

	first := bestUses[0]
	for _, u := range bestUses[1:] {
		if u.leadingColon != first.leadingColon || !slices.Equal(u.segments, first.segments) {
			return nil, false, scope{}, false, false, false
		}
	}
	return first.segments, first.leadingColon, useScope, true, false, true
}

// resolveUseAlias resolves the leading segment of a use target in the
// type/module namespace at or enclosing sc within module ms. globBlocked
// is true when an in-scope glob may introduce name.
func (m *rustModule) resolveUseAlias(ms, sc scope, name string) (segs []string, leading bool, useScope scope, fromUse, globBlocked, ok bool) {
	hasShadow := false
	var shadowScope scope
	for _, s := range m.shadows[name] {
		if s.modScope != ms || !s.isTypeMod || !rustScopeEncloses(s.scope, sc) {
			continue
		}
		if !hasShadow || rustScopeStrictlyInside(s.scope, shadowScope) {
			shadowScope = s.scope
			hasShadow = true
		}
	}

	var bestUses []rustUse
	for _, u := range m.uses[name] {
		if u.modScope != ms || !rustScopeEncloses(u.scope, sc) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(u.scope, useScope) {
			useScope = u.scope
			bestUses = []rustUse{u}
		} else if u.scope == useScope {
			bestUses = append(bestUses, u)
		}
	}

	if hasShadow && (len(bestUses) == 0 || !rustScopeStrictlyInside(useScope, shadowScope)) {
		return nil, false, scope{}, false, false, false
	}

	globState := map[scope]uint8{ms: rustGlobActive}
	for _, g := range m.globs {
		if g.modScope != ms || !rustScopeEncloses(g.scope, sc) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(g.scope, useScope) {
			if m.globMayProvide(g, name, false, globState) {
				return nil, false, scope{}, false, true, false
			}
		}
	}

	if len(bestUses) == 0 {
		return nil, false, scope{}, false, false, true
	}

	first := bestUses[0]
	for _, u := range bestUses[1:] {
		if u.leadingColon != first.leadingColon || !slices.Equal(u.segments, first.segments) {
			return nil, false, scope{}, false, false, false
		}
	}
	return first.segments, first.leadingColon, useScope, true, false, true
}
