package golang

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
)

// Def is a declaration the change uses: where its name is, the members of
// it the change reads, the lines declaring each of its fields or methods
// (a type's), and its label when not "definition of".
type Def struct {
	Path     string
	Line     int
	Name     string
	Accessed map[string]bool
	Members  map[string][]Span
	Label    string

	// key names the declaration (see Checker.key): two on one line are
	// two.
	key string
}

// Defs are the definitions the changed lines use, by tier: types,
// functions called, and one step further.
type Defs struct {
	Types  []Def
	Calls  []Def
	Deeper []Def
}

// The tiers of what Definitions finds.
const (
	tierTypes = iota
	tierCalls
	tierDeeper
)

// found is a declaration Definitions found, in a tier, from a file.
type found struct {
	obj  types.Object
	tier int

	// method is the interface method called, when obj is the interface
	// declaring it, and via the interface it's called through, nil when
	// that one has no name (see viaInterface).
	method *types.Func
	via    *types.Named

	// from is the file of the use.
	from string
}

// finder collects what Definitions finds.
type finder struct {
	c *Checker

	// seen are the keys of the declarations found, and accessed the
	// members read of each, by key.
	seen     map[string]bool
	accessed map[string]map[string]bool

	// first is what the target lines use, next one step further, and
	// impls the implementations of the interface methods they call.
	first []found
	next  []found
	impls []Def
}

// Definitions finds what the target lines of Go files use, by file: the
// types, functions and methods they name, a call through an interface as
// the interface's declaration and, apart, at most MaxImplementations
// implementations, the types of the parameters they use and of the fields
// they read through a method's receiver, then the result types of the
// functions found, the types a found type embeds or is defined from.
func (c *Checker) Definitions(targets map[string]map[int]bool) Defs {
	f := &finder{
		c:        c,
		seen:     map[string]bool{},
		accessed: map[string]map[string]bool{},
	}

	for _, p := range slices.Sorted(maps.Keys(targets)) {
		f.scan(p, targets[p])
	}

	f.followFirst()

	return f.defs()
}

// add records obj, if the repository's and not found yet.
func (f *finder) add(obj types.Object, tier int, from string) {
	f.addFound(found{obj: obj, tier: tier, from: from})
}

// addFound records fo, if its declaration is the repository's and not
// found yet; a call through an interface is found once per method, the
// interface it's called through, the build of the file it's from, and,
// from a test, its package, whose fakes it reaches (see
// implementations). Each is shown once (see defs).
func (f *finder) addFound(fo found) {
	if !f.c.inRepo(fo.obj) {
		return
	}

	k := f.c.key(fo.obj)
	if fo.method != nil {
		k += "." + fo.method.Name()

		if fo.via != nil {
			k += " via " + f.c.key(fo.via.Obj())
		}

		// The build and, for a test, the package a call is from decide
		// what implementations it reaches.
		tf := f.c.fileOf(fo.from)
		if tf != nil && tf.build != nil {
			k += " for " + buildKey(tf.build)
		}

		if testNamed(fo.from) {
			k += " from tests of "
			if tf != nil && tf.pkg != nil {
				k += tf.pkg.Path()
			} else {
				k += path.Dir(fo.from)
			}
		}
	}

	if f.seen[k] {
		return
	}
	f.seen[k] = true

	if fo.tier == tierDeeper {
		f.next = append(f.next, fo)
	} else {
		f.first = append(f.first, fo)
	}
}

// addTypes records the declared types t is spelled with.
func (f *finder) addTypes(t types.Type, tier int, from string) {
	eachNamed(t, func(tn *types.TypeName) {
		f.add(tn, tier, from)
	})
}

// access records that member of owner is read.
func (f *finder) access(owner types.Object, member string) {
	if owner == nil || !f.c.inRepo(owner) {
		return
	}

	k := f.c.key(owner)
	if f.accessed[k] == nil {
		f.accessed[k] = map[string]bool{}
	}
	f.accessed[k][member] = true
}

// scan records what lines of the Go file p use.
func (f *finder) scan(p string, lines map[int]bool) {
	c := f.c

	tf := c.fileOf(p)
	if tf == nil {
		return
	}

	sels, funcs := selectorsAndFuncs(tf.file)
	inType := typeIdents(tf.file)

	var params []types.Object
	ast.Inspect(tf.file, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok || !lines[c.pos(id.Pos()).Line] {
			return true
		}

		obj, ok := tf.info.Uses[id]
		if !ok {
			obj = c.unchecked(tf, id, sels[id], inType[id])
		}

		if obj != nil && !c.visibleFrom(obj, tf, p) {
			return true
		}

		var s *types.Selection
		if sel := sels[id]; sel != nil {
			s = tf.info.Selections[sel]
		}

		if s != nil && c.shadowed(s) {
			return true
		}

		switch o := obj.(type) {
		case *types.TypeName:
			if _, isParam := o.Type().(*types.TypeParam); !isParam {
				f.add(o, tierTypes, p)
			}
		case *types.Func:
			f.useFunc(o.Origin(), s, p)
		case *types.Var:
			fn := innermostFunc(funcs, id.Pos())
			if o.IsField() {
				f.useField(tf, o, sels[id], fn, p)
			} else if paramOf(fn, o) && !slices.Contains(params, obj) {
				params = append(params, obj)
			}
		}

		return true
	})

	// A parameter of the function a line is in: its type.
	for _, o := range params {
		f.addTypes(o.Type(), tierTypes, p)
	}
}

// useFunc records a call of fn, selected by s if by a selector, from the
// file p: through an interface, the interface declaring the method, with
// the method read, and the one it's called through, whose
// implementations it reaches.
func (f *finder) useFunc(fn *types.Func, s *types.Selection, p string) {
	iface := interfaceOf(fn)
	if iface == nil {
		f.add(fn, tierCalls, p)
		return
	}

	via := iface
	if s != nil {
		via, _ = viaInterface(s)
	}

	f.access(iface.Obj(), fn.Name())
	f.addFound(found{
		obj:    iface.Obj(),
		tier:   tierCalls,
		method: fn,
		via:    via,
		from:   p,
	})
}

// useField records a read of the field v, selected by sel, in the
// function fn of the file p: the member of its owner and, read through
// fn's receiver, the receiver's type and the field's.
func (f *finder) useField(tf *file, v *types.Var, sel *ast.SelectorExpr, fn ast.Node, p string) {
	if sel == nil {
		return
	}

	if s := tf.info.Selections[sel]; s != nil {
		f.access(fieldOwner(s), v.Name())
	}

	recv := receiverOf(fn, tf.info)
	if recv == nil {
		return
	}

	x, ok := ast.Unparen(sel.X).(*ast.Ident)
	if !ok || tf.info.Uses[x] != recv {
		return
	}

	if n := named(recv.Type()); n != nil {
		f.add(n.Obj(), tierTypes, p)
	}

	f.addTypes(v.Type(), tierTypes, p)
}

// followFirst goes one step further from each declaration found first:
// a function's result types; for a call through an interface, the
// method's result types and what implements it; a type's signature (see
// typeSignature).
func (f *finder) followFirst() {
	c := f.c

	for _, fo := range f.first {
		addNext := func(tn *types.TypeName) {
			f.add(tn, tierDeeper, fo.from)
		}

		switch o := fo.obj.(type) {
		case *types.Func:
			eachResult(o, addNext)

		case *types.TypeName:
			if fo.method != nil {
				if fo.via != nil {
					impls := c.implementations(o, fo.via, fo.method, fo.from)
					f.impls = append(f.impls, impls...)
				}

				eachResult(fo.method, addNext)
				continue
			}

			for _, tn := range c.typeSignature(o) {
				addNext(tn)
			}
		}
	}
}

// defs returns what was found, by tier, each declaration once a tier: an
// interface called through from production and from tests, or through
// two interfaces, is found twice.
func (f *finder) defs() Defs {
	var out Defs

	shown := map[string]bool{}
	once := func(tier int, d Def) bool {
		k := fmt.Sprintf("%d %s", tier, d.key)
		if shown[k] {
			return false
		}
		shown[k] = true

		return true
	}

	for _, fo := range f.first {
		d := f.def(fo.obj)
		if !once(fo.tier, d) {
			continue
		}

		if fo.tier == tierTypes {
			out.Types = append(out.Types, d)
		} else {
			out.Calls = append(out.Calls, d)
		}
	}

	for _, d := range f.impls {
		if once(tierDeeper, d) {
			out.Deeper = append(out.Deeper, d)
		}
	}

	for _, fo := range f.next {
		if d := f.def(fo.obj); once(tierDeeper, d) {
			out.Deeper = append(out.Deeper, d)
		}
	}

	return out
}

// def returns the definition of obj, with the members read of it.
func (f *finder) def(obj types.Object) Def {
	p := f.c.position(obj)
	d := Def{
		Path:     p.Filename,
		Line:     p.Line,
		Name:     obj.Name(),
		Accessed: f.accessed[f.c.key(obj)],
		key:      f.c.key(obj),
	}

	if tn, ok := obj.(*types.TypeName); ok {
		d.Members = f.c.members(tn)
	}

	return d
}

// selectorsAndFuncs returns the selector expressions of f by the name
// they select, and its function declarations and literals.
func selectorsAndFuncs(f *ast.File) (map[*ast.Ident]*ast.SelectorExpr, []ast.Node) {
	sels := map[*ast.Ident]*ast.SelectorExpr{}

	var funcs []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			sels[n.Sel] = n
		case *ast.FuncDecl, *ast.FuncLit:
			funcs = append(funcs, n)
		}

		return true
	})

	return sels, funcs
}

// typeIdents returns the names f writes in a type's place.
func typeIdents(f *ast.File) map[*ast.Ident]bool {
	out := map[*ast.Ident]bool{}
	typeExprs(f, func(e ast.Expr) {
		if id := typeIdent(e); id != nil {
			out[id] = true
		}
	})

	return out
}

// innermostFunc returns the innermost of funcs around pos, or nil.
func innermostFunc(funcs []ast.Node, pos token.Pos) ast.Node {
	var best ast.Node
	for _, fn := range funcs {
		if pos < fn.Pos() || fn.End() <= pos {
			continue
		}

		if best == nil || best.Pos() <= fn.Pos() {
			best = fn
		}
	}

	return best
}

// paramOf reports whether v is declared in the signature of fn, a
// function's declaration or literal.
func paramOf(fn ast.Node, v *types.Var) bool {
	ft := funcType(fn)
	if ft == nil {
		return false
	}

	return ft.Pos() <= v.Pos() && v.Pos() < ft.End()
}

func funcType(fn ast.Node) *ast.FuncType {
	switch fn := fn.(type) {
	case *ast.FuncDecl:
		return fn.Type
	case *ast.FuncLit:
		return fn.Type
	}

	return nil
}

// receiverOf returns the receiver of fn, a method's declaration, or nil.
func receiverOf(fn ast.Node, info *types.Info) types.Object {
	fd, ok := fn.(*ast.FuncDecl)
	if !ok || fd.Recv == nil || len(fd.Recv.List) != 1 {
		return nil
	}

	names := fd.Recv.List[0].Names
	if len(names) != 1 {
		return nil
	}

	return info.Defs[names[0]]
}

// fieldOwner returns the type that declares the field s selects.
func fieldOwner(s *types.Selection) types.Object {
	t := s.Recv()
	idx := s.Index()

	for i, x := range idx {
		st, ok := underlyingStruct(t)
		if !ok || x >= st.NumFields() {
			return nil
		}

		if i < len(idx)-1 {
			t = st.Field(x).Type()
			continue
		}

		if n := named(t); n != nil {
			return n.Obj()
		}
	}

	return nil
}

func underlyingStruct(t types.Type) (*types.Struct, bool) {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}

	st, ok := t.Underlying().(*types.Struct)
	return st, ok
}

// unchecked returns what id names when the checker left it out: an
// expression whose operand is invalid isn't checked further, but a type
// written in it is still the type its scope gives the name
// (outside.F().(*Fake)), and a member selected on a type assertion is
// that type's.
func (c *Checker) unchecked(tf *file, id *ast.Ident, sel *ast.SelectorExpr, inType bool) types.Object {
	switch {
	case sel == nil && inType:
		return c.lookup(tf, id)

	case sel == nil:
		return nil

	case inType:
		// pkg.T
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return nil
		}

		if pn, ok := c.lookup(tf, x).(*types.PkgName); ok {
			return pn.Imported().Scope().Lookup(id.Name)
		}

		return nil
	}

	// x.(T).M
	ta, ok := ast.Unparen(sel.X).(*ast.TypeAssertExpr)
	if !ok || ta.Type == nil {
		return nil
	}

	t := c.typeOfExpr(tf, ta.Type)
	if t == nil {
		return nil
	}

	obj, _, _ := types.LookupFieldOrMethod(t, true, tf.pkg, id.Name)
	return obj
}

// lookup resolves id in its scope.
func (c *Checker) lookup(tf *file, id *ast.Ident) types.Object {
	if tf.pkg == nil {
		return nil
	}

	sc := tf.pkg.Scope().Innermost(id.Pos())
	if sc == nil {
		return nil
	}

	_, obj := sc.LookupParent(id.Name, id.Pos())
	return obj
}

// typeOfExpr returns the type a type expression names, for T, pkg.T and
// pointers to them, or nil.
func (c *Checker) typeOfExpr(tf *file, e ast.Expr) types.Type {
	if tv, ok := tf.info.Types[e]; ok && tv.IsType() {
		return tv.Type
	}

	switch e := ast.Unparen(e).(type) {
	case *ast.StarExpr:
		if t := c.typeOfExpr(tf, e.X); t != nil {
			return types.NewPointer(t)
		}

	case *ast.Ident:
		if tn, ok := c.lookup(tf, e).(*types.TypeName); ok {
			return tn.Type()
		}

	case *ast.SelectorExpr:
		x, ok := e.X.(*ast.Ident)
		if !ok {
			return nil
		}

		pn, ok := c.lookup(tf, x).(*types.PkgName)
		if !ok {
			return nil
		}

		if tn, ok := pn.Imported().Scope().Lookup(e.Sel.Name).(*types.TypeName); ok {
			return tn.Type()
		}
	}

	return nil
}

// implementations returns the repository's methods implementing method,
// which the interface declared declares, called through the interface
// iface (declared itself, or one embedding it), a call from the file from
// reaches:
// those of types that implement iface, none of test code (see
// testSupport) for a call outside tests, and for a test call those of its
// own package's test files too, and, from an external test, of the
// package it tests; as the build of the file from takes them; none at all
// past MaxImplementations of them.
func (c *Checker) implementations(declared *types.TypeName, iface *types.Named, method *types.Func, from string) []Def {
	paths, err := c.repo.Grep(c.ctx, method.Name(), "*.go")
	if err != nil || len(paths) > c.opts.MaxGrepFiles {
		return nil
	}

	// A test sees test helper files (test_helpers.go), not another
	// package's test files.
	fromTest := testNamed(from)

	dirs := map[string]bool{}
	for _, p := range paths {
		if Ignored(p) || IsTest(p) || !fromTest && testNamed(p) {
			continue
		}
		dirs[path.Dir(p)] = true
	}

	tf := c.fileOf(from)

	var b *build.Context
	if tf != nil {
		b = tf.build
	}
	imp := c.importerFor(b)

	var pkgs []*types.Package
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		pkg, _ := imp.ImportFrom(c.importPath(dir), "", 0)
		if pkg != nil && !c.stubs[pkg] {
			pkgs = append(pkgs, pkg)
		}
	}

	// The test's own package, checked with its test files; from an
	// external test of the default build, the package it tests, with its
	// test files too, whether it imports it or not: its test files may
	// hand the test a fake. Another build's are of another build (see
	// builds.go).
	if fromTest && tf != nil && tf.pkg != nil {
		pkgs = append(pkgs, tf.pkg)

		tested := c.testPkgs[c.importPath(path.Dir(from))]
		if tf.build == nil && tested != nil && tested != tf.pkg {
			pkgs = append(pkgs, tested)
		}
	}

	seen := map[string]bool{}

	var out []Def
	for _, pkg := range pkgs {
		in := as(pkg, iface)

		for _, name := range pkg.Scope().Names() {
			tn, ok := pkg.Scope().Lookup(name).(*types.TypeName)
			if !ok || tn.IsAlias() {
				continue
			}

			t := named(tn.Type())
			if t == nil || !c.implements(t, in) {
				continue
			}

			m := c.ownMethod(t, method)
			if m == nil || seen[c.key(m)] {
				continue
			}

			pos := c.position(m)
			if !fromTest && testSupport(pos.Filename, m.Pkg()) {
				continue
			}

			if b != nil && !c.takes(b, pos.Filename) {
				continue
			}
			seen[c.key(m)] = true

			out = append(out, Def{
				Path: pos.Filename,
				Line: pos.Line,
				Name: m.Name(),
				key:  c.key(m),
				Label: fmt.Sprintf(
					"%s.%s implements %s.%s",
					tn.Name(), m.Name(), declared.Name(), method.Name(),
				),
			})
		}
	}

	if len(out) > c.opts.MaxImplementations {
		return nil
	}

	return out
}

// ownMethod returns the method of t, or of *t, that implements method,
// when t declares it in the repository, or nil: an embedded interface's
// method implements nothing; a promoted one is its own type's, checked
// on its own.
func (c *Checker) ownMethod(t *types.Named, method *types.Func) *types.Func {
	obj, _, _ := types.LookupFieldOrMethod(types.NewPointer(t), true, method.Pkg(), method.Name())

	m, ok := obj.(*types.Func)
	if !ok || !c.inRepo(m) || interfaceOf(m) != nil {
		return nil
	}

	sig, ok := m.Type().(*types.Signature)
	if !ok || sig.Recv() == nil || named(sig.Recv().Type()) != t {
		return nil
	}

	return m
}
