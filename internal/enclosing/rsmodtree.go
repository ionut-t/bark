package enclosing

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Which module of its crate a Rust file is, and where a repository path
// leads (crate::a::f, self::f, super::a::f, a::f through a module the
// caller declares, a workspace crate's path such as other_crate::a::f, or
// a use of one), for callers (see rustPathReaches).
//
// A file's module is found from its package's crate roots by Cargo's
// conventions (src/lib.rs, src/main.rs, build.rs, and the targets under
// src/bin, tests, examples and benches: a file, or a directory's
// main.rs), following each mod x; to x.rs or x/mod.rs, and checking that
// the chain of mod items reaches the file. A path's last module is read
// for a pub use of the name, which is followed (a re-export).
//
// Not covered, so unknown: a [lib] or [[bin]] path set in Cargo.toml, a
// mod with a #[path] or #[cfg_attr] attribute, a workspace crate renamed
// in a dependency entry (other = { package = "other-crate" }), a file mod declared inside
// an inline mod, a module both x.rs and x/mod.rs could be, a name
// declared twice in a module, a path through a type or a use alias of a
// module past the first segment, and a glob re-export (pub use a::*).

// rustLoc is a module: its file, and the inline mod in it (zero for the
// file's own).
type rustLoc struct {
	path string
	ms   scope
}

// rustModPath is a module of a crate: the crate's root file, the module,
// and its path from the crate root.
type rustModPath struct {
	root string
	loc  rustLoc
	segs []string
}

// rustModuleFn reports whether d is a Rust function a path can name: one
// at the root of its file or of an inline mod, not in an impl, a trait or
// a function's body.
func (r *related) rustModuleFn(d decl) bool {
	if !d.callable || d.owner != "" || d.trait != "" {
		return false
	}

	if d.topLevel {
		return true
	}

	df := r.files[d.path]
	return df != nil && df.rs != nil && !slices.ContainsFunc(df.decls, func(o decl) bool {
		return (o.callable || o.isType) && o.encloses(d)
	})
}

// rustPathRoots are the path segments a repository path may start with
// that name a module relative to the crate or the caller's module.
var rustPathRoots = set("crate", "self", "super")

// rustPathReaches reports, for c, a Rust call of d's name in f, whether
// its path is a repository one (repo: see the top of this file) and, if
// so, whether it leads to d in every crate f is a module of. A path that
// can't be followed doesn't reach d.
func (r *related) rustPathReaches(f *parsedFile, c call, d decl) (reaches, repo bool) {
	if f.rs == nil || (c.qualifier != "" && !c.path) || strings.HasPrefix(c.qualifier, "::") {
		return false, false
	}

	segs := []string{c.name}
	if c.qualifier != "" {
		segs = append(strings.Split(c.qualifier, "::"), c.name)
	}

	p := pos{c.line, c.col}
	ms := f.rs.enclosingInlineMod(p)

	segs, kind := f.rustRepoPath(ms, p, segs, len(segs) == 1 && !c.structLit)
	if kind == rustPathNone {
		return false, false
	}

	var claims []rustModPath
	if kind == rustPathCrate {
		m, ok := r.rustWorkspaceCrate(f.path, segs[0])
		if !ok {
			return false, false // a crate's from outside the repository
		}
		claims, segs = []rustModPath{m}, append([]string{"crate"}, segs[1:]...)
	} else {
		claims = r.rustModulesOf(f, ms)
	}

	df := r.files[d.path]
	if df == nil || df.rs == nil || len(claims) == 0 {
		return false, true
	}
	want := rustLoc{d.path, df.rs.enclosingInlineMod(d.at)}

	for _, m := range claims {
		loc, ok := r.rustTarget(m, segs, 0)
		if !ok || loc != want {
			return false, true
		}
	}

	return true, true
}

// rustCallsOf returns the calls of name on line n of f: the parsed ones,
// or, when there are none, those read from the line's text, as in a
// macro's arguments (assert_eq!(a::render(), 1)), which the parse keeps as
// tokens. A call read from the text is a path call with the path written
// before the name, or a method call after a dot.
func (f *parsedFile) rustCallsOf(n int, name string) []call {
	var out []call
	for _, c := range f.uses[n] {
		if c.name == name {
			out = append(out, c)
		}
	}

	if len(out) > 0 || n < 1 || n > len(f.lines) {
		return out
	}

	return rustTextCalls(f.code(n), n, name)
}

// rustTextCallRe matches a call in Rust text: an optional dot before it
// (a method call), the path before the name, and the name, then (. The
// name is the third group, filled in by rustTextCalls. Not covered, so not
// read: generic arguments in the path (a::<T>::f), turbofish calls,
// raw identifiers (r#f) and a call split across lines.
const rustTextCallRe = `(\.\s*)?((?:::)?(?:[A-Za-z_][A-Za-z0-9_]*::)*)\b(%s)\s*\(`

// rustTextCalls returns the calls of name in line, line n of a Rust file
// whose parse doesn't hold them (see rustCallsOf).
func rustTextCalls(line string, n int, name string) []call {
	re := regexp.MustCompile(strings.Replace(rustTextCallRe, "%s", regexp.QuoteMeta(name), 1))

	var out []call
	for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
		if m[6] > 0 && isIdentByte(line[m[6]-1]) {
			continue // the end of another name: prerender(
		}

		c := call{name: name, line: n, col: m[0] + 1}
		switch {
		case m[2] >= 0:
			c.qualifier = "?" // a method call on a value: its receiver isn't read
		case m[5] > m[4]:
			c.qualifier = strings.TrimSuffix(line[m[4]:m[5]], "::")
			c.path = true
		}

		out = append(out, c)
	}

	return out
}

// isIdentByte reports whether b may be part of a Rust identifier.
func isIdentByte(b byte) bool {
	return b == '_' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// rustWorkspaceCrate returns the root module of the library of the
// workspace crate ident names from the file from (see
// manifest.Cargo.WorkspaceCrate), at its package's src/lib.rs.
func (r *related) rustWorkspaceCrate(from, ident string) (rustModPath, bool) {
	dir, ok := r.cargoLookup().WorkspaceCrate(from, ident)
	if !ok {
		return rustModPath{}, false
	}

	root := path.Join(dir, "src/lib.rs")
	return rustModPath{root: root, loc: rustLoc{path: root}}, true
}

// rustPathKind is where a Rust path starts, as rustRepoPath tells it.
type rustPathKind uint8

const (
	rustPathNone  rustPathKind = iota // unknown, or not a path a module can tell
	rustPathLocal                     // crate, self, super, or a module the caller declares
	rustPathCrate                     // a crate's name: the first segment
)

// rustRepoPath returns segs, a path written in module ms of f at p, with
// the use declarations its first segment goes through replaced by their
// paths, and where it then starts: with crate, self, super or a module ms
// declares (rustPathLocal), or with a name nothing in ms binds, a crate's
// (rustPathCrate, of more than one segment). A name a local or a glob may
// bind, or a use of a crate's name alone, is rustPathNone.
func (f *parsedFile) rustRepoPath(ms scope, p pos, segs []string, wantValue bool) ([]string, rustPathKind) {
	if len(segs) == 0 {
		return nil, rustPathNone
	}

	first := segs[0]
	if rustPathRoots[first] || f.rs.declaresMod(ms, first) {
		return segs, rustPathLocal
	}

	res, lead, useScope, fromUse, _, ok := f.rs.resolveFirst(ms, first, p, wantValue)
	for hops := 0; ok && fromUse && len(res) > 0; hops++ {
		segs = append(slices.Clone(res), segs[1:]...)
		if lead {
			break // use ::other_crate::f
		}

		if hops >= maxRustAliasHops || (len(res) == 1 && res[0] == first) {
			return nil, rustPathNone
		}

		first = segs[0]
		if rustPathRoots[first] || f.rs.declaresMod(ms, first) {
			return segs, rustPathLocal
		}

		res, lead, useScope, fromUse, _, ok = f.rs.resolveUseAlias(ms, useScope, first)
	}

	if !ok || len(segs) < 2 {
		return nil, rustPathNone
	}

	return segs, rustPathCrate
}

// declaresMod reports whether module ms declares a module name.
func (m *rustModule) declaresMod(ms scope, name string) bool {
	_, ok := m.mods[ms][name]
	return ok
}

// rustTarget returns the module where segs, a repository path (see
// rustRepoPath) written in module m, leads: where its last segment is
// declared, through pub use re-exports.
func (r *related) rustTarget(m rustModPath, segs []string, depth int) (rustLoc, bool) {
	abs, ok := rustAbsolute(m.segs, segs)
	if !ok || len(abs) == 0 || depth > maxRustAliasHops {
		return rustLoc{}, false
	}

	at, ok := r.rustModuleAt(m.root, abs[:len(abs)-1])
	if !ok {
		return rustLoc{}, false
	}

	name := abs[len(abs)-1]
	g := r.files[at.loc.path]

	var uses []rustUse
	for _, u := range g.rs.uses[name] {
		if u.modScope == at.loc.ms && u.scope == at.loc.ms {
			uses = append(uses, u)
		}
	}

	switch {
	case len(uses) == 0:
		return at.loc, true
	case len(uses) > 1:
		return rustLoc{}, false
	}

	next, kind := uses[0].segments, rustPathCrate
	if !uses[0].leadingColon {
		next, kind = g.rustRepoPath(at.loc.ms, at.loc.ms.start, next, false)
	}

	switch kind {
	case rustPathLocal:
		return r.rustTarget(at, next, depth+1)
	case rustPathCrate:
		// pub use other_crate::f: a workspace crate's, or another's.
		if m, ok := r.rustWorkspaceCrate(at.loc.path, next[0]); ok && len(next) > 1 {
			return r.rustTarget(m, append([]string{"crate"}, next[1:]...), depth+1)
		}
	}

	return rustLoc{}, false
}

// rustAbsolute returns segs, a repository path written in the module at
// mod (its path from the crate root), as a path from the crate root.
func rustAbsolute(mod, segs []string) ([]string, bool) {
	out := slices.Clone(mod)
	for i, s := range segs {
		switch {
		case s == "crate" && i == 0:
			out = nil
		case s == "self" && i == 0:
		case s == "super" && (i == 0 || segs[i-1] == "super" || segs[i-1] == "self"):
			if len(out) == 0 {
				return nil, false
			}
			out = out[:len(out)-1]
		default:
			return append(out, segs[i:]...), true
		}
	}

	return out, true
}

// rustModulesOf returns the modules module ms of f is, one per crate f is
// a module of.
func (r *related) rustModulesOf(f *parsedFile, ms scope) []rustModPath {
	var names []string
	for cur := ms; cur != (scope{}); {
		name, ok := f.rs.inlineName(cur)
		if !ok {
			return nil
		}
		names = append(names, name)
		cur, _ = f.rs.parentInlineMod(cur)
	}
	slices.Reverse(names)

	var out []rustModPath
	for _, m := range r.rustFileModules(f.path) {
		m.loc.ms = ms
		m.segs = append(slices.Clone(m.segs), names...)
		out = append(out, m)
	}

	return out
}

// inlineName returns the name of the inline mod whose scope is ms, as its
// parent module declares it once.
func (m *rustModule) inlineName(ms scope) (string, bool) {
	parent, _ := m.parentInlineMod(ms)
	for name, md := range m.mods[parent] {
		if !md.file && md.inline == ms {
			return name, !md.dup
		}
	}

	return "", false
}

// rustFileModules returns the modules the file p is, one per crate root
// whose mod items reach it.
func (r *related) rustFileModules(p string) []rustModPath {
	if ms, ok := r.rsModules[p]; ok {
		return ms
	}

	var out []rustModPath
	if pkg, m := r.cargoLookup().NearestPackage(p); m != nil {
		for _, root := range rustCrateRoots(pkg, p) {
			segs, ok := rustFileSegments(root, p)
			if !ok {
				continue
			}

			if at, ok := r.rustModuleAt(root, segs); ok && at.loc == (rustLoc{path: p}) {
				out = append(out, at)
			}
		}
	}

	if r.rsModules == nil {
		r.rsModules = map[string][]rustModPath{}
	}
	r.rsModules[p] = out

	return out
}

// rustCrateRoots returns the crate roots of the package at pkg that may
// hold p, by Cargo's conventions.
func rustCrateRoots(pkg, p string) []string {
	roots := []string{
		path.Join(pkg, "src/lib.rs"),
		path.Join(pkg, "src/main.rs"),
		path.Join(pkg, "build.rs"),
	}

	for _, dir := range []string{"src/bin", "tests", "examples", "benches"} {
		rel, ok := strings.CutPrefix(p, path.Join(pkg, dir)+"/")
		if !ok {
			continue
		}

		first, _, nested := strings.Cut(rel, "/")
		if nested {
			roots = append(roots, path.Join(pkg, dir, first, "main.rs"))
		} else {
			roots = append(roots, path.Join(pkg, dir, first))
		}
	}

	return roots
}

// rustFileSegments returns the module path p has under the crate root
// root by its place in the tree: src/a/b.rs and src/a/b/mod.rs are a::b
// under src/lib.rs.
func rustFileSegments(root, p string) ([]string, bool) {
	if p == root {
		return nil, true
	}

	rel := p
	if dir := path.Dir(root); dir != "." {
		var ok bool
		if rel, ok = strings.CutPrefix(p, dir+"/"); !ok {
			return nil, false
		}
	}

	segs := strings.Split(rel, "/")
	last := segs[len(segs)-1]
	switch {
	case last == "mod.rs":
		segs = segs[:len(segs)-1]
	case strings.HasSuffix(last, ".rs"):
		segs[len(segs)-1] = strings.TrimSuffix(last, ".rs")
	default:
		return nil, false
	}

	return segs, len(segs) > 0
}

// rustModuleAt returns the module segs names under the crate root root,
// following its mod items (see the top of this file).
func (r *related) rustModuleAt(root string, segs []string) (rustModPath, bool) {
	if f := r.file(root, false); f == nil || f.rs == nil {
		return rustModPath{}, false
	}

	m := rustModPath{root: root, loc: rustLoc{path: root}}
	for _, s := range segs {
		md, ok := r.files[m.loc.path].rs.mods[m.loc.ms][s]
		switch {
		case !ok || md.dup:
			return rustModPath{}, false
		case !md.file:
			m.loc.ms = md.inline
		case md.pathAttr || m.loc.ms != (scope{}):
			return rustModPath{}, false
		default:
			next, ok := r.rustModFile(rustChildDir(m.loc.path, m.loc.path == root), s)
			if !ok {
				return rustModPath{}, false
			}
			m.loc = rustLoc{path: next}
		}

		m.segs = append(m.segs, s)
	}

	return m, true
}

// rustModFile returns the file of the module name declared by mod name;
// in dir: name.rs or name/mod.rs, whichever is there.
func (r *related) rustModFile(dir, name string) (string, bool) {
	var found []string
	for _, p := range []string{path.Join(dir, name+".rs"), path.Join(dir, name, "mod.rs")} {
		if f := r.file(p, false); f != nil && f.rs != nil {
			found = append(found, p)
		}
	}

	if len(found) != 1 {
		return "", false
	}

	return found[0], true
}

// rustChildDir returns the directory the file modules declared in the
// module file p are in: p's own for a crate root or a mod.rs, else the
// directory named like p beside it.
func rustChildDir(p string, root bool) string {
	if root || path.Base(p) == "mod.rs" {
		return path.Dir(p)
	}

	return path.Join(path.Dir(p), strings.TrimSuffix(path.Base(p), ".rs"))
}

// rustModFileAttr reports whether an attribute of the mod item n may name
// its file: #[path], or a #[cfg_attr] that may hold one.
func rustModFileAttr(n *node, lang *gotreesitter.Language, src []byte) bool {
	for s := n.PrevSibling(); s != nil; s = s.PrevSibling() {
		switch s.Type(lang) {
		case "attribute_item":
		case "line_comment", "block_comment":
			continue
		default:
			return false
		}

		for _, a := range namedChildren(s) {
			if a.Type(lang) != "attribute" || a.NamedChildCount() == 0 {
				continue
			}

			name := strings.TrimPrefix(a.NamedChild(0).Text(src), "r#")
			if name == "path" || name == "cfg_attr" {
				return true
			}
		}
	}

	return false
}
