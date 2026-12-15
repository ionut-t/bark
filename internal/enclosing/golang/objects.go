package golang

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"go/types"
	"path"
	"strings"
	"unicode"
)

// AssumedPackageName returns the name goimports assumes the Go package at
// importPath has, and names it by when it doesn't: the last element, or
// the one before a major version (k8s.io/klog/v2 is klog), without a "go-"
// prefix and from the first character a name can't hold on (go-store is
// store, gopkg.in/ini.v1 is ini).
func AssumedPackageName(importPath string) string {
	base := path.Base(importPath)

	// k8s.io/klog/v2: the element before the major version.
	if v, ok := strings.CutPrefix(base, "v"); ok && path.Dir(importPath) != "." {
		if v != "" && strings.Trim(v, "0123456789") == "" {
			base = path.Base(path.Dir(importPath))
		}
	}

	base = strings.TrimPrefix(base, "go-")

	notInName := func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	}
	if i := strings.IndexFunc(base, notInName); i >= 0 {
		base = base[:i]
	}

	if base == "" {
		return path.Base(importPath)
	}

	return base
}

// inRepo reports whether obj is declared in the repository's source.
func (c *Checker) inRepo(obj types.Object) bool {
	if obj == nil || obj.Pkg() == nil {
		return false
	}

	return !c.stubs[obj.Pkg()] && obj.Pos().IsValid()
}

// key names obj by where it is declared, alike in every package that
// sees it.
func (c *Checker) key(obj types.Object) string {
	if f, ok := obj.(*types.Func); ok {
		obj = f.Origin()
	}

	p := c.pos(obj.Pos())
	return fmt.Sprintf("%s:%d:%d", p.Filename, p.Line, p.Column)
}

// position returns where obj's name is declared.
func (c *Checker) position(obj types.Object) token.Position {
	return c.pos(obj.Pos())
}

// pos returns where p is in its file, by the file's own lines: not those
// a //line directive names (a generated file's template), which the diff
// and the repository know nothing of.
func (c *Checker) pos(p token.Pos) token.Position {
	return c.fset.PositionFor(p, false)
}

// interfaceOf returns the named interface fn, an interface's method, is
// declared by, or nil.
func interfaceOf(fn *types.Func) *types.Named {
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return nil
	}

	if !types.IsInterface(sig.Recv().Type()) {
		return nil
	}

	return named(sig.Recv().Type())
}

// named returns the named type t is, or points to, or nil.
func named(t types.Type) *types.Named {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}

	n, _ := types.Unalias(t).(*types.Named)
	return n
}

// eachNamed calls visit with the declared types t is spelled with,
// aliases as written.
func eachNamed(t types.Type, visit func(*types.TypeName)) {
	seen := map[types.Type]bool{}

	var walk func(t types.Type)
	walk = func(t types.Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true

		switch t := t.(type) {
		case *types.Alias:
			visit(t.Obj())
			for a := range t.TypeArgs().Types() {
				walk(a)
			}
		case *types.Named:
			visit(t.Origin().Obj())
			for a := range t.TypeArgs().Types() {
				walk(a)
			}
		case *types.Pointer:
			walk(t.Elem())
		case *types.Slice:
			walk(t.Elem())
		case *types.Array:
			walk(t.Elem())
		case *types.Map:
			walk(t.Key())
			walk(t.Elem())
		case *types.Chan:
			walk(t.Elem())
		case *types.Signature:
			for v := range t.Params().Variables() {
				walk(v.Type())
			}
			for v := range t.Results().Variables() {
				walk(v.Type())
			}
		}
	}

	walk(t)
}

// eachResult visits the types fn's results are spelled with.
func eachResult(fn *types.Func, visit func(*types.TypeName)) {
	sig, ok := fn.Type().(*types.Signature)
	if !ok {
		return
	}

	for v := range sig.Results().Variables() {
		eachNamed(v.Type(), visit)
	}
}

// invalid reports whether t holds a type that couldn't be told.
func invalid(t types.Type) bool {
	bad := false
	seen := map[types.Type]bool{}

	var walk func(t types.Type)
	walk = func(t types.Type) {
		if t == nil || bad || seen[t] {
			return
		}
		seen[t] = true

		switch t := t.(type) {
		case *types.Basic:
			bad = t.Kind() == types.Invalid
		case *types.Alias:
			walk(types.Unalias(t))
		case *types.Pointer:
			walk(t.Elem())
		case *types.Slice:
			walk(t.Elem())
		case *types.Array:
			walk(t.Elem())
		case *types.Map:
			walk(t.Key())
			walk(t.Elem())
		case *types.Chan:
			walk(t.Elem())
		case *types.Signature:
			for v := range t.Params().Variables() {
				walk(v.Type())
			}
			for v := range t.Results().Variables() {
				walk(v.Type())
			}
		case *types.Named:
			for a := range t.TypeArgs().Types() {
				walk(a)
			}
		}
	}

	walk(t)
	return bad
}

// implements reports whether the named type t, or a pointer to it,
// implements the interface iface, as far as can be told: not when iface
// embeds what can't be told (see complete), nor when a signature of it
// holds a type that couldn't be told, which would match anything.
func (c *Checker) implements(t *types.Named, iface *types.Named) bool {
	it, ok := iface.Underlying().(*types.Interface)
	if !ok || types.IsInterface(t) {
		return false
	}

	// Generic types are left out: which instance is meant is unknown.
	if t.TypeParams().Len() > 0 || iface.TypeParams().Len() > 0 {
		return false
	}

	if !c.complete(iface.Obj(), map[types.Object]bool{}) {
		return false
	}

	for m := range it.Methods() {
		if invalid(m.Type()) {
			return false
		}
	}

	return types.Implements(t, it) || types.Implements(types.NewPointer(t), it)
}

// complete reports whether the method set of tn, a repository interface,
// is all declared in the repository: each interface it embeds is one of
// the repository's, complete too. One outside the repository (k8s's
// rest.CollectionDeleter) may declare any method.
func (c *Checker) complete(tn types.Object, seen map[types.Object]bool) bool {
	if seen[tn] {
		return true
	}
	seen[tn] = true

	// error declares Error() string, and nothing else.
	if tn == types.Universe.Lookup("error") {
		return true
	}

	name, ok := tn.(*types.TypeName)
	if !ok || !c.inRepo(tn) {
		return false
	}

	ts := c.typeSpec(name)
	if ts == nil {
		return false
	}

	it, ok := ast.Unparen(ts.Type).(*ast.InterfaceType)
	if !ok {
		// type Store = other.Store, type Store other.Store: the other's.
		id := typeIdent(ts.Type)
		if id == nil {
			return false
		}

		return c.complete(c.resolveTypeIdent(name, ts, id), seen)
	}

	return c.completeLiteral(name, ts, it, seen)
}

// completeLiteral reports whether the interface it, written in the
// declaration ts of tn, declares all its methods: each it embeds is
// complete, or an interface written in place whose own are.
func (c *Checker) completeLiteral(tn *types.TypeName, ts *ast.TypeSpec, it *ast.InterfaceType, seen map[types.Object]bool) bool {
	for _, fd := range it.Methods.List {
		if len(fd.Names) > 0 {
			continue // a method
		}

		if inline, ok := ast.Unparen(fd.Type).(*ast.InterfaceType); ok {
			if !c.completeLiteral(tn, ts, inline, seen) {
				return false
			}
			continue
		}

		id := typeIdent(fd.Type)
		if id == nil {
			return false // a union or an inline constraint
		}

		if !c.complete(c.resolveTypeIdent(tn, ts, id), seen) {
			return false
		}
	}

	return true
}

// typeIdent returns the name a type expression ends with, for Name and
// pkg.Name, or nil.
func typeIdent(e ast.Expr) *ast.Ident {
	switch e := ast.Unparen(e).(type) {
	case *ast.Ident:
		return e
	case *ast.SelectorExpr:
		return e.Sel
	}

	return nil
}

// testSupport reports whether the Go file p is test code: a test file or
// one named for tests (test_helpers.go), or a file of a package that by
// Go's convention supports tests (httptest, dbtest, mocks, fakes).
func testSupport(p string, pkg *types.Package) bool {
	if testNamed(p) {
		return true
	}

	if pkg == nil {
		return false
	}

	name := strings.ToLower(pkg.Name())
	switch {
	case strings.HasSuffix(name, "test"), strings.HasSuffix(name, "tests"):
		return true
	case strings.HasPrefix(name, "mock"), strings.HasPrefix(name, "fake"):
		return true
	}

	return false
}

// testNamed reports whether the Go file p is a test file, or one named
// for tests: test_helpers.go.
func testNamed(p string) bool {
	return IsTest(p) || strings.HasPrefix(path.Base(p), "test_")
}

// visibleFrom reports whether obj may be what a name in tf, the file p,
// means: a declaration of a test file only to a test file, as the go
// tool builds them, and, in a file checked for a build of its own (see
// variant), one of a file that build takes. A package it imports is
// checked for the default build, and may declare the name in a file of
// that build alone.
func (c *Checker) visibleFrom(obj types.Object, tf *file, p string) bool {
	if !obj.Pos().IsValid() {
		return true
	}

	decl := c.position(obj).Filename
	if !IsTest(p) && IsTest(decl) {
		return false
	}

	if tf.build == nil || !c.inRepo(obj) {
		return true
	}

	return c.takes(tf.build, decl)
}

// takes reports whether the build b takes the Go file p.
func (c *Checker) takes(b *build.Context, p string) bool {
	k := buildFile{build: b, path: p}
	if ok, found := c.taken[k]; found {
		return ok
	}

	c.taken[k] = c.matchFile(b, p)

	return c.taken[k]
}

// shadowed reports whether s, a field or method promoted through embedded
// fields, may not be what Go selects: a type from outside the repository,
// whose members are unknown (see placeholders), or one that couldn't be
// told, is embedded no deeper than s is found; a member of it of the
// name would be selected instead, or make the selection ambiguous.
func (c *Checker) shadowed(s *types.Selection) bool {
	depth := len(s.Index()) - 1
	if depth == 0 {
		return false
	}

	return c.unknownEmbedded(s.Recv(), 1, depth, map[types.Type]int{})
}

// unknownEmbedded reports whether the struct t, whose embedded fields'
// members are at level, or a struct it embeds, down to depth, embeds a
// type whose members are unknown. A type reached again is looked into
// again when by a shorter path, whose depth left reaches further.
func (c *Checker) unknownEmbedded(t types.Type, level, depth int, seen map[types.Type]int) bool {
	if n := named(t); n != nil {
		if at, ok := seen[n]; ok && at <= level {
			return false
		}
		seen[n] = level
	}

	st, ok := underlyingStruct(t)
	if !ok {
		return false
	}

	for f := range st.Fields() {
		if !f.Embedded() {
			continue
		}

		if invalid(f.Type()) {
			return true
		}

		if n := named(f.Type()); n != nil && c.stubs[n.Obj().Pkg()] {
			return true
		}

		if level < depth && c.unknownEmbedded(f.Type(), level+1, depth, seen) {
			return true
		}
	}

	return false
}

// viaInterface returns the named interface a call of the method s selects
// goes through: the type it's selected on, the embedded field it's
// promoted from, or a type parameter's constraint; ok reports a call
// through an interface, though nil when that one has no name.
func viaInterface(s *types.Selection) (iface *types.Named, ok bool) {
	t := s.Recv()

	idx := s.Index()
	for _, x := range idx[:len(idx)-1] {
		st, isStruct := underlyingStruct(t)
		if !isStruct || x >= st.NumFields() {
			return nil, false
		}
		t = st.Field(x).Type()
	}

	if tp, isParam := types.Unalias(t).(*types.TypeParam); isParam {
		t = tp.Constraint()
	}

	if !types.IsInterface(t) {
		return nil, false
	}

	return named(t), true
}

// as returns the named type n as the package pkg sees it, its own or one
// it imports: the Checker may check a package more than once (with its
// test files, for another build), and the types of one check aren't
// identical to another's. Past what can be told, n itself.
func as(pkg *types.Package, n *types.Named) *types.Named {
	if m, ok := asIn(pkg, n); ok {
		return m
	}

	return n
}

// asIn returns the named type n as the package pkg sees it (see as), and
// whether pkg sees n's package: itself, or one it imports.
func asIn(pkg *types.Package, n *types.Named) (*types.Named, bool) {
	if pkg == nil || n == nil || n.Obj().Pkg() == nil {
		return n, false
	}

	own := n.Obj().Pkg()
	if n.Obj().Parent() != own.Scope() || n.TypeArgs().Len() > 0 {
		return n, true // a local type, or an instance
	}

	seen := pkg
	if pkg.Path() != own.Path() {
		seen = nil
		for _, imp := range pkg.Imports() {
			if imp.Path() == own.Path() {
				seen = imp
				break
			}
		}
	}

	if seen == nil {
		return n, false
	}

	return lookupNamed(seen, n)
}

// lookupNamed returns the type of pkg named as n, a package-level type,
// is, and whether pkg declares one.
func lookupNamed(pkg *types.Package, n *types.Named) (*types.Named, bool) {
	if pkg == n.Obj().Pkg() {
		return n, true
	}

	tn, ok := pkg.Scope().Lookup(n.Obj().Name()).(*types.TypeName)
	if !ok {
		return nil, false
	}

	m := named(tn.Type())
	return m, m != nil
}

// typeSignature returns the types the declaration of tn names that a
// value of it has too: those a struct embeds, an interface's embedded
// interfaces (not its methods' signatures: what a change calls through
// it is followed apart), or what it is defined from or an alias of.
func (c *Checker) typeSignature(tn *types.TypeName) []*types.TypeName {
	ts := c.typeSpec(tn)
	if ts == nil {
		return nil
	}

	var exprs []ast.Expr
	switch t := ts.Type.(type) {
	case *ast.StructType:
		exprs = embedded(t.Fields)
	case *ast.InterfaceType:
		exprs = embedded(t.Methods)
	default:
		exprs = []ast.Expr{t}
	}

	var out []*types.TypeName
	for _, e := range exprs {
		ast.Inspect(e, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncType); ok {
				return false // func(Req) Resp: not what a value has
			}

			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}

			o, ok := c.resolveTypeIdent(tn, ts, id).(*types.TypeName)
			if !ok || o == tn {
				return true
			}

			if _, isParam := o.Type().(*types.TypeParam); !isParam {
				out = append(out, o)
			}

			return true
		})
	}

	return out
}

// embedded returns the types fields embeds.
func embedded(fields *ast.FieldList) []ast.Expr {
	var out []ast.Expr
	for _, fd := range fields.List {
		if len(fd.Names) == 0 {
			out = append(out, fd.Type)
		}
	}

	return out
}

// Span is a range of lines, the first and last.
type Span struct {
	Start int
	End   int
}

// members returns the fields of the struct tn declares, or the methods
// of the interface, by name, with the lines declaring each.
func (c *Checker) members(tn *types.TypeName) map[string][]Span {
	ts := c.typeSpec(tn)
	if ts == nil {
		return nil
	}

	var fields *ast.FieldList
	switch t := ast.Unparen(ts.Type).(type) {
	case *ast.StructType:
		fields = t.Fields
	case *ast.InterfaceType:
		fields = t.Methods
	default:
		return nil
	}

	line := func(p token.Pos) int {
		return c.pos(p).Line
	}

	out := map[string][]Span{}
	for _, fd := range fields.List {
		sp := Span{Start: line(fd.Pos()), End: line(fd.End())}

		for _, n := range fd.Names {
			out[n.Name] = append(out[n.Name], sp)
		}

		if len(fd.Names) > 0 {
			continue
		}

		// Embedded: *Base, Box[T].
		if id := typeIdent(embeddedName(fd.Type)); id != nil {
			out[id.Name] = append(out[id.Name], sp)
		}
	}

	return out
}

// embeddedName returns the type an embedded field's type names, without
// a pointer or type arguments.
func embeddedName(t ast.Expr) ast.Expr {
	if star, ok := t.(*ast.StarExpr); ok {
		t = star.X
	}

	switch ix := t.(type) {
	case *ast.IndexExpr:
		return ix.X
	case *ast.IndexListExpr:
		return ix.X
	}

	return t
}

// typeSpec returns the declaration of the type tn.
func (c *Checker) typeSpec(tn *types.TypeName) *ast.TypeSpec {
	p := c.position(tn)

	idx, ok := c.specs[p.Filename]
	if !ok {
		idx = c.indexTypeSpecs(p.Filename)
		c.specs[p.Filename] = idx
	}

	return idx[p.Offset]
}

// indexTypeSpecs returns the type declarations of the file p by their
// name's offset.
func (c *Checker) indexTypeSpecs(p string) map[int]*ast.TypeSpec {
	idx := map[int]*ast.TypeSpec{}

	s := c.source(p)
	if s == nil {
		return idx
	}

	ast.Inspect(s.file, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok {
			idx[c.pos(ts.Name.Pos()).Offset] = ts
		}

		return true
	})

	return idx
}

// resolveTypeIdent returns what id, in the declaration ts of tn, names:
// from the typed syntax when its package was checked with bodies, else
// from its package's scope and its file's imports.
func (c *Checker) resolveTypeIdent(tn *types.TypeName, ts *ast.TypeSpec, id *ast.Ident) types.Object {
	path := c.position(tn).Filename

	if tf := c.infos[path]; tf != nil && tf.info.Uses != nil {
		if o, ok := tf.info.Uses[id]; ok {
			return o
		}
	}

	pkg := tn.Pkg()
	if pkg == nil || tn.Parent() != pkg.Scope() {
		return nil // a local type, of a package checked without bodies
	}

	if typeParamNamed(ts, id.Name) {
		return nil
	}

	s := c.source(path)
	if s == nil {
		return nil
	}

	// A qualified name: the package its file imports under the
	// qualifier. Only its last part is resolved; the qualifier itself
	// names a package.
	if qual := qualifierOf(ts, id); qual != nil {
		x, ok := qual.X.(*ast.Ident)
		if !ok {
			return nil
		}

		imp := c.importedAs(s.file, x.Name)
		if imp == nil {
			return nil
		}

		return imp.Scope().Lookup(id.Name)
	}

	// The qualifier of a qualified name is no type.
	for _, is := range s.file.Imports {
		if is.Name != nil && is.Name.Name == id.Name {
			return nil
		}
	}

	// The package's, else a predeclared name's (error).
	_, obj := pkg.Scope().LookupParent(id.Name, token.NoPos)
	return obj
}

// typeParamNamed reports whether ts declares a type parameter name.
func typeParamNamed(ts *ast.TypeSpec, name string) bool {
	if ts.TypeParams == nil {
		return false
	}

	for _, f := range ts.TypeParams.List {
		for _, n := range f.Names {
			if n.Name == name {
				return true
			}
		}
	}

	return false
}

// qualifierOf returns the selector pkg.Name in ts that selects id, or
// nil.
func qualifierOf(ts *ast.TypeSpec, id *ast.Ident) *ast.SelectorExpr {
	var qual *ast.SelectorExpr
	ast.Inspect(ts, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel == id {
			qual = sel
		}

		return qual == nil
	})

	return qual
}

// importedAs returns the loaded package f imports under name, or nil.
func (c *Checker) importedAs(f *ast.File, name string) *types.Package {
	for _, is := range f.Imports {
		imp := c.pkgs[strings.Trim(is.Path.Value, "`\"")]
		if imp == nil {
			continue
		}

		local := imp.Name()
		if is.Name != nil {
			local = is.Name.Name
		}

		if local == name {
			return imp
		}
	}

	return nil
}
