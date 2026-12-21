package manifest

import (
	"path"
	"slices"
	"strings"
)

// CrateRoots returns the crate roots of the package governing the Rust
// file p that may hold it: the library's, the build script's and, by
// Cargo's discovery unless the package turns it off (autobins = false),
// src/main.rs and the target under src/bin, tests, examples or benches
// that p is in (a file, or a directory's main.rs), plus the targets the
// manifest lists with a path. pkg is the package's directory, "" with no
// package.
func (c *Cargo) CrateRoots(p string) (pkg string, roots []string) {
	pkgDir, m := c.NearestPackage(p)
	if m == nil {
		return "", nil
	}

	join := func(rel string) string { return path.Join(pkgDir, cleanCargoGlob(rel)) }
	auto := func(b *bool) bool { return b == nil || *b }

	switch {
	case m.Lib != nil && m.Lib.Path != "":
		roots = append(roots, join(m.Lib.Path))
	case m.Lib != nil || auto(m.Package.Autolib):
		roots = append(roots, join("src/lib.rs"))
	}

	if build, ok := m.Package.Build.(string); ok {
		roots = append(roots, join(build))
	} else if b, ok := m.Package.Build.(bool); !ok || b {
		roots = append(roots, join("build.rs"))
	}

	kinds := []struct {
		dir     string
		auto    *bool
		targets []CargoTarget
	}{
		{"src/bin", m.Package.Autobins, m.Bin},
		{"tests", m.Package.Autotests, m.Test},
		{"examples", m.Package.Autoexamples, m.Example},
		{"benches", m.Package.Autobenches, m.Bench},
	}
	for _, k := range kinds {
		for _, t := range k.targets {
			if t.Path != "" {
				roots = append(roots, join(t.Path))
			}
		}

		if !auto(k.auto) {
			continue
		}

		if k.dir == "src/bin" {
			roots = append(roots, join("src/main.rs"))
		}

		rel, ok := strings.CutPrefix(p, join(k.dir)+"/")
		if !ok {
			continue
		}

		if first, _, nested := strings.Cut(rel, "/"); nested {
			roots = append(roots, path.Join(join(k.dir), first, "main.rs"))
		} else {
			roots = append(roots, path.Join(join(k.dir), first))
		}
	}

	slices.Sort(roots)
	return pkgDir, slices.Compact(roots)
}

// LibraryRoot returns the root file of the library of the repository
// package that the Rust crate identifier ident names from the file from:
// from's own package's (its tests, examples, benches and binaries use it
// by that name), or a path dependency's that from's package binds to
// ident, directly or through workspace = true, in the tables from sees
// (a build script its build-dependencies, other files the rest). ok is
// false for any other crate (one from a registry or git), and when the
// entries for ident disagree.
func (c *Cargo) LibraryRoot(from, ident string) (string, bool) {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return "", false
	}

	var found []string
	buildScript := isCargoBuildScript(pkgDir, pkg, from)
	if !buildScript && libIdent(pkg) == ident {
		found = append(found, pkgDir)
	}

	wsDir, ws, hasWS := c.WorkspaceRoot(pkgDir, pkg)

	var tables []map[string]any
	if buildScript {
		tables = append(tables, pkg.BuildDependencies)
	} else {
		tables = append(tables, pkg.Dependencies, pkg.DevDependencies)
	}
	for _, t := range pkg.Target {
		if buildScript {
			tables = append(tables, t.BuildDependencies)
		} else {
			tables = append(tables, t.Dependencies, t.DevDependencies)
		}
	}

	for _, table := range tables {
		for key, raw := range table {
			d := ParseCargoDep(raw)
			dir := ""
			switch {
			case !d.OK:
			case d.Path != "":
				dir = path.Join(pkgDir, d.Path)
			case d.Workspace && hasWS && ws.Workspace != nil:
				wd := ParseCargoDep(ws.Workspace.Dependencies[key])
				if wd.OK && wd.Path != "" {
					dir = path.Join(wsDir, wd.Path)
				}
				if d.Pkg == "" {
					d.Pkg = wd.Pkg
				}
			}

			if dir == "" || strings.HasPrefix(dir, "..") {
				continue
			}

			dm := c.manifest(dir)
			if dm == nil || dm.Invalid || dm.Package == nil {
				if RustCrateIdent(key) == ident {
					return "", false // a path Bark can't read
				}
				continue
			}

			// A renamed dependency is its key; otherwise its library's name.
			name := libIdent(dm)
			if d.Pkg != "" {
				name = RustCrateIdent(key)
			}
			if name == ident {
				found = append(found, dir)
			}
		}
	}

	slices.Sort(found)
	found = slices.Compact(found)
	if len(found) != 1 {
		return "", false
	}

	dm := c.manifest(found[0])
	if dm.Lib != nil && dm.Lib.Path != "" {
		return path.Join(found[0], cleanCargoGlob(dm.Lib.Path)), true
	}

	return path.Join(found[0], "src/lib.rs"), true
}

// libIdent returns the Rust crate identifier of m's library: its [lib]
// name, or its package's.
func libIdent(m *CargoManifest) string {
	if m.Lib != nil && m.Lib.Name != "" {
		return RustCrateIdent(m.Lib.Name)
	}

	if m.Package == nil {
		return ""
	}

	return RustCrateIdent(m.Package.Name)
}
