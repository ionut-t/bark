package manifest

import (
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// Cargo answers Cargo.toml dependency questions about a repository.
type Cargo struct {
	read    func(p string) ([]byte, error)
	grep    func(word string, globs ...string) ([]string, error)
	changed map[string]bool
	// manifests caches parsed Cargo.toml files by directory (nil:
	// none); deps caches resolved crates.io dependencies (Rust ident
	// -> Cargo.toml crate name) by package directory; members caches
	// workspace member crate idents, with their package directories
	// ("" when two packages give one), by workspace root directory.
	manifests map[string]*CargoManifest
	deps      map[string]map[string]string
	members   map[string]map[string]string
}

// NewCargo returns the Cargo lookups of a repository: read reads a file
// from the side of the diff its lines match, grep searches the
// repository, and changed are the diff's files. changed is shared, not
// copied: the caller may add to it later.
func NewCargo(read func(p string) ([]byte, error), grep func(word string, globs ...string) ([]string, error), changed map[string]bool) *Cargo {
	return &Cargo{read: read, grep: grep, changed: changed}
}

// RelUnder returns p relative to base when p is base or inside it.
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
// alternate-registry, workspace-member and standard crates.

// RustStdCrates are Rust's standard library crates, left out like Go's
// standard library.
var RustStdCrates = set("std", "core", "alloc", "proc_macro", "test")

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
		wsDir := path.Clean(path.Join(pkgDir, pkg.Package.Workspace))
		if strings.HasPrefix(wsDir, "..") || strings.HasPrefix(wsDir, "/") {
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

// workspaceMembers returns the normalized Rust crate identifiers of
// every package belonging to the workspace at wsDir, with the package's
// directory, or "" when two packages give the identifier.
func (c *Cargo) workspaceMembers(wsDir string, ws *CargoManifest) map[string]string {
	if c.members == nil {
		c.members = map[string]map[string]string{}
	}
	if cached, ok := c.members[wsDir]; ok {
		return cached
	}

	members := map[string]string{}
	add := func(ident, dir string) {
		if old, ok := members[ident]; ok && old != dir {
			dir = ""
		}
		members[ident] = dir
	}
	addNames := func(m *CargoManifest, dir string) {
		if m == nil || m.Invalid {
			return
		}
		if m.Package != nil && m.Package.Name != "" {
			add(RustCrateIdent(m.Package.Name), dir)
		}
		if m.Lib != nil && m.Lib.Name != "" {
			add(RustCrateIdent(m.Lib.Name), dir)
		}
	}

	if ws.Package != nil {
		addNames(ws, wsDir)
	}

	var candidates []string
	if found, err := c.grep("package", "*Cargo.toml"); err == nil {
		candidates = append(candidates, found...)
	}
	for _, pat := range ws.Workspace.Members {
		if !strings.ContainsAny(pat, "*?[") {
			candidates = append(candidates, path.Clean(path.Join(wsDir, pat, "Cargo.toml")))
		}
	}
	for p := range c.changed {
		if path.Base(p) == "Cargo.toml" {
			candidates = append(candidates, p)
		}
	}

	slices.Sort(candidates)
	for _, p := range slices.Compact(candidates) {
		if path.Base(p) != "Cargo.toml" {
			continue
		}
		dir := path.Dir(p)
		rel, ok := RelUnder(wsDir, dir)
		if !ok || rel == "." {
			continue
		}
		if !cargoMatchesAny(rel, ws.Workspace.Members) || cargoExcluded(rel, ws.Workspace.Exclude) {
			continue
		}
		addNames(c.manifest(dir), dir)
	}

	c.members[wsDir] = members
	return members
}

// cargoMatchesAny reports whether rel matches any Cargo workspace glob in
// patterns.
func cargoMatchesAny(rel string, patterns []string) bool {
	for _, pat := range patterns {
		if cargoGlobMatch(pat, rel) {
			return true
		}
	}
	return false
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

// cargoGlobMatch matches a Cargo workspace member/exclude glob pattern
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

// isCargoBuildScript reports whether from is the build script of pkg at
// pkgDir (build.rs by default, [package] build when set, or never when
// build = false).
func isCargoBuildScript(pkgDir string, pkg *CargoManifest, from string) bool {
	rel, ok := RelUnder(pkgDir, from)
	if !ok {
		return false
	}
	if pkg.Package == nil || pkg.Package.Build == nil {
		return rel == "build.rs"
	}
	switch b := pkg.Package.Build.(type) {
	case bool:
		return b && rel == "build.rs"
	case string:
		return rel == cleanCargoGlob(b)
	default:
		return false
	}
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
// registry, patched, replaced, workspace-member, self and standard crates
// are excluded, as are edition 2015 packages, invalid unversioned table
// entries, and any identifier with conflicting declarations.
// Build scripts see only build-dependencies; other files see only
// dependencies and dev-dependencies.
func (c *Cargo) crates(from string) map[string]string {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return map[string]string{}
	}

	buildScript := isCargoBuildScript(pkgDir, pkg, from)
	cacheKey := pkgDir
	if buildScript {
		cacheKey += "\x00build"
	}

	if c.deps == nil {
		c.deps = map[string]map[string]string{}
	}
	if cached, ok := c.deps[cacheKey]; ok {
		return cached
	}

	wsDir, ws, hasWS := c.WorkspaceRoot(pkgDir, pkg)
	if !IsModernRustEdition(cargoPackageEdition(pkg, ws)) {
		empty := map[string]string{}
		c.deps[cacheKey] = empty
		return empty
	}

	ownNames := map[string]bool{}
	excluded := map[string]bool{}
	if pkg.Package != nil && pkg.Package.Name != "" {
		n := RustCrateIdent(pkg.Package.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if pkg.Lib != nil && pkg.Lib.Name != "" {
		n := RustCrateIdent(pkg.Lib.Name)
		ownNames[n] = true
		excluded[n] = true
	}
	if hasWS {
		for m := range c.workspaceMembers(wsDir, ws) {
			excluded[m] = true
		}
	}

	patched := map[string]bool{}
	markPatches := func(m *CargoManifest) {
		if m == nil || m.Invalid {
			return
		}
		for key, raw := range m.Patch["crates-io"] {
			d := ParseCargoDep(raw)
			if !d.OK || d.NonCratesIO {
				patched[RustCrateIdent(key)] = true
				if d.Pkg != "" {
					patched[RustCrateIdent(d.Pkg)] = true
				}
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
				excluded[normCrate] ||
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

// WorkspaceCrate returns the directory of the package whose library the
// Rust crate identifier ident names from the file from: a member of
// from's workspace, or from's own package (its tests, benches and
// binaries use its library by name). ok is false for any other crate, and
// when two packages give the identifier.
func (c *Cargo) WorkspaceCrate(from, ident string) (string, bool) {
	pkgDir, pkg := c.NearestPackage(from)
	if pkg == nil {
		return "", false
	}

	if wsDir, ws, ok := c.WorkspaceRoot(pkgDir, pkg); ok {
		dir := c.workspaceMembers(wsDir, ws)[ident]
		return dir, dir != ""
	}

	own := RustCrateIdent(pkg.Package.Name)
	if pkg.Lib != nil && pkg.Lib.Name != "" {
		own = RustCrateIdent(pkg.Lib.Name)
	}

	return pkgDir, ident == own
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

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}
