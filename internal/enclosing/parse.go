package enclosing

import (
	"bytes"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// substitutions are the code inside a string: an f-string's {value} and
// a format specifier's nested {width}, a template's ${value}.
var substitutions = sets.Of("interpolation", "format_expression", "template_substitution")

// varBlocks are the TypeScript nodes a var declared in them outlives: it
// belongs to the function, namespace, static block or module around them.
var varBlocks = sets.Of("statement_block", "if_statement", "else_clause", "for_statement", "for_in_statement",
	"while_statement", "do_statement", "try_statement", "catch_clause", "finally_clause", "switch_statement",
	"switch_body", "switch_case", "switch_default", "labeled_statement", "with_statement")

// spec describes what Related looks for in one language.
type spec struct {
	// family groups languages that share a grammar's node types (see
	// types.go).
	family string
	// globs are the files a name is searched in.
	globs []string
	// decls maps a declaration node type to how to read it.
	decls map[string]declKind
	// calls maps a node that uses a function or type to the field holding
	// what it uses.
	calls map[string]string
	// builtins are names never looked up.
	builtins map[string]bool
	// signatures are the nodes that declare a method without a body (an
	// interface or trait method); their lines look like calls but aren't.
	signatures map[string]bool
}

type declKind struct {
	callable bool
	// isType is a type declaration: a class, interface, struct or alias.
	isType bool
	// outer, if set, is a parent node type that should be shown instead
	// (Go's "type" keyword, a JavaScript const declaration).
	outer string
}

// nameFields are the fields that hold the name in a qualified reference
// (pkg.Func, obj.method, mod::func), and qualifierFields what comes before
// it.
var (
	nameFields      = []string{"field", "property", "attribute", "name"}
	qualifierFields = []string{"operand", "object", "package", "path", "value"}
)

var jsSpec = spec{
	family: famJS,
	globs:  []string{"*.ts", "*.tsx", "*.js", "*.jsx", "*.mjs", "*.cjs"},
	decls: map[string]declKind{
		"function_declaration": {callable: true},
		"method_definition":    {callable: true},
		"variable_declarator":  {callable: true, outer: "lexical_declaration"},
		// Functions as members of a top-level object (an API client) and
		// as class fields (NgRx updaters and effects, arrow functions).
		"pair":                       {callable: true},
		"public_field_definition":    {callable: true},
		"field_definition":           {callable: true}, // JavaScript's grammar
		"class_declaration":          {isType: true},
		"abstract_class_declaration": {isType: true},
		"interface_declaration":      {isType: true},
		"type_alias_declaration":     {isType: true},
		"enum_declaration":           {isType: true},
	},
	// A JSX element renders a component: <Badge />, <UI.Panel>.
	calls: map[string]string{
		"call_expression": "function", "new_expression": "constructor",
		"jsx_opening_element": "name", "jsx_self_closing_element": "name",
	},
	signatures: sets.Of("method_signature", "abstract_method_signature"),
	builtins: sets.Of("require", "log", "push", "map", "filter", "then", "catch", "toString", "parseInt", "String", "Number", "Error", "Promise", "Array", "Object", "Map", "Set",
		// Types from the language, the DOM, RxJS and Angular.
		"Record", "Partial", "Required", "Readonly", "ReadonlyArray", "Pick", "Omit", "Exclude", "Extract", "NonNullable",
		"ReturnType", "Parameters", "InstanceType", "Awaited", "PromiseLike", "Iterable", "AsyncIterable", "Date", "RegExp",
		"Function", "Symbol", "Uint8Array", "WeakMap", "WeakSet", "HTMLElement", "Element", "Event", "Window", "Document",
		"Observable", "Subject", "BehaviorSubject", "ReplaySubject", "Subscription", "EventEmitter",
		"Signal", "WritableSignal", "InputSignal", "ModelSignal", "OutputEmitterRef", "ElementRef", "TemplateRef", "Injectable", "Component", "Input", "Output", "inject", "input", "output", "signal", "computed", "effect"),
}

var specs = map[string]spec{
	"go": {
		family: famGo,
		globs:  []string{"*.go"},
		decls: map[string]declKind{
			"function_declaration": {callable: true},
			"method_declaration":   {callable: true},
			"type_spec":            {isType: true, outer: "type_declaration"},
			"type_alias":           {isType: true, outer: "type_declaration"},
		},
		calls:      map[string]string{"call_expression": "function", "composite_literal": "type"},
		signatures: sets.Of("method_elem", "method_spec"),
		builtins: sets.Of("append", "cap", "clear", "close", "complex", "copy", "delete", "imag", "len", "make",
			"max", "min", "new", "panic", "print", "println", "real", "recover",
			"bool", "byte", "error", "float32", "float64", "int", "int8", "int16", "int32", "int64",
			"rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr", "any",
			"Error", "String"),
	},
	"python": {
		family: famPython,
		globs:  []string{"*.py"},
		decls: map[string]declKind{
			"function_definition": {callable: true},
			"class_definition":    {isType: true},
		},
		calls: map[string]string{"call": "function"},
		builtins: sets.Of("print", "len", "str", "int", "float", "list", "dict", "set", "tuple", "range", "isinstance", "super", "open", "append", "format", "get", "join",
			"bool", "bytes", "object", "type", "None", "self", "cls", "Exception", "ValueError", "TypeError", "KeyError",
			// typing, pydantic, dataclasses and SQLAlchemy.
			"Any", "Optional", "Union", "List", "Dict", "Set", "Tuple", "Type", "Literal", "Annotated", "Callable", "ClassVar",
			"Final", "Iterable", "Iterator", "Sequence", "Mapping", "Generator", "Awaitable", "Coroutine", "Self", "TypeVar",
			"Generic", "Protocol", "TypedDict", "NamedTuple", "BaseModel", "Field", "ConfigDict", "field_validator",
			"model_validator", "validator", "root_validator", "computed_field", "dataclass", "field", "Mapped", "mapped_column",
			"Enum", "classmethod", "staticmethod", "property", "datetime", "date", "Decimal", "UUID"),
	},
	"rust": {
		family: famRust,
		globs:  []string{"*.rs"},
		decls: map[string]declKind{
			"function_item": {callable: true},
			"struct_item":   {isType: true},
			"enum_item":     {isType: true},
			"trait_item":    {isType: true},
			"type_item":     {isType: true},
		},
		calls:      map[string]string{"call_expression": "function", "struct_expression": "name"},
		signatures: sets.Of("function_signature_item"),
		builtins: sets.Of("new", "clone", "unwrap", "expect", "into", "from", "to_string", "iter", "map", "collect", "Some", "Ok", "Err", "Box", "Vec", "String",
			"Option", "Result", "Self", "HashMap", "HashSet", "BTreeMap", "BTreeSet", "VecDeque", "Arc", "Rc", "RefCell", "Cell",
			"Mutex", "RwLock", "Cow", "PhantomData", "Default", "Debug", "Clone", "Display"),
	},
	"typescript": jsSpec,
	"tsx":        jsSpec,
	"javascript": jsSpec,
}

type decl struct {
	path     string
	name     string
	callable bool
	isType   bool
	// topLevel is declared at the top of its file, so it can be exported.
	topLevel   bool
	start, end int // 1-based, inclusive
	// sig are the types a use of the declaration yields (see signature),
	// and params a function's parameter types by name.
	sig    []call
	params map[string][]call
	// results are a function's results' classes (classesOf), by
	// position: one for a TypeScript or Python function.
	results [][]call
	// members are a type's fields and methods (see members).
	members map[string][]member
	// owner is the type a method belongs to (see owner).
	owner string
	// at and endAt are where the declaration's node starts and ends, and
	// local whether it is a TypeScript or Python function bound in a
	// function or block: a local name, which only calls its binding
	// reaches (see callsLocal).
	at, endAt pos
	local     bool
	// open is an interface or TypeScript type alias: a call on it matches
	// methods by name (receivers.go). supers are the types whose methods a
	// type's values have too: the class a TypeScript class extends, a
	// Python class's bases.
	open   bool
	supers []call
	// implements are the types a TypeScript class implements: their
	// methods are its own, so they only tell its supertypes (subtypeOf).
	implements []call
	// template is an Angular component class's template (templates.go),
	// and setter reports a TypeScript set accessor.
	template *componentTemplate
	setter   bool
	// library is the call the object literal with a TypeScript method is
	// passed to, if any (see tsobjectcallers.go).
	library *tsLibraryObject
	// static reports a TypeScript class's static method or field.
	static bool
	// incomplete reports whether a type's values may have methods neither
	// it nor its supers declare: a base that can't be read (a mixin call),
	// a TypeScript abstract class, a Python class with __getattr__.
	incomplete bool
	// impl is where a Rust method's impl block starts, also when its type
	// has no name to be owner (T in impl<T> Tr for T, u8), qualifiedOwner
	// whether its type is a path (impl other::Popup): another module's
	// type of owner's name, ownerRoot that path's first segment, and
	// traitImpl whether it implements a trait. selfMode is how it takes
	// self (see rustSelfMode).
	impl                      pos
	qualifiedOwner, traitImpl bool
	ownerRoot                 string
	selfMode                  string
	// block is the block a nested Rust function is declared in (see
	// rustBlockOf).
	block scope
	// rustItem is a Rust type's item (struct_item, trait_item...), and
	// associated reports an associated type of a trait or impl (type Key
	// = u8;), which a bare name never names. receiver reports a Rust
	// function taking self, which a dot call can call, and returns how
	// its result names its impl's type: "Self", "owner" (its name, which
	// a use in its file may rebind) or "". trait is the trait whose body
	// declares a Rust function: a method, though it has no owner.
	rustItem   string
	associated bool
	receiver   bool
	returns    string
	trait      string
}

// call is a reference to a function, type or value: a call, unless kind
// says otherwise.
type call struct {
	qualifier, name string
	kind            refKind
	// at is the line of a Go, TypeScript or Python method call, whose
	// receiver lookupAll types into recv: only the methods it can reach
	// are looked up (see receivers.go).
	at   int
	recv *receiver
	// line and col are where a use starts (its receiver, in a chain), 0
	// when unknown: which of two variables of one name it means. f.uses
	// keys it to its name's line, which a chain's continuation may put
	// lower (this._store\n  .select()).
	line, col int
	// root is the name a TypeScript or Python method call's receiver starts
	// with (lib in lib.client.run() and lib[0].run()), read from the syntax
	// tree, and rootCalled reports that what calling root returns is read:
	// inject(Store).load(). In Python, only a call given more than literals
	// counts. See readReceiver and readPyReceiver.
	root       string
	rootCalled bool
	// path reports a Rust path's call (Self::render, self::render), not
	// a method call on a value (self.render).
	path bool
	// structLit reports a Rust struct_expression (Name { ... }), resolved
	// in the type namespace rather than the value namespace.
	structLit bool
	// generic reports a Rust path that starts with a generic type
	// parameter (T::load): what it names isn't known.
	generic bool
	// chain is a Rust method call's receiver when it is a chain of names
	// joined by dots (self.ctx.tools), read from the syntax tree, so
	// spaces, comments and line breaks in it don't matter. It is empty for
	// any other receiver: a call's result, an index, a tuple field (self.0).
	chain string
}

type parsedFile struct {
	path  string
	spec  spec
	lines []string
	// written are the lines as the file spells them, when lines respell
	// its names (see respell); pieces show them.
	written []string
	decls   []decl
	// parents are the nodes whose parent link is wrong: the JavaScript
	// grammar puts an if's block under a statement node that has no parent.
	parents map[*node]*node
	// uses are the calls and composite literals in the file, by the line
	// of their name (see call.line), and types the type references, by
	// line.
	uses, types map[int][]call
	// props are the names of the members the file reads (x.name), selfs
	// those it reads through this or self, idents the
	// identifiers, and quals the reads with what their object names last
	// (Base.Name for s.Base.Name), by line.
	props, selfs, idents, quals map[int][]string
	// aliases maps names imported under an alias to the names they import:
	// P to Project for import { Project as P }.
	aliases map[string]string
	// ts is what a TypeScript or JavaScript file imports and exports.
	ts *imports.TSModule
	// tsValues are the identifiers passed as values, by line: arguments,
	// array elements and property values, such as f in map(f) or { f }.
	tsValues map[int][]call
	// tsVars are a TypeScript module's top-level variables and namespaces,
	// by name, and its default export's value (see tsvalues.go).
	tsVars map[string][]tsVar
	// writes are the writes to members of a TypeScript file's values, by
	// the value's name, and loads the modules member calls load in place,
	// by the call's qualifier (see tsvalues.go).
	writes map[string][]tsWrite
	loads  map[string]tsLoad
	// tsNames are a TypeScript file's variables and functions, by name,
	// tsCalls what its calls call, by line as in uses, and tsFuncs and
	// tsStatics the extents of its functions and of its classes' static
	// members. tsDefault is the value of its default export, when that is
	// an expression, tsSets the assignments to members, and tsKeys the
	// property names in objects passed to a call, by where they start (see
	// tsobjectcallers.go).
	tsNames            map[string][]tsName
	tsCalls            map[int][]tsCallee
	tsFuncs, tsStatics []scope
	tsDefault          tsName
	tsSets             []tsSet
	tsKeys             map[pos]map[string]bool
	// py is what a Python file imports.
	py *imports.PyModule
	// rs is what a Rust file imports and shadows.
	rs *rustModule
	// signatures are the lines that start a method signature without a
	// body.
	signatures map[int]bool
	// text are the byte columns [start, end) of comments and of string
	// and JSX text, by line: a name there is not a call. An f-string's or
	// template's substitutions are code, so they're left out.
	text map[int][][2]int
	// bindings are the parameters and locals of f's functions, by name;
	// assigns, where TypeScript variables are assigned to; thisScopes,
	// what TypeScript's this is where (see receivers.go).
	bindings map[string][]binding
	// pyVars are a Python module's top-level bindings, by name.
	pyVars map[string][]binding
	// globals are the scopes whose Python global statement binds a name
	// in the module, and nonlocals the Python nonlocal statements, which
	// bind it in an enclosing function, by name.
	globals   map[string][]scope
	nonlocals map[string][]directive
	// resolved are the bindings of the names nonlocals name, resolved.
	resolved   map[string][]binding
	assigns    map[string][]pos
	thisScopes []thisScope
	// privates are the private members TypeScript classes declare, by
	// name (#client).
	privates map[string][]privateMember
	// objects are the properties of the TypeScript object literals with
	// methods, by where they start.
	objects map[pos]map[string]tsProp
	// modules reports a Rust file with an inline module (mod a { ... }):
	// one type name may then mean two types.
	modules bool
}

// shownLines returns f's lines as the file spells them.
func (f *parsedFile) shownLines() []string {
	if f.written != nil {
		return f.written
	}
	return f.lines
}

// respell returns src with its names spelled as spell gives them, and its
// tree, when that changes any: spell returns a leaf's spelling, whether
// it is a keyword, and whether it is a name to respell at all. A spelling
// that reads as a keyword may change the syntax (\u0061sync (x) => x):
// respelled names must leave the tree's shape as it was, or those that
// spell keywords stay as written, but those that keep it; failing that
// too, none is respelled.
func respell(tree *gotreesitter.Tree, lang *gotreesitter.Language, src []byte, spell func(*node) (name string, keyword, ok bool)) (*gotreesitter.Tree, []byte, bool) {
	type span struct {
		start, end uint32
		name       string
		keyword    bool
	}
	var spans []span
	var walk func(n *node)
	walk = func(n *node) {
		if n.ChildCount() > 0 {
			for i := 0; i < n.ChildCount(); i++ {
				walk(n.Child(i))
			}
			return
		}
		if name, keyword, ok := spell(n); ok && name != n.Text(src) {
			spans = append(spans, span{n.StartByte(), n.EndByte(), name, keyword})
		}
	}
	walk(tree.RootNode())

	// try respells the spans keep takes, and reports whether the tree
	// keeps its shape.
	try := func(keep func(span) bool) (*gotreesitter.Tree, []byte, bool) {
		var b bytes.Buffer
		last := uint32(0)
		for _, s := range spans {
			if !keep(s) {
				continue
			}
			b.Write(src[last:s.start])
			b.WriteString(s.name)
			last = s.end
		}
		b.Write(src[last:])
		out := b.Bytes()
		t, err := gotreesitter.NewParser(lang).Parse(out)
		if err != nil || t.RootNode() == nil || !sameShape(tree.RootNode(), t.RootNode(), lang) {
			return nil, nil, false
		}
		return t, out, true
	}

	if len(spans) == 0 {
		return nil, nil, false
	}
	if t, out, ok := try(func(span) bool { return true }); ok {
		return t, out, true
	}
	// Without the keywords, then each keyword on its own: one that reads
	// as a keyword doesn't hold back the others (\u0061sync (x) => x, and
	// \u0061sync() elsewhere).
	if !slices.ContainsFunc(spans, func(s span) bool { return s.keyword }) {
		return nil, nil, false
	}
	taken := map[uint32]bool{}
	for _, s := range spans {
		taken[s.start] = !s.keyword
	}
	t, out, ok := try(func(s span) bool { return taken[s.start] })
	if !ok {
		return nil, nil, false
	}
	tried := 0
	for _, s := range spans {
		if !s.keyword || tried == maxKeywordTries {
			continue
		}
		tried++
		taken[s.start] = true
		if t2, out2, ok := try(func(s span) bool { return taken[s.start] }); ok {
			t, out = t2, out2
		} else {
			taken[s.start] = false
		}
	}
	if !slices.ContainsFunc(spans, func(s span) bool { return taken[s.start] }) {
		return nil, nil, false
	}
	return t, out, true
}

// maxKeywordTries bounds how many names that spell keywords respell tries
// one by one, each a parse of the file; the others stay as written.
const maxKeywordTries = 8

// sameShape reports whether trees a and b have the same nodes, of the same
// types, whatever the text of their leaves.
func sameShape(a, b *node, lang *gotreesitter.Language) bool {
	if a.Type(lang) != b.Type(lang) || a.ChildCount() != b.ChildCount() {
		return false
	}
	for i := 0; i < a.ChildCount(); i++ {
		if !sameShape(a.Child(i), b.Child(i), lang) {
			return false
		}
	}
	return true
}

func parse(p string, src []byte) *parsedFile {
	entry := grammars.DetectLanguage(p)
	if entry == nil {
		return nil
	}
	sp, ok := specs[entry.Name]
	lang := entry.Language()
	if !ok || lang == nil {
		return nil
	}
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil || tree.RootNode() == nil {
		return nil
	}
	// One spelling of each name, as the language reads it: JavaScript's
	// escapes decoded (R\u0065dis), Python's names NFKC normalized (ﬁle
	// is file).
	var spell func(*node) (string, bool, bool)
	switch {
	case sp.family == famJS && bytes.Contains(src, []byte(`\u`)):
		spell = func(n *node) (string, bool, bool) { return tsSpelling(n, lang, src) }
	case sp.family == famPython && !syntax.IsASCII(string(src)):
		spell = func(n *node) (string, bool, bool) { return pySpelling(n, lang, src) }
	}
	var written []string
	if spell != nil {
		if t, respelled, ok := respell(tree, lang, src, spell); ok {
			written = strings.Split(strings.TrimSuffix(string(src), "\n"), "\n")
			tree, src = t, respelled
		}
	}

	f := &parsedFile{
		path: p, spec: sp, lines: strings.Split(strings.TrimSuffix(string(src), "\n"), "\n"), written: written,
		uses: map[int][]call{}, types: map[int][]call{}, props: map[int][]string{}, selfs: map[int][]string{}, idents: map[int][]string{}, quals: map[int][]string{},
		signatures: map[int]bool{}, aliases: map[string]string{},
		parents: map[*node]*node{}, text: map[int][][2]int{},
	}
	lineStarts := []int{0}
	for i, b := range src {
		if b == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	if sp.family == famJS {
		f.ts = &imports.TSModule{Imports: map[string]imports.TSImport{}, LocalExports: map[string]string{}}
		f.tsValues = map[int][]call{}
		f.tsCalls = map[int][]tsCallee{}
	}
	if sp.family == famPython {
		f.py = imports.NewPyModule()
	}
	if sp.family == famRust {
		f.rs = newRustModule()
	}
	var visit func(n *gotreesitter.Node)
	visit = func(n *gotreesitter.Node) {
		t := n.Type(lang)
		row := int(n.StartPoint().Row) + 1
		if k, ok := sp.decls[t]; ok {
			if d, ok := readDecl(n, k, t, lang, src); ok {
				d.path = p
				d.at, d.endAt = startPos(n), endPos(n)
				d.sig = signature(sp.family, n, t, lang, src)
				if d.callable {
					d.results = results(sp.family, n, t, lang, src)
				}
				if d.isType {
					if sp.family == famRust {
						d.rustItem = t
						d.associated = t == "type_item" && rustAssociated(n, lang)
					}
					d.members = members(sp.family, n, lang, src)
					d.open = isOpen(sp.family, n, t, lang, src)
					d.supers, d.incomplete = supers(sp.family, n, t, lang, src)
					d.implements = tsImplements(sp.family, n, lang, src)
					if sp.family == famJS && t == "class_declaration" {
						d.template = readComponentTemplate(n, lang, src, p)
					}

					d.incomplete = d.incomplete || t == "abstract_class_declaration" ||
						len(d.members["__getattr__"]) > 0 || len(d.members["__getattribute__"]) > 0
				}
				if d.callable {
					d.params = params(sp.family, n, lang, src)
					d.owner = owner(sp.family, n, t, lang, src)

					if sp.family == famRust {
						d.trait = rustTraitOf(n, lang, src)
						d.receiver = rustTakesSelf(n, lang)
						d.impl, d.ownerRoot, d.traitImpl = rustImpl(n, lang, src)
						d.block = rustBlockOf(n, lang)
					}

					if d.inRustImpl() {
						d.qualifiedOwner = d.ownerRoot != ""
						d.selfMode = rustSelfMode(n, lang)
						d.returns = rustReturns(n, d.owner, lang, src)
					}

					if t == "method_definition" {
						d.library = f.readLibraryObject(n, lang, src)
					}

					d.static = sp.family == famJS && syntax.HasToken(n, "static", lang)
					d.setter = t == "method_definition" && syntax.HasToken(n, "set", lang)
					d.local = (sp.family == famJS || sp.family == famPython) && d.owner == "" && !d.topLevel && !inExport(n, lang)
				}
				f.decls = append(f.decls, d)
			}
		}
		if sp.family == famRust && t == "mod_item" && n.ChildByFieldName("body", lang) != nil {
			f.modules = true
		}
		if obj, name := access(sp.family, n, t, lang); obj != nil && name != nil {
			f.props[row] = append(f.props[row], name.Text(src))
			if q := accessQualifier(sp.family, obj, lang, src); q != "" {
				f.quals[row] = append(f.quals[row], q+"."+name.Text(src))
			}
			if isSelf(sp.family, obj, lang, src) {
				f.selfs[row] = append(f.selfs[row], name.Text(src))
			}
		}
		if sp.family == famJS || sp.family == famPython {
			readBindings(f, n, t, lang, src)
		}
		if f.ts != nil {
			readTSVars(f, n, t, lang, src)
			readTSNames(f, n, t, lang, src)
		}
		if f.rs != nil {
			readRustNode(f, n, t, lang, src)
			readRustLocals(f, n, t, lang, src)
		}
		switch t {
		case "shorthand_property_identifier": // { f }: f's value
			if f.ts != nil {
				f.tsValues[row] = append(f.tsValues[row], call{name: n.Text(src), kind: refCall, line: row, col: int(n.StartPoint().Column) + 1})
			}
		case "identifier":
			f.idents[row] = append(f.idents[row], n.Text(src))
			if f.ts != nil && isTSValue(n, lang) {
				f.tsValues[row] = append(f.tsValues[row], call{name: n.Text(src), kind: refCall, line: row, col: int(n.StartPoint().Column) + 1})
			}
			if f.py != nil && isPyValue(n, lang) {
				f.py.Values[row] = append(f.py.Values[row], n.Text(src))
			}
		case "import_statement", "export_statement", "import_from_statement":
			if f.ts != nil && n.Parent() != nil && n.Parent().Type(lang) == "program" {
				imports.ReadTSModule(f.ts, n, lang, src)
			}
			if f.py != nil {
				imports.ReadPyImport(f.py, n, lang, src)
			}
		case "aliased_import", "use_as_clause": // Python, Rust
			name, alias := n.ChildByFieldName("name", lang), n.ChildByFieldName("alias", lang)
			if name == nil {
				name = n.ChildByFieldName("path", lang)
			}
			if name != nil && alias != nil {
				f.aliases[alias.Text(src)] = lastSegment(name.Text(src))
			}
		}
		if sp.signatures[t] {
			f.signatures[row] = true
		}
		switch textNodes[t] {
		case textAll:
			f.markText(lineStarts, int(n.StartByte()), int(n.EndByte()))
		case textString:
			from := int(n.StartByte())
			for i := 0; i < n.ChildCount(); i++ {
				if c := n.Child(i); substitutions[c.Type(lang)] {
					f.markText(lineStarts, from, int(c.StartByte()))
					from = int(c.EndByte())
				}
			}
			f.markText(lineStarts, from, int(n.EndByte()))
		}
		if field, ok := sp.calls[t]; ok {
			fn := n.ChildByFieldName(field, lang)
			if fn != nil && fn.Type(lang) == "await_expression" && n.ChildByFieldName("type_arguments", lang) != nil && fn.NamedChildCount() == 1 {
				// await f<T>(x) parses as a call of await f: it is f's.
				fn = fn.NamedChild(0)
			}
			if sp.family == famRust && fn != nil {
				if t == "call_expression" && fn.Type(lang) == "generic_function" {
					fn = fn.ChildByFieldName("function", lang)
				} else if t == "struct_expression" && fn.Type(lang) == "generic_type" {
					fn = fn.ChildByFieldName("type", lang)
				}
			}

			if c, ok := readCall(fn, lang, src); ok && (!strings.HasPrefix(t, "jsx_") || isComponent(c)) {
				if sp.family == famRust && t == "struct_expression" {
					c.structLit = true
				}
				if sp.family == famRust && c.path {
					c.generic = rustGenericPath(fn, lang, src)
				}
				if sp.family == famRust && fn.Type(lang) == "field_expression" {
					c.chain = rustFieldChain(fn.ChildByFieldName("value", lang), lang, src)
				}
				c.line, c.col = row, int(n.StartPoint().Column)+1
				at := row
				if f.ts != nil && c.qualifier != "" {
					c.readReceiver(fn.ChildByFieldName("object", lang), lang, src)
					f.readLoad(fn, c.qualifier, lang, src)
				}
				if f.py != nil && c.qualifier != "" {
					c.readPyReceiver(fn.ChildByFieldName("object", lang), lang, src)
				}

				if name := nameOf(fn, lang); name != nil {
					at = int(name.StartPoint().Row) + 1
				}

				f.uses[at] = append(f.uses[at], c)
				if f.ts != nil {
					f.tsCalls[at] = append(f.tsCalls[at], tsCallee{name: c.name, tsRoot: readTSRoot(fn, lang, src)})
				}
			}
		}

		if typeRef(sp.family, n, lang, src, func(c call) {
			// One letter is enough: it may be an alias (import { Project
			// as P }); lookupAll drops it if it isn't.
			if syntax.IsIdent(c.name) && !sp.builtins[c.name] {
				f.types[row] = append(f.types[row], c)
			}
		}) {
			return // a type reference holds no declarations or calls
		}
		for i := 0; i < n.ChildCount(); i++ {
			c := n.Child(i)
			if c.Parent() != n {
				f.parents[c] = n // see parsedFile.parents
			}
			visit(c)
		}
	}
	visit(tree.RootNode())
	f.resolveNonlocals()
	if f.rs != nil {
		f.rs.indexMacros()
	}
	for i, d := range f.decls {
		f.decls[i].local = d.local && f.boundLocally(d)
	}
	if f.ts != nil {
		for local, imp := range f.ts.Imports {
			if imp.Name != "*" && imp.Name != "default" && imp.Name != local {
				f.aliases[local] = imp.Name
			}
		}
	}
	return f
}

// textNodes are the node types whose bytes are text, not code: comments,
// JSX text and regular expressions whole, strings and f-string format
// specifiers (the :>10 in {v:>10}) but for their substitutions.
var textNodes = map[string]int{
	// Text whole.
	"comment":       textAll,
	"line_comment":  textAll, // Rust
	"block_comment": textAll, // Rust
	"jsx_text":      textAll, // JavaScript
	"regex":         textAll, // JavaScript

	// Text but for their substitutions.
	"interpreted_string_literal": textString, // Go
	"raw_string_literal":         textString, // Go, Rust
	"rune_literal":               textString, // Go
	"string":                     textString, // Python, JavaScript
	"template_string":            textString, // JavaScript
	"format_specifier":           textString, // Python
	"string_literal":             textString, // Rust
	"char_literal":               textString, // Rust
}

const (
	textAll = iota + 1
	textString
)

// markText records bytes [start, end) of the file, whose lines start at
// lineStarts, as text.
func (f *parsedFile) markText(lineStarts []int, start, end int) {
	for row := sort.SearchInts(lineStarts, start+1) - 1; row >= 0 && row < len(lineStarts) && lineStarts[row] < end; row++ {
		s, e := max(start-lineStarts[row], 0), end-lineStarts[row]
		if s < e {
			f.text[row+1] = append(f.text[row+1], [2]int{s, e})
		}
	}
}

// code returns line n of f with its text (see parsedFile.text) blanked
// out, so that a pattern matched on it finds only code.
func (f *parsedFile) code(n int) string {
	line := f.lines[n-1]
	spans := f.text[n]
	if len(spans) == 0 {
		return line
	}
	b := []byte(line)
	for _, sp := range spans {
		for i := sp[0]; i < min(sp[1], len(b)); i++ {
			b[i] = ' '
		}
	}
	return string(b)
}

// unalias returns c with the name an alias stands for.
func (f *parsedFile) unalias(c call) call {
	if orig, ok := f.aliases[c.name]; ok {
		c.name = orig
	}
	return c
}

func readDecl(n *gotreesitter.Node, k declKind, t string, lang *gotreesitter.Language, src []byte) (decl, bool) {
	name := n.ChildByFieldName("name", lang)
	switch t {
	case "pair":
		name = n.ChildByFieldName("key", lang)
		if objectOwner(n.Parent(), lang, src) == "" || !isFunctionValue(n.ChildByFieldName("value", lang), lang, src) {
			return decl{}, false
		}
	case "public_field_definition", "field_definition":
		name = fieldName(n, lang)
		if !isFunctionValue(n.ChildByFieldName("value", lang), lang, src) {
			return decl{}, false // a field; members records it
		}
	}
	if name == nil || !syntax.IsIdent(name.Text(src)) {
		return decl{}, false
	}
	if t == "variable_declarator" {
		// Functions assigned to a name, const f = () => {...}, and other
		// top-level constants, such as a schema a type is inferred from.
		v := n.ChildByFieldName("value", lang)
		isFunc := v != nil && (v.Type(lang) == "arrow_function" || v.Type(lang) == "function_expression" || v.Type(lang) == "function")
		if !isFunc {
			if v == nil || !isTopLevel(n.Parent(), lang) {
				return decl{}, false
			}
			k.callable = false
		}
	}
	shown := n
	if p := n.Parent(); k.outer != "" && p != nil && p.Type(lang) == k.outer && p.NamedChildCount() == 1 {
		shown = p
	}

	// A binding is as top-level as its declaration, also when it is shown
	// alone (const a = () => {}, b = () => {}).
	top := shown
	if t == "variable_declarator" {
		top = n.Parent()
	}

	return decl{
		name:     name.Text(src),
		callable: k.callable,
		isType:   k.isType,
		topLevel: isTopLevel(top, lang),
		start:    int(shown.StartPoint().Row) + 1,
		end:      int(shown.EndPoint().Row) + 1,
	}, true
}

// isFunctionValue reports whether a TypeScript value is a function: an arrow
// function or function expression, or an NgRx updater or effect
// (this.updater(...), this.effect(...)).
func isFunctionValue(v *gotreesitter.Node, lang *gotreesitter.Language, src []byte) bool {
	if v == nil {
		return false
	}
	switch v.Type(lang) {
	case "arrow_function", "function_expression", "function":
		return true
	case "call_expression":
		fn := v.ChildByFieldName("function", lang)
		if fn == nil || fn.Type(lang) != "member_expression" {
			return false
		}
		obj, prop := fn.ChildByFieldName("object", lang), fn.ChildByFieldName("property", lang)
		return obj != nil && obj.Type(lang) == "this" && prop != nil && (prop.Text(src) == "updater" || prop.Text(src) == "effect")
	}
	return false
}

// objectOwner returns the name of the top-level constant whose value is the
// TypeScript object obj (export const api = {...}), or "".
func objectOwner(obj *gotreesitter.Node, lang *gotreesitter.Language, src []byte) string {
	if obj == nil || obj.Type(lang) != "object" {
		return ""
	}
	d := obj.Parent()
	if d == nil || d.Type(lang) != "variable_declarator" || !isTopLevel(d.Parent(), lang) {
		return ""
	}
	if name := d.ChildByFieldName("name", lang); name != nil && name.Type(lang) == "identifier" {
		return name.Text(src)
	}
	return ""
}

// varStatement returns the outermost statement around the TypeScript
// declaration n that n's bindings are visible after: for a var in blocks,
// the statement of its function or module holding them, else n itself.
func varStatement(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if n == nil || n.Type(lang) != "variable_declaration" {
		return n // let and const are their block's
	}

	for p := n.Parent(); p != nil && varBlocks[p.Type(lang)]; p = n.Parent() {
		n = p
	}

	return n
}

// isTopLevel reports whether n is at the top of its file, exported or not,
// or is a TypeScript var in blocks there.
func isTopLevel(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	n = varStatement(n, lang)
	if n == nil {
		return false
	}

	p := n.Parent()
	if p != nil && (p.Type(lang) == "export_statement" || p.Type(lang) == "decorated_definition") {
		p = p.Parent()
	}
	if p == nil {
		return false
	}
	switch p.Type(lang) {
	case "program", "module", "source_file":
		return true
	}
	return false
}

// readCall reads the name a call or type use refers to, and what qualifies
// it (a package, receiver or module), if anything.
func readCall(n *gotreesitter.Node, lang *gotreesitter.Language, src []byte) (call, bool) {
	if n == nil {
		return call{}, false
	}
	if t := n.Type(lang); t == "scoped_identifier" || t == "scoped_type_identifier" {
		if c, ok := readRustPath(n, lang, src); ok {
			return c, true
		}
	}
	name := nameOf(n, lang)
	if name == nil {
		return call{}, false
	}

	if name == n {
		return call{name: n.Text(src)}, syntax.IsIdent(n.Text(src))
	}

	c := call{name: name.Text(src), path: n.Type(lang) == "scoped_identifier"}
	for _, qf := range qualifierFields {
		if q := n.ChildByFieldName(qf, lang); q != nil {
			c.qualifier = q.Text(src)
			break
		}
	}

	return c, syntax.IsIdent(c.name)
}

// nameOf returns the node of the name a call or type use n refers to: n
// itself when it is a bare name, nil when it has none readCall reads.
func nameOf(n *gotreesitter.Node, lang *gotreesitter.Language) *gotreesitter.Node {
	if n == nil || n.NamedChildCount() == 0 {
		return n
	}

	for _, nf := range nameFields {
		if name := n.ChildByFieldName(nf, lang); name != nil {
			return name
		}
	}

	return nil
}

var nameRe = regexp.MustCompile(`^[` + syntax.IdentStart + `_$][` + syntax.IdentChars + `$]+$`)

// typeArgs returns the pattern for what may come between a function's
// name and its call's parenthesis: space, and Go's type arguments (f[T])
// or TypeScript's (f<Record<string, T[]>>). Those are kept to names,
// dots, commas and brackets, so a comparison (a < b && c > (d)) isn't
// taken for them; a union or intersection type argument is missed.
func typeArgs(fam string) string {
	if fam == famJS {
		return `\s*(?:<[` + syntax.IdentChars + `$.,\s\[\]<>]*>\s*)?`
	}

	return `\s*(?:\[[^\]]*\]\s*)?`
}

// wordBounds returns the patterns that match where a name starts and ends
// in a family's code. \b knows only ASCII names (café, école), so the start
// pattern matches the character before the name too. JavaScript's names
// may hold $: flag is not flag$, and $el is not el.
func wordBounds(fam string) (start, end string) {
	chars := syntax.IdentChars
	if fam == famJS {
		chars += `$`
	}

	return `(?:^|[^` + chars + `])`, `(?:[^` + chars + `]|$)`
}

// importAliases returns the names f imports d under, other than its own:
// import { Badge as StatusBadge }, import Badge2 from './badge', from .ui
// import badge as status_badge.
func (r *related) importAliases(f *parsedFile, d decl) []string {
	if f.rs != nil {
		return f.rustAliases(d)
	}

	if !d.topLevel || d.owner != "" || f.path == d.path {
		return nil
	}
	var locals []string
	switch {
	case f.ts != nil:
		for local, imp := range f.ts.Imports {
			// A default import names d whatever its local name.
			if local != d.name && (imp.Name == d.name || imp.Name == "default") {
				locals = append(locals, local)
			}
		}
	case f.py != nil:
		for local, imp := range f.py.Imports {
			if local != d.name && imp.Name == d.name {
				locals = append(locals, local)
			}
		}
	}
	var out []string
	for _, local := range locals {
		ds, ok := r.resolveImport(call{name: local}, f)
		if ok && slices.ContainsFunc(ds, d.same) {
			out = append(out, local)
		}
	}
	slices.Sort(out)
	return out
}

// rustAliases returns the names Rust use declarations of f bind to
// something of d's name under another name (use crate::alpha::render as
// draw), for the Rust function d. Where each leads is left to
// rustPathReaches.
func (f *parsedFile) rustAliases(d decl) []string {
	if !d.rustModuleFn() {
		return nil
	}

	var out []string
	for local, us := range f.rs.uses {
		if local != d.name && slices.ContainsFunc(us, func(u rustUse) bool { return u.segments[len(u.segments)-1] == d.name }) {
			out = append(out, local)
		}
	}

	slices.Sort(out)
	return out
}

// usesAlias reports whether line n of f calls or renders one of the names
// aliases, as imported: not a property (logger.fmt()) or a local or
// parameter of the same name.
func (f *parsedFile) usesAlias(n int, aliases []string) bool {
	for _, c := range f.uses[n] {
		if c.qualifier == "" && slices.Contains(aliases, c.name) && !f.shadows(c.name, c.line, c.col) {
			return true
		}
	}
	return false
}

// callsName reports whether line n calls or renders name, qualified or
// not, as f's tree has it.
func (f *parsedFile) callsName(n int, name string) bool {
	return slices.ContainsFunc(f.uses[n], func(c call) bool { return c.name == name })
}

// isComponent reports whether a JSX element's name is a component's, not
// an HTML element's: qualified (<UI.Panel>), or not starting with an ASCII
// lowercase letter, as TypeScript tells them (<Badge>, <école>), without a
// hyphen (<my-element>).
func isComponent(c call) bool {
	if c.qualifier != "" {
		return true
	}
	return c.name != "" && (c.name[0] < 'a' || c.name[0] > 'z') && !strings.Contains(c.name, "-")
}

// capitalized reports whether s starts with a capital letter, of any
// script (Éclair, not école).
func capitalized(s string) bool {
	first, _ := utf8.DecodeRuneInString(s)
	return unicode.IsUpper(first)
}

// identRune reports whether r may be part of a name (see syntax.IdentChars).
func identRune(r rune) bool {
	return r == '$' || r == '\u200c' || r == '\u200d' ||
		unicode.In(r, unicode.L, unicode.Nl, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Start, unicode.Other_ID_Continue)
}

// isName reports whether s is an identifier worth looking up: at least two
// characters, so a one-letter variable isn't searched for.
func isName(s string) bool { return nameRe.MatchString(s) }

// enclosing returns the innermost declaration around line.
func (f *parsedFile) enclosing(line int) (decl, bool) {
	var best decl
	found := false
	for _, d := range f.decls {
		if d.start <= line && line <= d.end && (!found || d.end-d.start < best.end-best.start) {
			best, found = d, true
		}
	}
	return best, found
}

// fieldAt returns, when t is a type, its field whose declaration holds
// line (a TypeScript field's value, a Python class attribute's), as a
// declaration of its own. Of fields sharing the line, the one holding a
// call at calls is; none when two do, or when that can't be told.
func (t decl) fieldAt(line int, calls []pos) (decl, bool) {
	if !t.isType {
		return decl{}, false
	}

	var onLine, holding []decl
	for name, ms := range t.members {
		for _, m := range ms {
			if m.method || m.signature || line < m.start || m.end < line {
				continue
			}

			fd := decl{path: t.path, name: name, start: m.start, end: m.end}
			if m.at.line > 0 && slices.ContainsFunc(calls, (scope{m.at, m.endAt}).contains) {
				holding = append(holding, fd)
			}
			onLine = append(onLine, fd)
		}
	}

	switch {
	case len(holding) == 1:
		return holding[0], true
	case len(holding) == 0 && len(onLine) == 1:
		return onLine[0], true
	}

	return decl{}, false // two fields call it, or none can be told
}

// enclosingType returns the innermost type declaration around line, for a
// field read through this or self.
func (f *parsedFile) enclosingType(line int) (decl, bool) {
	return f.innermost(line, func(d decl) bool { return d.isType })
}

// enclosingCallable returns the innermost function around line.
func (f *parsedFile) enclosingCallable(line int) (decl, bool) {
	return f.innermost(line, func(d decl) bool { return d.callable })
}

// encloses reports whether d's node holds inner's, and is not inner's.
func (d decl) encloses(inner decl) bool {
	return d.at != inner.at && atOrBefore(d.at.line, d.at.col, inner.at.line, inner.at.col) &&
		atOrBefore(inner.endAt.line, inner.endAt.col, d.endAt.line, d.endAt.col)
}

func (f *parsedFile) innermost(line int, ok func(decl) bool) (decl, bool) {
	var best decl
	found := false
	for _, d := range f.decls {
		if ok(d) && d.start <= line && line <= d.end && (!found || d.end-d.start < best.end-best.start) {
			best, found = d, true
		}
	}
	return best, found
}
