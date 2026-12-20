package enclosing

import (
	"cmp"
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Rust receivers: Related matches a Rust call to repository methods only
// when it can tell the method's type.
//
//   - A method call (x.m()) matches the methods of x's type, when that is
//     known to be one struct or enum of the repository: x is self in an impl
//     of it, or a parameter or let of the calling function with that type
//     written (s: &Shell, let s: Shell), or a let built as Shell { ... } or
//     by Shell::f(...) where every method f of Shell returns Self. Any other
//     receiver (a field, a call's result, a generic, a type from outside the
//     repository) matches nothing.
//   - A path call matches methods only through their type: Shell::m and
//     Self::m (in an impl of Shell) match Shell's methods, while a module's
//     path (crate::keymap::m, self::m, super::m) and a bare call (m(), or a
//     function a use imports) match free functions only.
//
// Not covered, so unknown: a type written through an alias (type S =
// Shell), a smart pointer around a repository type (Box<Shell>, Rc<Shell>),
// methods reached through Deref, and trait methods declared only in the
// trait. A repository type whose name more than one type declaration has
// (an impl's or trait's associated type aside, which a bare name never
// is) is unknown too: the methods' owners are names, not declarations. So
// is one named in more than maxCallerGrepFiles files.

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

		impl := rustImplOf(f, fn, lang)
		if impl == nil {
			return // a trait's default method: self is any implementor
		}

		if ty, ok := rustTypeOf(f, impl.ChildByFieldName("type", lang), impl, lang, src); ok {
			sc := scopeOf(body)
			rs.locals = append(rs.locals, rustLocal{name: "self", fn: sc, scope: sc, ty: ty})
		}

	case "parameter":
		fn, body, ok := rustParamFunc(f, n, lang)
		if !ok {
			return
		}

		pat := n.ChildByFieldName("pattern", lang)
		if pat == nil || pat.Type(lang) != "identifier" {
			return
		}

		if ty, ok := rustTypeOf(f, n.ChildByFieldName("type", lang), rustImplOf(f, fn, lang), lang, src); ok {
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

		impl := rustImplOf(f, fn, lang)
		ty, ok := rustTypeOf(f, n.ChildByFieldName("type", lang), impl, lang, src)
		if !ok && n.ChildByFieldName("type", lang) == nil {
			ty, ok = rustValueType(f, n.ChildByFieldName("value", lang), impl, lang, src)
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
func rustImplOf(f *parsedFile, fn *node, lang *gotreesitter.Language) *node {
	list := f.parent(fn)
	if list == nil || list.Type(lang) != "declaration_list" {
		return nil
	}

	if impl := f.parent(list); impl != nil && impl.Type(lang) == "impl_item" {
		return impl
	}

	return nil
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
func rustTypeOf(f *parsedFile, n, impl *node, lang *gotreesitter.Language, src []byte) (rustType, bool) {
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
			return rustTypeOf(f, impl.ChildByFieldName("type", lang), nil, lang, src)
		}

		if rustGeneric(f, n, name, lang, src) {
			return rustType{}, false
		}
		return rustType{name: name, at: startPos(n)}, isIdent(name)

	case "scoped_type_identifier":
		c, ok := readRustPath(n, lang, src)
		if !ok {
			return rustType{}, false
		}
		return rustType{qualifier: c.qualifier, name: c.name, at: startPos(n)}, true
	}

	return rustType{}, false
}

// rustValueType reads the type of a let's value when it is built by its
// type: a struct expression (Shell { ... }, Self { ... }) or a call of a
// type's function (Shell::new(), Self::new()), whose result lookups check
// is Self.
func rustValueType(f *parsedFile, v, impl *node, lang *gotreesitter.Language, src []byte) (rustType, bool) {
	if v == nil {
		return rustType{}, false
	}

	switch v.Type(lang) {
	case "struct_expression":
		return rustTypeOf(f, v.ChildByFieldName("name", lang), impl, lang, src)

	case "call_expression":
		fn := v.ChildByFieldName("function", lang)
		if fn == nil || fn.Type(lang) != "scoped_identifier" {
			return rustType{}, false
		}

		name, path := fn.ChildByFieldName("name", lang), fn.ChildByFieldName("path", lang)
		if name == nil || path == nil || !isIdent(name.Text(src)) {
			return rustType{}, false
		}

		var ty rustType
		var ok bool
		switch path.Type(lang) {
		case "identifier":
			// Shell::new(): the path parses as a value's name.
			if text := path.Text(src); text == "Self" {
				if impl != nil {
					ty, ok = rustTypeOf(f, impl.ChildByFieldName("type", lang), nil, lang, src)
				}
			} else if !rustGeneric(f, path, text, lang, src) {
				ty, ok = rustType{name: text, at: startPos(path)}, isIdent(text)
			}
		case "generic_type": // Shell::<u8>::new()
			ty, ok = rustTypeOf(f, path, impl, lang, src)
		case "scoped_identifier": // crate::shell::Shell::new()
			if c, read := readRustPath(path, lang, src); read {
				ty, ok = rustType{qualifier: c.qualifier, name: c.name, at: startPos(path)}, true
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
// parameter of a function, impl or trait around n.
func rustGeneric(f *parsedFile, n *node, name string, lang *gotreesitter.Language, src []byte) bool {
	for p := f.parent(n); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "function_item", "impl_item", "trait_item":
		default:
			continue
		}

		for _, tp := range namedChildren(p.ChildByFieldName("type_parameters", lang)) {
			if tp.Type(lang) != "type_parameter" {
				continue
			}

			if tn := tp.ChildByFieldName("name", lang); tn != nil && tn.Text(src) == name {
				return true
			}
		}
	}

	return false
}

// rustReturnsSelf reports whether the Rust function item n returns Self
// or owner, the type of its impl, generic arguments aside.
func rustReturnsSelf(n *node, owner string, lang *gotreesitter.Language, src []byte) bool {
	rt := n.ChildByFieldName("return_type", lang)
	if rt != nil && rt.Type(lang) == "generic_type" {
		rt = rt.ChildByFieldName("type", lang)
	}

	if rt == nil || rt.Type(lang) != "type_identifier" {
		return false
	}

	name := rt.Text(src)
	return name == "Self" || name == owner
}

// rustCallees keeps of cands, the repository's declarations of the name
// of c, a Rust call in from, those c can call (see the top of this file).
func (r *related) rustCallees(c call, from *parsedFile, cands []decl) []decl {
	method := func(d decl) bool { return d.callable && (d.owner != "" || d.trait != "") }
	switch {
	case c.qualifier == "":
		return slices.DeleteFunc(cands, method)

	case c.path:
		q := lastSegment(c.qualifier)
		if q == "Self" {
			// The impl's or trait's own methods: Self names no module.
			fn, ok := from.enclosingCallable(c.line)
			if !ok || (fn.owner == "" && fn.trait == "") {
				return nil
			}

			owner := cmp.Or(fn.owner, fn.trait)
			return slices.DeleteFunc(cands, func(d decl) bool { return !method(d) || (d.owner != owner && d.trait != owner) })
		}

		owner := from.unalias(call{name: q}).name
		return slices.DeleteFunc(cands, func(d decl) bool { return method(d) && d.owner != owner && d.trait != owner })
	}

	owner, ok := r.rustReceiverType(from, c)
	if !ok {
		return nil
	}

	return slices.DeleteFunc(cands, func(d decl) bool { return !method(d) || d.owner != owner })
}

// rustReceiverType returns the name of the repository type of the
// receiver of c, a Rust method call in f, if it is known.
func (r *related) rustReceiverType(f *parsedFile, c call) (string, bool) {
	q := c.qualifier
	if c.line == 0 || (q != "self" && !isIdent(q)) {
		return "", false
	}

	p := pos{c.line, c.col}
	fn, ok := f.rs.innermostFn(p)
	if !ok {
		return "", false
	}

	// The binding the receiver names: the only one visible at p, so no
	// pattern, closure parameter or second let of its name hides it.
	// self can't be bound again.
	var visible []rustShadow
	if q != "self" {
		for _, s := range f.rs.shadows[q] {
			if s.isValue && s.scope != (scope{}) && s.scope.contains(p) && (s.from == (pos{}) || s.from.atOrBefore(p)) {
				visible = append(visible, s)
			}
		}

		if len(visible) != 1 {
			return "", false
		}
	}

	i := slices.IndexFunc(f.rs.locals, func(l rustLocal) bool {
		if l.name != q || l.fn != fn || !l.scope.contains(p) || (l.from != (pos{}) && !l.from.atOrBefore(p)) {
			return false
		}
		return q == "self" || (visible[0].scope == l.scope && visible[0].from == l.from)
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
			name = segs[len(segs)-1] // use crate::shell::Shell as Sh
		}
	}

	c := call{qualifier: ty.qualifier, name: ty.name, path: ty.qualifier != "", structLit: true, line: ty.at.line, col: ty.at.col}
	if _, _, excluded := r.resolveRustCall(f, c); excluded || !isIdent(name) {
		return "", false
	}

	ds := r.declsIn(call{name: name, kind: refType}, r.rustTypeFiles(f, name), func(string) bool { return true })
	ds = slices.DeleteFunc(ds, func(d decl) bool { return d.associated })
	return name, len(ds) == 1 && ds[0].nominal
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
	fns = slices.DeleteFunc(fns, func(d decl) bool { return !d.callable || d.owner != typ })
	return len(fns) > 0 && !slices.ContainsFunc(fns, func(d decl) bool { return !d.returnsSelf })
}
