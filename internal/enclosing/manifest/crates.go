package manifest

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/pelletier/go-toml/v2"
)

// RustStdCrates are Rust's standard library crates, left out like Go's
// standard library.
var RustStdCrates = sets.Of("std", "core", "alloc", "proc_macro", "test")

// Cargo answers Cargo.toml dependency questions about a repository.
type Cargo struct {
	read  func(p string) ([]byte, error)
	owner func(p, buildScript string) CargoOwner
	// manifests caches parsed Cargo.toml files by directory (nil:
	// none); deps caches resolved crates.io dependencies (Rust ident
	// -> Cargo.toml crate name) by package directory and owner.
	manifests map[string]*CargoManifest
	deps      map[cargoDepsKey]map[string]string
	// libs caches whether a package directory has a library (see
	// libraryRoot).
	libs map[string]libProbe
}

// CargoOwner is which targets of its package a Rust file belongs to, as
// far as the dependencies it sees go.
type CargoOwner int

const (
	OwnerTarget      CargoOwner = iota // the library, a binary, a test, an example or a bench
	OwnerBuildScript                   // the build script
	OwnerUnknown                       // either, or both
)

// cargoDepsKey is a package's directory and the owner of the files in it
// that see the same dependencies.
type cargoDepsKey struct {
	dir   string
	owner CargoOwner
}

// NewCargo returns the Cargo lookups of a repository: read reads a file
// from the side of the diff its lines match, and owner tells which targets
// the file p, not itself the build script, belongs to in a package with
// that build script (which may not exist). A nil owner takes every such
// file for another target's.
func NewCargo(read func(p string) ([]byte, error), owner func(p, buildScript string) CargoOwner) *Cargo {
	return &Cargo{read: read, owner: owner}
}

// RelUnder returns p relative to base when p is base or inside it. Both
// must be repository-relative.
func RelUnder(base, p string) (string, bool) {
	base, p = path.Clean(base), path.Clean(p)
	if base == "." {
		if p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/") {
			return "", false
		}
		return p, true
	}
	if p == base {
		return ".", true
	}
	if rest, ok := strings.CutPrefix(p, base+"/"); ok {
		return rest, true
	}
	return "", false
}

// Cargo.toml dependency resolution: which crates.io crates a Rust file's
// nearest package declares, with hyphen-to-underscore normalization,
// package renames, workspace inheritance, and exclusion of path, git,
// alternate-registry and standard crates.

// RustCrateIdent returns the identifier Rust code uses for a Cargo crate
// name: hyphens become underscores.
func RustCrateIdent(name string) string {
	return strings.ReplaceAll(name, "-", "_")
}

// manifest reads and caches dir's Cargo.toml, or returns nil if
// there is none.
func (c *Cargo) manifest(dir string) *CargoManifest {
	if c.manifests == nil {
		c.manifests = map[string]*CargoManifest{}
	}
	if m, ok := c.manifests[dir]; ok {
		return m
	}

	var m *CargoManifest
	if src, err := c.read(path.Join(dir, "Cargo.toml")); err == nil {
		m = &CargoManifest{}
		if err := toml.Unmarshal(src, m); err != nil {
			m = &CargoManifest{Invalid: true}
		}
	}

	c.manifests[dir] = m
	return m
}

// NearestPackage walks up from from's directory to the repository
// root and returns the nearest Cargo.toml with a [package]. An invalid
// Cargo.toml, or a virtual workspace root without [package], stops the
// walk.
func (c *Cargo) NearestPackage(from string) (string, *CargoManifest) {
	for d := path.Dir(from); ; d = path.Dir(d) {
		m := c.manifest(d)
		switch {
		case m == nil:
		case m.Invalid:
			return "", nil
		case m.Package != nil:
			return d, m
		case m.Workspace != nil:
			return "", nil
		}

		if d == "." || d == "/" {
			return "", nil
		}
	}
}

// WorkspaceRoot returns the workspace root governing pkg at pkgDir,
// if any.
func (c *Cargo) WorkspaceRoot(pkgDir string, pkg *CargoManifest) (string, *CargoManifest, bool) {
	if pkg.Workspace != nil {
		return pkgDir, pkg, true
	}

	if pkg.Package != nil && pkg.Package.Workspace != "" {
		wsDir, inRepo := repoDir(pkgDir, pkg.Package.Workspace)
		if !inRepo {
			return "", nil, false
		}

		ws := c.manifest(wsDir)
		if ws == nil || ws.Invalid || ws.Workspace == nil {
			return "", nil, false
		}
		return wsDir, ws, true
	}

	for d := path.Dir(pkgDir); ; d = path.Dir(d) {
		if d == pkgDir {
			break
		}
		cm := c.manifest(d)
		switch {
		case cm == nil:
		case cm.Invalid:
			return "", nil, false
		case cm.Workspace != nil:
			if rel, ok := RelUnder(d, pkgDir); ok && cargoExcluded(rel, cm.Workspace.Exclude) {
				return "", nil, false
			}
			return d, cm, true
		}

		if d == "." || d == "/" {
			break
		}
	}

	return "", nil, false
}

// cargoExcluded reports whether rel or any of its ancestor directories
// matches an exclude pattern.
func cargoExcluded(rel string, patterns []string) bool {
	for d := cleanCargoGlob(rel); d != "." && d != "/"; d = path.Dir(d) {
		for _, pat := range patterns {
			if cargoGlobMatch(pat, d) {
				return true
			}
		}
	}
	return false
}

// cleanCargoGlob strips leading "./" and trailing "/" and cleans pattern
// for matching workspace-relative paths.
func cleanCargoGlob(pattern string) string {
	p := strings.TrimPrefix(pattern, "./")
	p = strings.TrimSuffix(p, "/")
	return path.Clean(p)
}

// cargoGlobMatch matches a Cargo workspace exclude glob pattern
// against a workspace-relative directory path. A "**" segment matches
// zero or more path segments, except a trailing "/**", which requires
// at least one segment (matching Cargo's glob crate). Other segments
// support "*", "?", and "[...]"/"[!...]" character classes.
func cargoGlobMatch(pattern, rel string) bool {
	pats := strings.Split(cleanCargoGlob(pattern), "/")
	segs := strings.Split(cleanCargoGlob(rel), "/")

	m, n := len(pats), len(segs)
	dp := make([][]bool, m+1)
	for i := range dp {
		dp[i] = make([]bool, n+1)
	}
	dp[0][0] = true
	for i := 1; i <= m; i++ {
		if pats[i-1] == "**" && (i != m || m == 1) {
			dp[i][0] = dp[i-1][0]
		}
	}

	for i := 1; i <= m; i++ {
		for j := 1; j <= n; j++ {
			if pats[i-1] == "**" {
				if i == m && m > 1 {
					dp[i][j] = dp[i-1][j-1] || dp[i][j-1]
				} else {
					dp[i][j] = dp[i-1][j] || dp[i][j-1]
				}
			} else if dp[i-1][j-1] && cargoMatchSegment(pats[i-1], segs[j-1]) {
				dp[i][j] = true
			}
		}
	}

	return dp[m][n]
}

// cargoMatchSegment matches a single Cargo glob segment against seg using
// path.Match. It supports "*", "?", "[...]"/"[!...]" character classes
// (including ranges and literal "]", "^", and "-"), and literal "\";
// unclosed or otherwise invalid patterns return false.
func cargoMatchSegment(pat, seg string) bool {
	var b strings.Builder
	for i := 0; i < len(pat); i++ {
		switch c := pat[i]; c {
		case '\\':
			b.WriteString(`\\`)
		case '[':
			j := i + 1
			negated := false
			if j < len(pat) && pat[j] == '!' {
				negated = true
				j++
			}
			// A leading ']' right after '[' or '[!' is a literal member
			// of the class in Cargo's glob crate.
			firstLiteral := false
			if j < len(pat) && pat[j] == ']' {
				firstLiteral = true
				j++
			}
			end := strings.IndexByte(pat[j:], ']')
			if end < 0 {
				return false
			}
			body := pat[j : j+end]
			b.WriteByte('[')
			if negated {
				b.WriteByte('^')
			}
			if firstLiteral {
				b.WriteString(`\]`)
			}
			startsWithCaret := strings.HasPrefix(body, "^")
			if startsWithCaret {
				b.WriteString(`\^`)
				body = body[1:]
			}
			if !firstLiteral && !startsWithCaret && strings.HasPrefix(body, "-") {
				b.WriteString(`\-`)
				body = body[1:]
			}
			trailingDash := strings.HasSuffix(body, "-")
			if trailingDash {
				body = body[:len(body)-1]
			}
			b.WriteString(strings.ReplaceAll(body, `\`, `\\`))
			if trailingDash {
				b.WriteString(`\-`)
			}
			b.WriteByte(']')
			i = j + end
		default:
			b.WriteByte(c)
		}
	}

	ok, err := path.Match(b.String(), seg)
	return err == nil && ok
}

// cargoPackageEdition returns pkg's effective Rust edition, resolving
// edition = { workspace = true } through ws when present.
func cargoPackageEdition(pkg, ws *CargoManifest) string {
	if pkg.Package == nil {
		return ""
	}
	switch v := pkg.Package.Edition.(type) {
	case string:
		return strings.TrimSpace(v)
	case map[string]any:
		wsFlag, ok := v["workspace"].(bool)
		if !ok || !wsFlag || ws == nil || ws.Workspace == nil || ws.Workspace.Package == nil {
			return ""
		}
		return strings.TrimSpace(ws.Workspace.Package.Edition)
	default:
		return ""
	}
}

// IsModernRustEdition reports whether ed is a known Rust edition 2018 or
// newer; edition 2015 and missing/unknown editions are treated as unknown.
func IsModernRustEdition(ed string) bool {
	switch ed {
	case "2018", "2021", "2024":
		return true
	default:
		return false
	}
}

// AllowsStdRoot reports whether std/core/alloc paths in from may be
// resolved with edition 2018+ rules: true when no Cargo.toml package
// governs from, or when the nearest package uses a known modern edition
// (2018+). Edition 2015 and invalid/missing editions return false.
func (c *Cargo) AllowsStdRoot(from string) bool {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return true
	}
	_, ws, _ := c.WorkspaceRoot(pkgDir, pkg)
	return IsModernRustEdition(cargoPackageEdition(pkg, ws))
}

// cargoBuildScript returns the build script of pkg at pkgDir: build.rs by
// default, or [package] build when set. "" means it has none (build =
// false), one outside the repository, or a value Bark doesn't read.
func cargoBuildScript(pkgDir string, pkg *CargoManifest) string {
	if pkg.Package == nil || pkg.Package.Build == nil {
		return path.Join(pkgDir, "build.rs")
	}

	switch b := pkg.Package.Build.(type) {
	case bool:
		if b {
			return path.Join(pkgDir, "build.rs")
		}
	case string:
		if script, inRepo := repoDir(pkgDir, b); inRepo {
			return script
		}
	}

	return ""
}

// ownerOf returns which targets of pkg at pkgDir the file from belongs to.
// The build script and its modules are unknown when another target has the
// same root, and so is a module in a directory Cargo discovers targets in,
// as one there (tests/it.rs) may declare it too.
func (c *Cargo) ownerOf(pkgDir string, pkg *CargoManifest, from string) CargoOwner {
	script := cargoBuildScript(pkgDir, pkg)
	if script == "" {
		return OwnerTarget
	}

	if from = path.Clean(from); from != script {
		if c.owner == nil {
			return OwnerTarget
		}
		if owner := c.owner(from, script); owner != OwnerBuildScript {
			return owner
		}

		for _, dir := range cargoTargetDirs {
			if _, in := RelUnder(path.Join(pkgDir, dir), from); in {
				return OwnerUnknown
			}
		}
	}

	if slices.Contains(c.targetRoots(pkgDir, pkg, script), script) {
		return OwnerUnknown
	}

	return OwnerBuildScript
}

// isCratesIOPatch reports whether a [patch] table's key names crates.io:
// crates-io, or the URL of its git or sparse index, with or without a
// trailing slash. The git index is on GitHub, where Cargo also ignores
// case and .git.
func isCratesIOPatch(key string) bool {
	url := strings.TrimSuffix(key, "/")

	return key == "crates-io" ||
		url == "sparse+https://index.crates.io" ||
		strings.TrimSuffix(strings.ToLower(url), ".git") == "https://github.com/rust-lang/crates.io-index"
}

// cargoReplaceCrate returns the Cargo crate name referenced by a [replace]
// spec key such as "foo:1.0.0", "foo@1.0.0", or "https://...#foo@1.0.0".
func cargoReplaceCrate(spec string) string {
	if _, after, ok := strings.Cut(spec, "#"); ok {
		spec = after
	}
	if i := strings.IndexAny(spec, ":@"); i >= 0 {
		spec = spec[:i]
	}
	return strings.TrimSpace(spec)
}

// crates returns the crates.io dependencies visible to from, mapping
// the Rust crate identifier (hyphens replaced by underscores) to the
// Cargo.toml crate name (after package = renames). Path, git, alternate
// registry, patched, replaced and standard crates are excluded, as are
// the package's own name, edition 2015 packages, invalid unversioned table
// entries, and any identifier with conflicting declarations. A crate named
// like a workspace member isn't: Cargo uses the member only through a path
// or a patch. The build script and its modules see only
// build-dependencies; other files see only dependencies and
// dev-dependencies; one that may be either's sees none.
func (c *Cargo) crates(from string) map[string]string {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return map[string]string{}
	}

	owner := c.ownerOf(pkgDir, pkg, from)
	if owner == OwnerUnknown {
		return map[string]string{}
	}

	buildScript := owner == OwnerBuildScript
	cacheKey := cargoDepsKey{pkgDir, owner}

	if c.deps == nil {
		c.deps = map[cargoDepsKey]map[string]string{}
	}
	if cached, ok := c.deps[cacheKey]; ok {
		return cached
	}

	_, ws, hasWS := c.WorkspaceRoot(pkgDir, pkg)
	if !IsModernRustEdition(cargoPackageEdition(pkg, ws)) {
		empty := map[string]string{}
		c.deps[cacheKey] = empty
		return empty
	}

	ownNames := map[string]bool{}
	if pkg.Package != nil && pkg.Package.Name != "" {
		ownNames[RustCrateIdent(pkg.Package.Name)] = true
	}
	if pkg.Lib != nil && pkg.Lib.Name != "" {
		ownNames[RustCrateIdent(pkg.Lib.Name)] = true
	}

	patched := map[string]bool{}
	markPatches := func(m *CargoManifest) {
		if m == nil || m.Invalid {
			return
		}
		for source, entries := range m.Patch {
			if !isCratesIOPatch(source) {
				continue
			}

			for key, raw := range entries {
				d := ParseCargoDep(raw)
				if d.OK && !d.NonCratesIO {
					continue
				}

				// With a package, the key is only the entry's label.
				name := key
				if d.Pkg != "" {
					name = d.Pkg
				}
				patched[RustCrateIdent(name)] = true
			}
		}

		for spec, raw := range m.Replace {
			d := ParseCargoDep(raw)
			if !d.OK || d.NonCratesIO {
				if name := cargoReplaceCrate(spec); name != "" {
					patched[RustCrateIdent(name)] = true
				}
				if d.Pkg != "" {
					patched[RustCrateIdent(d.Pkg)] = true
				}
			}
		}
	}
	if hasWS {
		markPatches(ws)
	} else {
		markPatches(pkg)
	}

	out := map[string]string{}
	conflict := map[string]bool{}
	record := func(ident, crateName string, exclude bool) {
		if ident == "" || conflict[ident] {
			return
		}
		if exclude || crateName == "" {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		if prev, seen := out[ident]; seen && prev != crateName {
			delete(out, ident)
			conflict[ident] = true
			return
		}
		out[ident] = crateName
	}

	addSection := func(deps map[string]any) {
		for _, key := range slices.Sorted(maps.Keys(deps)) {
			ident := RustCrateIdent(key)
			d := ParseCargoDep(deps[key])
			if !d.OK {
				record(ident, "", true)
				continue
			}

			crateName := key
			if d.Pkg != "" {
				crateName = d.Pkg
			}
			nonCratesIO := d.NonCratesIO
			hasVersion := d.HasVersion

			if d.Workspace {
				if !hasWS || ws.Workspace == nil {
					record(ident, "", true)
					continue
				}
				wsKey := key
				if d.Pkg != "" {
					wsKey = d.Pkg
				}
				rawWS, ok := ws.Workspace.Dependencies[wsKey]
				if !ok {
					record(ident, "", true)
					continue
				}
				wd := ParseCargoDep(rawWS)
				if !wd.OK || wd.Workspace {
					record(ident, "", true)
					continue
				}
				nonCratesIO = nonCratesIO || wd.NonCratesIO
				hasVersion = wd.HasVersion
				if wd.Pkg != "" {
					crateName = wd.Pkg
				} else {
					crateName = wsKey
				}
			}

			normCrate := RustCrateIdent(crateName)
			exclude := nonCratesIO ||
				!hasVersion ||
				RustStdCrates[ident] || RustStdCrates[normCrate] ||
				(!buildScript && ownNames[ident]) ||
				patched[normCrate]
			record(ident, crateName, exclude)
		}
	}

	if buildScript {
		addSection(pkg.BuildDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			addSection(pkg.Target[target].BuildDependencies)
		}
	} else {
		addSection(pkg.Dependencies)
		addSection(pkg.DevDependencies)
		for _, target := range slices.Sorted(maps.Keys(pkg.Target)) {
			t := pkg.Target[target]
			addSection(t.Dependencies)
			addSection(t.DevDependencies)
		}
	}

	c.deps[cacheKey] = out
	return out
}

// Crate returns the Cargo.toml crate name for the Rust crate
// identifier ident visible from file from, if it is a crates.io
// dependency.
func (c *Cargo) Crate(from, ident string) (string, bool) {
	if RustStdCrates[ident] {
		return "", false
	}
	name, ok := c.crates(from)[ident]
	return name, ok
}
