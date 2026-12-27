package enclosing

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
	"go.yaml.in/yaml/v3"
)

// TypeScript module resolution: a name a file imports is looked up in the
// file it is imported from, through relative paths, tsconfig path aliases
// (an Nx workspace's @org/models), workspace packages (a package.json
// name, linked by the importer's package.json) and barrel files (export *
// from), instead of by grep. That finds the right declaration of a common
// name like Project, and one imported under an alias.

// jsKeywords are JavaScript's and TypeScript's reserved words and the
// contextual keywords their grammars read as keywords in some places:
// spelled out, an escaped one may change how the code parses.
var jsKeywords = sets.Of("break", "case", "catch", "class", "const", "continue", "debugger", "default", "delete", "do",
	"else", "enum", "export", "extends", "false", "finally", "for", "function", "if", "import", "in", "instanceof",
	"new", "null", "return", "super", "switch", "this", "throw", "true", "try", "typeof", "var", "void", "while",
	"with", "yield", "await", "let", "static", "implements", "interface", "package", "private", "protected",
	"public", "async", "of", "get", "set", "as", "from", "type", "declare", "abstract", "readonly", "namespace",
	"module", "global", "keyof", "infer", "is", "asserts", "satisfies", "accessor", "override", "out", "unique",
	"any", "unknown", "never", "object", "symbol", "bigint", "number", "string", "boolean", "constructor", "using")

// isTSValue reports whether n, an identifier, is passed as a value: an
// argument, an array element or a property's value.
func isTSValue(n *node, lang *gotreesitter.Language) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	switch p.Type(lang) {
	case "arguments", "array":
		return true
	case "pair":
		v := p.ChildByFieldName("value", lang)
		return v != nil && v.StartByte() == n.StartByte()
	}
	return false
}

// importedFunctions returns the functions line of f passes as values, such
// as f in map(f), { f } or canActivate: [guard]: names f imports from a module in
// the repository that declares a function of that name. Only imports are
// followed, so no name is searched for: a name used as a value is too
// often something else (a local, a constant) to look up by name.
func (r *related) importedFunctions(f *parsedFile, line int) []ref {
	if f.ts == nil {
		return nil
	}
	var out []ref
	for _, c := range f.tsValues[line] {
		if imp, ok := f.ts.Imports[c.name]; !ok || imp.Name == "*" || f.shadows(c.name, c.line, c.col) {
			continue
		}
		ds, _ := r.resolveImport(c, f)
		if slices.ContainsFunc(ds, func(d decl) bool { return d.callable && !d.isType }) {
			out = append(out, ref{c, f})
		}
	}
	return out
}

// tsSpelling returns the name the identifier n spells, its escapes
// decoded (R\u0065dis, caf\u{e9}, #c\u0061che), and whether that is a
// keyword; see respell. Escapes in strings, templates and comments aren't
// in identifiers, and stay.
func tsSpelling(n *node, lang *gotreesitter.Language, src []byte) (name string, keyword, ok bool) {
	if !strings.HasSuffix(n.Type(lang), "identifier") {
		return "", false, false
	}
	text := n.Text(src)
	if !strings.Contains(text, `\`) {
		return "", false, false
	}
	name, ok = imports.JSUnescape(text)
	bare := strings.TrimPrefix(name, "#") // a private name
	if !ok || !syntax.IsIdent(bare) {
		return "", false, false
	}
	return name, jsKeywords[bare], true
}

// maxExportDepth caps how many module and name pairs a lookup visits
// through re-exports. It counts every file export * fans out to, not the
// length of a chain: a library's barrel of barrels visits hundreds
// (bitwarden's about 2,000). Cycles stop at the seen set.
const maxExportDepth = 2000

// resolveImport looks c up through from's imports: a name it imports, a
// name in a namespace it imports, or, if neither, a declaration in from
// itself. It reports false when it can't tell, for name-based lookup.
// TypeScript, JavaScript and Python follow imports; see pymodules.go.
func (r *related) resolveImport(c call, from *parsedFile) ([]decl, bool) {
	if from.ts == nil && from.py == nil {
		return nil, false
	}
	key := from.path + "\x00" + c.qualifier + "\x00" + c.name + "\x00" + string(rune('0'+c.kind))
	var local *imports.PyImport
	if from.py != nil {
		var shadowed bool
		local, shadowed = from.pyLocal(c)
		if shadowed {
			return nil, false // a parameter or local: no import tells
		}
		if local != nil {
			key += "\x00" + local.Module + "\x00" + local.Name
		}
	}
	if res, ok := r.imported[key]; ok {
		return res, res != nil
	}
	res := r.resolveImportUncached(c, from, local)
	r.imported[key] = res
	return res, res != nil
}

func (r *related) resolveImportUncached(c call, from *parsedFile, local *imports.PyImport) []decl {
	if from.py != nil {
		return r.resolvePyImport(c, from, local)
	}
	if c.qualifier != "" {
		ns, objs := r.tsQualifier(from, c.qualifier)
		if ns != "" {
			return r.findExport(ns, c.name, c.kind, map[string]bool{})
		}
		return r.objectMembers(objs, c, map[string]bool{})
	}

	imp, ok := from.ts.Imports[c.name]
	if !ok {
		return exported(from, c.name, c.kind)
	}
	if imp.Name == "*" {
		return nil
	}

	mod := r.resolveModule(from.path, imp.Source)
	if mod == "" {
		return nil
	}
	return r.findExport(mod, imp.Name, c.kind, map[string]bool{})
}

// exported returns f's top-level declarations named name, of the kind a
// reference of kind k can name. For a refHolder, a value that is no
// declaration (let store: Store, a default export's object, a namespace)
// stands as one without lines.
func exported(f *parsedFile, name string, k refKind) []decl {
	var out []decl
	for _, d := range f.decls {
		if d.topLevel && d.name == name && (k != refType || d.isType) {
			out = append(out, d)
		}
	}

	if k == refHolder && len(f.tsVars[name]) > 0 && !slices.ContainsFunc(out, func(d decl) bool { return !d.open }) {
		out = append(out, decl{path: f.path, name: name, topLevel: true})
	}

	return out
}

// findExport finds the declaration module p exports as name, through
// re-exports.
func (r *related) findExport(p, name string, k refKind, seen map[string]bool) []decl {
	if seen[p+"\x00"+name] || len(seen) > maxExportDepth {
		return nil
	}
	seen[p+"\x00"+name] = true
	f := r.file(p, false)
	if f == nil || f.ts == nil {
		return nil
	}
	if name == "default" {
		switch {
		case f.ts.DefaultName != "":
			return r.findLocal(p, f, f.ts.DefaultName, k, seen)
		case !f.ts.HasDefault:
			if k != refHolder {
				return nil
			}

			// A CommonJS module's default import is its module.exports.
			ds, _ := r.commonValue(p, seen)
			return ds
		}
		// Else export { a as default }, with or without from, below.
	}
	follow := func(source, name string) []decl {
		if mod := r.resolveModule(p, source); mod != "" {
			return r.findExport(mod, name, k, seen)
		}
		return nil
	}
	// An export list's name (export { Real as Thing }, with or without
	// from) is Thing whatever else the file calls so.
	if orig, ok := f.ts.LocalExports[name]; ok {
		return r.findLocal(p, f, orig, k, seen)
	}
	for _, re := range f.ts.Reexports {
		if re.As == name {
			if re.Namespace {
				return nil // a namespace, not a declaration
			}
			return follow(re.Source, re.Name)
		}
	}
	if ds := exported(f, name, k); len(ds) > 0 {
		return ds
	}
	if imp, ok := f.ts.Imports[name]; ok && imp.Name != "*" {
		return follow(imp.Source, imp.Name)
	}

	if name == "default" {
		return nil // export * re-exports no default
	}

	for _, src := range f.ts.ExportAll {
		if ds := follow(src, name); len(ds) > 0 {
			return ds
		}
	}
	return nil
}

// findLocal finds what name refers to inside the module p, the file f: a
// top-level declaration, or a name it imports; never one of its export
// names (export { Fake as Local } doesn't rebind Local).
func (r *related) findLocal(p string, f *parsedFile, name string, k refKind, seen map[string]bool) []decl {
	if ds := exported(f, name, k); len(ds) > 0 {
		return ds
	}

	if imp, ok := f.ts.Imports[name]; ok && imp.Name != "*" {
		if mod := r.resolveModule(p, imp.Source); mod != "" {
			return r.findExport(mod, imp.Name, k, seen)
		}
	}

	return nil
}

// resolveModule returns the repository file an import of source from the
// file from refers to, or "". A source of "", a path that can't be read, is
// none, though a tsconfig wildcard would match it. A Node builtin is never
// one, whatever tsconfig's paths or baseUrl, or a workspace member's name,
// say: Node's module wins, as it does for tsc with Node's types. Not
// covered: a browser project that maps a builtin to a shim of its own.
func (r *related) resolveModule(from, source string) string {
	if source == "" || imports.IsNodeBuiltin(source) {
		return ""
	}

	key := path.Dir(from) + "\x00" + source + "\x00" + moduleKind(from) // exports can differ by kind
	if p, ok := r.modulePaths[key]; ok {
		return p
	}
	var bases []string
	if strings.HasPrefix(source, ".") {
		bases = []string{path.Join(path.Dir(from), source)}
	} else {
		bases = r.tsconfig(path.Dir(from)).candidates(source)
	}
	p := ""
	for _, b := range bases {
		if p = r.moduleFile(b); p != "" {
			break
		}
	}

	if p == "" && !strings.HasPrefix(source, ".") {
		p = r.workspaceModule(from, source)
	}

	r.modulePaths[key] = p
	return p
}

// tsPackageImport reports whether an import of source from the file from
// names a package from outside the repository: a Node builtin, or a
// dependency the nearest package.json declaring it gets from a registry,
// with no package of its name in the repository. Without one, a package
// every package.json of the repository declaring it gets from a registry
// (hoisted in a monorepo) is one too. Anything else that
// doesn't resolve (a bundler's alias, a workspace package Bark can't link)
// can't be told.
func (r *related) tsPackageImport(from, source string) bool {
	if strings.HasPrefix(source, ".") || strings.HasPrefix(source, "/") || r.resolveModule(from, source) != "" {
		return false
	}

	// Before the repository's packages: Node's module wins over a member of
	// its name.
	if imports.IsNodeBuiltin(source) {
		return true
	}

	name, _ := imports.SplitPackage(source)
	if name == "" || len(r.workspacePackages()[name]) > 0 {
		return false
	}

	switch _, spec, found := r.nearestDependency(path.Dir(from), name); found {
	case depDeclared:
		return registrySpec(spec)
	case depUnknown:
		return false
	}

	// Hoisted: a monorepo's other member declares it. One that couldn't be
	// read may get it from a directory.
	return r.registryDeps[name] && len(r.unreadPackages) == 0
}

// packageJSON reads dir's package.json, or returns nil without one. One
// that exists but can't be read is Invalid.
func (r *related) packageJSON(dir string) *manifest.PackageJSON {
	if pj, ok := r.packageJSONs[dir]; ok {
		return pj
	}

	var pj *manifest.PackageJSON
	src, err := r.read(path.Join(dir, "package.json"))
	if !errors.Is(err, fs.ErrNotExist) {
		pj = &manifest.PackageJSON{}
		if err != nil {
			r.unreadPackages = append(r.unreadPackages, dir)
		} else {
			err = json.Unmarshal(src, pj)
		}

		if err == nil {
			pj.ExportsOrdered, err = imports.DecodeOrdered(pj.Exports)
		}

		if err != nil {
			pj = &manifest.PackageJSON{Invalid: true}
		}
	}

	r.packageJSONs[dir] = pj
	return pj
}

// workspacePackages returns the directories of the repository's packages
// by package.json name, workspace members or not.
func (r *related) workspacePackages() map[string][]string {
	if r.workspace != nil {
		return r.workspace
	}

	r.workspace, r.registryDeps = map[string][]string{}, map[string]bool{}
	// Every package.json with a name or dependencies: a monorepo's root,
	// or an app's, often has no name.
	var paths []string
	for _, field := range []string{"name", "dependencies", "devDependencies", "peerDependencies", "optionalDependencies"} {
		found, _ := r.repo.Grep(r.ctx, field, "*package.json")
		paths = append(paths, found...)
	}

	slices.Sort(paths)
	for _, p := range slices.Compact(paths) {
		if path.Base(p) != "package.json" || strings.HasPrefix(p, "node_modules/") || strings.Contains(p, "/node_modules/") {
			continue
		}

		dir := path.Dir(p)
		pj := r.packageJSON(dir)
		if pj == nil {
			continue
		}

		if pj.Name != "" {
			r.workspace[pj.Name] = append(r.workspace[pj.Name], dir)
		}

		for _, deps := range []map[string]string{pj.OptionalDependencies, pj.Dependencies, pj.DevDependencies, pj.PeerDependencies} {
			for name, spec := range deps {
				fromRegistry, seen := r.registryDeps[name]
				r.registryDeps[name] = registrySpec(spec) && (fromRegistry || !seen)
			}
		}
	}

	return r.workspace
}

// registrySpec reports whether a package.json dependency's version spec
// installs the package from a registry: not workspace:, link:, file: or
// portal:, which name a directory or another member.
func registrySpec(spec string) bool {
	for _, proto := range []string{"workspace:", "link:", "file:", "portal:"} {
		if strings.HasPrefix(spec, proto) {
			return false
		}
	}

	return true
}

// workspaceModule resolves a bare import of source from the file from to
// a file of a workspace package, or "": see linkedPackage, undeclaredMember
// and packageEntry.
func (r *related) workspaceModule(from, source string) string {
	name, sub := imports.SplitPackage(source)
	if name == "" {
		return ""
	}

	dir := ""
	switch d, spec, found := r.nearestDependency(path.Dir(from), name); found {
	case depDeclared:
		dir = r.linkedPackage(d, name, spec)
	case depUndeclared:
		dir = r.undeclaredMember(path.Dir(from), name)
	}

	if dir == "" {
		return ""
	}

	return r.packageEntry(dir, sub, moduleKind(from))
}

// moduleKind is "import" for a file that is an ES module whatever the
// package's settings (.mts, .mjs), "require" for a CommonJS one (.cts,
// .cjs), and "" when that depends on package.json and tsconfig.
func moduleKind(p string) string {
	switch path.Ext(p) {
	case ".mts", ".mjs":
		return "import"
	case ".cts", ".cjs":
		return "require"
	}

	return ""
}

// depLookup is what the package.json files above an import say about the
// package it names.
type depLookup int

const (
	depUnknown    depLookup = iota // one can't be read, or is the package itself
	depUndeclared                  // none declares it
	depDeclared
)

// nearestDependency finds the nearest package.json at or above dir that
// declares the package name: its directory and the version spec, both ""
// unless it reports depDeclared.
func (r *related) nearestDependency(dir, name string) (string, string, depLookup) {
	for d := dir; ; d = path.Dir(d) {
		pj := r.packageJSON(d)
		switch {
		case pj == nil:
		case pj.Invalid:
			return "", "", depUnknown // can't tell what it declares
		case pj.Name == name:
			return "", "", depUnknown // the package importing itself
		default:
			if spec, ok := pj.Dependency(name); ok {
				return d, spec, depDeclared
			}
		}

		if d == "." || d == "/" {
			return "", "", depUndeclared
		}
	}
}

// linkedPackage returns the directory of the package that the package.json
// in dir links, declaring name with spec, or "". link: and file: name the
// directory. Otherwise both must be members of the same workspace (see
// workspaceRoot), and the spec workspace: with a path to the package, or
// workspace: (an alias, workspace:@org/kit@*, names another package), "*"
// or the package's own version, with exactly one member of that name.
// Anything else may install a published version instead, so it stays
// unknown.
func (r *related) linkedPackage(dir, name, spec string) string {
	for _, proto := range []string{"link:", "file:"} {
		if target, ok := strings.CutPrefix(spec, proto); ok {
			return r.packageDir(dir, target)
		}
	}

	version := spec
	ws, isWorkspace := strings.CutPrefix(spec, "workspace:")
	byPath := isWorkspace && (strings.HasPrefix(ws, ".") || strings.HasPrefix(ws, "/"))
	if isWorkspace && !byPath {
		if i := strings.LastIndex(ws, "@"); i > 0 {
			name = ws[:i] // an alias
		}
	}

	root, globs, ok := r.workspaceRoot(dir)
	if !ok || !workspaceMember(root, globs, dir) {
		return ""
	}

	if byPath {
		if p := r.packageDir(dir, ws); p != "" && workspaceMember(root, globs, p) {
			return p
		}

		return ""
	}

	found := r.memberNamed(root, globs, name)
	if found == "" || isWorkspace || spec == "*" {
		return found
	}

	if v := r.packageJSON(found).Version; v != "" && v == version {
		return found
	}

	return ""
}

// undeclaredMember returns the directory of the workspace member name that
// a file in dir imports although no package.json above it declares the
// package, or "". npm, and Yarn with node_modules, link every member at the
// workspace's root. pnpm doesn't by default, so there the import fails
// unless packages are hoisted. The member is still what it most likely
// means, and left unresolved it would match any declaration of the imported
// name. Not covered: a published package of the member's name, hoisted in
// its place.
//
// The package dir is in must be a member too: the nearest one whose
// package.json isn't only a marker, or the workspace's root.
func (r *related) undeclaredMember(dir, name string) string {
	if len(r.workspacePackages()[name]) == 0 {
		return ""
	}

	root, globs, ok := r.workspaceRoot(dir)
	if !ok {
		return ""
	}

	// The root's own package.json can be as bare as a marker.
	for dir != root {
		if pj := r.packageJSON(dir); pj != nil && !markerPackageJSON(pj) {
			break
		}
		dir = path.Dir(dir)
	}

	if !workspaceMember(root, globs, dir) {
		return ""
	}

	return r.memberNamed(root, globs, name)
}

// markerPackageJSON reports whether pj only configures the files under it,
// as {"type": "module"} does: it has no name and no dependencies.
func markerPackageJSON(pj *manifest.PackageJSON) bool {
	return pj.Name == "" && len(pj.Dependencies)+len(pj.DevDependencies)+
		len(pj.PeerDependencies)+len(pj.OptionalDependencies) == 0
}

// memberNamed returns the directory of the only member called name of the
// workspace at root with globs, or "" if there is none or more than one, or
// a member's package.json couldn't be read: it may have that name too.
func (r *related) memberNamed(root string, globs []string, name string) string {
	packages := r.workspacePackages()[name]
	if slices.ContainsFunc(r.unreadPackages, func(dir string) bool { return workspaceMember(root, globs, dir) }) {
		return ""
	}

	found := ""
	for _, p := range packages {
		if !workspaceMember(root, globs, p) {
			continue
		}

		if found != "" {
			return ""
		}
		found = p
	}

	return found
}

// packageDir returns the directory target, relative to dir, if it is in
// the repository and has a package.json, or "".
func (r *related) packageDir(dir, target string) string {
	p := path.Join(dir, target)
	if p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(target) {
		return ""
	}

	if pj := r.packageJSON(p); pj == nil || pj.Invalid {
		return ""
	}

	return p
}

// workspaceSetup is a cached workspaceRoot result.
type workspaceSetup struct {
	root  string
	globs []string
	ok    bool
}

// workspaceRoot finds the nearest directory at or above dir that sets up
// a workspace, and its package globs: pnpm-workspace.yaml's packages, or
// package.json's workspaces (npm, yarn). It reports false if there is none
// or Bark can't read it.
func (r *related) workspaceRoot(dir string) (string, []string, bool) {
	ws, seen := r.workspaceRoots[dir]
	if !seen {
		ws.root, ws.globs, ws.ok = r.findWorkspaceRoot(dir)
		r.workspaceRoots[dir] = ws
	}

	return ws.root, ws.globs, ws.ok
}

// findWorkspaceRoot is workspaceRoot without its cache.
func (r *related) findWorkspaceRoot(dir string) (string, []string, bool) {
	for d := dir; ; d = path.Dir(d) {
		src, err := r.read(path.Join(d, "pnpm-workspace.yaml"))
		if err == nil {
			globs, ok := pnpmWorkspacePackages(src)
			return d, globs, ok
		}

		if !errors.Is(err, fs.ErrNotExist) {
			return "", nil, false
		}

		if pj := r.packageJSON(d); pj != nil && (pj.Invalid || len(pj.Workspaces) > 0) {
			if pj.Invalid {
				return "", nil, false
			}

			var globs []string
			if json.Unmarshal(pj.Workspaces, &globs) != nil {
				var obj struct{ Packages []string }
				if json.Unmarshal(pj.Workspaces, &obj) != nil {
					return "", nil, false
				}
				globs = obj.Packages
			}

			return d, globs, true
		}

		if d == "." || d == "/" {
			return "", nil, false
		}
	}
}

// pnpmWorkspacePackages reads the packages globs of a pnpm-workspace.yaml.
// Without packages the workspace is the root package alone. It reports
// false if the file isn't YAML or packages isn't a list of globs.
func pnpmWorkspacePackages(src []byte) ([]string, bool) {
	var cfg struct {
		Packages []string `yaml:"packages"`
	}

	if yaml.Unmarshal(src, &cfg) != nil {
		return nil, false
	}

	return cfg.Packages, true
}

// workspaceMember reports whether the package in dir is a member of the
// workspace at root with globs: root itself, or a directory a glob
// matches and no "!" glob excludes.
func workspaceMember(root string, globs []string, dir string) bool {
	if dir == root {
		return true
	}

	rel := dir
	if root != "." {
		var ok bool
		if rel, ok = strings.CutPrefix(dir, root+"/"); !ok {
			return false
		}
	}

	member := false
	for _, g := range globs {
		neg, exclude := strings.CutPrefix(g, "!")
		if member && !exclude {
			continue // only an exclusion can change it now
		}

		match, ok := workspaceGlob(neg, rel)
		switch {
		case exclude && (match || !ok):
			return false // excluded, or can't tell
		case !exclude:
			member = member || match
		}
	}

	return member
}

// maxGlobSteps bounds the steps a workspace glob's {a,b} groups are
// expanded in; past it the glob can't be matched.
const maxGlobSteps = 1024

// workspaceGlob matches a workspace glob against a directory: * within a
// path segment, ** across any number of them, {a,b} either. A \ escapes
// the next character, as in path.Match. ok is false when the glob can't
// be matched: it's malformed, or too large.
func workspaceGlob(glob, dir string) (match, ok bool) {
	m := globMatch{dir: dir, steps: maxGlobSteps}
	match = m.braces(glob)
	return match, !m.failed
}

// globMatch matches one workspace glob against dir.
type globMatch struct {
	dir    string
	steps  int
	failed bool
}

// braces tries glob's {a,b} alternatives one at a time, until one
// matches, or the glob fails to match or runs out of steps.
func (m *globMatch) braces(glob string) bool {
	if m.steps--; m.steps < 0 {
		m.failed = true
		return false
	}

	start, end, alts, ok := braceGroup(glob)
	if !ok {
		m.failed = true
		return false
	}

	if start < 0 {
		match, ok := plainGlob(glob, m.dir)
		m.failed = !ok
		return match
	}

	for _, a := range alts {
		if m.braces(glob[:start]+a+glob[end:]) || m.failed {
			return !m.failed
		}
	}

	return false
}

// braceGroup finds glob's first {a,b} group, the leftmost one no other
// group holds: where it starts and ends (past the }), and its
// alternatives, or start -1. Escaped braces and commas, those in a
// character class, groups without a comma and a } alone are literal. ok
// is false for an unclosed {: matchers disagree on what it means. It
// reads glob once.
func braceGroup(glob string) (start, end int, alts []string, ok bool) {
	type group struct {
		start  int
		commas []int
	}

	var open []group
	found := group{start: -1}
	class := false

scan:
	for i := 0; i < len(glob); i++ {
		switch c := glob[i]; {
		case c == '\\':
			i++
		case class:
			class = c != ']'
		case c == '[':
			class = true
		case c == '{':
			open = append(open, group{start: i})
		case c == ',' && len(open) > 0:
			top := &open[len(open)-1]
			top.commas = append(top.commas, i)
		case c == '}' && len(open) > 0:
			g := open[len(open)-1]
			open = open[:len(open)-1]
			if len(g.commas) > 0 && (found.start < 0 || g.start < found.start) {
				found, end = g, i+1
			}

			if len(open) == 0 && found.start >= 0 {
				break scan // no later group can hold it
			}
		}
	}

	switch {
	case len(open) > 0:
		return -1, 0, nil, false
	case found.start < 0:
		return -1, 0, nil, true
	}

	last := found.start + 1
	for _, c := range found.commas {
		alts, last = append(alts, glob[last:c]), c+1
	}

	return found.start, end, append(alts, glob[last:end-1]), true
}

// plainGlob matches a glob without {a,b} groups against a directory; ok
// is false for a malformed glob.
func plainGlob(glob, dir string) (match, ok bool) {
	segs := globSegments(glob)
	if len(segs) > 1 && segs[0] == "." {
		segs = segs[1:]
	}

	if len(segs) > 1 && segs[len(segs)-1] == "" {
		segs = segs[:len(segs)-1]
	}

	for _, g := range segs {
		if _, err := path.Match(g, ""); err != nil {
			return false, false // even where matching wouldn't reach
		}
	}

	var matchSegs func(g, d []string) bool
	matchSegs = func(g, d []string) bool {
		switch {
		case len(g) == 0:
			return len(d) == 0
		case g[0] == "**":
			return matchSegs(g[1:], d) || len(d) > 0 && matchSegs(g, d[1:])
		case len(d) == 0:
			return false
		}

		match, _ := path.Match(g[0], d[0])
		return match && matchSegs(g[1:], d[1:])
	}

	return matchSegs(segs, strings.Split(dir, "/")), true
}

// globSegments splits a glob at its separators, escaped ones included.
func globSegments(glob string) []string {
	var segs []string
	var seg strings.Builder
	for i := 0; i < len(glob); i++ {
		c := glob[i]
		if c == '\\' && i+1 < len(glob) && glob[i+1] == '/' {
			c, i = '/', i+1
		}

		if c == '/' {
			segs = append(segs, seg.String())
			seg.Reset()
			continue
		}

		seg.WriteByte(c)
		if c == '\\' && i+1 < len(glob) {
			i++
			seg.WriteByte(glob[i])
		}
	}

	return append(segs, seg.String())
}

// packageEntry returns the file of the package in dir that the subpath
// sub ("." or "./x") of a bare import names, or "": by its exports, with
// TypeScript's conditions for an importer of kind (see moduleKind), else
// by types or main. An entry Bark can't map to a file (build output) stays
// unknown, as do a subpath exports leaves out and, for an importer of
// unknown kind, an entry that differs by kind.
func (r *related) packageEntry(dir, sub, kind string) string {
	pkg := r.packageJSON(dir)
	if target, star, ok := imports.ExportsEntry(pkg.ExportsOrdered, sub); ok {
		switch kind {
		case "import":
			return r.firstFile(dir, imports.ConditionTargets(target, star, imports.ImportConditions))
		case "require":
			return r.firstFile(dir, imports.ConditionTargets(target, star, imports.RequireConditions))
		}

		esm := r.firstFile(dir, imports.ConditionTargets(target, star, imports.ImportConditions))
		cjs := r.firstFile(dir, imports.ConditionTargets(target, star, imports.RequireConditions))
		switch {
		case esm == "":
			return cjs
		case cjs == "" || cjs == esm:
			return esm
		}

		return ""
	}

	if sub != "." {
		return r.firstFile(dir, []string{sub})
	}

	// types and main aren't held to exports' rules: "lib/" is a directory.
	var entries []string
	for _, e := range []string{pkg.Types, pkg.Typings, pkg.Main, pkg.Module} {
		if e != "" {
			entries = append(entries, e)
		}
	}

	if len(entries) == 0 {
		entries = []string{"index"} // only without an entry: one may be build output
	}

	for _, e := range entries {
		if path.IsAbs(e) {
			continue
		}

		// As tsc: "lib/" is a directory, "lib/." and "." files first.
		p := path.Join(dir, e)
		if strings.HasSuffix(e, "/") || p == "." {
			p = path.Join(p, "index")
		}

		f := r.sourceFile(p)
		if f == "" {
			continue
		}

		if inPackage(dir, f) {
			return f
		}

		return "" // tsc takes a file outside the package
	}

	return ""
}

// inPackage reports whether the file f is in the package in dir.
func inPackage(dir, f string) bool {
	if f == "" || f == ".." || strings.HasPrefix(f, "../") {
		return false
	}

	return dir == "." || strings.HasPrefix(f, dir+"/")
}

// firstFile returns the first file that one of targets, exports paths in
// the package in dir, names (see sourceFile).
func (r *related) firstFile(dir string, targets []string) string {
	for _, t := range targets {
		if p := packageTarget(dir, t); p != "" {
			if f := r.sourceFile(p); inPackage(dir, f) {
				return f
			}
		}
	}

	return ""
}

// sourceFile returns the file a package entry p names, a declaration file
// mapped back to its source next to it, or "".
func (r *related) sourceFile(p string) string {
	for _, ext := range [][]string{{".d.ts", ".ts", ".tsx"}, {".d.mts", ".mts"}, {".d.cts", ".cts"}} {
		if stem, ok := strings.CutSuffix(p, ext[0]); ok {
			for _, src := range ext[1:] {
				if f := r.moduleFile(stem + src); f != "" {
					return f
				}
			}
		}
	}

	return r.moduleFile(p)
}

// packageTarget joins a package's target path to its directory, or
// returns "" for a target TypeScript rejects: one that doesn't start with
// ./, or has an empty, ., .. or node_modules segment.
func packageTarget(dir, target string) string {
	rest, ok := strings.CutPrefix(target, "./")
	if !ok {
		return ""
	}

	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.EqualFold(seg, "node_modules") {
			return ""
		}
	}

	return path.Join(dir, rest)
}

// moduleFile returns the TypeScript or JavaScript file a module path
// without its extension names, or a directory's index file.
func (r *related) moduleFile(base string) string {
	if base == ".." || strings.HasPrefix(base, "../") {
		return ""
	}

	var cands []string
	switch ext := path.Ext(base); ext {
	case ".ts", ".tsx", ".mts", ".cts":
		cands = append(cands, base)
	case ".js", ".jsx":
		// ESM imports name the compiled file: './project.js'.
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".ts", stem+".tsx", base)
	case ".mjs":
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".mts", stem+".d.mts", base)
	case ".cjs":
		stem := strings.TrimSuffix(base, ext)
		cands = append(cands, stem+".cts", stem+".d.cts", base)
	}

	for _, ext := range []string{".ts", ".tsx", ".d.ts", "/index.ts", "/index.tsx", ".js", "/index.js"} {
		cands = append(cands, base+ext)
	}

	for _, c := range cands {
		if r.file(c, false) != nil {
			return c
		}
	}

	return ""
}

// tsPaths is the module resolution a tsconfig sets up.
type tsPaths struct {
	// base is the directory paths are relative to; baseURL, if set, also
	// resolves bare module names.
	base, baseURL string
	paths         map[string][]string
	// order is paths' patterns as written: between two with prefixes of
	// the same length, tsc takes the first.
	order []string
}

// candidates returns the paths, without extensions, a bare module name may
// be at: by the most specific matching paths pattern, then by baseUrl.
func (c tsPaths) candidates(source string) []string {
	var out []string
	best, star, bestLen := "", "", -1
	order := c.order
	if len(order) != len(c.paths) {
		order = slices.Sorted(maps.Keys(c.paths))
	}

	for _, pat := range order {
		if pat == source {
			best, star = pat, ""
			break
		}
		pre, suf, ok := strings.Cut(pat, "*")
		if ok && len(pre) > bestLen && strings.HasPrefix(source, pre) && strings.HasSuffix(source, suf) && len(source) >= len(pre)+len(suf) {
			best, star, bestLen = pat, source[len(pre):len(source)-len(suf)], len(pre)
		}
	}
	if best != "" {
		for _, t := range c.paths[best] {
			out = append(out, path.Join(c.base, strings.Replace(t, "*", star, 1)))
		}
	}
	if c.baseURL != "" {
		out = append(out, path.Join(c.baseURL, source))
	}
	return out
}

// tsconfig returns the module resolution for files in dir: from the
// nearest tsconfig.json or tsconfig.base.json at or above it that sets
// paths or baseUrl, following extends.
func (r *related) tsconfig(dir string) tsPaths {
	if c, ok := r.tsconfigs[dir]; ok {
		return c
	}
	var c tsPaths
	for d := dir; ; d = path.Dir(d) {
		found := false
		for _, name := range []string{"tsconfig.json", "tsconfig.base.json"} {
			if cfg, ok := r.loadTsconfig(path.Join(d, name), 0); ok && (len(cfg.paths) > 0 || cfg.baseURL != "") {
				c, found = cfg, true
				break
			}
		}
		if found || d == "." || d == "/" {
			break
		}
	}
	r.tsconfigs[dir] = c
	return c
}

// loadTsconfig reads the config at p and the configs it extends.
func (r *related) loadTsconfig(p string, depth int) (tsPaths, bool) {
	src, err := r.read(p)
	if err != nil || depth > 5 {
		return tsPaths{}, false
	}
	var cfg struct {
		Extends         json.RawMessage `json:"extends"`
		CompilerOptions struct {
			BaseURL *string             `json:"baseUrl"`
			Paths   map[string][]string `json:"paths"`
		} `json:"compilerOptions"`
	}
	if json.Unmarshal(manifest.StripJSONC(src), &cfg) != nil {
		return tsPaths{}, false
	}
	var out tsPaths
	var parents []string
	if json.Unmarshal(cfg.Extends, &parents) != nil {
		var one string
		if json.Unmarshal(cfg.Extends, &one) == nil && one != "" {
			parents = []string{one}
		}
	}
	for _, e := range parents {
		if !strings.HasPrefix(e, ".") {
			continue // a package's config
		}
		ep := path.Join(path.Dir(p), e)
		parent, ok := r.loadTsconfig(ep, depth+1)
		if !ok && path.Ext(ep) != ".json" {
			parent, ok = r.loadTsconfig(ep+".json", depth+1)
		}
		if ok {
			if parent.baseURL != "" {
				out.baseURL = parent.baseURL
			}
			if parent.paths != nil {
				out.paths, out.base, out.order = parent.paths, parent.base, parent.order
			}
		}
	}
	dir := path.Dir(p)
	if b := cfg.CompilerOptions.BaseURL; b != nil {
		out.baseURL = path.Join(dir, *b)
	}

	if cfg.CompilerOptions.Paths != nil {
		out.paths, out.base, out.order = cfg.CompilerOptions.Paths, dir, pathsOrder(src)
	}

	if out.baseURL != "" {
		out.base = out.baseURL // paths are relative to baseUrl when set
	}

	return out, true
}

// pathsOrder returns the patterns of a tsconfig's compilerOptions.paths in
// the order written.
func pathsOrder(src []byte) []string {
	v, err := imports.DecodeOrdered(manifest.StripJSONC(src))
	if err != nil {
		return nil
	}

	member := func(v any, key string) any {
		obj, _ := v.(imports.JSONObject)
		for _, m := range obj {
			if m.Key == key {
				return m.Value
			}
		}
		return nil
	}

	paths, _ := member(member(v, "compilerOptions"), "paths").(imports.JSONObject)
	var out []string
	for _, m := range paths {
		out = append(out, m.Key)
	}

	return out
}
