package enclosing

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

// Repo is the version of a repository a review belongs to.
// git.ReviewDiff implements it.
type Repo interface {
	// NewSideFile reads a file as it is on the new side of the diff.
	NewSideFile(ctx context.Context, path string) ([]byte, error)
	// RepoFile reads a file the diff doesn't change.
	RepoFile(ctx context.Context, path string) ([]byte, error)
	// Grep returns the files that contain word as a whole word among the
	// files matching the glob patterns.
	Grep(ctx context.Context, word string, globs ...string) ([]string, error)
}

// Piece is a range of lines from one file, 1-based and inclusive.
type Piece struct {
	Path       string
	Start, End int
	// Label says why the piece is shown, e.g. "definition of Write".
	Label string
	Lines []string
}

// RelatedOptions limits and targets Related.
type RelatedOptions struct {
	// MaxLines caps the lines of all pieces together. Definitions come
	// first, then callers; a piece that doesn't fit is left out.
	MaxLines int
	// Focus, if set, targets these lines instead of the diff's changes:
	// definitions of what the declarations around them use, and callers of
	// those declarations. The check uses it for the lines its findings
	// point to.
	Focus map[string][]int
	// Skip lists files not to take pieces from, e.g. because the model is
	// already shown them whole.
	Skip map[string]bool
}

// Limits that keep the pieces relevant: name-based lookup can't tell
// same-named functions apart, so common names are left out rather than
// guessed.
const (
	// maxDefinitionLines is the longest definition shown whole; longer
	// ones are cut to their first maxDefinitionLines lines.
	maxDefinitionLines = 60
	// maxCallerLines is the longest calling declaration shown whole;
	// longer ones show callerWindow lines either side of the call.
	maxCallerLines = 40
	callerWindow   = 10
	// maxDefinitions is how many same-named declarations may be shown for
	// one call; with more, the call is too ambiguous to resolve by name.
	maxDefinitions = 2
	// Over maxCallSites call sites, a name is too common to trust a match:
	// only calls that provably reach the changed function are shown.
	// maxCallers is how many callers are shown, the closest first.
	maxCallSites = 12
	maxCallers   = 4
	// maxPieceChars is the most bytes a piece may hold, newlines left
	// out, and maxLineChars the most one of its lines may: one line can
	// hold a whole program, so lines alone don't cap a piece. A longer
	// piece is left out.
	maxPieceChars = 8000
	maxLineChars  = 1000
)

// Related finds code the diff's changes depend on and code that depends on
// them: the definitions of the types the added lines use (in annotations,
// through the parameters and fields they read, and one step further,
// through return types and bases), of the functions they call, and the
// declarations that call the changed functions. Lookup is by name with
// tree-sitter and grep, without type information, so it can pick a
// same-named declaration from another type or package; TypeScript imports
// are followed to the file they name (see tsmodules.go).
//
// Pieces from files the diff changes are read from the new side, so their
// line numbers match the diff's. Files that can't be read, and languages
// without a spec, are skipped.
func Related(ctx context.Context, diff string, repo Repo, opt RelatedOptions) []Piece {
	r := &related{
		ctx: ctx, repo: repo, diffFiles: changedFiles(diff), files: map[string]*parsedFile{}, greps: map[string][]string{}, respelled: map[string][]string{}, modules: map[string]string{},
		imported: map[string][]decl{}, modulePaths: map[string]string{}, tsconfigs: map[string]tsPaths{},
		packageJSONs: map[string]*packageJSON{},
		ignored:      func(string) bool { return false },
	}

	if ic, ok := repo.(ignoreChecker); ok {
		r.ignored = ic.IgnoredFiles(ctx)
	}

	targets := addedLines(diff)
	above := deletedAboveLines(diff)
	modified := ModifiedLinesFromDiff(diff)

	for p, ls := range modified {
		for _, l := range ls {
			if targets[p] == nil {
				targets[p] = map[int]bool{}
			}
			targets[p][l] = true
		}
	}
	shown := targets // lines the model sees in the diff
	if opt.Focus != nil {
		targets = map[string]map[int]bool{}
		for p, ls := range opt.Focus {
			targets[p] = map[int]bool{}
			for _, l := range ls {
				targets[p][l] = true
			}
		}
	}

	paths := make([]string, 0, len(targets))
	for p := range targets {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	have := map[string]bool{}
	visible := func(p string, start, end int) bool {
		if opt.Skip[p] {
			return true
		}
		for l := range shown[p] {
			if start <= l && l <= end {
				return true // the diff shows the changes in it
			}
		}
		return false
	}
	skip := func(p string, start, end int) bool {
		return have[fmt.Sprintf("%s:%d", p, start)] || visible(p, start, end)
	}

	// A caller already a piece says it calls one more changed function.
	also := map[string][]string{}
	merge := func(pc Piece, callee string) bool {
		key := fmt.Sprintf("%s:%d", pc.Path, pc.Start)
		if !have[key] {
			return false
		}

		if !slices.Contains(also[key], callee) {
			also[key] = append(also[key], callee)
		}

		return true
	}

	add := func(out *[]Piece, pc Piece) {
		have[fmt.Sprintf("%s:%d", pc.Path, pc.Start)] = true
		*out = append(*out, pc)
	}

	// Declarations around the targets: with Focus, every line of them is
	// searched for calls and types; otherwise only the targeted (added)
	// lines are.
	var changed []decl
	seenChanged := map[string]bool{}
	var types, calls []ref
	var pending []selfUse // fields read through a Go or Rust receiver
	var fields []Piece    // derived TypeScript fields read through this
	accessed := map[string]bool{}
	// through are the members the change reads with what their object
	// names last: Base.Name for s.Base.Name.
	through := map[string]bool{}

	for _, p := range paths {
		f := r.file(p, true)
		if f == nil {
			continue
		}

		lines := sortedLines(targets[p])
		callLines := targets[p]

		if opt.Focus != nil {
			callLines = map[int]bool{}
		} else if len(above[p]) > 0 {
			// A declaration's first line after lines deleted above it is
			// unchanged: it names nothing the change uses.
			callLines = maps.Clone(callLines)
			for _, d := range f.decls {
				if above[p][d.start] {
					delete(callLines, d.start)
				}
			}
		}

		for _, l := range lines {
			d, ok := f.enclosing(l)
			if opt.Focus == nil && above[p][l] {
				// The lines deleted just above l are inside d only if l is
				// past d's first line: a deleted function or doc comment
				// above d is not d's.
				d, ok = f.innermost(l, func(d decl) bool { return d.start < l })
			}

			if !ok {
				continue
			}

			if opt.Focus != nil {
				for n := d.start; n <= d.end; n++ {
					callLines[n] = true
				}
			}

			if d.callable && !seenChanged[p+":"+d.name] {
				seenChanged[p+":"+d.name] = true
				changed = append(changed, d)
			}

			// A local function's change is its outer functions' too. Each
			// outer one holds the last, so the walk ends.
			for inner := d; inner.local; {
				outer, ok := f.innermost(inner.start, func(x decl) bool {
					return x.callable && x.encloses(inner)
				})

				if !ok {
					break
				}

				if !seenChanged[p+":"+outer.name] {
					seenChanged[p+":"+outer.name] = true
					changed = append(changed, outer)
				}

				inner = outer
			}
		}

		// The types of the parameters the lines use.
		var paramTypes []ref
		seenParam := map[string]bool{}
		for _, l := range sortedLines(callLines) {
			fn, ok := f.enclosingCallable(l)
			for _, id := range f.idents[l] {
				if key := fmt.Sprintf("%d:%s", fn.start, id); ok && !seenParam[key] && fn.params[id] != nil {
					seenParam[key] = true
					for _, c := range fn.params[id] {
						paramTypes = append(paramTypes, ref{c, f})
					}
				}
			}
		}
		for _, l := range sortedLines(callLines) {
			for _, c := range f.types[l] {
				types = append(types, ref{c, f})
			}
			types = append(types, r.importedClasses(f, l)...)
			calls = append(calls, r.importedFunctions(f, l)...)
			calls = append(calls, r.goFunctionValues(f, l)...)
			for _, c := range f.uses[l] {
				if r.methodCall(f, c, c.line) {
					c.at = c.line // lookupAll types its receiver
				}

				calls = append(calls, ref{c, f})
				if t, ok := typeQualifier(c); ok {
					types = append(types, ref{t, f})
				}
			}
			for _, name := range f.props[l] {
				accessed[name] = true
			}
			for _, q := range f.quals[l] {
				through[q] = true
			}
			for _, field := range f.selfs[l] {
				if cls, ok := f.enclosingType(l); ok {
					for _, m := range cls.members[field] {
						if m.derived {
							fields = append(fields, Piece{Path: f.path, Start: m.start, End: min(m.end, m.start+maxDefinitionLines-1), Label: "definition of " + field})
						}

						for _, c := range m.types {
							types = append(types, ref{c, f})
						}
					}
				} else if fn, ok := f.enclosingCallable(l); ok && fn.owner != "" {
					types = append(types, ref{call{name: fn.owner, kind: refType}, f})
					pending = append(pending, selfUse{f, fn.owner, field})
				}
			}
		}
		types = append(types, paramTypes...)
	}

	// What the targets use, searched for at once, then what the
	// definitions found use in their signatures, one step further.
	first := append(slices.Clone(types), calls...)
	found := r.lookupAll(first, changed)
	var typeDefs, callDefs, deeper []Piece
	var next []ref
	var nextIsType []bool
	// nextSubs are the subtypes whose signature brought each next type
	// in, as its supertype: their members hide its own (see hides).
	var nextSubs []*decl
	var defs []decl
	for _, ds := range found {
		for _, d := range ds {
			defs = append(defs, d)
			for _, c := range d.sig {
				next = append(next, ref{c, r.files[d.path]})
				nextIsType = append(nextIsType, false)
				nextSubs = append(nextSubs, subtypeVia(&d, c))
			}
		}
	}
	for _, u := range pending {
		for _, cls := range u.owners(defs) {
			for _, m := range cls.members[u.field] {
				for _, c := range m.types {
					// Qualified by the imports of the type's file.
					next = append(next, ref{c, r.files[cls.path]})
					nextIsType = append(nextIsType, true)
					nextSubs = append(nextSubs, nil)
				}
			}
		}
	}

	addDefs := func(out *[]Piece, ds []decl, sub *decl) {
		for _, d := range ds {
			if skip(d.path, d.start, d.end) {
				continue
			}

			uses := accessed
			if sub != nil && d.end-d.start+1 > maxDefinitionLines {
				used := false
				uses = map[string]bool{}
				for name := range d.members {
					used = used || accessed[name]
					if accessed[name] && (through[d.name+"."+name] || !hides(sub.members[name], d.members[name])) {
						uses[name] = true
					}
				}

				if used && len(uses) == 0 {
					// A long type whose members the change uses are all
					// hidden: none of it, not its first lines.
					continue
				}
			}

			for _, pc := range definitionPieces(d, uses) {
				if !skip(pc.Path, pc.Start, pc.End) {
					add(out, pc)
				}
			}
		}
	}
	for i, ds := range found {
		if i < len(types) {
			addDefs(&typeDefs, ds, nil)
		} else {
			addDefs(&callDefs, ds, nil)
		}
	}

	for _, pc := range fields {
		if !skip(pc.Path, pc.Start, pc.End) {
			add(&callDefs, pc)
		}
	}

	for i, ds := range r.lookupAll(next, nil) {
		if nextIsType[i] {
			addDefs(&typeDefs, ds, nextSubs[i])
		} else {
			addDefs(&deeper, ds, nextSubs[i])
		}
	}

	var callers []Piece
	sort.Slice(changed, func(i, j int) bool {
		if changed[i].path != changed[j].path {
			return changed[i].path < changed[j].path
		}
		return changed[i].start < changed[j].start
	})
	// Each changed declaration's callers come closest first; they take
	// turns, so on a tight budget every changed declaration gets its
	// closest caller before any gets a second.
	var each [][]Piece
	for _, d := range changed {
		var cs []Piece
		for _, pc := range r.callers(d, visible, merge) {
			add(&cs, pc)
		}
		each = append(each, cs)
	}
	for rank, more := 0, true; more; rank++ {
		more = false
		for _, cs := range each {
			if rank < len(cs) {
				callers = append(callers, cs[rank])
				more = true
			}
		}
	}

	// Types the change uses first, then the functions it calls, the types
	// those use, and the code that calls the change.
	var out []Piece
	budget := opt.MaxLines
	for _, pc := range slices.Concat(typeDefs, callDefs, deeper, callers) {
		n := pc.End - pc.Start + 1
		if n > budget {
			continue
		}
		lines := r.files[pc.Path].shownLines()
		pc.Lines = lines[pc.Start-1 : min(pc.End, len(lines))]
		if tooLong(pc.Lines) {
			continue
		}

		budget -= n
		if more := also[fmt.Sprintf("%s:%d", pc.Path, pc.Start)]; len(more) > 0 {
			pc.Label = withCallees(pc.Label, more)
		}

		out = append(out, pc)
	}

	return out
}

// subtypeVia returns d when c, a type in its signature, is one of its
// supertypes, else nil.
func subtypeVia(d *decl, c call) *decl {
	if !d.isType || !slices.ContainsFunc(d.supers, func(s call) bool { return s.name == c.name && s.qualifier == c.qualifier }) {
		return nil
	}

	return d
}

// hides reports whether a subtype's members of a name, sub, hide its
// supertype's, base: the subtype declares the name itself, or a Python
// instance field holds it and base's isn't a property. A field a
// validator names hides nothing.
func hides(sub, base []member) bool {
	property := slices.ContainsFunc(base, func(m member) bool { return m.property })

	return slices.ContainsFunc(sub, func(m member) bool {
		return !m.validated && (!m.instance || !property)
	})
}

// tooLong reports whether a piece's lines are over maxPieceChars bytes
// together, or one of them over maxLineChars.
func tooLong(lines []string) bool {
	n := 0
	for _, l := range lines {
		if len(l) > maxLineChars {
			return true
		}
		n += len(l)
	}

	return n > maxPieceChars
}

// withCallees returns a piece's label naming more changed functions it
// calls: a caller's (a calls b; lines around ...) lists them after its
// own, any other piece's ends with them (definition of a; calls b, c).
func withCallees(label string, callees []string) string {
	head, tail, cut := strings.Cut(label, ";")
	if strings.Contains(head, " calls ") {
		label = head + ", " + strings.Join(callees, ", ")

		if cut {
			label += ";" + tail
		}

		return label
	}

	return label + "; calls " + strings.Join(callees, ", ")
}

// ref is a name a file uses.
type ref struct {
	c    call
	from *parsedFile
}

// selfUse is a field a method reads through its Go receiver or Rust self.
type selfUse struct {
	f            *parsedFile
	owner, field string
}

// owners returns the declarations of the type u's method belongs to: in
// its own file, or among the definitions found.
func (u selfUse) owners(found []decl) []decl {
	var out []decl
	seen := map[string]bool{}
	for _, d := range append(slices.Clone(u.f.decls), found...) {
		if key := fmt.Sprintf("%s:%d", d.path, d.start); d.isType && d.name == u.owner && !seen[key] {
			seen[key] = true
			out = append(out, d)
		}
	}
	return out
}

// definitionPieces returns the pieces showing d: all of it, or, when it is
// longer than maxDefinitionLines, the members of it the change uses (the
// field it reads in a long interface, and the field's validators), or else
// its first maxDefinitionLines lines.
func definitionPieces(d decl, accessed map[string]bool) []Piece {
	pc := Piece{Path: d.path, Start: d.start, End: d.end, Label: "definition of " + d.name}
	n := d.end - d.start + 1
	if n <= maxDefinitionLines {
		return []Piece{pc}
	}
	// A range may declare several names (width, height int): one piece
	// for it, naming them all in order, so the label is the same each run.
	names := map[span][]string{}
	for name, ms := range d.members {
		if !accessed[name] {
			continue
		}
		for _, m := range ms {
			names[m.span] = append(names[m.span], name)
		}
	}
	var out []Piece
	for s, ns := range names {
		slices.Sort(ns)
		out = append(out, Piece{Path: d.path, Start: s.start, End: min(s.end, s.start+maxDefinitionLines-1), Label: fmt.Sprintf("%s in %s, lines %d-%d", strings.Join(ns, ", "), d.name, d.start, d.end)})
	}
	if len(out) > 0 {
		sort.Slice(out, func(i, j int) bool {
			if out[i].Start != out[j].Start {
				return out[i].Start < out[j].Start
			}
			if out[i].End != out[j].End {
				return out[i].End < out[j].End
			}
			return out[i].Label < out[j].Label
		})
		return out
	}
	pc.End = d.start + maxDefinitionLines - 1
	pc.Label += fmt.Sprintf(" (first %d of %d lines)", maxDefinitionLines, n)
	return []Piece{pc}
}

// lookupAll finds the declarations each ref may refer to. Names not found
// through imports are searched for at once, with the names of the changed
// declarations, whose callers are searched for next.
func (r *related) lookupAll(refs []ref, changed []decl) [][]decl {
	words := map[string][]string{} // globs -> names
	globsOf := map[string][]string{}
	want := func(name string, sp spec) {
		key := strings.Join(sp.globs, "\x00")
		globsOf[key] = sp.globs
		words[key] = append(words[key], name)
	}
	// A one-letter name is looked up only through an import or a local
	// function's binding: searched for, it would be anything.
	skip := func(rf ref) bool {
		if rf.from == nil || !isIdent(rf.from.unalias(rf.c).name) {
			return true
		}

		if !isName(rf.from.unalias(rf.c).name) && rf.from.localFunction(rf.c) == nil {
			if _, ok := r.resolveImport(rf.c, rf.from); !ok {
				return true
			}
		}

		return rf.from.spec.builtins[rf.c.name] && !r.importedBuiltin(rf)
	}

	for _, rf := range refs {
		if skip(rf) || rf.from.localFunction(rf.c) != nil {
			continue
		}

		if _, ok := r.resolveImport(rf.c, rf.from); !ok {
			want(rf.from.unalias(rf.c).name, rf.from.spec)
		}
	}

	for _, d := range changed {
		want(d.name, r.files[d.path].spec)
	}
	for key, ws := range words {
		r.grepAll(ws, globsOf[key])
	}
	r.prefetch()

	out := make([][]decl, len(refs))
	for i, rf := range refs {
		if skip(rf) {
			continue
		}
		// After the search above, so typing a receiver mostly finds its
		// types in the cache.
		if rf.c.at > 0 {
			rc := r.receiverOf(rf.from, rf.c.at, rf.c.col, rf.c.qualifier)
			if rc.onlyOutside() {
				continue // no method of the repository
			}
			rf.c.recv = &rc
		}
		if d := rf.from.localFunction(rf.c); d != nil {
			out[i] = []decl{*d}
		} else if ds, ok := r.resolveImport(rf.c, rf.from); ok && !rf.from.shadowsQualifier(rf.c) {
			out[i] = ds
		} else if ds := r.goTestScope(rf.c, rf.from); len(ds) > 0 {
			out[i] = ds // as find: a test's own helper or fake comes first
		} else {
			out[i] = r.definitions(rf.from.unalias(rf.c), rf.from)
		}

		if rf.c.value {
			out[i] = goFunctionValue(rf.c, out[i])
		}
	}

	return out
}

// goFunctionValues returns the Go functions line of f passes as values (see
// parsedFile.goValues) that may be told: one of a package f imports
// (prreview.Withdraw), or a method of a value (api.Fixtures), whose
// receiver lookupAll types. A local named like the package is a value.
func (r *related) goFunctionValues(f *parsedFile, line int) []ref {
	var out []ref
	for _, c := range f.goValues[line] {
		c.kind, c.value = refCall, true
		if r.methodCall(f, c, c.line) {
			c.at = c.line
		}
		out = append(out, ref{c, f})
	}
	return out
}

// goFunctionValue keeps, of the declarations ds found for c, a Go function
// passed as a value, those it is: a package's function (definitions has
// kept only the imported package's), or a method its receiver's known
// types declare. A field of the name, an interface's method or a receiver
// that can't be typed leave nothing: a selector is too often a field read
// to be looked up by name.
func goFunctionValue(c call, ds []decl) []decl {
	if c.at == 0 {
		return slices.DeleteFunc(ds, func(d decl) bool { return !d.callable || d.owner != "" })
	}
	rc := c.recv
	if rc == nil || !rc.known || rc.open || len(rc.chains) == 0 {
		return nil
	}
	var types []decl
	for _, ch := range rc.chains {
		if ch.partial || ch.openAt >= 0 {
			return nil
		}
		types = append(types, ch.decls()...)
	}
	for _, d := range ds {
		if !d.callable || !slices.ContainsFunc(types, func(t decl) bool { return t.declares(d) }) {
			return nil // reachable couldn't tell: a field, maybe
		}
	}
	return ds
}

// importedBuiltin reports whether rf, named like a builtin (get, filter),
// is a function of the repository its file's imports lead to: cache.get()
// after from . import cache, or get() after from .cache import get, is
// that module's get, not dict.get. A library's (import { filter } from
// 'rxjs') leads nowhere, so it stays the builtin.
func (r *related) importedBuiltin(rf ref) bool {
	if rf.from.shadowsQualifier(rf.c) {
		return false
	}
	_, ok := r.resolveImport(rf.c, rf.from)
	return ok
}

func sortedLines(lines map[int]bool) []int {
	out := make([]int, 0, len(lines))
	for l := range lines {
		out = append(out, l)
	}
	sort.Ints(out)
	return out
}

// FormatRelated renders pieces as a prompt section, with line numbers.
func FormatRelated(pieces []Piece) string {
	if len(pieces) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Related code\n\n")
	b.WriteString("Read-only context from elsewhere in the repository, with line numbers: definitions of the types and functions the change uses (for a long type, the members it uses), and code that calls the changed functions. It is not under review. Use it to check how the changed code is called, what the code it calls does, and what the types it uses allow, such as whether a field may be missing or null; it was found by name, so a piece may belong to a different declaration of the same name, and a type defined outside the repository isn't shown.\n")
	for _, pc := range pieces {
		fmt.Fprintf(&b, "\n### %s:%d-%d (%s)\n\n", pc.Path, pc.Start, pc.End, pc.Label)
		for i, l := range pc.Lines {
			fmt.Fprintf(&b, "%d\t%s\n", pc.Start+i, l)
		}
	}
	return b.String()
}

type related struct {
	ctx       context.Context
	repo      Repo
	diffFiles map[string]bool
	files     map[string]*parsedFile
	// greps caches grep results by name and globs; a diff calls the same
	// names from many places, and each search is a git process.
	greps map[string][]string
	// respelled are, by family, the files whose names parse respells (see
	// respelledFiles), once searched for.
	respelled map[string][]string
	// modules caches go.mod module paths by directory (see goModule).
	modules map[string]string
	// imported caches resolveImport by file and reference (TypeScript and
	// Python), modulePaths resolveModule by directory and module (and
	// resolvePyModule, under keys that start with "py\x00"), and tsconfigs
	// the module resolution by directory.
	imported    map[string][]decl
	modulePaths map[string]string
	tsconfigs   map[string]tsPaths
	// packageJSONs caches package.json files by directory (nil: none);
	// workspace maps the repository's package names to their directories
	// (see workspacePackages); registryDeps its dependencies by whether
	// every package.json declaring one gets it from a registry.
	packageJSONs map[string]*packageJSON
	workspace    map[string][]string
	registryDeps map[string]bool
	// ignored reports whether .barkignore leaves a file out; see
	// ignoreChecker.
	ignored func(path string) bool
}

// maxGrepFiles skips a name found in more files than this: too common to
// resolve by name, and each file has to be read and parsed. Files
// .barkignore leaves out are counted apart: more of them than this are
// dropped, and the others still searched.
const maxGrepFiles = 50

// maxCallerGrepFiles is how many files callers reads for a function named
// in more than maxGrepFiles (see wideGrep); more keeps no callers.
const maxCallerGrepFiles = 400

// capGrep applies maxGrepFiles to the files a search found.
func (r *related) capGrep(paths []string) []string {
	ignored := 0
	for _, p := range paths {
		if r.ignored(p) {
			ignored++
		}
	}
	switch {
	case len(paths)-ignored > maxGrepFiles:
		return nil
	case ignored > maxGrepFiles:
		return slices.DeleteFunc(paths, r.ignored)
	}
	return paths
}

func (r *related) grep(word string, globs []string) []string {
	key := word + "\x00" + strings.Join(globs, "\x00")
	if paths, ok := r.greps[key]; ok {
		return paths
	}
	paths, err := r.repo.Grep(r.ctx, word, globs...)
	if err != nil {
		paths = nil
	}
	capped := r.capGrep(paths)
	if len(capped) > 0 || len(paths) == 0 {
		capped = r.capGrep(r.withRespelled(word, globs, capped))
	}
	r.greps[key] = capped
	return capped
}

// grepDir is grep in the directory dir only, its subdirectories left out:
// a word too common to search the whole repository for may be few files
// there.
func (r *related) grepDir(word, dir string, globs []string) []string {
	if dir != "." {
		in := make([]string, len(globs))
		for i, g := range globs {
			in[i] = globDirRe.ReplaceAllString(dir, `\$0`) + "/" + g
		}
		globs = in
	}
	key := "\x02" + word + "\x00" + dir + "\x00" + strings.Join(globs, "\x00")
	if paths, ok := r.greps[key]; ok {
		return paths
	}
	paths, err := r.repo.Grep(r.ctx, word, globs...)
	if err != nil {
		paths = nil
	}
	paths = r.capGrep(slices.DeleteFunc(paths, func(p string) bool { return path.Dir(p) != dir }))
	r.greps[key] = paths
	return paths
}

// globDirRe matches the characters of a path a git pathspec reads as a
// pattern, or as magic at its start: escaped, they match themselves.
var globDirRe = regexp.MustCompile(`[\\*?\[\]:]`)

// escapeGrepper is a Repo that can find the files holding a word
// JavaScript files may write with escapes, a run of word characters, $,
// \, { and } that holds \u, that keep accepts.
type escapeGrepper interface {
	GrepEscapedWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error)
}

// nonASCIIGrepper is a Repo that can find the files holding a run of word
// characters that holds one outside ASCII that keep accepts.
type nonASCIIGrepper interface {
	GrepNonASCIIWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error)
}

// identRunRe matches a run of characters a name may hold.
var identRunRe = regexp.MustCompile(`[` + identChars + `]+`)

// escapedIdentRe matches a name JavaScript may write with escapes.
var escapedIdentRe = regexp.MustCompile(`(?:[$` + identChars + `]|\\u[0-9A-Fa-f]{4}|\\u\{[0-9A-Fa-f]+\})+`)

// respelledFiles returns the files of a family whose names parse respells
// (see respell), read, so a search for a name as the language reads it
// misses them: JavaScript's holding a word with an escape that spells a
// name (re\u0066resh), Python's one outside ASCII that NFKC changes
// (ﬁnal). None past maxGrepFiles such files: names those spell only so
// stay unknown.
func (r *related) respelledFiles(fam string, globs []string) []string {
	if paths, ok := r.respelled[fam]; ok {
		return paths
	}
	if r.respelled == nil {
		r.respelled = map[string][]string{}
	}
	r.respelled[fam] = nil
	var found []string
	var err error
	if g, ok := r.repo.(escapeGrepper); ok && fam == famJS {
		found, err = g.GrepEscapedWords(r.ctx, escapeRespells, globs...)
	} else if g, ok := r.repo.(nonASCIIGrepper); ok && fam == famPython {
		found, err = g.GrepNonASCIIWords(r.ctx, nfkcRespells, globs...)
	} else {
		return nil
	}
	if err != nil {
		return nil
	}
	paths := slices.DeleteFunc(found, r.ignored)
	if len(paths) > maxGrepFiles {
		return nil
	}
	r.parseAll(paths)
	paths = slices.DeleteFunc(paths, func(p string) bool { return r.files[p] == nil || r.files[p].written == nil })
	r.respelled[fam] = paths
	return paths
}

// escapeRespells reports whether word, from GrepEscapedWords, holds a
// name written with an escape: one a string's escape (\u2014) can't be.
func escapeRespells(word string) bool {
	for _, m := range escapedIdentRe.FindAllString(word, -1) {
		if name, ok := jsUnescape(m); ok && strings.Contains(m, `\u`) && isIdent(name) {
			return true
		}
	}
	return false
}

// nfkcRespells reports whether word, from GrepNonASCIIWords, holds a name
// Python's NFKC changes (see pyNFKC): prose (café) doesn't.
func nfkcRespells(word string) bool {
	for _, m := range identRunRe.FindAllString(word, -1) {
		if name, ok := pyNFKC(m); ok && !isASCII(m) && name != m {
			return true
		}
	}
	return false
}

// withRespelled adds to paths, a JavaScript or Python search's files for
// word, the respelledFiles that name it as the language reads them.
func (r *related) withRespelled(word string, globs []string, paths []string) []string {
	var fam string
	switch {
	case slices.Equal(globs, jsSpec.globs):
		fam = famJS
	case slices.Equal(globs, specs["python"].globs):
		fam = famPython
	default:
		return paths
	}
	start, end := wordBounds(fam)
	re := regexp.MustCompile(start + regexp.QuoteMeta(word) + end)
	for _, p := range r.respelledFiles(fam, globs) {
		if !slices.Contains(paths, p) && slices.ContainsFunc(r.files[p].lines, re.MatchString) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths
}

// foldGrepper is a Repo that can search ignoring case.
type foldGrepper interface {
	GrepFold(ctx context.Context, word string, globs ...string) ([]string, error)
}

// grepFold is grep ignoring case, when the repo can; else grep.
func (r *related) grepFold(word string, globs []string) []string {
	g, ok := r.repo.(foldGrepper)
	if !ok {
		return r.grep(word, globs)
	}
	key := "\x01" + word + "\x00" + strings.Join(globs, "\x00")
	if paths, ok := r.greps[key]; ok {
		return paths
	}
	paths, err := g.GrepFold(r.ctx, word, globs...)
	if err != nil {
		paths = nil
	}
	paths = r.capGrep(paths)
	r.greps[key] = paths
	return paths
}

// wordGrepper is a Repo that can search for many words in one go.
type wordGrepper interface {
	GrepWords(ctx context.Context, words []string, globs ...string) (map[string][]string, error)
}

// ignoreChecker is a Repo that knows which files .barkignore leaves out of
// the diff, such as generated or vendored code. git.ReviewDiff implements it.
type ignoreChecker interface {
	IgnoredFiles(ctx context.Context) func(path string) bool
}

// grepAll fills the grep cache for words in one search, if the repo can.
func (r *related) grepAll(words []string, globs []string) {
	g, ok := r.repo.(wordGrepper)
	if !ok {
		return
	}
	var todo []string
	seen := map[string]bool{}
	suffix := "\x00" + strings.Join(globs, "\x00")
	for _, w := range words {
		if _, cached := r.greps[w+suffix]; !cached && !seen[w] && isName(w) {
			seen[w] = true
			todo = append(todo, w)
		}
	}
	if len(todo) == 0 {
		return
	}
	found, err := g.GrepWords(r.ctx, todo, globs...)
	if err != nil {
		return // each name is searched on its own instead
	}
	for _, w := range todo {
		paths := r.capGrep(found[w])
		if len(paths) > 0 || len(found[w]) == 0 {
			paths = r.capGrep(r.withRespelled(w, globs, paths))
		}
		slices.Sort(paths)
		r.greps[w+suffix] = paths
	}
}

// prefetch reads and parses, in parallel, every file the cached searches
// found that isn't read yet.
func (r *related) prefetch() {
	var all []string
	for _, paths := range r.greps {
		all = append(all, paths...)
	}

	r.parseAll(all)
}

// parseAll reads and parses, in parallel, the files of paths that aren't
// read yet.
func (r *related) parseAll(paths []string) {
	var todo []string
	seen := map[string]bool{}
	for _, p := range paths {
		if _, ok := r.files[p]; !ok && !seen[p] {
			seen[p] = true
			todo = append(todo, p)
		}
	}

	parsed := make([]*parsedFile, len(todo))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, p := range todo {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			parsed[i] = r.load(p)
		})
	}
	wg.Wait()
	for i, p := range todo {
		r.files[p] = parsed[i]
	}
}

// file reads and parses p, or returns nil. Files the diff changes are read
// from its new side.
func (r *related) file(p string, inDiff bool) *parsedFile {
	if f, ok := r.files[p]; ok {
		return f
	}
	if inDiff {
		r.diffFiles[p] = true
	}
	f := r.load(p)
	r.files[p] = f
	return f
}

// load reads and parses p without touching the cache, so it can run in
// parallel.
func (r *related) load(p string) *parsedFile {
	read := r.repo.RepoFile
	if r.diffFiles[p] {
		read = r.repo.NewSideFile
	}

	src, err := read(r.ctx, p)
	if err != nil || strings.IndexByte(string(src), 0) >= 0 || minified(src) {
		return nil
	}

	return parse(p, src)
}

// maxAverageLineChars is the longest average line, in bytes, of a file
// that isn't minified. GitHub Linguist's 110 also takes short hand-written
// files with a long comment or two; a minified bundle averages thousands.
const maxAverageLineChars = 300

// minified reports whether src looks minified, such as a committed Yarn
// release or a bundle: no definition or caller in it is readable.
func minified(src []byte) bool {
	newlines := bytes.Count(src, []byte("\n"))
	lines := newlines

	if len(src) > 0 && src[len(src)-1] != '\n' {
		lines++
	}

	return len(src)-newlines > maxAverageLineChars*lines
}

// read reads a file that isn't parsed, such as a tsconfig.json, from the
// side of the diff its line numbers would match.
func (r *related) read(p string) ([]byte, error) {
	if r.diffFiles[p] {
		return r.repo.NewSideFile(r.ctx, p)
	}
	return r.repo.RepoFile(r.ctx, p)
}

// definitions finds the declarations c may refer to, types only for a
// type. A Go qualifier naming an import keeps only declarations in the
// imported package, so a call on a package outside the repository finds
// none. A qualifier that names a package directory, or a reference from
// the same directory, picks among same-named declarations; a name with
// too many candidates is skipped,
// unless leaving out files .barkignore leaves out makes it few enough.
func (r *related) definitions(c call, from *parsedFile) []decl {
	// Go's builtins include method names (Error, String) that a package
	// may declare a type of.
	if from.spec.builtins[c.name] && (c.kind != refType || from.spec.family != famGo || goPredeclared[c.name]) {
		return nil
	}
	if !isName(c.name) && !goOwnType(c, from) {
		return nil // one letter: too common to search for
	}

	if (from.ts != nil || from.py != nil) && c.qualifier == "" && c.line > 0 && from.shadows(c.name, c.line, c.col) {
		// A parameter or local, such as a useState setter or a
		// destructured prop: its value is called, not a declaration of
		// its name (a local function or import is followed before).
		return nil
	}

	if from.ts != nil && r.packageImport(c, from, decl{}) {
		return nil // a library's (import { createEvent } from "ics")
	}

	cands := r.candidates(c, from)
	if module, ok := r.pyOutsideModule(c, from); ok {
		cands = slices.DeleteFunc(cands, func(d decl) bool { return !underPyModule(d.path, module) })
	}

	if from.py != nil && c.kind == refCall && c.line > 0 && (c.recv == nil || !c.recv.known) && r.methodCall(from, c, c.line) {
		// x.f() on a value of a type not known: a method, not a module's
		// function (otherReceiver's rule for callers, #246).
		cands = slices.DeleteFunc(cands, func(d decl) bool { return d.callable && !d.isType && d.owner == "" && d.topLevel })
	}

	if from.spec.family == famGo {
		var ok bool
		if cands, ok = goScopedTypes(c, from, cands); !ok {
			return nil
		}

		if c.qualifier != "" && c.kind == refCall && c.line > 0 {
			// pkg.F() is a function or a conversion, x.M() a method.
			method := r.methodCall(from, c, c.line)
			cands = slices.DeleteFunc(cands, func(d decl) bool {
				return (method && d.isType) || (!method && d.owner != "")
			})
		}
	}

	// A method call on a receiver of a known type calls the method of that
	// type, or of the nearest supertype declaring it.
	cands = c.recv.reachable(cands, c.name, nil, r.subtypeOf)
	// A Go call qualified by an imported package (time.Since) refers to
	// that package only: outside the repository, nothing here is it. A
	// parameter or local named like the package isn't it.
	if imp, ok := from.imports[c.qualifier]; ok && c.qualifier != "" && !from.shadowsQualifier(c) {
		cands = slices.DeleteFunc(cands, func(d decl) bool {
			return !r.importsDir(imp, path.Dir(d.path))
		})
	}

	if ds, ok := r.pick(c, from, cands); ok {
		return ds
	}

	// Still ambiguous: leave out files .barkignore leaves out, such as
	// generated code, and try again. They count only when nothing else
	// declares the name, or a qualifier or the directory picks them.
	kept := slices.DeleteFunc(slices.Clone(cands), func(d decl) bool {
		return r.ignored(d.path)
	})
	if len(kept) > 0 && len(kept) < len(cands) {
		if ds, ok := r.pick(c, from, kept); ok {
			return ds
		}
	}
	return nil
}

// goScopedTypes applies Go's scopes to cands, the declarations of c's
// name: a type declared in a function is visible only there, where it
// hides the package's unqualified name. It reports false when that can't
// be told: c's line is unknown, and from declares such a type.
func goScopedTypes(c call, from *parsedFile, cands []decl) ([]decl, bool) {
	var hiding *decl
	for i, d := range from.decls {
		// other.Item, x.Item(): never a function's own type.
		if c.qualifier != "" || !d.isType || d.topLevel || d.name != c.name {
			continue
		}

		if c.line == 0 {
			return nil, false
		}

		fn, ok := from.enclosingCallable(d.start)
		if ok && d.start <= c.line && c.line <= fn.end && (hiding == nil || hiding.start < d.start) {
			hiding = &from.decls[i]
		}
	}

	if hiding != nil {
		return []decl{*hiding}, true
	}

	return slices.DeleteFunc(cands, func(d decl) bool { return d.isType && !d.topLevel }), true
}

// candidates returns the repository's declarations of c's name, of the
// kind c names, outside test files. An unexported Go name is its own
// package's: only from's directory is searched (goTestScope looks in its
// test files). So is a one-letter Go type of from's package (see
// goOwnType), searched for in that directory alone: the repository has
// too many files holding the letter.
func (r *related) candidates(c call, from *parsedFile) []decl {
	if from.spec.family == famGo && !isName(c.name) && goOwnType(c, from) {
		// One letter (T): too common to search the repository for. Of
		// from's package: not package app's from package app_test.
		dir := path.Dir(from.path)
		ds := r.declsIn(c, r.grepDir(c.name, dir, from.spec.globs), func(p string) bool { return path.Dir(p) == dir && !isTestFile(p) })
		ds = slices.DeleteFunc(ds, func(d decl) bool { return r.files[d.path].pkg != from.pkg })
		if len(ds) == 0 && len(from.dotImports) > 0 {
			return nil // a dot import's, maybe: unknown
		}
		return ds
	}

	if from.spec.family == famGo && goUnexported(c) {
		dir := path.Dir(from.path)
		return r.declsNamed(c, from, func(p string) bool { return path.Dir(p) == dir && !isTestFile(p) })
	}

	return r.declsNamed(c, from, func(p string) bool { return !isTestFile(p) })
}

// goOwnType reports whether c is an unqualified Go type: one from's
// package declares, or, when it declares none, a package imported with "."
// (candidates then leaves it unknown).
func goOwnType(c call, from *parsedFile) bool {
	return from.spec.family == famGo && c.kind == refType && c.qualifier == "" && isIdent(c.name)
}

// goUnexported reports whether c names an unexported Go declaration: a
// name that starts with no upper-case letter, unless cgo's C qualifies it.
func goUnexported(c call) bool {
	first, _ := utf8.DecodeRuneInString(c.name)
	return c.qualifier != "C" && !unicode.IsUpper(first)
}

// declsNamed returns the declarations of c's name, of the kind c names, in
// the files of from's language that keep picks.
func (r *related) declsNamed(c call, from *parsedFile, keep func(path string) bool) []decl {
	return r.declsIn(c, r.grep(c.name, from.spec.globs), keep)
}

// declsIn returns the declarations of c's name, of the kind c names, in the
// files of paths that keep picks.
func (r *related) declsIn(c call, paths []string, keep func(path string) bool) []decl {
	var cands []decl
	for _, p := range paths {
		if !keep(p) {
			continue
		}

		f := r.file(p, false)
		if f == nil {
			continue
		}

		for _, d := range f.decls {
			if d.name == c.name && (c.kind != refType || d.isType) {
				cands = append(cands, d)
			}
		}
	}
	return cands
}

// pick chooses among same-named candidates for c: those a qualifier or
// from's directory picks, or all of them, if few enough. It reports false
// when too many are left.
func (r *related) pick(c call, from *parsedFile, cands []decl) ([]decl, bool) {
	if len(cands) <= 1 {
		return cands, true
	}
	var picked []decl
	// A parameter or local named like a package is a value: its type's
	// method, not the package's, is meant.
	value := from.shadowsQualifier(c)
	for _, d := range cands {
		dir := path.Dir(d.path)
		imp, imported := from.imports[c.qualifier]
		switch {
		case value:
		case c.qualifier != "" && imported:
			if r.importsDir(imp, dir) {
				picked = append(picked, d)
			}
		case c.qualifier != "":
			if path.Base(dir) == c.qualifier {
				picked = append(picked, d)
			}
		case dir == path.Dir(from.path):
			picked = append(picked, d)
		}
	}
	switch {
	case len(picked) > 0 && len(picked) <= maxDefinitions:
		return picked, true
	case len(cands) <= maxDefinitions:
		return cands, true
	}
	return nil, false
}

// callers returns the declarations that call d, production code first;
// test code only when nothing else calls it. Callers skip reports (the diff
// shows them) are left out first, so they take no other caller's place;
// so are those merge takes (already pieces, which then say they call d). The closest are shown first (see closeness), up
// to maxCallers, labelled with how many there are.
// With more than maxCallSites call sites, or d's name in more than
// maxGrepFiles files (see wideGrep), only callers whose call reaches d (see
// reaches) are kept.
func (r *related) callers(d decl, skip func(p string, start, end int) bool, merge func(pc Piece, callee string) bool) []Piece {
	from := r.files[d.path]
	paths := []string{d.path} // a local function's callers are in its scope
	if !d.local {
		paths = r.grep(d.name, from.spec.globs)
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
		pattern += `|<(?:[` + identChars + `$]+\.)*` + regexp.QuoteMeta(d.name) + end // rendered: <Badge />
	}

	callRe := regexp.MustCompile(pattern)
	// A calling declaration and its lines that name d. Past maxCallSites,
	// the first that reaches d stands for it; otherwise the first.
	type site struct {
		enc     decl
		f       *parsedFile
		lines   []int
		aliases []string
		// file reports calls outside any declaration: enc is the file.
		file bool
	}

	var prod, test []*site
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

		seen := map[int]*site{}
		for i := range f.lines {
			n := i + 1
			line := f.code(n)
			// In JavaScript the parsed line must call or render the name:
			// the pattern also matches tag prefixes (<Badge.Icon />,
			// <Badge-icon />), type arguments (Array<Badge>), comparisons
			// and one-line method definitions (api = { fixtures() {} }).
			named := (callRe.MatchString(line) && (f.spec.family != famJS || f.callsName(n, d.name))) ||
				(aliasRe != nil && aliasRe.MatchString(line) && f.usesAlias(n, aliases))
			if !named || f.signatures[n] {
				continue // no call of d's name, or a declaration's signature
			}

			if p == d.path && d.start <= n && n <= d.end {
				continue // d's own body
			}

			if d.local && !f.callsLocal(n, d) {
				continue // another value of a local function's name
			}

			if d.packageScoped && !r.callsPackageFunc(f, line, callRe, d, from) {
				continue // a same-named function of another package
			}

			if r.otherReceiver(f, n, d) || r.otherFunction(f, n, d) {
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
			} else if fd, ok := enc.fieldAt(n); ok {
				enc, key = fd, fd.start // an NgRx effect: the field calls d
			}

			if s := seen[key]; s != nil {
				s.lines = append(s.lines, n)
				continue
			}

			s := &site{enc, f, []int{n}, aliases, !ok}
			seen[key] = s
			sites++

			if isTestFile(p) {
				test = append(test, s)
			} else {
				prod = append(prod, s)
			}
		}
	}
	// A component's template calls its methods by bare name.
	if tf, enc, lines, ok := r.templateCaller(d); ok {
		prod = append([]*site{{enc, tf, lines, nil, true}}, prod...) // its own file's first
		sites++
	}

	// Closest first; past maxCallSites, only the callers that reach d.
	ordered := func(sites []*site, over bool) []Piece {
		var out []Piece
		for _, s := range sites {
			n := s.lines[0]
			if over {
				i := slices.IndexFunc(s.lines, func(n int) bool { return r.reaches(s.f, n, d, s.aliases) })
				if i < 0 {
					continue
				}
				n = s.lines[i]
			}
			enc := s.enc
			pc := Piece{Path: s.f.path, Start: enc.start, End: enc.end, Label: fmt.Sprintf("%s calls %s", enc.name, d.name)}
			if enc.end-enc.start+1 > maxCallerLines {
				pc.Start, pc.End = max(enc.start, n-callerWindow), min(enc.end, n+callerWindow)
				pc.Label += "; lines around the call"
				if !s.file {
					pc.Label += fmt.Sprintf(", %s is lines %d-%d", enc.name, enc.start, enc.end)
				}
			}
			if skip(pc.Path, pc.Start, pc.End) || merge(pc, d.name) {
				continue
			}
			out = append(out, pc)
		}
		slices.SortStableFunc(out, func(a, b Piece) int { return cmp.Compare(closeness(d.path, b.Path), closeness(d.path, a.Path)) })
		return out
	}

	// Past maxGrepFiles, most matches are same-named functions of other
	// packages (Intl.NumberFormat's format, prettier's), however few.
	over := sites > maxCallSites || wide
	shown := ordered(prod, over)

	if len(shown) == 0 {
		if tests := ordered(test, over); len(tests) > 0 {
			if len(tests) > 1 {
				tests[0].Label += fmt.Sprintf("; 1 of %d callers", len(tests))
			}
			return tests[:1]
		}
		return nil
	}

	if len(shown) > maxCallers {
		for i := range maxCallers {
			shown[i].Label += fmt.Sprintf("; %d of %d callers", maxCallers, len(shown))
		}
		shown = shown[:maxCallers]
	}

	return shown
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
	if !d.packageScoped && (!d.callable || d.owner != "" || !d.topLevel || (from.ts == nil && from.py == nil)) {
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

// reaches reports whether line n of f provably calls d: a Go package
// function's call (callsPackageFunc has checked its qualifier), or a
// TypeScript or Python top-level function's call that f's imports resolve
// to d, or that is bare in d's own file. Methods, and calls Bark can't
// follow (CommonJS require, a star import), don't.
func (r *related) reaches(f *parsedFile, n int, d decl, aliases []string) bool {
	if d.packageScoped {
		return true
	}

	if (f.ts == nil && f.py == nil) || !d.callable || d.owner != "" || !d.topLevel {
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

		if ds, ok := r.resolveImport(c, f); ok && slices.ContainsFunc(ds, func(o decl) bool { return o.path == d.path && o.start == d.start }) {
			return true
		}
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

// qualifierRe matches the name before the dot of a qualified call, and
// whether a dot comes before that name too.
var qualifierRe = regexp.MustCompile(`(?:^|(\.)\s*|[^.` + identChars + `$])(` + identPat + `)\s*\.\s*$`)

// callsPackageFunc reports whether line, in f, may call the package-scoped
// function d, declared in from: by bare name from d's own directory, or
// through d's package name or an alias that imports d's directory. Calls
// of a same-named method (err.ExitCode(), wait().Start()) are left out.
func (r *related) callsPackageFunc(f *parsedFile, line string, callRe *regexp.Regexp, d decl, from *parsedFile) bool {
	dir := path.Dir(d.path)
	importsDir := func(imp string) bool { return r.importsDir(imp, dir) }
	importsAny := func(imps []string) bool { return slices.ContainsFunc(imps, importsDir) }

	for _, at := range nameMatches(callRe, line) {
		before := strings.TrimRight(line[:at], " \t")
		if !strings.HasSuffix(before, ".") {
			if path.Dir(f.path) == dir || importsAny(f.dotImports) {
				return true
			}
			continue
		}
		q := qualifierRe.FindStringSubmatch(before)
		if q == nil || q[1] != "" {
			continue // a call's result or a field: a method
		}
		if imp, ok := f.imports[q[2]]; ok {
			if importsDir(imp) {
				return true
			}
		} else if q[2] == from.pkg && importsAny(f.plainImports) {
			// A package named unlike its directory, imported without an
			// alias. Without the import, q is a variable named like it.
			return true
		}
	}
	return false
}

// nameMatches returns where re's first group, a name, starts in each of
// its matches in line. The next match is looked for from just past a
// name's start, not past its match: the character before a name is part
// of its match, and may close the match before it (v.Foo(Foo())).
func nameMatches(re *regexp.Regexp, line string) []int {
	var out []int
	for from := 0; from < len(line); {
		m := re.FindStringSubmatchIndex(line[from:])
		if m == nil {
			break
		}
		if m[2] < 0 { // another alternative: a rendered JSX element
			from += max(m[1], 1)
			continue
		}
		out = append(out, from+m[2])
		from += m[2] + 1
	}
	return out
}

// otherFunction reports whether the calls of the top-level TypeScript or
// Python function d's name on line n of f all reach another declaration
// through f's imports: one f declares, or imports from another module. A
// call that can't be followed (CommonJS require, a star import) may be d's.
// A Python call on self or cls is a method's. A TypeScript bare call whose
// name a function or block binds there is that local's, or, destructured
// from a dynamic import, that module's. In Python, a function's own import
// of the name is followed (resolveImport), and any other binding there (a
// parameter, a local, the name bound twice) is another value.
func (r *related) otherFunction(f *parsedFile, n int, d decl) bool {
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
		if !ok || slices.ContainsFunc(ds, func(o decl) bool { return o.path == d.path && o.start == d.start }) {
			return false
		}
	}

	return seen
}

// packageImport reports whether the call c in f, of d's name, can't reach
// d because an import from outside the repository binds c's name, or its
// qualifier's first name, there: a TypeScript import of a package (see
// tsPackageImport), or a Python one of a module not found in the
// repository (see pyOutsideModule) that d's path isn't under.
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
		name, _, _ = strings.Cut(c.qualifier, ".")
	}

	if c.line > 0 && f.shadows(name, c.line, c.col) {
		return false // a parameter or local of the name
	}

	imp, ok := f.ts.imports[name]

	return ok && r.tsPackageImport(f.path, imp.source)
}

// dynamicImports reports whether imp, a dynamic import in f, binds d. A
// module that can't be resolved doesn't: the unknown leaves the call out.
func (r *related) dynamicImports(f *parsedFile, imp tsImport, d decl) bool {
	mod := r.resolveModule(f.path, imp.source)
	return mod != "" && slices.ContainsFunc(r.findExport(mod, imp.name, refCall, map[string]bool{}), d.same)
}

// importsDir reports whether the import path imp names the repository
// directory dir: the module path of the nearest go.mod plus dir's path
// below it. Without a go.mod, a path ending in dir matches, and nothing
// matches the root directory: only a module root can be imported there.
func (r *related) importsDir(imp, dir string) bool {
	switch want := r.importPath(dir); {
	case imp == "":
		return false
	case want != "":
		return imp == want
	case dir == ".":
		return false
	}
	return strings.HasSuffix(imp, "/"+dir)
}

var moduleRe = regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)"?`)

// importPath returns the import path of the package in dir, or "" if no
// go.mod is found in it or above it.
func (r *related) importPath(dir string) string {
	for d := dir; ; d = path.Dir(d) {
		if mod := r.goModule(d); mod != "" {
			rel := strings.TrimPrefix(strings.TrimPrefix(dir, d), "/")
			if d == "." {
				rel = dir
			}
			return path.Join(mod, rel)
		}
		if d == "." {
			return ""
		}
	}
}

// goModule returns the module path in dir's go.mod, or "".
func (r *related) goModule(dir string) string {
	if mod, ok := r.modules[dir]; ok {
		return mod
	}
	mod := ""
	if src, err := r.read(path.Join(dir, "go.mod")); err == nil {
		if m := moduleRe.FindSubmatch(src); m != nil {
			mod = string(m[1])
		}
	}
	r.modules[dir] = mod
	return mod
}

func isTestFile(p string) bool {
	base := path.Base(p)
	return strings.HasSuffix(base, "_test.go") || strings.HasPrefix(base, "test_") ||
		strings.HasSuffix(strings.TrimSuffix(base, path.Ext(base)), "_test") ||
		strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") ||
		strings.Contains("/"+p, "/__tests__/")
}

// changedFiles returns the new-side paths the diff touches.
func changedFiles(diff string) map[string]bool {
	out := map[string]bool{}
	for l := range strings.SplitSeq(diff, "\n") {
		if strings.HasPrefix(l, "+++ ") {
			if p := NewFilePath(l); p != "" {
				out[p] = true
			}
		}
	}
	return out
}

// deletedAboveLines returns, per file, the new-side lines that only
// deletions map to (the line after each block of deleted lines, as in
// ModifiedLinesFromDiff), with no added line there. A block whose last
// statement is only a decorator or attribute (@cache, @Component({...}),
// #[inline]) maps to false: it belonged to the declaration on the line after
// it, and changes how that declaration is called.
func deletedAboveLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var file string
	line := -1
	// stmt is the current deleted block's last statement: its lines from
	// one that starts outside brackets, joined; depth its open brackets.
	var stmt strings.Builder
	depth := 0
	reset := func() { stmt.Reset(); depth = 0 }
	var syntax lexSyntax
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, line = "", -1
			reset()
		case line == -1 && strings.HasPrefix(l, "+++ "):
			file = NewFilePath(l)
			syntax = syntaxOf(file)
		case strings.HasPrefix(l, "@@ "):
			line = -1
			reset()
			if parts := strings.Split(l, " "); len(parts) >= 3 {
				start, _, _ := strings.Cut(strings.TrimPrefix(parts[2], "+"), ",")
				var n int
				if _, err := fmt.Sscan(start, &n); err == nil {
					line = n - 1
				}
			}
		case file == "" || line < 0:
		case strings.HasPrefix(l, "-"):
			if t := strings.TrimSpace(l[1:]); t != "" {
				if depth == 0 {
					stmt.Reset()
				}
				stmt.WriteString(t)
				stmt.WriteByte('\n')
				depth = max(0, depth+bracketDepth(t, syntax))
			}
			if out[file] == nil {
				out[file] = map[int]bool{}
			}
			out[file][line+1] = !annotationOnly(stmt.String(), syntax)
		case strings.HasPrefix(l, "+"):
			line++
			reset()
			if out[file] != nil {
				delete(out[file], line) // a deletion replaced by this line
			}
		case strings.HasPrefix(l, " "):
			line++
			reset()
		}
	}
	return out
}

// lexSyntax is how a language writes comments and strings, for scanning
// a deleted line's brackets without its file's parse tree.
type lexSyntax struct {
	hashComments bool // Python: # starts a comment, not // or /* */
	rustChars    bool // Rust: ' starts a char ('(', '\\'') or a lifetime ('a)
}

func syntaxOf(file string) lexSyntax {
	switch path.Ext(file) {
	case ".py", ".pyi":
		return lexSyntax{hashComments: true}
	case ".rs":
		return lexSyntax{rustChars: true}
	}
	return lexSyntax{}
}

// code calls visit with each byte of s, and its index, that is code: not
// in a string or comment. A string's or char's opening quote is visited, as
// code that is there, so the string inside is never read as brackets. A
// string or comment ends with its line, so a
// multi-line one is misread; that can only make a block look like more than
// an annotation (see annotationOnly), never less.
func (x lexSyntax) code(s string, visit func(i int, c byte)) {
	var quote byte // the open string's quote
	comment := 0   // 1 in a line comment, 2 in a block comment
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\n':
			quote = 0
			if comment == 1 {
				comment = 0
			}
		case comment == 1:
		case comment == 2:
			if c == '*' && i+1 < len(s) && s[i+1] == '/' {
				comment = 0
				i++
			}
		case quote != 0:
			switch c {
			case '\\':
				i++
			case quote:
				quote = 0
			}
		case c == '\'' && x.rustChars:
			visit(i, c)
			i += rustChar(s[i:]) // a lifetime is code, and no bracket
		case c == '"' || c == '`' || c == '\'':
			visit(i, c)
			quote = c
		case x.hashComments && c == '#':
			comment = 1
		case !x.hashComments && c == '/' && i+1 < len(s) && (s[i+1] == '/' || s[i+1] == '*'):
			comment = 1
			if s[i+1] == '*' {
				comment = 2
			}
			i++
		default:
			visit(i, c)
		}
	}
}

// rustChar returns how many bytes after the ' that starts s a Rust char
// literal takes ('(' 2, '\” 3, '\u{28}' 7), or 0 for a lifetime ('a) or a
// quote that doesn't close on its line.
func rustChar(s string) int {
	line, _, _ := strings.Cut(s, "\n") // a char literal never spans lines
	if strings.HasPrefix(line, "'\\") {
		if len(line) > 3 {
			if end := strings.IndexByte(line[3:], '\''); end >= 0 {
				return end + 3
			}
		}

		return 0
	}

	_, n := utf8.DecodeRuneInString(line[1:])
	if n > 0 && 1+n < len(line) && line[1+n] == '\'' {
		return n + 1
	}

	return 0
}

// bracketDepth returns how many more brackets s opens than it closes, in
// its code.
func bracketDepth(s string, x lexSyntax) int {
	n := 0
	x.code(s, func(_ int, c byte) {
		switch c {
		case '(', '[', '{':
			n++
		case ')', ']', '}':
			n--
		}
	})
	return n
}

// annotationOnly reports whether s is a decorator (@name, @a.b(...)) or a
// Rust attribute (#[...]) and nothing else, such as the field or function
// it decorates.
func annotationOnly(s string, x lexSyntax) bool {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "#["):
		s = s[1:]
	case strings.HasPrefix(s, "@"):
		name := strings.IndexFunc(s[1:], func(c rune) bool {
			return c != '.' && c != '_' && !unicode.IsLetter(c) && !unicode.IsDigit(c)
		})
		if len(s) == 1 || name == 0 {
			return false
		}
		if name < 0 {
			return true // @name alone
		}
		s = s[1+name:]
		first := -1 // the first code after the name

		x.code(s, func(i int, c byte) {
			if first < 0 && !unicode.IsSpace(rune(c)) {
				first = i
			}
		})

		if first < 0 {
			return true // @name and a comment
		}

		if s[first] != '(' {
			return false
		}

		s = s[first:]
	default:
		return false
	}
	// s starts with the bracket that opens the arguments: they must close
	// with nothing but comments after them.
	depth, closed, more := 0, false, false
	x.code(s, func(_ int, c byte) {
		switch {
		case closed:
			more = more || !unicode.IsSpace(rune(c))
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			closed = depth == 0
		}
	})
	return closed && !more
}

// addedLines returns the new-side numbers of the added lines per file,
// including files the diff adds.
func addedLines(diff string) map[string]map[int]bool {
	out := map[string]map[int]bool{}
	var file string
	line := -1
	for l := range strings.SplitSeq(diff, "\n") {
		switch {
		case strings.HasPrefix(l, "diff --git "):
			file, line = "", -1
		case line == -1 && strings.HasPrefix(l, "+++ "):
			file = NewFilePath(l)
		case strings.HasPrefix(l, "@@ "):
			line = -1
			if parts := strings.Split(l, " "); len(parts) >= 3 {
				start, _, _ := strings.Cut(strings.TrimPrefix(parts[2], "+"), ",")
				var n int
				if _, err := fmt.Sscan(start, &n); err == nil {
					line = n - 1
				}
			}
		case file == "" || line < 0:
		case strings.HasPrefix(l, "+"):
			line++
			if out[file] == nil {
				out[file] = map[int]bool{}
			}
			out[file][line] = true
		case strings.HasPrefix(l, " "):
			line++
		}
	}
	return out
}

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
	// packageScoped is a function called by bare name only from its own
	// package, and through the package's name or an import alias from
	// others (a Go function without a receiver).
	packageScoped bool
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

func set(names ...string) map[string]bool {
	m := make(map[string]bool, len(names))
	for _, n := range names {
		m[n] = true
	}
	return m
}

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
	signatures: set("method_signature", "abstract_method_signature"),
	builtins: set("require", "log", "push", "map", "filter", "then", "catch", "toString", "parseInt", "String", "Number", "Error", "Promise", "Array", "Object", "Map", "Set",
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
			"function_declaration": {callable: true, packageScoped: true},
			"method_declaration":   {callable: true},
			"type_spec":            {isType: true, outer: "type_declaration"},
			"type_alias":           {isType: true, outer: "type_declaration"},
		},
		calls:      map[string]string{"call_expression": "function", "composite_literal": "type"},
		signatures: set("method_elem", "method_spec"),
		builtins: set("append", "cap", "clear", "close", "complex", "copy", "delete", "imag", "len", "make",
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
		builtins: set("print", "len", "str", "int", "float", "list", "dict", "set", "tuple", "range", "isinstance", "super", "open", "append", "format", "get", "join",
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
		signatures: set("function_signature_item"),
		builtins: set("new", "clone", "unwrap", "expect", "into", "from", "to_string", "iter", "map", "collect", "Some", "Ok", "Err", "Box", "Vec", "String",
			"Option", "Result", "Self", "HashMap", "HashSet", "BTreeMap", "BTreeSet", "VecDeque", "Arc", "Rc", "RefCell", "Cell",
			"Mutex", "RwLock", "Cow", "PhantomData", "Default", "Debug", "Clone", "Display"),
	},
	"typescript": jsSpec,
	"tsx":        jsSpec,
	"javascript": jsSpec,
}

type decl struct {
	path          string
	name          string
	callable      bool
	packageScoped bool
	isType        bool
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
	// owner is the type a Go method's receiver or a Rust impl names, and
	// self the name the method reads it through.
	owner, self string
	// at and endAt are where the declaration's node starts and ends, and
	// local whether it is a TypeScript or Python function bound in a
	// function or block: a local name, which only calls its binding
	// reaches (see callsLocal).
	at, endAt pos
	local     bool
	// open is an interface or TypeScript type alias: a call on it matches
	// methods by name (receivers.go). supers are the types whose methods a
	// type's values have too: the types a Go struct embeds, the class a
	// TypeScript class extends.
	open   bool
	supers []call
	// implements are the types a TypeScript class implements: their
	// methods are its own, so they only tell its supertypes (subtypeOf).
	implements []call
	// template is an Angular component class's template (templates.go),
	// and setter reports a TypeScript set accessor.
	template *componentTemplate
	setter   bool
	// incomplete reports whether a type's values may have methods neither
	// it nor its supers declare: a base that can't be read (a mixin call),
	// a TypeScript abstract class, a Python class with __getattr__.
	incomplete bool
	// pkg is a Go declaration's package name: a directory may hold an
	// external test package (app_test) beside its own.
	pkg string
	// goDefined reports a Go type defined from a named one (type Report
	// Base), whose supers are that type: see goUnderlying.
	goDefined bool
	// goAlias reports a Go type alias (type Alias = Store), whose supers
	// are its target.
	goAlias bool
	// impl is where a Rust method's impl block starts, qualifiedOwner
	// whether its type is a path (impl other::Popup): another module's
	// type of owner's name, and traitImpl whether it implements a trait.
	// selfMode is how it takes self (see rustSelfMode).
	impl                      pos
	qualifiedOwner, traitImpl bool
	selfMode                  string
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
	// path reports a Rust path's call (Self::render, self::render), not
	// a method call on a value (self.render).
	path bool
	// value reports a Go function passed as a value, not called
	// (run(pkg.F), f := api.Fixtures): lookupAll keeps only what it can
	// tell it is (see goFunctionValue).
	value bool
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
	// those it reads through this, self or a Go receiver, idents the
	// identifiers, and quals the reads with what their object names last
	// (Base.Name for s.Base.Name), by line.
	props, selfs, idents, quals map[int][]string
	// aliases maps names imported under an alias to the names they import:
	// P to Project for import { Project as P }.
	aliases map[string]string
	// ts is what a TypeScript or JavaScript file imports and exports.
	ts *tsModule
	// py is what a Python file imports.
	py *pyModule
	// signatures are the lines that start a method signature without a
	// body.
	signatures map[int]bool
	// text are the byte columns [start, end) of comments and of string
	// and JSX text, by line: a name there is not a call. An f-string's or
	// template's substitutions are code, so they're left out.
	text map[int][][2]int
	// goValues are the Go selectors passed as values, by line: an
	// argument, an assigned or returned value, a composite literal's
	// element, such as pkg.F in run(pkg.F) or api.Fixtures in f :=
	// api.Fixtures.
	goValues map[int][]call
	// pkg is the file's Go package name, and imports its Go import paths
	// by alias.
	pkg     string
	imports map[string]string
	// plainImports are the Go import paths without an alias, and
	// dotImports those imported with ".".
	plainImports, dotImports []string
	// bindings are the parameters and locals of f's functions, by name;
	// assigns, where TypeScript variables are assigned to; thisScopes,
	// what TypeScript's this is where (see receivers.go).
	bindings map[string][]binding
	// goVars are a Go file's package-level vars, by name.
	goVars map[string][]binding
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
	case sp.family == famPython && !isASCII(string(src)):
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
		signatures: map[int]bool{}, imports: map[string]string{}, aliases: map[string]string{},
		parents: map[*node]*node{}, text: map[int][][2]int{}, goValues: map[int][]call{},
	}
	lineStarts := []int{0}
	for i, b := range src {
		if b == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	if sp.family == famJS {
		f.ts = &tsModule{imports: map[string]tsImport{}, localExports: map[string]string{}, values: map[int][]call{}}
	}
	if sp.family == famPython {
		f.py = newPyModule()
	}
	// recv is the receiver of the Go method being visited.
	var visit func(n *gotreesitter.Node, recv string)
	visit = func(n *gotreesitter.Node, recv string) {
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
					d.members = members(sp.family, n, lang, src)
					d.open = isOpen(sp.family, n, t, lang, src)
					d.supers, d.incomplete = supers(sp.family, n, t, lang, src)
					d.goAlias = sp.family == famGo && goNamedAlias(n, t, lang)
					d.goDefined = sp.family == famGo && goDefinedType(n, t, lang)
					d.implements = tsImplements(sp.family, n, lang, src)
					if sp.family == famJS && t == "class_declaration" {
						d.template = readComponentTemplate(n, lang, src, p)
					}

					d.incomplete = d.incomplete || t == "abstract_class_declaration" ||
						len(d.members["__getattr__"]) > 0 || len(d.members["__getattribute__"]) > 0
				}
				if d.callable {
					d.params = params(sp.family, n, lang, src)
					d.owner, d.self = owner(sp.family, n, t, lang, src)

					if sp.family == famRust && d.owner != "" {
						d.impl, d.qualifiedOwner, d.traitImpl = rustImpl(n, lang, src)
						d.selfMode = rustSelfMode(n, lang)
					}

					d.setter = t == "method_definition" && hasToken(n, "set", lang)
					d.local = (sp.family == famJS || sp.family == famPython) && d.owner == "" && !d.topLevel && !inExport(n, lang)
					if sp.family == famGo {
						recv = d.self
					}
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
			if isSelf(sp.family, obj, lang, src, recv) {
				f.selfs[row] = append(f.selfs[row], name.Text(src))
			}
		}
		if sp.family == famGo || sp.family == famJS || sp.family == famPython {
			readBindings(f, n, t, lang, src)
		}
		switch t {
		case "shorthand_property_identifier": // { f }: f's value
			if f.ts != nil {
				f.ts.values[row] = append(f.ts.values[row], call{name: n.Text(src), kind: refCall, line: row, col: int(n.StartPoint().Column) + 1})
			}
		case "selector_expression":
			if sp.family == famGo && isGoValue(n, lang) {
				if c, ok := readCall(n, lang, src); ok {
					c.line, c.col = row, int(n.StartPoint().Column)+1
					f.goValues[row] = append(f.goValues[row], c)
				}
			}
		case "identifier":
			f.idents[row] = append(f.idents[row], n.Text(src))
			if f.ts != nil && isTSValue(n, lang) {
				f.ts.values[row] = append(f.ts.values[row], call{name: n.Text(src), kind: refCall, line: row, col: int(n.StartPoint().Column) + 1})
			}
			if f.py != nil && isPyValue(n, lang) {
				f.py.values[row] = append(f.py.values[row], n.Text(src))
			}
		case "import_statement", "export_statement", "import_from_statement":
			if f.ts != nil && n.Parent() != nil && n.Parent().Type(lang) == "program" {
				readTSModule(f.ts, n, lang, src)
			}
			if f.py != nil {
				readPyImport(f.py, n, lang, src)
			}
		case "aliased_import", "use_as_clause": // Python, Rust
			name, alias := n.ChildByFieldName("name", lang), n.ChildByFieldName("alias", lang)
			if name == nil {
				name = n.ChildByFieldName("path", lang)
			}
			if name != nil && alias != nil {
				f.aliases[alias.Text(src)] = lastSegment(name.Text(src))
			}
		case "package_clause":
			if n.NamedChildCount() > 0 {
				f.pkg = n.NamedChild(0).Text(src)
			}
		case "import_spec":
			alias, imp := n.ChildByFieldName("name", lang), n.ChildByFieldName("path", lang)
			if imp == nil {
				break
			}
			p := strings.Trim(imp.Text(src), "`\"")
			switch {
			case alias == nil:
				// By the name goimports assumes, usually the package
				// name. When it isn't, callsPackageFunc checks the
				// callee's package name against plainImports.
				f.imports[assumedPackageName(p)] = p
				f.plainImports = append(f.plainImports, p)
			case alias.Text(src) == ".":
				f.dotImports = append(f.dotImports, p)
			default:
				f.imports[alias.Text(src)] = p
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

			if c, ok := readCall(fn, lang, src); ok && (!strings.HasPrefix(t, "jsx_") || isComponent(c)) {
				c.line, c.col = row, int(n.StartPoint().Column)+1
				at := row

				if name := nameOf(fn, lang); name != nil {
					at = int(name.StartPoint().Row) + 1
				}

				f.uses[at] = append(f.uses[at], c)
			}
		}

		if typeRef(sp.family, n, lang, src, func(c call) {
			// One letter is enough: it may be an alias (import { Project
			// as P }); lookupAll drops it if it isn't.
			if isIdent(c.name) && !sp.builtins[c.name] {
				if sp.family == famGo {
					c.line = row // which function-local type it may be
				}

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
			visit(c, recv)
		}
	}
	visit(tree.RootNode(), "")
	f.resolveNonlocals()
	for i, d := range f.decls {
		f.decls[i].local = d.local && f.boundLocally(d)
		f.decls[i].pkg = f.pkg
	}
	if f.ts != nil {
		for local, imp := range f.ts.imports {
			if imp.name != "*" && imp.name != "default" && imp.name != local {
				f.aliases[local] = imp.name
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

// substitutions are the code inside a string: an f-string's {value} and
// a format specifier's nested {width}, a template's ${value}.
var substitutions = set("interpolation", "format_expression", "template_substitution")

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

// assumedPackageName returns the name goimports assumes the Go package at
// importPath has, and names it by when it doesn't: the last element, or
// the one before a major version (k8s.io/klog/v2 is klog), without a "go-"
// prefix and from the first character a name can't hold on (go-store is
// store, gopkg.in/ini.v1 is ini).
func assumedPackageName(importPath string) string {
	base := path.Base(importPath)
	if v, ok := strings.CutPrefix(base, "v"); ok && v != "" && strings.Trim(v, "0123456789") == "" && path.Dir(importPath) != "." {
		base = path.Base(path.Dir(importPath))
	}
	base = strings.TrimPrefix(base, "go-")
	if i := strings.IndexFunc(base, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }); i >= 0 {
		base = base[:i]
	}
	if base == "" {
		return path.Base(importPath)
	}
	return base
}

func readDecl(n *gotreesitter.Node, k declKind, t string, lang *gotreesitter.Language, src []byte) (decl, bool) {
	name := n.ChildByFieldName("name", lang)
	switch t {
	case "pair":
		name = n.ChildByFieldName("key", lang)
		if objectOwner(n.Parent(), lang, src) == "" || !isFunctionValue(n.ChildByFieldName("value", lang), lang, src) {
			return decl{}, false
		}
	case "public_field_definition":
		if !isFunctionValue(n.ChildByFieldName("value", lang), lang, src) {
			return decl{}, false // a field; members records it
		}
	}
	if name == nil || !isIdent(name.Text(src)) {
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
	return decl{
		name:          name.Text(src),
		callable:      k.callable,
		packageScoped: k.packageScoped,
		isType:        k.isType,
		topLevel:      isTopLevel(shown, lang),
		start:         int(shown.StartPoint().Row) + 1,
		end:           int(shown.EndPoint().Row) + 1,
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

// isGoValue reports whether n, a Go selector expression, is passed as a
// value: an argument, the right side of an assignment, a returned value, or
// a composite literal's element (not its key). Not a call's function, a
// longer selector's operand, or what an assignment writes to.
func isGoValue(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
	p := n.Parent()
	if p == nil {
		return false
	}

	switch p.Type(lang) {
	case "argument_list":
		return true
	case "literal_element":
		kv := p.Parent()
		return kv == nil || kv.Type(lang) != "keyed_element" || kv.ChildByFieldName("key", lang) == nil ||
			kv.ChildByFieldName("key", lang).StartByte() != p.StartByte()
	case "expression_list":
		g := p.Parent()
		if g == nil {
			return false
		}
		switch g.Type(lang) {
		case "return_statement":
			return true
		case "short_var_declaration", "assignment_statement", "var_spec", "const_spec":
			v := g.ChildByFieldName("right", lang)
			if v == nil {
				v = g.ChildByFieldName("value", lang)
			}

			return v != nil && v.StartByte() == p.StartByte()
		}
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

// isTopLevel reports whether n is at the top of its file, exported or not.
func isTopLevel(n *gotreesitter.Node, lang *gotreesitter.Language) bool {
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
	name := nameOf(n, lang)
	if name == nil {
		return call{}, false
	}

	if name == n {
		return call{name: n.Text(src)}, isIdent(n.Text(src))
	}

	c := call{name: name.Text(src), path: n.Type(lang) == "scoped_identifier"}
	for _, qf := range qualifierFields {
		if q := n.ChildByFieldName(qf, lang); q != nil {
			c.qualifier = q.Text(src)
			break
		}
	}

	return c, isIdent(c.name)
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

// identStart and identChars are, for a character class, the characters
// a name may start with and hold past its first, other than _ and $, as
// Unicode's ID_Start and ID_Continue have them: letters of any script
// (café, école), and past the first combining marks, digits, connectors
// such as _ and the like (caf·e), with JavaScript's join controls (U+200C,
// U+200D). A JavaScript name may hold $ (flag$, $el), no other language's
// grammar gives one.
var (
	identStart = `\p{L}\p{Nl}` + classOf(unicode.Other_ID_Start)
	identChars = identStart + `\p{Mn}\p{Mc}\p{Nd}\p{Pc}\x{200C}\x{200D}` + classOf(unicode.Other_ID_Continue)
	identPat   = `[` + identStart + `_$][` + identChars + `$]*`
)

var (
	nameRe  = regexp.MustCompile(`^[` + identStart + `_$][` + identChars + `$]+$`)
	identRe = regexp.MustCompile(`^` + identPat + `$`)
)

// classOf returns t's characters as the ranges of a character class.
func classOf(t *unicode.RangeTable) string {
	var b strings.Builder
	add := func(lo, hi, stride uint32) {
		for c := lo; c <= hi; c += stride {
			end := c
			if stride == 1 {
				end = hi
			}
			fmt.Fprintf(&b, `\x{%X}-\x{%X}`, c, end)
			if stride == 1 {
				break
			}
		}
	}
	for _, r := range t.R16 {
		add(uint32(r.Lo), uint32(r.Hi), uint32(r.Stride))
	}
	for _, r := range t.R32 {
		add(r.Lo, r.Hi, r.Stride)
	}
	return b.String()
}

// typeArgs returns the pattern for what may come between a function's
// name and its call's parenthesis: space, and Go's type arguments (f[T])
// or TypeScript's (f<Record<string, T[]>>). Those are kept to names,
// dots, commas and brackets, so a comparison (a < b && c > (d)) isn't
// taken for them; a union or intersection type argument is missed.
func typeArgs(fam string) string {
	if fam == famJS {
		return `\s*(?:<[` + identChars + `$.,\s\[\]<>]*>\s*)?`
	}

	return `\s*(?:\[[^\]]*\]\s*)?`
}

// wordBounds returns the patterns that match where a name starts and ends
// in a family's code. \b knows only ASCII names (café, école), so the start
// pattern matches the character before the name too. JavaScript's names
// may hold $: flag is not flag$, and $el is not el.
func wordBounds(fam string) (start, end string) {
	chars := identChars
	if fam == famJS {
		chars += `$`
	}

	return `(?:^|[^` + chars + `])`, `(?:[^` + chars + `]|$)`
}

// importAliases returns the names f imports d under, other than its own:
// import { Badge as StatusBadge }, import Badge2 from './badge', from .ui
// import badge as status_badge.
func (r *related) importAliases(f *parsedFile, d decl) []string {
	if !d.topLevel || d.owner != "" || f.path == d.path {
		return nil
	}
	var locals []string
	switch {
	case f.ts != nil:
		for local, imp := range f.ts.imports {
			// A default import names d whatever its local name.
			if local != d.name && (imp.name == d.name || imp.name == "default") {
				locals = append(locals, local)
			}
		}
	case f.py != nil:
		for local, imp := range f.py.imports {
			if local != d.name && imp.name == d.name {
				locals = append(locals, local)
			}
		}
	}
	var out []string
	for _, local := range locals {
		ds, ok := r.resolveImport(call{name: local}, f)
		if ok && slices.ContainsFunc(ds, func(o decl) bool { return o.path == d.path && o.start == d.start }) {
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

// identRune reports whether r may be part of a name (see identChars).
func identRune(r rune) bool {
	return r == '$' || r == '\u200c' || r == '\u200d' ||
		unicode.In(r, unicode.L, unicode.Nl, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc, unicode.Other_ID_Start, unicode.Other_ID_Continue)
}

// isName reports whether s is an identifier worth looking up: at least two
// characters, so a one-letter variable isn't searched for.
func isName(s string) bool { return nameRe.MatchString(s) }

// isIdent reports whether s is an identifier, one letter included.
func isIdent(s string) bool { return identRe.MatchString(s) }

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
// declaration of its own.
func (t decl) fieldAt(line int) (decl, bool) {
	if !t.isType {
		return decl{}, false
	}

	for name, ms := range t.members {
		for _, m := range ms {
			if !m.method && !m.signature && m.start <= line && line <= m.end {
				return decl{path: t.path, name: name, start: m.start, end: m.end}, true
			}
		}
	}

	return decl{}, false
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
