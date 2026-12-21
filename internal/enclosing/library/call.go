package library

// Call is a call on a changed line of a function from outside the
// repository: one an import of a package binds, or a method of a value
// whose type is a package's. Related shows nothing for these.
type Call struct {
	Path string
	Line int
	// Call is the call as written, qualifier included (klog.NewContext,
	// mu.RLock).
	Call string
	// Lang is "go", "ts", "python" or "rust".
	Lang string
	// Package is what the import names: a Go import path, a TypeScript
	// module specifier, a Python module. Empty for a method whose
	// receiver is known to be outside the repository, but not whose.
	Package string
	// Method reports a method of a value of the package's type, not a
	// function the import binds.
	Method bool
	// Type is the name of that type in Package (Logger for a klog.Logger
	// receiver), when the receiver has one type: "" otherwise.
	Type string
	// RustPath is the resolved module/item path inside Package (without
	// the leading crate identifier), used by rsdocs.go.
	RustPath string
	// RustStructLit reports a Rust struct_expression call site.
	RustStructLit bool
	// Imports are what the calling file's imports bind, file-wide, the
	// names a TypeScript or Python call is looked up by: each dotted
	// prefix of Call, and Type. A name no import binds, or (Python) two
	// bind differently, isn't there.
	Imports map[string]Import
}

// Import is what an import binds a name to: Module is a Python
// module or a TypeScript module specifier, and Name what it imports from
// it: "" for Python's import a.b, "*" for a TypeScript namespace import,
// "default" for a default one.
type Import struct{ Module, Name string }

// imported returns what the calling file's imports bind name to, one of
// the names c is looked up by (see Imports).
func (c Call) imported(name string) (Import, bool) {
	imp, ok := c.Imports[name]
	return imp, ok
}
