package enclosing

import (
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Type lookups: the types a change uses, the types in the signatures of
// the functions it changes, the types of the fields it reads through this,
// self or a Go receiver, and the members of long type definitions that it
// uses. Like calls, they are found by name; TypeScript also follows imports
// (see tsmodules.go).

type node = gotreesitter.Node

// refKind says what a reference names.
type refKind uint8

const (
	refCall  refKind = iota // a function or constructor call
	refType                 // a type
	refValue                // a value used in a type (TypeScript typeof)
)

// span is a range of lines, 1-based and inclusive.
type span struct{ start, end int }

// member is a field or method of a type, or a validator of a field
// (pydantic's field_validator), with the types its declaration names.
type member struct {
	span
	types []call
	// method reports whether the member is a TypeScript method with a
	// body: unlike a field or a signature (abstract, or an interface's),
	// it can't hold a function declared elsewhere.
	method bool
	// signature reports whether the member is a TypeScript method
	// signature (abstract, or an interface's): a subtype implements it.
	signature bool
	// exact is a field's classes as far as they can be told (classesOf):
	// from its type, or T in = inject(T) or = new T(); see receivers.go.
	exact []call
	// derived reports a TypeScript field whose value a call derives from
	// the class or a function: this.select(...), computed(() => ...),
	// toSignal(this.items$). Not inject(T), signal(0) or new T().
	derived bool
	// instance reports a Python instance field (self.name = ...): it
	// hides a base's member of its name, except a property, which still
	// handles self.name. validated reports a field a validator names,
	// which the class doesn't declare: it hides nothing.
	instance, validated bool
	// property reports a Python property (@property, @name.setter,
	// name = property(...)): a data descriptor, which an instance field
	// doesn't hide.
	property bool
}

// lang families, from spec.family.
const (
	famGo     = "go"
	famPython = "python"
	famRust   = "rust"
	famJS     = "js"
)

// typeRef records, through add, the types the type reference n names, and
// reports whether n was one: its children are then not visited. Names in
// declarations (interface Project, type P = ...) aren't references.
func typeRef(fam string, n *node, lang *gotreesitter.Language, src []byte, add func(call)) bool {
	t := n.Type(lang)
	switch fam {
	case famJS:
		switch t {
		case "type_identifier":
			if !isDeclName(n, lang, "class_declaration", "abstract_class_declaration", "interface_declaration", "type_alias_declaration", "enum_declaration", "type_parameter", "class") {
				add(call{name: n.Text(src), kind: refType})
			}
			return true
		case "nested_type_identifier":
			addQualified(n.ChildByFieldName("module", lang), n.ChildByFieldName("name", lang), src, add)
			return true
		case "type_query":
			if c := n.NamedChild(0); c != nil && c.Type(lang) == "identifier" {
				add(call{name: c.Text(src), kind: refValue})
			}
			return true
		case "class_heritage":
			// A class's base is a value: class C extends Base, or
			// extends ns.Base. Its type arguments are walked on.
			for _, v := range jsBases(n, lang) {
				if c, ok := jsBaseRef(v, lang, src); ok {
					add(c)
				}
			}
		}
	case famGo:
		switch t {
		case "type_identifier":
			if !isDeclName(n, lang, "type_spec", "type_alias", "type_parameter_declaration") {
				add(call{name: n.Text(src), kind: refType})
			}
			return true
		case "qualified_type":
			addQualified(n.ChildByFieldName("package", lang), n.ChildByFieldName("name", lang), src, add)
			return true
		}
	case famRust:
		switch t {
		case "type_identifier":
			if !isDeclName(n, lang, "struct_item", "enum_item", "trait_item", "type_item", "union_item") {
				add(call{name: n.Text(src), kind: refType})
			}
			return true
		case "scoped_type_identifier":
			addQualified(n.ChildByFieldName("path", lang), n.ChildByFieldName("name", lang), src, add)
			return true
		}
	case famPython:
		if t != "type" {
			return false
		}
		// A type hint: every name in it, Optional[list[Team]] included,
		// and forward references in strings.
		var walk func(n *node)
		walk = func(n *node) {
			switch n.Type(lang) {
			case "identifier":
				add(call{name: n.Text(src), kind: refType})
				return
			case "attribute":
				addQualified(n.ChildByFieldName("object", lang), n.ChildByFieldName("attribute", lang), src, add)
				return
			case "string_content":
				add(call{name: n.Text(src), kind: refType})
				return
			}
			for i := 0; i < n.ChildCount(); i++ {
				walk(n.Child(i))
			}
		}
		walk(n)
		return true
	}
	return false
}

// addQualified adds the type name, qualified by the last segment of q
// (models in models.Project, Foo in crate::models::Foo).
func addQualified(q, name *node, src []byte, add func(call)) {
	if name == nil {
		return
	}
	c := call{name: name.Text(src), kind: refType}
	if q != nil {
		c.qualifier = lastSegment(q.Text(src))
	}
	add(c)
}

func lastSegment(s string) string {
	if i := strings.LastIndexAny(s, ".:"); i >= 0 {
		return s[i+1:]
	}
	return s
}

// isDeclName reports whether n is the name of a node of one of the types.
func isDeclName(n *node, lang *gotreesitter.Language, types ...string) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	for _, t := range types {
		if p.Type(lang) == t {
			name := p.ChildByFieldName("name", lang)
			return name != nil && name.StartByte() == n.StartByte()
		}
	}
	return false
}

// typeRefs returns the types n's subtree refers to.
func typeRefs(fam string, n *node, lang *gotreesitter.Language, src []byte) []call {
	if n == nil {
		return nil
	}
	var out []call
	add := func(c call) {
		if isIdent(c.name) {
			out = append(out, c)
		}
	}
	var walk func(n *node)
	walk = func(n *node) {
		if typeRef(fam, n, lang, src, add) {
			return
		}
		for i := 0; i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(n)
	return out
}

// typeQualifier returns the type a call is made on, if its qualifier looks
// like one: Project in Project.model_validate(...) or Foo::new().
func typeQualifier(c call) (call, bool) {
	if c.qualifier == "" || c.kind != refCall {
		return call{}, false
	}
	q := lastSegment(c.qualifier)
	if !isName(q) || !capitalized(q) {
		return call{}, false
	}
	return call{name: q, kind: refType}, true
}

// signature returns the types a use of a declaration yields: a function's
// return types, a class's bases, an alias's type. They are followed one
// step further than the types a change uses: the type of
// const p = store.selected() is in selected's signature.
func signature(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) []call {
	refs := func(fields ...string) []call {
		var out []call
		for _, f := range fields {
			out = append(out, typeRefs(fam, n.ChildByFieldName(f, lang), lang, src)...)
		}
		return out
	}
	childOf := func(types ...string) []call {
		var out []call
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			for _, ct := range types {
				if c.Type(lang) == ct {
					out = append(out, typeRefs(fam, c, lang, src)...)
				}
			}
		}
		return out
	}
	switch fam {
	case famJS:
		switch t {
		case "function_declaration", "method_definition":
			return refs("return_type")
		case "variable_declarator":
			out := refs("type")
			if v := n.ChildByFieldName("value", lang); v != nil {
				out = append(out, typeRefs(fam, v.ChildByFieldName("return_type", lang), lang, src)...)
			}
			return out
		case "class_declaration", "abstract_class_declaration":
			return childOf("class_heritage")
		case "interface_declaration":
			return childOf("extends_type_clause")
		case "type_alias_declaration":
			return refs("value")
		}
	case famGo:
		switch t {
		case "function_declaration", "method_declaration":
			return refs("result")
		case "type_alias":
			return refs("type")
		case "type_spec":
			ty := n.ChildByFieldName("type", lang)
			if ty == nil {
				return nil
			}
			if ty.Type(lang) != "struct_type" {
				return typeRefs(fam, ty, lang, src)
			}
			// Embedded fields.
			var out []call
			for _, fd := range structFields(ty, lang) {
				if fd.ChildByFieldName("name", lang) == nil {
					out = append(out, typeRefs(fam, fd.ChildByFieldName("type", lang), lang, src)...)
				}
			}
			return out
		}
	case famRust:
		switch t {
		case "function_item":
			return refs("return_type")
		case "type_item":
			return refs("type")
		}
	case famPython:
		switch t {
		case "function_definition":
			return refs("return_type")
		case "class_definition":
			sc := n.ChildByFieldName("superclasses", lang)
			if sc == nil {
				return nil
			}
			var out []call
			for i := 0; i < sc.NamedChildCount(); i++ {
				switch b := sc.NamedChild(i); b.Type(lang) {
				case "identifier":
					out = append(out, call{name: b.Text(src), kind: refType})
				case "attribute":
					addQualified(b.ChildByFieldName("object", lang), b.ChildByFieldName("attribute", lang), src, func(c call) { out = append(out, c) })
				}
			}
			return out
		}
	}
	return nil
}

// results returns the classes of the function n's results, by position:
// a Go function's each, a TypeScript or Python function's one.
func results(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) [][]call {
	switch fam {
	case famGo:
		res := n.ChildByFieldName("result", lang)
		if res == nil {
			return nil
		}
		if res.Type(lang) != "parameter_list" {
			return [][]call{classesOf(fam, res, lang, src)}
		}
		var out [][]call
		for _, p := range namedChildren(res) {
			cs := classesOf(fam, p.ChildByFieldName("type", lang), lang, src)
			names := 0
			for i := 0; i < p.ChildCount(); i++ {
				if p.FieldNameForChild(i, lang) == "name" {
					names++
				}
			}
			for range max(names, 1) { // (a, b *Store) is two results
				out = append(out, cs)
			}
		}
		return out
	case famJS:
		rt := n.ChildByFieldName("return_type", lang)
		if v := n.ChildByFieldName("value", lang); t == "variable_declarator" && v != nil {
			rt = v.ChildByFieldName("return_type", lang) // const f = (): T => ...
		}
		return [][]call{classesOf(fam, rt, lang, src)}
	case famPython:
		return [][]call{classesOf(fam, n.ChildByFieldName("return_type", lang), lang, src)}
	}
	return nil
}

// params returns the types of a function's parameters by name, the Go
// receiver's included. A change's function contributes the types of the
// parameters the change uses.
func params(fam string, n *node, lang *gotreesitter.Language, src []byte) map[string][]call {
	out := map[string][]call{}
	lists := []*node{n.ChildByFieldName("parameters", lang), n.ChildByFieldName("receiver", lang)}
	if v := n.ChildByFieldName("value", lang); v != nil { // const f = (p: P) => ...
		lists = append(lists, v.ChildByFieldName("parameters", lang))
	}
	for _, ps := range lists {
		for i := 0; ps != nil && i < ps.NamedChildCount(); i++ {
			p := ps.NamedChild(i)
			var names []string
			var ty *node
			switch fam {
			case famJS, famRust:
				if pat := p.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "identifier" {
					names = []string{pat.Text(src)}
				}
				ty = p.ChildByFieldName("type", lang)
			case famGo:
				for j := 0; j < p.ChildCount(); j++ {
					if p.FieldNameForChild(j, lang) == "name" {
						names = append(names, p.Child(j).Text(src))
					}
				}
				ty = p.ChildByFieldName("type", lang)
			case famPython:
				if t := p.Type(lang); (t == "typed_parameter" || t == "typed_default_parameter") && p.NamedChildCount() > 0 {
					name := p.ChildByFieldName("name", lang)
					if name == nil {
						name = p.NamedChild(0)
					}
					names = []string{name.Text(src)}
				}
				ty = p.ChildByFieldName("type", lang)
			}
			if types := typeRefs(fam, ty, lang, src); len(types) > 0 {
				for _, name := range names {
					out[name] = types
				}
			}
		}
	}
	return out
}

// boundNames returns the names a TypeScript pattern (a parameter, a
// declaration's or an assignment's target) binds: a, the fmt of { fmt } and
// { f: fmt }, [fmt], ...rest, and a = 1's a, not the default's names.
func boundNames(n *node, lang *gotreesitter.Language, src []byte) []string {
	if n == nil {
		return nil
	}
	switch n.Type(lang) {
	case "identifier", "shorthand_property_identifier_pattern":
		return []string{n.Text(src)}
	case "object_pattern", "array_pattern":
		var out []string
		for _, c := range namedChildren(n) {
			out = append(out, boundNames(c, lang, src)...)
		}
		return out
	case "pair_pattern":
		return boundNames(n.ChildByFieldName("value", lang), lang, src)
	case "assignment_pattern", "object_assignment_pattern":
		return boundNames(n.ChildByFieldName("left", lang), lang, src)
	case "rest_pattern":
		if n.NamedChildCount() > 0 {
			return boundNames(n.NamedChild(0), lang, src)
		}
	}
	return nil
}

// outsideType stands for a type with no method of the repository: a Go
// map, slice or func, a TypeScript array, tuple or string.
const outsideType = "(outside)"

// classesOf returns the classes a value of the type ty may be, read from
// its outer form: Box for Box[Tag], *Box[Tag] or Box<Tag>, Store for
// Optional[Store] and Annotated[Store, ...], and every branch of a union
// (A | B, Union[A, B]). It returns none, the receiver unknown, when a
// branch can be anything or can't be told: Store | any, type[Store],
// typeof Store, a type parameter.
func classesOf(fam string, ty *node, lang *gotreesitter.Language, src []byte) []call {
	cs, ok := classesKnown(fam, ty, lang, src)
	if !ok {
		return nil
	}
	params := typeParams(fam, ty, lang, src)
	if slices.ContainsFunc(cs, func(c call) bool { return c.qualifier == "" && params[c.name] }) {
		return nil
	}
	return cs
}

// classesKnown returns the classes as classesOf does, type parameters
// aside, and reports whether they are all a value of ty can be. A branch
// that adds no value (null) is known; one that can be anything (any) or
// can't be told isn't.
func classesKnown(fam string, ty *node, lang *gotreesitter.Language, src []byte) ([]call, bool) {
	if ty == nil {
		return nil, false
	}
	outside := []call{{name: outsideType, kind: refType}}
	t := ty.Type(lang)
	switch fam {
	case famGo:
		switch t {
		case "type_identifier":
			return []call{{name: ty.Text(src), kind: refType}}, true
		case "qualified_type":
			var out []call
			addQualified(ty.ChildByFieldName("package", lang), ty.ChildByFieldName("name", lang), src, func(c call) { out = append(out, c) })
			return out, len(out) > 0
		case "pointer_type", "parenthesized_type":
			if ty.NamedChildCount() == 1 {
				return classesKnown(fam, ty.NamedChild(0), lang, src)
			}
		case "generic_type":
			return classesKnown(fam, ty.ChildByFieldName("type", lang), lang, src)
		case "map_type", "slice_type", "array_type", "channel_type", "function_type":
			return outside, true
		}
	case famJS:
		switch t {
		case "type_annotation", "parenthesized_type", "union_type", "intersection_type":
			return union(fam, namedChildren(ty), lang, src)
		case "type_identifier":
			return []call{{name: ty.Text(src), kind: refType}}, true
		case "nested_type_identifier":
			var out []call
			addQualified(ty.ChildByFieldName("module", lang), ty.ChildByFieldName("name", lang), src, func(c call) { out = append(out, c) })
			return out, len(out) > 0
		case "generic_type":
			return classesKnown(fam, ty.ChildByFieldName("name", lang), lang, src)
		case "predefined_type":
			switch ty.Text(src) {
			case "string", "number", "boolean", "bigint", "symbol":
				return outside, true
			case "never", "void", "undefined", "null":
				return nil, true
			}
		case "array_type", "tuple_type", "readonly_type", "function_type", "constructor_type", "literal_type", "template_literal_type":
			return outside, true
		}
	case famPython:
		switch t {
		case "type":
			if ty.NamedChildCount() == 1 {
				return classesKnown(fam, ty.NamedChild(0), lang, src)
			}
		case "binary_operator":
			if op := ty.ChildByFieldName("operator", lang); op != nil && op.Text(src) == "|" {
				return union(fam, []*node{ty.ChildByFieldName("left", lang), ty.ChildByFieldName("right", lang)}, lang, src)
			}
		case "parenthesized_expression":
			return union(fam, namedChildren(ty), lang, src)
		case "none":
			return nil, true
		case "identifier":
			switch name := ty.Text(src); name {
			case "Any", "object":
			case "None":
				return nil, true
			default:
				return []call{{name: name, kind: refType}}, true
			}
		case "attribute":
			var out []call
			addQualified(ty.ChildByFieldName("object", lang), ty.ChildByFieldName("attribute", lang), src, func(c call) { out = append(out, c) })
			return out, len(out) > 0
		case "string": // a forward reference: "Store", "models.Store"
			for _, s := range descendants(ty, lang, "string_content") {
				q, name, ok := strings.Cut(s.Text(src), ".")
				switch {
				case !ok && isIdent(q):
					return []call{{name: q, kind: refType}}, true
				case ok && isIdent(q) && isIdent(name):
					return []call{{qualifier: q, name: name, kind: refType}}, true
				}
			}
		case "generic_type", "subscript":
			if ty.NamedChildCount() == 0 {
				break
			}
			outer := ty.NamedChild(0)
			var args []*node
			for _, c := range namedChildren(ty)[1:] {
				if c.Type(lang) == "type_parameter" {
					args = append(args, namedChildren(c)...)
				} else {
					args = append(args, c)
				}
			}
			switch outer.Text(src) {
			case "Optional", "Union", "typing.Optional", "typing.Union":
				return union(fam, args, lang, src)
			case "Annotated", "typing.Annotated":
				if len(args) > 0 {
					return classesKnown(fam, args[0], lang, src)
				}
			case "type", "Type", "typing.Type":
				// The class itself, not a value of it.
			default:
				return classesKnown(fam, outer, lang, src) // list for list[Store]
			}
		}
	}
	return nil, false
}

// noValues are, by language, the union branches that add no receiver:
// Store | null, Store | None.
var noValues = map[string]map[string]bool{
	famJS:     {"null": true, "undefined": true, "void": true, "never": true},
	famPython: {"None": true},
}

// union returns the classes of a union's branches, and reports whether
// every branch's is known: Store | (null | undefined) is a Store.
func union(fam string, branches []*node, lang *gotreesitter.Language, src []byte) ([]call, bool) {
	var out []call
	for _, b := range branches {
		if b == nil || noValues[fam][b.Text(src)] {
			continue
		}
		cs, ok := classesKnown(fam, b, lang, src)
		if !ok {
			return nil, false
		}
		out = append(out, cs...)
	}
	return out, true
}

// typeParams returns the names of the type parameters declared around n:
// a generic function's, method's, class's or type's, and in Go those a
// method's receiver names (T in func (b *Box[T]) M()).
func typeParams(fam string, n *node, lang *gotreesitter.Language, src []byte) map[string]bool {
	out := map[string]bool{}
	for p := n; p != nil; p = p.Parent() {
		for _, tp := range namedChildren(p.ChildByFieldName("type_parameters", lang)) {
			for i := 0; i < tp.ChildCount(); i++ {
				if tp.FieldNameForChild(i, lang) == "name" {
					out[tp.Child(i).Text(src)] = true
				}
			}
			if fam == famPython && tp.Type(lang) == "identifier" {
				out[tp.Text(src)] = true
			}
		}
		if fam == famGo && p.Type(lang) == "method_declaration" {
			for _, g := range descendants(p.ChildByFieldName("receiver", lang), lang, "generic_type") {
				for _, id := range descendants(g.ChildByFieldName("type_arguments", lang), lang, "type_identifier") {
					out[id.Text(src)] = true
				}
			}
		}
	}
	return out
}

// structFields returns a Go struct type's field declarations.
func structFields(st *node, lang *gotreesitter.Language) []*node {
	var out []*node
	for i := 0; i < st.NamedChildCount(); i++ {
		if l := st.NamedChild(i); l.Type(lang) == "field_declaration_list" {
			for j := 0; j < l.NamedChildCount(); j++ {
				if fd := l.NamedChild(j); fd.Type(lang) == "field_declaration" {
					out = append(out, fd)
				}
			}
		}
	}
	return out
}

// members returns a type declaration's fields and methods by name, with
// the types each field's declaration names.
func members(fam string, n *node, lang *gotreesitter.Language, src []byte) map[string][]member {
	out := map[string][]member{}
	addKind := func(name string, at *node, types []call, method bool) {
		if name == "" || at == nil {
			return
		}

		out[name] = append(out[name], member{span: span{int(at.StartPoint().Row) + 1, int(at.EndPoint().Row) + 1}, types: types, method: method})
	}

	add := func(name string, at *node, types []call) { addKind(name, at, types, false) }
	// last returns the member just added of a name.
	last := func(name string) *member {
		ms := out[name]
		if len(ms) == 0 {
			return &member{}
		}
		return &ms[len(ms)-1]
	}
	addInstance := func(name string, at *node, types []call) {
		add(name, at, types)
		last(name).instance = true
	}
	text := func(n *node) string {
		if n == nil {
			return ""
		}
		return n.Text(src)
	}
	switch fam {
	case famJS:
		body := n.ChildByFieldName("body", lang)
		if body == nil {
			return out
		}
		for i := 0; i < body.NamedChildCount(); i++ {
			m := body.NamedChild(i)
			name := m.ChildByFieldName("name", lang)
			switch m.Type(lang) {
			case "public_field_definition", "property_signature":
				v := m.ChildByFieldName("value", lang)
				add(text(name), m, append(typeRefs(fam, m, lang, src), injected(v, lang, src)...))
				setExact(out, text(name), fieldClass(m, lang, src))
				if ms := out[text(name)]; len(ms) > 0 && derivedValue(v, lang) {
					ms[len(ms)-1].derived = true
				}
			case "method_definition":
				addKind(text(name), m, nil, true)

				if text(name) == "constructor" {
					// Parameter properties: constructor(private store: Store).
					ps := m.ChildByFieldName("parameters", lang)
					for j := 0; ps != nil && j < ps.NamedChildCount(); j++ {
						p := ps.NamedChild(j)
						if hasChild(p, lang, "accessibility_modifier") {
							add(text(p.ChildByFieldName("pattern", lang)), p, typeRefs(fam, p, lang, src))
							setExact(out, text(p.ChildByFieldName("pattern", lang)), classesOf(fam, p.ChildByFieldName("type", lang), lang, src))
						}
					}
				}
			case "method_signature", "abstract_method_signature":
				out[text(name)] = append(out[text(name)], member{span: span{int(m.StartPoint().Row) + 1, int(m.EndPoint().Row) + 1}, signature: true})
			}
		}
	case famPython:
		body := n.ChildByFieldName("body", lang)
		if body == nil {
			return out
		}
		for i := 0; i < body.NamedChildCount(); i++ {
			m := body.NamedChild(i)
			if m.Type(lang) == "expression_statement" && m.NamedChildCount() > 0 {
				m = m.NamedChild(0)
			}
			switch m.Type(lang) {
			case "assignment":
				if l := m.ChildByFieldName("left", lang); l != nil && l.Type(lang) == "identifier" {
					add(l.Text(src), m, typeRefs(fam, m.ChildByFieldName("type", lang), lang, src))
					setExact(out, l.Text(src), pyValueClass(m, lang, src))
					// name = property(get_name, set_name)
					if r := m.ChildByFieldName("right", lang); r != nil && r.Type(lang) == "call" {
						fn := r.ChildByFieldName("function", lang)
						last(l.Text(src)).property = fn != nil && fn.Type(lang) == "identifier" && fn.Text(src) == "property"
					}
				}
			case "function_definition":
				add(text(m.ChildByFieldName("name", lang)), m, nil)
				pyInstanceFields(m, lang, src, addInstance, func(name string, exact []call) { setExact(out, name, exact) })
			case "decorated_definition":
				def := m.ChildByFieldName("definition", lang)
				if def == nil || def.Type(lang) != "function_definition" {
					continue
				}
				name := text(def.ChildByFieldName("name", lang))
				add(name, m, nil)
				for j := 0; j < m.NamedChildCount(); j++ {
					if d := m.NamedChild(j); d.Type(lang) == "decorator" && pyPropertyDecorator(d, lang, src) {
						last(name).property = true
					}
				}
				pyInstanceFields(def, lang, src, addInstance, func(name string, exact []call) { setExact(out, name, exact) })
				// A validator: @field_validator('team_members').
				for j := 0; j < m.NamedChildCount(); j++ {
					d := m.NamedChild(j)
					if d.Type(lang) != "decorator" {
						continue
					}
					for _, s := range descendants(d, lang, "string_content") {
						if isName(s.Text(src)) {
							add(s.Text(src), m, nil)
							last(s.Text(src)).validated = true
						}
					}
				}
			}
		}
	case famGo:
		ty := n.ChildByFieldName("type", lang)
		if ty == nil || ty.Type(lang) != "struct_type" {
			return out
		}
		for _, fd := range structFields(ty, lang) {
			types := typeRefs(fam, fd.ChildByFieldName("type", lang), lang, src)
			exact := classesOf(fam, fd.ChildByFieldName("type", lang), lang, src)
			named := false
			for j := 0; j < fd.ChildCount(); j++ {
				if fd.FieldNameForChild(j, lang) == "name" {
					named = true
					add(fd.Child(j).Text(src), fd, types)
					setExact(out, fd.Child(j).Text(src), exact)
				}
			}
			if !named && len(exact) == 1 && exact[0].name != outsideType {
				add(exact[0].name, fd, types) // embedded: Box for Box[Tag]
				setExact(out, exact[0].name, exact)
			}
		}
	case famRust:
		body := n.ChildByFieldName("body", lang)
		if body == nil || body.Type(lang) != "field_declaration_list" {
			return out
		}
		for i := 0; i < body.NamedChildCount(); i++ {
			if fd := body.NamedChild(i); fd.Type(lang) == "field_declaration" {
				add(text(fd.ChildByFieldName("name", lang)), fd, typeRefs(fam, fd.ChildByFieldName("type", lang), lang, src))
			}
		}
	}
	return out
}

// pyInstanceFields adds the fields a Python method sets on self: with
// their annotation, or the annotation of the parameter they are set from
// (self.repo = repo).
func pyInstanceFields(fn *node, lang *gotreesitter.Language, src []byte, add func(string, *node, []call), exact func(string, []call)) {
	params, classes := map[string][]call{}, map[string][]call{}
	if ps := fn.ChildByFieldName("parameters", lang); ps != nil {
		for i := 0; i < ps.NamedChildCount(); i++ {
			p := ps.NamedChild(i)
			if p.Type(lang) == "typed_parameter" || p.Type(lang) == "typed_default_parameter" {
				name := p.ChildByFieldName("name", lang)
				if name == nil && p.NamedChildCount() > 0 {
					name = p.NamedChild(0)
				}
				if name != nil {
					params[name.Text(src)] = typeRefs(famPython, p.ChildByFieldName("type", lang), lang, src)
					classes[name.Text(src)] = classesOf(famPython, p.ChildByFieldName("type", lang), lang, src)
				}
			}
		}
	}
	for _, a := range descendants(fn.ChildByFieldName("body", lang), lang, "assignment") {
		l := a.ChildByFieldName("left", lang)
		if l == nil || l.Type(lang) != "attribute" {
			continue
		}
		obj, attr := l.ChildByFieldName("object", lang), l.ChildByFieldName("attribute", lang)
		if obj == nil || attr == nil || obj.Text(src) != "self" {
			continue
		}
		types := typeRefs(famPython, a.ChildByFieldName("type", lang), lang, src)
		cls := pyValueClass(a, lang, src)
		if r := a.ChildByFieldName("right", lang); len(types) == 0 && r != nil && r.Type(lang) == "identifier" {
			types, cls = params[r.Text(src)], classes[r.Text(src)]
		}
		add(attr.Text(src), a, types)
		exact(attr.Text(src), cls)
	}
}

// derivedValue reports whether v, a TypeScript field's value, is derived
// by a call from the class's other members or a function: a call that
// reads this or is passed a function (see member.derived).
func derivedValue(v *node, lang *gotreesitter.Language) bool {
	if v == nil || v.Type(lang) != "call_expression" {
		return false
	}

	if t := v.ChildByFieldName("function", lang); t != nil && t.Type(lang) == "member_expression" {
		if o := t.ChildByFieldName("object", lang); o != nil && o.Type(lang) == "this" {
			return true // this.select(...)
		}
	}

	return len(descendants(v, lang, "this", "arrow_function", "function_expression")) > 0
}

// injected returns the classes a TypeScript field's initializer is made
// from: inject(ProjectStore), new Store().
func injected(v *node, lang *gotreesitter.Language, src []byte) []call {
	if v == nil {
		return nil
	}
	var out []call
	capital := func(n *node) {
		if n != nil && n.Type(lang) == "identifier" && capitalized(n.Text(src)) {
			out = append(out, call{name: n.Text(src), kind: refType})
		}
	}
	for _, c := range append(descendants(v, lang, "call_expression", "new_expression"), v) {
		switch c.Type(lang) {
		case "new_expression":
			capital(c.ChildByFieldName("constructor", lang))
		case "call_expression":
			if args := c.ChildByFieldName("arguments", lang); args != nil {
				for i := 0; i < args.NamedChildCount(); i++ {
					capital(args.NamedChild(i))
				}
			}
		}
	}
	return out
}

func hasChild(n *node, lang *gotreesitter.Language, t string) bool {
	for i := 0; i < n.NamedChildCount(); i++ {
		if n.NamedChild(i).Type(lang) == t {
			return true
		}
	}
	return false
}

// descendants returns the nodes of the types below n, outermost first.
func descendants(n *node, lang *gotreesitter.Language, types ...string) []*node {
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

// owner returns the type a method belongs to when it isn't written inside
// it, and the name the method's body reads it through: a Go receiver
// (s *Store), or the type of a Rust impl block (self).
func owner(fam string, n *node, t string, lang *gotreesitter.Language, src []byte) (typ, self string) {
	switch {
	case fam == famGo && t == "method_declaration":
		recv := n.ChildByFieldName("receiver", lang)
		if recv == nil || recv.NamedChildCount() == 0 {
			return "", ""
		}
		p := recv.NamedChild(0)
		if name := p.ChildByFieldName("name", lang); name != nil {
			self = name.Text(src)
		}
		if refs := typeRefs(fam, p.ChildByFieldName("type", lang), lang, src); len(refs) > 0 {
			typ = refs[0].name
		}
		return typ, self
	case fam == famJS && (t == "method_definition" || t == "public_field_definition" || t == "pair"):
		for p := n.Parent(); p != nil; p = p.Parent() {
			switch p.Type(lang) {
			case "class_declaration", "abstract_class_declaration", "class":
				if name := p.ChildByFieldName("name", lang); name != nil {
					return name.Text(src), "this"
				}
				return "", ""
			case "object":
				return objectOwner(p, lang, src), "" // export const api = {...}, or ""
			}
		}
	case fam == famPython && t == "function_definition":
		for p := n.Parent(); p != nil; p = p.Parent() {
			switch p.Type(lang) {
			case "class_definition":
				if name := p.ChildByFieldName("name", lang); name != nil {
					return name.Text(src), "self"
				}
				return "", ""
			case "function_definition":
				return "", "" // a nested function
			}
		}
	case fam == famRust && t == "function_item":
		for p := n.Parent(); p != nil; p = p.Parent() {
			if p.Type(lang) == "impl_item" {
				if refs := typeRefs(fam, p.ChildByFieldName("type", lang), lang, src); len(refs) > 0 {
					return refs[0].name, "self"
				}
				return "", ""
			}
		}
	}
	return "", ""
}

// access reads a member access: the object and the member's name.
func access(fam string, n *node, t string, lang *gotreesitter.Language) (obj, name *node) {
	field := map[string][2]string{
		famJS:     {"object", "property"},
		famPython: {"object", "attribute"},
		famGo:     {"operand", "field"},
		famRust:   {"value", "field"},
	}[fam]
	want := map[string]string{famJS: "member_expression", famPython: "attribute", famGo: "selector_expression", famRust: "field_expression"}[fam]
	if t != want {
		return nil, nil
	}
	return n.ChildByFieldName(field[0], lang), n.ChildByFieldName(field[1], lang)
}

// pyPropertyDecorator reports whether d, a Python decorator, makes a
// property: @property, @name.setter, @name.getter or @name.deleter.
func pyPropertyDecorator(d *node, lang *gotreesitter.Language, src []byte) bool {
	if d.NamedChildCount() == 0 {
		return false
	}
	switch e := d.NamedChild(0); e.Type(lang) {
	case "identifier":
		return e.Text(src) == "property"
	case "attribute":
		a := e.ChildByFieldName("attribute", lang)
		return a != nil && slices.Contains([]string{"setter", "getter", "deleter"}, a.Text(src))
	}
	return false
}

// accessQualifier returns what obj, the object of a member access, names
// last: Base for s.Base.Name or Base.Name, "" for anything else. A call
// through super (super().load()) is resolved as a call instead.
func accessQualifier(fam string, obj *node, lang *gotreesitter.Language, src []byte) string {
	if obj.Type(lang) == "identifier" {
		return obj.Text(src)
	}
	if _, name := access(fam, obj, obj.Type(lang), lang); name != nil {
		return name.Text(src)
	}
	return ""
}

// isSelf reports whether obj is this, self, or the Go receiver recv.
func isSelf(fam string, obj *node, lang *gotreesitter.Language, src []byte, recv string) bool {
	switch fam {
	case famJS:
		return obj.Type(lang) == "this"
	case famPython:
		return obj.Type(lang) == "identifier" && obj.Text(src) == "self"
	case famRust:
		return obj.Type(lang) == "self"
	case famGo:
		return recv != "" && obj.Type(lang) == "identifier" && obj.Text(src) == recv
	}
	return false
}

// setExact sets the exact types of the last member named name.
func setExact(ms map[string][]member, name string, exact []call) {
	if l := len(ms[name]); l > 0 && len(exact) > 0 {
		ms[name][l-1].exact = exact
	}
}

// fieldClass returns a TypeScript field's class: from its type annotation,
// or from its value when that is inject(T) or new T().
func fieldClass(m *node, lang *gotreesitter.Language, src []byte) []call {
	if ty := m.ChildByFieldName("type", lang); ty != nil {
		return classesOf(famJS, ty, lang, src) // s: Store | any = inject(Store) isn't known to be a Store
	}
	return tsValueClass(m.ChildByFieldName("value", lang), lang, src)
}

// tsValueClass returns T for a TypeScript value inject(T) or new T().
func tsValueClass(v *node, lang *gotreesitter.Language, src []byte) []call {
	if v == nil {
		return nil
	}
	switch v.Type(lang) {
	case "new_expression":
		if c := v.ChildByFieldName("constructor", lang); c != nil && c.Type(lang) == "identifier" {
			return []call{{name: c.Text(src), kind: refType}}
		}
	case "call_expression":
		fn, args := v.ChildByFieldName("function", lang), v.ChildByFieldName("arguments", lang)
		if fn != nil && fn.Text(src) == "inject" && args != nil && args.NamedChildCount() > 0 {
			if a := args.NamedChild(0); a.Type(lang) == "identifier" {
				return []call{{name: a.Text(src), kind: refType}}
			}
		}
	}
	return nil
}

// pyValueClass returns the class of a Python assignment's target as far as
// it can be told: its annotation, or the callee of a call it is assigned
// from (Store() or make_store()), a refCall to resolve.
func pyValueClass(a *node, lang *gotreesitter.Language, src []byte) []call {
	if ann := a.ChildByFieldName("type", lang); ann != nil {
		return classesOf(famPython, ann, lang, src) // x: Any = Store() isn't known to be a Store
	}
	if r := a.ChildByFieldName("right", lang); r != nil && r.Type(lang) == "call" {
		if c, ok := readCall(r.ChildByFieldName("function", lang), lang, src); ok && (c.qualifier == "" || isIdent(c.qualifier)) {
			c.kind = refCall
			return []call{c}
		}
	}
	return nil
}
