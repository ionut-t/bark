package enclosing

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// TypeScript library code: the declarations, with their JSDoc, of what a
// change calls from npm packages, read from the .d.ts files of the
// packages installed in node_modules (or their @types package), and only
// for a version the head's lockfile pins. Bark never installs anything
// and never reads a package's JavaScript.
//
// A package directory must be inside the repository and under a
// node_modules directory once symlinks are resolved (pnpm's store and
// workspaces link there), and every file read must be a regular .d.ts
// file inside it: a re-export never leaves the package.

const (
	// maxDTSHops caps how deep a name is followed through re-exports and
	// imports, and maxDTSFiles how many declaration files one review
	// reads.
	maxDTSHops  = 6
	maxDTSFiles = 200
)

var tsLanguage = sync.OnceValue(func() *gotreesitter.Language {
	return grammars.DetectLanguage("x.ts").Language()
})

// npmName is an npm package name: a name or @scope/name, without dots or
// dashes in front, so never "." or "..".
var npmName = regexp.MustCompile(`^(@[A-Za-z0-9_~][A-Za-z0-9._~-]*/)?[A-Za-z0-9_~][A-Za-z0-9._~-]*$`)

// npmPackage is a package installed in node_modules.
type npmPackage struct {
	name, version string
	// dir is its directory, symlinks resolved.
	dir string
	pj  *manifest.PackageJSON
}

// dtsFile is a parsed declaration file of an installed package.
type dtsFile struct {
	pkg *npmPackage
	// rel is its path in the package.
	rel  string
	src  []byte
	mod  *tsModule
	root *node
	// exportEquals is the name export = names, and requires the modules
	// import X = require("m") binds, by name.
	exportEquals string
	requires     map[string]string
	decls        map[string][]dtsDecl
	exported     map[string]bool
}

// dtsDecl is a declaration in a declaration file: node declares it, and
// show is what is shown for it (with export and declare).
type dtsDecl struct {
	file       *dtsFile
	show, node *node
}

func (d dtsDecl) kind() string { return d.node.Type(tsLanguage()) }

// dtsTarget is what a name in a declaration file refers to: declarations,
// or a module (a namespace import).
type dtsTarget struct {
	decls  []dtsDecl
	module *dtsFile
}

// tsPiece returns the declarations c calls, a call of a function or a
// method from an npm package, as a piece, and whether they declare
// types.
func (l *libraryLookup) tsPiece(c LibraryCall) (piece.Piece, bool, bool) {
	name, sub := splitPackage(c.Package)
	if name == "" || strings.HasPrefix(c.Package, "node:") || nodeBuiltins[name] {
		return piece.Piece{}, false, false
	}

	f := l.r.file(c.Path, true)
	if f == nil || f.ts == nil {
		return piece.Piece{}, false, false
	}

	l.npmFrom = c.Path
	entry := l.dtsEntry(c.Path, name, sub)
	if entry == nil {
		return piece.Piece{}, false, false
	}

	// The declaration file's names are decoded; so are the call's, to
	// look them up. The repository's own (its imports) are as written.
	parts := strings.Split(c.Call, ".")
	names := make([]string, len(parts))
	for i, p := range parts {
		names[i] = tsIdent(p)
	}
	var t dtsTarget
	switch {
	case c.Method && c.Type != "":
		typ := tsIdent(c.Type)
		if imp, ok := f.ts.imports[c.Type]; ok && imp.source == c.Package && imp.name != "*" {
			typ = imp.name
		}
		types := l.dtsExport(entry, typ, 0)
		types.module = nil // a namespace isn't a type
		t = l.dtsMember(types, names[len(names)-1], 0)
	case len(parts) <= 2:
		imp, ok := f.ts.imports[parts[0]]
		if !ok || imp.source != c.Package {
			return piece.Piece{}, false, false
		}
		target := dtsTarget{module: entry}
		if imp.name != "*" {
			target = l.dtsExport(entry, imp.name, 0)
		}

		// A module without a default export: TypeScript's synthetic
		// default (allowSyntheticDefaultImports) is the module itself. A
		// default it declares but that isn't found is unknown.
		if imp.name == "default" && len(target.decls) == 0 && target.module == nil && !entry.mod.hasDefault && entry.exportEquals == "" {
			target = dtsTarget{module: entry}
		}

		switch {
		case len(parts) == 1:
			if target.module != nil {
				return piece.Piece{}, false, false // a module called
			}
			t = target
		default:
			t = l.dtsMember(target, names[1], 0)
		}
	}

	return l.dtsPiece(t.decls, parts[len(parts)-1])
}

// dtsPiece renders decls, the declarations of name (a function's
// overloads, say), as a piece: each with its JSDoc. A namespace merged
// with a function or class isn't shown, nor are declarations of more than
// one file.
func (l *libraryLookup) dtsPiece(decls []dtsDecl, name string) (piece.Piece, bool, bool) {
	var shown []dtsDecl
	for _, d := range decls {
		if k := d.kind(); k != "internal_module" && k != "module" {
			shown = append(shown, d)
		}
	}
	if len(shown) == 0 {
		return piece.Piece{}, false, false
	}

	file := shown[0].file
	isType := true
	var lines []string
	start, end := 0, 0
	for _, d := range shown {
		if d.file != file || longTSIdent(d.show, file.src) {
			return piece.Piece{}, false, false
		}
		switch d.kind() {
		case "class_declaration", "abstract_class_declaration", "interface_declaration", "type_alias_declaration", "enum_declaration":
		default:
			isType = false
		}

		withDoc := !l.pkgChanged(file.pkg.name)
		from, to, ls := dtsLines(d, withDoc)
		if len(ls) == 0 {
			return piece.Piece{}, false, false
		}
		if start == 0 {
			start = from
		}
		end = to
		lines = append(lines, ls...)
	}

	if tooLong(lines) {
		return piece.Piece{}, false, false
	}

	limit := maxLibraryPieceLines
	if isType {
		limit = maxLibraryTypeLines
	}
	if len(lines) > limit {
		lines = lines[:limit]
	}

	pkg := file.pkg
	label := "declaration of " + name + " in " + pkg.name + " " + pkg.version
	if l.pkgChanged(pkg.name) {
		label += "; doc comment left out: this change adds or re-pins the package"
	}

	return piece.Piece{Path: pkg.name + "@" + pkg.version + "/" + file.rel, Start: start, End: max(end, start), Label: label, Lines: lines}, isType, true
}

// dtsLines returns the lines of d, from its JSDoc when withDoc, else with
// every comment left out, and the lines of the file they span. A body
// (never in a .d.ts, but a package's types may point anywhere) is cut at
// its brace.
func dtsLines(d dtsDecl, withDoc bool) (int, int, []string) {
	lang := tsLanguage()
	src := d.file.src
	from, to := d.show.StartByte(), d.show.EndByte()
	if doc := jsdocBefore(d.show, lang, src); doc != nil && withDoc {
		from = doc.StartByte()
	}
	if body := d.node.ChildByFieldName("body", lang); body != nil && body.Type(lang) == "statement_block" {
		to = body.StartByte()
	}

	// Back over the indentation, so it's kept, but nothing else: what comes
	// before on the line (a comment, another declaration) isn't d's.
	from = lineIndent(src, from)

	var cut [][2]uint32
	if !withDoc {
		for _, c := range descendants(d.show, lang, "comment") {
			if c.StartByte() >= from && c.EndByte() <= to {
				cut = append(cut, [2]uint32{c.StartByte(), c.EndByte()})
			}
		}
	}

	var b strings.Builder
	at := from
	for _, c := range cut {
		if c[0] < at {
			continue
		}
		b.Write(src[at:c[0]])
		at = c[1]
	}
	b.Write(src[at:to])

	first := strings.Count(string(src[:from]), "\n") + 1
	last := first + strings.Count(string(src[from:to]), "\n")
	var out []string
	for l := range strings.SplitSeq(b.String(), "\n") {
		if l = strings.TrimRight(l, " \t\r"); strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}

	return first, last, out
}

// lineIndent returns where the indentation before at starts, when only
// spaces and tabs come before at on its line; else at.
func lineIndent(src []byte, at uint32) uint32 {
	i := at
	for i > 0 && (src[i-1] == ' ' || src[i-1] == '\t') {
		i--
	}
	if i == 0 || src[i-1] == '\n' {
		return i
	}
	return at
}

// jsdocBefore returns the /** */ comment right above n, if any.
func jsdocBefore(n *node, lang *gotreesitter.Language, src []byte) *node {
	p := n.Parent()
	if p == nil {
		return nil
	}
	for i := 1; i < p.ChildCount(); i++ {
		if p.Child(i).StartByte() != n.StartByte() {
			continue
		}
		prev := p.Child(i - 1)
		if prev.Type(lang) == "comment" && strings.HasPrefix(prev.Text(src), "/**") && prev.EndPoint().Row+1 >= n.StartPoint().Row {
			return prev
		}
		return nil
	}
	return nil
}

// longTSIdent reports whether n holds a name longer than maxLibraryIdent.
func longTSIdent(n *node, src []byte) bool {
	lang := tsLanguage()
	long := false
	var walk func(n *node)
	walk = func(n *node) {
		if long {
			return
		}
		if strings.HasSuffix(n.Type(lang), "identifier") && len(n.Text(src)) > maxLibraryIdent {
			long = true
			return
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(n)
	return long
}

// dtsEntry returns the declaration file the import of sub (".", or
// "./path") of the package name resolves to from the file from: the
// package's own types, else its @types package's.
func (l *libraryLookup) dtsEntry(from, name, sub string) *dtsFile {
	if pkg := l.npmInstalled(from, name); pkg != nil {
		if f := l.packageTypes(pkg, sub); f != nil {
			return f
		}
	} else {
		l.want(from, name, false)
	}

	types := "@types/" + strings.Replace(strings.TrimPrefix(name, "@"), "/", "__", 1)
	if pkg := l.npmInstalled(from, types); pkg != nil {
		return l.packageTypes(pkg, sub)
	}
	l.want(from, types, false)

	return nil
}

// packageTypes returns the declaration file of sub in pkg: by exports'
// types condition (or a .js target's .d.ts), else, for the package
// itself, types, typings or main's .d.ts.
func (l *libraryLookup) packageTypes(pkg *npmPackage, sub string) *dtsFile {
	var targets []string
	if target, star, ok := exportsEntry(pkg.pj.ExportsOrdered, sub); ok {
		targets = append(conditionTargets(target, star, importConditions), conditionTargets(target, star, requireConditions)...)
	} else if sub == "." {
		for _, t := range []string{pkg.pj.Types, pkg.pj.Typings, pkg.pj.Main, "index"} {
			if t != "" {
				targets = append(targets, t)
			}
		}
	} else {
		targets = []string{sub}
	}

	for _, t := range targets {
		for _, c := range dtsCandidates(t) {
			if f := l.loadDTS(pkg, c); f != nil {
				return f
			}
		}
	}

	return nil
}

// dtsCandidates returns the declaration files a package path may name:
// itself if one, a .js file's .d.ts, an extensionless path's .d.ts or
// index.d.ts. None outside the package, and no TypeScript source.
func dtsCandidates(t string) []string {
	t = path.Clean(strings.TrimPrefix(t, "./"))
	if t == ".." || strings.HasPrefix(t, "../") || path.IsAbs(t) {
		return nil
	}

	for _, ext := range []string{".d.ts", ".d.mts", ".d.cts"} {
		if strings.HasSuffix(t, ext) {
			return []string{t}
		}
	}
	for js, dts := range map[string]string{".js": ".d.ts", ".mjs": ".d.mts", ".cjs": ".d.cts"} {
		if base, ok := strings.CutSuffix(t, js); ok {
			return []string{base + dts}
		}
	}
	switch path.Ext(t) {
	case ".ts", ".tsx", ".mts", ".cts", ".json", ".node":
		return nil
	}

	if t == "." {
		return []string{"index.d.ts"}
	}
	return []string{t + ".d.ts", t + "/index.d.ts"}
}

// npmInstalled returns the package name as Node resolves it from the file
// from (the nearest node_modules above it holding it), if it is inside
// the repository, under a node_modules directory, and installed at a
// version the nearest lockfile pins.
func (l *libraryLookup) npmInstalled(from, name string) *npmPackage {
	if l.root == "" || !npmName.MatchString(name) {
		return nil
	}

	for d := path.Dir(from); ; d = path.Dir(d) {
		installRel := path.Join(d, "node_modules", name)
		cand := filepath.Join(l.root, filepath.FromSlash(installRel))
		if _, err := os.Lstat(cand); err == nil {
			pkg := l.npmPackageAt(cand, name)
			if pkg == nil || !l.npmPinned(from, path.Dir(from), installRel, "", name, pkg.version) {
				return nil
			}
			return pkg
		}
		if d == "." || d == "/" {
			return nil
		}
	}
}

// npmPackageAt reads the package name installed at dir.
func (l *libraryLookup) npmPackageAt(dir, name string) *npmPackage {
	if pkg, ok := l.npmPkgs[dir]; ok {
		return pkg
	}
	l.npmPkgs[dir] = nil

	real, ok := insideDir(l.root, dir)
	if !ok {
		return nil
	}
	realRoot, err := filepath.EvalSymlinks(l.root)
	if err != nil {
		return nil
	}
	rel, err := filepath.Rel(realRoot, real)
	if err != nil || !strings.Contains("/"+filepath.ToSlash(rel)+"/", "/node_modules/") {
		return nil
	}

	src, ok := readInside(real, filepath.Join(real, "package.json"))
	if !ok {
		return nil
	}
	pj := &manifest.PackageJSON{}
	if json.Unmarshal(src, pj) != nil || pj.Name != name || pj.Version == "" || len(pj.Version) > 100 {
		return nil
	}
	exports, err := decodeOrdered(pj.Exports)
	if err != nil {
		return nil
	}
	pj.ExportsOrdered = exports

	pkg := &npmPackage{name: name, version: pj.Version, dir: real, pj: pj}
	l.npmPkgs[dir] = pkg
	return pkg
}

// loadDTS parses the declaration file rel of pkg; nil if it isn't one,
// or isn't a regular file inside the package.
func (l *libraryLookup) loadDTS(pkg *npmPackage, rel string) *dtsFile {
	key := pkg.dir + "\x00" + rel
	if f, ok := l.dtsFiles[key]; ok {
		return f
	}
	l.dtsFiles[key] = nil
	if l.dtsParsed >= maxDTSFiles {
		return nil
	}

	src, ok := readInside(pkg.dir, filepath.Join(pkg.dir, filepath.FromSlash(rel)))
	if !ok {
		return nil
	}
	l.dtsParsed++

	lang := tsLanguage()
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil || tree.RootNode() == nil {
		return nil
	}

	f := &dtsFile{
		pkg: pkg, rel: rel, src: src, root: tree.RootNode(), requires: map[string]string{},
		mod: &tsModule{decoded: true, imports: map[string]tsImport{}, localExports: map[string]string{}, values: map[int][]call{}},
	}

	for i := 0; i < f.root.NamedChildCount(); i++ {
		n := f.root.NamedChild(i)
		switch n.Type(lang) {
		case "import_statement", "export_statement":
			readTSModule(f.mod, n, lang, src)
			if req := firstNamed(n, lang, "import_require_clause"); req != nil {
				id, source := firstNamed(req, lang, "identifier"), req.ChildByFieldName("source", lang)
				if id != nil && source != nil {
					f.requires[tsIdent(id.Text(src))] = strings.Trim(source.Text(src), "'\"`")
				}
			}
			if n.Type(lang) == "export_statement" && hasToken(n, "=", lang) {
				if id := firstNamed(n, lang, "identifier"); id != nil {
					f.exportEquals = tsIdent(id.Text(src))
				}
			}
		}
	}
	f.decls, f.exported = f.declarations(f.root)

	l.dtsFiles[key] = f
	return f
}

// declarations returns the declarations directly in block (a file, or a
// namespace's body) by name, and the names an export statement declares.
func (f *dtsFile) declarations(block *node) (map[string][]dtsDecl, map[string]bool) {
	lang := tsLanguage()
	decls, exported := map[string][]dtsDecl{}, map[string]bool{}
	if block == nil {
		return decls, exported
	}

	for i := 0; i < block.NamedChildCount(); i++ {
		show := block.NamedChild(i)
		d, isExport := show, false
		if d.Type(lang) == "export_statement" {
			isExport = true
			d = d.ChildByFieldName("declaration", lang)
			if d == nil {
				d = firstNamed(show, lang, "ambient_declaration")
			}
		}
		if d != nil && d.Type(lang) == "ambient_declaration" && d.NamedChildCount() > 0 {
			d = d.NamedChild(0)
		}
		if d == nil {
			continue
		}

		var names []string
		switch d.Type(lang) {
		case "function_signature", "function_declaration", "class_declaration", "abstract_class_declaration",
			"interface_declaration", "type_alias_declaration", "enum_declaration", "internal_module", "module":
			if n := d.ChildByFieldName("name", lang); n != nil {
				names = append(names, tsIdent(n.Text(f.src)))
			}
		case "lexical_declaration", "variable_declaration":
			for _, v := range descendants(d, lang, "variable_declarator") {
				if n := v.ChildByFieldName("name", lang); n != nil && n.Type(lang) == "identifier" {
					names = append(names, tsIdent(n.Text(f.src)))
				}
			}
		}

		for _, name := range names {
			decls[name] = append(decls[name], dtsDecl{file: f, show: show, node: d})
			exported[name] = exported[name] || isExport
		}
	}

	return decls, exported
}

// firstNamed returns n's first named child of type t.
func firstNamed(n *node, lang *gotreesitter.Language, t string) *node {
	for i := 0; i < n.NamedChildCount(); i++ {
		if c := n.NamedChild(i); c.Type(lang) == t {
			return c
		}
	}
	return nil
}

// dtsExport returns what the module f exports as name ("default" for its
// default export), following re-exports and imports inside the package.
func (l *libraryLookup) dtsExport(f *dtsFile, name string, depth int) dtsTarget {
	if f == nil || depth > maxDTSHops {
		return dtsTarget{}
	}

	if name == "default" {
		switch {
		case f.mod.defaultName != "":
			return l.dtsLocal(f, f.mod.defaultName, depth)
		case f.mod.hasDefault:
			// export { a as default }, with or without from, below; an
			// anonymous or expression default isn't followed.
		case f.exportEquals != "":
			return l.dtsLocal(f, f.exportEquals, depth)
		default:
			return dtsTarget{}
		}
	}

	if f.exported[name] {
		return dtsTarget{decls: f.decls[name]}
	}

	if local, ok := f.mod.localExports[name]; ok {
		return l.dtsLocal(f, local, depth)
	}

	for _, re := range f.mod.reexports {
		if re.as != name {
			continue
		}

		g := l.dtsModule(f, re.source)
		if re.namespace {
			if g == nil {
				return dtsTarget{}
			}
			return dtsTarget{module: g}
		}

		return l.dtsExport(g, re.name, depth+1)
	}

	if name == "default" {
		return dtsTarget{} // export * re-exports no default
	}

	for _, source := range f.mod.exportAll {
		if t := l.dtsExport(l.dtsModule(f, source), name, depth+1); len(t.decls) > 0 || t.module != nil {
			return t
		}
	}

	// export = X: X's namespace members are the module's names.
	if f.exportEquals != "" {
		return l.dtsMember(l.dtsLocal(f, f.exportEquals, depth), name, depth)
	}

	return dtsTarget{}
}

// dtsLocal returns what name in the module f refers to: its declarations,
// or what it imports from another of the package's files.
func (l *libraryLookup) dtsLocal(f *dtsFile, name string, depth int) dtsTarget {
	if ds := f.decls[name]; len(ds) > 0 {
		return dtsTarget{decls: ds}
	}

	// import X = require("m"): X is m's export =.
	if source, ok := f.requires[name]; ok {
		if g := l.dtsModule(f, source); g != nil {
			return dtsTarget{module: g}
		}
		return dtsTarget{}
	}

	imp, ok := f.mod.imports[name]
	if !ok {
		return dtsTarget{}
	}
	g := l.dtsModule(f, imp.source)
	if imp.name == "*" {
		if g == nil {
			return dtsTarget{}
		}
		return dtsTarget{module: g}
	}

	return l.dtsExport(g, imp.name, depth+1)
}

// dtsMember returns the member name of t: a module's export, a
// namespace's declaration, a class's or interface's member. A member a
// class inherits isn't found.
func (l *libraryLookup) dtsMember(t dtsTarget, name string, depth int) dtsTarget {
	if depth > maxDTSHops {
		return dtsTarget{}
	}
	if t.module != nil {
		return l.dtsExport(t.module, name, depth+1)
	}

	lang := tsLanguage()
	var out []dtsDecl
	for _, d := range t.decls {
		switch d.kind() {
		case "type_alias_declaration":
			out = append(out, l.dtsTypeMembers(d.file, d.node.ChildByFieldName("value", lang), name, depth+1)...)
			continue
		case "lexical_declaration", "variable_declaration":
			// declare const client: Client: the members of its type.
			if vs := descendants(d.node, lang, "variable_declarator"); len(vs) == 1 {
				if ann := vs[0].ChildByFieldName("type", lang); ann != nil && ann.NamedChildCount() == 1 {
					out = append(out, l.dtsTypeMembers(d.file, ann.NamedChild(0), name, depth+1)...)
				}
			}
			continue
		}
		body := d.node.ChildByFieldName("body", lang)
		if body == nil {
			continue
		}
		switch d.kind() {
		case "internal_module", "module":
			decls, _ := d.file.declarations(body)
			out = append(out, decls[name]...)
		case "class_declaration", "abstract_class_declaration", "interface_declaration":
			for i := 0; i < body.NamedChildCount(); i++ {
				m := body.NamedChild(i)
				switch m.Type(lang) {
				case "method_signature", "method_definition", "abstract_method_signature", "property_signature", "public_field_definition":
				default:
					continue
				}
				if tsMemberName(m.ChildByFieldName("name", lang), d.file.src) == name {
					out = append(out, dtsDecl{file: d.file, show: m, node: m})
				}
			}
		}
	}

	return dtsTarget{decls: out}
}

// tsMemberName returns the name a class's, interface's or object type's
// member n declares, decoded: an identifier (g\u0065t), or a string
// ("get"); "" for one Bark doesn't read (a computed or numeric name).
func tsMemberName(n *node, src []byte) string {
	if n == nil {
		return ""
	}
	switch n.Type(tsLanguage()) {
	case "property_identifier", "identifier":
		return tsIdent(n.Text(src))
	case "string":
		name, _ := tsExportName(n, tsLanguage(), src)
		return name
	}
	return ""
}

// dtsTypeMembers returns the members name of the type t, a type alias's
// value in f: a named type's (ZodTypeAny = ZodType<any>), an object
// type's, or those of an intersection's parts (NextApiResponse =
// ServerResponse & { status… }).
func (l *libraryLookup) dtsTypeMembers(f *dtsFile, t *node, name string, depth int) []dtsDecl {
	if t == nil || depth > maxDTSHops {
		return nil
	}

	lang := tsLanguage()
	switch t.Type(lang) {
	case "type_identifier":
		return l.dtsMember(l.dtsLocal(f, tsIdent(t.Text(f.src)), depth), name, depth+1).decls
	case "generic_type":
		if n := t.ChildByFieldName("name", lang); n != nil && n.Type(lang) == "type_identifier" {
			return l.dtsTypeMembers(f, n, name, depth)
		}
	case "parenthesized_type":
		if t.NamedChildCount() == 1 {
			return l.dtsTypeMembers(f, t.NamedChild(0), name, depth)
		}
	case "intersection_type":
		var out []dtsDecl
		for i := 0; i < t.NamedChildCount(); i++ {
			out = append(out, l.dtsTypeMembers(f, t.NamedChild(i), name, depth+1)...)
		}
		return out
	case "object_type":
		var out []dtsDecl
		for i := 0; i < t.NamedChildCount(); i++ {
			m := t.NamedChild(i)
			switch m.Type(lang) {
			case "property_signature", "method_signature":
				if tsMemberName(m.ChildByFieldName("name", lang), f.src) == name {
					out = append(out, dtsDecl{file: f, show: m, node: m})
				}
			}
		}
		return out
	}

	return nil
}

// dtsModule returns the declaration file an import in f names: a
// relative one inside f's package, a bare one the package's own (a
// self-reference) or a package installed where Node would find it from
// f's package.
func (l *libraryLookup) dtsModule(f *dtsFile, source string) *dtsFile {
	if f == nil {
		return nil
	}
	if strings.HasPrefix(source, "./") || strings.HasPrefix(source, "../") {
		return l.dtsRelative(f, source)
	}

	name, sub := splitPackage(source)
	switch {
	case name == "" || strings.HasPrefix(source, "node:") || nodeBuiltins[name]:
		return nil
	case name == f.pkg.name:
		return l.packageTypes(f.pkg, sub)
	}

	if pkg := l.npmFromPackage(f.pkg, name); pkg != nil {
		return l.packageTypes(pkg, sub)
	}
	return nil
}

// npmFromPackage returns the package name as Node resolves it from the
// package from (a dependency of a dependency: a sibling in pnpm's store,
// a nested or hoisted node_modules), inside the working tree and at a
// version the lockfile pins.
func (l *libraryLookup) npmFromPackage(from *npmPackage, name string) *npmPackage {
	if !npmName.MatchString(name) {
		return nil
	}
	realRoot, err := filepath.EvalSymlinks(l.root)
	if err != nil {
		return nil
	}
	fromRel, err := filepath.Rel(realRoot, from.dir)
	if err != nil {
		return nil
	}
	startDir := filepath.ToSlash(fromRel)

	for d := from.dir; d == realRoot || strings.HasPrefix(d, realRoot+string(filepath.Separator)); d = filepath.Dir(d) {
		if filepath.Base(d) == "node_modules" {
			continue
		}
		cand := filepath.Join(d, "node_modules", filepath.FromSlash(name))
		if _, err := os.Lstat(cand); err != nil {
			continue
		}
		pkg := l.npmPackageAt(cand, name)
		if pkg == nil {
			return nil
		}
		candRel, err := filepath.Rel(realRoot, cand)
		if err != nil || !l.npmPinned(l.npmFrom, startDir, filepath.ToSlash(candRel), from.name+"@"+manifest.NPMVersion(from.version), name, pkg.version) {
			return nil
		}
		return pkg
	}

	l.wantNpmFrom(l.npmFrom, startDir, from.name+"@"+manifest.NPMVersion(from.version), name)
	return nil
}

// dtsRelative returns the declaration file a relative import in f names,
// inside f's package; nil for a bare one (another package's).
func (l *libraryLookup) dtsRelative(f *dtsFile, source string) *dtsFile {
	if f == nil || !strings.HasPrefix(source, "./") && !strings.HasPrefix(source, "../") {
		return nil
	}

	for _, c := range dtsCandidates(path.Join(path.Dir(f.rel), source)) {
		if g := l.loadDTS(f.pkg, c); g != nil {
			return g
		}
	}

	return nil
}

// readInside reads the regular file p, if it is inside the directory dir
// (symlinks resolved) once its own symlinks are resolved, within the size
// limit.
func readInside(dir, p string) ([]byte, bool) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil || !strings.HasPrefix(real, realDir+string(filepath.Separator)) {
		return nil, false
	}

	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxLibraryFileBytes {
		return nil, false
	}

	src, err := os.ReadFile(real)
	if err != nil || len(src) > maxLibraryFileBytes {
		return nil, false
	}

	return src, true
}
