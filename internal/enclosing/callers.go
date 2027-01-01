package enclosing

import (
	"cmp"
	"fmt"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
	"github.com/odvcencio/gotreesitter"
)

// callers returns the declarations that call d, production code first;
// test code only when nothing else calls it. Callers skip reports (the diff
// shows them) are left out first, so they take no other caller's place;
// so are those merge takes (already pieces, which then say they call d). The closest are shown first (see closeness), up
// to maxCallers, labelled with how many there are.
// With more than maxCallSites call sites, or d's name in more than
// maxGrepFiles files (see wideGrep), only callers whose call reaches d (see
// reaches) are kept.
func (r *related) callers(d decl, skip func(p string, start, end int) bool, merge func(pc piece.Piece, callee string) bool) []piece.Piece {
	from := r.files[d.path]
	paths := []string{d.path} // a local function's callers are in its scope
	if !d.local {
		paths = r.grep(d.name, from.spec.globs)
	}

	// A default import may give d any name: the files importing its
	// module are searched too, importAliases telling which import it.
	for _, p := range r.defaultImporters(d, from) {
		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	wide := false

	if len(paths) == 0 {
		paths = r.wideGrep(d, from)
		wide = len(paths) > 0
	}

	start, end := wordBounds(from.spec.family)
	// The name is the first group: start matches the character before it.
	pattern := start + `(` + regexp.QuoteMeta(d.name) + `)` + typeArgs(from.spec.family) + `\(`
	if from.spec.family == famJS && isComponent(call{name: d.name}) {
		pattern += `|<(?:[` + syntax.IdentChars + `$]+\.)*` + regexp.QuoteMeta(d.name) + end // rendered: <Badge />
	}

	callRe := regexp.MustCompile(pattern)

	// A method of an object passed to a library is called only on what
	// comes from that call.
	library := r.libraryObject(d)

	var prod, test []*callSite
	sites := 0
	for _, p := range paths {
		f := r.file(p, false)
		if f == nil {
			continue
		}
		// import { Badge as StatusBadge }: <StatusBadge />, StatusBadge().
		var aliasRe *regexp.Regexp
		aliases := r.importAliases(f, d)
		if len(aliases) > 0 {
			var alts []string
			for _, a := range aliases {
				q := regexp.QuoteMeta(a)
				alts = append(alts, start+q+typeArgs(from.spec.family)+`\(`, `<`+q+end)
			}
			aliasRe = regexp.MustCompile(strings.Join(alts, "|"))
		}

		seen := map[int]*callSite{}
		for i := range f.lines {
			n := i + 1
			line := f.code(n)
			// The pattern misses a call whose ( is on the next line and a
			// Rust turbofish (render::<u8>()), which the parse finds. In
			// JavaScript the parse decides: the pattern also matches tag
			// prefixes (<Badge.Icon />, <Badge-icon />), type arguments
			// (Array<Badge>), comparisons and one-line method definitions
			// (api = { fixtures() {} }). In Rust, the parsed calls and
			// those in a macro's arguments do (see rustCallsOf): a struct
			// literal of the name isn't a call.
			parsed := f.callsName(n, d.name) || f.usesAlias(n, aliases)
			var named bool
			switch {
			case f.ts != nil:
				named = parsed
			case f.rs != nil:
				named = len(f.rustCallsOf(n, append([]string{d.name}, aliases...)...)) > 0
			case f.py != nil:
				named = parsed || callRe.MatchString(line)
			default:
				named = callRe.MatchString(line) || (aliasRe != nil && aliasRe.MatchString(line) && f.usesAlias(n, aliases))
			}

			if !named || f.signatures[n] {
				continue // no call of d's name, or a declaration's signature
			}

			if p == d.path && d.start <= n && n <= d.end {
				continue // d's own body
			}

			if d.local && !f.callsLocal(n, d) {
				continue // another value of a local function's name
			}

			if library != nil && !r.callsLibraryObject(f, n, d, library) {
				continue // another value's method of the name
			}

			if r.otherReceiver(f, n, d) || r.otherFunction(f, n, d, aliases) {
				continue // a same-named method or imported function
			}

			enc, ok := f.enclosing(n)
			key := enc.start
			if !ok {
				// Outside any declaration: a file's top level, a test
				// framework's callbacks. The file stands for the caller.
				enc, key = decl{name: path.Base(p), start: 1, end: len(f.lines)}, 0
			} else if enc.name == d.name && enc.start == n {
				continue
			} else if fd, ok := enc.fieldAt(n, callPositions(f, n, d.name, aliases)); ok {
				enc, key = fd, fd.start // an NgRx effect: the field calls d
			}

			if s := seen[key]; s != nil {
				s.lines = append(s.lines, n)
				continue
			}

			s := &callSite{enc: enc, f: f, lines: []int{n}, aliases: aliases, file: !ok, proven: library != nil}
			seen[key] = s
			sites++

			if diffs.IsTestPath(p) {
				test = append(test, s)
			} else {
				prod = append(prod, s)
			}
		}
	}
	// A component's template calls its methods by bare name.
	if tf, enc, lines, ok := r.templateCaller(d); ok {
		prod = append([]*callSite{{enc: enc, f: tf, lines: lines, file: true, proven: true}}, prod...) // its own file's first
		sites++
	}

	// Past maxGrepFiles, most matches are same-named functions of other
	// packages (Intl.NumberFormat's format, prettier's), however few.
	over := sites > maxCallSites || wide

	var out []piece.Piece
	for _, c := range r.callerPieces(d, prod, test, over, skip, merge) {
		out = append(out, c.Piece)
	}

	return out
}

// callSite is a calling declaration and its lines that name a changed
// function. Past maxCallSites, the first that reaches it stands for it;
// otherwise the first.
type callSite struct {
	enc     decl
	f       *parsedFile
	lines   []int
	aliases []string
	// file reports calls outside any declaration: enc is the file.
	file bool
	// through is the interface a Go call is made through, if any.
	through string
	// proven reports a caller found by what reaches d, not by its name:
	// a component's template, or a call on what a library made of d's
	// object. It is kept past maxCallSites.
	proven bool
}

// takeTurns returns the pieces of each list, the first of each list first,
// then the second of each, and so on.
func takeTurns(each [][]piece.Piece) []piece.Piece {
	var out []piece.Piece
	for rank, more := 0, true; more; rank++ {
		more = false
		for _, ps := range each {
			if rank < len(ps) {
				out = append(out, ps[rank])
				more = true
			}
		}
	}

	return out
}

// callerPiece is a caller's piece, and whether it calls through an
// interface.
type callerPiece struct {
	piece.Piece
	through bool
}

// callerPieces returns the pieces showing the callers of d at sites,
// production code's, direct ones first then the closest, at most
// maxCallers; past maxCallSites (over), only those that reach d. One
// test's shows when no production caller calls d directly: a call
// through an interface is weaker evidence than a direct one.
func (r *related) callerPieces(
	d decl,
	prod, test []*callSite,
	over bool,
	skip func(p string, start, end int) bool,
	merge func(pc piece.Piece, callee string) bool,
) []callerPiece {
	out := r.orderedCallers(d, prod, over, skip, merge)

	direct := slices.ContainsFunc(out, func(c callerPiece) bool {
		return !c.through
	})

	if len(out) > maxCallers {
		for i := range maxCallers {
			out[i].Label += fmt.Sprintf("; %d of %d callers", maxCallers, len(out))
		}
		out = out[:maxCallers]
	}

	if direct {
		return out
	}

	tests := r.orderedCallers(d, test, over, skip, merge)
	if len(tests) == 0 {
		return out
	}

	first := tests[0]
	if len(tests) > 1 {
		first.Label += fmt.Sprintf("; 1 of %d callers", len(tests))
	}

	return append(out, first)
}

// orderedCallers returns the pieces of the callers of d at sites, direct
// calls before calls through an interface, then the closest to d first;
// past maxCallSites (over), only those that reach d.
func (r *related) orderedCallers(
	d decl,
	sites []*callSite,
	over bool,
	skip func(p string, start, end int) bool,
	merge func(pc piece.Piece, callee string) bool,
) []callerPiece {
	var out []callerPiece
	for _, s := range sites {
		n := s.lines[0]
		if over && !s.proven {
			i := slices.IndexFunc(s.lines, func(n int) bool {
				return r.reaches(s.f, n, d, s.aliases)
			})
			if i < 0 {
				continue
			}
			n = s.lines[i]
		}

		pc := callerPieceAt(s, d, n)
		if skip(pc.Path, pc.Start, pc.End) || merge(pc, d.name) {
			continue
		}

		out = append(out, callerPiece{Piece: pc, through: s.through != ""})
	}

	slices.SortStableFunc(out, func(a, b callerPiece) int {
		if a.through != b.through {
			if a.through {
				return 1
			}
			return -1
		}

		return cmp.Compare(closeness(d.path, b.Path), closeness(d.path, a.Path))
	})

	return out
}

// callerPieceAt returns the piece of the caller s of d, calling it on line
// n: the whole caller, or the lines around the call of a long one.
func callerPieceAt(s *callSite, d decl, n int) piece.Piece {
	enc := s.enc
	pc := piece.Piece{
		Path:  s.f.path,
		Start: enc.start,
		End:   enc.end,
		Label: fmt.Sprintf("%s calls %s", enc.name, d.name),
	}

	if s.through != "" {
		pc.Label += " through " + s.through
	}

	if enc.end-enc.start+1 <= maxCallerLines {
		return pc
	}

	pc.Start = max(enc.start, n-callerWindow)
	pc.End = min(enc.end, n+callerWindow)
	pc.Label += "; lines around the call"

	if !s.file {
		pc.Label += fmt.Sprintf(", %s is lines %d-%d", enc.name, enc.start, enc.end)
	}

	return pc
}

// inExport reports whether the declaration n is exported: a TypeScript
// namespace's function, which others may call as a member.
func inExport(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Type(lang) {
		case "export_statement":
			return true
		case "lexical_declaration", "variable_declaration":
		default:
			return false
		}
	}
	return false
}

// directive is a Python nonlocal statement: the function it is in, and
// where it starts.
type directive struct {
	scope scope
	at    pos
}

// appendTo appends v to m[k], making m if needed.
func appendTo[V any](m map[string][]V, k string, v ...V) map[string][]V {
	if m == nil {
		m = map[string][]V{}
	}
	m[k] = append(m[k], v...)
	return m
}

// localFunction returns the local function (see decl.local) a bare
// TypeScript or Python call c of f names: the only binding of its name
// there, not assigned again. nil when c names anything else.
func (f *parsedFile) localFunction(c call) *decl {
	if c.qualifier != "" || c.line == 0 || (f.ts == nil && f.py == nil) {
		return nil
	}

	b, n := f.nearest(c.name, pos{c.line, c.col})
	if n != 1 || slices.ContainsFunc(f.assigns[c.name], func(at pos) bool {
		o, k := f.nearest(c.name, at)
		return k > 0 && o.scope == b.scope
	}) {
		return nil
	}

	for i, d := range f.decls {
		if d.local && d.callable && d.name == c.name && d.at == b.at {
			return &f.decls[i]
		}
	}

	return nil
}

// boundLocally reports whether f binds the function d in a function or
// block (see readBindings), and not, through a Python global statement,
// in the module.
func (f *parsedFile) boundLocally(d decl) bool {
	for _, b := range f.bindings[d.name] {
		if b.at == d.at && !slices.Contains(f.globals[d.name], b.scope) {
			return true
		}
	}
	return false
}

// callsLocal reports whether line n of f calls the local function d: a
// bare call of its name whose innermost binding is d's own. A parameter or
// variable of the name in a scope between, or a block's binding outside
// that block, is another value; so is the name where a scope binds it more
// than once (a Python helper = None before def helper), which can't be told,
// unless the other binding is a del after the call.
func (f *parsedFile) callsLocal(n int, d decl) bool {
	if f.path != d.path {
		return false
	}
	for _, c := range f.uses[n] {
		if c.name != d.name || c.qualifier != "" {
			continue
		}

		var inner []binding
		at := pos{c.line, c.col}
		for _, b := range f.resolvedBindings(d.name) {
			switch {
			case !b.scope.contains(at):
			case len(inner) == 0 || b.scope.inside(inner[0].scope):
				inner = []binding{b}
			case b.scope == inner[0].scope:
				inner = append(inner, b)
			}
		}

		// A del after the call binds no other value: the call reaches the
		// def or fails. A del alone still makes the name the scope's own.
		if slices.ContainsFunc(inner, func(b binding) bool { return !b.pyDel }) {
			inner = slices.DeleteFunc(inner, func(b binding) bool { return b.pyDel && at.atOrBefore(b.at) })
		}

		if len(inner) > 0 && !slices.ContainsFunc(inner, func(b binding) bool { return b.at != d.at }) {
			return true
		}
	}
	return false
}

// resolvedBindings returns the bindings of name callsLocal reads: f's,
// with Python nonlocal statements resolved (see resolveNonlocals).
func (f *parsedFile) resolvedBindings(name string) []binding {
	if bs, ok := f.resolved[name]; ok {
		return bs
	}
	return f.bindings[name]
}

// resolveNonlocals records, for each name a Python nonlocal statement
// names, its bindings with the writes in that statement's function (an
// assignment, a def, a del) moved to the function it refers to: the
// innermost around it that binds the name itself. The statement binds
// nothing.
func (f *parsedFile) resolveNonlocals() {
	for name, dirs := range f.nonlocals {
		stmts, nonlocal := map[directive]bool{}, map[scope]bool{}
		for _, d := range dirs {
			stmts[d], nonlocal[d.scope] = true, true
		}
		var own []binding
		for _, b := range f.bindings[name] {
			if !stmts[directive{b.scope, b.at}] {
				own = append(own, b)
			}
		}
		out := slices.Clone(own)
		for i, b := range out {
			if !nonlocal[b.scope] {
				continue
			}
			var target *scope
			for _, o := range own {
				// inside compares nested scopes only: an earlier sibling
				// starts first too.
				encloses := o.scope != b.scope && o.scope.contains(b.scope.start) && o.scope.contains(b.scope.end)
				if !nonlocal[o.scope] && encloses && (target == nil || o.scope.inside(*target)) {
					target = &o.scope
				}
			}
			if target != nil {
				out[i].scope = *target
			}
		}
		f.resolved = appendTo(f.resolved, name, out...)
	}
}

// wideGrep returns the files naming d when there are more than
// maxGrepFiles, which grep leaves out, up to maxCallerGrepFiles, and reads
// them. Only for a function whose callers reaches can check: callers then
// keeps only those, so the many same-named functions elsewhere stay out.
func (r *related) wideGrep(d decl, from *parsedFile) []string {
	if !d.callable || d.owner != "" || !d.topLevel || (from.ts == nil && from.py == nil) {
		return nil
	}
	paths, err := r.repo.Grep(r.ctx, d.name, from.spec.globs...)
	if err != nil {
		return nil
	}
	paths = slices.DeleteFunc(paths, r.ignored)
	if len(paths) <= maxGrepFiles || len(paths) > maxCallerGrepFiles {
		return nil // nothing grep left out, or too many to read
	}
	r.parseAll(paths)
	return paths
}

// reaches reports whether line n of f provably calls d: a TypeScript or
// Python top-level function's call that f's imports resolve to d, or that
// is bare in d's own file; a TypeScript or Python method's call on a
// receiver whose type finds d first (see methodReaches); a Rust top-level
// module function's call whose repository path leads to d (see
// rustPathReaches).
// Calls Bark can't follow (CommonJS require, a star import) don't.
func (r *related) reaches(f *parsedFile, n int, d decl, aliases []string) bool {
	switch {
	case !d.callable:
		return false

	case f.rs != nil:
		return d.rustModuleFn() && slices.ContainsFunc(f.rustCallsOf(n, append([]string{d.name}, aliases...)...), func(c call) bool {
			reaches, _ := r.rustPathReaches(f, c, d)
			return reaches
		})

	case f.ts == nil && f.py == nil:
		return false

	case d.owner != "":
		return r.methodReaches(f, n, d)

	case !d.topLevel:
		return false
	}

	for _, c := range f.uses[n] {
		if c.name != d.name && !slices.Contains(aliases, c.name) {
			continue
		}

		if f.py != nil && (c.qualifier == "self" || c.qualifier == "cls") {
			continue
		}

		if f.path == d.path && c.qualifier == "" {
			return true
		}

		if ds, ok := r.resolveImport(c, f); ok && slices.ContainsFunc(ds, d.same) {
			return true
		}
	}

	return false
}

// callPositions returns where the calls of name, or of one of aliases, on
// line n of f start.
func callPositions(f *parsedFile, n int, name string, aliases []string) []pos {
	var out []pos
	for _, c := range f.uses[n] {
		if c.line > 0 && (c.name == name || slices.Contains(aliases, c.name)) {
			out = append(out, pos{c.line, c.col})
		}
	}

	return out
}

// defaultImporters returns, when d is its TypeScript module's default
// export, the files naming the module's file (import Status from
// './badge'), as far as grep keeps them (see capGrep). An import of a
// directory's index (from '.') or through a path alias naming another
// word isn't found.
func (r *related) defaultImporters(d decl, from *parsedFile) []string {
	if from.ts == nil || !d.callable || !d.topLevel || d.owner != "" || d.local {
		return nil
	}

	if !slices.ContainsFunc(r.findExport(d.path, "default", refCall, map[string]bool{}), d.same) {
		return nil
	}

	// An index is imported by its directory's name, or as ./index.
	stems := []string{strings.TrimSuffix(path.Base(d.path), path.Ext(d.path))}
	if stems[0] == "index" {
		stems = append(stems, path.Base(path.Dir(d.path)))
	}

	var out []string
	for _, stem := range stems {
		if stem != d.name && stem != "." && stem != "/" { // else grep found them
			out = append(out, r.grep(stem, from.spec.globs)...)
		}
	}

	slices.Sort(out)
	return slices.Compact(out)
}

// methodReaches reports whether line n of f calls the TypeScript or
// Python method d on a value each of whose possible types, as far as can
// be told, finds d first: this.refresh() in d's class, or a value of a
// subclass that doesn't override it. A value that may be of a type from
// outside the repository, or of another type of the repository, isn't.
func (r *related) methodReaches(f *parsedFile, n int, d decl) bool {
	for _, c := range f.uses[n] {
		if c.name != d.name || !r.methodCall(f, c, c.line) {
			continue
		}

		rc := r.receiverOf(f, c.line, c.col, c.qualifier)
		if rc.known && !rc.open && !rc.outside && len(rc.chains) > 0 && !slices.ContainsFunc(rc.chains, func(ch chain) bool { return !ch.findsFirst(d) }) {
			return true
		}
	}

	return false
}

// findsFirst reports whether the nearest type of ch declaring d's name is
// d's type, and the only one at its depth. A nearer open supertype, a
// depth past which nearer methods don't hide farther ones, or a supertype
// that couldn't be told (partial) leaves it unknown.
func (ch chain) findsFirst(d decl) bool {
	for depth, level := range ch.levels {
		if depth == ch.openAt {
			return false
		}

		var declaring []decl
		for _, o := range level {
			if len(o.members[d.name]) > 0 {
				declaring = append(declaring, o)
			}
		}

		if len(declaring) == 0 {
			continue
		}

		return len(declaring) == 1 &&
			declaring[0].declares(d) &&
			(ch.noHidingAt < 0 || depth < ch.noHidingAt) &&
			(depth == 0 || !ch.partial)
	}

	return false
}

// closeness ranks a caller at p of a function declared at d: the same file,
// then the same directory, then by how many leading directories the two
// share.
func closeness(d, p string) int {
	switch {
	case p == d:
		return math.MaxInt
	case path.Dir(p) == path.Dir(d):
		return math.MaxInt - 1
	}
	a, b := strings.Split(path.Dir(d), "/"), strings.Split(path.Dir(p), "/")
	n := 0
	for n < len(a) && n < len(b) && a[n] == b[n] {
		n++
	}
	return n
}

// otherFunction reports whether the calls of the top-level TypeScript or
// Python function d's name on line n of f all reach another declaration
// through f's imports: one f declares, or imports from another module. A
// call that can't be followed (CommonJS require, a star import) may be d's.
// A Python call on self or cls is a method's. A TypeScript bare call whose
// name a function or block binds there is that local's, or, destructured
// from a dynamic import, that module's. In Python, a function's own import
// of the name is followed (resolveImport), and any other binding there (a
// parameter, a local, the name bound twice) is another value. A Rust call
// (of d's name or a use alias of it) is another function's when it is a
// method call, a library's, or when where it leads can be told and isn't
// d (see rustPathReaches), or, for a nested d, when it is out of d's reach
// (see rustNestedReached).
func (r *related) otherFunction(f *parsedFile, n int, d decl, aliases []string) bool {
	if f.rs != nil && d.block != (scope{}) {
		return !slices.ContainsFunc(f.rustCallsOf(n, d.name), func(c call) bool { return f.rustNestedReached(c, d) })
	}

	if f.rs != nil && d.rustModuleFn() {
		seen := false
		for _, c := range f.rustCallsOf(n, append([]string{d.name}, aliases...)...) {
			seen = true

			if c.qualifier != "" && !c.path {
				continue // x.render(): method syntax never calls a free function
			}

			if r.rustExcludedFromRelated(f, c) {
				continue
			}

			if reaches, repo := r.rustPathReaches(f, c, d); repo && !reaches {
				continue
			}

			return false
		}
		return seen
	}
	if (f.ts == nil && f.py == nil) || !d.callable || d.owner != "" || !d.topLevel {
		return false
	}
	seen := false
	for _, c := range f.uses[n] {
		if c.name != d.name {
			continue
		}
		seen = true
		if f.py != nil && (c.qualifier == "self" || c.qualifier == "cls") {
			continue
		}
		if _, shadowed := f.pyLocal(c); f.py != nil && shadowed {
			continue // a parameter or local of the name, or of its qualifier
		}

		if b, k := f.nearest(d.name, pos{c.line, c.col}); f.ts != nil && c.qualifier == "" && k > 0 {
			// A local of the name (a nested function, a parameter) is
			// another value, unless it is d through a dynamic import.
			if k == 1 && b.imported != nil && r.dynamicImports(f, *b.imported, d) {
				return false
			}
			continue
		}

		if r.packageImport(c, f, d) {
			continue // a library's function (import { createEvent } from "ics")
		}

		ds, ok := r.resolveImport(c, f)
		if !ok || slices.ContainsFunc(ds, d.same) {
			return false
		}
	}

	return seen
}

// packageImport reports whether the call c in f, of d's name, can't reach
// d because an import from outside the repository binds c's name, or its
// qualifier's first name, there: a TypeScript import of a package (see
// tsPackageImport), or a Python one of a module not found in the
// repository (see pyOutsideModule) that d's path isn't under. A call
// on what the package's own function returns can: the function may have been
// given a value of the repository's, as in inject(Store).load(). For
// Python's narrower rule, see pyOutsideModule and readPyReceiver.
func (r *related) packageImport(c call, f *parsedFile, d decl) bool {
	if f.py != nil {
		module, ok := r.pyOutsideModule(c, f)
		return ok && !underPyModule(d.path, module)
	}

	if f.ts == nil {
		return false
	}

	name := c.name
	if c.qualifier != "" {
		name = c.firstName()
	}

	if c.rootCalled {
		return false // what the package's function returns
	}

	if c.line > 0 && f.shadows(name, c.line, c.col) {
		return false // a parameter or local of the name
	}

	imp, ok := f.ts.Imports[name]

	return ok && r.tsPackageImport(f.path, imp.Source)
}

// dynamicImports reports whether imp, a dynamic import in f, binds d. A
// module that can't be resolved doesn't: the unknown leaves the call out.
func (r *related) dynamicImports(f *parsedFile, imp imports.TSImport, d decl) bool {
	mod := r.resolveModule(f.path, imp.Source)
	return mod != "" && slices.ContainsFunc(r.findExport(mod, imp.Name, refCall, map[string]bool{}), d.same)
}

// isTestFile reports whether p is a test file by filename convention or under
// __tests__/. Related-declaration candidate lookup uses this so helpers under
// test/ or tests/ stay eligible.
func isTestFile(p string) bool {
	p = strings.ToLower(p)
	return diffs.IsTestBase(path.Base(p)) || diffs.HasDir(p, "__tests__")
}
