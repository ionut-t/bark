package enclosing

import (
	"bufio"
	"bytes"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// Python library code: the signatures and docstrings of what a change
// calls from installed distributions, read from the Python environment's
// site-packages (a stub package's .pyi first, then the module's .pyi,
// then its .py), and only for a version the head's lockfile pins. The
// environment is VIRTUAL_ENV's, else the repository's .venv, else
// Conda's active one. Bark never
// starts the interpreter: installed packages' .pth files would run.
//
// Which distribution a file is from, and so its version, is told by the
// distributions' RECORD files; a file none lists isn't read. Every file
// read must be a regular file inside site-packages once symlinks are
// resolved.

const (
	// maxPyHops caps how deep a name is followed through imports, and
	// maxPyFiles how many modules one review parses.
	maxPyHops  = 6
	maxPyFiles = 200
	// maxPyDists caps the distributions read, and maxPyRecordBytes what
	// is read of their RECORD files in all.
	maxPyDists       = 5000
	maxPyRecordBytes = 64 << 20
)

var pyLanguage = sync.OnceValue(func() *gotreesitter.Language {
	return grammars.DetectLanguage("x.py").Language()
})

// pyIdent is a Python identifier, as a module path's element.
var pyIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// pyDist is an installed distribution.
type pyDist struct{ name, version string }

// pyEnv is the Python environment library code is read from.
type pyEnv struct {
	// site is its site-packages directory, symlinks resolved; "" when
	// there is none.
	site string
	// owners maps a file's path in site to the distribution whose RECORD
	// lists it; nil for a file two list.
	owners map[string]*pyDist
	files  map[string]*pyLibFile
	// parsed counts the files read, for maxPyFiles: paths looked for and
	// not there don't count.
	parsed int
}

// pyLibFile is a parsed module of an installed distribution.
type pyLibFile struct {
	dist *pyDist
	// module is its dotted name, rel its path in site-packages, and pkg
	// whether it is a package's __init__.
	module, rel string
	pkg         bool
	src         []byte
	mod         *pyModule
	// defs are its top-level functions and classes by name: the
	// statement (a decorated_definition, or the definition itself).
	defs map[string][]*node
}

// pyTarget is what a name in a module refers to: definitions, or a
// module.
type pyTarget struct {
	file   *pyLibFile
	defs   []*node
	module *pyLibFile
}

// pyPiece returns the definition c calls, a call of a function, class or
// method from an installed distribution, as a piece, and whether it is a
// class.
func (l *libraryLookup) pyPiece(c LibraryCall) (Piece, bool, bool) {
	f := l.r.file(c.Path, true)
	if f == nil || f.py == nil {
		return Piece{}, false, false
	}
	if l.python().site == "" {
		l.want(c.Path, c.Package, true)
		// from google.cloud import storage: storage.Client() may be
		// google-cloud-storage's.
		if q, _, ok := strings.Cut(c.Call, "."); ok {
			if imp, ok := f.py.imported(q); ok && imp.name != "" && imp.module == c.Package {
				l.want(c.Path, c.Package+"."+imp.name, true)
			}
		}
		return Piece{}, false, false
	}

	parts := strings.Split(c.Call, ".")
	name := parts[len(parts)-1]
	var t pyTarget
	switch {
	case c.Method && c.Type != "":
		cls := c.Type
		if imp, ok := f.py.imported(cls); ok && imp.name != "" && imp.module == c.Package {
			cls = imp.name
		}
		t = l.pyMember(l.pyExport(c.Path, l.pyLoad(c.Path, c.Package), cls, 0), name)
	case len(parts) == 1:
		imp, ok := f.py.imported(name)
		if !ok || imp.name == "" || imp.module != c.Package {
			return Piece{}, false, false
		}
		t = l.pyExport(c.Path, l.pyLoad(c.Path, imp.module), imp.name, 0)
	default:
		// A qualifier an import binds: from a import b makes b.f a
		// method call to LibraryCalls, b being a module or a class.
		t = l.pyQualified(c.Path, f, parts, c.Package)
	}

	return l.pyDefPiece(t, name)
}

// pyQualified returns what parts, a qualified call (requests.get,
// os.path.join, models.User.create), refers to, through the longest
// qualifier the file f imports, from module.
func (l *libraryLookup) pyQualified(from string, f *parsedFile, parts []string, module string) pyTarget {
	name := parts[len(parts)-1]
	for k := len(parts) - 1; k >= 1; k-- {
		imp, ok := f.py.imported(strings.Join(parts[:k], "."))
		if !ok {
			continue
		}
		if imp.module != module {
			return pyTarget{}
		}

		middle := parts[k : len(parts)-1]
		if imp.name == "" { // import a.b as q: q.f, q.sub.f
			if len(middle) == 0 {
				return l.pyExport(from, l.pyLoad(from, imp.module), name, 0)
			}
			sub := strings.Join(append([]string{imp.module}, middle...), ".")
			if m := l.pyProbe(from, sub); m != nil {
				return l.pyExport(from, m, name, 0)
			}
			if l.pyProbe(from, imp.module) == nil {
				l.wantPy(from, sub)
			}
			return pyTarget{}
		}

		// from a import b: b a submodule (b.f), or a class (b.create).
		sub := strings.Join(append([]string{imp.module, imp.name}, middle...), ".")
		if m := l.pyProbe(from, sub); m != nil {
			return l.pyExport(from, m, name, 0)
		}
		if len(middle) == 0 {
			parent := l.pyLoad(from, imp.module)
			if parent == nil {
				// imp.module isn't installed (or is a namespace package
				// like google.cloud): imp.module.imp.name may be its own
				// distribution.
				l.wantPy(from, sub)
				return pyTarget{}
			}
			return l.pyMember(l.pyExport(from, parent, imp.name, 0), name)
		}
		if l.pyProbe(from, imp.module) == nil {
			l.wantPy(from, sub)
		}
		return pyTarget{}
	}

	return pyTarget{}
}

// pyExport returns what name in the module f is: its own definitions, or
// what an import binds it to, followed into other modules, or what a star
// import brings. A name both defined and imported, or imported twice,
// isn't told.
func (l *libraryLookup) pyExport(from string, f *pyLibFile, name string, depth int) pyTarget {
	if f == nil || depth > maxPyHops {
		return pyTarget{}
	}

	defs := f.defs[name]
	imp, imported := f.mod.imported(name)
	switch {
	case len(defs) > 0 && (imported || f.mod.rebound[name]):
		return pyTarget{}
	case len(defs) > 0:
		return pyTarget{file: f, defs: defs}
	case imported:
		module := f.absolute(imp.module)
		if module == "" {
			return pyTarget{}
		}
		if imp.name == "" { // import x.y as name
			if m := l.pyLoad(from, module); m != nil {
				return pyTarget{module: m}
			}
			return pyTarget{}
		}
		if m := l.pyProbe(from, module+"."+imp.name); m != nil {
			return pyTarget{module: m}
		}
		parent := l.pyLoad(from, module)
		if parent == nil {
			l.wantPy(from, module+"."+imp.name)
			return pyTarget{}
		}
		if parent == f {
			return pyTarget{}
		}
		return l.pyExport(from, parent, imp.name, depth+1)
	}

	if strings.HasPrefix(name, "_") {
		return pyTarget{}
	}
	var missing []string
	for _, s := range f.mod.starImports {
		mod := f.absolute(s)
		if mod == "" {
			continue
		}
		m := l.pyProbe(from, mod)
		if m == nil {
			missing = append(missing, mod)
			continue
		}
		if t := l.pyExport(from, m, name, depth+1); len(t.defs) > 0 || t.module != nil {
			return t
		}
	}
	for _, mod := range missing {
		l.wantPy(from, mod)
	}

	return pyTarget{}
}

// pyMember returns the definitions of name in t's one class: its own
// methods, not those it inherits.
func (l *libraryLookup) pyMember(t pyTarget, name string) pyTarget {
	if len(t.defs) != 1 {
		return pyTarget{}
	}

	cls := pyDefinition(t.defs[0])
	if cls == nil || cls.Type(pyLanguage()) != "class_definition" {
		return pyTarget{}
	}

	return pyTarget{file: t.file, defs: pyBodyDefs(cls, t.file.src)[name]}
}

// absolute returns the module an import in f names: a relative one
// (.api, ..util) against f's package. "" if it climbs out of the top.
func (f *pyLibFile) absolute(module string) string {
	rest := strings.TrimLeft(module, ".")
	dots := len(module) - len(rest)
	if dots == 0 {
		return module
	}

	pkg := strings.Split(f.module, ".")
	if !f.pkg {
		pkg = pkg[:len(pkg)-1]
	}
	if dots-1 >= len(pkg) {
		return ""
	}
	pkg = pkg[:len(pkg)-(dots-1)]
	if rest != "" {
		pkg = append(pkg, rest)
	}

	return strings.Join(pkg, ".")
}

// pyProbe returns the module of the environment: its stub package's .pyi,
// its own .pyi, or its .py, the first whose distribution the lockfile
// nearest from pins at the installed version; nil if none. Unlike pyLoad,
// it records no want when the module isn't found (for speculative
// submodule checks).
func (l *libraryLookup) pyProbe(from, module string) *pyLibFile {
	env := l.python()
	parts, ok := validPyModule(module)
	if !ok {
		return nil
	}

	rel := strings.Join(parts, "/")
	stubs := strings.Join(append([]string{parts[0] + "-stubs"}, parts[1:]...), "/")
	for _, c := range []string{stubs + ".pyi", stubs + "/__init__.pyi", rel + ".pyi", rel + "/__init__.pyi", rel + ".py", rel + "/__init__.py"} {
		f := l.pyParse(env, c, module)
		if f != nil && l.pinned(from, f.dist.name, f.dist.version, true) {
			return f
		}
	}
	return nil
}

// pyLoad loads module like pyProbe and records a want for it when not
// found.
func (l *libraryLookup) pyLoad(from, module string) *pyLibFile {
	if f := l.pyProbe(from, module); f != nil {
		return f
	}
	l.wantPy(from, module)
	return nil
}

// wantPy records a want for module when it is a valid dotted Python
// module name.
func (l *libraryLookup) wantPy(from, module string) {
	if _, ok := validPyModule(module); ok {
		l.want(from, module, true)
	}
}

func validPyModule(module string) ([]string, bool) {
	if module == "" {
		return nil, false
	}
	parts := strings.Split(module, ".")
	for _, p := range parts {
		if !pyIdent.MatchString(p) {
			return nil, false
		}
	}
	return parts, true
}

// pyDistributions returns, as "name==version hash…", the distributions pinned
// for the file from (by its nearest lockfile, see nearestPins) that may
// install module: those named after it or a parent module of it (a.b.c:
// a-b-c, a-b, a), with a prefix (types-, py, python-, anything-) or a
// -stubs suffix. A guess, as the name a module is installed by isn't
// known before it is: one that installs another module costs an install,
// and its files aren't read for module. A distribution pinned at more
// than one version is left out; one without a sha256 hash is listed
// without one.
func (l *libraryLookup) pyDistributions(from, module string) []string {
	parts := strings.Split(module, ".")
	for _, p := range parts {
		if !pyIdent.MatchString(p) {
			return nil
		}
	}
	var names []string
	for i := len(parts); i > 0; i-- {
		names = append(names, pinName(strings.Join(parts[:i], "-"), true))
	}

	found := map[string][]string{}
	l.nearestPins(from, true, names, func(_ string, ps pins) bool {
		for k, vs := range ps {
			for _, v := range vs {
				if !slices.Contains(found[k], v) {
					found[k] = append(found[k], v)
				}
			}
		}
		return false
	})

	// Those installed at the version pinned already: a submodule looked
	// for (requests.get) leads back to its package.
	installed := map[string]bool{}
	for _, d := range l.python().owners {
		if d != nil {
			installed[pinName(d.name, true)+"=="+d.version] = true
		}
	}

	var out []string
	for _, k := range slices.Sorted(maps.Keys(found)) {
		vs := found[k]
		if len(vs) != 1 || !pyPlainName.MatchString(k) || !pyPlainVersion.MatchString(vs[0]) || installed[k+"=="+vs[0]] {
			continue
		}
		if !slices.ContainsFunc(names, func(m string) bool {
			return k == m || k == "types-"+m || k == m+"-stubs" || k == "py"+m || strings.HasSuffix(k, "-"+m)
		}) {
			continue
		}
		var all []string
		l.nearestPins(from, true, names, func(p string, _ pins) bool {
			all = append(all, l.lockHashes[p][k+"=="+vs[0]]...)
			return false
		})
		out = append(out, strings.Join(append([]string{k + "==" + vs[0]}, strongHashes(slices.Compact(slices.Sorted(slices.Values(all))), pyHash)...), " "))
	}
	return out
}

// pyPlainName and pyPlainVersion are a normalized distribution name and a
// released version: no URL, path, marker or option.
var (
	pyPlainName    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	pyPlainVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*((a|b|rc)[0-9]+)?(\.post[0-9]+)?(\.dev[0-9]+)?$`)
)

// pyParse parses the file rel of site-packages, the module module; nil
// if no one distribution lists it, or it can't be read.
func (l *libraryLookup) pyParse(env *pyEnv, rel, module string) *pyLibFile {
	if f, ok := env.files[rel]; ok {
		return f
	}
	env.files[rel] = nil

	dist := l.pyOwner(rel)
	if dist == nil || env.parsed >= maxPyFiles {
		return nil
	}
	env.parsed++
	src, ok := readInside(env.site, filepath.Join(env.site, filepath.FromSlash(rel)))
	if !ok {
		return nil
	}

	lang := pyLanguage()
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil || tree.RootNode() == nil {
		return nil
	}

	root := tree.RootNode()
	f := &pyLibFile{dist: dist, module: module, rel: rel, pkg: strings.HasSuffix(rel, "/__init__.pyi") || strings.HasSuffix(rel, "/__init__.py"),
		src: src, mod: newPyModule(), defs: pyBodyDefs(root, src)}
	for i := 0; i < root.NamedChildCount(); i++ {
		readPyImport(f.mod, root.NamedChild(i), lang, src)
	}

	env.files[rel] = f
	return f
}

// pyBodyDefs returns the functions and classes directly in block (a
// module, or a class's body) by name.
func pyBodyDefs(block *node, src []byte) map[string][]*node {
	lang := pyLanguage()
	if block.Type(lang) == "class_definition" {
		block = block.ChildByFieldName("body", lang)
	}
	out := map[string][]*node{}
	if block == nil {
		return out
	}

	for i := 0; i < block.NamedChildCount(); i++ {
		s := block.NamedChild(i)
		d := pyDefinition(s)
		if d == nil {
			continue
		}
		if n := d.ChildByFieldName("name", lang); n != nil {
			out[n.Text(src)] = append(out[n.Text(src)], s)
		}
	}

	return out
}

// pyDefinition returns the function or class s, a statement, defines.
func pyDefinition(s *node) *node {
	lang := pyLanguage()
	if s.Type(lang) == "decorated_definition" {
		s = s.ChildByFieldName("definition", lang)
	}
	if s == nil {
		return nil
	}
	switch s.Type(lang) {
	case "function_definition", "class_definition":
		return s
	}
	return nil
}

// pyDefPiece renders t's definitions of name as a piece: a function's
// signature and docstring (an @overload's every signature), a class's
// header and docstring with its __init__'s.
func (l *libraryLookup) pyDefPiece(t pyTarget, name string) (Piece, bool, bool) {
	if len(t.defs) == 0 {
		return Piece{}, false, false
	}
	defs := pyOverloads(t.defs, t.file.src)
	if len(defs) == 0 {
		return Piece{}, false, false
	}

	lang := pyLanguage()
	withDoc := !l.pkgChanged(pinName(t.file.dist.name, true))
	isType := false
	var lines []string
	start, end := 0, 0
	for _, s := range defs {
		if longPyIdent(s, t.file.src) {
			return Piece{}, false, false
		}
		d := pyDefinition(s)
		from, to, ls := pyDefLines(s, t.file.src, withDoc)
		if d.Type(lang) == "class_definition" {
			isType = true
			for _, init := range pyOverloads(pyBodyDefs(d, t.file.src)["__init__"], t.file.src) {
				if longPyIdent(init, t.file.src) {
					break
				}
				_, initTo, initLines := pyDefLines(init, t.file.src, withDoc)
				ls = append(ls, initLines...)
				to = initTo
			}
		}
		if len(ls) == 0 {
			return Piece{}, false, false
		}
		if start == 0 {
			start = from
		}
		end = to
		lines = append(lines, ls...)
	}

	if tooLong(lines) {
		return Piece{}, false, false
	}
	limit := maxLibraryPieceLines
	if isType {
		limit = maxLibraryTypeLines
	}
	if len(lines) > limit {
		lines = lines[:limit]
	}

	dist := t.file.dist
	label := "declaration of " + name + " in " + dist.name + " " + dist.version
	if !withDoc {
		label += "; docstring left out: this change adds or re-pins the package"
	}

	return Piece{Path: dist.name + "@" + dist.version + "/" + t.file.rel, Start: start, End: max(end, start), Label: label, Lines: lines}, isType, true
}

// pyOverloads returns defs, one name's definitions, if one; else its
// @overload signatures, never their implementation: a name defined twice
// otherwise (a property's setter) can't be told.
func pyOverloads(defs []*node, src []byte) []*node {
	if len(defs) <= 1 {
		return defs
	}
	var out []*node
	for _, d := range defs {
		if pyOverload(d, src) {
			out = append(out, d)
		}
	}
	return out
}

// pyOverload reports whether s is decorated with @overload or
// @typing.overload.
func pyOverload(s *node, src []byte) bool {
	lang := pyLanguage()
	if s.Type(lang) != "decorated_definition" {
		return false
	}
	for _, d := range descendants(s, lang, "decorator") {
		if t := strings.TrimSpace(strings.TrimPrefix(d.Text(src), "@")); t == "overload" || strings.HasSuffix(t, ".overload") {
			return true
		}
	}
	return false
}

// pyDefLines returns s's lines, from its decorators to the end of its
// header, and its docstring when withDoc (else with comments left out),
// never its body; and the lines of the file they span.
func pyDefLines(s *node, src []byte, withDoc bool) (int, int, []string) {
	lang := pyLanguage()
	d := pyDefinition(s)
	body := d.ChildByFieldName("body", lang)
	if body == nil {
		return 0, 0, nil
	}

	// To the header's colon: a comment after it is the body's.
	from, to := s.StartByte(), body.StartByte()
	for i := 0; i < d.ChildCount(); i++ {
		if c := d.Child(i); !c.IsNamed() && c.Type(lang) == ":" && c.EndByte() <= body.StartByte() {
			to = c.EndByte()
		}
	}
	if doc := pyDocstring(body); doc != nil && withDoc {
		to = doc.EndByte()
	}
	for from > 0 && src[from-1] != '\n' {
		from--
	}

	var cut [][2]uint32
	if !withDoc {
		for _, c := range descendants(s, lang, "comment") {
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

	first := bytes.Count(src[:from], []byte("\n")) + 1
	last := first + bytes.Count(src[from:to], []byte("\n"))
	var out []string
	for l := range strings.SplitSeq(b.String(), "\n") {
		if l = strings.TrimRight(l, " \t\r"); strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}

	return first, last, out
}

// pyDocstring returns the docstring opening body, if any.
func pyDocstring(body *node) *node {
	lang := pyLanguage()
	if body.NamedChildCount() == 0 {
		return nil
	}
	s := body.NamedChild(0)
	if s.Type(lang) == "expression_statement" && s.NamedChildCount() == 1 {
		s = s.NamedChild(0)
	}
	if s.Type(lang) == "string" {
		return s
	}
	return nil
}

// longPyIdent reports whether n holds an identifier longer than
// maxLibraryIdent where it's shown: its body's are left out.
func longPyIdent(n *node, src []byte) bool {
	// Not in the body, which isn't shown: its docstring is a string.
	var bodyFrom, bodyTo uint32
	if body := pyDefinition(n).ChildByFieldName("body", pyLanguage()); body != nil {
		bodyFrom, bodyTo = body.StartByte(), body.EndByte()
	}
	for _, id := range descendants(n, pyLanguage(), "identifier") {
		if id.StartByte() >= bodyFrom && id.EndByte() <= bodyTo && bodyTo > 0 {
			continue
		}
		if len(id.Text(src)) > maxLibraryIdent {
			return true
		}
	}
	return false
}

// python returns the Python environment, found once: VIRTUAL_ENV's, else
// the repository's .venv, else Conda's active one (CONDA_PREFIX), with
// one site-packages directory. None without a working tree (see
// installRoot): then the change's files may be what an active
// environment holds.
func (l *libraryLookup) python() *pyEnv {
	if l.py != nil {
		return l.py
	}
	l.py = &pyEnv{files: map[string]*pyLibFile{}}
	if l.root == "" {
		return l.py
	}

	var venvs []string
	if v := os.Getenv("VIRTUAL_ENV"); filepath.IsAbs(v) {
		venvs = append(venvs, v)
	}
	// The repository's own must be a .venv directory of its own: a
	// committed .venv link could point anywhere, in the repository too.
	// The environments the variables name are the user's.
	repoVenv := len(venvs)
	venvs = append(venvs, filepath.Join(l.root, ".venv"))
	// After the repository's own: base is active in many shells.
	if v := os.Getenv("CONDA_PREFIX"); filepath.IsAbs(v) {
		venvs = append(venvs, v)
	}

	for i, v := range venvs {
		if site := pySitePackages(v, i == repoVenv); site != "" {
			l.py.site = site
			return l.py
		}
	}

	return l.py
}

// pySitePackages returns the resolved site-packages directory of the
// Python environment v, or "" when none exists or multiple exist and the
// active Python version can't be told with certainty. When confined is
// true (the repository's .venv), v must not be a symlink and the chosen
// site-packages must resolve inside v.
func pySitePackages(v string, confined bool) string {
	if confined && isLink(v) {
		return ""
	}
	type cand struct {
		path, real string
		pyDirs     []string
	}
	var cands []cand
	add := func(m, pyDir string) {
		real, err := filepath.EvalSymlinks(m)
		if err != nil {
			return
		}
		if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
			return
		}
		for i := range cands {
			if cands[i].real == real {
				if pyDir != "" && !slices.Contains(cands[i].pyDirs, pyDir) {
					cands[i].pyDirs = append(cands[i].pyDirs, pyDir)
				}
				return
			}
		}
		var dirs []string
		if pyDir != "" {
			dirs = []string{pyDir}
		}
		cands = append(cands, cand{path: m, real: real, pyDirs: dirs})
	}

	unixMatches, _ := filepath.Glob(filepath.Join(v, "lib", "python3.*", "site-packages"))
	for _, m := range unixMatches {
		add(m, filepath.Base(filepath.Dir(m)))
	}
	winMatches, _ := filepath.Glob(filepath.Join(v, "Lib", "site-packages"))
	for _, m := range winMatches {
		add(m, "")
	}

	if len(cands) == 0 {
		return ""
	}
	chosen := cands[0]
	if len(cands) > 1 {
		tag, ok := pyEnvTag(v, confined)
		if !ok || tag == "" {
			return ""
		}
		var picked []cand
		for _, c := range cands {
			if slices.Contains(c.pyDirs, tag) {
				picked = append(picked, c)
			}
		}
		if len(picked) == 0 && !strings.HasSuffix(tag, "t") {
			for _, c := range cands {
				if slices.Contains(c.pyDirs, tag+"t") {
					picked = append(picked, c)
				}
			}
		}
		if len(picked) != 1 {
			return ""
		}
		chosen = picked[0]
	}

	if confined {
		real, ok := insideDir(v, chosen.path)
		if !ok {
			return ""
		}
		return real
	}
	return chosen.real
}

var (
	pyMinorVersion = regexp.MustCompile(`^(3\.[0-9]+)(?:\.|a|b|rc|$)`)
	pyBinName      = regexp.MustCompile(`^python(3\.[0-9]+t?)$`)
	pyCondaMeta    = regexp.MustCompile(`^python-(3\.[0-9]+)\..*\.json$`)
)

// pyEnvTag returns the active interpreter's lib directory name (such as
// "python3.12" or "python3.13t") from non-executed environment metadata
// (pyvenv.cfg, bin/python* symlinks, conda-meta); ok is false when clues
// disagree.
func pyEnvTag(v string, confined bool) (string, bool) {
	cfgTag, ok := pyvenvCfgTag(v)
	if !ok {
		return "", false
	}
	binTag, ok := pyBinSymlinkTag(v, confined)
	if !ok {
		return "", false
	}
	condaTag, ok := pyCondaMetaTag(v, confined)
	if !ok {
		return "", false
	}
	tag, ok := mergePyTags(cfgTag, binTag)
	if !ok {
		return "", false
	}
	return mergePyTags(tag, condaTag)
}

func mergePyTags(a, b string) (string, bool) {
	switch {
	case a == "":
		return b, true
	case b == "":
		return a, true
	case a == b:
		return a, true
	case a == b+"t":
		return a, true
	case b == a+"t":
		return b, true
	default:
		return "", false
	}
}

// pyvenvCfgTag reads version or version_info from v/pyvenv.cfg.
func pyvenvCfgTag(v string) (string, bool) {
	src, ok := readInside(v, filepath.Join(v, "pyvenv.cfg"))
	if !ok {
		return "", true
	}
	tag := ""
	for line := range strings.SplitSeq(string(src), "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "version", "version_info":
			m := pyMinorVersion.FindStringSubmatch(strings.TrimSpace(val))
			if m == nil {
				continue
			}
			var merged bool
			tag, merged = mergePyTags(tag, "python"+m[1])
			if !merged {
				return "", false
			}
		case "executable":
			m := pyBinName.FindStringSubmatch(filepath.Base(strings.TrimSpace(val)))
			if m == nil {
				continue
			}
			var merged bool
			tag, merged = mergePyTags(tag, "python"+m[1])
			if !merged {
				return "", false
			}
		}
	}
	return tag, true
}

// pyBinSymlinkTag inspects v/bin/python3 and v/bin/python symlinks via
// Readlink (never executing them or reading outside v/bin).
func pyBinSymlinkTag(v string, confined bool) (string, bool) {
	binDir := filepath.Join(v, "bin")
	if confined {
		if _, ok := insideDir(v, binDir); !ok {
			return "", true
		}
	}
	tag := ""
	for _, name := range []string{"python3", "python"} {
		cur := filepath.Join(binDir, name)
		found := ""
		for range 4 {
			target, err := os.Readlink(cur)
			if err != nil {
				break
			}
			if m := pyBinName.FindStringSubmatch(filepath.Base(target)); m != nil {
				found = "python" + m[1]
				break
			}
			if filepath.IsAbs(target) {
				break
			}
			next := filepath.Clean(filepath.Join(filepath.Dir(cur), target))
			if filepath.Dir(next) != binDir {
				break
			}
			cur = next
		}
		var merged bool
		tag, merged = mergePyTags(tag, found)
		if !merged {
			return "", false
		}
	}
	return tag, true
}

// pyCondaMetaTag reads v/conda-meta/python-3.*.json filenames.
func pyCondaMetaTag(v string, confined bool) (string, bool) {
	metaDir := filepath.Join(v, "conda-meta")
	if confined {
		if _, ok := insideDir(v, metaDir); !ok {
			return "", true
		}
	}
	entries, err := os.ReadDir(metaDir)
	if err != nil {
		return "", true
	}
	tag := ""
	for _, e := range entries {
		if m := pyCondaMeta.FindStringSubmatch(e.Name()); m != nil {
			var merged bool
			tag, merged = mergePyTags(tag, "python"+m[1])
			if !merged {
				return "", false
			}
		}
	}
	return tag, true
}

// pyOwner returns the distribution whose RECORD lists rel, a path in
// site-packages; nil if none, or more than one, does.
func (l *libraryLookup) pyOwner(rel string) *pyDist {
	env := l.python()
	if env.owners == nil {
		env.owners = pyRecords(env.site)
	}
	return env.owners[rel]
}

// pyRecords reads the RECORD files of the distributions in site: each
// file's distribution, by path; nil for a file two list.
func pyRecords(site string) map[string]*pyDist {
	out := map[string]*pyDist{}
	entries, err := os.ReadDir(site)
	if err != nil {
		return out
	}

	total, dists := 0, 0
	for _, e := range entries {
		base, ok := strings.CutSuffix(e.Name(), ".dist-info")
		if !ok || !e.IsDir() {
			continue
		}
		if dists++; dists > maxPyDists {
			break
		}

		// name-version.dist-info. A wheel's name has no dash, an older
		// install's may; a version never has one.
		i := strings.LastIndex(base, "-")
		if i <= 0 || i == len(base)-1 {
			continue
		}
		name, version := base[:i], base[i+1:]

		src, ok := readInside(site, filepath.Join(site, e.Name(), "RECORD"))
		if !ok {
			continue
		}
		if total += len(src); total > maxPyRecordBytes {
			break
		}

		d := &pyDist{name: name, version: version}
		sc := bufio.NewScanner(bytes.NewReader(src))
		for sc.Scan() {
			p, _, _ := strings.Cut(sc.Text(), ",")
			p = path.Clean(p)
			if p == "." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "\"") {
				continue
			}
			if prev, seen := out[p]; seen && prev != d {
				out[p] = nil
				continue
			}
			out[p] = d
		}
	}

	return out
}

// isLink reports whether p is a symbolic link.
func isLink(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.Mode()&os.ModeSymlink != 0
}
