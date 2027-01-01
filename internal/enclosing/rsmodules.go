package enclosing

import (
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/sets"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
)

// Rust use, path and shadow tracking for libraryCalls and Related.

// rustPreludeTraitMethods are methods of prelude traits often called as
// T::method(...) without naming the trait; left out because they are
// trait methods, not inherent associated functions.
var rustPreludeTraitMethods = sets.Of(
	"from", "try_from", "into", "try_into",
	"default", "clone", "clone_from",
	"from_iter", "into_iter",
	"eq", "ne", "cmp", "partial_cmp",
	"to_owned", "to_string",
	"as_ref", "as_mut", "drop",
)

// rustRepoPrefixes are Rust path roots that always refer to the current
// crate or module, never an external dependency.
var rustRepoPrefixes = sets.Of("crate", "self", "super", "Self")

// rustStdRelatedCrates are Rust standard library roots whose calls
// Related leaves out (libraryCalls still omits all standard crates).
// proc_macro and test are left out so local test modules aren't hidden.
var rustStdRelatedCrates = sets.Of("std", "core", "alloc")

// rustUse is a binding created by a Rust use declaration in scope.
type rustUse struct {
	modScope     scope // zero scope means file root module
	scope        scope // equals modScope at the module's root
	segments     []string
	leadingColon bool
}

// rustGlob is a wildcard use declaration (use a::*) in scope. When
// superDepth > 0, the glob is a relative super::...::* chain of that
// depth (e.g. 1 for use super::*); 0 means an opaque glob from a crate
// or another module path.
type rustGlob struct {
	modScope   scope // zero scope means file root module
	scope      scope // equals modScope at the module's root
	superDepth int
}

// rustShadow is an item or local binding that shadows a Rust name in scope
// starting at from (zero means the whole scope).
type rustShadow struct {
	modScope  scope // zero scope means file root module
	scope     scope // equals modScope at the module's root
	from      pos   // zero means whole scope
	isTypeMod bool
	isValue   bool
	inline    scope // an inline mod's own scope
}

// rustModule holds the use declarations, globs, local/item shadows, and
// inline mod ranges collected from a single Rust file.
type rustModule struct {
	uses       map[string][]rustUse
	globs      []rustGlob
	shadows    map[string][]rustShadow
	inlineMods []scope
	// fns are the bodies of the file's function items, and locals the
	// bindings in them whose type is written (see rsreceivers.go).
	fns    []scope
	locals []rustLocal
	// structs are the file's struct items, with the types of their
	// fields.
	structs []rustStruct
	// mods are the modules each module declares at its root, by name
	// (see rsmodtree.go), and macroArgs the token trees of the file's
	// macro invocations, which the parse doesn't read into calls.
	mods      map[scope]map[string]rustMod
	macroArgs []scope
	// macroLines indexes macroArgs by line (see macrosOn).
	macroLines map[int][]scope
}

// rustMod is a mod item: an inline one's scope, or a file one (mod x;),
// with whether an attribute may name its file, and the path a plain
// #[path] gives ("" when it can't be read). earlier holds the name's other
// declarations, when it is declared twice, such as under two #[cfg]s.
type rustMod struct {
	inline   scope
	file     bool
	pathAttr bool
	path     string
	earlier  []rustMod
}

// addMod records that module ms declares the module name.
func (m *rustModule) addMod(ms scope, name string, md rustMod) {
	if m.mods == nil {
		m.mods = map[scope]map[string]rustMod{}
	}
	if m.mods[ms] == nil {
		m.mods[ms] = map[string]rustMod{}
	}

	if prev, ok := m.mods[ms][name]; ok {
		md.earlier = append(prev.earlier, prev)
	}
	m.mods[ms][name] = md
}

// newRustModule returns an empty rustModule ready for recording.
func newRustModule() *rustModule {
	return &rustModule{
		uses:    map[string][]rustUse{},
		shadows: map[string][]rustShadow{},
	}
}

// enclosingInlineMod returns the innermost inline mod { ... } scope
// containing p, or the zero scope for the file root module.
func (m *rustModule) enclosingInlineMod(p pos) scope {
	var best scope
	if p.line == 0 {
		return best
	}
	for _, s := range m.inlineMods {
		if s.contains(p) && (best == (scope{}) || s.inside(best)) {
			best = s
		}
	}
	return best
}

// parentInlineMod returns the enclosing module scope of inline module ms
// within the same file, or false when ms is the file root (whose parent
// lives in another file).
func (m *rustModule) parentInlineMod(ms scope) (scope, bool) {
	if ms == (scope{}) {
		return scope{}, false
	}
	var best scope
	for _, s := range m.inlineMods {
		if s == ms || !s.contains(ms.start) || !s.contains(ms.end) {
			continue
		}
		if best == (scope{}) || s.inside(best) {
			best = s
		}
	}
	return best, true
}

// superTarget walks depth parentInlineMod hops from ms, returning false if
// the chain escapes the current file.
func (m *rustModule) superTarget(ms scope, depth int) (scope, bool) {
	if depth <= 0 {
		return scope{}, false
	}
	var ok bool
	for range depth {
		ms, ok = m.parentInlineMod(ms)
		if !ok {
			return scope{}, false
		}
	}
	return ms, true
}

// rustSuperGlobDepth returns the number of segments in a relative
// super::...::* wildcard path, or 0 for any other glob.
func rustSuperGlobDepth(segs []string, leading bool) int {
	if leading || len(segs) == 0 {
		return 0
	}
	for _, seg := range segs {
		if seg != "super" {
			return 0
		}
	}
	return len(segs)
}

// addUse records that local is bound to segs by a use declaration in sc
// within module ms.
func (m *rustModule) addUse(ms, sc scope, local string, segs []string, leadingColon bool) {
	if local == "" || local == "_" || len(segs) == 0 {
		return
	}
	m.uses[local] = append(m.uses[local], rustUse{
		modScope:     ms,
		scope:        sc,
		segments:     slices.Clone(segs),
		leadingColon: leadingColon,
	})
}

// addShadow records that name is shadowed in sc within module ms starting
// at from, in the type/module namespace (isTypeMod) and/or value
// namespace (isValue).
func (m *rustModule) addShadow(ms, sc scope, from pos, name string, isTypeMod, isValue bool) {
	if name == "" || name == "_" {
		return
	}
	m.shadows[name] = append(m.shadows[name], rustShadow{
		modScope:  ms,
		scope:     sc,
		from:      from,
		isTypeMod: isTypeMod,
		isValue:   isValue,
	})
}

// readRustPath reads a Rust scoped_identifier or scoped_type_identifier
// into a call with clean "::"-separated segments (turbofish type
// arguments unwrapped) and leading "::" preserved in qualifier.
func readRustPath(n *node, lang *gotreesitter.Language, src []byte) (call, bool) {
	segs, leading, ok := syntax.RustPathSegments(n, lang, src)
	if !ok || len(segs) < 2 {
		return call{}, false
	}
	q := strings.Join(segs[:len(segs)-1], "::")
	if leading {
		q = "::" + q
	}
	return call{
		qualifier: q,
		name:      segs[len(segs)-1],
		path:      true,
	}, true
}

// readRustNode records inline mod ranges, use declarations, and shadowing
// items or bindings from n into f.rs, scoped to its enclosing module.
func readRustNode(f *parsedFile, n *node, t string, lang *gotreesitter.Language, src []byte) {
	rs := f.rs
	ms := rs.enclosingInlineMod(startPos(n))
	if t == "mod_item" && n.ChildByFieldName("body", lang) != nil {
		rs.inlineMods = append(rs.inlineMods, scopeOf(n))
	}

	itemScope := func() (scope, bool) {
		p := f.parent(n)
		if p == nil {
			return scope{}, false
		}
		switch p.Type(lang) {
		case "source_file":
			return scope{}, true
		case "declaration_list":
			if mod := f.parent(p); mod != nil && mod.Type(lang) == "mod_item" {
				return scopeOf(mod), true
			}
			return scope{}, false
		case "block":
			return scopeOf(p), true
		default:
			return scope{}, false
		}
	}

	switch t {
	case "macro_invocation":
		for i := n.NamedChildCount() - 1; i >= 0; i-- {
			if tt := n.NamedChild(i); tt.Type(lang) == "token_tree" {
				rs.macroArgs = append(rs.macroArgs, scopeOf(tt))
				break
			}
		}

	case "use_declaration":
		sc, ok := itemScope()
		if !ok {
			return
		}
		if arg := n.ChildByFieldName("argument", lang); arg != nil {
			readRustUse(rs, ms, sc, arg, nil, false, lang, src)
		}

	case "mod_item", "enum_item", "union_item", "trait_item", "type_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, false)

				// mod _ {}, in a file being written, has no shadow.
				ss := rs.shadows[name.Text(src)]
				if t == "mod_item" && n.ChildByFieldName("body", lang) != nil && len(ss) > 0 {
					ss[len(ss)-1].inline = scopeOf(n)
				}

				if t == "mod_item" && sc == ms {
					md := rustMod{file: n.ChildByFieldName("body", lang) == nil}
					md.path, md.pathAttr = rustModFileAttr(n, lang, src)
					if !md.file {
						md.inline = scopeOf(n)
					}
					rs.addMod(ms, name.Text(src), md)
				}
			}
		}

	case "extern_crate_declaration":
		sc, ok := itemScope()
		if !ok {
			return
		}
		nameNode := n.ChildByFieldName("name", lang)
		if nameNode == nil {
			return
		}
		crateName := nameNode.Text(src)
		local := crateName
		if aliasNode := n.ChildByFieldName("alias", lang); aliasNode != nil {
			local = aliasNode.Text(src)
		}
		if local == "" || local == "_" {
			return
		}
		if crateName == "self" {
			rs.addShadow(ms, sc, pos{}, local, true, false)
			return
		}
		if !syntax.IsIdent(crateName) {
			return
		}
		rs.addUse(ms, sc, local, []string{crateName}, true)

	case "struct_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				// struct S {} has no constructor to call, unlike S(u8).
				body := n.ChildByFieldName("body", lang)
				braced := body != nil && body.Type(lang) == "field_declaration_list"
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, !braced)
			}
		}

	case "function_item", "const_item", "static_item":
		if sc, ok := itemScope(); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), false, true)
			}
		}

	case "type_parameter":
		if sc, ok := rustEnclosingItemScope(f, n, lang); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), true, false)
			}
		}

	case "const_parameter":
		if sc, ok := rustEnclosingItemScope(f, n, lang); ok {
			if name := n.ChildByFieldName("name", lang); name != nil {
				rs.addShadow(ms, sc, pos{}, name.Text(src), false, true)
			}
		}

	case "parameter":
		if p := f.parent(n); p != nil {
			switch p.Type(lang) {
			case "parameters":
				if fn := f.parent(p); fn != nil && fn.Type(lang) == "function_item" {
					if body := fn.ChildByFieldName("body", lang); body != nil {
						sc := scopeOf(body)
						for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
							rs.addShadow(ms, sc, pos{}, name, false, true)
						}
					}
				}
			case "closure_parameters":
				if cl := f.parent(p); cl != nil {
					if body := cl.ChildByFieldName("body", lang); body != nil {
						sc := scopeOf(body)
						for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
							rs.addShadow(ms, sc, pos{}, name, false, true)
						}
					}
				}
			}
		}

	case "closure_parameters":
		cl := f.parent(n)
		if cl == nil {
			return
		}
		body := cl.ChildByFieldName("body", lang)
		if body == nil {
			return
		}
		sc := scopeOf(body)
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.Type(lang) == "parameter" || c.IsExtra() {
				continue
			}
			for _, name := range rustPatternNames(c, lang, src) {
				rs.addShadow(ms, sc, pos{}, name, false, true)
			}
		}

	case "let_declaration":
		if p := f.parent(n); p != nil && p.Type(lang) == "block" {
			sc := scopeOf(p)
			from := endPos(n)
			for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
				rs.addShadow(ms, sc, from, name, false, true)
			}
		}

	case "for_expression":
		if body := n.ChildByFieldName("body", lang); body != nil {
			sc := scopeOf(body)
			for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
				rs.addShadow(ms, sc, pos{}, name, false, true)
			}
		}

	case "let_condition":
		p := f.parent(n)
		for p != nil && p.Type(lang) == "let_chain" {
			p = f.parent(p)
		}
		if p != nil {
			var body *node
			switch p.Type(lang) {
			case "if_expression":
				body = p.ChildByFieldName("consequence", lang)
			case "while_expression":
				body = p.ChildByFieldName("body", lang)
			case "match_pattern":
				body = f.parent(p) // a guard's: to the end of the arm
			}
			if body != nil {
				// Start after the let_condition so later && operands in a
				// let_chain and the body are shadowed, but not its own
				// initializer or the else branch.
				sc := scope{start: endPos(n), end: endPos(body)}
				for _, name := range rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src) {
					rs.addShadow(ms, sc, pos{}, name, false, true)
				}
			}
		}

	case "match_arm":
		if pat := rustArmPattern(n, lang); pat != nil {
			sc := scopeOf(n)
			from := endPos(pat) // before the guard, which sees its names
			for _, name := range rustPatternNames(pat, lang, src) {
				rs.addShadow(ms, sc, from, name, false, true)
			}
		}
	}
}

// rustArmPattern returns the pattern of the match arm n without its guard,
// which the grammar keeps in one node with it. The pattern may be an
// unnamed node (_), so the first named child could be the guard.
func rustArmPattern(n *node, lang *gotreesitter.Language) *node {
	pat := n.ChildByFieldName("pattern", lang)
	if pat == nil {
		return nil
	}

	for i := 0; i < pat.ChildCount(); i++ {
		if c := pat.Child(i); !c.IsExtra() {
			return c
		}
	}

	return nil
}

// rustEnclosingItemScope returns the scope of the innermost item around n
// that owns generic type or const parameters.
func rustEnclosingItemScope(f *parsedFile, n *node, lang *gotreesitter.Language) (scope, bool) {
	for p := f.parent(n); p != nil; p = f.parent(p) {
		switch p.Type(lang) {
		case "function_item", "impl_item", "struct_item", "enum_item", "union_item", "trait_item", "type_item":
			return scopeOf(p), true
		}
	}
	return scope{}, false
}

// readRustUse expands a Rust use tree n under prefix and leading into
// rs.uses and rs.globs for scope sc within module ms.
func readRustUse(rs *rustModule, ms, sc scope, n *node, prefix []string, leading bool, lang *gotreesitter.Language, src []byte) {
	if n == nil {
		return
	}
	switch n.Type(lang) {
	case "identifier":
		name := n.Text(src)
		segs := append(slices.Clone(prefix), name)
		rs.addUse(ms, sc, name, segs, leading)

	case "self":
		if len(prefix) > 0 {
			rs.addUse(ms, sc, prefix[len(prefix)-1], prefix, leading)
		}

	case "crate", "super":
		segs := append(slices.Clone(prefix), n.Text(src))
		rs.addUse(ms, sc, n.Text(src), segs, leading)

	case "scoped_identifier":
		ps, lead, ok := syntax.RustPathSegments(n, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		if len(segs) > 1 && segs[len(segs)-1] == "self" {
			segs = segs[:len(segs)-1]
		}
		rs.addUse(ms, sc, segs[len(segs)-1], segs, leading || lead)

	case "use_as_clause":
		aliasNode := n.ChildByFieldName("alias", lang)
		pathNode := n.ChildByFieldName("path", lang)
		if aliasNode == nil || pathNode == nil {
			return
		}
		alias := aliasNode.Text(src)
		if alias == "_" {
			return
		}
		if pathNode.Type(lang) == "self" {
			if len(prefix) > 0 {
				rs.addUse(ms, sc, alias, prefix, leading)
			}
			return
		}
		ps, lead, ok := syntax.RustPathSegments(pathNode, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		rs.addUse(ms, sc, alias, segs, leading || lead)

	case "use_list":
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() {
				continue
			}
			readRustUse(rs, ms, sc, c, prefix, leading, lang, src)
		}

	case "scoped_use_list":
		list := n.ChildByFieldName("list", lang)
		if list == nil {
			return
		}
		p := n.ChildByFieldName("path", lang)
		if p == nil {
			// Leading "::" use list: use ::{a::b, c::*};
			readRustUse(rs, ms, sc, list, prefix, true, lang, src)
			return
		}
		ps, lead, ok := syntax.RustPathSegments(p, lang, src)
		if !ok {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		readRustUse(rs, ms, sc, list, segs, leading || lead, lang, src)

	case "use_wildcard":
		segs := slices.Clone(prefix)
		lead := leading
		okPath := true
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() {
				continue
			}
			ps, pLead, ok := syntax.RustPathSegments(c, lang, src)
			if !ok {
				okPath = false
			} else {
				segs = append(segs, ps...)
				lead = lead || pLead
			}
			break
		}
		depth := 0
		if okPath {
			depth = rustSuperGlobDepth(segs, lead)
		}
		rs.globs = append(rs.globs, rustGlob{
			modScope:   ms,
			scope:      sc,
			superDepth: depth,
		})
	}
}

// rustPatternNames returns the local value identifiers bound by a Rust
// pattern node, ignoring "_" and type paths.
func rustPatternNames(n *node, lang *gotreesitter.Language, src []byte) []string {
	if n == nil {
		return nil
	}
	switch n.Type(lang) {
	case "identifier", "shorthand_field_identifier":
		if name := n.Text(src); name != "_" {
			return []string{name}
		}
		return nil
	case "scoped_identifier", "const_block", "integer_literal", "float_literal", "string_literal", "raw_string_literal", "char_literal", "boolean_literal", "remaining_field_pattern":
		return nil
	case "struct_pattern", "tuple_struct_pattern":
		typeNode := n.ChildByFieldName("type", lang)
		var out []string
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() || (typeNode != nil && c.StartByte() == typeNode.StartByte()) {
				continue
			}
			out = append(out, rustPatternNames(c, lang, src)...)
		}
		return out
	case "field_pattern":
		if p := n.ChildByFieldName("pattern", lang); p != nil {
			return rustPatternNames(p, lang, src)
		}
		return rustPatternNames(n.ChildByFieldName("name", lang), lang, src)
	case "captured_pattern":
		var out []string
		out = append(out, rustPatternNames(n.ChildByFieldName("name", lang), lang, src)...)
		out = append(out, rustPatternNames(n.ChildByFieldName("pattern", lang), lang, src)...)
		return out
	case "tuple_pattern", "mut_pattern", "ref_pattern", "reference_pattern", "slice_pattern", "or_pattern", "parenthesized_expression":
		var out []string
		for i := 0; i < n.NamedChildCount(); i++ {
			if c := n.NamedChild(i); !c.IsExtra() {
				out = append(out, rustPatternNames(c, lang, src)...)
			}
		}
		return out
	default:
		return nil
	}
}

// maxRustAliasHops caps how many chained use aliases are followed.
const maxRustAliasHops = 8

// rustLibraryCall reports whether c, a Rust call in f, calls a function
// or associated function of a crates.io crate.
func (r *related) rustLibraryCall(f *parsedFile, c call) (library.Call, bool) {
	lc, exact, _ := r.resolveRustCall(f, c)
	return lc, exact
}

// rustExcludedFromRelated reports whether Related must leave out Rust call
// c: either it resolves to a crates.io library call or a standard-library
// root (std, core, alloc), or it is an unprefixed path call (or
// crate/std-rooted use target) starting with one that an in-scope glob
// made unknown.
func (r *related) rustExcludedFromRelated(f *parsedFile, c call) bool {
	_, _, excludeRelated := r.resolveRustCall(f, c)
	return excludeRelated
}

// rustIsExcludedRoot reports whether root names a crates.io dependency
// of from's package or a standard-library root (std, core, alloc) that
// Related leaves out.
func (r *related) rustIsExcludedRoot(from, root string) bool {
	if rustStdRelatedCrates[root] {
		return r.cargoLookup().AllowsStdRoot(from)
	}
	_, ok := r.cargoLookup().Crate(from, root)
	return ok
}

// resolveRustCall classifies Rust call c in f. exact is true when c is a
// confirmed crates.io library call. excludeRelated is true when Related
// must leave c out: confirmed crates.io library calls, calls whose root
// resolves to std/core/alloc, and unprefixed path calls or use targets
// starting with a crates.io dependency or std/core/alloc root that an
// in-scope glob prevented from resolving exactly.
func (r *related) resolveRustCall(f *parsedFile, c call) (lc library.Call, exact, excludeRelated bool) {
	if f.rs == nil {
		return library.Call{}, false, false
	}
	p := pos{c.line, c.col}
	ms := f.rs.enclosingInlineMod(p)
	// Method calls (x.f()) are unknown: Rust values aren't typed.
	if c.qualifier != "" && !c.path {
		return library.Call{}, false, false
	}

	written := c.name
	var segments []string
	leadingColon := false
	if c.qualifier != "" {
		written = c.qualifier + "::" + c.name
		q := c.qualifier
		if rest, ok := strings.CutPrefix(q, "::"); ok {
			leadingColon = true
			q = rest
		}
		segments = append(strings.Split(q, "::"), c.name)
	} else {
		segments = []string{c.name}
	}

	for _, s := range segments {
		if !syntax.IsIdent(s) {
			return library.Call{}, false, false
		}
	}

	var resolved []string
	usedLeading := leadingColon
	if leadingColon {
		if len(segments) < 2 {
			return library.Call{}, false, false
		}
		resolved = segments
	} else {
		first := segments[0]
		if rustRepoPrefixes[first] {
			return library.Call{}, false, false
		}
		wantValue := len(segments) == 1 && !c.structLit

		res, lead, useScope, fromUse, globBlocked, ok := f.rs.resolveFirst(ms, first, p, wantValue)
		if !ok {
			if globBlocked && !wantValue && r.rustIsExcludedRoot(f.path, first) {
				return library.Call{}, false, true
			}
			return library.Call{}, false, false
		}
		if fromUse {
			usedLeading = lead
			resolved = append(slices.Clone(res), segments[1:]...)
			seen := map[string]bool{first: true}
			hops := 0
			for !usedLeading && len(resolved) > 0 {
				cur := resolved[0]
				if rustRepoPrefixes[cur] {
					break
				}
				nextSegs, nextLead, nextScope, nextFromUse, aliasGlobBlocked, ok := f.rs.resolveUseAlias(ms, useScope, cur)
				if !ok {
					if aliasGlobBlocked && len(resolved) >= 2 && r.rustIsExcludedRoot(f.path, cur) {
						return library.Call{}, false, true
					}
					return library.Call{}, false, false
				}
				if !nextFromUse {
					break
				}
				if len(nextSegs) == 1 && nextSegs[0] == cur {
					usedLeading = usedLeading || nextLead
					break
				}
				if seen[cur] || hops >= maxRustAliasHops {
					return library.Call{}, false, false
				}
				seen[cur] = true
				hops++
				resolved = append(slices.Clone(nextSegs), resolved[1:]...)
				usedLeading = nextLead
				useScope = nextScope
			}
		} else {
			resolved = segments
		}
	}

	if len(resolved) < 2 {
		return library.Call{}, false, false
	}
	crateIdent := resolved[0]
	if rustRepoPrefixes[crateIdent] {
		return library.Call{}, false, false
	}

	// A module/type item of the same name at the enclosing module's root
	// shadows a crate or std path unless written with a leading "::".
	if !usedLeading && f.rs.hasModRootTypeMod(ms, crateIdent) {
		return library.Call{}, false, false
	}

	if manifest.RustStdCrates[crateIdent] {
		return library.Call{}, false, rustStdRelatedCrates[crateIdent] && r.cargoLookup().AllowsStdRoot(f.path)
	}

	pkg, ok := r.cargoLookup().Crate(f.path, crateIdent)
	if !ok {
		return library.Call{}, false, false
	}

	typ := ""
	if len(resolved) >= 3 && capitalized(resolved[len(resolved)-2]) && !capitalized(resolved[len(resolved)-1]) {
		typ = resolved[len(resolved)-2]
		if rustPreludeTraitMethods[resolved[len(resolved)-1]] {
			return library.Call{}, false, false
		}
	}

	return library.Call{
		Call:          written,
		Lang:          "rust",
		Package:       pkg,
		Method:        false,
		Type:          typ,
		RustPath:      strings.Join(resolved[1:], "::"),
		RustStructLit: c.structLit,
	}, true, true
}

// rustScopeContains reports whether p lies within sc (a zero scope
// covers the whole file).
func rustScopeContains(sc scope, p pos) bool {
	if sc == (scope{}) {
		return true
	}
	if p.line == 0 {
		return false
	}
	return sc.contains(p)
}

// rustScopeStrictlyInside reports whether inner is strictly nested inside
// outer, treating a zero scope as the enclosing file top level.
func rustScopeStrictlyInside(inner, outer scope) bool {
	if outer == (scope{}) {
		return inner != (scope{})
	}
	if inner == (scope{}) || inner == outer {
		return false
	}
	return outer.contains(inner.start) && outer.contains(inner.end)
}

// rustScopeEncloses reports whether outer equals or encloses inner.
func rustScopeEncloses(outer, inner scope) bool {
	return outer == inner || rustScopeStrictlyInside(inner, outer)
}

// hasModRootTypeMod reports whether name is declared as a type or module
// at the root of module ms, shadowing a crate of the same name.
func (m *rustModule) hasModRootTypeMod(ms scope, name string) bool {
	for _, s := range m.shadows[name] {
		if s.modScope == ms && s.scope == ms && s.isTypeMod {
			return true
		}
	}
	return false
}

// hidden reports whether an item or local of module ms hides, at p, the
// name that the items of scope sc declare: one of a scope nested in sc, or
// a let of sc itself. A let is taken to hide it in function items nested
// after it too, which can't see it: a call there is left out.
func (m *rustModule) hidden(ms scope, name string, p pos, sc scope, wantValue bool) bool {
	return slices.ContainsFunc(m.shadows[name], func(s rustShadow) bool {
		if s.modScope != ms || (wantValue && !s.isValue) || (!wantValue && !s.isTypeMod) || !rustScopeContains(s.scope, p) {
			return false
		}

		if s.from != (pos{}) {
			return s.from.atOrBefore(p) && rustScopeEncloses(sc, s.scope)
		}

		return rustScopeStrictlyInside(s.scope, sc)
	})
}

// rebound is hidden, counting the use declarations of scopes nested in sc
// too: those of the name, and any glob, which may bring it.
func (m *rustModule) rebound(ms scope, name string, p pos, sc scope, wantValue bool) bool {
	nearer := func(modScope, s scope) bool {
		return modScope == ms && s.contains(p) && rustScopeStrictlyInside(s, sc)
	}

	return m.hidden(ms, name, p, sc, wantValue) ||
		slices.ContainsFunc(m.uses[name], func(u rustUse) bool { return nearer(u.modScope, u.scope) }) ||
		slices.ContainsFunc(m.globs, func(g rustGlob) bool { return nearer(g.modScope, g.scope) })
}

// pathLeadsTo reports whether segs, the module part of a path written at
// p, leads to the inline module want through self, super and inline
// modules. One through a use or from the crate root isn't followed.
func (m *rustModule) pathLeadsTo(p pos, segs []string, want scope) bool {
	ms := m.enclosingInlineMod(p)
	if segs[0] != "self" && segs[0] != "super" {
		return slices.ContainsFunc(m.shadows[segs[0]], func(s rustShadow) bool {
			return s.modScope == ms && s.inline != (scope{}) && rustScopeContains(s.scope, p) &&
				!m.rebound(ms, segs[0], p, s.scope, false) && m.modPathIs(s.inline, segs[1:], want)
		})
	}

	if segs[0] == "self" {
		segs = segs[1:]
	}
	for len(segs) > 0 && segs[0] == "super" {
		parent, ok := m.parentInlineMod(ms)
		if !ok {
			return false
		}
		ms, segs = parent, segs[1:]
	}

	return m.modPathIs(ms, segs, want)
}

// modPathIs reports whether segs, names of inline modules each declared
// at the root of the one before, lead from module ms to want.
func (m *rustModule) modPathIs(ms scope, segs []string, want scope) bool {
	if len(segs) == 0 {
		return ms == want
	}

	return slices.ContainsFunc(m.shadows[segs[0]], func(s rustShadow) bool {
		return s.modScope == ms && s.scope == ms && s.inline != (scope{}) && m.modPathIs(s.inline, segs[1:], want)
	})
}

const (
	rustGlobActive uint8 = 1
	rustGlobAbsent uint8 = 2
)

// globMayProvide reports whether wildcard use g could introduce name in
// the requested namespace. Opaque globs (crate globs or super::* chains
// that escape the file) always return true; same-file super::...::*
// globs return true only when the target parent module declares, imports,
// or transitively glob-imports something that could provide name.
// state tracks active recursion frames (cycle guard) and modules already
// proved unable to provide name (avoiding exponential re-walks).
func (m *rustModule) globMayProvide(g rustGlob, name string, wantValue bool, state map[scope]uint8) bool {
	if g.superDepth <= 0 {
		return true
	}
	target, ok := m.superTarget(g.modScope, g.superDepth)
	if !ok {
		return true
	}
	switch state[target] {
	case rustGlobActive:
		return true
	case rustGlobAbsent:
		return false
	}
	state[target] = rustGlobActive

	for _, s := range m.shadows[name] {
		if s.modScope != target || s.scope != target {
			continue
		}
		if (wantValue && s.isValue) || (!wantValue && s.isTypeMod) {
			return true
		}
	}

	for _, u := range m.uses[name] {
		if u.modScope == target && u.scope == target {
			return true
		}
	}

	for _, pg := range m.globs {
		if pg.modScope == target && pg.scope == target && m.globMayProvide(pg, name, wantValue, state) {
			return true
		}
	}

	state[target] = rustGlobAbsent
	return false
}

// resolveFirst resolves the leading identifier of a Rust path at p within
// module ms. It returns (useSegments, leadingColon, useScope, fromUse,
// globBlocked, ok). ok is false when shadowed, ambiguous, or possibly
// introduced by an in-scope glob use; globBlocked is true only in the
// glob case.
func (m *rustModule) resolveFirst(ms scope, name string, p pos, wantValue bool) (segs []string, leading bool, useScope scope, fromUse, globBlocked, ok bool) {
	// Innermost matching shadow in ms.
	hasShadow := false
	var shadowScope scope
	for _, s := range m.shadows[name] {
		if s.modScope != ms {
			continue
		}
		matchNS := (wantValue && s.isValue) || (!wantValue && s.isTypeMod)
		if !matchNS || !rustScopeContains(s.scope, p) {
			continue
		}
		if s.from != (pos{}) && (p.line == 0 || !s.from.atOrBefore(p)) {
			continue
		}
		if !hasShadow || rustScopeStrictlyInside(s.scope, shadowScope) {
			shadowScope = s.scope
			hasShadow = true
		}
	}

	// Innermost matching explicit use(s) in ms.
	var bestUses []rustUse
	for _, u := range m.uses[name] {
		if u.modScope != ms || !rustScopeContains(u.scope, p) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(u.scope, useScope) {
			useScope = u.scope
			bestUses = []rustUse{u}
		} else if u.scope == useScope {
			bestUses = append(bestUses, u)
		}
	}

	// Shadow at same or inner scope beats explicit use.
	if hasShadow && (len(bestUses) == 0 || !rustScopeStrictlyInside(useScope, shadowScope)) {
		return nil, false, scope{}, false, false, false
	}

	// Any in-scope glob that could supply name without an explicit use (or
	// strictly inside the explicit use's scope) makes both unqualified and
	// unprefixed path calls unknown.
	globState := map[scope]uint8{ms: rustGlobActive}
	for _, g := range m.globs {
		if g.modScope != ms || !rustScopeContains(g.scope, p) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(g.scope, useScope) {
			if m.globMayProvide(g, name, wantValue, globState) {
				return nil, false, scope{}, false, true, false
			}
		}
	}

	if len(bestUses) == 0 {
		return nil, false, scope{}, false, false, true
	}

	first := bestUses[0]
	for _, u := range bestUses[1:] {
		if u.leadingColon != first.leadingColon || !slices.Equal(u.segments, first.segments) {
			return nil, false, scope{}, false, false, false
		}
	}
	return first.segments, first.leadingColon, useScope, true, false, true
}

// resolveUseAlias resolves the leading segment of a use target in the
// type/module namespace at or enclosing sc within module ms. globBlocked
// is true when an in-scope glob may introduce name.
func (m *rustModule) resolveUseAlias(ms, sc scope, name string) (segs []string, leading bool, useScope scope, fromUse, globBlocked, ok bool) {
	hasShadow := false
	var shadowScope scope
	for _, s := range m.shadows[name] {
		if s.modScope != ms || !s.isTypeMod || !rustScopeEncloses(s.scope, sc) {
			continue
		}
		if !hasShadow || rustScopeStrictlyInside(s.scope, shadowScope) {
			shadowScope = s.scope
			hasShadow = true
		}
	}

	var bestUses []rustUse
	for _, u := range m.uses[name] {
		if u.modScope != ms || !rustScopeEncloses(u.scope, sc) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(u.scope, useScope) {
			useScope = u.scope
			bestUses = []rustUse{u}
		} else if u.scope == useScope {
			bestUses = append(bestUses, u)
		}
	}

	if hasShadow && (len(bestUses) == 0 || !rustScopeStrictlyInside(useScope, shadowScope)) {
		return nil, false, scope{}, false, false, false
	}

	globState := map[scope]uint8{ms: rustGlobActive}
	for _, g := range m.globs {
		if g.modScope != ms || !rustScopeEncloses(g.scope, sc) {
			continue
		}
		if len(bestUses) == 0 || rustScopeStrictlyInside(g.scope, useScope) {
			if m.globMayProvide(g, name, false, globState) {
				return nil, false, scope{}, false, true, false
			}
		}
	}

	if len(bestUses) == 0 {
		return nil, false, scope{}, false, false, true
	}

	first := bestUses[0]
	for _, u := range bestUses[1:] {
		if u.leadingColon != first.leadingColon || !slices.Equal(u.segments, first.segments) {
			return nil, false, scope{}, false, false, false
		}
	}
	return first.segments, first.leadingColon, useScope, true, false, true
}
