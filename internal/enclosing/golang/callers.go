package golang

import (
	"go/ast"
	"go/types"
	"path"
)

// CallSite is a call of a function: where it is, and the interface it's
// called through, if any.
type CallSite struct {
	Path    string
	Line    int
	Through string
}

// Callers returns the calls among files of the function or method name
// declared in the file p between lines start and end: those of it, and,
// for a method, those through an interface its type implements (see
// implements). A file no build takes (see Ignored) calls nothing.
func (c *Checker) Callers(p, name string, start, end int, files []string) []CallSite {
	fn := c.funcAt(p, name, start, end)
	if fn == nil {
		return nil
	}

	want := c.key(fn)

	var recv *types.Named
	if sig := fn.Type().(*types.Signature); sig.Recv() != nil {
		recv = named(sig.Recv().Type())
	}

	var out []CallSite
	for _, q := range files {
		if Ignored(q) {
			continue
		}

		tf := c.fileOf(q)
		if tf == nil || tf.unbuilt {
			continue
		}

		ast.Inspect(tf.file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}

			id := callee(call.Fun)
			if id == nil || id.Name != name {
				return true
			}

			obj, _ := tf.info.Uses[id].(*types.Func)
			if obj == nil || !c.visibleFrom(obj, tf, q) {
				return true
			}

			s := tf.info.Selections[selector(call.Fun)]
			if s != nil && c.shadowed(s) {
				return true
			}

			site := CallSite{
				Path: q,
				Line: c.pos(id.Pos()).Line,
			}

			if c.key(obj) != want {
				through, ok := c.callThrough(tf, q, s, recv, want)
				if !ok {
					return true
				}
				site.Through = through
			}

			out = append(out, site)
			return true
		})
	}

	return out
}

// funcAt returns the function or method name the file p declares between
// lines start and end, or nil.
func (c *Checker) funcAt(p, name string, start, end int) *types.Func {
	df := c.fileOf(p)
	if df == nil {
		return nil
	}

	var fn *types.Func
	for _, dc := range df.file.Decls {
		fd, ok := dc.(*ast.FuncDecl)
		if !ok || fd.Name.Name != name {
			continue
		}

		if l := c.pos(fd.Name.Pos()).Line; start <= l && l <= end {
			fn, _ = df.info.Defs[fd.Name].(*types.Func)
		}
	}

	return fn
}

// callThrough returns the name of the repository interface a call in tf
// of the method s selects goes through (see viaInterface), when recv, the
// changed method's receiver type, implements it with the changed method,
// want. It's not the interface declaring the method: a call on a
// ReadCloser of Reader's Read reaches only what implements ReadCloser.
// Nor is it any method of recv's name: as tf's build takes it, recv may
// have another (File's Read of file_linux.go, not file_windows.go's).
func (c *Checker) callThrough(tf *file, q string, s *types.Selection, recv *types.Named, want string) (string, bool) {
	if recv == nil || s == nil {
		return "", false
	}

	iface, _ := viaInterface(s)
	if iface == nil || !c.inRepo(iface.Obj()) {
		return "", false
	}

	r := c.receiverIn(tf, q, recv)
	if r == nil || !c.implements(r, iface) {
		return "", false
	}

	m, _, _ := types.LookupFieldOrMethod(types.NewPointer(r), true, s.Obj().Pkg(), s.Obj().Name())
	if fn, ok := m.(*types.Func); !ok || c.key(fn) != want {
		return "", false
	}

	return iface.Obj().Name(), true
}

// selector returns the selector a call's function is, x.F in x.F() and
// x.F[T](), or nil.
func selector(fun ast.Expr) *ast.SelectorExpr {
	switch f := ast.Unparen(fun).(type) {
	case *ast.SelectorExpr:
		return f
	case *ast.IndexExpr:
		return selector(f.X)
	case *ast.IndexListExpr:
		return selector(f.X)
	}

	return nil
}

// callee returns the name a call's function ends with: F in F(), x.F(),
// F[T]().
func callee(fun ast.Expr) *ast.Ident {
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		return f
	case *ast.SelectorExpr:
		return f.Sel
	case *ast.IndexExpr:
		return callee(f.X)
	case *ast.IndexListExpr:
		return callee(f.X)
	}

	return nil
}

// receiverIn returns recv, a package-level type, as the file tf, q, sees
// it: through its package or an import (see asIn); for a test of recv's
// package's directory, of the default build, as the package is with its
// test files (a fake an external test doesn't import), which no other
// package's test sees; else as the build tf was checked for takes recv's
// package. Nil when that build has no such type.
func (c *Checker) receiverIn(tf *file, q string, recv *types.Named) *types.Named {
	if r, ok := asIn(tf.pkg, recv); ok {
		return r
	}

	ip := recv.Obj().Pkg().Path()
	if tested := c.testPkgs[ip]; IsTest(q) && tf.build == nil && tested != nil && c.dirOf(ip) == path.Dir(q) {
		if r, ok := lookupNamed(tested, recv); ok {
			return r
		}
	}

	pkg, _ := c.importerFor(tf.build).ImportFrom(recv.Obj().Pkg().Path(), "", 0)
	if pkg == nil || c.stubs[pkg] {
		return nil
	}

	r, _ := lookupNamed(pkg, recv)
	return r
}
