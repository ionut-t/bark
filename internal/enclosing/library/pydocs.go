package library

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

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

type node = gotreesitter.Node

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
	// MaxPyFiles how many modules one review parses.
	maxPyHops  = 6
	MaxPyFiles = 200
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
	// parsed counts the files read, for MaxPyFiles: paths looked for and
	// not there don't count.
	parsed int
}

// pyLibFile is a parsed module of an installed distribution.
type pyLibFile struct {
	dist *pyDist
	// module is its dotted name, rel its path in site-packages, pkg
	// whether it is a package's __init__, and nsInit whether that
	// __init__ extends a namespace package (pkgutil.extend_path or
	// pkg_resources.declare_namespace).
	module, rel string
	pkg, nsInit bool
	src         []byte
	mod         *imports.PyModule
	// defs are its top-level functions and classes by name: the
	// statement (a decorated_definition, or the definition itself).
	defs map[string][]*node
	// bindings are names bound by top-level assignments (e.g.
	// storage = make_storage()), which pyExport doesn't render.
	bindings map[string]bool
}

// hasBinding reports whether f binds name at module scope (as a
// definition, import, or top-level assignment).
func (f *pyLibFile) hasBinding(name string) bool {
	if len(f.defs[name]) > 0 || f.bindings[name] || f.mod.Rebound[name] {
		return true
	}
	_, imported := f.mod.Imported(name)
	return imported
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
func (l *libraryLookup) pyPiece(c Call) (piece.Piece, bool, bool) {
	if l.python().site == "" {
		l.want(c.Path, c.Package, true)
		// from google.cloud import storage: storage.Client() may be
		// google-cloud-storage's.
		if q, _, ok := strings.Cut(c.Call, "."); ok {
			if imp, ok := c.imported(q); ok && imp.Name != "" && imp.Module == c.Package {
				l.want(c.Path, c.Package+"."+imp.Name, true)
			}
		}
		return piece.Piece{}, false, false
	}

	parts := strings.Split(c.Call, ".")
	name := parts[len(parts)-1]
	var t pyTarget
	switch {
	case c.Method && c.Type != "":
		cls := c.Type
		if imp, ok := c.imported(cls); ok && imp.Name != "" && imp.Module == c.Package {
			cls = imp.Name
		}
		t = l.pyMember(l.pyExport(c.Path, l.pyLoad(c.Path, c.Package), cls), name)
	case len(parts) == 1:
		imp, ok := c.imported(name)
		if !ok || imp.Name == "" || imp.Module != c.Package {
			return piece.Piece{}, false, false
		}
		t = l.pyExport(c.Path, l.pyLoad(c.Path, imp.Module), imp.Name)
	default:
		// A qualifier an import binds: from a import b makes b.f a
		// method call to Core.Calls, b being a module or a class.
		t = l.pyQualified(c, parts)
	}

	return l.pyDefPiece(t, name)
}

// pyQualified returns what parts, a qualified call (requests.get,
// os.path.join, models.User.create), refers to, through the longest
// qualifier the calling file imports, from c's module.
func (l *libraryLookup) pyQualified(c Call, parts []string) pyTarget {
	from, module := c.Path, c.Package
	name := parts[len(parts)-1]
	for k := len(parts) - 1; k >= 1; k-- {
		imp, ok := c.imported(strings.Join(parts[:k], "."))
		if !ok {
			continue
		}
		if imp.Module != module {
			return pyTarget{}
		}

		middle := parts[k : len(parts)-1]
		if imp.Name == "" { // import a.b as q: q.f, q.sub.f
			if len(middle) == 0 {
				return l.pyExport(from, l.pyLoad(from, imp.Module), name)
			}
			sub := strings.Join(append([]string{imp.Module}, middle...), ".")
			if m := l.pyProbe(from, sub); m != nil {
				return l.pyExport(from, m, name)
			}
			if parent := l.pyProbe(from, imp.Module); parent == nil || (parent.nsInit && !parent.hasBinding(middle[0])) {
				l.wantPy(from, sub)
			}
			return pyTarget{}
		}

		// from a import b: b a submodule (b.f), or a class (b.create).
		sub := strings.Join(append([]string{imp.Module, imp.Name}, middle...), ".")
		if m := l.pyProbe(from, sub); m != nil {
			return l.pyExport(from, m, name)
		}
		if len(middle) == 0 {
			parent := l.pyLoad(from, imp.Module)
			if parent == nil {
				// imp.module isn't installed (or is a namespace package
				// like google.cloud): imp.module.imp.name may be its own
				// distribution.
				l.wantPy(from, sub)
				return pyTarget{}
			}
			exp := l.pyExport(from, parent, imp.Name)
			if len(exp.defs) == 0 && exp.module == nil && parent.nsInit && !parent.hasBinding(imp.Name) {
				// pkgutil/pkg_resources namespace initializer: an
				// unbound child may live in a split distribution.
				l.wantPy(from, sub)
				return pyTarget{}
			}
			return l.pyMember(exp, name)
		}
		if parent := l.pyProbe(from, imp.Module); parent == nil || (parent.nsInit && !parent.hasBinding(imp.Name)) {
			l.wantPy(from, sub)
		}
		return pyTarget{}
	}

	return pyTarget{}
}

// pyExport returns what name in the module f is: its own definitions, or
// what an import binds it to, followed into other modules, or what a star
// import brings. A name both defined and imported, or imported twice,
// isn't told. Wants encountered during speculative branches are committed
// only if no branch resolves name.
func (l *libraryLookup) pyExport(from string, f *pyLibFile, name string) pyTarget {
	var wants []string
	t := l.pyExportCollect(from, f, name, 0, &wants)
	if len(t.defs) == 0 && t.module == nil {
		for _, mod := range wants {
			l.wantPy(from, mod)
		}
	}
	return t
}

func (l *libraryLookup) pyExportCollect(from string, f *pyLibFile, name string, depth int, wants *[]string) pyTarget {
	if f == nil || depth > maxPyHops {
		return pyTarget{}
	}

	defs := f.defs[name]
	imp, imported := f.mod.Imported(name)
	switch {
	case len(defs) > 0 && (imported || f.mod.Rebound[name]):
		return pyTarget{}
	case len(defs) > 0:
		return pyTarget{file: f, defs: defs}
	case imported:
		module := f.absolute(imp.Module)
		if module == "" {
			return pyTarget{}
		}
		if imp.Name == "" { // import x.y as name
			if m := l.pyProbe(from, module); m != nil {
				return pyTarget{module: m}
			}
			*wants = append(*wants, module)
			return pyTarget{}
		}
		if m := l.pyProbe(from, module+"."+imp.Name); m != nil {
			return pyTarget{module: m}
		}
		parent := l.pyProbe(from, module)
		if parent == nil {
			*wants = append(*wants, module, module+"."+imp.Name)
			return pyTarget{}
		}
		if parent == f {
			return pyTarget{}
		}
		t := l.pyExportCollect(from, parent, imp.Name, depth+1, wants)
		if len(t.defs) == 0 && t.module == nil && parent.nsInit && !parent.hasBinding(imp.Name) {
			*wants = append(*wants, module+"."+imp.Name)
		}
		return t
	}

	if strings.HasPrefix(name, "_") {
		return pyTarget{}
	}
	for _, s := range f.mod.StarImports {
		mod := f.absolute(s)
		if mod == "" {
			continue
		}
		m := l.pyProbe(from, mod)
		if m == nil {
			*wants = append(*wants, mod)
			continue
		}
		if t := l.pyExportCollect(from, m, name, depth+1, wants); len(t.defs) > 0 || t.module != nil {
			return t
		}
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
// than one version, or at one that can't be told, is left out, and so is one
// the lockfile doesn't take from a package index; one without a sha256 hash
// is listed without one.
func (l *libraryLookup) pyDistributions(from, module string) []string {
	parts := strings.Split(module, ".")
	for _, p := range parts {
		if !pyIdent.MatchString(p) {
			return nil
		}
	}
	var names []string
	for i := len(parts); i > 0; i-- {
		names = append(names, manifest.PinName(strings.Join(parts[:i], "-"), true))
	}

	found := map[string][]string{}
	l.nearestPins(from, true, names, func(_ string, ps manifest.Pins) bool {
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
			installed[manifest.PinName(d.name, true)+"=="+d.version] = true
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
		offIndex := false
		l.nearestPins(from, true, names, func(p string, _ manifest.Pins) bool {
			all = append(all, l.lockHashes[p][k+"=="+vs[0]]...)
			offIndex = offIndex || l.lockOffIndex[p][k+"=="+vs[0]]
			return false
		})
		if offIndex {
			continue
		}
		out = append(out, strings.Join(append([]string{k + "==" + vs[0]}, strongHashes(slices.Compact(slices.Sorted(slices.Values(all))), manifest.PyHash)...), " "))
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
	if dist == nil || env.parsed >= MaxPyFiles {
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
	pkg := strings.HasSuffix(rel, "/__init__.pyi") || strings.HasSuffix(rel, "/__init__.py")
	stub := strings.HasSuffix(rel, ".pyi")
	nsInit := pkg && pyNamespaceInit(root, src, stub)
	var bindings map[string]bool
	if nsInit {
		bindings = pyTopBindings(root, src, stub, true)
	}

	f := &pyLibFile{
		dist: dist, module: module, rel: rel, pkg: pkg, nsInit: nsInit,
		src: src, mod: imports.NewPyModule(), defs: pyBodyDefs(root, src), bindings: bindings,
	}

	for i := 0; i < root.NamedChildCount(); i++ {
		imports.ReadPyImport(f.mod, root.NamedChild(i), lang, src)
	}

	env.files[rel] = f
	return f
}

// pyNamespaceInit reports whether root (a package's __init__) executes,
// at top level (try/if blocks included, never inside functions or
// classes), __path__ = pkgutil.extend_path(__path__, __name__) or
// pkg_resources.declare_namespace(__name__), through an import, an alias
// of one or __import__("pkgutil"). extend_path changes nothing unless its
// result is assigned to __path__, and extends another package with
// another name. A name the module also binds otherwise (an assignment, a
// definition, two different imports) can't be told to be the import at
// the call, so a call through it doesn't count; nor in a module with a
// non-ASCII name, which Python matches under NFKC normalization (ｅｐ is
// ep). stub is whether root is a .pyi file (see pyTopBindings).
func pyNamespaceInit(root *node, src []byte, stub bool) bool {
	lang := pyLanguage()
	mod := imports.NewPyModule()
	var extends, declares []*node
	var walk func(n *node)
	walk = func(n *node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "function_definition", "class_definition", "lambda":
			return
		case "import_statement", "import_from_statement":
			imports.ReadPyImport(mod, n, lang, src)
			return
		case "assignment":
			// a = b = value: any target may be __path__.
			toPath, value := false, n
			for value != nil && value.Type(lang) == "assignment" {
				if left := value.ChildByFieldName("left", lang); left != nil && left.Type(lang) == "identifier" && left.Text(src) == "__path__" {
					toPath = true
				}
				value = value.ChildByFieldName("right", lang)
			}
			if toPath && value != nil && value.Type(lang) == "call" {
				extends = append(extends, value)
			}
		case "call":
			declares = append(declares, n)
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	if len(extends) == 0 && len(declares) == 0 || !pyIdentsASCII(root, src) {
		return false
	}

	assigned := pyTopBindings(root, src, stub, false)
	for _, c := range extends {
		if namespaceCallee(c, mod, assigned, lang, src) == "pkgutil.extend_path" && pyArgs(c, lang, src, "__path__", "__name__") {
			return true
		}
	}
	for _, c := range declares {
		if namespaceCallee(c, mod, assigned, lang, src) == "pkg_resources.declare_namespace" && pyArgs(c, lang, src, "__name__") {
			return true
		}
	}
	return false
}

// pyIdentsASCII reports whether every identifier in root, function and
// class bodies included, is ASCII.
func pyIdentsASCII(root *node, src []byte) bool {
	lang := pyLanguage()
	ok := true
	var walk func(n *node)
	walk = func(n *node) {
		if !ok {
			return
		}
		if n.Type(lang) == "identifier" && !syntax.IsASCII(n.Text(src)) {
			ok = false
			return
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return ok
}

// namespaceCallee returns the module.attribute c, a call, calls through
// imports (f, mod.f, __import__("mod").f): "" when its name isn't one
// imported, or is one assigned, a set of names root also binds otherwise
// (__import__ too, the builtin unless the module binds it).
func namespaceCallee(c *node, mod *imports.PyModule, assigned map[string]bool, lang *gotreesitter.Language, src []byte) string {
	fn := c.ChildByFieldName("function", lang)
	if fn == nil {
		return ""
	}
	switch fn.Type(lang) {
	case "identifier":
		if imp, ok := mod.Imported(fn.Text(src)); ok && imp.Name != "" && !assigned[fn.Text(src)] {
			return imp.Module + "." + imp.Name
		}
	case "attribute":
		obj, attr := fn.ChildByFieldName("object", lang), fn.ChildByFieldName("attribute", lang)
		if obj == nil || attr == nil {
			return ""
		}
		switch obj.Type(lang) {
		case "identifier":
			if imp, ok := mod.Imported(obj.Text(src)); ok && imp.Name == "" && !assigned[obj.Text(src)] {
				return imp.Module + "." + attr.Text(src)
			}
		case "call":
			if assigned["__import__"] {
				return ""
			}
			for local := range mod.Imports {
				if first, _, _ := strings.Cut(local, "."); first == "__import__" { // import __import__.x too
					return ""
				}
			}
			if mod := dunderImportModule(obj, lang, src); mod != "" {
				return mod + "." + attr.Text(src)
			}
		}
	}
	return ""
}

// pyArgs reports whether c, a call, has exactly the positional arguments
// names, each a bare name. Comments between them don't count.
func pyArgs(c *node, lang *gotreesitter.Language, src []byte, names ...string) bool {
	args := c.ChildByFieldName("arguments", lang)
	if args == nil {
		return false
	}
	var got []string
	for i := 0; i < args.NamedChildCount(); i++ {
		a := args.NamedChild(i)
		switch a.Type(lang) {
		case "comment":
		case "identifier":
			got = append(got, a.Text(src))
		default:
			return false
		}
	}
	return slices.Equal(got, names)
}

// dunderImportModule returns the string argument of __import__("mod").
func dunderImportModule(c *node, lang *gotreesitter.Language, src []byte) string {
	fn := c.ChildByFieldName("function", lang)
	args := c.ChildByFieldName("arguments", lang)
	if fn == nil || args == nil || fn.Type(lang) != "identifier" || fn.Text(src) != "__import__" || args.NamedChildCount() < 1 {
		return ""
	}
	arg := args.NamedChild(0)
	if arg.Type(lang) != "string" {
		return ""
	}
	s := arg.Text(src)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		return s[1 : len(s)-1]
	}
	return ""
}

// pyTopBindings returns the names root, a module, binds at top level,
// try/if/with/for blocks and what definitions evaluate there (defaults,
// annotations, bases) included, never inside functions' or classes' bodies:
// assignment, for, with/except … as, match capture and := targets (not a
// comprehension's own variables),
// function and class names (decorated ones too) and, when withImports, names
// imports bind (import a.b binds a). An annotation without a value
// (name: T) binds nothing in a .py file; in a stub (stub, a .pyi file) it
// declares the name.
func pyTopBindings(root *node, src []byte, stub, withImports bool) map[string]bool {
	lang := pyLanguage()
	out := map[string]bool{}
	var addTarget func(n *node)
	addTarget = func(n *node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		case "identifier":
			out[n.Text(src)] = true
		case "pattern_list", "tuple_pattern", "list_pattern", "list_splat_pattern",
			"as_pattern_target", "tuple", "list", "parenthesized_expression", "list_splat":
			for i := 0; i < n.NamedChildCount(); i++ {
				addTarget(n.NamedChild(i))
			}
		}
	}
	// addCaptures records the names n, a match pattern, captures: a bare
	// name (case x, Point(x=px)), *rest, **rest, and case … as x; not a
	// class (Point(…)), a value (Color.RED), a keyword or _. parent is
	// n's parent's type.
	var addCaptures func(n *node, parent string)
	addCaptures = func(n *node, parent string) {
		capture := func(id *node) {
			if id.Type(lang) == "identifier" && id.Text(src) != "_" {
				out[id.Text(src)] = true
			}
		}
		t := n.Type(lang)
		switch t {
		case "as_pattern", "splat_pattern":
			for i := 0; i < n.NamedChildCount(); i++ {
				capture(n.NamedChild(i))
			}
		case "dotted_name":
			if n.NamedChildCount() == 1 && (parent == "case_pattern" || parent == "keyword_pattern") {
				capture(n.NamedChild(0))
			}
			return
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			addCaptures(n.NamedChild(i), t)
		}
	}
	var walk func(n *node)
	walk = func(n *node) {
		if n == nil {
			return
		}
		switch n.Type(lang) {
		// A definition's defaults, annotations and bases run in the
		// module, its body doesn't.
		case "function_definition", "class_definition":
			if name := n.ChildByFieldName("name", lang); name != nil {
				out[name.Text(src)] = true
			}
			walk(n.ChildByFieldName("parameters", lang))
			walk(n.ChildByFieldName("return_type", lang))
			walk(n.ChildByFieldName("superclasses", lang))
			return
		case "lambda":
			walk(n.ChildByFieldName("parameters", lang))
			return
		case "import_statement", "import_from_statement":
			if withImports {
				// import a.b binds a.
				bind := func(local string, _ imports.PyImport) {
					first, _, _ := strings.Cut(local, ".")
					out[first] = true
				}
				imports.PyImports(n, lang, src, bind, func(string) {})
			}
			return
		case "for_statement":
			addTarget(n.ChildByFieldName("left", lang))
		case "as_pattern": // with … as x, except … as x
			addTarget(n.ChildByFieldName("alias", lang))
		case "case_pattern":
			addCaptures(n, "")
			return
		case "named_expression": // in a comprehension too (PEP 572)
			addTarget(n.ChildByFieldName("name", lang))
		case "assignment", "augmented_assignment":
			r := n.ChildByFieldName("right", lang)
			if r != nil || stub {
				addTarget(n.ChildByFieldName("left", lang))
			}
			walk(n.ChildByFieldName("left", lang)) // a[(b := c)] = d
			walk(r)                                // a = b = c, a = (b := c)
			return
		case "type_alias_statement":
			if n.NamedChildCount() > 0 {
				addTarget(n.NamedChild(0))
			}
			return
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			walk(n.NamedChild(i))
		}
	}
	walk(root)
	return out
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
func (l *libraryLookup) pyDefPiece(t pyTarget, name string) (piece.Piece, bool, bool) {
	if len(t.defs) == 0 {
		return piece.Piece{}, false, false
	}
	defs := pyOverloads(t.defs, t.file.src)
	if len(defs) == 0 {
		return piece.Piece{}, false, false
	}

	lang := pyLanguage()
	withDoc := !l.pkgChanged(manifest.PinName(t.file.dist.name, true))
	isType := false
	var lines []string
	start, end := 0, 0
	for _, s := range defs {
		if longPyIdent(s, t.file.src) {
			return piece.Piece{}, false, false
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
			return piece.Piece{}, false, false
		}
		if start == 0 {
			start = from
		}
		end = to
		lines = append(lines, ls...)
	}

	if piece.TooLong(lines) {
		return piece.Piece{}, false, false
	}
	limit := MaxPieceLines
	if isType {
		limit = MaxTypeLines
	}
	if len(lines) > limit {
		lines = lines[:limit]
	}

	dist := t.file.dist
	label := "declaration of " + name + " in " + dist.name + " " + dist.version
	if !withDoc {
		label += "; docstring left out: this change adds or re-pins the package"
	}

	return piece.Piece{Path: dist.name + "@" + dist.version + "/" + t.file.rel, Start: start, End: max(end, start), Label: label, Lines: lines}, isType, true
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
// @typing.overload: by its own decorators, not those of a function nested
// in its body.
func pyOverload(s *node, src []byte) bool {
	lang := pyLanguage()
	if s.Type(lang) != "decorated_definition" {
		return false
	}

	for i := 0; i < s.NamedChildCount(); i++ {
		d := s.NamedChild(i)
		if d.Type(lang) != "decorator" {
			continue
		}

		// Its expression, without a comment after it.
		for j := 0; j < d.NamedChildCount(); j++ {
			e := d.NamedChild(j)
			if e.Type(lang) == "comment" {
				continue
			}

			if t := e.Text(src); t == "overload" || strings.HasSuffix(t, ".overload") {
				return true
			}

			break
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
		for _, c := range syntax.Descendants(s, lang, "comment") {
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

// longPyIdent reports whether n holds an identifier longer than MaxIdent
// outside its body, which isn't shown.
func longPyIdent(n *node, src []byte) bool {
	// Not in the body, which isn't shown: its docstring is a string.
	var bodyFrom, bodyTo uint32
	if body := pyDefinition(n).ChildByFieldName("body", pyLanguage()); body != nil {
		bodyFrom, bodyTo = body.StartByte(), body.EndByte()
	}
	for _, id := range syntax.Descendants(n, pyLanguage(), "identifier") {
		if id.StartByte() >= bodyFrom && id.EndByte() <= bodyTo && bodyTo > 0 {
			continue
		}
		if len(id.Text(src)) > MaxIdent {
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
// Python environment v, or "" when none exists, metadata disagrees with
// the available directories, or multiple exist and the active Python
// version/ABI can't be told with certainty. When confined is true (the
// repository's .venv), v must not be a symlink and the chosen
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
	var unresolved []string
	sawUnix := false
	add := func(m, pyDir string) {
		real, err := filepath.EvalSymlinks(m)
		if err != nil {
			unresolved = append(unresolved, pyDir)
			return
		}
		if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
			unresolved = append(unresolved, pyDir)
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

	// Enumerate lib/python3.* before descending into site-packages so a
	// dangling python3.* directory link is still recorded as unresolved,
	// while a real directory without site-packages is ignored.
	libDir := filepath.Join(v, "lib")
	if entries, err := os.ReadDir(libDir); err == nil {
		for _, e := range entries {
			pyDir := e.Name()
			if !strings.HasPrefix(pyDir, "python3.") {
				continue
			}
			pyPath := filepath.Join(libDir, pyDir)
			fi, err := os.Stat(pyPath)
			if err != nil {
				sawUnix = true
				unresolved = append(unresolved, pyDir)
				continue
			}
			if !fi.IsDir() {
				continue
			}
			site := filepath.Join(pyPath, "site-packages")
			if _, err := os.Lstat(site); err == nil {
				sawUnix = true
				add(site, pyDir)
			}
		}
	} else if _, lerr := os.Lstat(libDir); lerr == nil {
		unresolved = append(unresolved, "")
	}

	winLib := filepath.Join(v, "Lib")
	if fi, err := os.Stat(winLib); err == nil && fi.IsDir() {
		site := filepath.Join(winLib, "site-packages")
		if _, err := os.Lstat(site); err == nil {
			add(site, "")
		}
	} else if _, lerr := os.Lstat(winLib); lerr == nil {
		unresolved = append(unresolved, "")
	}

	if len(cands) == 0 {
		return ""
	}
	// Always consult environment metadata even when only one resolved
	// candidate remains, so a dangling active symlink or conflicting
	// metadata can't silently validate a stale directory.
	tag, ok := pyEnvTag(v, confined)
	if !ok {
		return ""
	}

	var chosen cand
	switch {
	case tag.minor != "":
		if len(cands) == 1 && len(cands[0].pyDirs) == 0 && !sawUnix {
			// Windows-only Lib/site-packages layout (versionless path).
			if len(unresolved) > 0 {
				return ""
			}
			chosen = cands[0]
		} else {
			if slices.ContainsFunc(unresolved, tag.matches) {
				return ""
			}
			var picked []cand
			for _, c := range cands {
				if slices.ContainsFunc(c.pyDirs, tag.matches) {
					picked = append(picked, c)
				}
			}
			if len(picked) != 1 {
				return ""
			}
			chosen = picked[0]
		}
	case len(cands) == 1 && len(unresolved) == 0:
		chosen = cands[0]
	default:
		return ""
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

// pyTag records what environment metadata establishes about the active
// Python interpreter: minor is "3.12", "3.13", etc.; abi is "" when only
// the minor version was observed (version/version_info, conda-meta),
// "std" for a standard binary name (python3.13), or "t" for a
// free-threaded binary name (python3.13t).
type pyTag struct {
	minor string
	abi   string
}

func (t pyTag) matches(pyDir string) bool {
	if t.minor == "" {
		return false
	}
	switch t.abi {
	case "std":
		return pyDir == "python"+t.minor
	case "t":
		return pyDir == "python"+t.minor+"t"
	default:
		return pyDir == "python"+t.minor || pyDir == "python"+t.minor+"t"
	}
}

var (
	pyMinorVersion = regexp.MustCompile(`^(3\.[0-9]+)(?:\.|a|b|rc|$)`)
	pyBinName      = regexp.MustCompile(`^python(3\.[0-9]+)(t)?$`)
	pyCondaMeta    = regexp.MustCompile(`^python-(3\.[0-9]+)\..*\.json$`)
)

func parsePyBinName(base string) (pyTag, bool) {
	m := pyBinName.FindStringSubmatch(base)
	if m == nil {
		return pyTag{}, false
	}
	abi := "std"
	if m[2] == "t" {
		abi = "t"
	}
	return pyTag{minor: m[1], abi: abi}, true
}

// pyEnvTag returns the active interpreter's version/ABI tag from
// non-executed environment metadata (pyvenv.cfg, bin/python* symlinks,
// conda-meta); ok is false when clues disagree.
func pyEnvTag(v string, confined bool) (pyTag, bool) {
	cfgTag, ok := pyvenvCfgTag(v)
	if !ok {
		return pyTag{}, false
	}
	binTag, ok := pyBinSymlinkTag(v, confined)
	if !ok {
		return pyTag{}, false
	}
	condaTag, ok := pyCondaMetaTag(v, confined)
	if !ok {
		return pyTag{}, false
	}
	tag, ok := mergePyTags(cfgTag, binTag)
	if !ok {
		return pyTag{}, false
	}
	return mergePyTags(tag, condaTag)
}

func mergePyTags(a, b pyTag) (pyTag, bool) {
	switch {
	case a.minor == "":
		return b, true
	case b.minor == "":
		return a, true
	case a.minor != b.minor:
		return pyTag{}, false
	case a.abi == "":
		return b, true
	case b.abi == "":
		return a, true
	case a.abi == b.abi:
		return a, true
	default:
		return pyTag{}, false
	}
}

// mergeChainTag merges successive versioned hops along a single symlink
// chain (e.g. python3 -> python3.13 -> python3.13t), allowing a later hop
// to refine a standard alias to free-threaded ("t") while rejecting minor
// changes or dropping "t".
func mergeChainTag(prev, next pyTag) (pyTag, bool) {
	if prev.minor == "" {
		return next, true
	}
	if prev.minor != next.minor {
		return pyTag{}, false
	}
	if prev.abi == "t" && next.abi == "std" {
		return pyTag{}, false
	}
	return next, true
}

// pyvenvCfgTag reads version, version_info and executable from
// v/pyvenv.cfg.
func pyvenvCfgTag(v string) (pyTag, bool) {
	src, ok := readInside(v, filepath.Join(v, "pyvenv.cfg"))
	if !ok {
		return pyTag{}, true
	}
	var tag pyTag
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
			tag, merged = mergePyTags(tag, pyTag{minor: m[1]})
			if !merged {
				return pyTag{}, false
			}
		case "executable":
			hop, ok := parsePyBinName(filepath.Base(strings.TrimSpace(val)))
			if !ok {
				continue
			}
			var merged bool
			tag, merged = mergePyTags(tag, hop)
			if !merged {
				return pyTag{}, false
			}
		}
	}
	return tag, true
}

// pyBinSymlinkTag inspects v/bin/python3 and v/bin/python symlink chains
// via Readlink (never executing them or reading outside v/bin), following
// all local in-directory links (relative or absolute) so chains like
// python3 -> python3.13 -> python3.13t keep the final ABI.
func pyBinSymlinkTag(v string, confined bool) (pyTag, bool) {
	binDir := filepath.Clean(filepath.Join(v, "bin"))
	var realBin string
	if confined {
		var ok bool
		realBin, ok = insideDir(v, binDir)
		if !ok {
			return pyTag{}, true
		}
	} else {
		realBin, _ = filepath.EvalSymlinks(binDir)
	}
	// inBin reports whether p, a link target not cleaned, is in bin. Its
	// directory is resolved as the filesystem does, not cleaned: alias/..
	// is alias's target's parent.
	inBin := func(p string) bool {
		i := strings.LastIndexByte(p, filepath.Separator)
		if i < 0 {
			return false
		}
		dir := p[:i]
		if dir == binDir || (realBin != "" && dir == realBin) {
			return true
		}
		if r, err := filepath.EvalSymlinks(dir); err == nil && realBin != "" && r == realBin {
			return true
		}
		return false
	}
	var tag pyTag
	for _, name := range []string{"python3", "python"} {
		cur := filepath.Join(binDir, name)
		seen := map[string]bool{filepath.Base(cur): true}
		var chainTag pyTag
		for range 8 {
			target, err := os.Readlink(cur)
			if err != nil {
				break
			}
			if hop, ok := parsePyBinName(filepath.Base(target)); ok {
				var merged bool
				chainTag, merged = mergeChainTag(chainTag, hop)
				if !merged {
					return pyTag{}, false
				}
			}
			next := target
			if !filepath.IsAbs(target) {
				next = binDir + string(filepath.Separator) + target
			}
			if !inBin(next) {
				break
			}
			base := filepath.Base(next)
			if base == "." || base == ".." || seen[base] {
				break
			}
			seen[base] = true
			cur = filepath.Join(binDir, base)
		}
		var merged bool
		tag, merged = mergePyTags(tag, chainTag)
		if !merged {
			return pyTag{}, false
		}
	}
	return tag, true
}

// pyCondaMetaTag reads v/conda-meta/python-3.*.json filenames.
func pyCondaMetaTag(v string, confined bool) (pyTag, bool) {
	metaDir := filepath.Join(v, "conda-meta")
	if confined {
		if _, ok := insideDir(v, metaDir); !ok {
			return pyTag{}, true
		}
	}
	entries, err := os.ReadDir(metaDir)
	if err != nil {
		return pyTag{}, true
	}
	var tag pyTag
	for _, e := range entries {
		if m := pyCondaMeta.FindStringSubmatch(e.Name()); m != nil {
			var merged bool
			tag, merged = mergePyTags(tag, pyTag{minor: m[1]})
			if !merged {
				return pyTag{}, false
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
