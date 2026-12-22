package enclosing

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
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
// (exports.x = () => {}). Which package or loader hook (jest.mock) may stand
// in for a module isn't read.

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
		if imports.HasToken(n, "=", lang) { // export = api
			if cs := namedChildren(n); len(cs) == 1 {
				f.addCommonExports(n, cs[0], lang, src)
			}
			return
		}

		value := n.ChildByFieldName("value", lang)
		if value == nil || !imports.HasToken(n, "default", lang) {
			return
		}

		v := readTSVar(value, nil, lang, src)
		v.at = startPos(n)
		f.tsVars = appendTo(f.tsVars, "default", v)

	case "import_require_clause": // import utils = require('./utils')
		cs := namedChildren(n)
		if len(cs) == 2 && cs[0].Type(lang) == "identifier" && cs[1].Type(lang) == "string" {
			v := tsVar{module: strings.Trim(cs[1].Text(src), "'\""), at: startPos(n)}
			f.tsVars = appendTo(f.tsVars, cs[0].Text(src), v)
		}

	case "assignment_expression": // module.exports = { list }
		left, right := n.ChildByFieldName("left", lang), n.ChildByFieldName("right", lang)
		switch {
		case left == nil || right == nil:
		case left.Type(lang) == "subscript_expression": // exports['list'] = list
			obj, name := left.ChildByFieldName("object", lang), left.ChildByFieldName("index", lang)
			if isCommonExports(obj, src) && name != nil && name.Type(lang) == "string" {
				f.addCommonExport(n, strings.Trim(name.Text(src), "'\""), right, lang, src)
			}
		case left.Type(lang) != "member_expression":
		case left.Text(src) == commonExports:
			f.addCommonExports(n, right, lang, src)
		default: // exports.list = list, module.exports.list = list
			obj, name := left.ChildByFieldName("object", lang), left.ChildByFieldName("property", lang)
			if isCommonExports(obj, src) && name != nil {
				f.addCommonExport(n, name.Text(src), right, lang, src)
			}
		}

	case "call_expression":
		fn, args := n.ChildByFieldName("function", lang), namedChildren(n.ChildByFieldName("arguments", lang))
		if fn == nil || len(args) < 2 || !isCommonExports(args[0], src) {
			return
		}

		switch fn.Text(src) {
		case "Object.assign": // may set any member
			f.tsVars = appendTo(f.tsVars, commonExports, tsVar{at: startPos(n)})
		case "Object.defineProperty":
			// Compiled TypeScript marks its modules with __esModule.
			if name := strings.Trim(args[1].Text(src), "'\""); name != "__esModule" {
				f.addCommonExport(n, name, n, lang, src)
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
// unknown when n isn't a statement at the top of the file.
func (f *parsedFile) addCommonExports(n, value *node, lang *gotreesitter.Language, src []byte) {
	v := tsVar{}
	switch {
	case !inModule(n, lang):
	case value.Type(lang) == "identifier":
		v.alias = value.Text(src)
	default:
		v = readTSVar(value, nil, lang, src)
	}

	v.at = startPos(n)
	f.tsVars = appendTo(f.tsVars, commonExports, v)
}

// addCommonExport records that the node n sets the member name of what f
// exports to value.
func (f *parsedFile) addCommonExport(n *node, name string, value *node, lang *gotreesitter.Language, src []byte) {
	if len(f.tsVars[commonExports]) == 0 {
		f.tsVars = appendTo(f.tsVars, commonExports, tsVar{object: true, props: map[string]tsProp{}})
	}

	v := f.tsVars[commonExports][0]
	if !v.object {
		return // a member of a value, such as a class
	}

	prop := tsProp{at: startPos(n)} // no declaration starts there: unknown
	if value.Type(lang) == "identifier" && inModule(n, lang) {
		prop.name = value.Text(src)
	}
	v.props[name] = prop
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
// whose exports are then its members: require('m') or await import('m').
// It returns "" for any other value, a promise of a module included.
func loadedModule(v *node, lang *gotreesitter.Language, src []byte) string {
	if v == nil {
		return ""
	}

	switch v.Type(lang) {
	case "await_expression":
		mod, _ := dynamicImport(v, lang, src)
		return mod
	case "call_expression":
		fn, args := v.ChildByFieldName("function", lang), namedChildren(v.ChildByFieldName("arguments", lang))
		if fn != nil && fn.Text(src) == "require" && len(args) == 1 && args[0].Type(lang) == "string" {
			return strings.Trim(args[0].Text(src), "'\"")
		}
	}

	return ""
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
	if ann != nil {
		out := tsVar{types: classesOf(famJS, ann, lang, src), annotated: true}
		if v != nil && v.Type(lang) == "new_expression" {
			out.made = types
		}

		return out
	}

	if mod := loadedModule(v, lang, src); mod != "" {
		return tsVar{module: mod}
	}

	if types == nil && v != nil {
		types = valueTypes(v, lang, src)
	}

	return tsVar{types: types}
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
			v.types = v.made
		}

		return v, true
	}

	typed := !v.object && v.module == "" && slices.Contains([]string{".ts", ".tsx"}, path.Ext(f.path))

	return v, v.annotated || typed
}

// moduleOf returns the module q, the name a member is read from at p in
// the TypeScript or JavaScript file f, was loaded from (see loadedModule),
// or "" when it is anything else or set again.
func (f *parsedFile) moduleOf(q string, p pos) string {
	if b, n := f.nearest(q, p); n > 0 {
		again := slices.ContainsFunc(f.assigns[q], func(at pos) bool {
			o, k := f.nearest(q, at)
			return k > 0 && o.scope == b.scope
		})
		if n > 1 || again {
			return ""
		}

		return b.module
	}

	v, ok := f.tsVar(q)
	if !ok {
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

	v, ok := f.tsVar(commonExports)
	switch {
	case !ok:
		return nil, true
	case v.alias != "":
		return r.findLocal(p, f, v.alias, refHolder, seen), true
	case v.module != "": // module.exports = require('./lib')
		ds, _ := r.commonValue(r.resolveModule(p, v.module), seen)
		return ds, true
	}

	return []decl{{path: p, name: commonExports, topLevel: true}}, true
}

// loadedFile returns the repository file q, the name a member is read from
// at p in from, was loaded from (see loadedModule), or "": the last of
// those that only export another (module.exports = require('./lib')).
func (r *related) loadedFile(from *parsedFile, q string, p pos) string {
	if from.ts == nil {
		return ""
	}

	source := from.moduleOf(q, p)
	if source == "" {
		return ""
	}

	mod := r.resolveModule(from.path, source)
	seen := map[string]bool{}
	for mod != "" && !seen[mod] {
		seen[mod] = true

		v, ok := r.files[mod].tsVar(commonExports)
		if !ok || v.module == "" {
			break
		}

		next := r.resolveModule(mod, v.module)
		if next == "" {
			break // a package's: mod's exports are unknown
		}
		mod = next
	}

	return mod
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
		if d.callable && d.name == c.name && ds[0].declares(d) {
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
	mod := r.loadedFile(from, c.qualifier, pos{c.line, c.col})
	if mod == "" {
		return nil, false
	}

	if ds, common := r.commonValue(mod, map[string]bool{}); common {
		return r.objectMembers(ds, c), true
	}

	return r.findExport(mod, c.name, c.kind, map[string]bool{}), true
}

// importedQualifier returns the import that binds the first name of c's
// qualifier in the TypeScript file f, when no parameter or local of that
// name hides it.
func (f *parsedFile) importedQualifier(c call) (imports.TSImport, bool) {
	if f.ts == nil || c.qualifier == "" {
		return imports.TSImport{}, false
	}

	first, _, _ := strings.Cut(c.qualifier, ".")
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
// object's file, not the file imported from.
func (r *related) objectMembers(objs []decl, c call) []decl {
	var out []decl
	for _, o := range objs {
		f := r.file(o.path, false)
		if f == nil || o.open {
			continue // an interface sharing the value's name
		}

		v, ok := f.tsVar(o.name)
		if !ok {
			continue
		}

		prop, ok := v.props[c.name]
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

// importedTypes returns the types the value that q, a name or a chain of
// field reads on one, reads from f's imports may have: an instance's
// class, or the class itself for its static methods. None when that can't
// be told, or for an object literal, whose members resolveImport finds.
func (r *related) importedTypes(f *parsedFile, q string) []ref {
	parts := strings.Split(q, ".")
	var ds []decl

	// The name itself, or a namespace's export: ns.store.
	read := 0
	for read < len(parts) && len(ds) == 0 {
		read++
		_, ds = r.tsQualifier(f, strings.Join(parts[:read], "."))
	}

	types := r.holderTypes(ds)
	if len(types) == 0 {
		return nil
	}

	types, _ = r.fieldsTypes(types, parts[read:])

	return types
}

// holderTypes returns the types the value ds declare may have, as
// importedTypes does.
func (r *related) holderTypes(ds []decl) []ref {
	// An interface may share a value's name.
	if len(ds) > 1 {
		ds = slices.DeleteFunc(slices.Clone(ds), func(d decl) bool { return d.open })
	}

	if len(ds) != 1 || ds[0].open {
		return nil
	}

	d := ds[0]
	vf := r.file(d.path, false)
	if vf == nil {
		return nil
	}

	if d.isType {
		return []ref{{call{name: d.name, kind: refType}, vf}}
	}

	if v, ok := vf.tsVar(d.name); ok && !v.object {
		return r.bindingTypes(v.binding, vf)
	}

	return nil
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
