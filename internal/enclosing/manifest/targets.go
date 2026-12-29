package manifest

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// CrateRoots returns the crate roots of the package governing the Rust
// file p that may hold it: the library's (see libraryRoot), the build
// script's and, by Cargo's discovery unless the package turns it off
// (autobins = false), src/main.rs and the target under src/bin, tests,
// examples or benches that p is in (a file, or a directory's main.rs),
// plus the targets the manifest lists: at their path, or where Cargo
// infers one from the name. In edition 2015 a kind of target the manifest
// lists isn't discovered unless its switch is set. pkg is the package's
// directory, "" with no package.
func (c *Cargo) CrateRoots(p string) (pkg string, roots []string) {
	pkgDir, m := c.NearestPackage(p)
	if m == nil {
		return "", nil
	}

	roots = c.targetRoots(pkgDir, m, p)
	if script := cargoBuildScript(pkgDir, m); script != "" {
		roots = append(roots, script)
	}

	slices.Sort(roots)
	return pkgDir, slices.Compact(roots)
}

// The directories Cargo discovers targets in, besides src/main.rs and the
// library.
const (
	cargoBinDir     = "src/bin"
	cargoTestDir    = "tests"
	cargoExampleDir = "examples"
	cargoBenchDir   = "benches"
)

var cargoTargetDirs = []string{cargoBinDir, cargoTestDir, cargoExampleDir, cargoBenchDir}

// targetRoots returns the crate roots of the package m at pkgDir that may
// hold the file p, the build script's aside (see CrateRoots).
func (c *Cargo) targetRoots(pkgDir string, m *CargoManifest, p string) []string {
	var roots []string
	join := func(rel string) string { return path.Join(pkgDir, cleanCargoGlob(rel)) }
	_, ws, _ := c.WorkspaceRoot(pkgDir, m)
	modern := IsModernRustEdition(cargoPackageEdition(m, ws))
	auto := func(b *bool, listed []CargoTarget) bool {
		if b == nil {
			return modern || len(listed) == 0
		}
		return *b
	}

	if lib, has := c.libraryRoot(pkgDir, m); has == libFound {
		roots = append(roots, lib)
	}

	kinds := []struct {
		dir     string
		auto    *bool
		targets []CargoTarget
	}{
		{cargoBinDir, m.Package.Autobins, m.Bin},
		{cargoTestDir, m.Package.Autotests, m.Test},
		{cargoExampleDir, m.Package.Autoexamples, m.Example},
		{cargoBenchDir, m.Package.Autobenches, m.Bench},
	}
	for _, k := range kinds {
		for _, t := range k.targets {
			switch {
			case t.Path != "":
				roots = append(roots, join(t.Path))
			case t.Name != "":
				roots = append(roots, path.Join(join(k.dir), t.Name+".rs"), path.Join(join(k.dir), t.Name, "main.rs"))
				if k.dir == cargoBinDir && t.Name == m.Package.Name {
					roots = append(roots, join("src/main.rs"))
				}
			}
		}

		if !auto(k.auto, k.targets) {
			continue
		}

		if k.dir == cargoBinDir {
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

	return roots
}

// LibraryRoot returns the root file of the library of the repository
// package that the Rust crate identifier ident names from the file from:
// from's own package's (its tests, examples, benches and binaries use it
// by that name), or a path dependency's that from's package binds to
// ident, directly or through workspace = true, in the tables from sees
// (a build script and its modules its build-dependencies, other files the
// rest). ok is false for any other crate (one from a registry or git),
// when the entries for ident disagree, and when from may be the build
// script's module or another target's.
func (c *Cargo) LibraryRoot(from, ident string) (string, bool) {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return "", false
	}

	owner := c.ownerOf(pkgDir, pkg, from)
	if owner == OwnerUnknown {
		return "", false
	}

	var found []string
	buildScript := owner == OwnerBuildScript
	if !buildScript && libIdent(pkg) == ident {
		switch _, has := c.libraryRoot(pkgDir, pkg); has {
		case libUnknown:
			return "", false
		case libFound:
			found = append(found, pkgDir)
		}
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
			base, rel := pkgDir, d.Path
			inherited := true // workspace = true read from the workspace's entry
			if d.OK && d.Path == "" && d.Workspace {
				inherited = false
				if hasWS && ws.Workspace != nil {
					wd := ParseCargoDep(ws.Workspace.Dependencies[key])
					inherited = wd.OK
					base, rel = wsDir, wd.Path
					if d.Pkg == "" {
						d.Pkg = wd.Pkg
					}
				}
			}

			// A dependency Bark can't read may be ident (on another target):
			// then ident is unknown. A renamed one is its key; a registry's
			// or git's is taken to be its package's name, as its library's
			// isn't read; a path's library, or an entry inherited from a
			// workspace Bark can't read, may have any name.
			unread := func() bool {
				return RustCrateIdent(key) == ident || (d.Pkg == "" && (rel != "" || !inherited))
			}

			if !inherited && unread() {
				return "", false
			}

			dir, inRepo := repoDir(base, rel)
			if !inRepo {
				if unread() {
					return "", false
				}
				continue
			}

			dm := c.manifest(dir)
			if dm == nil || dm.Invalid || dm.Package == nil {
				if unread() {
					return "", false
				}
				continue
			}

			// A renamed dependency is its key; otherwise its library's name.
			name := libIdent(dm)
			if d.Pkg != "" {
				name = RustCrateIdent(key)
			}
			if name != ident {
				continue
			}

			switch _, has := c.libraryRoot(dir, dm); has {
			case libUnknown:
				return "", false // a library Bark can't tell is there
			case libFound:
				found = append(found, dir)
			}
		}
	}

	slices.Sort(found)
	found = slices.Compact(found)
	if len(found) != 1 {
		return "", false
	}

	root, _ := c.libraryRoot(found[0], c.manifest(found[0]))
	return root, true
}

// libHas is whether a package has a library.
type libHas int

const (
	libNone    libHas = iota // no library
	libFound                 // a library at root
	libUnknown               // src/lib.rs couldn't be read
)

// libProbe is libraryRoot's answer for a package directory.
type libProbe struct {
	root string
	has  libHas
}

// libraryRoot returns the root file of the library of the package m at
// dir: its [lib] path, or src/lib.rs when that file is there. A package
// has none with no src/lib.rs, or with autolib = false and no [lib]; a
// failed read that isn't a missing file leaves it unknown. Probes are
// cached by directory.
func (c *Cargo) libraryRoot(dir string, m *CargoManifest) (string, libHas) {
	if m.Lib != nil && m.Lib.Path != "" {
		return path.Join(dir, cleanCargoGlob(m.Lib.Path)), libFound
	}

	if m.Lib == nil && m.Package != nil && m.Package.Autolib != nil && !*m.Package.Autolib {
		return "", libNone
	}

	if p, ok := c.libs[dir]; ok {
		return p.root, p.has
	}

	lib := path.Join(dir, "src/lib.rs")
	p := libProbe{lib, libFound}
	if _, err := c.read(lib); err != nil {
		p = libProbe{"", libUnknown}
		if errors.Is(err, fs.ErrNotExist) {
			p.has = libNone
		}
	}

	if c.libs == nil {
		c.libs = map[string]libProbe{}
	}
	c.libs[dir] = p

	return p.root, p.has
}

// repoDir returns the path that rel, a manifest's path relative to base,
// names in the repository; false for no path, an absolute one, or one
// outside the repository.
func repoDir(base, rel string) (string, bool) {
	if rel == "" || path.IsAbs(rel) {
		return "", false
	}

	dir := path.Join(base, rel)
	return dir, dir != ".." && !strings.HasPrefix(dir, "../")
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
