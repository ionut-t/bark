package enclosing

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/syntax"
)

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

// escapeGrepper is a piece.Repo that can find the files holding a word
// JavaScript files may write with escapes, a run of word characters, $,
// \, { and } that holds \u, that keep accepts.
type escapeGrepper interface {
	GrepEscapedWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error)
}

// nonASCIIGrepper is a piece.Repo that can find the files holding a run of word
// characters that holds one outside ASCII that keep accepts.
type nonASCIIGrepper interface {
	GrepNonASCIIWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error)
}

// identRunRe matches a run of characters a name may hold.
var identRunRe = regexp.MustCompile(`[` + syntax.IdentChars + `]+`)

// escapedIdentRe matches a name JavaScript may write with escapes.
var escapedIdentRe = regexp.MustCompile(`(?:[$` + syntax.IdentChars + `]|\\u[0-9A-Fa-f]{4}|\\u\{[0-9A-Fa-f]+\})+`)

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
		if name, ok := imports.JSUnescape(m); ok && strings.Contains(m, `\u`) && syntax.IsIdent(name) {
			return true
		}
	}
	return false
}

// nfkcRespells reports whether word, from GrepNonASCIIWords, holds a name
// Python's NFKC changes (see pyNFKC): prose (café) doesn't.
func nfkcRespells(word string) bool {
	for _, m := range identRunRe.FindAllString(word, -1) {
		if name, ok := pyNFKC(m); ok && !syntax.IsASCII(m) && name != m {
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

// foldGrepper is a piece.Repo that can search ignoring case.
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

// wordGrepper is a piece.Repo that can search for many words in one go.
type wordGrepper interface {
	GrepWords(ctx context.Context, words []string, globs ...string) (map[string][]string, error)
}

// ignoreChecker is a piece.Repo that knows which files .barkignore leaves
// out of the diff, such as generated or vendored code. git.ReviewDiff
// implements it.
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
