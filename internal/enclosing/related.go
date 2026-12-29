package enclosing

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/golang"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
)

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
func Related(ctx context.Context, diff string, repo piece.Repo, opt RelatedOptions) []piece.Piece {
	r := newRelated(ctx, diff, repo)

	if ic, ok := repo.(ignoreChecker); ok {
		r.ignored = ic.IgnoredFiles(ctx)
	}

	targets := diffs.AddedLines(diff)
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
	merge := func(pc piece.Piece, callee string) bool {
		key := fmt.Sprintf("%s:%d", pc.Path, pc.Start)
		if !have[key] {
			return false
		}

		if !slices.Contains(also[key], callee) {
			also[key] = append(also[key], callee)
		}

		return true
	}

	add := func(out *[]piece.Piece, pc piece.Piece) {
		have[fmt.Sprintf("%s:%d", pc.Path, pc.Start)] = true
		*out = append(*out, pc)
	}

	// Declarations around the targets: with Focus, every line of them is
	// searched for calls and types; otherwise only the targeted (added)
	// lines are.
	var changed []decl
	seenChanged := map[string]bool{}
	var types, calls []ref
	var pending []selfUse    // fields read through a Rust receiver
	var fields []piece.Piece // derived TypeScript fields read through this
	accessed := map[string]bool{}
	// through are the members the change reads with what their object
	// names last: Base.Name for s.Base.Name.
	through := map[string]bool{}
	// goTargets are the lines of Go files searched, which go/types reads
	// (see gotypes.go).
	goTargets := map[string]map[int]bool{}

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

		if f.spec.family == famGo {
			goTargets[p] = callLines
			continue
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
			for _, c := range f.uses[l] {
				if f.rs != nil && r.rustExcludedFromRelated(f, c) {
					continue
				}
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
							fields = append(fields, piece.Piece{Path: f.path, Start: m.start, End: min(m.end, m.start+maxDefinitionLines-1), Label: "definition of " + field})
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
	var otherChanged, goChanged []decl
	for _, d := range changed {
		if r.files[d.path].spec.family == famGo {
			goChanged = append(goChanged, d)
		} else {
			otherChanged = append(otherChanged, d)
		}
	}
	found := r.lookupAll(first, otherChanged)

	// Go's, by type: the packages of the targets and of the files that
	// may call a changed function are checked with bodies.
	var (
		g           *golang.Checker
		gdefs       goDefs
		goCallFiles map[string][]string
	)
	if len(goTargets) > 0 || len(goChanged) > 0 {
		dirs, tests := goTargetDirs(goTargets)
		goCallFiles = r.goCallerDirs(goChanged, dirs, tests)

		if g = r.goTypesFor(dirs, tests); g != nil {
			gdefs = r.goDefinitions(g, goTargets)
		}
	}

	var typeDefs, callDefs, deeper []piece.Piece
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

	addDefs := func(out *[]piece.Piece, ds []decl, sub *decl) {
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
	// addGo adds the pieces of Go definitions, labelled "T.M implements
	// I.M" for an implementation.
	addGo := func(out *[]piece.Piece, defs []goDef) {
		for _, gd := range defs {
			d := gd.d
			if skip(d.path, d.start, d.end) {
				continue
			}

			for _, pc := range definitionPieces(d, gd.accessed) {
				if skip(pc.Path, pc.Start, pc.End) {
					continue
				}

				if gd.label != "" {
					rest, ok := strings.CutPrefix(pc.Label, "definition of "+d.name)
					if ok {
						pc.Label = gd.label + rest
					}
				}

				add(out, pc)
			}
		}
	}

	addGo(&typeDefs, gdefs.types)
	addGo(&callDefs, gdefs.calls)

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
	addGo(&deeper, gdefs.deeper)

	var callers []piece.Piece
	sort.Slice(changed, func(i, j int) bool {
		if changed[i].path != changed[j].path {
			return changed[i].path < changed[j].path
		}
		return changed[i].start < changed[j].start
	})
	// Each changed declaration's callers come closest first; they take
	// turns, so on a tight budget every changed declaration gets its
	// closest caller before any gets a second. Every direct call comes
	// before any call through an interface: one declaration's calls
	// through an interface don't push out another's direct ones.
	var direct, viaInterface [][]piece.Piece
	for _, d := range changed {
		var pieces []callerPiece
		switch {
		case r.files[d.path].spec.family != famGo:
			for _, pc := range r.callers(d, visible, merge) {
				pieces = append(pieces, callerPiece{Piece: pc})
			}
		case g != nil && d.callable:
			pieces = r.goCallerPieces(g, d, goCallFiles[d.name], visible, merge)
		}

		var ds, ts []piece.Piece
		for _, c := range pieces {
			if c.through {
				add(&ts, c.Piece)
			} else {
				add(&ds, c.Piece)
			}
		}

		direct = append(direct, ds)
		viaInterface = append(viaInterface, ts)
	}

	callers = slices.Concat(takeTurns(direct), takeTurns(viaInterface))

	// Types the change uses first, then the functions it calls, the types
	// those use, and the code that calls the change.
	var out []piece.Piece
	budget := opt.MaxLines
	for _, pc := range slices.Concat(typeDefs, callDefs, deeper, callers) {
		n := pc.End - pc.Start + 1
		if n > budget {
			continue
		}
		lines := r.files[pc.Path].shownLines()
		pc.Lines = lines[pc.Start-1 : min(pc.End, len(lines))]
		if piece.TooLong(pc.Lines) {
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

// selfUse is a field a method reads through its Rust self.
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
func definitionPieces(d decl, accessed map[string]bool) []piece.Piece {
	pc := piece.Piece{Path: d.path, Start: d.start, End: d.end, Label: "definition of " + d.name}
	n := d.end - d.start + 1
	if n <= maxDefinitionLines {
		return []piece.Piece{pc}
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
	var out []piece.Piece
	for s, ns := range names {
		slices.Sort(ns)
		out = append(out, piece.Piece{Path: d.path, Start: s.start, End: min(s.end, s.start+maxDefinitionLines-1), Label: fmt.Sprintf("%s in %s, lines %d-%d", strings.Join(ns, ", "), d.name, d.start, d.end)})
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
	return []piece.Piece{pc}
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
		if rf.from == nil || !syntax.IsIdent(rf.from.unalias(rf.c).name) {
			return true
		}

		if rf.from.rs != nil && rf.c.kind == refCall && r.rustExcludedFromRelated(rf.from, rf.c) {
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
		} else {
			out[i] = r.definitions(rf.from.unalias(rf.c), rf.from)
		}
	}

	return out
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
func FormatRelated(pieces []piece.Piece) string {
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
	repo      piece.Repo
	diffFiles map[string]bool
	files     map[string]*parsedFile
	// greps caches grep results by name and globs; a diff calls the same
	// names from many places, and each search is a git process.
	greps map[string][]string
	// respelled are, by family, the files whose names parse respells (see
	// respelledFiles), once searched for.
	respelled map[string][]string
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
	// unreadPackages are the directories whose package.json exists but
	// couldn't be read, so neither map has what it says. workspaceRoots
	// caches workspaceRoot by directory.
	packageJSONs   map[string]*manifest.PackageJSON
	workspace      map[string][]string
	registryDeps   map[string]bool
	unreadPackages []string
	workspaceRoots map[string]workspaceSetup
	// cargo is the Cargo lookups, made on first use by cargoLookup.
	cargo *manifest.Cargo
	// rsModules caches the modules Rust files are (see rustFileModules).
	rsModules map[string][]rustModPath
	// rsScripts caches build scripts' module trees by the script's path
	// (see rustScriptModules).
	rsScripts map[string]rustScript
	// ignored reports whether .barkignore leaves a file out; see
	// ignoreChecker.
	ignored func(path string) bool
	// gotypes type-checks the repository's Go code (see gotypes.go).
	gotypes *golang.Checker
}

// newRelated returns the lookups for diff, with empty caches. No file is
// ignored: a caller that honours .barkignore sets ignored itself.
func newRelated(ctx context.Context, diff string, repo piece.Repo) *related {
	return &related{
		ctx:            ctx,
		repo:           repo,
		diffFiles:      diffs.ChangedFiles(diff),
		files:          map[string]*parsedFile{},
		greps:          map[string][]string{},
		respelled:      map[string][]string{},
		imported:       map[string][]decl{},
		modulePaths:    map[string]string{},
		tsconfigs:      map[string]tsPaths{},
		packageJSONs:   map[string]*manifest.PackageJSON{},
		workspaceRoots: map[string]workspaceSetup{},
		ignored:        func(string) bool { return false },
	}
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

// cargoLookup returns the Cargo lookups, sharing r's file reads and module
// trees.
func (r *related) cargoLookup() *manifest.Cargo {
	if r.cargo == nil {
		r.cargo = manifest.NewCargo(r.read, r.rustOwner)
	}

	return r.cargo
}

// read reads a file that isn't parsed, such as a tsconfig.json, from the
// side of the diff its line numbers would match.
func (r *related) read(p string) ([]byte, error) {
	if r.diffFiles[p] {
		return r.repo.NewSideFile(r.ctx, p)
	}
	return r.repo.RepoFile(r.ctx, p)
}
