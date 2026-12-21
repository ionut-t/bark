package enclosing

import (
	"context"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
)

// LibraryCalls returns the calls on the diff's added and modified lines
// of functions from outside the repository, by the tests Related uses to
// leave them out (see packageImport, pyOutsideModule and inRepo). A call
// whose receiver's type can't be told isn't one.
func LibraryCalls(ctx context.Context, diff string, repo piece.Repo) []library.Call {
	return newLibraryLookup(ctx, diff, repo).libraryCalls(diff)
}

func newLibraryLookup(ctx context.Context, diff string, repo piece.Repo) *related {
	return &related{
		ctx: ctx, repo: repo, diffFiles: diffs.ChangedFiles(diff), files: map[string]*parsedFile{}, greps: map[string][]string{},
		imported: map[string][]decl{}, modulePaths: map[string]string{}, tsconfigs: map[string]tsPaths{},
		packageJSONs: map[string]*manifest.PackageJSON{},
		ignored:      func(string) bool { return false },
	}
}

func (r *related) libraryCalls(diff string) []library.Call {
	targets := diffs.AddedLines(diff)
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

	var out []library.Call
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
					lc.Imports = callImports(f, lc)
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
func (r *related) libraryCall(f *parsedFile, c call) (library.Call, bool) {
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
		if imp, ok := f.ts.Imports[name]; ok && (c.line == 0 || !f.shadows(name, c.line, c.col)) && r.tsPackageImport(f.path, imp.Source) {
			// A member of an imported value (express().get) is still the
			// package's.
			return library.Call{Call: written, Lang: "ts", Package: imp.Source, Method: c.qualifier != "" && imp.Name != "*"}, true
		}
	case f.py != nil:
		if module, ok := r.pyOutsideModule(c, f); ok {
			return library.Call{Call: written, Lang: "python", Package: module, Method: c.qualifier != "" && r.methodCall(f, c, c.line)}, true
		}
	case f.rs != nil:
		return r.rustLibraryCall(f, c)
	default:
		return library.Call{}, false
	}

	if c.qualifier == "" || c.line == 0 || !r.methodCall(f, c, c.line) {
		return library.Call{}, false
	}

	types, ok := r.receiverTypes(f, c.line, c.col, c.qualifier)
	if !ok || len(types) == 0 {
		return library.Call{}, false
	}

	// Only a receiver all of whose types are outside: a repository type
	// may declare the method.
	pkg, typ := "", ""
	for i, t := range types {
		if !r.outside(t) {
			return library.Call{}, false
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

	return library.Call{Call: written, Lang: langOf(f), Package: pkg, Method: true, Type: typ}, true
}

// callImports returns what f's imports bind the names c, a call in f, is
// looked up by: each dotted prefix of the call, and its receiver's type.
// It returns nil for a file that is neither TypeScript nor Python.
func callImports(f *parsedFile, c library.Call) map[string]library.Import {
	var lookup func(name string) (library.Import, bool)
	switch {
	case f.ts != nil:
		lookup = func(name string) (library.Import, bool) {
			imp, ok := f.ts.Imports[name]
			return library.Import{Module: imp.Source, Name: imp.Name}, ok
		}
	case f.py != nil:
		lookup = func(name string) (library.Import, bool) {
			imp, ok := f.py.Imported(name)
			return library.Import{Module: imp.Module, Name: imp.Name}, ok
		}
	default:
		return nil
	}

	var names []string
	if c.Type != "" {
		names = append(names, c.Type)
	}
	for i := range len(c.Call) {
		if c.Call[i] == '.' {
			names = append(names, c.Call[:i])
		}
	}
	names = append(names, c.Call)

	out := map[string]library.Import{}
	for _, name := range names {
		if imp, ok := lookup(name); ok {
			out[name] = imp
		}
	}

	return out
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
		if imp, ok := t.from.ts.Imports[name]; ok {
			return imp.Source
		}
	case t.from.py != nil:
		if imp, ok := t.from.py.Imported(name); ok {
			return imp.Module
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
