package golang

import (
	"go/ast"
	"go/types"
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
// implements).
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
		tf := c.fileOf(q)
		if tf == nil {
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
			if obj == nil || !c.visibleFrom(obj, q) {
				return true
			}

			site := CallSite{
				Path: q,
				Line: c.fset.Position(id.Pos()).Line,
			}

			if c.key(obj) != want {
				through, ok := c.callThrough(obj, recv)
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

		if l := c.fset.Position(fd.Name.Pos()).Line; start <= l && l <= end {
			fn, _ = df.info.Defs[fd.Name].(*types.Func)
		}
	}

	return fn
}

// callThrough returns the name of the repository interface obj, a method
// called, is declared by, when recv, the changed method's receiver type,
// implements it.
func (c *Checker) callThrough(obj *types.Func, recv *types.Named) (string, bool) {
	if recv == nil {
		return "", false
	}

	iface := interfaceOf(obj.Origin())
	if iface == nil || !c.inRepo(iface.Obj()) || !c.implements(recv, iface) {
		return "", false
	}

	return iface.Obj().Name(), true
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
