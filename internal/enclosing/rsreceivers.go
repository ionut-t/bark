package enclosing

import (
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"

	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
)

// Rust receivers: Related matches a Rust call to repository methods only
// when it can tell the method's type.
//
//   - A method call (x.m()) matches the methods taking self of x's type,
//     when that is known to be one struct or enum of the repository: x is
//     self in an impl of it, or a parameter or let of the calling function
//     with that type written (s: &Shell, let s: Shell), or a let built as
//     Shell { ... } or by Shell::f(...) where every function f of Shell
//     returns Self (or Shell, as its impl names it); also a typed
//     parameter of a closure. A field of such a receiver (x.f, x.f.g) has
//     the type its struct declares for it, when that is a repository type
//     written as a name or a path, through references and generic
//     arguments (&'a Tools, Tools<u8>), read in the struct's own file
//     (Self there is the struct); each step needs the one struct of the
//     name. Any other receiver (a call's result, an index, a generic, a
//     type from outside the repository) matches nothing.
//   - A path call matches methods only through their type or trait:
//     Shell::m matches Shell's functions and Bind::m a trait's own, when
//     the repository has one type of the name, of any kind (none, and the
//     path is taken for a module's; more, or an alias, and it is unknown).
//     Self::m
//     matches the function of its own inherent impl, or else the functions
//     of the impl's type or trait when the repository has one of its kind.
//     A module's path (crate::keymap::m, self::m, super::m) and a bare call
//     (m(), or a function a use imports) match free functions only.
//
// Not covered, so unknown: a type written through an alias (type S =
// Shell), a smart pointer around a repository type (Box<Shell>, Rc<Shell>,
// as a field's type too), a field of a tuple struct (self.0), of an enum,
// or one the struct doesn't declare (a Deref target's), a field under
// #[cfg] or #[cfg_attr] (compiled out, its name may reach a Deref
// target's), a field typed by a generic of its struct
// or by a tuple, array, slice or trait object, a receiver chain with a
// call, an index or a tuple field in it,
// methods reached through Deref, trait methods declared only in the trait,
// and a type a path reaches through another type or a generic (T::Shell,
// Self::Shell: an associated type). A repository type whose name more than
// one type declaration has (an associated type aside, which a bare name
// never is) is unknown too: the methods' owners are names, not
// declarations. So is one named in more than maxCallerGrepFiles files.
// An impl written by a name its file imports under an alias, or from
// outside the crate, is taken for another type's (see rustMethodOf).
//
// Paths aren't resolved to modules: their modules are told from types by
// capitalisation. So a module named like a type (crate::Config::load())
// is taken for the type of its name, a struct named like a module (struct
// commands) for a module, and a use that re-exports another crate's type
// under a repository type's name for the repository's. Rust's naming
// lints warn on the first two.

// rustLocal is a binding of a Rust function whose type is written: a
// parameter, a let or self.
type rustLocal struct {
	name string
	// fn is the function the binding belongs to: a nested function item
	// can't see it. scope and from are where it is visible, as
	// readRustNode records its shadow.
	fn, scope scope
	from      pos
	ty        rustType
}

// rustType is a Rust type as written at at: a path's qualifier and name.
// assoc is set when the binding's value is the result of the type's
// function of that name (Shell::new()), which must return Self.
type rustType struct {
	qualifier, name string
	at              pos
	assoc           string
}

// readRustLocals records the Rust function items of f and the bindings of
// n whose type is written.
func readRustLocals(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	rs := f.rs
	switch t {
	case "function_item":
		if body := n.ChildByFieldName("body", lang); body != nil {
			rs.fns = append(rs.fns, scopeOf(body))
		}

	case "self_parameter":
		fn, body, ok := rustParamFunc(f, n, lang)
		if !ok {
			return
		}

		impl := rustImplOf(fn, lang)
		if impl == nil {
			return // a trait's default method: self is any implementor
		}

		if ty, ok := rustTypeOf(impl.ChildByFieldName("type", lang), impl, lang, src); ok {
			sc := scopeOf(body)
			rs.locals = append(rs.locals, rustLocal{name: "self", fn: sc, scope: sc, ty: ty})
		}

	case "struct_item":
		rs.structs = append(rs.structs, readRustStruct(n, lang, src))

	case "parameter":
		if ps := f.parent(n); ps != nil && ps.Type(lang) == "closure_parameters" {
			readRustClosureParam(f, n, ps, lang, src)
			return
		}

		fn, body, ok := rustParamFunc(f, n, lang)
		if !ok {
			return
		}

		pat := n.ChildByFieldName("pattern", lang)
		if pat == nil || pat.Type(lang) != "identifier" {
			return
		}

		if ty, ok := rustTypeOf(n.ChildByFieldName("type", lang), rustImplOf(fn, lang), lang, src); ok {
			sc := scopeOf(body)
			rs.locals = append(rs.locals, rustLocal{name: pat.Text(src), fn: sc, scope: sc, ty: ty})
		}

	case "let_declaration":
		block := f.parent(n)
		if block == nil || block.Type(lang) != "block" {
			return
		}

		pat := n.ChildByFieldName("pattern", lang)
		if pat == nil || pat.Type(lang) != "identifier" {
			return
		}

		fn, ok := rustEnclosingFunc(f, n, lang)
		if !ok {
			return
		}

		impl := rustImplOf(fn, lang)
		ty, ok := rustTypeOf(n.ChildByFieldName("type", lang), impl, lang, src)
		if !ok && n.ChildByFieldName("type", lang) == nil {
			ty, ok = rustValueType(n.ChildByFieldName("value", lang), impl, lang, src)
		}

		if ok {
			rs.locals = append(rs.locals, rustLocal{
				name:  pat.Text(src),
				fn:    scopeOf(fn.ChildByFieldName("body", lang)),
				scope: scopeOf(block),
				from:  endPos(n),
				ty:    ty,
			})
		}
	}
}

// readRustClosureParam records the parameter n of a closure, whose
// parameters are ps, when it names its type (|s: &Shell| ...): visible in
// the closure's body, in the function item around the closure.
func readRustClosureParam(f *parsedFile, n, ps *node, lang *gotreesitter.Language, src []byte) {
	cl := f.parent(ps)
	if cl == nil || cl.Type(lang) != "closure_expression" {
		return
	}

	body := cl.ChildByFieldName("body", lang)
	pat := n.ChildByFieldName("pattern", lang)
	if body == nil || pat == nil || pat.Type(lang) != "identifier" {
		return
	}

	fn, ok := rustEnclosingFunc(f, cl, lang)
	if !ok {
		return
	}

	ty, ok := rustTypeOf(n.ChildByFieldName("type", lang), rustImplOf(fn, lang), lang, src)
	if !ok {
		return
	}

	f.rs.locals = append(f.rs.locals, rustLocal{
		name:  pat.Text(src),
		fn:    scopeOf(fn.ChildByFieldName("body", lang)),
		scope: scopeOf(body),
		ty:    ty,
	})
}

// rustStruct is a struct item and the types its fields name, by field. A
// struct whose fields can't all be read, or that has none by name (a unit
// or tuple struct), has no fields.
type rustStruct struct {
	name   string
	at     pos
	fields map[string]rustField
}

// rustField is a field's declared type: ok is false for a type that names
// no repository type for sure (a generic parameter of the struct, a tuple,
// a trait object...), for a field the struct declares more than once, and
// for one a #[cfg] or #[cfg_attr] sits on.
type rustField struct {
	ty rustType
	ok bool
}

// readRustStruct reads the fields of the struct item n.
func readRustStruct(n *node, lang *gotreesitter.Language, src []byte) rustStruct {
	st := rustStruct{at: startPos(n), fields: map[string]rustField{}}
	if name := n.ChildByFieldName("name", lang); name != nil {
		st.name = name.Text(src)
	}

	body := n.ChildByFieldName("body", lang)
	if body == nil || body.Type(lang) != "field_declaration_list" || n.HasError() {
		st.fields = nil
		return st
	}

	cfg := false // an attribute before the next field makes it conditional
	for _, c := range namedChildren(body) {
		switch c.Type(lang) {
		case "field_declaration":
			name := c.ChildByFieldName("name", lang)
			if name == nil {
				st.fields = nil
				return st
			}

			conditional := cfg
			cfg = false

			if _, dup := st.fields[name.Text(src)]; dup {
				st.fields[name.Text(src)] = rustField{}
				continue
			}

			ty, ok := rustFieldType(c.ChildByFieldName("type", lang), st.name, lang, src)
			st.fields[name.Text(src)] = rustField{ty: ty, ok: ok && !conditional}

		case "attribute_item":
			// A field a #[cfg] may remove is unknown: with it gone, the
			// name may reach a Deref target's field, which Bark can't see.
			cfg = cfg || rustCfgAttr(c, lang, src)

		case "line_comment", "block_comment":

		default:
			st.fields = nil // a macro, or what can't be read
			return st
		}
	}

	return st
}

// rustCfgAttr reports whether the attribute item n may remove or change
// the field it sits on: #[cfg(...)] or #[cfg_attr(...)], also spelled
// #[r#cfg(...)]. An attribute named by a path (#[rustfmt::skip]) isn't
// one: rustc rejects a path-form cfg on a field ("expected attribute,
// found macro"), and attribute macros can't be applied to fields, so it
// leaves the field as written. Not covered: an attribute macro on the
// struct itself, which can rewrite its fields; they are read as written.
func rustCfgAttr(n *node, lang *gotreesitter.Language, src []byte) bool {
	for _, a := range namedChildren(n) {
		if a.Type(lang) != "attribute" || a.NamedChildCount() == 0 {
			continue
		}

		name := a.NamedChild(0)
		if name.Type(lang) != "identifier" {
			return false // a path
		}

		attr := strings.TrimPrefix(name.Text(src), "r#") // #[r#cfg(unix)]
		return attr == "cfg" || attr == "cfg_attr"
	}

	return false
}

// rustFieldType reads the type n of a field of the struct named self, as
// rustTypeOf does for a parameter: through references and generic
// arguments, a type name or a path. Self is the struct.
func rustFieldType(n *node, self string, lang *gotreesitter.Language, src []byte) (rustType, bool) {
	for n != nil && (n.Type(lang) == "reference_type" || n.Type(lang) == "generic_type") {
		n = n.ChildByFieldName("type", lang)
	}

	if n == nil {
		return rustType{}, false
	}

	if n.Type(lang) == "type_identifier" && n.Text(src) == "Self" {
		return rustType{name: self, at: startPos(n)}, syntax.IsIdent(self)
	}

	return rustTypeOf(n, nil, lang, src)
}

// rustParamFunc returns the function item whose parameter n is, and its
// body. A closure's parameter has none.
func rustParamFunc(f *parsedFile, n *node, lang *gotreesitter.Language) (fn, body *node, ok bool) {
	ps := f.parent(n)
	if ps == nil || ps.Type(lang) != "parameters" {
		return nil, nil, false
	}

	fn = f.parent(ps)
	if fn == nil || fn.Type(lang) != "function_item" {
		return nil, nil, false
	}

	body = fn.ChildByFieldName("body", lang)
	return fn, body, body != nil
}

// rustEnclosingFunc returns the innermost function item around n.
func rustEnclosingFunc(f *parsedFile, n *node, lang *gotreesitter.Language) (*node, bool) {
	for p := f.parent(n); p != nil; p = f.parent(p) {
		if p.Type(lang) == "function_item" {
			return p, p.ChildByFieldName("body", lang) != nil
		}
	}

	return nil, false
}

// rustImplOf returns the impl block the function item fn is a method of,
// directly in its body, or nil.
func rustImplOf(fn *node, lang *gotreesitter.Language) *node {
	list := fn.Parent()
	if list == nil || list.Type(lang) != "declaration_list" {
		return nil
	}

	if impl := list.Parent(); impl != nil && impl.Type(lang) == "impl_item" {
		return impl
	}

	return nil
}

// inRustImpl reports whether d is a Rust function of an impl block.
func (d decl) inRustImpl() bool {
	return d.impl != pos{}
}

// rustBlockOf returns the block the Rust function item n is nested in, the
// only place that can call it: none for a function outside every block, and
// for an impl's or a trait's, called through its type.
func rustBlockOf(n *node, lang *gotreesitter.Language) scope {
	if rustAssociated(n, lang) {
		return scope{}
	}

	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Type(lang) == "block" {
			return scopeOf(p)
		}
	}

	return scope{}
}

// rustNestedReached reports whether the Rust call c in f can reach d, a
// function nested in a block: it is in that block and, when bare, in d's
// inline module, with nothing nearer of the name. A path reaches only a
// function of a module in the block, which it must lead to.
func (f *parsedFile) rustNestedReached(c call, d decl) bool {
	p := pos{c.line, c.col}
	if f.path != d.path || !d.block.contains(p) {
		return false
	}

	mod := f.rs.enclosingInlineMod(d.at)
	modItem := rustScopeStrictlyInside(mod, d.block)
	if c.qualifier != "" {
		return c.path && modItem && f.rs.pathLeadsTo(p, strings.Split(c.qualifier, "::"), mod)
	}

	items := d.block
	if modItem {
		items = mod
	}
	return f.rs.enclosingInlineMod(p) == mod && !f.rs.rebound(mod, d.name, p, items, true)
}

// rustTraitOf returns the trait whose body declares the Rust function
// item n, if any.
func rustTraitOf(n *node, lang *gotreesitter.Language, src []byte) string {
	list := n.Parent()
	if list == nil || list.Type(lang) != "declaration_list" {
		return ""
	}

	tr := list.Parent()
	if tr == nil || tr.Type(lang) != "trait_item" {
		return ""
	}

	if name := tr.ChildByFieldName("name", lang); name != nil {
		return name.Text(src)
	}
	return ""
}

// rustAssociated reports whether the Rust item n is in a trait's or an
// impl's body.
func rustAssociated(n *node, lang *gotreesitter.Language) bool {
	list := n.Parent()
	if list == nil || list.Type(lang) != "declaration_list" {
		return false
	}

	p := list.Parent()
	return p != nil && (p.Type(lang) == "trait_item" || p.Type(lang) == "impl_item")
}

// rustTypeOf reads the type n names, through a reference (&Shell, &mut
// Shell) and generic arguments (Shell<T>): a type name or a path. Self is
// the type of impl, the impl block around. It reports false for any other
// type, a generic parameter, and Self outside an impl.
func rustTypeOf(n, impl *node, lang *gotreesitter.Language, src []byte) (rustType, bool) {
	for n != nil && (n.Type(lang) == "reference_type" || n.Type(lang) == "generic_type") {
		n = n.ChildByFieldName("type", lang)
	}

	if n == nil {
		return rustType{}, false
	}

	switch n.Type(lang) {
	case "type_identifier":
		name := n.Text(src)
		if name == "Self" {
			if impl == nil {
				return rustType{}, false
			}
			return rustTypeOf(impl.ChildByFieldName("type", lang), nil, lang, src)
		}

		if rustGeneric(n, name, lang, src) {
			return rustType{}, false
		}
		return rustType{name: name, at: startPos(n)}, syntax.IsIdent(name)

	case "scoped_type_identifier":
		c, ok := readRustPath(n, lang, src)
		if !ok {
			return rustType{}, false
		}

		if rustGenericPath(n, lang, src) {
			return rustType{}, false // T::Shell: an associated type
		}
		return rustType{qualifier: c.qualifier, name: c.name, at: startPos(n)}, true
	}

	return rustType{}, false
}

// rustValueType reads the type of a let's value when it is built by its
// type: a struct expression (Shell { ... }, Self { ... }) or a call of a
// type's function (Shell::new(), Self::new()), whose result lookups check
// is Self.
func rustValueType(v, impl *node, lang *gotreesitter.Language, src []byte) (rustType, bool) {
	if v == nil {
		return rustType{}, false
	}

	switch v.Type(lang) {
	case "struct_expression":
		return rustTypeOf(v.ChildByFieldName("name", lang), impl, lang, src)

	case "call_expression":
		fn := v.ChildByFieldName("function", lang)
		if fn == nil || fn.Type(lang) != "scoped_identifier" {
			return rustType{}, false
		}

		name, path := fn.ChildByFieldName("name", lang), fn.ChildByFieldName("path", lang)
		if name == nil || path == nil || !syntax.IsIdent(name.Text(src)) {
			return rustType{}, false
		}

		var ty rustType
		var ok bool
		switch path.Type(lang) {
		case "identifier":
			// Shell::new(): the path parses as a value's name.
			if text := path.Text(src); text == "Self" {
				if impl != nil {
					ty, ok = rustTypeOf(impl.ChildByFieldName("type", lang), nil, lang, src)
				}
			} else if !rustGeneric(path, text, lang, src) {
				ty, ok = rustType{name: text, at: startPos(path)}, syntax.IsIdent(text)
			}
		case "generic_type": // Shell::<u8>::new()
			ty, ok = rustTypeOf(path, impl, lang, src)
		case "scoped_identifier": // crate::shell::Shell::new()
			if c, read := readRustPath(path, lang, src); read {
				ty, ok = rustType{qualifier: c.qualifier, name: c.name, at: startPos(path)}, !rustGenericPath(path, lang, src)
			}
		}

		if !ok {
			return rustType{}, false
		}
		ty.assoc = name.Text(src)
		return ty, true
	}

	return rustType{}, false
}

// rustGeneric reports whether name, written at n, is a generic type
// parameter of the item n is in: a function, an impl, a struct... An item
// doesn't see those of the items around it, unless it is an impl's or a
// trait's own.
func rustGeneric(n *node, name string, lang *gotreesitter.Language, src []byte) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		for _, tp := range namedChildren(p.ChildByFieldName("type_parameters", lang)) {
			if tp.Type(lang) != "type_parameter" {
				continue
			}

			if tn := tp.ChildByFieldName("name", lang); tn != nil && tn.Text(src) == name {
				return true
			}
		}

		if strings.HasSuffix(p.Type(lang), "_item") && !rustAssociated(p, lang) {
			return false
		}
	}

	return false
}

// rustGenericPath reports whether the Rust path n starts with a generic
// type parameter (source::Key, Key::new): what it names depends on the
// type given for it.
func rustGenericPath(n *node, lang *gotreesitter.Language, src []byte) bool {
	segs, leading, ok := syntax.RustPathSegments(n, lang, src)
	return ok && !leading && rustGeneric(n, segs[0], lang, src)
}

// rustReturns returns how the Rust function item n's result names owner,
// the type of its impl, generic arguments aside: "Self", "owner" for its
// name, or "" for anything else.
func rustReturns(n *node, owner string, lang *gotreesitter.Language, src []byte) string {
	rt := n.ChildByFieldName("return_type", lang)
	if rt != nil && rt.Type(lang) == "generic_type" {
		rt = rt.ChildByFieldName("type", lang)
	}

	if rt == nil || rt.Type(lang) != "type_identifier" {
		return ""
	}

	switch name := rt.Text(src); name {
	case "Self":
		return "Self"
	case owner:
		if rustGeneric(rt, name, lang, src) {
			return "" // fn new<Shell>() -> Shell
		}
		return "owner"
	}
	return ""
}

// rustTakesSelf reports whether the Rust function item n takes self, in
// any form (&self, self: Box<Self>): a dot call can call it.
func rustTakesSelf(n *node, lang *gotreesitter.Language) bool {
	for _, p := range namedChildren(n.ChildByFieldName("parameters", lang)) {
		switch p.Type(lang) {
		case "self_parameter":
			return true
		case "parameter":
			if pat := p.ChildByFieldName("pattern", lang); pat != nil && pat.Type(lang) == "self" {
				return true
			}
		}
	}

	return false
}

// rustCallees keeps of cands, the repository's declarations of the name
// of c, a Rust call in from, those c can call (see the top of this file).
func (r *related) rustCallees(c call, from *parsedFile, cands []decl) []decl {
	cands = slices.DeleteFunc(cands, func(d decl) bool { return d.block != scope{} && !from.rustNestedReached(c, d) })

	// A nested function the call reaches is the one it means.
	nested := slices.DeleteFunc(slices.Clone(cands), func(d decl) bool { return d.block == scope{} })
	if len(nested) > 0 {
		return nested
	}

	method := func(d decl) bool { return d.callable && (d.inRustImpl() || d.trait != "") }
	switch {
	case c.qualifier == "":
		p := pos{c.line, c.col}
		ms := from.rs.enclosingInlineMod(p)
		if from.rs.hidden(ms, c.name, p, ms, true) {
			// A parameter, a local or an item of a block hides the
			// module's functions. Only a type may still be meant: a tuple
			// struct of the block.
			return slices.DeleteFunc(cands, func(d decl) bool { return d.callable })
		}

		return slices.DeleteFunc(cands, method)

	case c.path:
		q := lastSegment(c.qualifier)
		if q == "Self" {
			// The impl's or trait's own methods: Self names no module.
			fn, ok := r.rustEnclosingFn(from, pos{c.line, c.col})
			if !ok {
				return nil
			}

			// A function of the same inherent impl is Self's whatever
			// names its type (impl Short, an alias); in a trait's impl an
			// inherent function of the name would come first.
			same := slices.DeleteFunc(slices.Clone(cands), func(d decl) bool {
				return !d.callable || d.path != fn.path || d.owner == "" || d.impl != fn.impl || d.traitImpl
			})
			if len(same) > 0 {
				return same
			}

			if !r.rustSelfKnown(from, fn) {
				return nil
			}

			if fn.owner == "" { // a trait's: its own methods
				return slices.DeleteFunc(cands, func(d decl) bool { return !d.callable || d.trait != fn.trait })
			}
			return slices.DeleteFunc(cands, func(d decl) bool { return !r.rustMethodOf(d, fn.owner) })
		}

		// A path through a repository type calls its functions only. A
		// name not capitalized like a type is taken for a module's, which
		// spares searching for common ones (config::load()): its methods
		// are still left out, but not same-named free functions elsewhere.
		rest, _ := strings.CutSuffix(c.qualifier, q)
		ty := rustType{qualifier: strings.TrimSuffix(rest, "::"), name: q, at: pos{c.line, c.col}}
		if capitalized(q) {
			if name, ok := r.rustResolveType(from, ty); ok {
				// A path may name a trait (Bind::bind), so every kind of
				// type of the name counts: more than one is unknown.
				switch ds := r.rustTypeDecls(from, name); {
				case len(ds) > 1:
					return nil
				case len(ds) == 1 && ds[0].rustItem == "trait_item":
					return slices.DeleteFunc(cands, func(d decl) bool { return !d.callable || d.trait != name })
				case len(ds) == 1 && ds[0].rustItem == "type_item":
					return nil // an alias: not followed, and no module
				case len(ds) == 1:
					return slices.DeleteFunc(cands, func(d decl) bool { return !r.rustMethodOf(d, name) })
				}
			}
		}

		owner := from.unalias(call{name: q}).name
		return slices.DeleteFunc(cands, func(d decl) bool { return method(d) && d.owner != owner && d.trait != owner })
	}

	owner, ok := r.rustReceiverType(from, c)
	if !ok {
		return nil
	}

	return slices.DeleteFunc(cands, func(d decl) bool { return !d.receiver || !r.rustMethodOf(d, owner) })
}

// rustMethodOf reports whether the Rust function d belongs to an impl of
// typ, a repository type, as far as names tell: its impl names typ by a
// name, or a path whose first segment is a name, that its module binds in
// the crate. That is crate, self or super, a declaration of the module,
// or a use of the crate (use crate::shell::Shell, use crate::shell as
// transport). A type's name bound by an alias (use crate::other::Product
// as Shell), a name bound by a use from outside the crate, by a glob that
// may bring it, or by nothing the module declares (the prelude's, another
// crate's, a global path's) is another type's, as far as can be told.
func (r *related) rustMethodOf(d decl, typ string) bool {
	if !d.callable || d.owner != typ {
		return false
	}

	f := r.files[d.path]
	if f == nil || f.rs == nil {
		return false
	}

	// A path is the crate's by its first segment: then any type of typ's
	// name the path reaches is the repository's one.
	name := typ
	if root := d.ownerRoot; root != "" {
		if root == "Self" || !syntax.IsIdent(root) {
			return false
		}
		if rustRepoPrefixes[root] {
			return true
		}
		name = root
	}

	// What the name is where the impl is written: a local declaration
	// shadows a use (ok is false then), and a glob may bring any type.
	segs, lead, _, fromUse, globBlocked, ok := f.rs.resolveFirst(f.rs.enclosingInlineMod(d.impl), name, d.impl, false)
	switch {
	case globBlocked:
		return false
	case ok && fromUse:
		// A module may be imported under another name (use crate::shell
		// as transport), the type itself can't (see above).
		return !lead && len(segs) >= 2 && rustRepoPrefixes[segs[0]] && (d.ownerRoot != "" || segs[len(segs)-1] == typ)
	}

	return !ok
}

// rustEnclosingFn returns the innermost function around p of f that is a
// method of an impl or a trait.
func (r *related) rustEnclosingFn(f *parsedFile, p pos) (decl, bool) {
	var fn decl
	found := false
	for _, d := range f.decls {
		if d.callable && d.at.atOrBefore(p) && p.atOrBefore(d.endAt) && (!found || fn.encloses(d)) {
			fn, found = d, true
		}
	}

	return fn, found && (fn.owner != "" || fn.trait != "")
}

// rustSelfKnown reports whether the repository has one type of the name
// Self has in fn, of its kind (see rustOwnerKinds).
func (r *related) rustSelfKnown(f *parsedFile, fn decl) bool {
	if fn.owner == "" {
		return r.rustOne(f, fn.trait, rustTraitKinds)
	}
	return r.rustOne(f, fn.owner, rustOwnerKinds)
}

// rustOwnerKinds are the Rust items an impl's methods may belong to by
// name: a struct, an enum, or an alias of one. A trait of the name isn't
// one (impl dyn Trait aside, not covered), nor a type a bare type name
// names from edition 2021 on, which takes dyn Trait. rustTraitKinds are
// a trait's.
var (
	rustOwnerKinds = []string{"struct_item", "enum_item", "type_item"}
	rustTraitKinds = []string{"trait_item"}
)

// rustOne reports whether the repository's types named name of the kinds
// given are one struct or enum, or one trait.
func (r *related) rustOne(f *parsedFile, name string, kinds []string) bool {
	ds := slices.DeleteFunc(r.rustTypeDecls(f, name), func(d decl) bool { return !slices.Contains(kinds, d.rustItem) })
	return len(ds) == 1 && ds[0].rustItem != "type_item"
}

// rustTypeDecls returns the repository's declarations of Rust types named
// name, associated types aside.
func (r *related) rustTypeDecls(f *parsedFile, name string) []decl {
	return r.declsIn(call{name: name, kind: refType}, r.rustTypeFiles(f, name), func(string) bool { return true })
}

// rustReceiverType returns the name of the repository type of the
// receiver of c, a Rust method call in f, if it is known: the type of
// its root (x in x, x.f, x.f.g), then of each field, as its struct
// declares it (see rustFieldOf).
func (r *related) rustReceiverType(f *parsedFile, c call) (string, bool) {
	// A receiver with a call, an index or a tuple field (self.0) in it
	// has no chain: it is unknown.
	chain := strings.Split(c.chain, ".")
	if c.line == 0 || c.chain == "" || slices.ContainsFunc(chain, func(s string) bool { return !syntax.IsIdent(s) }) {
		return "", false
	}

	name, ok := r.rustRootType(f, chain[0], pos{c.line, c.col})
	if !ok {
		return "", false
	}

	for _, field := range chain[1:] {
		if name, ok = r.rustFieldOf(f, name, field); !ok {
			return "", false
		}
	}

	return name, true
}

// rustFieldChain returns the receiver n of a Rust method call as the
// names it is a chain of, joined by dots (self.ctx.tools), or "" when it
// is anything else: a call, an index, a tuple field, a parenthesized
// value.
func rustFieldChain(n *node, lang *gotreesitter.Language, src []byte) string {
	// The names from the last field back to the root, joined once.
	var names []string
	for n != nil && n.Type(lang) == "field_expression" {
		field := n.ChildByFieldName("field", lang)
		if field == nil || field.Type(lang) != "field_identifier" {
			return "" // self.0
		}

		names = append(names, field.Text(src))
		n = n.ChildByFieldName("value", lang)
	}

	if n == nil || (n.Type(lang) != "identifier" && n.Type(lang) != "self") {
		return ""
	}

	names = append(names, n.Text(src))
	slices.Reverse(names)
	return strings.Join(names, ".")
}

// rustFieldOf returns the name of the repository type of the field of the
// repository type owner, as the one struct of that name declares it, read
// where the struct is declared: its file's uses and modules say what the
// field's type is. It reports false for an enum, a union, a name of more
// than one type, a struct whose fields can't be read, a field it doesn't
// declare (one a Deref target has), or one whose type isn't a repository
// type for sure (see rustField).
func (r *related) rustFieldOf(f *parsedFile, owner, field string) (string, bool) {
	ds := slices.DeleteFunc(r.rustTypeDecls(f, owner), func(d decl) bool { return !slices.Contains(rustOwnerKinds, d.rustItem) })
	if len(ds) != 1 || ds[0].rustItem != "struct_item" {
		return "", false
	}

	sf := r.files[ds[0].path]
	if sf == nil || sf.rs == nil {
		return "", false
	}

	i := slices.IndexFunc(sf.rs.structs, func(st rustStruct) bool { return st.name == owner && st.at == ds[0].at })
	if i < 0 {
		return "", false
	}

	fld, ok := sf.rs.structs[i].fields[field]
	if !ok || !fld.ok {
		return "", false
	}

	return r.rustRepoType(sf, fld.ty)
}

// rustRootType returns the name of the repository type of the binding
// root, a name or self, as read at p in f, if it is known.
func (r *related) rustRootType(f *parsedFile, root string, p pos) (string, bool) {
	fn, ok := f.rs.innermostFn(p)
	if !ok {
		return "", false
	}

	// The binding the receiver names: the only one visible at p, so no
	// pattern, closure parameter or second let of its name hides it.
	// self can't be bound again.
	var visible []rustShadow
	if root != "self" {
		for _, s := range f.rs.shadows[root] {
			// An outer function's binding: a function item can't see it.
			outer := !fn.contains(s.scope.start) || !fn.contains(s.scope.end)
			if s.isValue && s.scope != (scope{}) && !outer && s.scope.contains(p) && (s.from == (pos{}) || s.from.atOrBefore(p)) {
				visible = append(visible, s)
			}
		}

		if len(visible) != 1 {
			return "", false
		}
	}

	i := slices.IndexFunc(f.rs.locals, func(l rustLocal) bool {
		if l.name != root || l.fn != fn || !l.scope.contains(p) || (l.from != (pos{}) && !l.from.atOrBefore(p)) {
			return false
		}
		return root == "self" || (visible[0].scope == l.scope && visible[0].from == l.from)
	})
	if i < 0 {
		return "", false
	}

	ty := f.rs.locals[i].ty
	name, ok := r.rustRepoType(f, ty)
	if !ok || (ty.assoc != "" && !r.rustAssocReturnsSelf(f, name, ty.assoc)) {
		return "", false
	}

	return name, true
}

// innermostFn returns the body of the innermost function item around p.
func (m *rustModule) innermostFn(p pos) (scope, bool) {
	var best scope
	found := false
	for _, s := range m.fns {
		if s.contains(p) && (!found || s.inside(best)) {
			best, found = s, true
		}
	}

	return best, found
}

// rustRepoType reports whether ty, written in f, is known to name the one
// struct or enum of the repository with its name: not a type of the
// standard library or a dependency, not one an in-scope glob may bring,
// not a prelude type.
func (r *related) rustRepoType(f *parsedFile, ty rustType) (string, bool) {
	name, ok := r.rustResolveType(f, ty)
	return name, ok && r.rustOne(f, name, rustOwnerKinds)
}

// rustResolveType returns the name of the type ty, written in f, is
// declared under, when it may be a repository type: not one of the
// standard library or a dependency, one an in-scope glob may bring, a
// prelude type or an associated type.
func (r *related) rustResolveType(f *parsedFile, ty rustType) (string, bool) {
	name := ty.name
	if f.spec.builtins[name] {
		return "", false
	}

	if ty.qualifier == "" {
		segs, _, _, fromUse, globBlocked, ok := f.rs.resolveFirst(f.rs.enclosingInlineMod(ty.at), name, ty.at, false)
		switch {
		case globBlocked:
			return "", false
		case ok && !fromUse:
			// Neither declared, imported nor brought by a glob: the
			// prelude's.
			return "", false
		case ok:
			if !rustModulePath(segs[:len(segs)-1]) {
				return "", false
			}
			name = segs[len(segs)-1] // use crate::shell::Shell as Sh
		}
	}

	if ty.qualifier != "" && !rustModulePath(strings.Split(strings.TrimPrefix(ty.qualifier, "::"), "::")) {
		return "", false // Self::Shell, Source::Shell: an associated type
	}

	c := call{qualifier: ty.qualifier, name: ty.name, path: ty.qualifier != "", structLit: true, line: ty.at.line, col: ty.at.col}
	if _, _, excluded := r.resolveRustCall(f, c); excluded || !syntax.IsIdent(name) {
		return "", false
	}

	return name, true
}

// rustModulePath reports whether segs, a Rust path's segments before its
// last, name modules as far as can be told: crate, self, super, or a name
// that isn't capitalized like a type (Self, Source), through which the
// path would name an associated item. A module named like a type is
// taken for one: the path is unknown.
func rustModulePath(segs []string) bool {
	for _, s := range segs {
		if s == "Self" || (!rustRepoPrefixes[s] && capitalized(s)) {
			return false
		}
	}

	return true
}

// rustThroughType reports whether the Rust path qualifier q ends in a type
// (Self, T, <T as Schema>), not a module, as rustModulePath tells them: a
// path through it names an item of that type.
func rustThroughType(q string) bool {
	last := lastSegment(q)
	return !syntax.IsIdent(last) || !rustModulePath([]string{last})
}

// rustTypeFiles returns the Rust files that name typ, parsed. A type of
// a common name (History) is in more files than a search keeps
// (maxGrepFiles): up to maxCallerGrepFiles are read, as for callers, since
// telling the type takes every declaration of its name. Past that, none.
func (r *related) rustTypeFiles(f *parsedFile, typ string) []string {
	if paths := r.grep(typ, f.spec.globs); len(paths) > 0 {
		return paths
	}

	key := "wide\x00" + typ + "\x00" + strings.Join(f.spec.globs, "\x00")
	if paths, ok := r.greps[key]; ok {
		return paths
	}

	paths, err := r.repo.Grep(r.ctx, typ, f.spec.globs...)
	if err != nil || len(paths) > maxCallerGrepFiles {
		paths = nil
	}

	r.parseAll(paths)
	r.greps[key] = paths
	return paths
}

// rustAssocReturnsSelf reports whether every function assoc of the
// repository type typ, as the files naming the type declare, returns Self,
// and there is one.
func (r *related) rustAssocReturnsSelf(f *parsedFile, typ, assoc string) bool {
	fns := r.declsIn(call{name: assoc}, r.rustTypeFiles(f, typ), func(string) bool { return true })
	fns = slices.DeleteFunc(fns, func(d decl) bool { return !r.rustMethodOf(d, typ) })
	return len(fns) > 0 && !slices.ContainsFunc(fns, func(d decl) bool { return !r.rustReturnsOwner(d, typ) })
}

// rustReturnsOwner reports whether the Rust method d returns typ, its
// impl's type: as Self, or by typ's name when d's file neither imports
// nor declares more than one type of that name, which could be another.
func (r *related) rustReturnsOwner(d decl, typ string) bool {
	switch d.returns {
	case "Self":
		return true
	case "owner":
		// impl Shell: its Shell and the result's are one name of one
		// scope, whatever binds it.
		if !d.qualifiedOwner {
			return true
		}

		f := r.files[d.path]
		if f == nil || f.rs == nil || len(f.rs.uses[typ]) > 0 {
			return false
		}

		types := 0
		for _, s := range f.rs.shadows[typ] {
			if s.isTypeMod {
				types++
			}
		}
		return types <= 1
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

	for i := 0; i < ps.NamedChildCount(); i++ {
		p := ps.NamedChild(i)
		if p.Type(lang) != "self_parameter" {
			continue
		}

		ref, mut := false, false
		for j := 0; j < p.ChildCount(); j++ {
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
// the first segment of its type's path, if it is one (crate for impl
// crate::other::Popup<T>, see rustPathRoot), and whether it implements a
// trait.
func rustImpl(n *node, lang *gotreesitter.Language, src []byte) (start pos, root string, trait bool) {
	impl := rustImplOf(n, lang)
	if impl == nil {
		return pos{}, "", false
	}

	ty := impl.ChildByFieldName("type", lang)
	for ty != nil && slices.Contains([]string{"generic_type", "reference_type", "pointer_type"}, ty.Type(lang)) {
		ty = ty.ChildByFieldName("type", lang)
	}

	if ty != nil && ty.Type(lang) == "scoped_type_identifier" {
		root = "::" // impl ::Popup: a global path of one segment
		if path := ty.ChildByFieldName("path", lang); path != nil {
			root = rustPathRoot(path, lang, src)
		}
	}

	return startPos(impl), root, impl.ChildByFieldName("trait", lang) != nil
}

// rustPathRoot returns the first segment of the Rust path n, a type's
// qualifier, as the syntax tree has it: crate, self, super or a name, or
// "::" for a global path (::dep::Popup).
func rustPathRoot(n *node, lang *gotreesitter.Language, src []byte) string {
	for n != nil && n.Type(lang) == "scoped_identifier" {
		path := n.ChildByFieldName("path", lang)
		if path == nil {
			return "::"
		}
		n = path
	}

	return n.Text(src)
}
