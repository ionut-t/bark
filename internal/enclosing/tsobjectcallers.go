package enclosing

import (
	"slices"
	"strconv"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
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
// library's function that copies methods to another object (see
// copyingFuncs), and an object a function returns to the library (create(()
// => ({ ... }))).
//
// What a library makes of the object isn't known. Its result is taken to have
// the method, on itself, on what calling it returns or on any of its members
// (slice.actions.add) but those the object passed has under other names
// (items, for { add() {}, items: [] }). Nothing else is taken to have it, the
// call's other arguments included.
//
// A value is followed by the names and properties it is read through:
// variables, destructuring one level deep, selectors (useStore((s) =>
// s.add)), functions with one return, at their end, imports and re-exports;
// the call's result, also through the expression around it. These are left
// out, as any value Bark can't follow is:
//   - a parameter, a dynamic import, a CommonJS export, a global's member;
//   - a variable or property set again, even if to the result last, unless
//     after the read in the same function (loops aren't read), and so one
//     set apart from its declaration (let s; beforeEach(() => { s =
//     useStore(); }));
//   - a variable put in an object or array (const o = { store });
//   - a local read in a function above its declaration;
//   - a result passed to another function, or a class extends or is
//     decorated with;
//   - a field of this read outside its class's body, or in another method of
//     an object literal;
//   - a selector wrapped in a call (useShallow), destructuring its parameter
//     or doing more than reading it, and a function called where it is
//     written;
//   - a method called under another name (const { add: insert } =
//     useStore()): callers are searched by the method's name.
//
// A property set from another file, or through another name of its object,
// isn't seen, nor is a promise told from its value: an async function's
// result is taken to be awaited.

// copyingFuncs are the names of functions that copy an object's methods to
// another argument or to the library: _.extend(api, { ... }),
// expect.extend({ ... }), $.fn.extend({ ... }).
var copyingFuncs = sets.Of("assign", "assignIn", "defaults", "extend", "merge", "mixin", "mixins")

// tsWrappers are the expressions whose value is that of one they hold.
var tsWrappers = sets.Of("await_expression", "parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression",
	"type_assertion")

// logicalSets are the operators that set a variable to their right side, or
// leave it.
var logicalSets = sets.Of("=", "??=", "||=", "&&=")

// tsPath is what is read from a value, in order: member names, tsCalled for
// its result when called, an array's index, and tsAnyKey for a member that
// can't be told, which is no other's.
type tsPath []string

const (
	tsCalled = "()"
	tsAnyKey = ""
)

// after returns what of p is read from the value it reaches through q, and
// whether it goes through q.
func (p tsPath) after(q tsPath) (tsPath, bool) {
	if len(p) < len(q) {
		return nil, false
	}

	for i, k := range q {
		if p[i] != k || k == tsAnyKey {
			return nil, false
		}
	}

	return p[len(q):], true
}

// mayRead reports whether p reads the value at q, or may.
func (p tsPath) mayRead(q tsPath) bool {
	if len(p) < len(q) {
		return false
	}

	for i, k := range q {
		if p[i] != k && p[i] != tsAnyKey && k != tsAnyKey {
			return false
		}
	}

	return true
}

// tsName is a TypeScript variable or function, and what its value is read
// from.
type tsName struct {
	name string
	// at is where the declaration starts, as in binding.at, and top
	// whether it is at the top of the file, exported in place or not.
	at            pos
	top, exported bool
	// bind is what the name takes of the declaration's value: a for
	// const { a: b } = x.
	bind tsPath
	// taken are the members a rest element leaves out: a for const { a,
	// ...rest } = x.
	taken []string
	// root is what the declaration's value is read from, if a name, or,
	// for result, what calling it returns is.
	root   tsRoot
	result bool
}

// from returns what path, read from v, reads from v.root.
func (v tsName) from(path tsPath) (tsRoot, bool) {
	if len(path) > 0 && slices.Contains(v.taken, path[0]) {
		return tsRoot{}, false
	}

	path = slices.Concat(v.bind, path)
	if v.result {
		var ok bool
		if path, ok = path.after(tsPath{tsCalled}); !ok {
			return tsRoot{}, false
		}
	}

	root := v.root
	root.path = slices.Concat(root.path, path)

	return root, root.name != ""
}

// tsSet is an assignment at at to a member of a name or of this. cleared
// reports one that is deleted, or set to null or undefined: often when its
// owner is done with it, so only a read after it in the same function sees
// that.
type tsSet struct {
	root    tsRoot
	at      pos
	cleared bool
}

// hides reports whether m, in f, sets what path reads at read to something
// else than o's result, o being a call in the file p.
func (m tsSet) hides(f *parsedFile, path tsPath, read pos, p string, o *tsLibraryObject) bool {
	switch {
	case !path.mayRead(m.root.path), f.before(read, m.at), f.path == p && slices.Contains(o.sets, m.at):
		return false
	}

	return !m.cleared || f.before(m.at, read)
}

// tsRoot is the name an expression starts with, or this, and what the
// expression reads from it: useStore, and (), actions and add, for
// useStore().actions.add.
type tsRoot struct {
	name string
	path tsPath
	at   pos
}

// tsCallee is the function a TypeScript call calls, by the name it was
// recorded under in parsedFile.uses.
type tsCallee struct {
	name string
	tsRoot
}

// tsPlace is where the result of a library's call goes: the property path of
// a declaration's value, a name's or a field of this holds read of it.
type tsPlace struct {
	path, read tsPath
}

// tsLibraryObject is a call passing an object literal, directly or nested in
// others, and where its result goes.
type tsLibraryObject struct {
	// callee is the function called, an identifier or its members, and
	// extent the call's.
	callee call
	extent scope
	// arg is where the argument with the object starts, and method the
	// name of its member the call was read for.
	arg    pos
	method string
	// place is where in the value of the declaration at holder the result
	// is, or, for isDefault, in the file's default export.
	place     tsPlace
	holder    pos
	isDefault bool
	// names are what the result is assigned to, and fields those that are
	// fields of this.
	names  []tsHolder
	fields []tsField
	// sets are the assignments that hold the call.
	sets []pos
	// keys are the names of all properties in the object passed, others
	// those of the objects its result is spread into, and within those the
	// object with the method is under.
	keys   map[string]bool
	others []string
	within []string
}

// tsHolder is a place in a name's value.
type tsHolder struct {
	root  tsRoot
	place tsPlace
}

// tsField is a place in a field of this, static or not.
type tsField struct {
	name   string
	static bool
	place  tsPlace
}

// tsTarget is the name declared at at in the file path, or the file's
// default export, when no name is declared for it.
type tsTarget struct {
	path, name string
	at         pos
	isDefault  bool
}

// readTSNames records the names the node n, of type t, declares, and the
// extents of functions and static members.
func readTSNames(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	if funcScopes[famJS][t] {
		f.tsFuncs = append(f.tsFuncs, scopeOf(n))
	}

	if t == "class_static_block" || isTSMember(t) && syntax.HasToken(n, "static", lang) {
		f.tsStatics = append(f.tsStatics, scopeOf(n))
	}

	switch t {
	case "assignment_expression", "augmented_assignment_expression":
		right := n.ChildByFieldName("right", lang)
		if root := readTSRoot(n.ChildByFieldName("left", lang), lang, src); len(root.path) > 0 {
			f.tsSets = append(f.tsSets, tsSet{root: root, at: startPos(n), cleared: clears(right, src)})
		}
		return

	case "unary_expression":
		if !syntax.HasToken(n, "delete", lang) {
			return
		}

		if root := readTSRoot(n.ChildByFieldName("argument", lang), lang, src); len(root.path) > 0 {
			f.tsSets = append(f.tsSets, tsSet{root: root, at: startPos(n), cleared: true})
		}
		return

	case "export_statement": // export default slice.actions
		if v := n.ChildByFieldName("value", lang); v != nil && syntax.HasToken(n, "default", lang) {
			f.tsDefault.root, f.tsDefault.result = readTSValue(v, lang, src)
		}
		return
	}

	name := n.ChildByFieldName("name", lang)
	if name == nil {
		return
	}

	add := func(v tsName, block bool) {
		_, scoped := f.enclosingScope(n, block, lang)
		v.at, v.top, v.exported = startPos(n), !scoped, inExport(n, lang)

		if f.tsNames == nil {
			f.tsNames = map[string][]tsName{}
		}
		f.tsNames[v.name] = append(f.tsNames[v.name], v)
	}

	switch t {
	case "function_declaration":
		add(tsName{name: name.Text(src), root: readTSRoot(returned(n, lang), lang, src), result: true}, true)

	case "generator_function_declaration":
		add(tsName{name: name.Text(src)}, true)

	case "variable_declarator":
		p := f.parent(n)
		block := p != nil && p.Type(lang) == "lexical_declaration"
		root, result := readTSValue(n.ChildByFieldName("value", lang), lang, src)

		switch name.Type(lang) {
		case "identifier":
			add(tsName{name: name.Text(src), root: root, result: result}, block)

		case "object_pattern":
			members := importedNames(name, lang, src)
			for local, member := range members {
				add(tsName{name: local, bind: tsPath{member}, root: root}, block)
			}

			for _, c := range namedChildren(name) {
				if ids := boundNames(c, lang, src); c.Type(lang) == "rest_pattern" && len(ids) == 1 {
					add(tsName{name: ids[0], taken: takenKeys(name, lang, src), root: root}, block)
				}
			}

		case "array_pattern": // const [state, setState] = createStore({ ... })
			if hasHole(name, lang) {
				return // const [, b]: which is which isn't read
			}

			for i, c := range namedChildren(name) {
				if c.Type(lang) == "identifier" {
					add(tsName{name: c.Text(src), bind: tsPath{strconv.Itoa(i)}, root: root}, block)
				}
			}
		}
	}
}

// takenKeys returns the names of the properties the object pattern pat
// reads.
func takenKeys(pat *node, lang *gotreesitter.Language, src []byte) []string {
	var out []string
	for _, c := range namedChildren(pat) {
		if c.Type(lang) == "object_assignment_pattern" {
			c = c.ChildByFieldName("left", lang)
		}
		if c == nil || c.Type(lang) == "rest_pattern" {
			continue
		}

		if k := c.ChildByFieldName("key", lang); k != nil {
			c = k
		}
		out = append(out, strings.Trim(c.Text(src), "'\""))
	}

	return out
}

// hasHole reports whether an array or array pattern leaves an element out.
func hasHole(n *node, lang *gotreesitter.Language) bool {
	empty := true
	for i := range n.ChildCount() {
		switch t := n.Child(i).Type(lang); {
		case t == "," && empty:
			return true
		case t == ",":
			empty = true
		case n.Child(i).IsNamed() && t != "comment":
			empty = false
		}
	}

	return false
}

// returned returns the expression the function fn returns: its body, or that
// of its only return statement, the last of its body. nil for any other.
func returned(fn *node, lang *gotreesitter.Language) *node {
	body := fn.ChildByFieldName("body", lang)
	if body == nil || body.Type(lang) != "statement_block" {
		return body
	}

	cs := namedChildren(body)
	if len(cs) == 0 || cs[len(cs)-1].Type(lang) != "return_statement" {
		return nil
	}

	if slices.ContainsFunc(cs[:len(cs)-1], func(c *node) bool { return returns(c, lang) }) {
		return nil
	}

	if vs := namedChildren(cs[len(cs)-1]); len(vs) == 1 {
		return vs[0]
	}

	return nil
}

// returns reports whether n is or holds a return statement of the function
// around it.
func returns(n *node, lang *gotreesitter.Language) bool {
	t := n.Type(lang)
	if t == "return_statement" {
		return true
	}

	return !funcScopes[famJS][t] && slices.ContainsFunc(namedChildren(n), func(c *node) bool { return returns(c, lang) })
}

// readTSValue is readTSRoot for a declaration's value n. For a function, it
// reads what that returns, and reports true.
func readTSValue(n *node, lang *gotreesitter.Language, src []byte) (tsRoot, bool) {
	n = tsUnwrap(n, lang)
	if n == nil {
		return tsRoot{}, false
	}

	switch n.Type(lang) {
	case "arrow_function", "function_expression", "function":
		return readTSRoot(returned(n, lang), lang, src), true
	}

	return readTSRoot(n, lang, src), false
}

// tsMember is memberOf, with a number in brackets as the member's name.
func tsMember(n *node, lang *gotreesitter.Language, src []byte) (*node, string, bool) {
	obj, member, ok := memberOf(n, lang, src)
	if i := n.ChildByFieldName("index", lang); ok && i != nil && i.Type(lang) == "number" {
		member = i.Text(src)
	}

	return obj, member, ok
}

// clears reports whether v, a value assigned, is null or undefined.
func clears(v *node, src []byte) bool {
	return v != nil && (v.Text(src) == "null" || v.Text(src) == "undefined")
}

// isTSMember reports whether t is the type of a class member's node: a
// method's, or a field's in TypeScript's grammar or JavaScript's.
func isTSMember(t string) bool {
	return t == "method_definition" || isTSField(t)
}

func isTSField(t string) bool {
	return t == "public_field_definition" || t == "field_definition"
}

// fieldName returns the name of the class member n: a field has it in
// property in JavaScript's grammar.
func fieldName(n *node, lang *gotreesitter.Language) *node {
	if n.Type(lang) == "field_definition" {
		return n.ChildByFieldName("property", lang)
	}

	return n.ChildByFieldName("name", lang)
}

// tsUnwrap returns the expression n awaits, casts or puts in parentheses,
// or n.
func tsUnwrap(n *node, lang *gotreesitter.Language) *node {
	for n != nil && tsWrappers[n.Type(lang)] {
		cs := namedChildren(n)
		if len(cs) == 0 {
			return nil
		}

		if n.Type(lang) == "type_assertion" {
			n = cs[len(cs)-1] // <T>value
		} else {
			n = cs[0]
		}
	}

	return n
}

// readTSRoot returns the name the expression n starts with, and what it
// reads from it; no name when it doesn't start with one.
func readTSRoot(n *node, lang *gotreesitter.Language, src []byte) tsRoot {
	var path tsPath // from the end
	for n = tsUnwrap(n, lang); n != nil; n = tsUnwrap(n, lang) {
		switch n.Type(lang) {
		case "identifier", "this":
			slices.Reverse(path)
			return tsRoot{name: n.Text(src), path: path, at: startPos(n)}

		case "call_expression":
			selected := selectedPath(n, lang, src)
			slices.Reverse(selected)
			path = append(append(path, selected...), tsCalled)
			n = n.ChildByFieldName("function", lang)

		case "new_expression":
			path = append(path, tsCalled)
			n = n.ChildByFieldName("constructor", lang)

		default:
			obj, member, ok := tsMember(n, lang, src)
			if !ok {
				return tsRoot{}
			}
			path = append(path, member)
			n = obj
		}
	}

	return tsRoot{}
}

// selectedPath returns what a selector, the call n's first argument, reads:
// add for useStore((s) => s.add). That can't be told for any other function,
// or a call wrapping one (useStore(useShallow((s) => s.items))); any other
// argument selects nothing.
func selectedPath(n *node, lang *gotreesitter.Language, src []byte) tsPath {
	args := namedChildren(n.ChildByFieldName("arguments", lang))
	if len(args) == 0 {
		return nil
	}

	arg := tsUnwrap(args[0], lang)
	if path, ok := selectorPath(arg, lang, src); ok {
		return path
	}

	if holdsFunction(arg, lang) {
		return tsPath{tsAnyKey}
	}

	return nil
}

// holdsFunction reports whether n is a function, or a call passed one.
func holdsFunction(n *node, lang *gotreesitter.Language) bool {
	if n == nil {
		return false
	}

	if n.Type(lang) == "call_expression" {
		return slices.ContainsFunc(namedChildren(n.ChildByFieldName("arguments", lang)), func(a *node) bool {
			return holdsFunction(a, lang)
		})
	}

	return funcScopes[famJS][n.Type(lang)]
}

// selectorPath returns the members the arrow function fn reads from its one
// parameter and returns, doing nothing else.
func selectorPath(fn *node, lang *gotreesitter.Language, src []byte) (tsPath, bool) {
	if fn == nil || fn.Type(lang) != "arrow_function" {
		return nil, false
	}

	param := fn.ChildByFieldName("parameter", lang) // s => s.add
	if param == nil {
		param = fn.ChildByFieldName("parameters", lang)
	}

	if param != nil && param.Type(lang) != "identifier" { // (s) => s.add, (s: Store) => s.add
		ps := namedChildren(param)
		if len(ps) != 1 {
			return nil, false
		}

		param = ps[0]
		if p := param.ChildByFieldName("pattern", lang); p != nil {
			param = p
		}
	}

	if body := fn.ChildByFieldName("body", lang); param == nil || param.Type(lang) != "identifier" ||
		body == nil || (body.Type(lang) == "statement_block" && len(namedChildren(body)) != 1) {
		return nil, false
	}

	root := readTSRoot(returned(fn, lang), lang, src)
	if root.name != param.Text(src) || slices.Contains(root.path, tsCalled) {
		return nil, false
	}

	return root.path, true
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

	var within []string
	arg := p
climb:
	for p = f.parent(p); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "pair":
			if key := p.ChildByFieldName("key", lang); key != nil {
				within = append(within, strings.Trim(key.Text(src), "'\""))
			}
			arg = p
		case "object", "array", "spread_element", "parenthesized_expression", "as_expression", "satisfies_expression", "type_assertion":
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

	called := f.parent(p)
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
	c.readReceiver(fn.ChildByFieldName("object", lang), lang, src)

	if copyingFuncs[c.name] {
		return nil
	}

	o := &tsLibraryObject{
		callee: c,
		extent: scopeOf(called),
		arg:    startPos(arg),
		method: propertyName(n, lang, src),
		keys:   f.keysIn(arg, lang, src),
		within: within,
	}
	o.callee.line, o.callee.col = o.extent.start.line, o.extent.start.col

	f.followResult(o, called, lang, src)

	return o
}

// keysIn returns the names of the properties of the object literals in n,
// read once for all the methods in it.
func (f *parsedFile) keysIn(n *node, lang *gotreesitter.Language, src []byte) map[string]bool {
	at := startPos(n)
	if keys, ok := f.tsKeys[at]; ok {
		return keys
	}

	keys := map[string]bool{}
	var walk func(n *node)
	walk = func(n *node) {
		t := n.Type(lang)
		if name := propertyName(n, lang, src); name != "" {
			keys[name] = true
		}

		if funcScopes[famJS][t] { // state: () => ({ items: [] })
			if v := returned(n, lang); v != nil {
				walk(v)
			}
			return
		}

		for _, c := range namedChildren(n) {
			walk(c)
		}
	}
	walk(n)

	if f.tsKeys == nil {
		f.tsKeys = map[pos]map[string]bool{}
	}
	f.tsKeys[at] = keys

	return keys
}

// propertyName returns the name of the property n of an object literal, or
// "".
func propertyName(n *node, lang *gotreesitter.Language, src []byte) string {
	switch n.Type(lang) {
	case "pair":
		n = n.ChildByFieldName("key", lang)
	case "method_definition":
		n = n.ChildByFieldName("name", lang)
	case "shorthand_property_identifier":
	default:
		return ""
	}

	if n == nil || n.Type(lang) == "computed_property_name" {
		return ""
	}

	return strings.Trim(n.Text(src), "'\"")
}

// readSpread records in o the properties around the spread n of its result
// in an object literal. It reports false when one after it replaces the
// method, or may.
func (o *tsLibraryObject) readSpread(n *node, lang *gotreesitter.Language, src []byte) bool {
	after := false
	for _, c := range namedChildren(n.Parent()) {
		if scopeOf(c) == scopeOf(n) {
			after = true
			continue
		}

		name := propertyName(c, lang, src)
		if after && (name == "" || name == o.method) {
			return false
		}
		o.others = append(o.others, name)
	}

	return true
}

// addHolder records in o that the expression n, a name, a field of this or
// members of either, holds o's result at place.
func (f *parsedFile) addHolder(o *tsLibraryObject, n *node, place tsPlace, lang *gotreesitter.Language, src []byte) {
	root := readTSRoot(n, lang, src)
	if root.name == "" || slices.Contains(root.path, tsCalled) {
		return
	}

	place.path = slices.Concat(root.path, place.path)
	if root.name != "this" {
		o.names = append(o.names, tsHolder{root: root, place: place})
		return
	}

	if len(place.path) > 0 {
		name := place.path[0]
		place.path = place.path[1:]
		o.fields = append(o.fields, tsField{name: name, static: f.isStatic(root.at), place: place})
	}
}

// followResult records in o where the value of the expression n, o's call,
// goes.
func (f *parsedFile) followResult(o *tsLibraryObject, n *node, lang *gotreesitter.Language, src []byte) {
	var place tsPlace
	within := func(k string) { place.path = slices.Insert(place.path, 0, k) }

	for p := f.parent(n); p != nil; n, p = p, f.parent(p) {
		t := p.Type(lang)
		switch {
		case tsWrappers[t], t == "spread_element":

		case t == "object":
			if n.Type(lang) == "spread_element" && !o.readSpread(n, lang, src) {
				return
			}

		case t == "binary_expression":
			op, right := p.ChildByFieldName("operator", lang), p.ChildByFieldName("right", lang)
			if op == nil || right == nil {
				return
			}

			switch op.Text(src) {
			case "||", "??":
			case "&&":
				if scopeOf(right) != scopeOf(n) {
					return
				}
			default:
				return
			}

		case t == "ternary_expression":
			if c := p.ChildByFieldName("condition", lang); c != nil && scopeOf(c) == scopeOf(n) {
				return
			}

		case t == "array":
			i := slices.IndexFunc(namedChildren(p), func(c *node) bool { return c.Type(lang) == "spread_element" || scopeOf(c) == scopeOf(n) })
			if n.Type(lang) == "spread_element" || i < 0 || scopeOf(namedChildren(p)[i]) != scopeOf(n) || hasHole(p, lang) {
				return // which element can't be told
			}
			within(strconv.Itoa(i))

		case t == "pair":
			key := p.ChildByFieldName("key", lang)
			if key == nil {
				return
			}

			switch key.Type(lang) {
			case "string":
				within(stringKey(key, lang, src))
			case "computed_property_name":
				within(tsAnyKey)
			default:
				within(key.Text(src))
			}

		case t == "member_expression", t == "subscript_expression":
			obj, member, ok := tsMember(p, lang, src)
			if !ok || len(place.path) > 0 || scopeOf(obj) != scopeOf(n) {
				return
			}
			place.read = append(place.read, member)

		case t == "call_expression":
			fn := p.ChildByFieldName("function", lang)
			if fn == nil || len(place.path) > 0 || scopeOf(fn) != scopeOf(n) {
				return
			}
			place.read = append(append(place.read, tsCalled), selectedPath(p, lang, src)...)

		case t == "arrow_function": // () => reactive({ ... })
			within(tsCalled)

		case t == "return_statement":
			fn, ok := f.enclosingScope(p, false, lang)
			if !ok {
				return
			}
			if !syntax.HasToken(fn, "get", lang) { // a getter is read, not called
				within(tsCalled)
			}
			p = fn

			switch fn.Type(lang) {
			case "function_expression", "function", "arrow_function":

			case "function_declaration":
				o.holder, o.place = startPos(fn), place
				o.isDefault = f.isDefaultExport(fn, lang)
				return

			case "method_definition":
				name := fn.ChildByFieldName("name", lang)
				if name == nil || name.Type(lang) == "computed_property_name" {
					return
				}

				if up := f.parent(fn); up != nil && up.Type(lang) == "object" {
					within(propertyName(fn, lang, src))
				} else {
					o.fields = append(o.fields, tsField{name: propertyName(fn, lang, src), static: syntax.HasToken(fn, "static", lang), place: place})
					return
				}

			default:
				return // a generator's
			}

		case t == "variable_declarator":
			o.holder, o.place = startPos(p), place
			return

		case t == "export_statement":
			o.isDefault, o.place = syntax.HasToken(p, "default", lang), place
			return

		case isTSField(t):
			if name := fieldName(p, lang); name != nil {
				o.fields = append(o.fields, tsField{name: strings.Trim(name.Text(src), "'\""), static: syntax.HasToken(p, "static", lang), place: place})
			}
			return

		case t == "assignment_expression", t == "augmented_assignment_expression": // a = b = reactive({ ... })
			if op := p.ChildByFieldName("operator", lang); op != nil && !logicalSets[op.Text(src)] {
				return
			}
			o.sets = append(o.sets, startPos(p))
			f.addHolder(o, p.ChildByFieldName("left", lang), place, lang, src)

		default:
			return
		}
	}
}

// isDefaultExport reports whether the declaration n is export default's.
func (f *parsedFile) isDefaultExport(n *node, lang *gotreesitter.Language) bool {
	p := f.parent(n)
	return p != nil && p.Type(lang) == "export_statement" && syntax.HasToken(p, "default", lang)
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
	return slices.ContainsFunc(f.tsCalls[n], func(c tsCallee) bool {
		return c.name == d.name && r.comesFrom(f, c.tsRoot, d, o)
	})
}

// comesFrom reports whether what root reads in f is d, read from o's result.
func (r *related) comesFrom(f *parsedFile, root tsRoot, d decl, o *tsLibraryObject) bool {
	for range maxExportDepth {
		if root.name == "this" {
			return f.path == d.path && f.thisReaches(root, d, o)
		}

		t, v, path, ok := r.tsTarget(f, root)
		if !ok {
			return false
		}

		read := root.at
		if t.path != f.path {
			read = pos{} // another module's value, once that has run
		}

		if f = r.file(t.path, false); f == nil {
			return false
		}

		if !t.isDefault && (f.setAgain(v, read, d.path, o) || f.memberSet(v, path, read, d.path, o)) {
			return false
		}

		if r.holds(t, v, path, read, d, o) {
			return true
		}

		if root, ok = v.from(path); !ok {
			return false
		}
	}

	return false
}

// holds reports whether path, read at read from the declaration t, v, is
// o's result's member d.
func (r *related) holds(t tsTarget, v tsName, path tsPath, read pos, d decl, o *tsLibraryObject) bool {
	if t.path == d.path && (t.isDefault && o.isDefault || !t.isDefault && t.at == o.holder) {
		if len(path) > 0 && slices.Contains(v.taken, path[0]) {
			return false
		}
		return o.reads(o.place, slices.Concat(v.bind, path), d.name)
	}

	f := r.files[d.path]
	for _, h := range o.names {
		// The assignment comes after the read.
		if t.path == d.path && f.before(read, o.extent.start) {
			continue
		}

		ht, _, at, ok := r.tsTarget(f, tsRoot{name: h.root.name, path: h.place.path, at: h.root.at})
		if ok && ht == t && o.reads(tsPlace{path: at, read: h.place.read}, path, d.name) {
			return true
		}
	}

	return false
}

// reads reports whether path, read from the value p is a place in, is the
// member name of o's result: its own, or that of a member, or of a call's
// result, that may have the object's methods.
func (o *tsLibraryObject) reads(p tsPlace, path tsPath, name string) bool {
	rest, ok := path.after(p.path)
	if !ok {
		return false
	}

	all := slices.Concat(p.read, rest)
	if len(all) == 0 || all[len(all)-1] != name {
		return false
	}

	return !slices.ContainsFunc(all[:len(all)-1], func(k string) bool {
		if k == tsCalled {
			return false
		}

		if k == tsAnyKey || slices.Contains(o.others, k) || (o.keys[k] && !slices.Contains(o.within, k)) {
			return true
		}

		i, err := strconv.Atoi(k)
		return err == nil && i != 0 // const [state, setState] = createStore({ ... })
	})
}

// thisReaches reports whether root, what a call in d's file f reads from
// this, is d: this is the object with d or another passed in the same call o,
// without a member of the name of its own, or root reads a field of the class
// around o that holds o's result.
func (f *parsedFile) thisReaches(root tsRoot, d decl, o *tsLibraryObject) bool {
	s, ok := f.thisAt(root.at)
	if !ok || len(root.path) == 0 {
		return false
	}

	if s.library != nil && s.library.extent == o.extent && s.library.arg == o.arg {
		prop, own := s.props[d.name]
		return len(root.path) == 1 && root.path[0] == d.name && (!own || prop.at == d.at)
	}

	around, ok := f.thisAt(o.extent.start)
	if !ok || around.scope != s.scope {
		return false
	}

	static := f.isStatic(root.at)

	if slices.ContainsFunc(f.tsSets, func(m tsSet) bool {
		if m.root.name != "this" || !m.hides(f, root.path, root.at, d.path, o) {
			return false
		}
		in, ok := f.thisAt(m.root.at)
		return ok && in.scope == s.scope && f.isStatic(m.root.at) == static
	}) {
		return false
	}

	return slices.ContainsFunc(o.fields, func(h tsField) bool {
		return h.name == root.path[0] && h.static == static && o.reads(h.place, root.path[1:], d.name)
	})
}

// isStatic reports whether this at p is a class, in a static member, not a
// value of it.
func (f *parsedFile) isStatic(p pos) bool {
	s, ok := f.thisAt(p)
	return ok && slices.ContainsFunc(f.tsStatics, func(m scope) bool { return m.contains(p) && m.inside(s.scope) })
}

// before reports whether p comes before q in the same function of f, or both
// at the top of the file.
func (f *parsedFile) before(p, q pos) bool {
	return p != pos{} && p != q && p.atOrBefore(q) && f.tsFunc(p) == f.tsFunc(q)
}

// tsFunc returns the extent of the innermost function of f around p, or none.
func (f *parsedFile) tsFunc(p pos) scope {
	var best scope
	for _, s := range f.tsFuncs {
		if s.contains(p) && (best == scope{} || s.inside(best)) {
			best = s
		}
	}

	return best
}

// setAgain reports whether f assigns to v, read at read, other than after
// that or to o's result, o being a call in the file p.
func (f *parsedFile) setAgain(v tsName, read pos, p string, o *tsLibraryObject) bool {
	return slices.ContainsFunc(f.assigns[v.name], func(at pos) bool {
		if f.path == p && slices.Contains(o.sets, at) || f.before(read, at) {
			return false
		}

		set, ok := f.tsName(v.name, at)
		return ok && set.at == v.at
	})
}

// memberSet reports whether f sets a member of v that path reads at read,
// other than after that or to o's result, o being a call in the file p.
func (f *parsedFile) memberSet(v tsName, path tsPath, read pos, p string, o *tsLibraryObject) bool {
	return slices.ContainsFunc(f.tsSets, func(m tsSet) bool {
		if m.root.name != v.name || !m.hides(f, path, read, p, o) {
			return false
		}

		set, ok := f.tsName(v.name, m.root.at)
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

// tsTarget returns the declaration root names in f, through f's imports, and
// what root reads from its value.
func (r *related) tsTarget(f *parsedFile, root tsRoot) (tsTarget, tsName, tsPath, bool) {
	if f == nil || f.ts == nil || root.name == "" {
		return tsTarget{}, tsName{}, nil, false
	}

	if v, ok := f.tsName(root.name, root.at); ok {
		return tsTarget{path: f.path, name: v.name, at: v.at}, v, root.path, true
	}

	if root.at != (pos{}) && f.shadows(root.name, root.at.line, root.at.col) {
		return tsTarget{}, tsName{}, nil, false
	}

	return r.importTarget(f, root.name, root.path, map[string]bool{})
}

// importTarget is tsTarget for the name f imports as local.
func (r *related) importTarget(f *parsedFile, local string, path tsPath, seen map[string]bool) (tsTarget, tsName, tsPath, bool) {
	imp, ok := f.ts.Imports[local]
	if !ok {
		return tsTarget{}, tsName{}, nil, false
	}

	mod := r.resolveModule(f.path, imp.Source)
	if imp.Name == "*" {
		return r.namespaceTarget(mod, path, seen)
	}

	return r.exportTarget(mod, imp.Name, path, seen)
}

// namespaceTarget is exportTarget for what path reads from p's namespace.
func (r *related) namespaceTarget(p string, path tsPath, seen map[string]bool) (tsTarget, tsName, tsPath, bool) {
	if len(path) == 0 || path[0] == tsCalled {
		return tsTarget{}, tsName{}, nil, false
	}

	return r.exportTarget(p, path[0], path[1:], seen)
}

// exportTarget returns the declaration the module p exports as name, and
// what path reads from its value. It follows re-exports as findExport does.
func (r *related) exportTarget(p, name string, path tsPath, seen map[string]bool) (tsTarget, tsName, tsPath, bool) {
	key := p + "\x00" + name
	if p == "" || name == "" || seen[key] || len(seen) > maxExportDepth {
		return tsTarget{}, tsName{}, nil, false
	}
	seen[key] = true

	f := r.file(p, false)
	if f == nil || f.ts == nil {
		return tsTarget{}, tsName{}, nil, false
	}

	// local follows a name of p's own: declared at its top, or imported.
	local := func(name string) (tsTarget, tsName, tsPath, bool) {
		if v, ok := f.tsName(name, pos{}); ok {
			return tsTarget{path: p, name: name, at: v.at}, v, path, true
		}

		return r.importTarget(f, name, path, seen)
	}

	if orig, ok := f.ts.LocalExports[name]; ok {
		return local(orig)
	}

	for _, re := range f.ts.Reexports {
		if re.As != name {
			continue
		}

		mod := r.resolveModule(p, re.Source)
		if re.Namespace {
			return r.namespaceTarget(mod, path, seen)
		}

		return r.exportTarget(mod, re.Name, path, seen)
	}

	if name == "default" {
		if f.ts.DefaultName != "" {
			return local(f.ts.DefaultName)
		}
		return tsTarget{path: p, isDefault: true}, f.tsDefault, path, f.ts.HasDefault
	}

	if v, ok := f.tsName(name, pos{}); ok && v.exported {
		return tsTarget{path: p, name: name, at: v.at}, v, path, true
	}

	for _, src := range f.ts.ExportAll {
		if t, v, rest, ok := r.exportTarget(r.resolveModule(p, src), name, path, seen); ok {
			return t, v, rest, true
		}
	}

	return tsTarget{}, tsName{}, nil, false
}
