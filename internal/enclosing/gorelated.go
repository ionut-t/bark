package enclosing

import (
	"context"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/diffs"
	"github.com/ionut-t/bark/v2/internal/enclosing/golang"
	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
)

// Go related code comes from go/types (see package golang), not from
// names. This file maps what the checker finds, positions, onto Bark's
// declarations and pieces.

// fileLister is a piece.Repo that can list its files, which type-checking a Go
// package needs: git.ReviewDiff implements it. A piece.Repo that can't gets no
// Go related code.
type fileLister interface {
	// ListFiles returns the text files matching the glob patterns, in
	// the version of the repository Grep searches.
	ListFiles(ctx context.Context, globs ...string) ([]string, error)
}

// goRepo is the repository the Go checker reads: r's, with files the
// diff changes read from its new side.
type goRepo struct {
	r      *related
	lister fileLister
}

func (g goRepo) Read(_ context.Context, p string) ([]byte, error) {
	return g.r.read(p)
}

func (g goRepo) Grep(ctx context.Context, word string, globs ...string) ([]string, error) {
	return g.r.repo.Grep(ctx, word, globs...)
}

func (g goRepo) ListFiles(ctx context.Context, globs ...string) ([]string, error) {
	return g.lister.ListFiles(ctx, globs...)
}

// goTypesFor returns the Go checker of r's repository, with the packages
// of dirs checked with bodies, and with their test files those of tests,
// or nil when the repository's files can't be listed. The first call
// makes it; later ones return it.
func (r *related) goTypesFor(dirs, tests map[string]bool) *golang.Checker {
	if r.gotypes != nil {
		return r.gotypes
	}

	lister, ok := r.repo.(fileLister)
	if !ok {
		return nil
	}

	opts := golang.Options{
		Full:               dirs,
		Tests:              tests,
		Changed:            slices.Sorted(maps.Keys(r.diffFiles)),
		MaxGrepFiles:       maxCallerGrepFiles,
		MaxImplementations: maxDefinitions,
	}

	c, err := golang.New(r.ctx, goRepo{r: r, lister: lister}, opts)
	if err != nil {
		return nil
	}

	r.gotypes = c
	return c
}

// goDef is a definition the change uses, as Bark's declaration, with the
// members of it the change reads, and its label when not "definition
// of".
type goDef struct {
	d        decl
	accessed map[string]bool
	label    string
}

// goDefs are the definitions the changed Go lines use, by tier: types,
// functions called, and one step further.
type goDefs struct {
	types  []goDef
	calls  []goDef
	deeper []goDef
}

// goDefinitions finds what the target lines of Go files use (see
// golang.Checker.Definitions), as Bark's declarations.
func (r *related) goDefinitions(g *golang.Checker, targets map[string]map[int]bool) goDefs {
	found := g.Definitions(targets)

	return goDefs{
		types:  r.goDecls(found.Types),
		calls:  r.goDecls(found.Calls),
		deeper: r.goDecls(found.Deeper),
	}
}

// goDecls returns Bark's declarations of defs, leaving out those it
// doesn't know.
func (r *related) goDecls(defs []golang.Def) []goDef {
	var out []goDef
	for _, gd := range defs {
		d, ok := r.declAt(gd.Path, gd.Name, gd.Line)
		if !ok {
			continue
		}

		d.members = goMembers(gd.Members)

		out = append(out, goDef{
			d:        d,
			accessed: gd.Accessed,
			label:    gd.Label,
		})
	}

	return out
}

// declAt returns the innermost declaration of the file p named name that
// holds line.
func (r *related) declAt(p, name string, line int) (decl, bool) {
	f := r.file(p, false)
	if f == nil {
		return decl{}, false
	}

	var best decl
	found := false
	for _, d := range f.decls {
		if d.name != name || line < d.start || d.end < line {
			continue
		}

		if !found || d.end-d.start < best.end-best.start {
			best, found = d, true
		}
	}

	return best, found
}

// goMembers returns a Go type's fields or methods as Bark's members: a
// long type shows those the change reads (see definitionPieces).
func goMembers(spans map[string][]golang.Span) map[string][]member {
	if spans == nil {
		return nil
	}

	out := map[string][]member{}
	for name, ss := range spans {
		for _, s := range ss {
			out[name] = append(out[name], member{span: span{s.Start, s.End}})
		}
	}

	return out
}

// goCallerDirs returns the files that name each of the changed Go
// functions, by name, nil past maxCallerGrepFiles of them; it adds their
// directories to dirs, which the checker checks with bodies, and those
// of test files to tests.
func (r *related) goCallerDirs(changed []decl, dirs, tests map[string]bool) map[string][]string {
	files := map[string][]string{}
	for _, d := range changed {
		f := r.files[d.path]
		if f == nil || f.spec.family != famGo || !d.callable {
			continue
		}

		if _, ok := files[d.name]; ok {
			continue
		}

		paths, err := r.repo.Grep(r.ctx, d.name, "*.go")
		if err != nil || len(paths) > maxCallerGrepFiles {
			files[d.name] = nil
			continue
		}
		files[d.name] = paths

		for _, p := range paths {
			if golang.Ignored(p) {
				continue // no build takes it: it calls nothing
			}

			dirs[path.Dir(p)] = true

			if golang.IsTest(p) {
				tests[path.Dir(p)] = true
			}
		}
	}

	return files
}

// goCallerPieces returns the pieces showing the callers of the changed Go
// function d among files, found by type (see golang.Checker.Callers).
func (r *related) goCallerPieces(
	g *golang.Checker,
	d decl,
	files []string,
	skip func(p string, start, end int) bool,
	merge func(pc piece.Piece, callee string) bool,
) []callerPiece {
	var prod, test []*callSite
	seen := map[string]*callSite{}

	for _, cs := range g.Callers(d.path, d.name, d.start, d.end, files) {
		if cs.Path == d.path && d.start <= cs.Line && cs.Line <= d.end {
			continue // d's own body
		}

		f := r.file(cs.Path, false)
		if f == nil {
			continue
		}

		// The declaration the call is in, or the file outside any.
		enc, ok := f.enclosing(cs.Line)
		key := fmt.Sprintf("%s:%d:%s", cs.Path, enc.start, cs.Through)
		if !ok {
			enc = decl{name: path.Base(cs.Path), start: 1, end: len(f.lines)}
			key = cs.Path + ":0:" + cs.Through
		}

		if s := seen[key]; s != nil {
			s.lines = append(s.lines, cs.Line)
			continue
		}

		s := &callSite{
			enc:     enc,
			f:       f,
			lines:   []int{cs.Line},
			file:    !ok,
			through: cs.Through,
		}
		seen[key] = s

		if diffs.IsTestPath(cs.Path) {
			test = append(test, s)
		} else {
			prod = append(prod, s)
		}
	}

	return r.callerPieces(d, prod, test, false, skip, merge)
}

// goLibraryCalls returns the calls on lines of the Go file p of
// functions from outside the repository (see
// golang.Checker.LibraryCalls).
func goLibraryCalls(g *golang.Checker, p string, lines map[int]bool) []library.Call {
	var out []library.Call
	for _, lc := range g.LibraryCalls(p, lines) {
		out = append(out, library.Call{
			Path:    p,
			Line:    lc.Line,
			Call:    lc.Call,
			Lang:    "go",
			Package: lc.Package,
			Method:  lc.Method,
			Type:    lc.Type,
		})
	}

	return out
}

// goTargetDirs returns the directories of the Go files of targets, and
// those of them that hold a test file.
func goTargetDirs(targets map[string]map[int]bool) (dirs, tests map[string]bool) {
	dirs, tests = map[string]bool{}, map[string]bool{}
	for p := range targets {
		dirs[path.Dir(p)] = true

		if strings.HasSuffix(p, "_test.go") {
			tests[path.Dir(p)] = true
		}
	}

	return dirs, tests
}
