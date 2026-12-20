package enclosing

import (
	"path"
	"strings"

	"github.com/odvcencio/gotreesitter"
	"golang.org/x/text/unicode/norm"
)

// Python module resolution: a name a file imports is looked up in the
// module it is imported from, through relative imports, packages'
// __init__.py re-exports and star imports, instead of by grep. That finds
// the right class among several of the same name (a model, a schema and a
// report row all called Project), and one imported under an alias.

// pyImport is a name a Python file imports: from module import name, or,
// with no name, the module itself (import a.b as m). Relative modules keep
// their leading dots.
type pyImport struct{ module, name string }

// pyModule is what a Python file imports.
type pyModule struct {
	imports map[string]pyImport // by local name
	// rebound are the local names more than one import binds to different
	// things, such as a function's own import or a try/except ImportError
	// fallback. Which one a use means depends on scope and control flow,
	// so they are left to the lookup by name.
	rebound map[string]bool
	// starImports are the modules of from m import *.
	starImports []string
	// values are the identifiers used as values, by line: not attribute
	// names (Project in models.Project) or keyword argument names.
	values map[int][]string
}

func newPyModule() *pyModule {
	return &pyModule{imports: map[string]pyImport{}, rebound: map[string]bool{}, values: map[int][]string{}}
}

// bind records that an import binds local to imp.
func (m *pyModule) bind(local string, imp pyImport) {
	if prev, ok := m.imports[local]; ok && prev != imp {
		m.rebound[local] = true
	}
	m.imports[local] = imp
}

// imported returns what local is imported as, unless more than one import
// binds it.
func (m *pyModule) imported(local string) (pyImport, bool) {
	imp, ok := m.imports[local]
	return imp, ok && !m.rebound[local]
}

// isPyValue reports whether n, an identifier, is used as a value: not the
// attribute of x.attr or the name of a keyword argument.
func isPyValue(n *node, lang *gotreesitter.Language) bool {
	p := n.Parent()
	if p == nil {
		return true
	}
	var field string
	switch p.Type(lang) {
	case "attribute":
		field = "attribute"
	case "keyword_argument":
		field = "name"
	default:
		return true
	}
	f := p.ChildByFieldName(field, lang)
	return f == nil || f.StartByte() != n.StartByte()
}

// readPyImport records n, an import statement, in m. Imports anywhere in
// the file count, such as those under if TYPE_CHECKING: or in a function;
// a name two of them bind differently is marked rebound. A function's
// import also binds the name in that function (readPyBindings), which a
// call there resolves through first.
func readPyImport(m *pyModule, n *node, lang *gotreesitter.Language, src []byte) {
	pyImports(n, lang, src, m.bind, func(module string) { m.starImports = append(m.starImports, module) })
}

// pyImports calls bind for each local name n, a Python import statement,
// binds, and star for the module of a star import. import a.b binds a.b:
// a.b.f() is qualified by it.
func pyImports(n *node, lang *gotreesitter.Language, src []byte, bind func(local string, imp pyImport), star func(module string)) {
	t := n.Type(lang)
	if t != "import_statement" && t != "import_from_statement" {
		return
	}
	module := ""
	if t == "import_from_statement" {
		mod := n.ChildByFieldName("module_name", lang)
		if mod == nil {
			return
		}
		module = mod.Text(src)
	}
	for i := 0; i < n.ChildCount(); i++ {
		c := n.Child(i)
		switch {
		case c.Type(lang) == "wildcard_import":
			star(module)
		case n.FieldNameForChild(i, lang) != "name":
		case c.Type(lang) == "aliased_import":
			name, alias := c.ChildByFieldName("name", lang), c.ChildByFieldName("alias", lang)
			if name == nil || alias == nil {
				continue
			}
			if t == "import_statement" {
				bind(alias.Text(src), pyImport{module: name.Text(src)})
			} else {
				bind(alias.Text(src), pyImport{module, name.Text(src)})
			}
		case t == "import_statement":
			bind(c.Text(src), pyImport{module: c.Text(src)})
		default:
			bind(c.Text(src), pyImport{module, c.Text(src)})
		}
	}
}

// resolvePyImport looks c up through from's imports: a name it imports, a
// name in a module it imports, or, if neither, a declaration in from
// itself or a module it star-imports. local, if not nil, is the import
// that alone binds c's name, or its qualifier, in the function around c:
// it is looked up instead. It returns nil when it can't tell, for
// name-based lookup.
func (r *related) resolvePyImport(c call, from *parsedFile, local *pyImport) []decl {
	if c.qualifier != "" {
		imp, ok := from.py.imported(c.qualifier)
		if local != nil {
			imp, ok = *local, true
		}
		if !ok {
			return nil
		}
		mod := r.pyImportedModule(from.path, imp)
		if mod == "" {
			return nil
		}
		return r.findPyExport(mod, c.name, c.kind, map[string]bool{})
	}
	if local != nil {
		if local.name == "" {
			return nil // a module, called
		}
		mod := r.resolvePyModule(from.path, local.module)
		if mod == "" {
			return nil
		}
		return r.findPyExport(mod, local.name, c.kind, map[string]bool{})
	}
	return r.findPyExport(from.path, c.name, c.kind, map[string]bool{})
}

// pyImportAt returns what name is imported as at p: the import of the
// function around p if it alone binds name there, else the file's, unless
// a function there binds name otherwise (a parameter, a local, two
// imports).
func (f *parsedFile) pyImportAt(name string, p pos) (pyImport, bool) {
	b, n := f.nearest(name, p)
	switch {
	case n == 0, n == 1 && b.pyDotted:
		return f.py.imported(name)
	case n == 1 && b.pyImported != nil:
		return *b.pyImported, true
	}
	return pyImport{}, false
}

// pyLocal returns how the function around c binds the name c is looked
// up by (its qualifier's first name, if it has one): local is the import
// that alone binds it there, and shadowed reports any other binding (a
// parameter, a local, the name bound twice), which no import tells.
// A qualifier going on past the import (a.b.f()) names a module below
// it. Neither: the file's imports decide, as they do outside functions.
func (f *parsedFile) pyLocal(c call) (local *pyImport, shadowed bool) {
	name, rest, dotted := c.name, "", false
	if c.qualifier != "" {
		name, rest, dotted = strings.Cut(c.qualifier, ".")
	}
	b, n := f.nearest(name, pos{c.line, c.col})
	switch {
	case n == 0, n == 1 && b.pyDotted:
		return nil, false
	case n == 1 && b.pyImported != nil && dotted:
		// a.b.f() after from pkg import a: module pkg.a.b.
		return &pyImport{module: pyModuleName(*b.pyImported) + "." + rest}, false
	case n == 1 && b.pyImported != nil:
		return b.pyImported, false
	}
	return nil, true
}

// pyModuleName returns the module imp names, were it a module: m for
// import m, m.a for from m import a, ..a for from .. import a.
func pyModuleName(imp pyImport) string {
	switch {
	case imp.name == "":
		return imp.module
	case strings.HasSuffix(imp.module, "."):
		return imp.module + imp.name
	}
	return imp.module + "." + imp.name
}

// importedClasses returns the classes line of f names as values, such as
// User in db.get(User, user_id) or select(User): names f imports from a
// module in the repository that declares a class of that name. Only
// imports are followed, so no name is searched for.
func (r *related) importedClasses(f *parsedFile, line int) []ref {
	if f.py == nil {
		return nil
	}
	var out []ref
	for _, id := range f.py.values[line] {
		if imp, ok := f.py.imported(id); !ok || imp.name == "" {
			continue
		}
		c := call{name: id, kind: refType}
		if _, ok := r.resolveImport(c, f); ok {
			out = append(out, ref{c, f})
		}
	}
	return out
}

// pyImportedModule returns the file of the module imp binds: import a.b as
// m, or from a import b where b is a submodule.
func (r *related) pyImportedModule(from string, imp pyImport) string {
	return r.resolvePyModule(from, pyModuleName(imp)) // from .. import models: ..models
}

// findPyExport finds the declaration named name in module p: declared
// there, imported there (an __init__.py re-exporting its submodules'
// names), or star-imported.
func (r *related) findPyExport(p, name string, k refKind, seen map[string]bool) []decl {
	if seen[p+"\x00"+name] || len(seen) > maxExportDepth {
		return nil
	}
	seen[p+"\x00"+name] = true
	f := r.file(p, false)
	if f == nil || f.py == nil {
		return nil
	}
	if ds := exported(f, name, k); len(ds) > 0 {
		return ds
	}
	if f.py.rebound[name] {
		return nil
	}
	if imp, ok := f.py.imports[name]; ok {
		if imp.name == "" {
			return nil // a module
		}
		if mod := r.resolvePyModule(p, imp.module); mod != "" {
			return r.findPyExport(mod, imp.name, k, seen)
		}
		return nil
	}
	for _, m := range f.py.starImports {
		if mod := r.resolvePyModule(p, m); mod != "" {
			if ds := r.findPyExport(mod, name, k, seen); len(ds) > 0 {
				return ds
			}
		}
	}
	return nil
}

// resolvePyModule returns the repository file of the module an import in
// the file from names, or "".
func (r *related) resolvePyModule(from, module string) string {
	key := "py\x00" + path.Dir(from) + "\x00" + module
	if p, ok := r.modulePaths[key]; ok {
		return p
	}
	p := ""
	top, _, _ := strings.Cut(module, ".")
	for _, b := range pyModuleBases(from, module) {
		// An absolute import's top package must be there too: one check
		// rules out a whole root for a package from outside the
		// repository, such as sqlalchemy.orm.
		if top != "" && r.pyModuleFile(strings.TrimSuffix(b, strings.ReplaceAll(strings.TrimPrefix(module, top), ".", "/"))) == "" {
			continue
		}
		if p = r.pyModuleFile(b); p != "" {
			break
		}
	}
	r.modulePaths[key] = p
	return p
}

// pyModuleFile returns the file a module path without its extension
// names: a module, or a package's __init__.py.
func (r *related) pyModuleFile(base string) string {
	for _, c := range []string{base + ".py", base + "/__init__.py"} {
		if r.file(c, false) != nil {
			return c
		}
	}
	return ""
}

// pyModuleBases returns the paths, without extensions, the module an
// import in the file from names may be at. A relative module is under
// from's package. An absolute one is searched for from from's directory
// up to the repository root, and in a src directory at each level, the
// nearest first: that finds a src layout, a package in a monorepo's
// subdirectory (server/polar) and the repository root without reading
// any configuration.
func pyModuleBases(from, module string) []string {
	dir := path.Dir(from)
	rest := strings.TrimLeft(module, ".")
	rel := strings.ReplaceAll(rest, ".", "/")
	if dots := len(module) - len(rest); dots > 0 {
		for range dots - 1 {
			if dir == "." {
				return nil
			}
			dir = path.Dir(dir)
		}
		return []string{path.Join(dir, rel)}
	}
	var out []string
	seen := map[string]bool{}
	for d := dir; ; d = path.Dir(d) {
		for _, b := range []string{path.Join(d, rel), path.Join(d, "src", rel)} {
			if !seen[b] {
				seen[b] = true
				out = append(out, b)
			}
		}
		if d == "." || d == "/" {
			break
		}
	}
	return out
}

// pyOutsideModule returns the module an import binds c's name, or its
// qualifier's first name, to, when that module isn't found in the
// repository: a library's, or one under a root resolvePyModule doesn't
// search. Only a declaration under that module's path can be c then.
func (r *related) pyOutsideModule(c call, from *parsedFile) (string, bool) {
	if from.py == nil {
		return "", false
	}
	name := c.name
	if c.qualifier != "" {
		name, _, _ = strings.Cut(c.qualifier, ".")
	}
	imp, ok := from.py.imported(name)
	if c.line > 0 {
		imp, ok = from.pyImportAt(name, pos{c.line, c.col})
	}
	switch {
	case !ok, strings.HasPrefix(imp.module, "."), c.qualifier == "" && imp.name == "":
		return "", false // not imported, relative, or a module called
	case r.resolvePyModule(from.path, imp.module) != "":
		return "", false // resolveImport follows it
	}
	return imp.module, true
}

// underPyModule reports whether the file p may hold module, or be below
// it: some directory of p's, or p itself, is the module's path.
func underPyModule(p, module string) bool {
	m := "/" + strings.ReplaceAll(module, ".", "/")
	return strings.Contains("/"+p, m+"/") || strings.HasSuffix("/"+p, m+".py")
}

// pySpelling returns the name the identifier n is to Python, NFKC
// normalized (ﬁle is file), and whether that is a keyword; see respell.
func pySpelling(n *node, lang *gotreesitter.Language, src []byte) (name string, keyword, ok bool) {
	if n.Type(lang) != "identifier" {
		return "", false, false
	}
	text := n.Text(src)
	if isASCII(text) {
		return "", false, false
	}
	name, ok = pyNFKC(text)
	if !ok {
		return "", false, false
	}
	return name, pyKeywords[name], true
}

// pyNFKC returns s NFKC normalized as Python does, which, unlike Go, puts
// no U+034F in a run of over 30 combining marks (the stream-safe form).
// Without the U+034F Go put in, Go's form is Python's when each such run
// is, decomposed, of one combining class, which Python's reordering
// leaves as it is; it reports false when one isn't, or s holds a U+034F
// of its own. The run is checked before composition, which can take a
// mark of it into the character before (a and ́ are á).
func pyNFKC(s string) (string, bool) {
	name := norm.NFKC.String(s)
	if !strings.Contains(name, "\u034f") {
		return name, true
	}
	if strings.Contains(s, "\u034f") {
		return "", false
	}
	split, mixed := false, false
	var class uint8
	for _, r := range norm.NFKD.String(s) + "x" {
		c := norm.NFC.PropertiesString(string(r)).CCC()
		switch {
		case r == '\u034f':
			split = true
		case c == 0:
			if split && mixed {
				return "", false
			}
			split, mixed, class = false, false, 0
		case class == 0:
			class = c
		default:
			mixed = mixed || c != class
		}
	}
	return strings.ReplaceAll(name, "\u034f", ""), true
}

// pyKeywords are Python's keywords and soft keywords.
var pyKeywords = set("False", "None", "True", "and", "as", "assert", "async", "await", "break", "class", "continue",
	"def", "del", "elif", "else", "except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda",
	"nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield", "match", "case", "type", "_")
