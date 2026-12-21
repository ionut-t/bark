package imports

import "github.com/odvcencio/gotreesitter"

// PyImport is a name a Python file imports: from module import name, or,
// with no name, the module itself (import a.b as m). Relative modules keep
// their leading dots.
type PyImport struct{ Module, Name string }

// PyModule is what a Python file imports.
type PyModule struct {
	Imports map[string]PyImport // by local name
	// Rebound are the local names more than one import binds to different
	// things, such as a function's own import or a try/except ImportError
	// fallback. Which one a use means depends on scope and control flow,
	// so they are left to the lookup by name.
	Rebound map[string]bool
	// StarImports are the modules of from m import *.
	StarImports []string
	// Values are the identifiers used as values, by line: not attribute
	// names (Project in models.Project) or keyword argument names.
	Values map[int][]string
}

// Bind records that an import binds local to imp.
func (m *PyModule) Bind(local string, imp PyImport) {
	if prev, ok := m.Imports[local]; ok && prev != imp {
		m.Rebound[local] = true
	}
	m.Imports[local] = imp
}

// Imported returns what local is imported as, unless more than one import
// binds it.
func (m *PyModule) Imported(local string) (PyImport, bool) {
	imp, ok := m.Imports[local]
	return imp, ok && !m.Rebound[local]
}

func NewPyModule() *PyModule {
	return &PyModule{Imports: map[string]PyImport{}, Rebound: map[string]bool{}, Values: map[int][]string{}}
}

// ReadPyImport records n, an import statement, in m. Imports anywhere in
// the file count, such as those under if TYPE_CHECKING: or in a function;
// a name two of them bind differently is marked rebound. A function's
// import also binds the name in that function (readPyBindings), which a
// call there resolves through first.
func ReadPyImport(m *PyModule, n *node, lang *gotreesitter.Language, src []byte) {
	PyImports(n, lang, src, m.Bind, func(module string) { m.StarImports = append(m.StarImports, module) })
}

// PyImports calls bind for each local name n, a Python import statement,
// binds, and star for the module of a star import. import a.b binds a.b:
// a.b.f() is qualified by it.
func PyImports(n *node, lang *gotreesitter.Language, src []byte, bind func(local string, imp PyImport), star func(module string)) {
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
				bind(alias.Text(src), PyImport{Module: name.Text(src)})
			} else {
				bind(alias.Text(src), PyImport{module, name.Text(src)})
			}
		case t == "import_statement":
			bind(c.Text(src), PyImport{Module: c.Text(src)})
		default:
			bind(c.Text(src), PyImport{module, c.Text(src)})
		}
	}
}
