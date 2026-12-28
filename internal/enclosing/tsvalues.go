package enclosing

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
)

// TypeScript values modules export: a member call on an imported name,
// x.m(), reaches only what x holds. That is a namespace's exports, an
// object literal's own properties, or the methods of the class it is an
// instance of. Any other value (a call's result without a declared type,
// a conditional) is unknown, and a call on it is left out, not matched by
// name.
//
// A CommonJS module's exports are followed when one statement at the top of
// the file sets them: module.exports = (or TypeScript's export =) an object
// literal, a new expression, another module's require, or the name of a
// value; or by exports.x = y, for y a name. Exports set twice, in a
// condition or a function, by Object.assign or Object.defineProperty, or to
// a call's result stay unknown, as does a function written in place
// (exports.x = () => {}).
//
// A write to an exported object after it is made (api.x = y, Object.assign,
// delete) is followed when it is the only one, at the top of the file and of
// a name; any other makes the members it may change unknown. Writes from
// another file, through another name of the object, or to a field of a
// field aren't seen. A constructor returning another object isn't read, and
// spelling is taken at its word: require is the module loader, and
// module.exports is written without spaces.
//
// A field holding a function is told by its name and the imports of the
// class's file, not its value (see mayHold). Calling what a module doesn't
// export (a private function, a CommonJS instance's method on import()'s
// result) is taken for a call that works. Which package or loader hook
// (jest.mock) may stand in for a module isn't read.

// tsVar is what a top-level TypeScript variable, namespace or default
// export holds.
type tsVar struct {
	// binding has the types its value may have, as for a local.
	binding
	// object reports an object literal or a namespace, and props what its
	// properties that can be told hold, by name.
	object bool
	props  map[string]tsProp
	// made is the class of a new expression, the variable's first value.
	// Unless it is set again, that says more than a declared interface.
	made []call
	// alias is the name in its file of the value a module exports:
	// module.exports = api.
	alias string
	// exact reports a value made by new, not only declared as its type:
	// not a subclass's.
	exact bool
	// replaces reports module.exports set to another object, which exports
	// no longer names.
	replaces bool
}

// tsWrite is a write to a member of a TypeScript value: the member's name,
// "" when it may be any, and the name of the value written, "" when that
// can't be told or the write isn't at the top of the file.
type tsWrite struct {
	member, value string
	at            pos
}

// tsLoad is a module a value is loaded from: by import(), whose default is
// a CommonJS module's exports, or require, and whether the value is the
// module's default.
type tsLoad struct {
	source     string
	dynamic    bool
	defaultOne bool
}

// commonExports is the name f.tsVars has a CommonJS module's
// module.exports, or a TypeScript one's export =, under.
const commonExports = "module.exports"

// tsProp is what an object's property holds: the value name names in the
// object's file, or the function declared at at.
type tsProp struct {
	name string
	at   pos
}

// readTSVars records in f.tsVars what the node n, of type t, declares at
// the top of a TypeScript file.
func readTSVars(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	switch t {
	case "variable_declarator":
		name := n.ChildByFieldName("name", lang)
		if name == nil || name.Type(lang) != "identifier" || !inModule(n.Parent(), lang) {
			return
		}

		v := readTSVar(n.ChildByFieldName("value", lang), n.ChildByFieldName("type", lang), lang, src)
		v.at = startPos(n)
		f.tsVars = appendTo(f.tsVars, name.Text(src), v)

	case "export_statement": // export default { list }, export default new Store()
		if syntax.HasToken(n, "=", lang) { // export = api
			if cs := namedChildren(n); len(cs) == 1 {
				f.addCommonExports(n, cs[0], lang, src)
			}
			return
		}

		value := n.ChildByFieldName("value", lang)
		if value == nil || !syntax.HasToken(n, "default", lang) {
			return
		}

		v := readTSVar(value, nil, lang, src)
		v.at = startPos(n)
		f.tsVars = appendTo(f.tsVars, "default", v)

	case "import_require_clause": // import utils = require('./utils')
		cs := namedChildren(n)
		if len(cs) == 2 && cs[0].Type(lang) == "identifier" && cs[1].Type(lang) == "string" {
			v := tsVar{module: imports.TSSource(cs[1], src), at: startPos(n)}
			f.tsVars = appendTo(f.tsVars, cs[0].Text(src), v)
		}

	case "assignment_expression", "augmented_assignment_expression": // module.exports = { list }
		left, right := n.ChildByFieldName("left", lang), n.ChildByFieldName("right", lang)
		if left == nil || right == nil {
			return
		}

		if t == "assignment_expression" && left.Type(lang) == "member_expression" && left.Text(src) == commonExports {
			f.addCommonExports(n, right, lang, src)
			return
		}

		if vs := f.tsVars[commonExports]; t == "assignment_expression" && left.Text(src) == "exports" && right.Text(src) == commonExports && len(vs) > 0 && inModule(n, lang) {
			vs[0].replaces = false // exports = module.exports
			return
		}

		value := right
		if t != "assignment_expression" {
			value = nil // api.list ||= list
		}

		if obj, member, ok := memberOf(left, lang, src); ok { // exports.list = list
			f.addWrite(n, obj, member, value, lang, src)
		}

	case "unary_expression": // delete api.list
		if obj, member, ok := memberOf(n.ChildByFieldName("argument", lang), lang, src); ok && syntax.HasToken(n, "delete", lang) {
			f.addWrite(n, obj, member, nil, lang, src)
		}

	case "call_expression":
		fn, args := n.ChildByFieldName("function", lang), namedChildren(n.ChildByFieldName("arguments", lang))
		if fn == nil || len(args) < 2 {
			return
		}

		switch fn.Text(src) {
		case "Object.assign", "Object.defineProperties": // may set any member
			f.addWrite(n, args[0], "", nil, lang, src)
		case "Object.defineProperty":
			member := stringKey(args[1], lang, src)
			if member != "__esModule" { // compiled TypeScript's mark
				f.addWrite(n, args[0], member, nil, lang, src)
			}
		}

	case "internal_module": // namespace Users { export function list() {} }
		name, body := n.ChildByFieldName("name", lang), n.ChildByFieldName("body", lang)
		if name == nil || name.Type(lang) != "identifier" || !inModule(n, lang) {
			return
		}

		props := namespaceProps(body, lang, src)
		if vs := f.tsVars[name.Text(src)]; len(vs) == 1 && vs[0].object {
			maps.Copy(vs[0].props, props) // namespaces of one name merge
			return
		}

		f.tsVars = appendTo(f.tsVars, name.Text(src), tsVar{object: true, props: props})
	}
}

// isCommonExports reports whether the expression n is a CommonJS module's
// exports object.
func isCommonExports(n *node, src []byte) bool {
	return n != nil && (n.Text(src) == "exports" || n.Text(src) == commonExports)
}

// addCommonExports records that the node n sets what f exports to value,
// unknown when n isn't a statement at the top of the file. Assignments
// chained with n may set exports to the same value.
func (f *parsedFile) addCommonExports(n, value *node, lang *gotreesitter.Language, src []byte) {
	at := startPos(n)
	if f.shadows("module", at.line, at.col) {
		return // a parameter's
	}

	outer := outerAssignment(n, lang)
	linked := false
	for a := outer; a != nil && a.Type(lang) == "assignment_expression"; a = a.ChildByFieldName("right", lang) {
		if left := a.ChildByFieldName("left", lang); left != nil && left.Text(src) == "exports" {
			linked = true
		}
	}

	for value.Type(lang) == "assignment_expression" && value.ChildByFieldName("right", lang) != nil {
		value = value.ChildByFieldName("right", lang)
	}

	vs := f.tsVars[commonExports]
	if value.Text(src) == "exports" && inModule(outer, lang) && (len(vs) == 0 || !vs[0].replaces) {
		return // module.exports = exports: what it is already
	}

	v := tsVar{}
	switch {
	case !inModule(outer, lang):
	case value.Type(lang) == "identifier":
		v.alias = value.Text(src)
	default:
		v = readTSVar(value, nil, lang, src)
	}

	v.at, v.replaces = at, !linked
	f.tsVars = appendTo(f.tsVars, commonExports, v)
}

// memberOf returns the object the expression n reads a member of, and the
// member's name, "" when it is computed.
func memberOf(n *node, lang *gotreesitter.Language, src []byte) (*node, string, bool) {
	if n == nil {
		return nil, "", false
	}

	obj := n.ChildByFieldName("object", lang)
	switch n.Type(lang) {
	case "member_expression":
		if name := n.ChildByFieldName("property", lang); obj != nil && name != nil {
			return obj, name.Text(src), true
		}
	case "subscript_expression":
		return obj, stringKey(n.ChildByFieldName("index", lang), lang, src), obj != nil
	}

	return nil, "", false
}

// stringKey returns the member name the expression n spells as a string,
// "" for any other expression or a string with escapes.
func stringKey(n *node, lang *gotreesitter.Language, src []byte) string {
	if n == nil || n.Type(lang) != "string" || strings.Contains(n.Text(src), "\\") {
		return ""
	}

	return strings.Trim(n.Text(src), "'\"")
}

// outerAssignment returns the outermost of the assignments chained around
// n: exports = module.exports = {}, exports.a = exports.b = b.
func outerAssignment(n *node, lang *gotreesitter.Language) *node {
	for p := n.Parent(); p != nil && p.Type(lang) == "assignment_expression"; p = p.Parent() {
		n = p
	}

	return n
}

// addWrite records that the node n sets a member of the value obj names to
// value, nil when it can't be told; see tsWrite.
func (f *parsedFile) addWrite(n, obj *node, member string, value *node, lang *gotreesitter.Language, src []byte) {
	atTop := inModule(outerAssignment(n, lang), lang)
	w := tsWrite{member: member, at: startPos(n)}
	if atTop && value != nil && value.Type(lang) == "identifier" {
		w.value = value.Text(src)
	}

	name := obj.Text(src)
	switch {
	case isCommonExports(obj, src):
		root, _, _ := strings.Cut(name, ".")
		vs := f.tsVars[commonExports]
		if f.shadows(root, w.at.line, w.at.col) || (name == "exports" && len(vs) > 0 && vs[0].replaces) {
			return // a wrapper's parameter, or an object nothing exports
		}

		if len(vs) == 0 {
			f.tsVars = appendTo(f.tsVars, commonExports, tsVar{object: true, props: map[string]tsProp{}})
			vs = f.tsVars[commonExports]
		}

		if vs[0].object && atTop && member != "" {
			// In order, as the file runs. No declaration starts at a
			// write: without a name, the member is unknown.
			vs[0].props[member] = tsProp{name: w.value, at: w.at}
			return
		}
		name = commonExports

	case obj.Type(lang) != "identifier":
		return
	}

	f.writes = appendTo(f.writes, name, w)
}

// writesTo returns the writes in f that may set member of its top-level
// value name, those through module.exports included.
func (f *parsedFile) writesTo(name, member string) []tsWrite {
	names := []string{name}
	if vs := f.tsVars[commonExports]; len(vs) == 1 && vs[0].alias == name {
		names = append(names, commonExports)
	}

	var out []tsWrite
	for _, n := range names {
		for _, w := range f.writes[n] {
			if _, locals := f.nearest(n, w.at); locals == 0 && (w.member == "" || w.member == member) {
				out = append(out, w)
			}
		}
	}

	return out
}

// inModule reports whether the TypeScript node n is a statement at the top
// of its file, or the expression or exported or ambient (declare)
// declaration of one.
func inModule(n *node, lang *gotreesitter.Language) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Type(lang) {
		case "program":
			return true
		case "export_statement", "ambient_declaration", "expression_statement":
		default:
			return false
		}
	}

	return false
}

// loadedModule returns the module a TypeScript or JavaScript value loads,
// whose exports are then its members: require('m') or await import('m'),
// and whether by the latter. It returns "" for any other value, a promise of
// a module included.
func loadedModule(v *node, lang *gotreesitter.Language, src []byte) (string, bool) {
	if v == nil {
		return "", false
	}

	switch v.Type(lang) {
	case "await_expression":
		return dynamicImport(v, lang, src)
	case "call_expression":
		fn, args := v.ChildByFieldName("function", lang), namedChildren(v.ChildByFieldName("arguments", lang))
		if fn != nil && fn.Text(src) == "require" && len(args) == 1 && args[0].Type(lang) == "string" {
			return imports.TSSource(args[0], src), false
		}
	}

	return "", false
}

// thenModule returns the module the first parameter of fn, a function, is
// given: import('m').then((m) => ...). It returns "" for any other function.
func thenModule(fn *node, lang *gotreesitter.Language, src []byte) string {
	args := fn.Parent()
	if args == nil || args.Type(lang) != "arguments" || args.Parent() == nil {
		return ""
	}

	then := args.Parent().ChildByFieldName("function", lang)
	if first := namedChildren(args)[0]; then == nil || then.Type(lang) != "member_expression" || startPos(first) != startPos(fn) {
		return ""
	}

	obj, prop := then.ChildByFieldName("object", lang), then.ChildByFieldName("property", lang)
	if obj == nil || obj.Type(lang) != "call_expression" || prop == nil || prop.Text(src) != "then" {
		return ""
	}

	mod, _ := dynamicImport(obj, lang, src)

	return mod
}

// readTSVar reads the value v, or nil, of a variable with the type
// annotation ann, or nil.
func readTSVar(v, ann *node, lang *gotreesitter.Language, src []byte) tsVar {
	var cast *node
	for v != nil {
		t := v.Type(lang)
		if t != "as_expression" && t != "satisfies_expression" && t != "parenthesized_expression" {
			break
		}

		cs := namedChildren(v)
		if len(cs) == 0 {
			break
		}

		if t == "as_expression" && cast == nil && len(cs) == 2 { // not as const
			cast = cs[1]
		}
		v = cs[0]
	}

	if v != nil && v.Type(lang) == "object" {
		return tsVar{object: true, props: objectProps(v, lang, src)}
	}

	if ann == nil {
		ann = cast
	}

	types := tsValueClass(v, lang, src)
	var made []call
	if v != nil && v.Type(lang) == "new_expression" {
		made = types
	}

	if ann != nil {
		return tsVar{types: classesOf(famJS, ann, lang, src), annotated: true, made: made}
	}

	if mod, dynamic := loadedModule(v, lang, src); mod != "" {
		return tsVar{module: mod, dynamic: dynamic}
	}

	if types == nil && v != nil {
		types = valueTypes(v, lang, src)
	}

	return tsVar{types: types, made: made}
}

// objectProps returns what the properties of the object literal obj hold.
// A spread or a computed name may replace any property before it, which
// then can't be told.
func objectProps(obj *node, lang *gotreesitter.Language, src []byte) map[string]tsProp {
	props := map[string]tsProp{}
	for _, c := range namedChildren(obj) {
		var key *node
		prop := tsProp{at: startPos(c)}

		switch c.Type(lang) {
		case "shorthand_property_identifier":
			key, prop.name = c, c.Text(src)
		case "pair":
			key = c.ChildByFieldName("key", lang)
			if v := c.ChildByFieldName("value", lang); v != nil && v.Type(lang) == "identifier" {
				prop.name = v.Text(src)
			}
		case "method_definition":
			key = c.ChildByFieldName("name", lang)
		}

		if key == nil || key.Type(lang) == "computed_property_name" {
			clear(props)
			continue
		}

		// A quoted name keeps its quotes here: no member call spells it.
		props[key.Text(src)] = prop
	}

	return props
}

// propsAround returns the properties of the object literal that holds the
// member n, read once for all of its members.
func (f *parsedFile) propsAround(n *node, lang *gotreesitter.Language, src []byte) map[string]tsProp {
	obj := n.Parent()
	if obj == nil || obj.Type(lang) != "object" {
		return nil
	}

	at := startPos(obj)
	if props, ok := f.objects[at]; ok {
		return props
	}

	if f.objects == nil {
		f.objects = map[pos]map[string]tsProp{}
	}
	f.objects[at] = objectProps(obj, lang, src)

	return f.objects[at]
}

// namespaceProps returns the functions and classes the body of a TypeScript
// namespace exports.
func namespaceProps(body *node, lang *gotreesitter.Language, src []byte) map[string]tsProp {
	props := map[string]tsProp{}
	for _, s := range namedChildren(body) {
		if s.Type(lang) != "export_statement" {
			continue
		}

		d := s.ChildByFieldName("declaration", lang)
		if d == nil {
			continue
		}

		decls := []*node{d}
		if t := d.Type(lang); t == "lexical_declaration" || t == "variable_declaration" {
			decls = namedChildren(d)
		}

		for _, d := range decls {
			if name := d.ChildByFieldName("name", lang); name != nil {
				props[name.Text(src)] = tsProp{at: startPos(d)}
			}
		}
	}

	return props
}

// tsVar returns what f's top-level name holds. It reports false when that
// can't be told: the name is declared twice, or set again to a value of
// another type or another object. In TypeScript the type of let s = new
// Store() stays Store whatever is assigned.
func (f *parsedFile) tsVar(name string) (tsVar, bool) {
	vs := f.tsVars[name]
	if len(vs) != 1 {
		return tsVar{}, false
	}

	v := vs[0]
	if !slices.ContainsFunc(f.assigns[name], func(at pos) bool {
		_, n := f.nearest(name, at)
		return n == 0 // the file's own, not a local
	}) {
		if len(v.made) > 0 {
			v.types, v.exact = v.made, true
		}

		return v, true
	}

	typed := !v.object && v.module == "" && slices.Contains([]string{".ts", ".tsx"}, path.Ext(f.path))

	return v, v.annotated || typed
}

// readLoad records the module the object of the member expression fn, whose
// text is q, is loaded from where it is used: require('m').f(),
// (await import('m')).default.f().
func (f *parsedFile) readLoad(fn *node, q string, lang *gotreesitter.Language, src []byte) {
	if !strings.Contains(q, "require") && !strings.Contains(q, "import") {
		return
	}

	obj := unparen(fn.ChildByFieldName("object", lang), lang)
	of, member, ok := memberOf(obj, lang, src)
	if ok && member == "default" {
		obj = unparen(of, lang)
	}

	source, dynamic := loadedModule(obj, lang, src)
	if source == "" {
		return
	}

	if f.loads == nil {
		f.loads = map[string]tsLoad{}
	}
	f.loads[q] = tsLoad{source: source, dynamic: dynamic, defaultOne: ok && member == "default"}
}

// loadOf returns the module q, what a member is read from at p in the
// TypeScript or JavaScript file f, was loaded from: a variable, or its
// default. It reports false when it is anything else or set again.
func (f *parsedFile) loadOf(q string, p pos) (tsLoad, bool) {
	if l, ok := f.loads[q]; ok {
		return l, true
	}

	name, isDefault := strings.CutSuffix(q, ".default")
	b, n := f.nearest(name, p)
	if n == 0 {
		v, ok := f.tsVar(name)
		if !ok {
			return tsLoad{}, false
		}
		b = v.binding
	} else if n > 1 || slices.ContainsFunc(f.assigns[name], func(at pos) bool {
		o, k := f.nearest(name, at)
		return k > 0 && o.scope == b.scope
	}) {
		return tsLoad{}, false
	}

	return tsLoad{source: b.module, dynamic: b.dynamic, defaultOne: isDefault}, b.module != ""
}

// commonModule returns the module whose exports f exports as its own:
// module.exports = require('./lib'), or the name of a variable loaded so.
// It returns "" for any other, or when f sets a member of them.
func (f *parsedFile) commonModule() string {
	v, ok := f.tsVar(commonExports)
	if ok && v.alias != "" && len(f.writes[v.alias]) == 0 {
		v, ok = f.tsVar(v.alias)
	}

	if !ok || len(f.writes[commonExports]) > 0 {
		return ""
	}

	return v.module
}

// commonValue returns the declarations of the value module p sets
// module.exports to, none when that can't be told, and whether p sets it.
// seen are the names findExport looked up, so modules exporting each other
// end the search.
func (r *related) commonValue(p string, seen map[string]bool) ([]decl, bool) {
	f := r.file(p, false)
	if f == nil || len(f.tsVars[commonExports]) == 0 {
		return nil, false
	}

	key := p + "\x00" + commonExports
	if seen[key] || len(seen) > maxExportDepth {
		return nil, true
	}
	seen[key] = true

	if source := f.commonModule(); source != "" {
		if ds, common := r.commonValue(r.resolveModule(p, source), seen); common {
			return ds, true
		}
		// An ES module's: objectMembers looks in it.
	}

	v, ok := f.tsVar(commonExports)
	switch {
	case !ok:
		return nil, true
	case v.alias != "":
		return r.findLocal(p, f, v.alias, refHolder, seen), true
	}

	return []decl{{path: p, name: commonExports, topLevel: true}}, true
}

// loadedValue returns what q, what a member is read from at p in from, is
// when it was loaded from a module of the repository (see loadedModule):
// the module whose exports are its members, or the declarations of the one
// value it is, none when that can't be told. It reports false for any other.
func (r *related) loadedValue(from *parsedFile, q string, p pos) (string, []decl, bool) {
	if from.ts == nil {
		return "", nil, false
	}

	l, ok := from.loadOf(q, p)
	if !ok {
		return "", nil, false
	}

	// The last of those that only export another.
	mod := r.resolveModule(from.path, l.source)
	seen := map[string]bool{}
	forwarded := false
	for mod != "" && !seen[mod] {
		seen[mod] = true

		source := r.files[mod].commonModule()
		if source == "" {
			break
		}

		next := r.resolveModule(mod, source)
		if next == "" {
			break // a package's: mod's exports are unknown
		}
		mod, forwarded = next, true
	}

	if mod == "" {
		return "", nil, false
	}

	ds, common := r.commonValue(mod, map[string]bool{})
	switch {
	case common && l.defaultOne && !l.dynamic:
		return "", nil, false // the member default of what it exports
	case common:
		return "", ds, true
	case l.defaultOne && l.dynamic && forwarded:
		return mod, nil, true // what the CommonJS module exports: all of mod's
	case l.defaultOne:
		return "", r.findExport(mod, "default", refHolder, map[string]bool{}), true
	}

	return mod, nil, true
}

// thisMembers returns the declarations c, a call on this in a method of a
// TypeScript object literal, names among the object's own properties.
func (r *related) thisMembers(c call, from *parsedFile) []decl {
	if c.qualifier != "this" {
		return nil
	}

	s, ok := from.thisAt(pos{c.line, c.col})
	if !ok {
		return nil
	}

	prop, ok := s.props[c.name]
	if !ok {
		return nil
	}

	if prop.name != "" {
		if from.shadows(prop.name, prop.at.line, prop.at.col) {
			return nil // a parameter or local
		}
		return r.findLocal(from.path, from, prop.name, c.kind, map[string]bool{})
	}

	return from.declaredAt(prop.at, c)
}

// declaredAt returns f's declarations of c's name, of the kind c names,
// that start at at.
func (f *parsedFile) declaredAt(at pos, c call) []decl {
	var out []decl
	for _, d := range f.decls {
		if d.at == at && d.name == c.name && (c.kind != refType || d.isType) {
			out = append(out, d)
		}
	}

	return out
}

// staticResult returns the types a TypeScript class's static method c,
// called in f, declares to return (static get(): Session). None when c's
// qualifier isn't a class f declares or imports.
func (r *related) staticResult(c call, f *parsedFile) []ref {
	if f.ts == nil || c.qualifier == "" {
		return nil
	}

	ds, ok := r.resolveImport(call{name: c.qualifier, kind: refType}, f)
	if !ok || len(ds) != 1 || ds[0].open {
		return nil
	}

	cf := r.file(ds[0].path, false)
	if cf == nil {
		return nil
	}

	var methods []decl
	for _, d := range cf.decls {
		if d.callable && d.static && d.name == c.name && ds[0].declares(d) {
			methods = append(methods, d)
		}
	}

	if len(methods) != 1 || len(methods[0].results) == 0 {
		return nil
	}

	var out []ref
	for _, t := range methods[0].results[0] {
		out = append(out, ref{t, cf})
	}

	return out
}

// loadedMembers returns the declarations the member call c in from names
// in the module its qualifier was loaded from, and whether it was loaded
// from one of the repository: a member it doesn't have is then unknown.
func (r *related) loadedMembers(c call, from *parsedFile) ([]decl, bool) {
	mod, ds, ok := r.loadedValue(from, c.qualifier, pos{c.line, c.col})
	if mod == "" {
		return r.objectMembers(ds, c, map[string]bool{}), ok
	}

	return r.findExport(mod, c.name, c.kind, map[string]bool{}), true
}

// readReceiver reads n, the receiver of the TypeScript method call c, into
// c.root, and spells c.qualifier as dotted names (lib.client for
// lib?.client, (lib.client)! and lib['client']) when it is only that. Any
// other qualifier stays as written: a call's result, a computed member, an
// awaited value, which may be another one than what is awaited. A receiver
// cast to a type, or made by new, has no root: that type is what tells its
// methods. satisfies only checks a value's type, so what it checks is read.
func (c *call) readReceiver(n *node, lang *gotreesitter.Language, src []byte) {
	var names []string // from the end
	dotted, called := true, false

	for n != nil {
		switch n.Type(lang) {
		case "identifier", "this":
			c.root, c.rootCalled = n.Text(src), called
			if dotted {
				names = append(names, c.root)
				slices.Reverse(names)
				c.qualifier = strings.Join(names, ".")
			}
			return

		case "parenthesized_expression", "non_null_expression", "satisfies_expression", "await_expression":
			dotted = dotted && n.Type(lang) != "await_expression"

			cs := namedChildren(n)
			if len(cs) == 0 {
				return
			}
			n = cs[0]

		case "call_expression":
			dotted, called = false, true
			n = n.ChildByFieldName("function", lang)

		default:
			obj, member, ok := memberOf(n, lang, src)
			if !ok {
				return
			}

			// this.#client, but not this['#client'], which is another member.
			private := n.Type(lang) == "member_expression" && strings.HasPrefix(member, "#")
			dotted = dotted && (private || syntax.IsIdent(member))
			called = false
			names = append(names, member)
			n = obj
		}
	}
}

// firstName returns the name c's qualifier starts with: its root, or, for a
// call without one, what is before the first dot.
func (c call) firstName() string {
	if c.root != "" {
		return c.root
	}

	first, _, _ := strings.Cut(c.qualifier, ".")
	return first
}

// importedQualifier returns the import that binds the first name of c's
// qualifier in the TypeScript file f, when no parameter or
// local of that name hides it.
func (f *parsedFile) importedQualifier(c call) (imports.TSImport, bool) {
	if f.ts == nil || c.qualifier == "" {
		return imports.TSImport{}, false
	}

	first := c.firstName()
	imp, ok := f.ts.Imports[first]
	if !ok || (c.line > 0 && f.shadows(first, c.line, c.col)) {
		return imports.TSImport{}, false
	}

	return imp, true
}

// tsQualifier resolves q, what a member is read from in the file from: to
// the module whose namespace it names (ns, or ns.sub), or else to the
// declarations of the value it names (x, or ns.x). Neither, when it can't
// tell.
func (r *related) tsQualifier(from *parsedFile, q string) (string, []decl) {
	if q == "exports" || q == commonExports { // the module's own
		ds, _ := r.commonValue(from.path, map[string]bool{})
		return "", ds
	}

	parts := strings.Split(q, ".")
	imp, ok := from.ts.Imports[parts[0]]
	if !ok {
		if len(parts) == 1 {
			return "", exported(from, q, refHolder)
		}
		return "", nil
	}

	mod := r.resolveModule(from.path, imp.Source)
	if imp.Name == "*" {
		parts = parts[1:]
	} else {
		parts[0] = imp.Name
	}

	for i, name := range parts {
		if mod == "" {
			return "", nil
		}

		ns, ok := r.exportedNamespace(mod, name, map[string]bool{})
		switch {
		case ok:
			mod = ns
		case i == len(parts)-1:
			return "", r.findExport(mod, name, refHolder, map[string]bool{})
		default:
			return "", nil // a value's field
		}
	}

	return mod, nil
}

// exportedNamespace returns the module whose namespace module p exports as
// name (export * as name from, or import * as name and export { name }),
// "" for one outside the repository, and whether it is a namespace. It
// follows re-exports as findExport does.
func (r *related) exportedNamespace(p, name string, seen map[string]bool) (string, bool) {
	if seen[p+"\x00"+name] || len(seen) > maxExportDepth {
		return "", false
	}
	seen[p+"\x00"+name] = true

	f := r.file(p, false)
	if f == nil || f.ts == nil {
		return "", false
	}

	follow := func(source, name string, namespace bool) (string, bool) {
		mod := r.resolveModule(p, source)
		if namespace || mod == "" {
			return mod, namespace
		}
		return r.exportedNamespace(mod, name, seen)
	}

	local := name
	if orig, ok := f.ts.LocalExports[name]; ok {
		local = orig
	} else if name == "default" {
		local = f.ts.DefaultName
	}

	if local != "" && local != name {
		imp, ok := f.ts.Imports[local]
		if !ok || len(exported(f, local, refHolder)) > 0 {
			return "", false
		}
		return follow(imp.Source, imp.Name, imp.Name == "*")
	}

	if imp, ok := f.ts.Imports[name]; ok && f.ts.LocalExports[name] == name {
		return follow(imp.Source, imp.Name, imp.Name == "*")
	}

	for _, re := range f.ts.Reexports {
		if re.As == name {
			return follow(re.Source, re.Name, re.Namespace)
		}
	}

	if name == "default" || len(exported(f, name, refHolder)) > 0 {
		return "", false
	}

	for _, src := range f.ts.ExportAll {
		if ns, ok := follow(src, name, false); ok {
			return ns, true
		}
	}

	return "", false
}

// objectMembers returns the declarations c, a member of the top-level
// objects or namespaces objs, names: a function declared in one, or what a
// property naming another value (const api = { list }) refers to in the
// object's file, not the file imported from. A member of a module exported
// as the object, with other members set, is that module's. seen are the
// objects looked in, so modules exporting each other end the search.
func (r *related) objectMembers(objs []decl, c call, seen map[string]bool) []decl {
	var out []decl
	for _, o := range objs {
		f := r.file(o.path, false)
		if f == nil || o.open {
			continue // an interface sharing the value's name
		}

		v, ok := f.tsVar(o.name)
		key := o.path + "\x00" + o.name
		if !ok || seen[key] {
			continue
		}
		seen[key] = true

		prop, ok := v.props[c.name]
		ws := f.writesTo(o.name, c.name)
		if len(ws) == 0 && v.module != "" {
			mod := r.resolveModule(o.path, v.module)
			if ds, common := r.commonValue(mod, map[string]bool{}); common {
				out = append(out, r.objectMembers(ds, c, seen)...)
			} else if mod != "" {
				out = append(out, r.findExport(mod, c.name, c.kind, map[string]bool{})...)
			}
			continue
		}

		if len(ws) > 0 {
			prop, ok = tsProp{name: ws[0].value}, len(ws) == 1 && ws[0].member != "" && ws[0].value != ""
		}

		if !ok {
			continue
		}

		if prop.name != "" {
			out = append(out, r.findLocal(o.path, f, prop.name, c.kind, map[string]bool{})...)
			continue
		}

		out = append(out, f.declaredAt(prop.at, c)...)
	}

	return out
}

// heldValue is what is known of a value another module exports.
type heldValue struct {
	// types are the types it may have: an instance's class, or, when
	// static, the class it is.
	types         []ref
	exact, static bool
	// replaced reports a field read from it that its file sets again.
	replaced bool
	// holders are its declarations, none for a field read from it.
	holders []decl
}

// importedValue returns what the value that q, a name or a chain of field
// reads on one, reads from f's imports on line is. It has no types when
// that can't be told, or for an object literal, whose members resolveImport
// finds.
func (r *related) importedValue(f *parsedFile, line int, q string) heldValue {
	parts := strings.Split(q, ".")
	var ds []decl

	// The name itself, or a namespace's export: ns.store.
	read := 0
	for read < len(parts) && len(ds) == 0 {
		read++
		_, ds = r.tsQualifier(f, strings.Join(parts[:read], "."))
	}

	v := r.holderValue(ds)
	if len(v.types) == 0 || read == len(parts) {
		return v
	}

	types, _ := r.fieldsTypes(v.types, parts[read:], f, line)

	return heldValue{types: types, replaced: r.overwritten(v.holders, parts[read])}
}

// holderValue returns what the value ds declare is, as importedValue does.
func (r *related) holderValue(ds []decl) heldValue {
	// An interface may share a value's name.
	if len(ds) > 1 {
		ds = slices.DeleteFunc(slices.Clone(ds), func(d decl) bool { return d.open })
	}

	if len(ds) != 1 || ds[0].open {
		return heldValue{}
	}

	d := ds[0]
	vf := r.file(d.path, false)
	if vf == nil {
		return heldValue{}
	}

	if d.isType {
		return heldValue{
			types:   []ref{{call{name: d.name, kind: refType}, vf}},
			exact:   true,
			static:  true,
			holders: ds,
		}
	}

	if v, ok := vf.tsVar(d.name); ok && !v.object {
		return heldValue{
			types:   r.bindingTypes(v.binding, vf),
			exact:   v.exact,
			holders: ds,
		}
	}

	return heldValue{}
}

// changed reports whether the method name of rc, an imported value, may not
// be its class's: the value, or the method, is set again.
func (r *related) changed(rc receiver, name string) bool {
	return rc.replaced || r.overwritten(rc.holders, name)
}

// overwritten reports whether a file sets the member name of one of
// holders, values it declares, itself.
func (r *related) overwritten(holders []decl, name string) bool {
	return slices.ContainsFunc(holders, func(o decl) bool {
		f := r.file(o.path, false)
		return f != nil && len(f.writesTo(o.name, name)) > 0
	})
}

// sameSide returns ds without the class methods a call on rc can't reach:
// an instance's when rc is the class itself, else static ones.
func (rc receiver) sameSide(ds []decl) []decl {
	return slices.DeleteFunc(slices.Clone(ds), func(d decl) bool {
		return !d.isType && d.owner != "" && d.static != rc.static
	})
}

// provenMethods returns the methods of ds that a value of rc's types is
// known to have: one they or their supertypes declare, one of a class that
// extends or implements them, or a function a field of theirs may hold, as
// far as the class's own file tells (see mayHold).
func (r *related) provenMethods(rc receiver, ds []decl) []decl {
	return slices.DeleteFunc(slices.Clone(ds), func(d decl) bool {
		return !slices.ContainsFunc(rc.chains, func(ch chain) bool {
			return slices.ContainsFunc(ch.decls(), func(o decl) bool {
				return o.declares(d) || (d.owner == "" && d.topLevel && !o.open && r.mayHold(o, nil, d))
			}) ||
				slices.ContainsFunc(ch.levels[0], func(o decl) bool { return r.subtypeOf(d, o) })
		})
	})
}
