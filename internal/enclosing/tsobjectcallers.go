package enclosing

import (
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/odvcencio/gotreesitter"
)

// Methods of objects passed to a library: in
//
//	export const useStore = defineStore("s", { actions: { add(x) {} } });
//
// only the library has the object, so its method add is called by the
// library, by this.add() in the object's other methods, or through what the
// call returned: useStore().add(), or add() after const { add } =
// useStore(). A call on a value that can't be followed back to that call is
// left out, not matched by name.
//
// The function called must be an imported name, or a member of one
// (kit.define), of a package from outside the repository. Any other keeps
// the search by name: a function of the repository, a global (Object.assign),
// a call's result (create()({ ... })) or a value made by a library
// (app.use({ ... })), which may hold the repository's functions. So does a
// call that may copy the methods to a class's values (_.extend(this, { ... }),
// _.extend(Page.prototype, { ... })), and an
// object a function returns to the library (create(() => ({ ... }))).
//
// A value is followed by its name: through variables, destructuring one
// level deep, imports and re-exports. What a function of the repository
// returns is followed only when the library's call is in that function. A
// parameter, a variable set again, an object's or another class's field, a
// dynamic import and a CommonJS export aren't followed.

// tsName is a TypeScript variable or function, and what its value is read
// from.
type tsName struct {
	name string
	// at is where the declaration starts, as in binding.at, and top
	// whether it is at the top of the file.
	at  pos
	top bool
	// member is the member of that value it holds: a for const { a: b } =
	// x and const b = x.a, and otherwise its own name, which const add =
	// useStore((s) => s.add) usually keeps.
	member string
	// destructured reports a name an object or array pattern binds.
	destructured bool
	// root is what the value is read from, if a name.
	root tsRoot
}

// tsRoot is the name an expression starts with: useStore, for
// useStore().actions.add. member is what is read from it first, unless that
// is a call's result: ns.useStore() has useStore.
type tsRoot struct {
	name, member string
	at           pos
}

// tsLibraryObject is a call passing an object literal, directly or nested in
// others, and where its result goes.
type tsLibraryObject struct {
	// callee is the function called, an identifier or its members, and
	// extent the call's.
	callee call
	extent scope
	// holders are where the variables and functions around the call start:
	// their value is, holds or returns its result.
	holders []pos
	// isDefault reports a call in the file's default export.
	isDefault bool
	// names are what the result is assigned to, and the call's other
	// arguments, which it may copy the object's methods to
	// (_.extend(api, { ... })).
	names []tsRoot
	// sets are the assignments that hold the call.
	sets []pos
	// fields are the fields of this that hold the result, or that are
	// other arguments.
	fields []string
}

// tsTarget is a declaration at at in the file path, or the file's default
// export, when no name is declared for it.
type tsTarget struct {
	path      string
	at        pos
	isDefault bool
}

// readTSNames records the names the node n, of type t, declares.
func readTSNames(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	name := n.ChildByFieldName("name", lang)
	if name == nil {
		return
	}

	add := func(v tsName, block bool) {
		_, scoped := f.enclosingScope(n, block, lang)
		v.at, v.top = startPos(n), !scoped

		if f.tsNames == nil {
			f.tsNames = map[string][]tsName{}
		}
		f.tsNames[v.name] = append(f.tsNames[v.name], v)
	}

	switch t {
	case "function_declaration", "generator_function_declaration":
		add(tsName{name: name.Text(src)}, true)

	case "variable_declarator":
		p := f.parent(n)
		block := p != nil && p.Type(lang) == "lexical_declaration"
		value := tsUnwrap(n.ChildByFieldName("value", lang), lang)
		root := readTSRoot(value, lang, src)

		switch name.Type(lang) {
		case "identifier":
			v := tsName{name: name.Text(src), member: name.Text(src), root: root}
			if _, member, ok := memberOf(value, lang, src); ok {
				v.member = member
			}
			add(v, block)

		case "object_pattern":
			for local, member := range importedNames(name, lang, src) {
				add(tsName{name: local, member: member, destructured: true, root: root}, block)
			}

		case "array_pattern": // const [state, setState] = createStore({ ... })
			for _, c := range namedChildren(name) {
				if c.Type(lang) == "identifier" {
					add(tsName{name: c.Text(src), member: c.Text(src), destructured: true, root: root}, block)
				}
			}
		}
	}
}

// tsUnwrap returns the expression n awaits, casts or puts in parentheses,
// or n.
func tsUnwrap(n *node, lang *gotreesitter.Language) *node {
	for n != nil {
		switch n.Type(lang) {
		case "await_expression", "parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression":
		default:
			return n
		}

		cs := namedChildren(n)
		if len(cs) == 0 {
			return nil
		}
		n = cs[0]
	}

	return nil
}

// readTSRoot returns the name the expression n starts with; none when it
// doesn't start with one.
func readTSRoot(n *node, lang *gotreesitter.Language, src []byte) tsRoot {
	member := ""
	for n = tsUnwrap(n, lang); n != nil; n = tsUnwrap(n, lang) {
		switch n.Type(lang) {
		case "identifier":
			return tsRoot{name: n.Text(src), member: member, at: startPos(n)}
		case "call_expression":
			member = ""
			n = n.ChildByFieldName("function", lang)
		case "new_expression":
			member = ""
			n = n.ChildByFieldName("constructor", lang)
		case "subscript_expression":
			member = ""
			n = n.ChildByFieldName("object", lang)
		case "member_expression":
			member = ""
			if p := n.ChildByFieldName("property", lang); p != nil {
				member = p.Text(src)
			}
			n = n.ChildByFieldName("object", lang)
		default:
			return tsRoot{}
		}
	}

	return tsRoot{}
}

// readLibraryObject returns the call the object literal with the member n is
// passed to, or nil when it isn't an argument, or the function called isn't
// a name or a name's member. Whether that is a library's isn't known yet
// (see libraryObject).
func (f *parsedFile) readLibraryObject(n *node, lang *gotreesitter.Language, src []byte) *tsLibraryObject {
	p := f.parent(n)
	if p == nil || p.Type(lang) != "object" {
		return nil
	}

	arg := p
climb:
	for p = f.parent(p); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "pair", "object", "array", "spread_element", "parenthesized_expression", "as_expression", "satisfies_expression":
			arg = p
		case "arguments":
			break climb
		default:
			return nil
		}
	}

	if p == nil {
		return nil
	}

	args, called := p, f.parent(p)
	if called == nil {
		return nil
	}

	fn := called.ChildByFieldName("function", lang)
	if called.Type(lang) == "new_expression" {
		fn = called.ChildByFieldName("constructor", lang)
	}

	if !isNameChain(fn, lang) {
		return nil
	}

	c, _ := readCall(fn, lang, src) // false for a name IsIdent rejects, such as _
	o := &tsLibraryObject{callee: c, extent: scopeOf(called)}
	o.callee.line, o.callee.col = o.extent.start.line, o.extent.start.col

	for _, a := range namedChildren(args) {
		if startPos(a) == startPos(arg) {
			continue
		}

		obj, member, _ := memberOf(a, lang, src)
		switch {
		case a.Type(lang) == "this", member == "prototype":
			return nil // _.extend(this, { ... }): any value of the class has the methods
		case obj != nil && obj.Type(lang) == "this":
			o.fields = append(o.fields, member)
		case isNameChain(a, lang):
			o.names = append(o.names, readTSRoot(a, lang, src))
		}
	}

	for p := f.parent(called); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "variable_declarator", "function_declaration", "generator_function_declaration":
			o.holders = append(o.holders, startPos(p))

		case "export_statement":
			o.isDefault = o.isDefault || imports.HasToken(p, "default", lang)

		case "public_field_definition", "field_definition":
			name := p.ChildByFieldName("name", lang)
			if name == nil {
				name = p.ChildByFieldName("property", lang) // JavaScript's grammar
			}
			if name != nil {
				o.fields = append(o.fields, name.Text(src))
			}

		case "assignment_expression":
			left := p.ChildByFieldName("left", lang)
			o.sets = append(o.sets, startPos(p))

			if obj, name, ok := memberOf(left, lang, src); ok && obj.Type(lang) == "this" {
				o.fields = append(o.fields, name)
			} else if root := readTSRoot(left, lang, src); root.name != "" {
				o.names = append(o.names, root)
			}
		}
	}

	return o
}

// isNameChain reports whether n is an identifier or members of one: a.b.c.
func isNameChain(n *node, lang *gotreesitter.Language) bool {
	for n != nil && n.Type(lang) == "member_expression" {
		n = n.ChildByFieldName("object", lang)
	}

	return n != nil && n.Type(lang) == "identifier"
}

// libraryObject returns the call to a library's function that d's object is
// passed to, or nil when d isn't a method of such an object.
func (r *related) libraryObject(d decl) *tsLibraryObject {
	f := r.files[d.path]
	if d.library == nil || f == nil || !r.packageImport(d.library.callee, f, d) {
		return nil
	}

	return d.library
}

// callsLibraryObject reports whether line n of f calls d, a method of the
// object passed in the library's call o, on a value that comes from o. A call
// on o's result in place is left out: its caller holds d, so it is shown.
func (r *related) callsLibraryObject(f *parsedFile, n int, d decl, o *tsLibraryObject) bool {
	targets := r.libraryTargets(d.path, o)

	for _, c := range f.uses[n] {
		if c.name != d.name || c.line == 0 {
			continue
		}

		if c.qualifier == "this" || strings.HasPrefix(c.qualifier, "this.") {
			if f.path == d.path && f.thisReaches(c, d, o) {
				return true
			}
			continue
		}

		root, ok := f.tsRoots[pos{c.line, c.col}]
		if ok && r.comesFrom(f, root, c.qualifier == "", d, o, targets) {
			return true
		}
	}

	return false
}

// thisReaches reports whether c, a call on this in d's file f, reaches d:
// this is the object with d or another passed in the same call o, without a
// member of the name of its own, or c is on a field of the class around o
// that holds o's result.
func (f *parsedFile) thisReaches(c call, d decl, o *tsLibraryObject) bool {
	s, ok := f.thisAt(pos{c.line, c.col})
	if !ok {
		return false
	}

	if c.qualifier == "this" {
		if s.library == nil || s.library.extent != o.extent {
			return false
		}
		prop, own := s.props[c.name]
		return !own || prop.at == d.at
	}

	around, ok := f.thisAt(o.extent.start)
	if !ok || around.scope != s.scope {
		return false
	}

	read := strings.TrimPrefix(c.qualifier, "this.")
	if i := strings.IndexAny(read, ".?!([ \t\r\n"); i >= 0 {
		read = read[:i]
	}

	return slices.Contains(o.fields, read)
}

// libraryTargets returns the declarations whose values come from o, a call
// in the file p.
func (r *related) libraryTargets(p string, o *tsLibraryObject) []tsTarget {
	f := r.files[p]

	var out []tsTarget
	for _, at := range o.holders {
		out = append(out, tsTarget{path: p, at: at})
	}

	if o.isDefault {
		out = append(out, tsTarget{path: p, isDefault: true})
	}

	for _, root := range o.names {
		if t, _, ok := r.tsTarget(f, root); ok {
			out = append(out, t)
		}
	}

	return out
}

// comesFrom reports whether the value root names in f comes from o's result,
// one of targets; for a bare call of d's name, whether it is that result's
// member d.
func (r *related) comesFrom(f *parsedFile, root tsRoot, bare bool, d decl, o *tsLibraryObject, targets []tsTarget) bool {
	for range maxExportDepth {
		t, v, ok := r.tsTarget(f, root)
		if !ok {
			return false
		}

		found := slices.Contains(targets, t)
		if bare && (t.isDefault || v.member != d.name || (found && !v.destructured)) {
			return false
		}
		bare = false

		if f = r.file(t.path, false); f == nil {
			return false
		}

		if !t.isDefault && f.setAgain(v, d.path, o) {
			return false
		}

		if found {
			return true
		}

		if root = v.root; root.name == "" {
			return false
		}
	}

	return false
}

// setAgain reports whether f assigns to v other than o's result, o being a
// call in the file p.
func (f *parsedFile) setAgain(v tsName, p string, o *tsLibraryObject) bool {
	return slices.ContainsFunc(f.assigns[v.name], func(at pos) bool {
		if f.path == p && slices.Contains(o.sets, at) {
			return false
		}

		set, ok := f.tsName(v.name, at)
		return ok && set.at == v.at
	})
}

// tsName returns the variable or function of f that name is at p. It
// reports false when f doesn't declare it, declares it more than once, or it
// is anything else, such as a parameter.
func (f *parsedFile) tsName(name string, p pos) (tsName, bool) {
	b, n := f.nearest(name, p)
	if n > 1 {
		return tsName{}, false
	}

	var out []tsName
	for _, v := range f.tsNames[name] {
		if n == 1 && v.at == b.at || n == 0 && v.top {
			out = append(out, v)
		}
	}

	if len(out) != 1 {
		return tsName{}, false
	}

	return out[0], true
}

// tsTarget returns the declaration root names in f, through f's imports.
func (r *related) tsTarget(f *parsedFile, root tsRoot) (tsTarget, tsName, bool) {
	if f == nil || f.ts == nil || root.name == "" {
		return tsTarget{}, tsName{}, false
	}

	if v, ok := f.tsName(root.name, root.at); ok {
		return tsTarget{path: f.path, at: v.at}, v, true
	}

	imp, ok := f.ts.Imports[root.name]
	if !ok || f.shadows(root.name, root.at.line, root.at.col) {
		return tsTarget{}, tsName{}, false
	}

	name := imp.Name
	if name == "*" {
		name = root.member
	}

	return r.exportTarget(r.resolveModule(f.path, imp.Source), name, map[string]bool{})
}

// exportTarget returns the declaration the module p exports as name. It
// follows re-exports as findExport does.
func (r *related) exportTarget(p, name string, seen map[string]bool) (tsTarget, tsName, bool) {
	key := p + "\x00" + name
	if p == "" || name == "" || seen[key] || len(seen) > maxExportDepth {
		return tsTarget{}, tsName{}, false
	}
	seen[key] = true

	f := r.file(p, false)
	if f == nil || f.ts == nil {
		return tsTarget{}, tsName{}, false
	}

	// local follows a name of p's own: declared at its top, or imported.
	local := func(name string) (tsTarget, tsName, bool) {
		if v, ok := f.tsName(name, pos{}); ok {
			return tsTarget{path: p, at: v.at}, v, true
		}

		if imp, ok := f.ts.Imports[name]; ok && imp.Name != "*" {
			return r.exportTarget(r.resolveModule(p, imp.Source), imp.Name, seen)
		}

		return tsTarget{}, tsName{}, false
	}

	if orig, ok := f.ts.LocalExports[name]; ok {
		return local(orig)
	}

	for _, re := range f.ts.Reexports {
		if re.As == name {
			if re.Namespace {
				return tsTarget{}, tsName{}, false
			}
			return r.exportTarget(r.resolveModule(p, re.Source), re.Name, seen)
		}
	}

	if name == "default" {
		if f.ts.DefaultName != "" {
			return local(f.ts.DefaultName)
		}
		return tsTarget{path: p, isDefault: true}, tsName{}, f.ts.HasDefault
	}

	if v, ok := f.tsName(name, pos{}); ok {
		return tsTarget{path: p, at: v.at}, v, true
	}

	for _, src := range f.ts.ExportAll {
		if t, v, ok := r.exportTarget(r.resolveModule(p, src), name, seen); ok {
			return t, v, true
		}
	}

	return tsTarget{}, tsName{}, false
}
