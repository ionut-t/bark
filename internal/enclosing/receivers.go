package enclosing

import (
	"go/build/constraint"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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

// Scopes: a name in a function is a parameter or a local, declared by any
// of the forms each language has, or it is from outside the function. Each
// declaration belongs to one scope, a function's or a block's, and is
// visible in it from where it starts, nested scopes included unless they
// declare the name again. A declaration whose type can't be told (a range
// variable, an untyped parameter) still hides the outer name: the receiver
// is unknown. Declarations at the top of a file aren't recorded: anything
// may change them.

// pos is a line and a column, both from 1. A column of 0 takes in its whole
// line.
type pos struct{ line, col int }

// atOrBefore reports whether line l1, column c1 is at or before line l2,
// column c2. An unknown column (0) takes in its whole line.
func atOrBefore(l1, c1, l2, c2 int) bool {
	return l1 < l2 || (l1 == l2 && (c1 == 0 || c2 == 0 || c1 <= c2))
}

func (p pos) atOrBefore(q pos) bool { return atOrBefore(p.line, p.col, q.line, q.col) }

func startPos(n *node) pos {
	return pos{int(n.StartPoint().Row) + 1, int(n.StartPoint().Column) + 1}
}

// endPos returns the position of n's last character. EndPoint is just past
// it: as a column from 1, the column of that character.
func endPos(n *node) pos {
	end := n.EndPoint()
	if end.Column == 0 {
		return pos{int(end.Row), 0} // n ends a line: all of it
	}
	return pos{int(end.Row) + 1, int(end.Column)}
}

// scope is a scope's extent, start and end included.
type scope struct{ start, end pos }

func scopeOf(n *node) scope { return scope{startPos(n), endPos(n)} }

func (s scope) contains(p pos) bool { return s.start.atOrBefore(p) && p.atOrBefore(s.end) }

// inside reports whether s is nested in o: it starts later, or at the same
// place and ends earlier.
func (s scope) inside(o scope) bool {
	if s.start != o.start {
		return o.start.atOrBefore(s.start)
	}
	return s.end != o.end && s.end.atOrBefore(o.end)
}

// binding is a declaration of a name in a function: the scope it belongs
// to, where it becomes visible, and the types its value may have, none when
// they can't be told. A type of kind refCall stands for the result of
// calling that function. annotated reports whether a TypeScript variable
// has a declared type, which assigning to it can't change.
type binding struct {
	name      string
	scope     scope
	from      pos
	types     []call
	annotated bool
	// fromValue reports whether a TypeScript variable's class was read
	// from its value (new Store()), whose name a parameter or local may
	// shadow, unlike an annotation's.
	fromValue bool
	// at is where the declaration starts, and result which of a function's
	// results a refCall type is: b in a, b := f().
	at     pos
	result int
	// imported is the module and name a TypeScript local destructured
	// from a dynamic import binds: const { a } = await import('m').
	imported *tsImport
	// pyImported is what a Python function's import binds the local to:
	// from m import a, inside the function.
	pyImported *pyImport
	// pyDotted reports a Python function's import a.b, which binds a:
	// the file's imports tell what a.b names.
	pyDotted bool
	// pyDel reports a Python del, which unbinds the name: no other value.
	pyDel bool
	// goNew reports a Go value new(T) gives, whose types are T's if new
	// is the builtin, and T a type.
	goNew bool
}

// funcScopes are the nodes whose parameters and function-scoped variables
// (a TypeScript var, any Python local) belong to them, by family.
var funcScopes = map[string]map[string]bool{
	famGo: set("function_declaration", "method_declaration", "func_literal"),
	famJS: set("function_declaration", "function_expression", "function", "arrow_function", "method_definition",
		"generator_function_declaration", "generator_function"),
	famPython: set("function_definition", "lambda"),
}

// blockScopes are the other nodes whose end ends a variable declared in
// them: Go and TypeScript blocks, and the statements whose headers declare
// variables.
var blockScopes = map[string]map[string]bool{
	famGo: set("block", "if_statement", "for_statement", "expression_switch_statement", "type_switch_statement",
		"select_statement", "expression_case", "type_case", "default_case", "communication_case"),
	famJS: set("statement_block", "for_statement", "for_in_statement", "switch_body", "catch_clause", "class_body"),
}

// enclosingScope returns the scope a name n declares belongs to: the
// innermost function around n, or block when blocks scope it. It reports
// false at the top of a file, and in a Python class body, whose names a
// method doesn't see.
func (f *parsedFile) enclosingScope(n *node, block bool, lang *gotreesitter.Language) (*node, bool) {
	fam := f.spec.family
	for p := f.parent(n); p != nil; p = f.parent(p) {
		t := p.Type(lang)
		switch {
		case funcScopes[fam][t], block && blockScopes[fam][t]:
			return p, true
		case t == "class_definition":
			return nil, false
		}
	}
	return nil, false
}

// parent returns n's parent.
func (f *parsedFile) parent(n *node) *node {
	if p, ok := f.parents[n]; ok {
		return p
	}
	return n.Parent()
}

// declare records the binding of name, declared at n, in the scope around
// n. Visible from n's end, or from the scope's start when hoisted (a
// parameter, a TypeScript var or function, a Python local).
func (f *parsedFile) declare(n *node, name string, types []call, block, hoisted bool, lang *gotreesitter.Language) *binding {
	return f.declareTyped(n, name, types, false, block, hoisted, lang)
}

// declareTyped is declare for a TypeScript variable that may be annotated.
func (f *parsedFile) declareTyped(n *node, name string, types []call, annotated, block, hoisted bool, lang *gotreesitter.Language) *binding {
	sc, ok := f.enclosingScope(n, block, lang)
	if !ok {
		return nil // a file-level name
	}
	b := f.declareIn(sc, n, name, types, hoisted)
	if b != nil {
		b.annotated = annotated
	}
	return b
}

// declareIn records the binding of name, declared at n, in the scope sc.
// It returns the binding, to complete before the next is recorded, or nil
// if it records none.
func (f *parsedFile) declareIn(sc, n *node, name string, types []call, hoisted bool) *binding {
	if name == "" || name == "_" {
		return nil
	}
	b := binding{name: name, scope: scopeOf(sc), from: endPos(n), types: types, at: startPos(n)}
	if hoisted {
		b.from = b.scope.start
	}
	if f.bindings == nil {
		f.bindings = map[string][]binding{}
	}
	f.bindings[name] = append(f.bindings[name], b)
	bs := f.bindings[name]
	return &bs[len(bs)-1]
}

// nearest returns the binding name has at p, and how many bindings of
// its scope are visible there.
func (f *parsedFile) nearest(name string, p pos) (binding, int) {
	var best binding
	n := 0
	for _, b := range f.bindings[name] {
		switch {
		case !b.scope.contains(p) || !b.from.atOrBefore(p):
		case n == 0 || b.scope.inside(best.scope):
			best, n = b, 1
		case b.scope == best.scope:
			n++
			if best.from.atOrBefore(b.from) {
				best = b // Go: the latest, a := redeclaring it
			}
		}
	}
	return best, n
}

// lookup returns the binding name has at p, if a function declares it.
// Its types are none when they can't be told: a Python local bound more
// than once, or a TypeScript variable declared more than once or, without
// a declared type, assigned again.
func (f *parsedFile) lookup(name string, p pos) (binding, bool) {
	b, n := f.nearest(name, p)
	if n == 0 {
		return binding{}, false
	}
	switch f.spec.family {
	case famPython:
		if n > 1 {
			b.types = nil
		}
	case famJS:
		if n > 1 || (!b.annotated && slices.ContainsFunc(f.assigns[name], func(at pos) bool {
			o, k := f.nearest(name, at)
			return k > 0 && o.scope == b.scope
		})) {
			b.types = nil
		}
	}
	return b, true
}

// thisScope is where TypeScript's this is a value of class, or of no class
// known ("").
type thisScope struct {
	scope
	class string
}

// thisClass returns the class this is a value of at p: in a class's body,
// unless a function other than an arrow function, or an object's method,
// is between.
func (f *parsedFile) thisClass(p pos) (string, bool) {
	var best thisScope
	found := false
	for _, s := range f.thisScopes {
		if s.contains(p) && (!found || s.inside(best.scope)) {
			best, found = s, true
		}
	}
	return best.class, found && best.class != ""
}

// readBindings records the names the node n, of type t, declares in a
// function, and the TypeScript variables it assigns to.
func readBindings(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	fam := f.spec.family
	if funcScopes[fam][t] {
		readParams(f, n, t, lang, src)
	}
	switch fam {
	case famGo:
		readGoBindings(f, n, t, lang, src)
	case famJS:
		readTSBindings(f, n, t, lang, src)
	case famPython:
		readPyBindings(f, n, t, lang, src)
	}
}

// hasToken reports whether n has an unnamed child of type tok, such as :=.
func hasToken(n *node, tok string, lang *gotreesitter.Language) bool {
	for i := 0; i < n.ChildCount(); i++ {
		if c := n.Child(i); !c.IsNamed() && c.Type(lang) == tok {
			return true
		}
	}
	return false
}

// identifiers returns the identifiers n is or holds: the names a tuple of
// targets binds. Attributes and subscripts bind none.
func identifiers(n *node, lang *gotreesitter.Language, src []byte) []string {
	if n == nil {
		return nil
	}
	switch n.Type(lang) {
	case "identifier":
		return []string{n.Text(src)}
	case "attribute", "subscript", "selector_expression", "index_expression", "member_expression", "subscript_expression":
		return nil
	}
	var out []string
	for _, c := range namedChildren(n) {
		out = append(out, identifiers(c, lang, src)...)
	}
	return out
}

func readGoBindings(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	var names, values []*node
	var declared []call
	typed := false
	switch t {
	case "short_var_declaration":
		names = namedChildren(n.ChildByFieldName("left", lang))
		values = namedChildren(n.ChildByFieldName("right", lang))
	case "var_spec":
		for i := 0; i < n.ChildCount(); i++ {
			if n.FieldNameForChild(i, lang) == "name" {
				names = append(names, n.Child(i))
			}
		}
		if ty := n.ChildByFieldName("type", lang); ty != nil {
			// The written type, even one that can't be told: var s
			// interface{ Load() } = &Store{} may hold another type.
			typed = true
			declared = classesOf(famGo, ty, lang, src)
		}
		values = namedChildren(n.ChildByFieldName("value", lang))
	case "const_spec":
		for i := 0; i < n.ChildCount(); i++ {
			if n.FieldNameForChild(i, lang) == "name" {
				f.declare(n, n.Child(i).Text(src), nil, true, false, lang)
			}
		}
		return
	case "range_clause", "receive_statement": // for _, s := range xs; case s := <-ch
		if hasToken(n, ":=", lang) {
			for _, name := range identifiers(n.ChildByFieldName("left", lang), lang, src) {
				f.declare(n, name, nil, true, false, lang)
			}
		}
		return
	case "type_switch_statement": // switch s := v.(type)
		if alias := n.ChildByFieldName("alias", lang); alias != nil {
			from := n.ChildByFieldName("value", lang)
			if from == nil {
				from = alias
			}
			for _, name := range identifiers(alias, lang, src) {
				f.declareIn(n, from, name, nil, false)
			}
		}
		return
	default:
		return
	}
	_, inFunc := f.enclosingScope(n, true, lang)
	top := !inFunc
	for i, name := range names {
		if name.Type(lang) != "identifier" {
			continue
		}

		types, result, isNew := declared, 0, false
		if !typed {
			switch {
			case len(values) == len(names):
				if types, isNew = goNewTypes(values[i], lang, src); !isNew {
					types = valueTypes(values[i], lang, src)
				}
			case len(values) == 1 && values[0].Type(lang) == "type_assertion_expression":
				if i == 0 { // t, ok := x.(T)
					types = valueTypes(values[0], lang, src)
				}
			case len(values) == 1: // a, b := f()
				types, result = valueTypes(values[0], lang, src), i
			}
		}

		if t == "var_spec" && top {
			// A package-level var: any file of the package may use it.
			if f.goVars == nil {
				f.goVars = map[string][]binding{}
			}

			f.goVars[name.Text(src)] = append(f.goVars[name.Text(src)], binding{name: name.Text(src), types: types, result: result, at: startPos(n), goNew: isNew})
			continue
		}

		if b := f.declare(n, name.Text(src), types, true, false, lang); b != nil {
			b.result, b.goNew = result, isNew
		}
	}
}

func readTSBindings(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	switch t {
	case "variable_declarator":
		p := n.Parent()
		if p == nil || (p.Type(lang) != "lexical_declaration" && p.Type(lang) != "variable_declaration") {
			return
		}
		block := p.Type(lang) == "lexical_declaration" // let, const; a var is its function's
		name := n.ChildByFieldName("name", lang)
		if name == nil {
			return
		}
		if name.Type(lang) != "identifier" { // const { a, b } = deps
			mod, dynamic := dynamicImport(n.ChildByFieldName("value", lang), lang, src)
			imported := map[string]string{}
			if dynamic && name.Type(lang) == "object_pattern" {
				imported = importedNames(name, lang, src)
			}
			for _, id := range boundNames(name, lang, src) {
				if b := f.declare(n, id, nil, block, !block, lang); b != nil && imported[id] != "" {
					b.imported = &tsImport{mod, imported[id]}
				}
			}
			return
		}
		ann := n.ChildByFieldName("type", lang)
		types := classesOf(famJS, ann, lang, src)
		fromValue := false
		// An annotation says what the value may be: let s: Store | any =
		// new Store() may become anything.
		if v := n.ChildByFieldName("value", lang); ann == nil && v != nil {
			if types = tsValueClass(v, lang, src); types == nil {
				types = valueTypes(v, lang, src)
			} else {
				fromValue = true
			}
		}
		if b := f.declareTyped(n, name.Text(src), types, ann != nil, block, !block, lang); b != nil {
			b.fromValue = fromValue
		}
	case "for_in_statement": // for (const s of xs), for (s of xs)
		left := n.ChildByFieldName("left", lang)
		names := boundNames(left, lang, src)
		switch {
		case hasToken(n, "const", lang), hasToken(n, "let", lang):
			for _, id := range names {
				f.declareIn(n, left, id, nil, false)
			}
		case hasToken(n, "var", lang):
			for _, id := range names {
				f.declare(n, id, nil, false, true, lang)
			}
		default:
			f.assign(names, n)
		}
	case "catch_clause":
		for _, id := range boundNames(n.ChildByFieldName("parameter", lang), lang, src) {
			f.declareIn(n, n, id, nil, true)
		}
	case "function_declaration", "generator_function_declaration":
		// Hoisted to the start of its block. One in a block of a function
		// may also set a variable of the function, outside strict code
		// (Annex B.3.3), whose rules Bark doesn't model: that variable
		// becomes unknown.
		if name := n.ChildByFieldName("name", lang); name != nil {
			f.declare(n, name.Text(src), nil, true, true, lang)
			blockSc, _ := f.enclosingScope(n, true, lang)
			if fnSc, ok := f.enclosingScope(n, false, lang); ok && blockSc != fnSc && f.parent(blockSc) != fnSc {
				f.declare(n, name.Text(src), nil, false, true, lang)
			}
		}
	case "class_declaration":
		if name := n.ChildByFieldName("name", lang); name != nil {
			f.declare(n, name.Text(src), nil, true, false, lang)
		}
	case "assignment_expression", "augmented_assignment_expression":
		f.assign(boundNames(n.ChildByFieldName("left", lang), lang, src), n)
	}
	// this: a class's in its body, unless a function other than an arrow
	// function is between.
	switch t {
	case "class_declaration", "abstract_class_declaration", "class":
		if body := n.ChildByFieldName("body", lang); body != nil {
			cls := ""
			if name := n.ChildByFieldName("name", lang); name != nil {
				cls = name.Text(src)
			}
			f.thisScopes = append(f.thisScopes, thisScope{scopeOf(body), cls})
		}
	case "function_declaration", "function_expression", "function", "generator_function_declaration", "generator_function":
		f.thisScopes = append(f.thisScopes, thisScope{scopeOf(n), ""})
	case "method_definition":
		if p := n.Parent(); p == nil || p.Type(lang) != "class_body" {
			f.thisScopes = append(f.thisScopes, thisScope{scopeOf(n), ""}) // an object's method
		}
	}
}

// dynamicImport returns the module a TypeScript value imports dynamically,
// import('m') or await import('m'), and whether it is one.
func dynamicImport(v *node, lang *gotreesitter.Language, src []byte) (string, bool) {
	// namedChildren: a comment is an extra named child, as in
	// await /* lazy */ import(/* webpackChunkName: "v" */ './version').
	if cs := namedChildren(v); v != nil && v.Type(lang) == "await_expression" && len(cs) > 0 {
		v = cs[0]
	}

	if cs := namedChildren(v); v == nil || v.Type(lang) != "call_expression" || len(cs) == 0 || cs[0].Type(lang) != "import" {
		return "", false
	}

	args := namedChildren(v.ChildByFieldName("arguments", lang))
	if len(args) != 1 || args[0].Type(lang) != "string" {
		return "", false // import(name): a module that can't be told
	}

	return strings.Trim(args[0].Text(src), "'\""), true
}

// importedNames maps the locals an object pattern's top-level properties
// bind to the properties they read: a and c for { a, b: c, d = 1 } read
// a and b, d reads d.
func importedNames(pat *node, lang *gotreesitter.Language, src []byte) map[string]string {
	out := map[string]string{}
	for _, c := range namedChildren(pat) {
		if c.Type(lang) == "object_assignment_pattern" {
			c = c.ChildByFieldName("left", lang)
		}
		switch {
		case c == nil:
		case c.Type(lang) == "shorthand_property_identifier_pattern":
			out[c.Text(src)] = c.Text(src)
		case c.Type(lang) == "pair_pattern":
			k, v := c.ChildByFieldName("key", lang), c.ChildByFieldName("value", lang)
			if k != nil && k.Type(lang) == "property_identifier" && v != nil && v.Type(lang) == "identifier" {
				out[v.Text(src)] = k.Text(src)
			}
		}
	}
	return out
}

// assign records that the TypeScript names are assigned to at n.
func (f *parsedFile) assign(names []string, n *node) {
	for _, name := range names {
		if f.assigns == nil {
			f.assigns = map[string][]pos{}
		}
		f.assigns[name] = append(f.assigns[name], startPos(n))
	}
}

// pyComprehensions are the Python nodes whose for clauses' variables are
// their own.
var pyComprehensions = set("list_comprehension", "set_comprehension", "dictionary_comprehension", "generator_expression")

func readPyBindings(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	// A module-level binding: recorded apart, as a variable of the module
	// (pyModuleVar). Any other binding of the name there makes it two.
	moduleVar := func(name string, types []call) {
		if name == "" || name == "_" || !f.pyTopLevel(n, lang) {
			return
		}

		if f.pyVars == nil {
			f.pyVars = map[string][]binding{}
		}

		f.pyVars[name] = append(f.pyVars[name], binding{name: name, types: types, at: startPos(n)})
	}

	untyped := func(names ...string) {
		for _, name := range names {
			f.declare(n, name, nil, false, true, lang)
			moduleVar(name, nil)
		}
	}

	switch t {
	case "assignment": // x = Store(), x: Store = ..., a, b = ...
		left := n.ChildByFieldName("left", lang)
		if left != nil && left.Type(lang) == "identifier" {
			types := pyValueClass(n, lang, src)
			f.declare(n, left.Text(src), types, false, true, lang)
			moduleVar(left.Text(src), types)
		} else {
			untyped(identifiers(left, lang, src)...)
		}
	case "delete_statement": // del x unbinds x: a write
		for _, name := range identifiers(n, lang, src) {
			if b := f.declare(n, name, nil, false, true, lang); b != nil {
				b.pyDel = true
			}
			moduleVar(name, nil)
		}
	case "augmented_assignment", "for_statement":
		untyped(identifiers(n.ChildByFieldName("left", lang), lang, src)...)
	case "for_in_clause": // [x for x in xs]: the comprehension's own
		if p := n.Parent(); p != nil && pyComprehensions[p.Type(lang)] {
			for _, name := range identifiers(n.ChildByFieldName("left", lang), lang, src) {
				f.declareIn(p, n, name, nil, true)
			}
		}
	case "as_pattern": // with ... as x, except E as x, case ... as x
		untyped(identifiers(n.ChildByFieldName("alias", lang), lang, src)...)
	case "named_expression": // (x := ...)
		if name := n.ChildByFieldName("name", lang); name != nil {
			untyped(name.Text(src))
		}
	case "function_definition", "class_definition":
		if name := n.ChildByFieldName("name", lang); name != nil {
			untyped(name.Text(src))
		}
	case "global_statement", "nonlocal_statement":
		names := identifiers(n, lang, src)
		untyped(names...)

		if sc, ok := f.enclosingScope(n, false, lang); ok {
			for _, name := range names {
				if t == "global_statement" {
					f.globals = appendTo(f.globals, name, scopeOf(sc))
				} else {
					f.nonlocals = appendTo(f.nonlocals, name, directive{scopeOf(sc), startPos(n)})
				}
			}
		}
	case "import_statement", "import_from_statement":
		pyImports(n, lang, src, func(local string, imp pyImport) {
			first, _, dotted := strings.Cut(local, ".")
			if b := f.pyPackageBinding(n, first, lang); b != nil && (dotted || imp == pyImport{module: first}) {
				// import a, import a.b: the same package a, bound once.
				if !dotted {
					b.pyImported, b.pyDotted = &imp, false
				}
				return
			}
			if dotted {
				if b := f.declare(n, first, nil, false, true, lang); b != nil {
					b.pyDotted = true // import a.b binds a, not what a.b names
				}
			} else if b := f.declare(n, local, nil, false, true, lang); b != nil {
				b.pyImported = &imp
			}
		}, func(string) {})
	}
}

// pyPackageBinding returns the binding of the package name a Python
// function's import a or import a.b at n has already made in that
// function, if any.
func (f *parsedFile) pyPackageBinding(n *node, name string, lang *gotreesitter.Language) *binding {
	sc, ok := f.enclosingScope(n, false, lang)
	if !ok {
		return nil
	}
	s := scopeOf(sc)
	bs := f.bindings[name]
	for i := range bs {
		if b := &bs[i]; b.scope == s && (b.pyDotted || (b.pyImported != nil && *b.pyImported == pyImport{module: name})) {
			return b
		}
	}
	return nil
}

// readParams records the parameters of the function n, of type t: typed by
// their annotations; a Python method's first, self or cls, by its class.
func readParams(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	fam := f.spec.family
	add := func(p *node, name string, types []call, annotated bool) {
		if b := f.declareIn(n, p, name, types, true); b != nil {
			b.annotated = annotated
		}
	}
	switch fam {
	case famGo:
		for _, field := range []string{"receiver", "parameters", "result"} {
			ps := n.ChildByFieldName(field, lang)
			if ps == nil || ps.Type(lang) != "parameter_list" {
				continue
			}
			for _, p := range namedChildren(ps) {
				types := classesOf(famGo, p.ChildByFieldName("type", lang), lang, src)
				for i := 0; i < p.ChildCount(); i++ {
					if p.FieldNameForChild(i, lang) == "name" {
						add(p, p.Child(i).Text(src), types, true)
					}
				}
			}
		}
	case famJS:
		if p := n.ChildByFieldName("parameter", lang); p != nil { // x => ...
			add(p, p.Text(src), nil, false)
		}
		for _, p := range namedChildren(n.ChildByFieldName("parameters", lang)) {
			pat, ty := p.ChildByFieldName("pattern", lang), p.ChildByFieldName("type", lang)
			if pat == nil {
				pat = p // JavaScript: function f(a), f({ a }), f(a = 1)
			}
			if pat.Type(lang) == "identifier" && ty != nil {
				add(p, pat.Text(src), classesOf(famJS, ty, lang, src), true)
				continue
			}
			for _, name := range boundNames(pat, lang, src) {
				add(p, name, nil, false)
			}
		}
	case famPython:
		self, static := pyMethodClass(n, t, lang, src)
		for i, p := range namedChildren(n.ChildByFieldName("parameters", lang)) {
			var name *node
			switch p.Type(lang) {
			case "identifier":
				name = p
			case "default_parameter", "typed_default_parameter":
				name = p.ChildByFieldName("name", lang)
			case "typed_parameter", "list_splat_pattern", "dictionary_splat_pattern":
				if p.NamedChildCount() > 0 {
					name = p.NamedChild(0)
				}
			}
			if name == nil || name.Type(lang) != "identifier" {
				continue
			}
			types := classesOf(famPython, p.ChildByFieldName("type", lang), lang, src)
			if i == 0 && self != "" && !static && types == nil {
				types = []call{{name: self, kind: refType}} // self, cls
			}
			add(p, name.Text(src), types, true)
		}
	}
}

// pyMethodClass returns the class a Python function n is a method of,
// directly in its body, and whether it is a static method.
func pyMethodClass(n *node, t string, lang *gotreesitter.Language, src []byte) (string, bool) {
	if t != "function_definition" {
		return "", false
	}
	static := false
	p := n.Parent()
	if p != nil && p.Type(lang) == "decorated_definition" {
		for _, d := range namedChildren(p) {
			static = static || (d.Type(lang) == "decorator" && strings.TrimSpace(strings.TrimPrefix(d.Text(src), "@")) == "staticmethod")
		}
		p = p.Parent()
	}
	if p == nil || p.Type(lang) != "block" {
		return "", false
	}
	cls := p.Parent()
	if cls == nil || cls.Type(lang) != "class_definition" {
		return "", false
	}
	if name := cls.ChildByFieldName("name", lang); name != nil {
		return name.Text(src), static
	}
	return "", false
}

// valueTypes returns the types a Go expression's value may have, when its
// form says: a composite literal (T{}, &T{}), a type assertion (x.(T)) or
// the result of a call.
func valueTypes(v *node, lang *gotreesitter.Language, src []byte) []call {
	if v.Type(lang) == "unary_expression" {
		if op := v.ChildByFieldName("operand", lang); op != nil && op.Type(lang) == "composite_literal" {
			v = op
		}
	}
	switch v.Type(lang) {
	case "composite_literal", "type_assertion_expression": // T{}, x.(T)
		return classesOf(famGo, v.ChildByFieldName("type", lang), lang, src)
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

// goNewTypes returns the types of the value of v, a Go expression, when it
// is new(T): T's, a *T having T's methods. None, unknown, for new(*T) or an
// expression. It reports whether v is a call of new; bindingTypes tells
// whether that is the builtin.
func goNewTypes(v *node, lang *gotreesitter.Language, src []byte) ([]call, bool) {
	if v.Type(lang) != "call_expression" {
		return nil, false
	}

	fn := v.ChildByFieldName("function", lang)
	if fn == nil || fn.Type(lang) != "identifier" || fn.Text(src) != "new" {
		return nil, false
	}

	args := namedChildren(v.ChildByFieldName("arguments", lang))
	if len(args) != 1 || args[0].Type(lang) == "pointer_type" {
		return nil, true
	}

	return classesOf(famGo, args[0], lang, src), true
}

// namedChildren returns n's named children, comments left out: they would
// take a variable's, result's or parameter's place.
func namedChildren(n *node) []*node {
	var out []*node
	for i := 0; n != nil && i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); !c.IsExtra() {
			out = append(out, c)
		}
	}
	return out
}

// receiverRe matches a receiver expression worth typing: a name, or a
// chain of field reads on one (m.list.items, this._store, this.items$).
var receiverRe = regexp.MustCompile(`^` + identPat + `(\.` + identPat + `)*$`)

// goLiteralRe matches a Go composite literal used as a receiver, its type
// maybe qualified by a package: in parentheses, maybe addressed
// ((&Store{}), (pkg.T{k: v})), or bare (Store{}). A generic type
// (T[int]{}) isn't matched: its type stays unknown.
// goAssertionRe matches a Go type assertion used as a receiver, its type
// maybe a pointer and qualified by a package: m.(model), x.(*pkg.T). A
// generic type isn't matched.
var goAssertionRe = regexp.MustCompile(`^` + identPat + `(?:\.` + identPat + `)*\.\(\s*\*?\s*(?:(` + identPat + `)\.)?(` + identPat + `)\s*\)$`)

// pyImportedName returns the name c calls as its module declares it:
// StreamProcessor for SP() after from m import StreamProcessor as SP.
func (f *parsedFile) pyImportedName(c call) string {
	if c.qualifier == "" {
		if imp, ok := f.py.imported(c.name); ok && imp.name != "" {
			return imp.name
		}
	}

	return c.name
}

// pyClassName reports whether name is spelled as PEP 8 names classes,
// in CapWords (StreamProcessor, not a CONSTANT or a function): calling
// a library's class makes an instance of it, while a library function
// may return a value it was given (dataclasses.replace(store)).
func pyClassName(name string) bool {
	first, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(first) && strings.ContainsFunc(name, unicode.IsLower)
}

// pyModuleVar returns the module-level variable name of the Python file
// f, bound once at the top of the file and nowhere else: no function
// declares it global, and it isn't imported.
func (f *parsedFile) pyModuleVar(name string) (binding, bool) {
	if f.py == nil || len(f.pyVars[name]) != 1 || len(f.globals[name]) > 0 {
		return binding{}, false
	}
	if _, imported := f.py.imports[name]; imported {
		return binding{}, false
	}
	return f.pyVars[name][0], true
}

// pyTopLevel reports whether n is at the top of a Python module: in no
// function or class body.
func (f *parsedFile) pyTopLevel(n *node, lang *gotreesitter.Language) bool {
	for p := f.parent(n); p != nil; p = f.parent(p) {
		if t := p.Type(lang); funcScopes[famPython][t] || t == "class_definition" {
			return false
		}
	}
	return true
}

// goBareCallRe matches a Go receiver that starts with a package's
// function called with no arguments, and no type arguments, maybe with
// more after it (pkg.New().With("a")): the rest is m[3].
var goBareCallRe = regexp.MustCompile(`^(` + identPat + `)\.(` + identPat + `)\(\s*\)((?:\..*)?)$`)

var goLiteralRe = regexp.MustCompile(`^\(\s*&?\s*(?:(` + identPat + `)\.)?(` + identPat + `)\s*\{[\s\S]*\}\s*\)$|^(?:(` + identPat + `)\.)?(` + identPat + `)\s*\{[\s\S]*\}$`)

// receiver is what a method call's receiver may be.
type receiver struct {
	// known reports whether the types could be told at all.
	known bool
	// outside reports whether some type comes from outside the
	// repository, and open whether one of the repository types is an
	// interface.
	outside, open bool
	// chains are, for each repository type it may have, the type and its
	// supertypes (see withSupers).
	chains []chain
}

// chain is a type and its supertypes by depth, nearest first: Cache, then
// the Store it embeds. The nearest that declares a method is the one
// called.
type chain struct {
	levels [][]decl
	// openAt is the depth of the nearest open supertype (a Go struct
	// embedding an interface), -1 for none: a method no nearer type
	// declares may be any type's.
	openAt int
	// partial reports whether a supertype may have methods that couldn't
	// be told (one not found, a mixin, an abstract class): a method none
	// declares may still be the repository's.
	partial bool
	// noHidingAt is the depth from which a nearer method no longer hides
	// farther ones, as far as can be told, -1 for none: past a Python
	// class with more than one base, whose lookup order isn't followed,
	// or at a type name with more than one declaration. A class comes
	// before its bases in any lookup order: a method nearer than that
	// depth still hides the rest.
	noHidingAt int
}

// onlyOutside reports whether the receiver is known to have only types
// from outside the repository: no method of the repository can be called
// on it.
func (rc receiver) onlyOutside() bool {
	return rc.known && rc.outside && len(rc.chains) == 0
}

// reachable returns the candidates for a method call, cands, that the
// receiver's types can reach: for each type, the method its nearest type
// declares. It returns them all when that can't be told: the receiver is
// unknown or open, or a type's nearest declaration of the name is a member
// that isn't a candidate (a field, which may hold any function, or an
// interface's method), one holds accepts when holds isn't nil; one it
// rejects is the name's declaration, which no candidate is. A type whose
// nearest declarations of the name are only signatures (an abstract
// class's, when holds is nil) reaches the candidates of its subtypes, as
// far as sub tells. None, when the method is a type's from outside the
// repository.
func (rc *receiver) reachable(cands []decl, name string, holds func(o decl) bool, sub func(m, o decl) bool) []decl {
	if rc == nil || !rc.known || rc.open {
		return cands
	}
	chosen := map[int]bool{}
	for _, ch := range rc.chains {
		found := false
		for depth, level := range ch.levels {
			hit := false
			for i, d := range cands {
				if !d.isType && slices.ContainsFunc(level, func(o decl) bool { return o.declares(d) }) {
					chosen[i], hit = true, true
				}
			}

			// A type declaring the name only as signatures reaches its
			// subtypes' methods, beside another type of the level that
			// declares a candidate (a type name with two declarations).
			sigs := slices.DeleteFunc(slices.Clone(level), func(o decl) bool { return !onlySignatures(o.members[name]) })
			if holds == nil && depth != ch.openAt && len(sigs) > 0 {
				for i, d := range cands {
					if !d.isType && slices.ContainsFunc(sigs, func(o decl) bool { return sub(d, o) }) {
						chosen[i] = true
					}
				}
			}

			switch {
			case hit:
				found = true
			case holds == nil && depth != ch.openAt && len(sigs) > 0 && !slices.ContainsFunc(level, func(o decl) bool {
				return len(o.members[name]) > 0 && !onlySignatures(o.members[name])
			}):
				found = true
			case depth == ch.openAt || slices.ContainsFunc(level, func(o decl) bool {
				return len(o.members[name]) > 0 && (holds == nil || holds(o))
			}):

				return cands // an interface's method, or a field
			case holds != nil && slices.ContainsFunc(level, func(o decl) bool { return len(o.members[name]) > 0 }):
				// Members that can't hold the function declare the name: a
				// type the chain can't tell (an abstract class's subclass)
				// may only implement them.
				found = true
			}

			if found && (ch.noHidingAt < 0 || depth < ch.noHidingAt) {
				break
			}
		}
		if !found && ch.partial {
			return cands
		}
	}
	var out []decl
	for i, d := range cands {
		if chosen[i] {
			out = append(out, d)
		}
	}
	return out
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
		imp, ok := f.pyImportAt(q, pos{line, c.col})
		if !ok {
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

// shadows reports whether a function around line, column col declares
// name there: a parameter, the Go receiver or a local, of any form. A
// Python function's lone import of the name is an import, not a value.
func (f *parsedFile) shadows(name string, line, col int) bool {
	b, n := f.nearest(name, pos{line, col})
	return n > 0 && (n > 1 || (b.pyImported == nil && !b.pyDotted))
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
	if f.py != nil {
		return !pyClassName(f.pyImportedName(c))
	}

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

// receiverOf types the receiver q of a method call on line, column col of
// f.
func (r *related) receiverOf(f *parsedFile, line, col int, q string) receiver {
	types, ok := r.receiverTypes(f, line, col, q)
	if !ok || len(types) == 0 {
		return receiver{}
	}
	rc := receiver{known: true}
	for _, t := range types {
		if t.from.spec.family == famGo && t.c.qualifier == "" && goInterfaces[t.c.name] && !t.from.declaresType(t.c.name) {
			return receiver{} // error: any type's method
		}
		if t.from.py != nil && (t.c.name == "Any" || t.c.name == "object") && t.c.qualifier != "" {
			if imp, ok := t.from.py.imported(t.c.qualifier); ok && imp.name == "" && pyAnyModules[imp.module] {
				return receiver{} // typing.Any, tp.Any: any type
			}
		}
		if r.outside(t) {
			rc.outside = true
			continue
		}
		ds := r.typeDecls(t)
		if len(ds) == 0 {
			return receiver{} // not found: can't tell
		}
		if slices.ContainsFunc(ds, func(d decl) bool { return d.isType && !d.topLevel && t.from.spec.family == famGo }) {
			// A function's own type: its methods are its embedded
			// types', which chains match by name only.
			return receiver{}
		}

		ch := r.withSupers(ds, f.path)
		// Of the first level: an alias's target is the type too.
		for _, d := range ch.levels[0] {
			rc.open = rc.open || d.open
		}

		rc.chains = append(rc.chains, ch)
	}
	return rc
}

// maxSuperDepth bounds how far up a class or embedding chain withSupers
// goes.
const maxSuperDepth = 6

// withSupers returns the chain of the types ds declare (one type, unless
// its name has more than one declaration): their repository supertypes by
// depth, as declared (TeamStore, not the alias an import gives it). from is
// the file of the call they type, if any: its aliases count even if Go
// leaves it out (see goAliasesOf).
func (r *related) withSupers(ds []decl, from string) chain {
	ch := chain{openAt: -1, noHidingAt: -1}
	noHiding := func(depth int) {
		if ch.noHidingAt < 0 {
			ch.noHidingAt = depth // depths only grow: the first is nearest
		}
	}

	if len(ds) > 1 {
		noHiding(0)
	}

	key := func(d decl) string { return d.path + ":" + strconv.Itoa(d.start) }
	visited := map[string]bool{} // by declaration: two may share a name
	for _, d := range ds {
		visited[key(d)] = true
	}

	for depth := 0; len(ds) > 0; depth++ {
		// A Go alias and its target are one type: the target's methods,
		// and the aliases', are at the depth of either.
		added := ds
		for i := 0; len(added) > 0 && i < maxSuperDepth; i++ {
			aliases, ok := r.goAliasesOf(added, from)
			targets, found := r.goAliasTargets(added)
			ch.partial = ch.partial || !ok || !found
			added = append(aliases, targets...)

			added = slices.DeleteFunc(added, func(a decl) bool { return visited[key(a)] })
			for _, a := range added {
				visited[key(a)] = true
			}

			ds = append(slices.Clip(ds), added...)
		}
		if len(added) > 0 && ch.openAt < 0 {
			// The budget spent: aliases left to follow mean a method
			// none of the level declares may be any type's.
			aliases, ok := r.goAliasesOf(added, from)
			targets, found := r.goAliasTargets(added)
			left := slices.ContainsFunc(append(aliases, targets...), func(a decl) bool { return !visited[key(a)] })
			if left || !ok || !found {
				ch.openAt = depth
			}
		}

		ch.levels = append(ch.levels, ds)
		if depth == maxSuperDepth {
			ch.partial = true
			break
		}
		var next []decl
		for _, d := range ds {
			ch.partial = ch.partial || d.incomplete
			if d.supers != nil && r.files[d.path].spec.family == famPython && len(d.supers) > 1 {
				noHiding(depth + 1)
			}

			if d.open && depth > 0 {
				if ch.openAt < 0 {
					ch.openAt = depth
				}
				continue // an interface's own supertypes add nothing
			}
			if d.goAlias {
				continue // its target is at its depth: goAliasTargets
			}
			from, supers := r.files[d.path], d.supers
			if d.goDefined {
				// type Report Base: Base's fields' methods, not Base's own.
				u, open, ok := r.goUnderlying(d)
				switch {
				case !ok:
					// An underlying type not told (past the budget, not
					// found) may be an interface: any type's methods, at
					// this depth.
					ch.partial = true
					if ch.openAt < 0 {
						ch.openAt = depth
					}
					continue
				case open:
					if ch.openAt < 0 {
						ch.openAt = depth
					}
					continue
				}
				ch.partial = ch.partial || u.incomplete
				from, supers = r.files[u.path], u.supers
			}
			for _, s := range supers {
				t := ref{s, from}
				if from == nil {
					ch.partial = true
					continue
				}
				if r.outside(t) {
					continue
				}

				sds := r.typeDecls(t)
				ch.partial = ch.partial || len(sds) == 0
				if len(sds) > 1 {
					noHiding(depth + 1)
				}

				for _, sd := range sds {
					if !visited[key(sd)] {
						visited[key(sd)] = true
						next = append(next, sd)
					}
				}
			}
		}
		ds = next
	}
	return ch
}

// goUnderlying returns the struct the Go type d, defined from another
// (type Report Base), has the fields of, through defined types and
// aliases: Base's declaration. It reports whether the type may be an
// interface instead, whose values have any type's methods (an interface,
// a generic type, a predeclared or outside one), and false when it can't
// be told.
func (r *related) goUnderlying(d decl) (decl, bool, bool) {
	for range maxSuperDepth {
		f := r.files[d.path]
		if f == nil || len(d.supers) != 1 {
			return decl{}, false, false
		}
		t := ref{d.supers[0], f}
		var ds []decl
		switch {
		case t.c.qualifier == "" && goPredeclared[t.c.name]:
			// The package's own int, which the lookup leaves out, or the
			// predeclared one.
			own, ok := r.goPackageTypes(f, t.c.name)
			switch {
			case !ok:
				return decl{}, false, false
			case len(own) > 0:
				ds = own
			case goInterfaces[t.c.name]:
				return decl{}, true, true // type MyErr error
			default:
				return decl{}, false, true // type Level int: no fields
			}
		case r.outside(t):
			// An outside package's type: an interface, maybe.
			return decl{}, true, true
		default:
			ds = r.typeDecls(t)
		}
		if len(ds) != 1 {
			return decl{}, false, false
		}
		switch d = ds[0]; {
		case d.open:
			return decl{}, true, true
		case !d.goDefined && !d.goAlias:
			return d, false, true
		}
	}
	return decl{}, false, false
}

// goAliasTargets returns the repository types the Go aliases among ts
// are of. It reports false when one couldn't be found.
func (r *related) goAliasTargets(ts []decl) ([]decl, bool) {
	var out []decl
	ok := true
	for _, a := range ts {
		f := r.files[a.path]
		if !a.goAlias || f == nil {
			continue
		}
		if len(a.supers) != 1 {
			ok = false // read by supers as incomplete
			continue
		}
		t := ref{a.supers[0], f}
		if r.outside(t) {
			continue
		}
		ds := r.typeDecls(t)
		ok = ok && len(ds) > 0
		out = append(out, ds...)
	}
	return out, ok
}

// goAliasesOf returns the aliases of the Go types ts that their packages
// declare (type Alias = Store): only those may declare methods, which are
// the target's. It reports false when they can't be told: a search cut, or
// a file that can't be read. Files Go leaves out (_draft.go) are skipped,
// except from, the file of the call: reviewed, it's read as if built.
func (r *related) goAliasesOf(ts []decl, from string) ([]decl, bool) {
	var out []decl
	ok := true
	for _, t := range ts {
		tf := r.files[t.path]
		if tf == nil || tf.spec.family != famGo || !t.topLevel {
			continue
		}

		dir := path.Dir(t.path)
		paths := r.grepDir(t.name, dir, tf.spec.globs)

		if !slices.Contains(paths, t.path) {
			ok = false // t's file holds the name: the search was cut, or failed
			continue
		}

		for _, p := range paths {
			if p != from && goIgnoredFile(p) {
				continue
			}
			f := r.file(p, false)
			if f == nil {
				ok = false
				continue
			}

			for _, d := range f.decls {
				if d.goAlias && d.topLevel && d.pkg == t.pkg && len(d.supers) == 1 && d.supers[0].qualifier == "" && d.supers[0].name == t.name {
					out = append(out, d)
				}
			}
		}
	}

	return out, ok
}

// decls returns the type declarations of a chain, every level's.
func (ch chain) decls() []decl {
	return slices.Concat(ch.levels...)
}

// receiverTypes returns the types the expression q (x, x.f, x.f.g), used
// on line, column col of f, may have: from the parameter or local it names,
// or TypeScript's this, then the fields read through it. It reports false
// when it can't tell.
func (r *related) receiverTypes(f *parsedFile, line, col int, q string) ([]ref, bool) {
	if f.spec.family == famGo {
		if m := goLiteralRe.FindStringSubmatch(q); m != nil {
			// (&Store{}).Load(): the literal names its type.
			c := call{qualifier: m[1] + m[3], name: m[2] + m[4], kind: refType}
			return []ref{{c, f}}, true
		}

		if m := goAssertionRe.FindStringSubmatch(q); m != nil {
			// m.(model).View(): the assertion names its type.
			return []ref{{call{qualifier: m[1], name: m[2], kind: refType, line: line}, f}}, true
		}

		if m := goBareCallRe.FindStringSubmatch(q); m != nil && !strings.Contains(m[3], ".(") && !f.shadows(m[1], line, col) {
			// klog.NewKlogr().WithName("x"): a function outside the
			// repository given nothing returns no repository type, and
			// nor does a method of what it returns.
			c := call{qualifier: m[1], name: m[2], kind: refCall}
			if _, pkg := f.imports[m[1]]; pkg && r.outside(ref{c, f}) {
				return []ref{{call{qualifier: m[1], name: m[2], kind: refType}, f}}, true
			}
		}
	}

	if (f.spec.family != famGo && f.spec.family != famJS && f.spec.family != famPython) || !receiverRe.MatchString(q) {
		return nil, false
	}
	parts := strings.Split(q, ".")
	var cur []ref
	if f.spec.family == famJS && parts[0] == "this" {
		// In a method, or in a field's initialiser (an NgRx effect).
		if cls, ok := f.thisClass(pos{line, col}); ok {
			cur = []ref{{call{name: cls, kind: refType}, f}}
		}
	} else if b, ok := f.lookup(parts[0], pos{line, col}); ok {
		cur = r.bindingTypes(b, f)
	} else if b, bf, ok := r.goPackageVar(f, parts[0]); ok {
		cur = r.bindingTypes(b, bf)
	} else if b, ok := f.pyModuleVar(parts[0]); ok {
		cur = r.bindingTypes(b, f)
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

// goPackageVar returns the package-level var name names in the Go file f,
// and the file declaring it: f, or another file of its package (its test
// files only when f is one). It reports false for an import's name, or
// when the package declares no such var, or more than one.
func (r *related) goPackageVar(f *parsedFile, name string) (binding, *parsedFile, bool) {
	if f.spec.family != famGo {
		return binding{}, nil, false
	}

	if _, pkg := f.imports[name]; pkg || slices.Contains(f.dotImports, name) {
		return binding{}, nil, false
	}

	if bs := f.goVars[name]; len(bs) > 0 {
		return bs[0], f, len(bs) == 1
	}

	if !isName(name) {
		return binding{}, nil, false
	}

	dir, test := path.Dir(f.path), isTestFile(f.path)
	var found []binding
	var in *parsedFile
	for _, p := range r.grep(name, f.spec.globs) {
		if p == f.path || path.Dir(p) != dir || (isTestFile(p) && !test) {
			continue
		}

		o := r.file(p, false)
		if o == nil || o.pkg != f.pkg {
			continue
		}

		if bs := o.goVars[name]; len(bs) > 0 {
			found, in = append(found, bs...), o
		}
	}

	if len(found) != 1 {
		return binding{}, nil, false
	}

	return found[0], in, true
}

// bindingTypes resolves the types of a local variable of f: a type as
// written, or the result of the function it was assigned from. That is a
// function f declares or imports, or one of a package, namespace or module
// f imports, and the only one of its name; a method's result isn't
// followed.
func (r *related) bindingTypes(b binding, f *parsedFile) []ref {
	if b.goNew && !r.goBuiltinNew(f, b.at) {
		return nil
	}

	var out []ref
	for _, c := range b.types {
		if b.goNew && c.qualifier == "" && f.shadows(c.name, b.at.line, b.at.col) {
			return nil // new(store) with a local store: Go 1.26's new(expr)
		}
		if b.goNew && c.qualifier != "" && (f.shadows(c.qualifier, b.at.line, b.at.col) || !r.isModule(f, c.qualifier) || r.outside(ref{c, f})) {
			// new(opts.Store): a field's value, not a package's type;
			// new(ext.Default) may be a value too, of any type.
			return nil
		}

		if f.spec.family == famGo && c.line == 0 {
			c.line = b.at.line // which function-local type it may be
		}

		if c.kind != refCall {
			if b.fromValue && c.qualifier == "" && f.shadows(c.name, b.at.line, b.at.col) {
				return nil // new Store() with a parameter Store: not the class
			}
			out = append(out, ref{c, f})
			continue
		}

		if c.qualifier != "" && (f.shadows(c.qualifier, b.at.line, b.at.col) || !r.isModule(f, c.qualifier)) {
			return nil // a method: store.child(), a value named like a package
		}

		if c.qualifier == "" && f.shadows(c.name, b.at.line, b.at.col) {
			return nil // a parameter or local named like the function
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
			case d.callable && d.owner == "":
				fns = append(fns, d)
			case d.callable:
				return nil // a method of the name: not one this call can be
			case d.isType:
				classes = append(classes, d) // Store(): a Python class, a Go conversion
			}
		}
		switch {
		case len(fns) == 0 && len(classes) > 0:
			out = append(out, ref{call{qualifier: c.qualifier, name: c.name, kind: refType, line: c.line}, f})
		case len(fns) == 1 && len(classes) == 0 && b.result < len(fns[0].results) && len(fns[0].results[b.result]) > 0:
			for _, s := range fns[0].results[b.result] {
				if fns[0].path != "" && s.line == 0 && r.files[fns[0].path].spec.family == famGo {
					s.line = fns[0].start // a signature names the package's types
				}
				out = append(out, ref{s, r.files[fns[0].path]})
			}
		default:
			return nil
		}
	}
	return out
}

// goBuiltinNew reports whether new, used at at in the Go file f, is the
// builtin: no parameter or local there, nor any file of f's package,
// declares the name.
func (r *related) goBuiltinNew(f *parsedFile, at pos) bool {
	if f.shadows("new", at.line, at.col) {
		return false
	}
	dir := path.Dir(f.path)
	paths := r.grepDir("new", dir, f.spec.globs)
	if !slices.Contains(paths, f.path) {
		return false // f holds the word: the search was cut, or failed
	}
	for _, p := range paths {
		if p != f.path && goIgnoredFile(p) {
			continue // f is still read, ignored or not
		}
		pf := r.file(p, false)
		if pf == nil {
			return false
		}
		if pf.pkg != f.pkg {
			continue // an external test package beside f's
		}
		if len(pf.goVars["new"]) > 0 || slices.ContainsFunc(pf.decls, func(d decl) bool { return d.topLevel && d.owner == "" && d.name == "new" }) {
			return false
		}
	}
	return true
}

// goPackageTypes returns the top-level types named name that the files of
// f's Go package declare (type int struct{}), hiding a predeclared type of
// that name. It reports false when they can't be told.
func (r *related) goPackageTypes(f *parsedFile, name string) ([]decl, bool) {
	isName := func(d decl) bool { return d.isType && d.topLevel && d.name == name }
	if i := slices.IndexFunc(f.decls, isName); i >= 0 {
		// Built whenever f is: another file's, in a build with f, would
		// declare the name twice.
		return []decl{f.decls[i]}, true
	}
	dir := path.Dir(f.path)
	paths := r.grepDir(name, dir, f.spec.globs)
	if !slices.Contains(paths, f.path) {
		return nil, false // f holds the word: the search was cut, or failed
	}
	var out []decl
	maybe := false
	for _, p := range paths {
		if goIgnoredFile(p) {
			continue
		}
		pf := r.file(p, false)
		if pf == nil {
			return nil, false
		}
		if pf.pkg != f.pkg {
			continue // an external test package beside f's
		}
		for _, d := range pf.decls {
			if !isName(d) {
				continue
			}
			if goMaybeApart(pf, f) {
				// Another build's, maybe: there the name may be the
				// predeclared type, unless a file built whenever f is
				// declares it.
				maybe = true
				continue
			}
			out = append(out, d)
		}
	}
	if len(out) == 0 && maybe {
		return nil, false
	}
	return out, true
}

// goMaybeApart reports whether a build may hold the Go file f without the
// file pf of its package: pf has a build line, or its name's suffix wants a
// system or architecture f's doesn't, or it's built only with cgo or only
// in tests, and f isn't. f's same build expression takes pf along. A suffix
// is a build tag, which -tags can set: an
// android build takes _linux files, but -tags=android on freebsd takes
// _android files and not _linux ones, so only the same suffix goes along.
func goMaybeApart(pf, f *parsedFile) bool {
	pos, parch := goFileTarget(pf.path)
	fos, farch := goFileTarget(f.path)
	pexpr, pdir := goBuildExpr(pf)
	fexpr, _ := goBuildExpr(f)
	return pdir && (pexpr == "" || pexpr != fexpr) ||
		pos != "" && pos != fos ||
		parch != "" && parch != farch ||
		goCgo(pf) && !goCgo(f) ||
		goTestFile(pf.path) && !goTestFile(f.path)
}

// goCgo reports whether the Go file f is built only with cgo: it imports
// "C".
func goCgo(f *parsedFile) bool {
	return slices.Contains(f.plainImports, "C")
}

// goIgnoredFile reports whether the go tool leaves out the Go file at p,
// whatever the build: its name starts with _ or . (_old.go).
func goIgnoredFile(p string) bool {
	return strings.HasPrefix(path.Base(p), "_") || strings.HasPrefix(path.Base(p), ".")
}

// goTestFile reports whether the Go file at p is built only in tests.
func goTestFile(p string) bool {
	return strings.HasSuffix(path.Base(p), "_test.go")
}

// goFileTarget returns the system and architecture the name of the Go file
// at p builds it only for, as go/build reads them: windows and amd64 for
// store_windows_amd64.go, windows for store_windows.go, amd64 for
// store_amd64.go, and none for windows.go.
func goFileTarget(p string) (goos, goarch string) {
	name, _, _ := strings.Cut(path.Base(p), ".")
	_, after, ok := strings.Cut(name, "_")
	if !ok {
		return "", ""
	}
	parts := strings.Split(after, "_")
	if n := len(parts); n > 0 && parts[n-1] == "test" {
		parts = parts[:n-1]
	}
	n := len(parts)
	switch {
	case n >= 2 && goKnownOS[parts[n-2]] && goKnownArch[parts[n-1]]:
		return parts[n-2], parts[n-1]
	case n >= 1 && goKnownOS[parts[n-1]]:
		return parts[n-1], ""
	case n >= 1 && goKnownArch[parts[n-1]]:
		return "", parts[n-1]
	}
	return "", ""
}

// goBuildDirective reports whether the Go file f has a build line that Go
// applies before its package clause.
func goBuildDirective(f *parsedFile) bool {
	_, ok := goBuildExpr(f)
	return ok
}

// goBuildExpr returns the build expression that the Go file f's build
// lines apply, as constraint prints it, and whether it has any: its
// //go:build line's, or else what its // +build lines require together. It
// returns "" for lines that don't parse, or more than one //go:build line,
// which Go rejects.
func goBuildExpr(f *parsedFile) (string, bool) {
	lines := goPlusBuildLines(f.lines)
	switch gb := goBuildLines(f.lines); {
	case len(gb) > 1:
		return "", true
	case len(gb) == 1:
		lines = gb
	}
	var x constraint.Expr
	for _, l := range lines {
		y, err := constraint.Parse(l)
		if err != nil {
			return "", true
		}
		if x == nil {
			x = y
		} else {
			x = &constraint.AndExpr{X: x, Y: y}
		}
	}
	if x == nil {
		return "", false
	}
	return x.String(), true
}

// goBuildLines returns the //go:build lines that the lines of a Go file
// hold before the package clause, outside block comments: Go allows one.
func goBuildLines(lines []string) []string {
	var out []string
	inBlock := false
	for i, l := range lines {
		if i == 0 {
			l = strings.TrimPrefix(l, "\ufeff") // a byte order mark
		}
		// A directive after a block comment on its line isn't one.
		commented := inBlock
		for {
			if inBlock {
				_, after, ok := strings.Cut(l, "*/")
				if !ok {
					l = ""
					break
				}
				l, inBlock = after, false
			}
			l = strings.TrimSpace(l)
			if !strings.HasPrefix(l, "/*") {
				break
			}
			l, inBlock, commented = l[2:], true, true
		}
		switch {
		case !commented && constraint.IsGoBuild(l):
			out = append(out, l)
		case l != "" && !strings.HasPrefix(l, "//"):
			return out // the package clause, or code past it
		}
	}
	return out
}

// goPlusBuildLines returns the // +build lines of a Go file that Go
// applies: in the file's leading line comments, with a blank line after them
// before anything else. Go doesn't apply one a block comment precedes or
// follows without a blank line, or one the package clause follows directly.
func goPlusBuildLines(lines []string) []string {
	var out, pending []string
	for i, l := range lines {
		if i == 0 {
			l = strings.TrimPrefix(l, "\ufeff") // a byte order mark
		}
		switch l = strings.TrimSpace(l); {
		case l == "":
			out, pending = append(out, pending...), nil
		case strings.HasPrefix(l, "//"):
			if constraint.IsPlusBuild(l) {
				pending = append(pending, l)
			}
		default:
			return out
		}
	}
	return out
}

// goKnownOS and goKnownArch are the systems and architectures a Go file
// name's suffix constrains it to, as go/build reads them.
var (
	goKnownOS = set("aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl",
		"netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos")
	goKnownArch = set("386", "amd64", "amd64p32", "arm", "armbe", "arm64", "arm64be", "loong64", "mips", "mipsle", "mips64",
		"mips64le", "mips64p32", "mips64p32le", "ppc", "ppc64", "ppc64le", "riscv", "riscv64", "s390", "s390x", "sparc",
		"sparc64", "wasm")
)

// isModule reports whether q is a package, namespace or module f imports:
// a Go import, a TypeScript import (a namespace, or an object a module
// exports), or a Python module, not a class.
func (r *related) isModule(f *parsedFile, q string) bool {
	switch f.spec.family {
	case famGo:
		_, ok := f.imports[q]
		return ok
	case famJS:
		_, ok := f.ts.imports[q]
		return ok
	case famPython:
		imp, ok := f.py.imported(q)
		return ok && (imp.name == "" || r.pyImportedModule(f.path, imp) != "")
	}
	return false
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
			types := m.exact
			if len(types) == 0 {
				return nil, false
			}
			for _, c := range types {
				if c.kind == refCall { // self.store = Store()
					bt := r.bindingTypes(binding{types: []call{c}}, from)
					if len(bt) == 0 {
						return nil, false // self.store = y.make(): may hold anything
					}
					out = append(out, bt...)
				} else {
					out = append(out, ref{c, from})
				}
			}
		}
	}
	return out, len(out) > 0
}

// typeDecls returns the repository's declarations of the type t.
func (r *related) typeDecls(t ref) []decl {
	return r.find(call{qualifier: t.c.qualifier, name: t.c.name, kind: refType, line: t.c.line}, t.from)
}

// find looks c up as lookupAll does: through from's imports, then by name.
// A Go test file sees its package's test files first: their helpers and
// fakes, which definitions leave out.
func (r *related) find(c call, from *parsedFile) []decl {
	if ds, ok := r.resolveImport(c, from); ok {
		return ds
	}

	if ds := r.goTestScope(c, from); len(ds) > 0 {
		return ds
	}

	return r.definitions(c, from)
}

// goTestScope returns the functions and types of c's name that the Go
// test files of from's package declare at their top level, when from is
// one of them and c isn't qualified. Nothing else in the package may
// declare the name.
func (r *related) goTestScope(c call, from *parsedFile) []decl {
	if c.qualifier != "" {
		return nil
	}

	return slices.DeleteFunc(r.goTestDecls(c, from), func(d decl) bool {
		// A method isn't named by its name alone; a type a function
		// declares is visible only there (definitions sees from's own).
		return d.owner != "" || (d.isType && !d.topLevel)
	})
}

// goTestDecls returns the declarations of c's name, of the kind c names,
// that the Go test files of from's package declare, when from is one of
// them: its helpers, fakes and their methods, which candidates leave out.
func (r *related) goTestDecls(c call, from *parsedFile) []decl {
	if from.spec.family != famGo || !isTestFile(from.path) {
		return nil
	}

	dir := path.Dir(from.path)
	keep := func(p string) bool { return isTestFile(p) && path.Dir(p) == dir }
	var ds []decl
	if isName(c.name) {
		ds = r.declsNamed(c, from, keep)
	} else {
		ds = r.declsIn(c, r.grepDir(c.name, dir, from.spec.globs), keep) // T: in too many files
	}

	return slices.DeleteFunc(ds, func(d decl) bool {
		return r.files[d.path].pkg != from.pkg // an external test package
	})
}

// outside reports whether the type t (or, of kind refCall, the function
// whose result it is), as t.from names it, comes from outside the
// repository: a predeclared type such as error, or one qualified by a
// package outside the module. In TypeScript, it is one imported from a
// module that isn't a file of the repository, when the repository declares
// nothing of its name: a workspace package may be linked in node_modules.
func (r *related) outside(t ref) bool {
	if t.c.name == outsideType {
		return true
	}
	if t.from.py != nil {
		name := t.c.name
		if t.c.qualifier != "" {
			name = t.c.qualifier
		}
		if imp, ok := t.from.py.imported(name); ok {
			return r.resolvePyModule(t.from.path, imp.module) == "" && len(r.definitions(call{name: t.c.name, kind: t.c.kind}, t.from)) == 0
		}
		return t.c.qualifier == "" && t.from.spec.builtins[t.c.name] && !t.from.declaresType(t.c.name)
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
		return t.c.qualifier == "" && t.from.spec.builtins[t.c.name] && !t.from.declaresType(t.c.name)
	}
	if t.c.qualifier == "" {
		// A predeclared type, or function (len), unless the file declares
		// one of its name. Not one of the builtins that are method names
		// (Error, String): a package may well declare a type Error.
		return goPredeclared[t.c.name] && !t.from.declaresType(t.c.name)
	}
	imp, ok := t.from.imports[t.c.qualifier]
	return ok && !r.inRepo(imp, t.from)
}

// goPredeclared are Go's predeclared types and functions.
var goPredeclared = set("bool", "byte", "complex64", "complex128", "error", "float32", "float64", "int", "int8", "int16",
	"int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "any", "comparable",
	"append", "cap", "clear", "close", "complex", "copy", "delete", "imag", "len", "make", "max", "min", "new", "panic",
	"print", "println", "real", "recover")

// pyAnyModules are the Python modules whose Any or object is any type.
var pyAnyModules = set("typing", "typing_extensions", "builtins")

// goInterfaces are Go's predeclared interfaces: a value of one may have any
// type of the repository.
var goInterfaces = set("error", "any", "comparable")

// declaresType reports whether f declares a type named name at its top.
func (f *parsedFile) declaresType(name string) bool {
	return slices.ContainsFunc(f.decls, func(d decl) bool { return d.isType && d.topLevel && d.name == name })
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
// of f are all on receivers that can't reach d, or are functions of a
// package or namespace, so the line doesn't call d. A method call on a
// value of a known class can't call d if d is a top-level TypeScript or
// Python function, unless the class has a member of its name that may
// hold d (mayHold); a Python module's function (routes.leagues) isn't a
// method call. A call on a receiver
// whose type can't be told isn't taken for d's, unless f's imports lead it
// to d (a member of an imported object, api.fixtures()): a caller shown
// must be one, so the unknown leaves it out.
func (r *related) otherReceiver(f *parsedFile, n int, d decl) bool {
	if f.spec.family == famRust {
		return d.owner != "" && f.otherRustReceiver(n, d)
	}

	topLevelFunc := (f.spec.family == famJS || f.spec.family == famPython) && d.owner == "" && d.topLevel
	if (f.spec.family != famGo && f.spec.family != famJS && f.spec.family != famPython) || (d.owner == "" && !topLevelFunc) {
		return false
	}

	// In TypeScript and Python, a call on a superclass's value may reach a
	// subclass's override: the receiver's type is one of d's class's
	// supertypes (implemented ones too), or the class itself. Declarations,
	// not names: a class of the name in another module (odds.Quota,
	// football.Quota) is another.
	var supers []decl
	if df := r.files[d.path]; df != nil && f.spec.family != famGo && !topLevelFunc {
		var owners []decl
		for _, o := range df.decls {
			if o.isType && o.declares(d) {
				owners = append(owners, o)
			}
		}

		if len(owners) > 0 {
			supers = r.supertypes(owners)
		}
	}

	var cands []decl
	seen := false
	for _, c := range f.uses[n] {
		if c.name != d.name {
			continue
		}

		seen = true
		method := r.methodCall(f, c, c.line)

		switch {
		case !topLevelFunc && !method:
			// A plain call, or a function of a package or namespace
			// (Actions.acknowledge()): not a method.
			continue
		case !method:
			return false
		}

		rc := r.receiverOf(f, c.line, c.col, c.qualifier)
		if !rc.known {
			if ds, ok := r.resolveImport(c, f); ok && slices.ContainsFunc(ds, d.same) {
				return false
			}
			continue
		}
		if rc.open || slices.ContainsFunc(rc.chains, func(ch chain) bool {
			return slices.ContainsFunc(ch.levels[0], func(t decl) bool { return slices.ContainsFunc(supers, t.same) })
		}) {
			return false
		}
		if cands == nil {
			// A fake in f's test files may override d.
			cands = slices.Concat(r.candidates(call{name: d.name}, f), r.goTestDecls(call{name: d.name}, f))
			if !slices.ContainsFunc(cands, d.same) {
				cands = append(cands, d)
			}
		}

		// The receiver's own types' methods of d's name, wherever they
		// are declared: a class in a test file isn't a candidate.
		cands = rc.ownMethods(r, cands, d.name)
		var holds func(o decl) bool
		if topLevelFunc {
			holds = func(o decl) bool { return r.mayHold(o, f, d) }
		}

		if slices.ContainsFunc(rc.reachable(cands, d.name, holds, r.subtypeOf), d.same) {
			return false // the receiver's type finds d first
		}
	}
	return seen
}

// mayHold reports whether a member of class o named like d, a top-level
// TypeScript function, may hold d: a field or a signature (abstract, or
// an interface's, which an object or subclass may meet with a property),
// not a method with a body, when o's file or f, the caller's, declares or
// imports d. A field set from elsewhere (this.lockAll = opts.lockAll) may
// hold any function, but the unknown leaves the caller out.
func (r *related) mayHold(o decl, f *parsedFile, d decl) bool {
	if !slices.ContainsFunc(o.members[d.name], func(m member) bool { return !m.method }) {
		return false
	}
	return r.importsDecl(f, d) || r.importsDecl(r.file(o.path, false), d)
}

// importsDecl reports whether f, a TypeScript file, is d's or imports it,
// under any name or through a namespace.
func (r *related) importsDecl(f *parsedFile, d decl) bool {
	if f == nil {
		return false
	}
	if f.path == d.path {
		return true
	}
	if f.ts == nil {
		return false
	}
	for local, imp := range f.ts.imports {
		c := call{name: local, kind: refCall}
		if imp.name == "*" {
			c = call{qualifier: local, name: d.name, kind: refCall}
		}

		if ds, ok := r.resolveImport(c, f); ok && slices.ContainsFunc(ds, d.same) {
			return true
		}
	}

	return false
}

// otherRustReceiver reports whether line n of f names the Rust method d
// only in calls that can't be shown to reach it. Rust values aren't typed
// and paths aren't resolved: only self. and Self:: in d's own file tell,
// in d's impl block, or in another impl of its owner's name when the file
// is one module (no inline mod) and neither impl names a path (impl
// other::Popup). Self::m() is a path, where an inherent method comes
// before a trait's. self.m() takes the first method whose self type fits,
// an inherent one first at each step: it reaches inherent d when the
// caller takes self as d does (both &self), at the first step. A trait
// impl's method is unknown: an inherent one of its name, in any file,
// may come first. Anything else is unknown too: another file, another
// receiver, a type's path (Popup::, which a local type Popup may shadow),
// a line naming d with no parsed call (a macro's arguments, which
// tree-sitter leaves unparsed).
func (f *parsedFile) otherRustReceiver(n int, d decl) bool {
	if f.path != d.path || d.traitImpl {
		return true
	}

	fn, ok := f.enclosingCallable(n)
	if !ok || fn.owner != d.owner {
		return true
	}

	if fn.impl != d.impl && (f.modules || fn.qualifiedOwner || d.qualifiedOwner) {
		return true
	}

	for _, c := range f.uses[n] {
		if c.name != d.name {
			continue
		}

		if (c.qualifier == "Self" && c.path) || (c.qualifier == "self" && !c.path && fn.selfMode != "" && fn.selfMode == d.selfMode) {
			return false
		}
	}

	return true
}

// rustSelfMode returns how the Rust function n takes self: "&", "&mut"
// or "self" (by value), read from the parameter's tokens (comments aside),
// and "" without self or with a type (self: Box<Self>), which can't be
// compared.
func rustSelfMode(n *node, lang *gotreesitter.Language) string {
	ps := n.ChildByFieldName("parameters", lang)
	if ps == nil {
		return ""
	}

	for i := 0; i < int(ps.NamedChildCount()); i++ {
		p := ps.NamedChild(i)
		if p.Type(lang) != "self_parameter" {
			continue
		}

		ref, mut := false, false
		for j := 0; j < int(p.ChildCount()); j++ {
			switch p.Child(j).Type(lang) {
			case "&":
				ref = true
			case "mutable_specifier":
				mut = true
			}
		}

		switch {
		case !ref:
			return "self" // self, mut self
		case mut:
			return "&mut"
		default:
			return "&"
		}
	}

	return ""
}

// rustImpl returns where the impl block of the Rust function n starts,
// whether its type is a path (impl other::Popup), and whether it
// implements a trait.
func rustImpl(n *node, lang *gotreesitter.Language, src []byte) (start pos, qualified, trait bool) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Type(lang) == "impl_item" {
			refs := typeRefs(famRust, p.ChildByFieldName("type", lang), lang, src)
			return startPos(p), len(refs) > 0 && refs[0].qualifier != "", p.ChildByFieldName("trait", lang) != nil
		}
	}

	return pos{}, false, false
}

// ownMethods returns cands with the methods called name that rc's types
// and their supertypes declare in their own files, whichever are missing.
func (rc *receiver) ownMethods(r *related, cands []decl, name string) []decl {
	for _, ch := range rc.chains {
		for _, level := range ch.levels {
			for _, t := range level {
				f := r.files[t.path]
				if f == nil {
					continue
				}
				for _, m := range f.decls {
					if !m.isType && m.name == name && t.declares(m) && !slices.ContainsFunc(cands, m.same) {
						cands = append(cands, m)
					}
				}
			}
		}
	}

	return cands
}

// onlySignatures reports whether ms, a type's members of a name, are all
// method signatures, and there is one.
func onlySignatures(ms []member) bool {
	return len(ms) > 0 && !slices.ContainsFunc(ms, func(m member) bool { return !m.signature })
}

// subtypeOf reports whether the method m is declared by a subtype of the
// type o: o is m's type, one it extends, or one these implement
// (TypeScript), and the types those extend. A supertype that can't be
// resolved leaves m out.
func (r *related) subtypeOf(m, o decl) bool {
	f := r.files[m.path]
	if f == nil {
		return false
	}
	var owners []decl
	for _, t := range f.decls {
		if t.isType && t.declares(m) {
			owners = append(owners, t)
		}
	}
	if len(owners) == 0 {
		return false
	}
	return slices.ContainsFunc(r.supertypes(owners), o.same)
}

// supertypes returns the types ts, the types they extend, and the types
// any of these implement (TypeScript) with theirs, through any number of
// implements.
func (r *related) supertypes(ts []decl) []decl {
	out := r.withSupers(ts, "").decls()
	key := func(d decl) string { return d.path + ":" + strconv.Itoa(d.start) }
	seen := map[string]bool{}

	for _, t := range out {
		seen[key(t)] = true
	}

	for i := 0; i < len(out) && i < maxSupertypes; i++ {
		t := out[i]
		tf := r.files[t.path]
		if tf == nil || len(t.implements) == 0 {
			continue
		}

		var impl []decl

		for _, c := range t.implements {
			if !r.outside(ref{c, tf}) {
				impl = append(impl, r.typeDecls(ref{c, tf})...)
			}
		}

		for _, u := range r.withSupers(impl, "").decls() {
			if !seen[key(u)] {
				seen[key(u)] = true
				out = append(out, u)
			}
		}
	}

	return out
}

// maxSupertypes bounds the types supertypes reads implements of.
const maxSupertypes = 64

// declares reports whether the type t declares the method m: m's owner is
// t's name, and m is in t's body, or for Go in t's package (directory and
// package name: app_test's T isn't app's). A type of the name elsewhere
// (odds.Quota, football.Quota) is another.
func (t decl) declares(m decl) bool {
	if m.owner != t.name {
		return false
	}

	if strings.HasSuffix(t.path, ".go") {
		return path.Dir(m.path) == path.Dir(t.path) && m.pkg == t.pkg
	}

	return m.path == t.path && t.start <= m.start && m.start <= t.end
}

// same reports whether o is the declaration d.
func (d decl) same(o decl) bool { return o.path == d.path && o.start == d.start && o.name == d.name }

// isOpen reports whether the type declaration n is open (decl.open): an
// interface, or a TypeScript type alias, whose methods are other types'. A
// Go type defined from a generic one isn't followed: it is open too. A Go
// alias, or a type defined from a named one, is followed to its target
// (see supers, goUnderlying), and is open here only when that is an
// interface literal or a predeclared one.
func isOpen(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) bool {
	switch fam {
	case famGo:
		ty := goUnparen(n.ChildByFieldName("type", lang), lang)
		if ty == nil {
			return false
		}
		switch ty.Type(lang) {
		case "interface_type":
			return true
		case "generic_type": // type Boxes Box[Tag]: its fields may embed type arguments
			return t == "type_spec"
		case "type_identifier": // type MyErr error; type Cache Store is followed (goUnderlying)
			return goInterfaces[ty.Text(src)]
		}
	case famJS:
		return t == "interface_declaration" || t == "type_alias_declaration"
	case famPython:
		for _, s := range signature(fam, n, t, lang, src) {
			if s.name == "Protocol" {
				return true // structural: any class with the methods
			}
		}
	}
	return false
}

// goNamedAlias reports whether the Go type declaration n, of node type t,
// is an alias of a type (type Alias = Store), not of a struct literal
// (type Alias = struct{ Store }), which is read as a struct.
func goNamedAlias(n *node, t string, lang *gotreesitter.Language) bool {
	if t != "type_alias" {
		return false
	}
	ty := goUnparen(n.ChildByFieldName("type", lang), lang)
	return ty == nil || ty.Type(lang) != "struct_type"
}

// goDefinedType reports whether the Go type declaration n, of node type t,
// defines a type from a named one (type Report Base, type Buf
// bytes.Buffer, type Level int): its methods are its own, and those its
// underlying struct's fields promote (see goUnderlying). A predeclared
// name may be the package's own type (type int struct{ Store }), which
// only the package's other files tell.
func goDefinedType(n *node, t string, lang *gotreesitter.Language) bool {
	if t != "type_spec" {
		return false
	}
	ty := goUnparen(n.ChildByFieldName("type", lang), lang)
	if ty == nil {
		return false
	}
	return ty.Type(lang) == "qualified_type" || ty.Type(lang) == "type_identifier"
}

// goUnparen returns the Go type ty without the parentheses around it:
// (struct{ Store }) is a struct, and so is (/* docs */ struct{ Store }).
func goUnparen(ty *node, lang *gotreesitter.Language) *node {
	for ty != nil && ty.Type(lang) == "parenthesized_type" {
		var inner *node
		for i := 0; i < ty.NamedChildCount(); i++ {
			c := ty.NamedChild(i)
			if c.Type(lang) == "comment" {
				continue
			}
			if inner != nil {
				return ty
			}
			inner = c
		}
		if inner == nil {
			return ty
		}
		ty = inner
	}
	return ty
}

// supers returns the supertypes of the type declaration n whose methods
// its values have: the types a Go struct embeds, a Go alias's target, the
// class a TypeScript class extends, a Python class's bases. It reports
// whether one couldn't be read: a mixin's call, Mixin(Base).
func supers(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) ([]call, bool) {
	var out []call
	incomplete := false
	switch fam {
	case famGo:
		ty := goUnparen(n.ChildByFieldName("type", lang), lang)
		if goNamedAlias(n, t, lang) || goDefinedType(n, t, lang) {
			// type Alias = Store: Store's methods, *Store's for = *Store.
			// type Report Base: what Base's fields promote (goUnderlying).
			if types := classesOf(fam, ty, lang, src); len(types) == 1 {
				return types, false
			}
			return nil, true
		}
		if ty == nil || ty.Type(lang) != "struct_type" {
			return nil, false
		}
		for _, fd := range structFields(ty, lang) {
			named := false
			for j := 0; j < fd.ChildCount(); j++ {
				named = named || fd.FieldNameForChild(j, lang) == "name"
			}
			if named {
				continue
			}
			// Box for Box[Tag] and *pkg.Box[Tag].
			if types := classesOf(fam, fd.ChildByFieldName("type", lang), lang, src); len(types) == 1 {
				out = append(out, types[0])
			} else {
				incomplete = true
			}
		}
	case famPython:
		if t != "class_definition" {
			return nil, false
		}
		for _, b := range namedChildren(n.ChildByFieldName("superclasses", lang)) {
			if b.Type(lang) == "keyword_argument" { // metaclass=ABCMeta
				continue
			}
			if b.Type(lang) == "subscript" || b.Type(lang) == "generic_type" { // Base[int], Generic[T]
				b = b.NamedChild(0)
			}
			switch c, ok := pyBase(b, lang, src); {
			case ok:
				out = append(out, c)
			default:
				incomplete = true
			}
		}
	case famJS:
		if t != "class_declaration" && t != "abstract_class_declaration" {
			return nil, false
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			if h := n.NamedChild(i); h.Type(lang) == "class_heritage" {
				for _, v := range jsBases(h, lang) {
					if c, ok := jsBaseRef(v, lang, src); ok {
						out = append(out, c)
					} else { // extends Mixin(Base)
						incomplete = true
					}
				}
			}
		}
	}
	return out, incomplete
}

// jsBases returns the base expressions of a class_heritage h: in
// TypeScript its extends_clause's, in JavaScript (whose grammar has no
// extends_clause) its own, past any comment. Parentheses around one are
// dropped: extends (Base) is Base.
func jsBases(h *node, lang *gotreesitter.Language) []*node {
	// Direct children: an extends expression's class has its own.
	var out []*node
	cs := namedChildren(h)
	for _, ec := range cs {
		if ec.Type(lang) == "extends_clause" {
			out = append(out, ec.ChildByFieldName("value", lang))
		}
	}
	if len(out) == 0 && len(cs) > 0 && cs[0].Type(lang) != "implements_clause" {
		out = append(out, cs[0])
	}
	for i, v := range out {
		out[i] = unparen(v, lang)
	}
	return out
}

// jsBaseRef returns the class a base expression v of jsBases names:
// extends Base, extends ns.Base, extends (ns).Base. It reports false for
// one that names no class statically, such as extends Mixin(Base).
func jsBaseRef(v *node, lang *gotreesitter.Language, src []byte) (call, bool) {
	switch {
	case v == nil:
	case v.Type(lang) == "identifier": // extends Base, extends Base<T>
		return call{name: v.Text(src), kind: refType}, true
	case v.Type(lang) == "member_expression":
		obj, prop := unparen(v.ChildByFieldName("object", lang), lang), v.ChildByFieldName("property", lang)
		if obj != nil && prop != nil && obj.Type(lang) == "identifier" {
			return call{qualifier: obj.Text(src), name: prop.Text(src), kind: refType}, true
		}
	}
	return call{}, false
}

// unparen returns the expression parentheses around v hold, past any
// comment: (Base) is Base.
func unparen(v *node, lang *gotreesitter.Language) *node {
	for v != nil && v.Type(lang) == "parenthesized_expression" {
		cs := namedChildren(v)
		if len(cs) != 1 {
			break
		}
		v = cs[0]
	}
	return v
}

// tsImplements returns the types a TypeScript class declaration n
// implements: implements Store, ns.Store, Store<T>.
func tsImplements(fam string, n *node, lang *gotreesitter.Language, src []byte) []call {
	if fam != famJS {
		return nil
	}

	var out []call
	for _, h := range namedChildren(n) {
		if h.Type(lang) != "class_heritage" {
			continue
		}
		// Direct children: an extends expression's class has its own.
		for _, ic := range namedChildren(h) {
			if ic.Type(lang) != "implements_clause" {
				continue
			}
			for _, ty := range namedChildren(ic) {
				out = append(out, classesOf(fam, ty, lang, src)...)
			}
		}
	}

	return out
}

// pyBase reads a Python base class: Base, or models.Base.
func pyBase(b *node, lang *gotreesitter.Language, src []byte) (call, bool) {
	if b == nil {
		return call{}, false
	}
	switch b.Type(lang) {
	case "identifier":
		return call{name: b.Text(src), kind: refType}, true
	case "attribute":
		var out []call
		addQualified(b.ChildByFieldName("object", lang), b.ChildByFieldName("attribute", lang), src, func(c call) { out = append(out, c) })
		if len(out) == 1 {
			return out[0], true
		}
	}
	return call{}, false
}
