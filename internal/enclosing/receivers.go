package enclosing

import (
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Receiver types: a method call x.M() is looked up by name, so it can match
// any type's method M, the repository's Renderer.Close for an os.File's
// Close among them. In Go, TypeScript and Python, when the type of x can be
// told from what the calling function or class declares, only the methods
// of that type and its supertypes (the class it extends, the types a Go
// struct embeds) are kept, and a type from outside the repository (the
// standard library, a package) has none here. When it can't be told, or
// the type is an interface, every method of the name still counts.

// binding is a local variable: its name, the lines it is visible on, and
// the types it may have, none when they can't be told. A type of kind
// refCall stands for the result of calling that function.
type binding struct {
	name string
	// line and col declare it, and it is visible up to line end, column
	// endCol: the end of its block. A column of 0 is the whole line.
	line, col, end, endCol int
	types                  []call
}

// atOrBefore reports whether line l1, column c1 is at or before line l2,
// column c2. An unknown column (0) takes in its whole line.
func atOrBefore(l1, c1, l2, c2 int) bool {
	return l1 < l2 || (l1 == l2 && (c1 == 0 || c2 == 0 || c1 <= c2))
}

// scopes are the nodes whose end ends a variable declared in them: Go and
// TypeScript blocks, and the statements whose headers declare variables.
var scopes = map[string]bool{
	"block": true, "if_statement": true, "for_statement": true, "expression_switch_statement": true,
	"type_switch_statement": true, "select_statement": true, "expression_case": true, "type_case": true,
	"default_case": true, "communication_case": true,
	"statement_block": true, "for_in_statement": true, "switch_case": true, "switch_default": true, "catch_clause": true,
}

// scopeEnd returns the line and column up to which a variable the
// declaration n declares is visible: the end of the innermost block around
// it. A TypeScript var, and a Python variable, is the function's.
func scopeEnd(f *parsedFile, n *node, lang *gotreesitter.Language) (int, int) {
	if f.spec.family == famPython {
		return math.MaxInt, 0
	}
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch t := p.Type(lang); {
		case t == "variable_declaration" && f.spec.family == famJS: // var
			return math.MaxInt, 0
		case scopes[t]:
			// EndPoint is just past the block's last character: as a
			// 1-based column, the column of that character.
			end := p.EndPoint()
			if end.Column == 0 {
				return int(end.Row), 0 // the block ends a line: all of it
			}
			return int(end.Row) + 1, int(end.Column)
		}
	}
	return math.MaxInt, 0
}

// newBinding returns the binding of name the declaration n declares, with
// the types it may have. It is visible from the end of n: the value in
// var s B = B{n: s.M()}, or s = Store(s.child()), still means the earlier s.
func newBinding(f *parsedFile, n *node, name string, types []call, lang *gotreesitter.Language) binding {
	end, endCol := scopeEnd(f, n, lang)
	return binding{name: name, line: int(n.EndPoint().Row) + 1, col: int(n.EndPoint().Column) + 1, end: end, endCol: endCol, types: types}
}

// readBindings records the variables a Go short variable declaration
// (x := ...) or var spec (var x T = ...), or a TypeScript variable
// declarator (const x: T = ...), declares.
func readBindings(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	var names, values []*node
	var declared []call
	switch t {
	case "assignment": // Python: x = Store(), x: Store = ...
		name := n.ChildByFieldName("left", lang)
		if f.spec.family != famPython || name == nil || name.Type(lang) != "identifier" {
			return
		}
		f.bindings = append(f.bindings, newBinding(f, n, name.Text(src), pyValueClass(n, lang, src), lang))
		return
	case "variable_declarator":
		name := n.ChildByFieldName("name", lang)
		if f.spec.family != famJS || name == nil || name.Type(lang) != "identifier" {
			return
		}
		ann := n.ChildByFieldName("type", lang)
		types := classesOf(famJS, ann, lang, src)
		// An annotation says what the value may be: let s: Store | any =
		// new Store() may become anything.
		if v := n.ChildByFieldName("value", lang); ann == nil && v != nil {
			if types = tsValueClass(v, lang, src); types == nil {
				types = valueTypes(v, lang, src)
			}
		}
		f.bindings = append(f.bindings, newBinding(f, n, name.Text(src), types, lang))
		return
	case "short_var_declaration":
		names = namedChildren(n.ChildByFieldName("left", lang))
		values = namedChildren(n.ChildByFieldName("right", lang))
	case "var_spec":
		for i := 0; i < n.ChildCount(); i++ {
			if n.FieldNameForChild(i, lang) == "name" {
				names = append(names, n.Child(i))
			}
		}
		declared = typeRefs(famGo, n.ChildByFieldName("type", lang), lang, src)
		values = namedChildren(n.ChildByFieldName("value", lang))
	default:
		return
	}
	for i, name := range names {
		if name.Type(lang) != "identifier" || name.Text(src) == "_" {
			continue
		}
		types := declared
		if types == nil {
			switch {
			case len(values) == len(names):
				types = valueTypes(values[i], lang, src)
			case len(values) == 1: // a, b := f()
				types = valueTypes(values[0], lang, src)
			}
		}
		f.bindings = append(f.bindings, newBinding(f, n, name.Text(src), types, lang))
	}
}

// valueTypes returns the types a Go expression's value may have, when its
// form says: a composite literal (T{}, &T{}) or the result of a call.
func valueTypes(v *node, lang *gotreesitter.Language, src []byte) []call {
	if v.Type(lang) == "unary_expression" {
		if op := v.ChildByFieldName("operand", lang); op != nil && op.Type(lang) == "composite_literal" {
			v = op
		}
	}
	switch v.Type(lang) {
	case "composite_literal":
		return typeRefs(famGo, v.ChildByFieldName("type", lang), lang, src)
	case "call_expression":
		fn := v.ChildByFieldName("function", lang)
		if fn == nil {
			return nil
		}
		switch fn.Type(lang) {
		case "identifier":
			return []call{{name: fn.Text(src), kind: refCall}}
		case "selector_expression", "member_expression": // pkg.F(), ns.f()
			c, ok := readCall(fn, lang, src)
			if ok && isIdent(c.qualifier) {
				c.kind = refCall
				return []call{c}
			}
		}
	}
	return nil
}

func namedChildren(n *node) []*node {
	var out []*node
	for i := 0; n != nil && i < n.NamedChildCount(); i++ {
		out = append(out, n.NamedChild(i))
	}
	return out
}

// receiverRe matches a receiver expression worth typing: a name, or a
// chain of field reads on one (m.list.items, this._store, this.items$).
var receiverRe = regexp.MustCompile(`^[A-Za-z_$][\w$]*(\.[A-Za-z_$][\w$]*)*$`)

// receiver is what a method call's receiver may be.
type receiver struct {
	// known reports whether the types could be told at all.
	known bool
	// owners are the repository types it may have, and their supertypes,
	// by name; outside reports whether some type comes from outside the
	// repository, and open whether one of the repository types is an
	// interface.
	owners        map[string]bool
	outside, open bool
	// partial reports whether a supertype couldn't be found: a method
	// none of the owners declares may still be the repository's.
	partial bool
	// chains are the owners of each type the receiver may have, by depth
	// (see withSupers): the nearest that declares a method is the one
	// called, Cache's Load rather than the Store's it embeds.
	chains []string
}

// onlyOutside reports whether the receiver is known to have only types
// from outside the repository: no method of the repository can be called
// on it.
func (rc receiver) onlyOutside() bool {
	return rc.known && rc.outside && len(rc.owners) == 0
}

// excludes reports whether a method of a repository type can't be the one
// called, given the type and its supertypes, related: the receiver's types
// are known, none is an interface, and none is related. A method of a
// subclass is called through a variable of its superclass.
func (rc receiver) excludes(related map[string]bool) bool {
	if !rc.known || rc.open {
		return false
	}
	for o := range rc.owners {
		if related[o] {
			return false
		}
	}
	return true
}

// methodCall reports whether c, a call on line of f, is a Go, TypeScript or
// Python method call: on a value, not on an imported package, namespace or
// module. A parameter, receiver or local named like a package is a value:
// func run(llm llm.LLM) { llm.Stream() }.
func (r *related) methodCall(f *parsedFile, c call, line int) bool {
	if c.qualifier == "" {
		return false
	}
	q := c.qualifier // only a bare name can be a package: pkg.Var.M() is a method
	switch f.spec.family {
	case famPython:
		imp, ok := f.py.imported(q)
		if !ok || f.shadows(q, line, c.col) {
			return true
		}
		// import m as q, or from pkg import q where q is a module.
		return imp.name != "" && r.pyImportedModule(f.path, imp) == ""
	case famGo:
		_, pkg := f.imports[q]
		return !pkg || f.shadows(q, line, c.col)
	case famJS:
		imp, ok := f.ts.imports[q]
		return !ok || imp.name != "*" || f.shadows(q, line, c.col)
	}
	return false
}

// shadows reports whether the function around line declares name: a
// parameter, the Go receiver or a local.
func (f *parsedFile) shadows(name string, line, col int) bool {
	fn, ok := f.enclosingCallable(line)
	if !ok {
		return false
	}
	_, local := f.local(name, fn.start, line, col)
	if f.spec.family == famPython {
		// A name assigned anywhere in a Python function is its local
		// everywhere in it: a loop may use it before the assignment.
		local = slices.ContainsFunc(f.bindings, func(b binding) bool { return b.name == name && fn.start <= b.line && b.line <= fn.end })
	}
	return fn.paramNames[name] || fn.self == name || local
}

// goGenericStd are the standard library's packages whose functions may
// return the type of an argument, a repository one among them.
var goGenericStd = map[string]bool{
	"slices": true, "maps": true, "iter": true, "cmp": true, "sync": true, "sync/atomic": true, "unique": true, "weak": true,
}

// genericResult reports whether the function outside the repository that
// c calls may return a repository type it was given: a Go builtin
// (append), a generic standard package's function (slices.Clone), any
// other module's, and any TypeScript or Python library's.
func (f *parsedFile) genericResult(c call) bool {
	if f.spec.family != famGo {
		return true
	}
	if c.qualifier == "" {
		return true
	}
	imp, ok := f.imports[c.qualifier]
	first, _, _ := strings.Cut(imp, "/")
	return !ok || strings.Contains(first, ".") || goGenericStd[imp]
}

// shadowsQualifier reports whether the qualifier of c, a method call (one
// with c.at set), is a parameter or local of its function: not the
// package, namespace or module it is named like.
func (f *parsedFile) shadowsQualifier(c call) bool {
	if c.at == 0 || c.qualifier == "" {
		return false
	}
	first, _, _ := strings.Cut(c.qualifier, ".")
	return f.shadows(first, c.at, c.col)
}

// receiverOf types the receiver q of a method call on line of the Go file
// f.
func (r *related) receiverOf(f *parsedFile, line, col int, q string) receiver {
	types, ok := r.receiverTypes(f, line, col, q)
	if !ok || len(types) == 0 {
		return receiver{}
	}
	rc := receiver{known: true, owners: map[string]bool{}}
	for _, t := range types {
		if r.outside(t) {
			rc.outside = true
			continue
		}
		ds := r.typeDecls(t)
		if len(ds) == 0 {
			return receiver{} // not found: can't tell
		}
		for _, d := range ds {
			rc.open = rc.open || d.open
		}
		owners, chain, partial := r.withSupers(ds)
		maps.Copy(rc.owners, owners)
		rc.chains = append(rc.chains, chain)
		rc.partial = rc.partial || partial
	}
	slices.Sort(rc.chains)
	rc.chains = slices.Compact(rc.chains)
	return rc
}

// maxSuperDepth bounds how far up a class or embedding chain withSupers
// goes.
const maxSuperDepth = 6

// withSupers returns the names of the types ds declare and of their
// repository supertypes, as declared: TeamStore, not the alias an import
// gives it. It also returns them by depth, nearest first: names joined by
// ",", depths by "|" (Cache|Store for a Cache embedding a Store). It
// reports whether a supertype couldn't be found, or the chain is deeper
// than it follows.
func (r *related) withSupers(ds []decl) (map[string]bool, string, bool) {
	out := map[string]bool{}
	visited := map[string]bool{} // by declaration: two may share a name
	key := func(d decl) string { return d.path + ":" + strconv.Itoa(d.start) }
	for _, d := range ds {
		out[d.name] = true
		visited[key(d)] = true
	}
	partial := false
	var levels []string // the names found at each depth, nearest first
	for depth := 0; len(ds) > 0; depth++ {
		names := map[string]bool{}
		for _, d := range ds {
			names[d.name] = true
		}
		levels = append(levels, strings.Join(slices.Sorted(maps.Keys(names)), ","))
		if depth == maxSuperDepth {
			return out, strings.Join(levels, "|"), true
		}
		var next []decl
		for _, d := range ds {
			from := r.files[d.path]
			for _, s := range d.supers {
				t := ref{s, from}
				if from == nil {
					partial = true
					continue
				}
				if r.outside(t) {
					continue
				}
				sds := r.typeDecls(t)
				if len(sds) == 0 {
					partial = true
				}
				for _, sd := range sds {
					if !visited[key(sd)] {
						visited[key(sd)] = true
						out[sd.name] = true
						next = append(next, sd)
					}
				}
			}
		}
		ds = next
	}
	return out, strings.Join(levels, "|"), partial
}

// receiverTypes returns the types the Go expression q (x, x.f, x.f.g),
// used on line of f, may have: from a local variable or parameter of the
// function around line, then the fields read through it. It reports false
// when it can't tell.
func (r *related) receiverTypes(f *parsedFile, line, col int, q string) ([]ref, bool) {
	if (f.spec.family != famGo && f.spec.family != famJS && f.spec.family != famPython) || !receiverRe.MatchString(q) {
		return nil, false
	}
	parts := strings.Split(q, ".")
	var cur []ref
	fn, inFunc := f.enclosingCallable(line)
	if b, ok := f.local(parts[0], fn.start, line, col); inFunc && ok {
		cur = r.bindingTypes(b, f)
	} else if ts := fn.params[parts[0]]; inFunc && ts != nil {
		if f.spec.family != famGo {
			ts = fn.paramClasses[parts[0]] // Observable in Observable<T>, A and B in A | B
		}
		for _, c := range ts {
			cur = append(cur, ref{c, f})
		}
	} else if cls, ok := f.enclosingType(line); ok && isSelfName(f.spec.family, parts[0]) {
		// In a method, or in a field's initialiser (an NgRx effect).
		cur = []ref{{call{name: cls.name, kind: refType}, f}}
	}
	if len(cur) == 0 {
		return nil, false
	}
	for _, field := range parts[1:] {
		var ok bool
		if cur, ok = r.fieldTypes(cur, field); !ok {
			return nil, false
		}
	}
	return cur, true
}

// local returns the last binding of name declared from line from of f up
// to line to, column col, and still visible there.
func (f *parsedFile) local(name string, from, to, col int) (binding, bool) {
	var found binding
	ok := false
	for _, b := range f.bindings {
		if b.name == name && from <= b.line && atOrBefore(b.line, b.col, to, col) && atOrBefore(to, col, b.end, b.endCol) &&
			(!ok || atOrBefore(found.line, found.col, b.line, b.col)) {
			found, ok = b, true
		}
	}
	return found, ok
}

// bindingTypes resolves the types of a local variable of f: a type as
// written, or the results of the function it was assigned from. A
// function of the repository must be the only one of its name.
func (r *related) bindingTypes(b binding, f *parsedFile) []ref {
	var out []ref
	for _, c := range b.types {
		if c.kind != refCall {
			out = append(out, ref{c, f})
			continue
		}
		if r.outside(ref{c, f}) {
			if !f.genericResult(c) {
				// A type from outside the repository too, as far as
				// methods go: os.Pipe(), time.NewTimer(d).
				out = append(out, ref{call{qualifier: c.qualifier, name: c.name, kind: refType}, f})
				continue
			}
			return nil // slices.Clone(items) is an items
		}
		var fns, classes []decl
		for _, d := range r.find(call{qualifier: c.qualifier, name: c.name}, f) {
			switch {
			case d.callable:
				fns = append(fns, d)
			case d.isType:
				classes = append(classes, d) // Store(): a Python class, a Go conversion
			}
		}
		switch {
		case len(fns) == 0 && len(classes) > 0:
			out = append(out, ref{call{qualifier: c.qualifier, name: c.name, kind: refType}, f})
		case len(fns) == 1 && len(classes) == 0 && len(fns[0].sig) > 0:
			sig := fns[0].sig
			if f.spec.family == famPython {
				sig = pyClassOf(sig)
			}
			for _, s := range sig {
				out = append(out, ref{s, r.files[fns[0].path]})
			}
		default:
			return nil
		}
	}
	return out
}

// fieldTypes returns the types of the field named field of the types ts. A
// field of a type from outside the repository is from outside it too.
func (r *related) fieldTypes(ts []ref, field string) ([]ref, bool) {
	var out []ref
	for _, t := range ts {
		if r.outside(t) {
			out = append(out, t)
			continue
		}
		ds := r.typeDecls(t)
		if len(ds) != 1 {
			return nil, false
		}
		ms := ds[0].members[field]
		if len(ms) == 0 {
			return nil, false // a method value, or a field of an embedded type
		}
		from := r.files[ds[0].path]
		for _, m := range ms {
			types := m.types
			if from.spec.family == famJS || from.spec.family == famPython {
				types = m.exact
			}
			if len(types) == 0 {
				return nil, false
			}
			for _, c := range types {
				if c.kind == refCall { // self.store = Store()
					out = append(out, r.bindingTypes(binding{types: []call{c}}, from)...)
				} else {
					out = append(out, ref{c, from})
				}
			}
		}
	}
	return out, len(out) > 0
}

// isSelfName reports whether name is this, self or cls: the enclosing
// class's value.
func isSelfName(fam, name string) bool {
	switch fam {
	case famJS:
		return name == "this"
	case famPython:
		return name == "self" || name == "cls"
	}
	return false
}

// typeDecls returns the repository's declarations of the type t.
func (r *related) typeDecls(t ref) []decl {
	return r.find(call{qualifier: t.c.qualifier, name: t.c.name, kind: refType}, t.from)
}

// find looks c up as lookupAll does: through from's imports, then by name.
func (r *related) find(c call, from *parsedFile) []decl {
	if ds, ok := r.resolveImport(c, from); ok {
		return ds
	}
	return r.definitions(c, from)
}

// outside reports whether the type t (or, of kind refCall, the function
// whose result it is), as t.from names it, comes from outside the
// repository: a predeclared type such as error, or one qualified by a
// package outside the module. In TypeScript, it is one imported from a
// module that isn't a file of the repository, when the repository declares
// nothing of its name: a workspace package may be linked in node_modules.
func (r *related) outside(t ref) bool {
	if t.from.py != nil {
		name := t.c.name
		if t.c.qualifier != "" {
			name = t.c.qualifier
		}
		if imp, ok := t.from.py.imported(name); ok {
			return r.resolvePyModule(t.from.path, imp.module) == "" && len(r.definitions(call{name: t.c.name, kind: t.c.kind}, t.from)) == 0
		}
		return t.c.qualifier == "" && t.from.spec.builtins[t.c.name]
	}
	if t.from.ts != nil {
		name := t.c.name
		if t.c.qualifier != "" {
			name = t.c.qualifier
		}
		if imp, ok := t.from.ts.imports[name]; ok {
			return !strings.HasPrefix(imp.source, ".") && r.resolveModule(t.from.path, imp.source) == "" &&
				len(r.definitions(call{name: t.c.name, kind: t.c.kind}, t.from)) == 0
		}
		return t.c.qualifier == "" && t.from.spec.builtins[t.c.name]
	}
	if t.c.qualifier == "" {
		return t.from.spec.builtins[t.c.name]
	}
	imp, ok := t.from.imports[t.c.qualifier]
	return ok && !r.inRepo(imp, t.from)
}

// inRepo reports whether the Go import path imp, imported by from, is a
// package of the repository: under the module path of the go.mod above
// from. Without a go.mod, only a path whose first element has no dot (the
// standard library) is known to be outside.
func (r *related) inRepo(imp string, from *parsedFile) bool {
	for d := path.Dir(from.path); ; d = path.Dir(d) {
		if mod := r.goModule(d); mod != "" {
			return imp == mod || strings.HasPrefix(imp, mod+"/")
		}
		if d == "." {
			break
		}
	}
	first, _, _ := strings.Cut(imp, "/")
	return strings.Contains(first, ".")
}

// otherReceiver reports whether the calls of the method d's name on line n
// of f are all on receivers that can't have d's type, or are functions of a
// package or namespace, so the line doesn't call d. A method call on a
// value of a known class can't call d if d is a top-level TypeScript
// function.
func (r *related) otherReceiver(f *parsedFile, n int, d decl) bool {
	topLevelFunc := f.spec.family == famJS && d.owner == "" && d.topLevel
	if (f.spec.family != famGo && f.spec.family != famJS && f.spec.family != famPython) || (d.owner == "" && !topLevelFunc) {
		return false
	}
	var owners []decl
	if df := r.files[d.path]; df != nil {
		for _, o := range df.decls {
			if o.isType && o.name == d.owner {
				owners = append(owners, o)
			}
		}
	}
	related := map[string]bool{} // no class: no receiver's type is related
	switch {
	case topLevelFunc:
	case f.spec.family == famGo || len(owners) == 0:
		// Go embedding passes methods outward only: a call on an
		// embedded type's value never reaches the embedding type's method.
		related[d.owner] = true
	default:
		// A call on a superclass's value may reach a subclass's override.
		related, _, _ = r.withSupers(owners)
	}
	seen := false
	for _, c := range f.uses[n] {
		if c.name != d.name {
			continue
		}
		seen = true
		switch {
		case !topLevelFunc && !r.methodCall(f, c, n):
			// A plain call, or a function of a package or namespace
			// (Actions.acknowledge()): not a method.
		case !r.methodCall(f, c, n) || !r.receiverOf(f, n, c.col, c.qualifier).excludes(related):
			return false
		}
	}
	return seen
}

// isOpen reports whether the type declaration n is open (decl.open): an
// interface, or a TypeScript type alias, whose methods are other types'.
func isOpen(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) bool {
	switch fam {
	case famGo:
		ty := n.ChildByFieldName("type", lang)
		return ty != nil && ty.Type(lang) == "interface_type"
	case famJS:
		return t == "interface_declaration" || t == "type_alias_declaration"
	case famPython:
		for _, s := range supers(fam, n, t, lang, src) {
			if s.name == "Protocol" {
				return true // structural: any class with the methods
			}
		}
	}
	return false
}

// supers returns the supertypes of the type declaration n whose methods
// its values have: the types a Go struct embeds, or the class a
// TypeScript class extends.
func supers(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) []call {
	var out []call
	switch fam {
	case famGo:
		ty := n.ChildByFieldName("type", lang)
		if ty == nil || ty.Type(lang) != "struct_type" {
			return nil
		}
		for _, fd := range structFields(ty, lang) {
			named := false
			for j := 0; j < fd.ChildCount(); j++ {
				named = named || fd.FieldNameForChild(j, lang) == "name"
			}
			if types := typeRefs(fam, fd.ChildByFieldName("type", lang), lang, src); !named && len(types) > 0 {
				out = append(out, types[len(types)-1])
			}
		}
	case famPython:
		if t == "class_definition" {
			return signature(fam, n, t, lang, src) // the superclasses
		}
	case famJS:
		if t != "class_declaration" && t != "abstract_class_declaration" {
			return nil
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			if h := n.NamedChild(i); h.Type(lang) == "class_heritage" {
				for _, ec := range descendants(h, lang, "extends_clause") {
					if v := ec.ChildByFieldName("value", lang); v != nil && v.Type(lang) == "identifier" {
						out = append(out, call{name: v.Text(src), kind: refType})
					} else {
						out = append(out, firstRef(typeRefs(fam, ec, lang, src))...)
					}
				}
			}
		}
	}
	return out
}
