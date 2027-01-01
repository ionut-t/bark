package enclosing

import (
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/odvcencio/gotreesitter"
)

// Which module of its crate a Rust file is, and where a repository path
// leads (crate::a::f, self::f, super::a::f, a::f through a module the
// caller declares, a repository crate's path such as other_crate::a::f,
// or a use of one), for callers (see rustPathReaches).
//
// A file's module is found from its package's crate roots (see
// manifest.Cargo.CrateRoots), following each mod x; to x.rs or x/mod.rs,
// and checking that the chain of mod items reaches the file. A path's last
// module is read for a pub use of the name, which is followed (a
// re-export). A crate's name is the library a dependency entry of the
// caller's package binds to it (see manifest.Cargo.LibraryRoot).
//
// Not covered, so unknown: a path in a crate of edition 2015, whose paths
// follow other rules (a call into one's items is read); a name a module
// both declares and brings with a use (namespaces or #[cfg] decide); a mod with a #[path] or #[cfg_attr] attribute, a file mod
// declared inside an inline mod, a module both x.rs and x/mod.rs could be,
// a name declared twice in a module; a path through a type, or through a
// use alias of a module past its first segment (pub use crate::alpha as
// api; crate::api::f); a glob re-export (pub use a::*); and a module of a
// flat target that isn't in the target's directory (tests/helpers/mod.rs
// of tests/smoke.rs). Callers are searched for by the function's name and
// the use aliases of their own file: one through a renamed re-export
// elsewhere (pub use a::render as draw) isn't found.

// rustPathRoots are the path segments a repository path may start with
// that name a module relative to the crate or the caller's module.
var rustPathRoots = sets.Of("crate", "self", "super")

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
	if !d.callable || d.inRustImpl() || d.trait != "" {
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

// rustPathReaches reports, for c, a Rust call in f of d's name or of a
// use alias of it, whether where it leads can be told (repo: see the top
// of this file) and, if so, whether it is d in every crate f is a module
// of. A path that can't be followed, or goes through a generic type
// parameter, doesn't reach d; nor does a method or a struct literal, which
// a free function's name can't be.
func (r *related) rustPathReaches(f *parsedFile, c call, d decl) (reaches, repo bool) {
	if f.rs == nil || !r.cargoLookup().AllowsStdRoot(f.path) {
		return false, false // edition 2015: crate-relative paths
	}

	if c.generic || c.structLit || (c.qualifier != "" && !c.path) {
		return false, true
	}

	q, leading := strings.CutPrefix(c.qualifier, "::")
	segs := []string{c.name}
	if q != "" {
		segs = append(strings.Split(q, "::"), c.name)
	}

	p := pos{c.line, c.col}
	ms := f.rs.enclosingInlineMod(p)

	kind := rustPathCrate
	if !leading {
		segs, kind = f.rustRepoPath(ms, p, segs, len(segs) == 1)
	}

	df := r.files[d.path]
	if df == nil || df.rs == nil {
		return false, kind != rustPathNone
	}
	want := rustLoc{d.path, df.rs.enclosingInlineMod(d.at)}

	var claims []rustModPath
	switch kind {
	case rustPathNone:
		return false, false

	case rustPathItem:
		// The module's own item of the name: d if it is d's module.
		return rustLoc{f.path, ms} == want && segs[0] == d.name, true

	case rustPathUnbound:
		return false, true

	case rustPathCrate:
		m, ok := r.rustLibrary(f.path, segs[0])
		if !ok || len(segs) < 2 {
			return false, false // a crate's from outside the repository
		}
		claims, segs = []rustModPath{m}, append([]string{"crate"}, segs[1:]...)

	default:
		claims = r.rustModulesOf(f, ms)
	}

	if len(claims) == 0 {
		return false, true
	}

	for _, m := range claims {
		loc, name, ok := r.rustTarget(m, segs, 0)
		if !ok || loc != want || name != d.name {
			return false, true
		}
	}

	return true, true
}

// rustCallsOf returns the calls on line n of f of names: the parsed
// ones, struct literals aside, and those read from the text of a macro's
// arguments (assert_eq!(a::render(), 1)), which the parse keeps as tokens.
// A call read from the text is a path call with the path written before
// the name, or a method call after a dot; one that starts a line after a
// line ending in :: or a dot (blank lines and comments between) continues
// a path or a chain that isn't read, and is returned as unknown (see
// rustTextCalls). Not covered: a macro that doesn't evaluate its
// arguments (stringify!, a macro_rules! that drops them), whose calls are
// read as calls; and a line ending in a float literal's dot (1.), read as
// a chain's.
func (f *parsedFile) rustCallsOf(n int, names ...string) []call {
	var out []call
	for _, c := range f.uses[n] {
		if slices.Contains(names, c.name) && !c.structLit {
			out = append(out, c)
		}
	}

	macros := f.rs.macrosOn(n)
	if len(macros) == 0 || n > len(f.lines) {
		return out
	}

	line := f.code(n)
	continued := false
	for l := n - 1; l >= 1; l-- {
		if prev := strings.TrimFunc(f.code(l), isRustSpace); prev != "" {
			// A path's ::, or a chain's dot; not a range's .. (a..\n f()).
			continued = strings.HasSuffix(prev, "::") || strings.HasSuffix(prev, ".") && !strings.HasSuffix(prev, "..")
			break
		}
	}

	for _, name := range names {
		for _, c := range rustTextCalls(line, n, name) {
			if !slices.ContainsFunc(macros, func(s scope) bool { return s.contains(pos{c.line, c.col}) }) {
				continue
			}

			// crate::beta::\n alpha::render(): the path starts on a line above.
			if continued && strings.TrimRightFunc(line[:c.col-1], isPathOrSpace) == "" {
				c.qualifier, c.path = "?", false
			}
			out = append(out, c)
		}
	}

	return out
}

// isPathOrSpace reports whether r may be in a path written before a
// call's name (an ASCII identifier's byte or a colon), or whitespace to
// Rust (Pattern_White_Space: a form feed or U+2028 too). Paths with
// non-ASCII identifiers aren't read.
func isPathOrSpace(r rune) bool {
	switch {
	case r == '_' || r == ':', r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		return true
	}

	return isRustSpace(r)
}

// isRustSpace reports whether r is whitespace to Rust (Pattern_White_Space).
func isRustSpace(r rune) bool {
	return strings.ContainsRune(" \t\n\v\f\r\u0085\u200e\u200f\u2028\u2029", r)
}

// macrosOn returns the token trees of macro invocations (see macroArgs)
// on line n.
func (m *rustModule) macrosOn(n int) []scope {
	return m.macroLines[n]
}

// indexMacros indexes macroArgs by line, once the file is parsed.
func (m *rustModule) indexMacros() {
	m.macroLines = map[int][]scope{}
	for _, s := range m.macroArgs {
		for l := s.start.line; l <= s.end.line; l++ {
			m.macroLines[l] = append(m.macroLines[l], s)
		}
	}
}

// rustTextCallRe matches a call in Rust text: an optional dot before it
// (a method call), the path before the name, spaces around :: allowed,
// and the name, then (. The name is the third group, filled in by
// rustTextCalls. Not read: generic arguments in the path (a::<T>::f) and
// raw identifiers (r#f), which make the call unknown (see rustTextCalls),
// and a call split across lines.
const rustTextCallRe = `(\.\s*)?((?:::\s*)?(?:[A-Za-z_][A-Za-z0-9_]*\s*::\s*)*)\b(%s)\s*\(`

// rustTextCalls returns the calls of name in line, line n of a Rust file
// (see rustCallsOf). One whose path can't be read, after a generic
// argument (a::<T>::f) or a raw identifier, is returned as a method call:
// no free function's.
func rustTextCalls(line string, n int, name string) []call {
	re := regexp.MustCompile(strings.Replace(rustTextCallRe, "%s", regexp.QuoteMeta(name), 1))

	var out []call
	for _, m := range re.FindAllStringSubmatchIndex(line, -1) {
		if m[6] > 0 && isIdentByte(line[m[6]-1]) {
			continue // the end of another name: prerender(
		}

		c := call{name: name, line: n, col: m[0] + 1}
		before := strings.TrimRight(line[:m[4]], " \t")
		generic := strings.HasPrefix(line[m[4]:m[5]], "::") && strings.HasSuffix(before, ">")
		switch {
		case m[2] >= 0, generic, strings.HasSuffix(before, "#"):
			c.qualifier = "?" // a method call, or a path that isn't read: a::<T>::f, r#f
		case m[5] > m[4]:
			c.qualifier = strings.TrimSuffix(strings.Join(strings.Fields(line[m[4]:m[5]]), ""), "::")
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

// rustLibrary returns the root module of the library of the repository
// crate ident names from the file from (see manifest.Cargo.LibraryRoot).
func (r *related) rustLibrary(from, ident string) (rustModPath, bool) {
	root, ok := r.cargoLookup().LibraryRoot(from, ident)
	if !ok {
		return rustModPath{}, false
	}

	return rustModPath{root: root, loc: rustLoc{path: root}}, true
}

// rustPathKind is where a Rust path starts, as rustRepoPath tells it.
type rustPathKind uint8

const (
	rustPathNone    rustPathKind = iota // unknown: a glob may bind it
	rustPathLocal                       // crate, self, super, or a module the caller's declares
	rustPathCrate                       // a crate's name: the first segment
	rustPathItem                        // a bare name the caller's module declares
	rustPathUnbound                     // a bare name nothing binds, or a local binds
)

// rustRepoPath returns segs, a path written in module ms of f at p, with
// the use declarations its first segment goes through replaced by their
// paths, and where it then starts (see rustPathKind). The nearest binding
// of the first segment at p decides: a use in a block before the module's
// item of the name. A bare name is resolved in the value namespace
// (wantValue), the first segment of a longer path in the type one.
func (f *parsedFile) rustRepoPath(ms scope, p pos, segs []string, wantValue bool) ([]string, rustPathKind) {
	if len(segs) == 0 {
		return nil, rustPathNone
	}

	first := segs[0]
	if rustPathRoots[first] {
		return segs, rustPathLocal
	}

	res, lead, useScope, fromUse, globBlocked, ok := f.rs.resolveFirst(ms, first, p, wantValue)
	for hops := 0; ok && fromUse && len(res) > 0; hops++ {
		segs = append(slices.Clone(res), segs[1:]...)
		if lead {
			return segs, rustPathCrate // use ::other_crate::f
		}

		if hops >= maxRustAliasHops || (len(res) == 1 && res[0] == first) {
			return nil, rustPathNone
		}

		first = segs[0]
		if rustPathRoots[first] {
			return segs, rustPathLocal
		}

		res, lead, useScope, fromUse, globBlocked, ok = f.rs.resolveUseAlias(ms, useScope, first)
		if !ok && !globBlocked && f.rs.declaresMod(ms, first) && f.rs.rootBinds(ms, first, pos{}, false) {
			return segs, rustPathLocal // use alpha::render, alpha the module's
		}
	}

	value := wantValue && len(segs) == 1
	switch {
	case globBlocked:
		return nil, rustPathNone

	case ok && len(segs) == 1:
		return segs, rustPathUnbound // neither declared nor imported: not a module function

	case ok:
		return segs, rustPathCrate

	case !f.rs.rootBinds(ms, first, p, value):
		if value {
			return segs, rustPathUnbound // a local, a parameter, a function in a block
		}
		return nil, rustPathNone

	case len(segs) == 1:
		return segs, rustPathItem

	case f.rs.declaresMod(ms, first):
		return segs, rustPathLocal
	}

	return nil, rustPathNone // a type's path (Shell::new)
}

// rootBinds reports whether the nearest binding of name at p in module ms,
// in the value namespace or the type one, is an item at the module's root:
// nothing in a block or function nearer. p zero is at the module's root.
func (m *rustModule) rootBinds(ms scope, name string, p pos, wantValue bool) bool {
	root := false
	for _, s := range m.shadows[name] {
		if s.modScope != ms || (wantValue && !s.isValue) || (!wantValue && !s.isTypeMod) {
			continue
		}

		if s.scope == ms {
			root = true
			continue
		}

		if p != (pos{}) && rustScopeContains(s.scope, p) && (s.from == (pos{}) || s.from.atOrBefore(p)) {
			return false
		}
	}

	return root
}

// declaresMod reports whether module ms declares a module name.
func (m *rustModule) declaresMod(ms scope, name string) bool {
	_, ok := m.mods[ms][name]
	return ok
}

// rustTarget returns the module where segs, a repository path (see
// rustRepoPath) written in module m, leads, and the name it is declared
// under there: its last segment, through pub use re-exports (pub use
// a::preview as render leads to preview).
func (r *related) rustTarget(m rustModPath, segs []string, depth int) (rustLoc, string, bool) {
	abs, ok := rustAbsolute(m.segs, segs)
	if !ok || len(abs) == 0 || depth > maxRustAliasHops {
		return rustLoc{}, "", false
	}

	at, ok := r.rustModuleAt(m.root, abs[:len(abs)-1])
	if !ok {
		return rustLoc{}, "", false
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
		return at.loc, name, true
	case len(uses) > 1, g.rs.rootBinds(at.loc.ms, name, pos{}, true):
		// Two uses of the name, or a use beside the module's own item of
		// it: which one a call means depends on namespaces or #[cfg].
		return rustLoc{}, "", false
	case !r.cargoLookup().AllowsStdRoot(at.loc.path):
		return rustLoc{}, "", false // a use path of edition 2015
	}

	next, kind := uses[0].segments, rustPathCrate
	if !uses[0].leadingColon {
		next, kind = g.rustRepoPath(at.loc.ms, at.loc.ms.start, next, false)
	}

	switch kind {
	case rustPathLocal:
		return r.rustTarget(at, next, depth+1)
	case rustPathCrate:
		// pub use other_crate::f: a repository crate's, or another's.
		if lib, ok := r.rustLibrary(at.loc.path, next[0]); ok && len(next) > 1 {
			return r.rustTarget(lib, append([]string{"crate"}, next[1:]...), depth+1)
		}
	}

	return rustLoc{}, "", false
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
			return name, len(md.earlier) == 0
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
	if _, roots := r.cargoLookup().CrateRoots(p); len(roots) > 0 {
		for _, root := range roots {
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

// rustScript is a build script's module tree: the files its mod items
// lead to, and whether one of them may lead to a file that isn't known.
type rustScript struct {
	files  map[string]bool
	opaque bool
}

// rustOwner tells whether the Rust file p, not itself the build script
// script, is a module of the script or of another target of its package
// (see manifest.NewCargo). It is unknown when it is both's, or when the
// script's mod items don't reach it but one Bark can't follow may. Not
// covered: a file the script's include!, a macro's mod item or a module
// outside the repository brings in, taken for another target's; and a
// module of the script that another target also mounts by a #[path], taken
// for the script's.
func (r *related) rustOwner(p, script string) manifest.CargoOwner {
	tree := r.rustScriptModules(script)
	switch {
	case !tree.files[p] && tree.opaque:
		return manifest.OwnerUnknown
	case !tree.files[p]:
		return manifest.OwnerTarget
	case slices.ContainsFunc(r.rustFileModules(p), func(m rustModPath) bool { return m.root != script }):
		return manifest.OwnerUnknown
	}

	return manifest.OwnerBuildScript
}

// rustScriptFile is a file of a build script's module tree. owns reports
// whether its own file modules are beside it, as a crate root's, an
// x/mod.rs's and those of a file named by #[path] are, rather than in the
// directory named like it (a mod.rs that mod r#mod; leads to has them in
// mod/).
type rustScriptFile struct {
	path string
	owns bool
}

// rustScriptModules returns the module tree of the build script at root,
// empty when there is no such file.
func (r *related) rustScriptModules(root string) rustScript {
	if t, ok := r.rsScripts[root]; ok {
		return t
	}

	t := rustScript{files: map[string]bool{}}
	seen := map[rustScriptFile]bool{}
	todo := []rustScriptFile{{root, true}}
	for len(todo) > 0 {
		at := todo[0]
		todo = todo[1:]
		if seen[at] {
			continue
		}
		seen[at] = true

		f := r.file(at.path, false)
		if f == nil || f.rs == nil {
			// Missing: no script, or a module generated or left out by a
			// #[cfg]. Otherwise its mod items can't be read.
			if r.mayExist(at.path) {
				t.files[at.path] = true
				t.opaque = true
			}
			continue
		}

		t.files[at.path] = true
		next, ok := f.rs.fileMods(scope{}, path.Dir(at.path), rustChildDir(at.path, at.owns))
		t.opaque = t.opaque || !ok

		for _, n := range next {
			if n.owns {
				todo = append(todo, n)
				continue
			}

			// mod x; is x.rs or x/mod.rs: with both there, which isn't known.
			mod := path.Join(rustChildDir(n.path, false), "mod.rs")
			switch flat, nested := r.mayExist(n.path), r.mayExist(mod); {
			case flat && nested:
				t.opaque = true
			case flat:
				todo = append(todo, n)
			case nested:
				todo = append(todo, rustScriptFile{mod, true})
			}
		}
	}

	if r.rsScripts == nil {
		r.rsScripts = map[string]rustScript{}
	}
	r.rsScripts[root] = t

	return t
}

// mayExist reports whether the Rust file p is in the repository, or can't
// be told not to be: a read that fails for another reason counts. It goes
// through r.file, so a file that parses is read once.
func (r *related) mayExist(p string) bool {
	if r.file(p, false) != nil {
		return true
	}

	_, err := r.read(p)
	return !errors.Is(err, fs.ErrNotExist)
}

// fileMods returns the files the mod items of module ms and of the inline
// ones in it may name, there or not: dir/x.rs for mod x; (which may be
// dir/x/mod.rs instead), or the one a #[path] gives, relative to attrDir,
// unless it is outside the repository. ok is false when an attribute that
// can't be read may name another.
func (m *rustModule) fileMods(ms scope, attrDir, dir string) (files []rustScriptFile, ok bool) {
	ok = true
	for name, last := range m.mods[ms] {
		name = strings.TrimPrefix(name, "r#")
		for _, md := range append(slices.Clone(last.earlier), last) {
			switch {
			case !md.file && md.pathAttr:
				// The attribute moves the inline mod's directory.
				ok = ok && len(m.mods[md.inline]) == 0

			case !md.file:
				sub := path.Join(dir, name)
				inner, innerOK := m.fileMods(md.inline, sub, sub)
				files = append(files, inner...)
				ok = ok && innerOK

			case md.pathAttr && md.path == "":
				ok = false

			case md.pathAttr:
				file := path.Join(attrDir, md.path)
				if _, inRepo := manifest.RelUnder(".", file); inRepo && !path.IsAbs(md.path) {
					files = append(files, rustScriptFile{file, true})
				}

			default:
				files = append(files, rustScriptFile{path.Join(dir, name+".rs"), false})
			}
		}
	}

	return files, ok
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
		case !ok || len(md.earlier) > 0:
			return rustModPath{}, false
		case !md.file:
			m.loc.ms = md.inline
		case md.pathAttr || m.loc.ms != (scope{}):
			return rustModPath{}, false
		default:
			owns := m.loc.path == root || path.Base(m.loc.path) == "mod.rs"
			next, ok := r.rustModFile(rustChildDir(m.loc.path, owns), s)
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
// module file p are in: p's own when owns is set, else the one named like
// p beside it.
func rustChildDir(p string, owns bool) string {
	if owns {
		return path.Dir(p)
	}

	return strings.TrimSuffix(p, ".rs")
}

// rustModFileAttr reports whether an attribute of the mod item n may name
// its file: #[path], or a #[cfg_attr] that may hold one. file is the path
// a lone #[path = "..."] gives, "" for anything else: a #[cfg_attr], two
// attributes, or a raw string or one with an escape.
func rustModFileAttr(n *node, lang *gotreesitter.Language, src []byte) (file string, named bool) {
	for s := n.PrevSibling(); s != nil; s = s.PrevSibling() {
		switch s.Type(lang) {
		case "attribute_item":
		case "line_comment", "block_comment":
			continue
		default:
			return file, named
		}

		for _, a := range namedChildren(s) {
			if a.Type(lang) != "attribute" || a.NamedChildCount() == 0 {
				continue
			}

			name := strings.TrimPrefix(a.NamedChild(0).Text(src), "r#")
			if name != "path" && name != "cfg_attr" {
				continue
			}

			if named {
				return "", true
			}
			named = true

			v := a.ChildByFieldName("value", lang)
			if name == "path" && v != nil && v.Type(lang) == "string_literal" && !strings.Contains(v.Text(src), `\`) {
				file = strings.Trim(v.Text(src), `"`)
			}
		}
	}

	return file, named
}
