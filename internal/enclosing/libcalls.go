package enclosing

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"
)

// LibraryCall is a call on a changed line of a function from outside the
// repository: one an import of a package binds, or a method of a value
// whose type is a package's. Related shows nothing for these.
type LibraryCall struct {
	Path string
	Line int
	// Call is the call as written, qualifier included (klog.NewContext,
	// mu.RLock).
	Call string
	// Lang is "go", "ts" or "python".
	Lang string
	// Package is what the import names: a Go import path, a TypeScript
	// module specifier, a Python module. Empty for a method whose
	// receiver is known to be outside the repository, but not whose.
	Package string
	// Method reports a method of a value of the package's type, not a
	// function the import binds.
	Method bool
	// Type is the name of that type in Package (Logger for a klog.Logger
	// receiver), when the receiver has one type: "" otherwise.
	Type string
}

// LibraryCalls returns the calls on the diff's added and modified lines
// of functions from outside the repository, by the tests Related uses to
// leave them out (see packageImport, pyOutsideModule and inRepo). A call
// whose receiver's type can't be told isn't one.
func LibraryCalls(ctx context.Context, diff string, repo Repo) []LibraryCall {
	return newLibraryLookup(ctx, diff, repo).libraryCalls(diff)
}

func newLibraryLookup(ctx context.Context, diff string, repo Repo) *related {
	return &related{
		ctx: ctx, repo: repo, diffFiles: changedFiles(diff), files: map[string]*parsedFile{}, greps: map[string][]string{},
		imported: map[string][]decl{}, modulePaths: map[string]string{}, tsconfigs: map[string]tsPaths{},
		packageJSONs: map[string]*packageJSON{},
		ignored:      func(string) bool { return false },
	}
}

func (r *related) libraryCalls(diff string) []LibraryCall {
	targets := addedLines(diff)
	for p, ls := range ModifiedLinesFromDiff(diff) {
		if targets[p] == nil {
			targets[p] = map[int]bool{}
		}
		for _, l := range ls {
			targets[p][l] = true
		}
	}
	above := deletedAboveLines(diff)

	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	var out []LibraryCall
	goTargets := map[string]map[int]bool{}
	for _, p := range paths {
		f := r.file(p, true)
		if f == nil {
			continue
		}

		lines := targets[p]
		if len(above[p]) > 0 {
			// As Related: a declaration's first line after lines deleted
			// above it is unchanged.
			lines = maps.Clone(lines)
			for _, d := range f.decls {
				if above[p][d.start] {
					delete(lines, d.start)
				}
			}
		}

		if f.spec.family == famGo {
			goTargets[p] = lines
			continue
		}

		for _, l := range sortedLines(lines) {
			for _, c := range f.uses[l] {
				if c.kind != refCall {
					continue
				}
				if lc, ok := r.libraryCall(f, c); ok {
					lc.Path, lc.Line = p, l
					out = append(out, lc)
				}
			}
		}
	}

	if len(goTargets) > 0 {
		dirs, tests := goTargetDirs(goTargets)

		if g := r.goTypesFor(dirs, tests); g != nil {
			for _, p := range slices.Sorted(maps.Keys(goTargets)) {
				out = append(out, goLibraryCalls(g, p, goTargets[p])...)
			}
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Line < out[j].Line
	})

	return out
}

// libraryCall reports whether c, a call in f, calls a function from
// outside the repository, and which package's.
func (r *related) libraryCall(f *parsedFile, c call) (LibraryCall, bool) {
	written := c.name
	if c.qualifier != "" {
		written = c.qualifier + "." + c.name
	}

	switch {
	case f.ts != nil:
		name := c.name
		if c.qualifier != "" {
			name, _, _ = strings.Cut(c.qualifier, ".")
		}
		if imp, ok := f.ts.imports[name]; ok && (c.line == 0 || !f.shadows(name, c.line, c.col)) && r.tsPackageImport(f.path, imp.source) {
			// A member of an imported value (express().get) is still the
			// package's.
			return LibraryCall{Call: written, Lang: "ts", Package: imp.source, Method: c.qualifier != "" && imp.name != "*"}, true
		}
	case f.py != nil:
		if module, ok := r.pyOutsideModule(c, f); ok {
			return LibraryCall{Call: written, Lang: "python", Package: module, Method: c.qualifier != "" && r.methodCall(f, c, c.line)}, true
		}
	default:
		return LibraryCall{}, false
	}

	if c.qualifier == "" || c.line == 0 || !r.methodCall(f, c, c.line) {
		return LibraryCall{}, false
	}

	types, ok := r.receiverTypes(f, c.line, c.col, c.qualifier)
	if !ok || len(types) == 0 {
		return LibraryCall{}, false
	}

	// Only a receiver all of whose types are outside: a repository type
	// may declare the method.
	pkg, typ := "", ""
	for i, t := range types {
		if !r.outside(t) {
			return LibraryCall{}, false
		}
		p := r.typePackage(t)
		switch name := t.c.name; {
		case i == 0:
			if p != "" && name != outsideType {
				pkg, typ = p, name
			}
		case name != typ || p != pkg:
			// More than one type, or one of two packages: which declares
			// the method can't be told.
			pkg, typ = "", ""
		}
	}

	return LibraryCall{Call: written, Lang: langOf(f), Package: pkg, Method: true, Type: typ}, true
}

// typePackage returns the package an import of t's file binds t to (the
// ini of *ini.File, the module of a Python or TypeScript import), or "".
func (r *related) typePackage(t ref) string {
	name := t.c.name
	if t.c.qualifier != "" {
		name, _, _ = strings.Cut(t.c.qualifier, ".")
	}

	switch {
	case t.from.ts != nil:
		if imp, ok := t.from.ts.imports[name]; ok {
			return imp.source
		}
	case t.from.py != nil:
		if imp, ok := t.from.py.imported(name); ok {
			return imp.module
		}
	}

	return ""
}

func langOf(f *parsedFile) string {
	switch {
	case f.ts != nil:
		return "ts"
	default:
		return "python"
	}
}
