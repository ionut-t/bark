// Package repotest provides an in-memory repository, and diffs of it, for the
// tests of enclosing and its subpackages.
package repotest

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Repo is a repository in memory: path -> content.
type Repo map[string]string

func (f Repo) NewSideFile(_ context.Context, p string) ([]byte, error) {
	if c, ok := f[p]; ok {
		return []byte(c), nil
	}
	return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
}

func (f Repo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return f.NewSideFile(ctx, p)
}

func (f Repo) Grep(_ context.Context, word string, globs ...string) ([]string, error) {
	return f.grep("", word, globs)
}

// ListFiles lists the files matching globs.
func (f Repo) ListFiles(_ context.Context, globs ...string) ([]string, error) {
	return f.search(regexp.MustCompile(``), globs)
}

// GrepFold is Grep ignoring case.
func (f Repo) GrepFold(_ context.Context, word string, globs ...string) ([]string, error) {
	return f.grep("(?i)", word, globs)
}

// GrepEscapedWords returns the files holding a run of word characters,
// $, \, { and } that holds \u and that keep accepts.
func (f Repo) GrepEscapedWords(_ context.Context, keep func(string) bool, globs ...string) ([]string, error) {
	return f.words(regexp.MustCompile(`[\w$\\{}\x{80}-\x{10FFFF}]*\\u[\w$\\{}\x{80}-\x{10FFFF}]*`), keep, globs)
}

// GrepNonASCIIWords returns the files holding a run of word characters
// that holds one outside ASCII and that keep accepts.
func (f Repo) GrepNonASCIIWords(_ context.Context, keep func(string) bool, globs ...string) ([]string, error) {
	return f.words(regexp.MustCompile(`[\w\x{80}-\x{10FFFF}]*[^\x00-\x7F][\w\x{80}-\x{10FFFF}]*`), keep, globs)
}

func (f Repo) words(re *regexp.Regexp, keep func(string) bool, globs []string) ([]string, error) {
	paths, _ := f.search(re, globs)
	paths = slices.DeleteFunc(paths, func(p string) bool { return !slices.ContainsFunc(re.FindAllString(f[p], -1), keep) })
	slices.Sort(paths)
	return paths, nil
}

func (f Repo) grep(flags, word string, globs []string) ([]string, error) {
	// As git grep -w: no word character either side, so flag$ is a word.
	return f.search(regexp.MustCompile(flags+`(?:^|\W)`+regexp.QuoteMeta(word)+`(?:\W|$)`), globs)
}

func (f Repo) search(re *regexp.Regexp, globs []string) ([]string, error) {
	var out []string
	for p, c := range f {
		match := false
		for _, g := range globs {
			// As a git pathspec too: * crosses / there.
			if ok, _ := path.Match(g, path.Base(p)); ok || pathspecMatch(g, p) {
				match = true
			}
		}
		if match && re.MatchString(c) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

// pathspecMatch reports whether glob, holding a /, matches p as git
// pathspecs do, * crossing /, and a character after \ matching itself.
func pathspecMatch(glob, p string) bool {
	if !strings.Contains(glob, "/") && !strings.Contains(p, "/") {
		return false
	}
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch {
		case glob[i] == '\\' && i+1 < len(glob):
			i++
			re.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		case glob[i] == '*':
			re.WriteString(".*")
		default:
			re.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(p)
}

// AddDiff returns a diff that adds lines first..last of p's content, as if
// they were new. It panics if repo has no p, so a misspelled path fails the
// test.
func AddDiff(repo Repo, p string, first, last int) string {
	content, ok := repo[p]
	if !ok {
		panic(fmt.Sprintf("repotest.AddDiff: no file %q in the repo", p))
	}

	lines := strings.Split(content, "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,0 +%d,%d @@\n", p, p, p, p, first-1, first, last-first+1)
	for _, l := range lines[first-1 : last] {
		b.WriteString("+")
		b.WriteString(l)
		b.WriteString("\n")
	}
	return b.String()
}

// LineOf returns the 1-based line of the first line containing s.
func LineOf(t *testing.T, content, s string) int {
	t.Helper()
	for i, l := range strings.Split(content, "\n") {
		if strings.Contains(l, s) {
			return i + 1
		}
	}
	t.Fatalf("%q not found", s)
	return 0
}
