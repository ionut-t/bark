package golang

import (
	"go/ast"
	"go/types"
)

// LibraryCall is a call of a function from outside the repository.
type LibraryCall struct {
	Line int

	// Call is the call as written, qualifier included (klog.NewContext,
	// mu.RLock).
	Call string

	// Package is the import path of the package called.
	Package string

	// Method reports a method of a value of the package's type, Type, not
	// a function the import binds.
	Method bool
	Type   string
}

// LibraryCalls returns the calls on lines of the Go file p of functions
// from outside the repository: a function an import binds, or a method of
// a value whose type is an outside package's, and the outside types built
// by a composite literal. A receiver whose type can't be told isn't one.
func (c *Checker) LibraryCalls(p string, lines map[int]bool) []LibraryCall {
	tf := c.fileOf(p)
	if tf == nil {
		return nil
	}

	var out []LibraryCall
	ast.Inspect(tf.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CompositeLit:
			if lc, ok := c.libraryLiteral(tf, n, lines); ok {
				out = append(out, lc)
			}

		case *ast.CallExpr:
			if lc, ok := c.libraryCall(tf, n, lines); ok {
				out = append(out, lc)
			}
		}

		return true
	})

	return out
}

// libraryLiteral returns lit, on lines, as a library call when it builds
// an outside package's type: klog.Options{...}.
func (c *Checker) libraryLiteral(tf *file, lit *ast.CompositeLit, lines map[int]bool) (LibraryCall, bool) {
	sel, ok := ast.Unparen(lit.Type).(*ast.SelectorExpr)
	if !ok {
		return LibraryCall{}, false
	}

	line := c.pos(sel.Sel.Pos()).Line
	if !lines[line] {
		return LibraryCall{}, false
	}

	pkg := c.stubOf(tf, sel.X)
	if pkg == nil {
		return LibraryCall{}, false
	}

	return LibraryCall{
		Line:    line,
		Call:    types.ExprString(sel),
		Package: pkg.Path(),
	}, true
}

// libraryCall returns call, on lines, as a library call when it calls an
// outside package's function, pkg.F(), or a method of a value whose type
// is an outside package's.
func (c *Checker) libraryCall(tf *file, call *ast.CallExpr, lines map[int]bool) (LibraryCall, bool) {
	// pkg.F[T](): an instance of a function, when the brackets hold types;
	// pkg.Handlers["k"]() calls a value of a map or a slice.
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		if !c.allTypes(tf, f.Index) {
			return LibraryCall{}, false
		}
		fun = f.X
	case *ast.IndexListExpr:
		if !c.allTypes(tf, f.Indices...) {
			return LibraryCall{}, false
		}
		fun = f.X
	}

	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return LibraryCall{}, false
	}

	line := c.pos(sel.Sel.Pos()).Line
	if !lines[line] {
		return LibraryCall{}, false
	}

	// pkg.F(): a function of the package an import binds.
	if x, ok := sel.X.(*ast.Ident); ok {
		if _, isPkg := tf.info.Uses[x].(*types.PkgName); isPkg {
			pkg := c.stubOf(tf, x)
			if pkg == nil {
				return LibraryCall{}, false
			}

			return LibraryCall{
				Line:    line,
				Call:    types.ExprString(sel),
				Package: pkg.Path(),
			}, true
		}
	}

	if tf.info.Selections[sel] != nil {
		return LibraryCall{}, false // a method or field of the repository's
	}

	// x.M(): a method of a value of an outside package's type.
	tv, ok := tf.info.Types[sel.X]
	if !ok {
		return LibraryCall{}, false
	}

	n := named(tv.Type)
	if n == nil || !c.stubs[n.Obj().Pkg()] {
		return LibraryCall{}, false
	}

	return LibraryCall{
		Line:    line,
		Call:    types.ExprString(sel),
		Package: n.Obj().Pkg().Path(),
		Method:  true,
		Type:    n.Obj().Name(),
	}, true
}

// stubOf returns the outside package x, an identifier, names, or nil.
func (c *Checker) stubOf(tf *file, x ast.Expr) *types.Package {
	id, ok := x.(*ast.Ident)
	if !ok {
		return nil
	}

	pn, ok := tf.info.Uses[id].(*types.PkgName)
	if !ok || !c.stubs[pn.Imported()] {
		return nil
	}

	return pn.Imported()
}

// allTypes reports whether each of exprs, in tf, is a type.
func (c *Checker) allTypes(tf *file, exprs ...ast.Expr) bool {
	for _, e := range exprs {
		if c.typeOfExpr(tf, e) == nil {
			return false
		}
	}

	return true
}
