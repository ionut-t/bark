package enclosing

import (
	"path"
	"slices"
)

// definitions finds the declarations c may refer to, types only for a
// type. A qualifier naming an import keeps only declarations in the
// imported module, so a call on one outside the repository finds none. A
// qualifier that names a package directory, or a reference from the same
// directory, picks among same-named declarations; a name with too many
// candidates is skipped, unless leaving out files .barkignore leaves out
// makes it few enough.
func (r *related) definitions(c call, from *parsedFile) []decl {
	if from.spec.builtins[c.name] {
		return nil
	}

	if c.generic {
		return nil
	}

	if !isName(c.name) {
		return nil // one letter: too common to search for
	}

	if (from.ts != nil || from.py != nil) && c.qualifier == "" && c.line > 0 && from.shadows(c.name, c.line, c.col) {
		// A parameter or local, such as a useState setter or a
		// destructured prop: its value is called, not a declaration of
		// its name (a local function or import is followed before).
		return nil
	}

	if from.ts != nil && r.packageImport(c, from, decl{}) {
		return nil // a library's (import { createEvent } from "ics")
	}

	if from.ts != nil && c.kind == refCall && c.line > 0 && (c.recv == nil || !c.recv.known) {
		if ds, loaded := r.loadedMembers(c, from); loaded {
			return ds // const utils = require('./utils'): utils.format()
		}
	}

	if from.ts != nil && c.kind == refCall {
		if ds := r.thisMembers(c, from); len(ds) > 0 {
			return ds // { format, run() { this.format() } }
		}
	}

	cands := r.candidates(c, from)
	if module, ok := r.pyOutsideModule(c, from); ok {
		cands = slices.DeleteFunc(cands, func(d decl) bool { return !underPyModule(d.path, module) })
	}

	if from.py != nil && c.kind == refCall && c.line > 0 && (c.recv == nil || !c.recv.known) && r.methodCall(from, c, c.line) {
		// x.f() on a value of a type not known: a method, not a module's
		// function (otherReceiver's rule for callers, #246).
		cands = slices.DeleteFunc(cands, func(d decl) bool { return d.callable && !d.isType && d.owner == "" && d.topLevel })
	}

	if from.ts != nil && (c.recv == nil || !c.recv.known) && r.unknownImport(c, from) {
		return nil
	}

	if from.rs != nil && c.qualifier != "" && rustThroughType(c.qualifier) {
		// Self::Key, Color::Key: an associated type or a variant.
		// Whose it is isn't known, and no other type is meant.
		cands = slices.DeleteFunc(cands, func(d decl) bool { return d.isType })
	}

	if from.rs != nil && c.kind == refCall && !c.structLit {
		cands = r.rustCallees(c, from, cands)
	}

	// A method call on a receiver of a known type calls the method of that
	// type, or of the nearest supertype declaring it.
	imported := c.recv != nil && c.recv.known && c.recv.imported
	if imported {
		if r.changed(*c.recv, c.name) {
			return nil
		}
		cands = c.recv.sameSide(cands)
	}

	cands = c.recv.reachable(cands, c.name, nil, r.subtypeOf)
	if imported {
		cands = r.provenMethods(*c.recv, cands)
	}

	if ds, ok := r.pick(c, from, cands); ok {
		return r.reachableByMember(c, from, ds)
	}

	// Still ambiguous: leave out files .barkignore leaves out, such as
	// generated code, and try again. They count only when nothing else
	// declares the name, or a qualifier or the directory picks them.
	kept := slices.DeleteFunc(slices.Clone(cands), func(d decl) bool {
		return r.ignored(d.path)
	})
	if len(kept) > 0 && len(kept) < len(cands) {
		if ds, ok := r.pick(c, from, kept); ok {
			return r.reachableByMember(c, from, ds)
		}
	}
	return nil
}

// reachableByMember returns ds, the declarations picked for c in from,
// without the functions a TypeScript member call can't reach: x.f() on a
// value calls a method, not a module's or another function's own f, unless
// x may hold that one. It filters what was picked, not the candidates: a
// name too ambiguous to pick from stays so.
func (r *related) reachableByMember(c call, from *parsedFile, ds []decl) []decl {
	if from.ts == nil || c.kind != refCall || !r.methodCall(from, c, c.line) {
		return ds
	}

	return slices.DeleteFunc(slices.Clone(ds), func(d decl) bool {
		return !d.isType && d.owner == "" && (d.topLevel || d.local) && !r.valueMayHold(c, from, d)
	})
}

// valueMayHold reports whether the value the TypeScript member call c in
// from is on may hold d, a function that is no method: a field of its
// known class (see mayHold), or a namespace import of d's module that only
// a function in a block may hide (see binding.maybe).
func (r *related) valueMayHold(c call, from *parsedFile, d decl) bool {
	if from.ts.Imports[c.qualifier].Name == "*" {
		b, n := from.nearest(c.qualifier, pos{c.line, c.col})
		if n != 1 || !b.maybe {
			return false // a parameter or local of the name
		}

		ds, _ := r.resolveImport(c, from)
		return slices.ContainsFunc(ds, d.same)
	}

	if c.recv == nil || !d.topLevel {
		return false
	}

	return slices.ContainsFunc(c.recv.chains, func(ch chain) bool {
		return slices.ContainsFunc(ch.decls(), func(o decl) bool { return r.mayHold(o, from, d) })
	})
}

// unknownImport reports whether the TypeScript member call c in from is on
// a name imported from a module of the repository, or on what is read from
// one (lib.client.list()): neither its imports nor its receiver's type led
// to the member, so the call is unknown, not any method of the name.
func (r *related) unknownImport(c call, from *parsedFile) bool {
	imp, ok := from.importedQualifier(c)

	return ok && c.kind == refCall && r.resolveModule(from.path, imp.Source) != ""
}

// candidates returns the repository's declarations of c's name, of the
// kind c names, outside test files.
func (r *related) candidates(c call, from *parsedFile) []decl {
	return r.declsNamed(c, from, func(p string) bool { return !isTestFile(p) })
}

// declsNamed returns the declarations of c's name, of the kind c names, in
// the files of from's language that keep picks.
func (r *related) declsNamed(c call, from *parsedFile, keep func(path string) bool) []decl {
	return r.declsIn(c, r.grep(c.name, from.spec.globs), keep)
}

// declsIn returns the declarations of c's name, of the kind c names, in the
// files of paths that keep picks. A Rust associated type isn't one: only a
// path through a type names it.
func (r *related) declsIn(c call, paths []string, keep func(path string) bool) []decl {
	var cands []decl
	for _, p := range paths {
		if !keep(p) {
			continue
		}

		f := r.file(p, false)
		if f == nil {
			continue
		}

		for _, d := range f.decls {
			if d.name == c.name && !d.associated && (c.kind != refType || d.isType) {
				cands = append(cands, d)
			}
		}
	}
	return cands
}

// pick chooses among same-named candidates for c: those a qualifier or
// from's directory picks, or all of them, if few enough. It reports false
// when too many are left.
func (r *related) pick(c call, from *parsedFile, cands []decl) ([]decl, bool) {
	if len(cands) <= 1 {
		return cands, true
	}
	var picked []decl
	// A parameter or local named like a package is a value: its type's
	// method, not the package's, is meant.
	value := from.shadowsQualifier(c)
	for _, d := range cands {
		dir := path.Dir(d.path)
		switch {
		case value:
		case c.qualifier != "":
			if path.Base(dir) == c.qualifier {
				picked = append(picked, d)
			}
		case dir == path.Dir(from.path):
			picked = append(picked, d)
		}
	}
	switch {
	case len(picked) > 0 && len(picked) <= maxDefinitions:
		return picked, true
	case len(cands) <= maxDefinitions:
		return cands, true
	}
	return nil, false
}
