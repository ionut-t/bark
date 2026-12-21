package enclosing

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRepo is a repository in memory: path -> content.
type fakeRepo map[string]string

func (f fakeRepo) NewSideFile(_ context.Context, p string) ([]byte, error) {
	if c, ok := f[p]; ok {
		return []byte(c), nil
	}
	return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
}

func (f fakeRepo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return f.NewSideFile(ctx, p)
}

func (f fakeRepo) Grep(_ context.Context, word string, globs ...string) ([]string, error) {
	return f.grep("", word, globs)
}

// ListFiles lists the files matching globs.
func (f fakeRepo) ListFiles(_ context.Context, globs ...string) ([]string, error) {
	return f.search(regexp.MustCompile(``), globs)
}

// GrepFold is Grep ignoring case.
func (f fakeRepo) GrepFold(_ context.Context, word string, globs ...string) ([]string, error) {
	return f.grep("(?i)", word, globs)
}

// GrepEscapedWords returns the files holding a run of word characters,
// $, \, { and } that holds \u and that keep accepts.
func (f fakeRepo) GrepEscapedWords(_ context.Context, keep func(string) bool, globs ...string) ([]string, error) {
	return f.words(regexp.MustCompile(`[\w$\\{}\x{80}-\x{10FFFF}]*\\u[\w$\\{}\x{80}-\x{10FFFF}]*`), keep, globs)
}

// GrepNonASCIIWords returns the files holding a run of word characters
// that holds one outside ASCII and that keep accepts.
func (f fakeRepo) GrepNonASCIIWords(_ context.Context, keep func(string) bool, globs ...string) ([]string, error) {
	return f.words(regexp.MustCompile(`[\w\x{80}-\x{10FFFF}]*[^\x00-\x7F][\w\x{80}-\x{10FFFF}]*`), keep, globs)
}

func (f fakeRepo) words(re *regexp.Regexp, keep func(string) bool, globs []string) ([]string, error) {
	paths, _ := f.search(re, globs)
	paths = slices.DeleteFunc(paths, func(p string) bool { return !slices.ContainsFunc(re.FindAllString(f[p], -1), keep) })
	slices.Sort(paths)
	return paths, nil
}

func (f fakeRepo) grep(flags, word string, globs []string) ([]string, error) {
	// As git grep -w: no word character either side, so flag$ is a word.
	return f.search(regexp.MustCompile(flags+`(?:^|\W)`+regexp.QuoteMeta(word)+`(?:\W|$)`), globs)
}

func (f fakeRepo) search(re *regexp.Regexp, globs []string) ([]string, error) {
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

// addDiff returns a diff that adds lines first..last of p's content, as if
// they were new.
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

func addDiff(repo fakeRepo, p string, first, last int) string {
	lines := strings.Split(repo[p], "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,0 +%d,%d @@\n", p, p, p, p, first-1, first, last-first+1)
	for _, l := range lines[first-1 : last] {
		b.WriteString("+")
		b.WriteString(l)
		b.WriteString("\n")
	}
	return b.String()
}

// deleteDiff returns a diff that removes the lines removed from p just above
// its new-side line at, with that line as context.
func deleteDiff(repo fakeRepo, p string, at int, removed ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,%d +%d,1 @@\n", p, p, p, p, at, len(removed)+1, at)
	for _, l := range removed {
		fmt.Fprintf(&b, "-%s\n", l)
	}
	fmt.Fprintf(&b, " %s\n", strings.Split(repo[p], "\n")[at-1])
	return b.String()
}

// lineOf returns the 1-based line of the first line containing s.
func lineOf(t *testing.T, content, s string) int {
	t.Helper()
	for i, l := range strings.Split(content, "\n") {
		if strings.Contains(l, s) {
			return i + 1
		}
	}
	t.Fatalf("%q not found", s)
	return 0
}

func labels(pieces []piece.Piece) []string {
	var out []string
	for _, p := range pieces {
		out = append(out, fmt.Sprintf("%s:%d-%d %s", p.Path, p.Start, p.End, p.Label))
	}
	return out
}

func findRelated(t *testing.T, repo fakeRepo, diff string, opt RelatedOptions) []piece.Piece {
	t.Helper()
	if opt.MaxLines == 0 {
		opt.MaxLines = 1000
	}
	return Related(t.Context(), diff, repo, opt)
}

const appGo = `package app

import "example.com/m/store"

func Run(s *store.Store) string {
	v := s.Load("key")
	n := len(v)
	return helper(v, n)
}
`

const helperGo = `package app

func helper(v string, n int) string {
	return v
}
`

const storeGo = `package store

type Store struct {
	data map[string]string
}

// Load is nil-safe.
func (s *Store) Load(key string) string {
	if s == nil {
		return ""
	}
	return s.data[key]
}
`

func TestRelated_Definitions(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{})

	// Types first: the changed lines use s, a *store.Store. len is a
	// builtin.
	assert.Equal(t, []string{
		"store/store.go:3-5 definition of Store",
		"store/store.go:8-13 definition of Load",
		"app/helper.go:3-5 definition of helper",
	}, labels(got))
	assert.Equal(t, strings.Split(strings.TrimSpace(helperGo), "\n")[2:5], got[2].Lines)
}

func TestRelated_OnlyAddedLinesAreSearchedForCalls(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	line := lineOf(t, appGo, "helper(v, n)")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

	assert.Equal(t, []string{"app/helper.go:3-5 definition of helper"}, labels(got))
}

func TestRelated_SameNamedDefinitions(t *testing.T) {
	// Rust's names are looked up by name (Go's by type, see gotypes.go).
	load := func(pkg string) string {
		return "pub fn load() -> &'static str {\n    \"" + pkg + "\"\n}\n"
	}
	tests := []struct {
		name string
		pkgs []string
		want []string
	}{
		{"two candidates are both shown", []string{"store", "cache"}, []string{"cache/f.rs:1-3 definition of load", "store/f.rs:1-3 definition of load"}},
		{"more candidates are too ambiguous", []string{"store", "cache", "disk"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"app/app.rs": "fn run() {\n    load();\n}\n"}
			for _, p := range tt.pkgs {
				repo[p+"/f.rs"] = load(p)
			}
			got := findRelated(t, repo, addDiff(repo, "app/app.rs", 2, 2), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A Go type declared in a function is visible only there: a use elsewhere
// is the package's type, and a use in that function is the local one.
func TestRelated_GoFunctionLocalTypes(t *testing.T) {
	const refGo = "package app\n\ntype ref struct {\n\tname string\n}\n"
	const denseGo = "package app\n\nfunc dense() int {\n\ttype ref struct{ n int }\n\tr := ref{n: 1}\n\treturn r.n\n}\n"
	tests := []struct {
		name   string
		file   string
		change string
		want   []string
	}{
		{
			name: "elsewhere", file: "app/use.go", change: "ref{name",
			want: []string{"app/ref.go:3-5 definition of ref"},
		},
		{
			name: "in the function", file: "app/dense.go", change: "r := ref{n: 1}",
			want: []string{"app/dense.go:4-4 definition of ref"},
		},
		{
			name: "qualified, in a function declaring the name", file: "app/item.go", change: "other.Item{}",
			want: []string{"other/other.go:3-3 definition of Item"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"go.mod":         "module example.com/m\n",
				"app/ref.go":     refGo,
				"app/dense.go":   denseGo,
				"app/use.go":     "package app\n\nfunc use() any {\n\treturn ref{name: \"a\"}\n}\n",
				"app/item.go":    "package app\n\nimport \"example.com/m/other\"\n\nfunc item() any {\n\ttype Item struct{}\n\t_ = Item{}\n\treturn other.Item{}\n}\n",
				"other/other.go": "package other\n\ntype Item struct{}\n",
			}
			line := lineOf(t, repo[tt.file], tt.change)
			got := findRelated(t, repo, addDiff(repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// In Go, a call qualified by an imported package (redact.Mask()) is a
// function or a conversion, never a method, and a call on a value
// (github.New().PullRef()) is a method, never a type.
func TestRelated_GoQualifiedCallKinds(t *testing.T) {
	const redactGo = "package redact\n\nfunc Mask(s string) string {\n\treturn s\n}\n\ntype Client struct{}\n\nfunc (c *Client) Mask(s string) string {\n\treturn s\n}\n"
	const ghGo = "package github\n\ntype PullRef struct {\n\tSHA string\n}\n\ntype Client struct{}\n\nfunc New() *Client {\n\treturn nil\n}\n\nfunc (c *Client) PullRef() PullRef {\n\treturn PullRef{}\n}\n"
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "a package's function",
			body: "_ = redact.Mask(\"a\")",
			want: []string{"redact/redact.go:3-5 definition of Mask"},
		},
		{
			name: "a method on a call's result",
			body: "_ = github.New().PullRef()",
			// The struct comes in as the method's result type.
			want: []string{
				"github/github.go:9-11 definition of New", "github/github.go:13-15 definition of PullRef",
				"github/github.go:7-7 definition of Client", "github/github.go:3-5 definition of PullRef",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := "package app\n\nimport (\n\t\"example.com/m/github\"\n\t\"example.com/m/redact\"\n)\n\nfunc Run() {\n\t" + tt.body + "\n}\n"
			repo := fakeRepo{"go.mod": "module example.com/m\n", "redact/redact.go": redactGo, "github/github.go": ghGo, "app/app.go": app}
			line := lineOf(t, app, tt.body)
			got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_ImportedPackageCalls(t *testing.T) {
	// time.Since and strings.Cut name packages outside the repository, so
	// the repository's Since and Cut methods aren't theirs; a call on a
	// variable, or on a package of the repository, is still looked up.
	const reviewGo = "package review\n\nimport (\n\t\"strings\"\n\t\"time\"\n\n\t\"example.com/m/store\"\n)\n\n" +
		"func Run(d *Diff, start time.Time) {\n\t_ = time.Since(start)\n\t_, _, _ = strings.Cut(\"a.b\", \".\")\n\t_ = d.Grep(\"x\")\n\t_ = store.Open()\n}\n"
	const diffGo = "package review\n\ntype Diff struct{}\n\nfunc (d *Diff) Grep(word string) []string {\n\treturn nil\n}\n"
	const paramsGo = "package params\n\ntype Params struct{}\n\nfunc (p Params) Since() string {\n\treturn \"\"\n}\n"
	const rulesGo = "package rules\n\ntype Source struct{}\n\nfunc (s Source) Cut() {\n}\n"
	const storeGo = "package store\n\nfunc Open() int {\n\treturn 1\n}\n"
	repo := fakeRepo{
		"go.mod":           "module example.com/m\n",
		"review/review.go": reviewGo,
		"review/diff.go":   diffGo,
		"params/params.go": paramsGo,
		"rules/rules.go":   rulesGo,
		"store/store.go":   storeGo,
	}
	first, last := lineOf(t, reviewGo, "time.Since"), lineOf(t, reviewGo, "store.Open")

	got := findRelated(t, repo, addDiff(repo, "review/review.go", first, last), RelatedOptions{})

	assert.Equal(t, []string{
		"review/diff.go:3-3 definition of Diff",
		"review/diff.go:5-7 definition of Grep",
		"store/store.go:3-5 definition of Open",
	}, labels(got))
}

func TestRelated_GoQualifierNotNamedByItsImportPath(t *testing.T) {
	// k8s.io/klog/v2 is package klog: klog.NewContext is klog's, not the
	// repository's eval.NewContext. A repository package whose directory
	// isn't its name (go-store holds package store) is still found.
	const evalGo = "package eval\n\nfunc NewContext(ctx any, user string) any {\n\treturn ctx\n}\n\ntype Fake struct{}\n\nfunc (f *Fake) WithValues(kv ...any) *Fake {\n\treturn f\n}\n"
	const storeGo = "package store\n\nfunc Open() int {\n\treturn 1\n}\n"
	tests := []struct {
		name string
		body string
		want []string
	}{
		{name: "a module's major version", body: "_ = klog.NewContext(ctx, nil)"},
		{name: "a method on its function's result", body: "_ = klog.NewKlogr().WithValues(\"a\", 1)"},
		{name: "a method on a field of its type", body: "_ = s.Log.WithValues(\"a\", 1)", want: []string{"app/app.go:10-12 definition of Server"}},
		{name: "a method down a chain on its function's result", body: "_ = klog.NewKlogr().WithName(\"a\").WithValues(\"a\", 1)"},
		{
			name: "a type assertion in the chain",
			body: "_ = klog.Background().Value(1).(*eval.Fake).WithValues(\"a\", 1)",
			want: []string{"eval/context.go:7-7 definition of Fake", "eval/context.go:9-11 definition of WithValues"},
		},
		{name: "a directory not named as its package", body: "_ = store.Open()", want: []string{"go-store/store.go:3-5 definition of Open"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := "package app\n\nimport (\n\t\"k8s.io/klog/v2\"\n\n\t\"example.com/m/eval\"\n\t\"example.com/m/go-store\"\n)\n\ntype Server struct {\n\tLog klog.Logger\n}\n\nfunc (s *Server) Run(ctx any) {\n\t" + tt.body + "\n}\n"
			repo := fakeRepo{"go.mod": "module example.com/m\n", "eval/context.go": evalGo, "go-store/store.go": storeGo, "app/app.go": app}
			line := lineOf(t, app, tt.body)

			got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_GoUnexportedNamesStayInTheirPackage(t *testing.T) {
	// An unexported Go name is its own package's: the folder package's
	// fakeStore isn't the rbac test's, which a test file of its own
	// directory declares.
	const folderFake = "package folder\n\ntype fakeStore struct {\n\tfolders []string\n}\n"
	const rbacFake = "package rbac\n\ntype fakeStore struct {\n\tusers []string\n}\n"
	tests := []struct {
		name string
		path string
		repo fakeRepo
		want []string
	}{
		{
			name: "declared in a test file of the same directory",
			path: "rbac/service_test.go",
			repo: fakeRepo{"folder/store_fake.go": folderFake, "rbac/fakes_test.go": rbacFake},
			want: []string{"rbac/fakes_test.go:3-5 definition of fakeStore"},
		},
		{
			name: "declared only in another package",
			path: "rbac/service.go",
			repo: fakeRepo{"folder/store_fake.go": folderFake},
		},
		{
			name: "a test function's own type is visible only in it",
			path: "rbac/service_test.go",
			repo: fakeRepo{
				"rbac/store.go":      "package rbac\n\ntype fakeStore struct {\n\tid int\n}\n",
				"rbac/bench_test.go": "package rbac\n\nfunc benchmark() {\n\ttype fakeStore struct{ n int }\n\t_ = fakeStore{}\n}\n",
			},
			want: []string{"rbac/store.go:3-5 definition of fakeStore"},
		},
		{
			name: "production code doesn't see test files",
			path: "rbac/service.go",
			repo: fakeRepo{"folder/store_fake.go": folderFake, "rbac/fakes_test.go": rbacFake},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code := "package rbac\n\nfunc setup() any {\n\treturn &fakeStore{}\n}\n"
			repo := with(tt.repo, fakeRepo{"go.mod": "module example.com/m\n", tt.path: code})
			line := lineOf(t, code, "fakeStore{}")

			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_GoOneLetterTypes(t *testing.T) {
	// A one-letter name isn't searched for, but an unqualified Go type is
	// its own package's: a receiver of one is typed from the package's
	// directory, not left unknown, so a local named like an import doesn't
	// reach the package's methods, nor another package's type of the name.
	const storeGo = "package store\n\ntype Store struct{}\n\nfunc (s *Store) Load() {}\n"
	const typeT = "type T struct{}\n\nfunc (t T) Load() {}\n"
	code := func(pkg string) string {
		return "package " + pkg + "\n\nimport \"example.com/m/store\"\n\nfunc Run() {\n\t_ = store.Store{}\n\tstore := T{}\n\tstore.Load()\n}\n"
	}
	tests := []struct {
		name, path   string
		repo         fakeRepo
		keep, reject site
	}{
		{
			name: "a local named like an import",
			path: "app/use.go",
			repo: fakeRepo{"store/s.go": storeGo, "app/t.go": "package app\n\n" + typeT},
			keep: site{"app/t.go", 5, "Load"}, reject: site{"store/s.go", 5, "Load"},
		},
		{
			name: "another package's type of the name",
			path: "app/use.go",
			repo: fakeRepo{"other/t.go": "package other\n\n" + typeT, "app/t.go": "package app\n\n" + typeT},
			keep: site{"app/t.go", 5, "Load"}, reject: site{"other/t.go", 5, "Load"},
		},
		{
			name: "a directory named with glob characters",
			path: "a[b]/use.go",
			repo: fakeRepo{"a[b]x/t.go": "package app\n\n" + typeT, "a[b]/t.go": "package app\n\n" + typeT},
			keep: site{"a[b]/t.go", 5, "Load"}, reject: site{"a[b]x/t.go", 5, "Load"},
		},
		{
			name: "the repository's root",
			path: "use.go",
			repo: fakeRepo{"store/s.go": storeGo, "t.go": "package main\n\n" + typeT},
			keep: site{"t.go", 5, "Load"}, reject: site{"store/s.go", 5, "Load"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pkg := "app"
			if tt.path == "use.go" {
				pkg = "main"
			}
			runReceiverCases(t, with(tt.repo, fakeRepo{"go.mod": "module example.com/m\n"}), []receiverCase{{
				name: "use", path: tt.path, code: code(pkg), keep: []site{tt.keep}, reject: []site{tt.reject},
			}})
		})
	}
	t.Run("an external test package", func(t *testing.T) {
		// package app_test sees its own T, not package app's: the letter is
		// in too many files (testing.T) for a search of the repository.
		repo := fakeRepo{
			"go.mod": "module example.com/m\n", "app/t.go": "package app\n\n" + typeT,
			"app/helper_test.go": "package app_test\n\n" + typeT,
		}
		for i := range maxGrepFiles + 1 {
			repo[fmt.Sprintf("other/f%d_test.go", i)] = "package other\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {}\n"
		}
		// The test package's own methods aren't candidates (a test file's
		// method isn't looked up), so nothing is shown.
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/x_test.go", code: "package app_test\n\nfunc run() {\n\tx := T{}\n\tx.Load()\n}\n",
			reject: []site{{"app/t.go", 5, "Load"}},
		}})
	})
	t.Run("a dot import", func(t *testing.T) {
		// The package's own T is the one: a dot-imported T beside it
		// wouldn't compile. Declared only by the dot import's package, T
		// is that package's.
		repo := fakeRepo{
			"go.mod": "module example.com/m\n", "other/o.go": "package other\n\nfunc Helper() {}\n",
			"app/u.go": "package app\n\ntype U struct{}\n\nfunc (u U) Load() {}\n",
		}
		use := "package app\n\nimport . \"example.com/m/other\"\n\nfunc Run() {\n\tHelper()\n\tx := T{}\n\tx.Load()\n}\n"
		runReceiverCases(t, with(repo, fakeRepo{"app/t.go": "package app\n\n" + typeT}), []receiverCase{{
			name: "the package's own", path: "app/use.go", code: use,
			keep: []site{{"app/t.go", 5, "Load"}}, reject: []site{{"app/u.go", 5, "Load"}},
		}})
		repo["other/o.go"] = "package other\n\nfunc Helper() {}\n\n" + typeT
		runReceiverCases(t, repo, []receiverCase{{
			name: "the dot import's", path: "app/use.go", code: use,
			keep: []site{{"other/o.go", 7, "Load"}}, reject: []site{{"app/u.go", 5, "Load"}},
		}})
	})
	t.Run("a type parameter of the name", func(t *testing.T) {
		// A call through a type parameter's constraint is an interface's
		// call: its declaration, here in the change, and no method of
		// the name.
		repo := fakeRepo{
			"go.mod": "module example.com/m\n", "app/t.go": "package app\n\n" + typeT,
			"app/u.go": "package app\n\ntype U struct{}\n\nfunc (u U) Load() {}\n",
		}
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/use.go", code: "package app\n\nfunc Run[T interface{ Load() }]() {\n\tx := T{}\n\tx.Load()\n}\n",
			reject: []site{{"app/t.go", 5, "Load"}, {"app/u.go", 5, "Load"}},
		}})
	})
}

func TestRelated_GoPackageVarOfAnOutsideType(t *testing.T) {
	// mu is a sync.RWMutex: its RLock is sync's, not a repository
	// locker's, wherever the package declares it.
	const lockerGo = "package locker\n\ntype locker struct{}\n\nfunc (l *locker) RLock(key any) {\n}\n"
	tests := []struct{ name, vars string }{
		{name: "in a var block", vars: "var (\n\tmu    sync.RWMutex // guards cache\n\tcache *int\n)\n"},
		{name: "on its own", vars: "var mu sync.RWMutex\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := "package app\n\nimport \"sync\"\n\n" + tt.vars + "\nfunc Get() {\n\tmu.RLock()\n}\n"
			repo := fakeRepo{"go.mod": "module example.com/m\n", "locker/locker.go": lockerGo, "app/app.go": app}
			line := lineOf(t, app, "mu.RLock()")

			got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

			assert.Empty(t, labels(got))
		})
	}
}

func TestRelated_GoPackageVarInAnotherFile(t *testing.T) {
	// store, declared in another file of the package, is a *Store: its
	// Load, not Cache's.
	const typesGo = "package app\n\ntype Store struct{}\n\nfunc (s *Store) Load() {\n}\n\ntype Cache struct{}\n\nfunc (c *Cache) Load() {\n}\n"
	const varsGo = "package app\n\nvar store = &Store{}\n"
	const app = "package app\n\nfunc Get() {\n\tstore.Load()\n}\n"
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/types.go": typesGo, "app/vars.go": varsGo, "app/app.go": app}
	line := lineOf(t, app, "store.Load()")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

	assert.Equal(t, []string{"app/types.go:5-6 definition of Load"}, labels(got))
}

func TestRelated_PythonNamesImportedFromOutside(t *testing.T) {
	// A name imported from a module the repository doesn't hold is that
	// module's: only a declaration under the module's path can be it,
	// wherever the repository's roots are.
	repo := fakeRepo{
		"app/report.py":        "class Consumer:\n    pass\n\n\nclass Store:\n    pass\n",
		"app/flag.py":          "def asdict(x):\n    return x\n",
		"app/accountant.py":    "def _shutdown():\n    pass\n",
		"backend/lib/store.py": "class Store:\n    pass\n",
	}
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a class from a package",
			code: "from confluent_kafka import Consumer\n\n\ndef run(conf):\n    return Consumer(conf)\n",
			line: "Consumer(conf)",
		},
		{
			name: "a function from the standard library",
			code: "from dataclasses import asdict\n\n\ndef run(x):\n    return asdict(x)\n",
			line: "asdict(x)",
		},
		{
			name: "a method of a value of an outside class",
			code: "from arroyo import StreamProcessor\n\n\ndef run():\n    p = StreamProcessor()\n    p._shutdown()\n",
			line: "p._shutdown()",
		},
		{
			name: "a module under a root the lookup doesn't search",
			code: "from lib.store import Store\n\n\ndef run():\n    return Store()\n",
			line: "Store()",
			want: []string{"backend/lib/store.py:1-2 definition of Store"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := with(repo, fakeRepo{"tests/test_run.py": tt.code})
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, r, addDiff(r, "tests/test_run.py", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_LocallyBoundCalls(t *testing.T) {
	// A call of a parameter or a local is a call of its value, not of a
	// same-named function elsewhere in the repository.
	tests := []struct {
		name, path, code, line string
		other                  fakeRepo
	}{
		{
			name: "a useState setter",
			path: "src/wizard.tsx", line: "setStep(1)",
			code:  "import { useState } from 'react';\n\nexport function Wizard() {\n  const [step, setStep] = useState(0);\n  setStep(1);\n  return step;\n}\n",
			other: fakeRepo{"src/setup.tsx": "export function setStep(n: number) {\n  return n;\n}\n"},
		},
		{
			name: "a destructured prop",
			path: "src/dialog.tsx", line: "onCancel()",
			code:  "export function Dialog({ onCancel }: { onCancel: () => void }) {\n  onCancel();\n}\n",
			other: fakeRepo{"src/timezone.tsx": "export const onCancel = () => {\n  return 1;\n};\n"},
		},
		{
			name: "a python parameter",
			path: "app/run.py", line: "validate(x)",
			code:  "def run(x, validate):\n    return validate(x)\n",
			other: fakeRepo{"app/vl.py": "def validate(x):\n    return x\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := with(tt.other, fakeRepo{tt.path: tt.code})
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})

			assert.Empty(t, labels(got))
		})
	}
}

func TestRelated_MethodsOfOutsideClasses(t *testing.T) {
	// A value of a class from a module the repository doesn't hold has
	// that class's methods: no repository class's method of the name is
	// it. A class of the repository is still followed, and a receiver
	// whose type isn't known still matches by name.
	pyRepo := fakeRepo{
		"app/producer.py": "class SingletonProducer:\n    def _shutdown(self):\n        pass\n",
		"app/proc.py":     "class Processor:\n    def _shutdown(self):\n        pass\n",
	}
	tsRepo := fakeRepo{"src/producer.ts": "export class SingletonProducer {\n  shutdown() {\n    return 1;\n  }\n}\n"}
	goRepo := fakeRepo{
		"go.mod":               "module example.com/m\n",
		"producer/producer.go": "package producer\n\ntype Singleton struct{}\n\nfunc (s *Singleton) Shutdown() {\n}\n",
	}
	tests := []struct {
		name, path, code, line string
		repo                   fakeRepo
		want                   []string
	}{
		{
			name: "python, a local bound to a call of an outside class", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor\n\n\ndef test_run():\n    p = StreamProcessor(consumer=None)\n    p._shutdown()\n",
		},
		{
			name: "python, the class imported under an alias", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor as SP\n\n\ndef test_run():\n    p = SP(consumer=None)\n    p._shutdown()\n",
		},
		{
			name: "python, a module-level variable", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor\n\np = StreamProcessor(consumer=None)\n\n\ndef test_run():\n    p._shutdown()\n",
		},
		{
			name: "python, a parameter annotated with the outside class", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor\n\n\ndef run(p: StreamProcessor):\n    p._shutdown()\n",
		},
		{
			name: "python, a class of the repository", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from app.proc import Processor\n\n\ndef test_run():\n    p = Processor()\n    p._shutdown()\n",
			want: []string{"app/proc.py:2-3 definition of _shutdown"},
		},
		{
			name: "python, a receiver of unknown type", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "def run(p):\n    p._shutdown()\n",
			want: []string{"app/proc.py:2-3 definition of _shutdown", "app/producer.py:2-3 definition of _shutdown"},
		},
		{
			name: "python, a module-level variable bound twice", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor\n\np = StreamProcessor(consumer=None)\np = make()\n\n\ndef test_run():\n    p._shutdown()\n",
			want: []string{"app/proc.py:2-3 definition of _shutdown", "app/producer.py:2-3 definition of _shutdown"},
		},
		{
			name: "python, a module-level variable a function rebinds", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "from arroyo.processing import StreamProcessor\n\np = StreamProcessor(consumer=None)\n\n\ndef reset():\n    global p\n    p = make()\n\n\ndef test_run():\n    p._shutdown()\n",
			want: []string{"app/proc.py:2-3 definition of _shutdown", "app/producer.py:2-3 definition of _shutdown"},
		},
		{
			name: "python, a library function may return what it was given", repo: pyRepo, path: "tests/test_run.py", line: "p._shutdown()",
			code: "import copy\n\nfrom app.proc import Processor\n\n\ndef test_run(proc: Processor):\n    p = copy.copy(proc)\n    p._shutdown()\n",
			want: []string{"app/proc.py:2-3 definition of _shutdown", "app/producer.py:2-3 definition of _shutdown"},
		},
		{
			name: "typescript, a local bound to new of a package's class", repo: tsRepo, path: "src/run.ts", line: "p.shutdown()",
			code: "import { StreamProcessor } from 'arroyo';\n\nexport function run() {\n  const p = new StreamProcessor();\n  p.shutdown();\n}\n",
		},
		{
			name: "go, a parameter of an outside type", repo: goRepo, path: "app/run.go", line: "p.Shutdown()",
			code: "package app\n\nimport \"github.com/getsentry/arroyo\"\n\nfunc run(p *arroyo.StreamProcessor) {\n\tp.Shutdown()\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := with(tt.repo, fakeRepo{tt.path: tt.code})
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TypesNamedLikeLocals(t *testing.T) {
	// A local or parameter named like a type doesn't hide the type: in
	// TypeScript types have a namespace of their own, and a Python
	// parameter's annotation is read outside the function.
	tests := []struct {
		name, path, code, line string
		other                  fakeRepo
		want                   []string
	}{
		{
			name: "a typescript parameter", path: "src/render.ts", line: "function render",
			code:  "import { User } from './user';\n\nexport function render(User: string): User {\n  return { name: User };\n}\n",
			other: fakeRepo{"src/user.ts": "export interface User {\n  name: string;\n}\n"},
			want:  []string{"src/user.ts:1-3 definition of User"},
		},
		{
			name: "a typescript local", path: "src/render.ts", line: "const u: User",
			code:  "import { User, makeUser } from './user';\n\nexport function render() {\n  const User = makeUser();\n  const u: User = User;\n  return u;\n}\n",
			other: fakeRepo{"src/user.ts": "export interface User {\n  name: string;\n}\n\nexport function makeUser(): any {\n  return {};\n}\n"},
			want:  []string{"src/user.ts:1-3 definition of User"},
		},
		{
			name: "a python parameter", path: "app/run.py", line: "def f",
			code:  "from app.thing import Thing\n\n\ndef f(Thing: Thing):\n    return Thing\n",
			other: fakeRepo{"app/thing.py": "class Thing:\n    size: int\n"},
			want:  []string{"app/thing.py:1-2 definition of Thing"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := with(tt.other, fakeRepo{tt.path: tt.code})
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_BuiltinNamesThroughAnImport(t *testing.T) {
	// A builtin's name (get, filter) that the file imports, or qualifies by
	// a module it imports, is that module's function, found through the
	// import. Otherwise (not imported, a library's, on a value) it is still
	// the builtin and isn't looked up.
	tests := []struct {
		name string
		repo fakeRepo
		path string // the changed file
		line string // the changed line
		want []string
	}{
		{
			name: "Python, a module imported from its package",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "from . import cache\n\n\ndef scores(key):\n    return cache.get(key)\n",
			},
			path: "pkg/odds.py", line: "cache.get(key)",
			want: []string{"pkg/cache.py:1-2 definition of get"},
		},
		{
			name: "Python, a module imported under an alias",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "import pkg.cache as c\n\n\ndef scores(key):\n    return c.get(key)\n",
			},
			path: "pkg/odds.py", line: "c.get(key)",
			want: []string{"pkg/cache.py:1-2 definition of get"},
		},
		{
			name: "Python, the function imported itself",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "from .cache import get\n\n\ndef scores(key):\n    return get(key)\n",
			},
			path: "pkg/odds.py", line: "get(key)",
			want: []string{"pkg/cache.py:1-2 definition of get"},
		},
		{
			name: "Python, a parameter named like the imported function",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "from .cache import get\n\n\ndef scores(get, key):\n    return get(key)\n",
			},
			path: "pkg/odds.py", line: "get(key)",
			want: nil,
		},
		{
			name: "Python, a parameter named like the module",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "from . import cache\n\n\ndef scores(cache, key):\n    return cache.get(key)\n",
			},
			path: "pkg/odds.py", line: "cache.get(key)",
			want: nil,
		},
		{
			name: "Python, a dict's get",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "def scores(counts, key):\n    return counts.get(key)\n",
			},
			path: "pkg/odds.py", line: "counts.get(key)",
			want: nil,
		},
		{
			name: "Python, unqualified",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/cache.py":    "def get(key):\n    return key\n",
				"pkg/odds.py":     "def scores(key):\n    return get(key)\n",
			},
			path: "pkg/odds.py", line: "get(key)",
			want: nil,
		},
		{
			name: "TypeScript, a namespace import",
			repo: fakeRepo{
				"src/list.ts": "export function filter(xs: number[]) {\n  return xs;\n}\n",
				"src/use.ts":  "import * as list from './list';\n\nexport function use(xs: number[]) {\n  return list.filter(xs);\n}\n",
			},
			path: "src/use.ts", line: "list.filter(xs)",
			want: []string{"src/list.ts:1-3 definition of filter"},
		},
		{
			name: "TypeScript, the function imported itself",
			repo: fakeRepo{
				"src/list.ts": "export function filter(xs: number[]) {\n  return xs;\n}\n",
				"src/use.ts":  "import { filter } from './list';\n\nexport function use(xs: number[]) {\n  return filter(xs);\n}\n",
			},
			path: "src/use.ts", line: "filter(xs)",
			want: []string{"src/list.ts:1-3 definition of filter"},
		},
		{
			name: "TypeScript, a library's function",
			repo: fakeRepo{
				"src/list.ts": "export function filter(xs: number[]) {\n  return xs;\n}\n",
				"src/use.ts":  "import { filter } from 'rxjs';\n\nexport function use(xs: number[]) {\n  return filter(xs);\n}\n",
			},
			path: "src/use.ts", line: "filter(xs)",
			want: nil,
		},
		{
			name: "TypeScript, an array's filter",
			repo: fakeRepo{
				"src/list.ts": "export function filter(xs: number[]) {\n  return xs;\n}\n",
				"src/use.ts":  "export function use(xs: number[]) {\n  return xs.filter((x) => x > 0);\n}\n",
			},
			path: "src/use.ts", line: "xs.filter(",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.path], tt.line)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.path, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_CallersByImport(t *testing.T) {
	// A caller of a top-level TypeScript or Python function must reach it
	// through its imports: a file that declares or imports another function
	// of the name calls that one. A call Bark can't follow (CommonJS
	// require, a star import) still counts, and so does one in the same file.
	tests := []struct {
		name string
		repo fakeRepo
		path string // the changed file
		want []string
	}{
		{
			name: "TypeScript",
			repo: fakeRepo{
				"app/util.ts":      "export function sortData(x: number) {\n  return x;\n}\n\nexport function all() {\n  return sortData(0);\n}\n",
				"app/named.ts":     "import { sortData } from './util';\n\nexport function a() {\n  sortData(1);\n}\n",
				"app/local.ts":     "function sortData(x: number) {\n  return x;\n}\n\nexport function b() {\n  sortData(2);\n}\n",
				"app/other.ts":     "export function sortData(x: number) {\n  return x;\n}\n",
				"app/elsewhere.ts": "import { sortData } from './other';\n\nexport function c() {\n  sortData(3);\n}\n",
				"app/ns.ts":        "import * as util from './util';\n\nexport function d() {\n  util.sortData(4);\n}\n",
				"app/cjs.js":       "const { sortData } = require('./util');\n\nfunction e() {\n  sortData(5);\n}\n",
			},
			path: "app/util.ts",
			// The same file first.
			want: []string{"app/util.ts:5-7 all calls sortData", "app/cjs.js:3-5 e calls sortData", "app/named.ts:3-5 a calls sortData", "app/ns.ts:3-5 d calls sortData"},
		},
		{
			name: "Python",
			repo: fakeRepo{
				"pkg/__init__.py":  "",
				"pkg/util.py":      "def describe(x):\n    return x\n",
				"pkg/named.py":     "from .util import describe\n\n\ndef a():\n    describe(1)\n",
				"pkg/module.py":    "from . import util\n\n\ndef b():\n    util.describe(2)\n",
				"pkg/local.py":     "def describe(x):\n    return x\n\n\ndef c():\n    describe(3)\n",
				"pkg/other.py":     "def describe(x):\n    return x\n",
				"pkg/elsewhere.py": "from .other import describe\n\n\ndef d():\n    describe(4)\n",
				"pkg/method.py":    "class Report:\n    def describe(self):\n        return 1\n\n    def run(self):\n        self.describe()\n",
			},
			path: "pkg/util.py",
			want: []string{"pkg/module.py:4-5 b calls describe", "pkg/named.py:4-5 a calls describe"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := lineOf(t, tt.repo[tt.path], "return x")

			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.path, changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_CallersOfPackageImports(t *testing.T) {
	// A call of a name imported from a package outside the repository (an
	// npm dependency, a Node builtin, a Python library) can't reach a
	// function of the repository, whatever its name. A call through a
	// repository import, or a local one, still does; so does a bare import
	// Bark can't place (an undeclared alias, a workspace package's name, a
	// workspace: dependency it can't link). A dependency another package
	// declares (hoisted in a monorepo) is a package too.
	tests := []struct {
		name string
		repo fakeRepo
		path string // the changed file
		want []string
	}{
		{
			name: "TypeScript",
			repo: fakeRepo{
				"package.json":              `{"name": "app", "dependencies": {"ics": "^3.0.0", "kit": "^2.0.0"}}`,
				"packages/kit/package.json": `{"name": "kit", "version": "1.0.0", "dependencies": {"rrule": "^2.7.1", "shared": "workspace:*"}}`,
				"emails/hoisted.ts":         "import { createEvent } from \"rrule\";\n\nexport function hoisted() {\n  return createEvent({});\n}\n",
				"emails/shared.ts":          "import { createEvent } from \"shared\";\n\nexport function viaShared() {\n  return createEvent({});\n}\n",
				"lib/calendar.ts":           "export const createEvent = async (x: number) => {\n  return x;\n};\n\nexport function again() {\n  return createEvent(2);\n}\n",
				"emails/named.ts":           "import { createEvent } from \"ics\";\n\nexport function getiCal() {\n  return createEvent({});\n}\n",
				"emails/renamed.ts":         "import { createEvent as ics } from \"ics\";\nimport { createEvent } from \"ics/dist\";\n\nexport function deep() {\n  return createEvent({});\n}\n",
				"emails/ns.ts":              "import * as ics from \"ics\";\n\nexport function viaNamespace() {\n  return ics.createEvent({});\n}\n",
				"emails/node.ts":            "import { createEvent } from \"node:events\";\n\nexport function viaNode() {\n  return createEvent({});\n}\n",
				"app/book.ts":               "import { createEvent } from \"../lib/calendar\";\n\nexport function book() {\n  return createEvent(1);\n}\n",
				"app/alias.ts":              "import { createEvent } from \"@/lib/calendar\";\n\nexport function viaAlias() {\n  return createEvent(3);\n}\n",
				"app/kit.ts":                "import { createEvent } from \"kit\";\n\nexport function viaKit() {\n  return createEvent(4);\n}\n",
			},
			path: "lib/calendar.ts",
			want: []string{
				"lib/calendar.ts:5-7 again calls createEvent; 4 of 5 callers", "app/alias.ts:3-5 viaAlias calls createEvent; 4 of 5 callers",
				"app/book.ts:3-5 book calls createEvent; 4 of 5 callers", "app/kit.ts:3-5 viaKit calls createEvent; 4 of 5 callers",
			},
		},
		{
			// package.json files without a name declare dependencies too:
			// one hoists ics, another links vendor as a directory.
			name: "TypeScript, manifests without a name",
			repo: fakeRepo{
				"package.json":                 `{"private": true, "workspaces": ["apps/*", "packages/*"]}`,
				"apps/web/package.json":        `{"private": true, "dependencies": {"ics": "^2.37.0", "vendor": "link:../../vendor"}}`,
				"apps/api/package.json":        `{"name": "api", "dependencies": {"vendor": "^1.0.0"}}`,
				"vendor/package.json":          `{"private": true}`,
				"packages/emails/package.json": `{"name": "emails", "dependencies": {}}`,
				"lib/calendar.ts":              "export const createEvent = async (x: number) => {\n  return x;\n};\n",
				"packages/emails/named.ts":     "import { createEvent } from \"ics\";\n\nexport function getiCal() {\n  return createEvent({});\n}\n",
				"packages/emails/linked.ts":    "import { createEvent } from \"vendor\";\n\nexport function viaVendor() {\n  return createEvent({});\n}\n",
			},
			path: "lib/calendar.ts",
			want: []string{"packages/emails/linked.ts:3-5 viaVendor calls createEvent"},
		},
		{
			name: "Python",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/calendar.py": "def create_event(x):\n    return x\n",
				"pkg/mail.py":     "from ics import create_event\n\n\ndef ical():\n    return create_event({})\n",
				"pkg/module.py":   "import ics\n\n\ndef ical_module():\n    return ics.create_event({})\n",
				"pkg/inner.py":    "def ical_inner():\n    from ics import create_event\n    return create_event({})\n",
				"pkg/book.py":     "from .calendar import create_event\n\n\ndef book():\n    return create_event(1)\n",
				"pkg/absolute.py": "from pkg.calendar import create_event\n\n\ndef again():\n    return create_event(2)\n",
			},
			path: "pkg/calendar.py",
			want: []string{"pkg/absolute.py:4-5 again calls create_event", "pkg/book.py:4-5 book calls create_event"},
		},
		{
			name: "Go",
			repo: fakeRepo{
				"go.mod":       "module example.com/app\n",
				"cal/cal.go":   "package cal\n\nfunc CreateEvent(x int) int {\n\treturn x\n}\n",
				"cal/again.go": "package cal\n\nfunc Again() int {\n\treturn CreateEvent(2)\n}\n",
				"mail/mail.go": "package mail\n\nimport ics \"github.com/arran4/ics\"\n\nfunc Ical() {\n\tics.CreateEvent(1)\n}\n",
				"mail/dot.go":  "package mail\n\nimport . \"github.com/arran4/ics\"\n\nfunc Dot() {\n\tCreateEvent(1)\n}\n",
				"book/book.go": "package book\n\nimport \"example.com/app/cal\"\n\nfunc Book() {\n\tcal.CreateEvent(1)\n}\n",
			},
			path: "cal/cal.go",
			want: []string{"cal/again.go:3-5 Again calls CreateEvent", "book/book.go:5-7 Book calls CreateEvent"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := lineOf(t, tt.repo[tt.path], "return x")

			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.path, changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_PackageImportsHaveNoDefinition(t *testing.T) {
	// A call of a name imported from a package outside the repository has
	// no definition there: a repository function of its name isn't it. One
	// imported from the repository, or Bark can't place, is looked up.
	repo := fakeRepo{
		"package.json":    `{"name": "app", "dependencies": {"ics": "^3.0.0"}}`,
		"lib/calendar.ts": "export const createEvent = async (x: number) => {\n  return x;\n};\n",
		"pkg/__init__.py": "",
		"pkg/calendar.py": "def create_event(x):\n    return x\n",
	}
	tests := []struct {
		name, path, src string
		want            []string
	}{
		{name: "TypeScript package", path: "emails/named.ts", src: "import { createEvent } from \"ics\";\n\nexport function getiCal() {\n  return createEvent({});\n}\n"},
		{name: "TypeScript namespace", path: "emails/ns.ts", src: "import * as ics from \"ics\";\n\nexport function getiCal() {\n  return ics.createEvent({});\n}\n"},
		{
			name: "TypeScript alias", path: "emails/alias.ts", src: "import { createEvent } from \"@/lib/calendar\";\n\nexport function getiCal() {\n  return createEvent({});\n}\n",
			want: []string{"lib/calendar.ts:1-3 definition of createEvent"},
		},
		{name: "Python", path: "pkg/mail.py", src: "from ics import create_event\n\n\ndef ical():\n    return create_event({})\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := maps.Clone(repo)
			r[tt.path] = tt.src
			line := lineOf(t, tt.src, "return ")

			got := findRelated(t, r, addDiff(r, tt.path, line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// uiTSX declares a component, and pageTSX renders it, self-closing and
// with children, next to HTML elements.
const (
	uiTSX = `export function Badge(props: { tone: string }) {
  return <span>{props.tone}</span>;
}
`
	pageTSX = `import { Badge } from './ui';

export function Page() {
  return <Badge tone="a" />;
}

export function List() {
  return (
    <div>
      <Badge tone="b"></Badge>
    </div>
  );
}
`
)

func TestRelated_JSXElements(t *testing.T) {
	// A capitalised JSX element is a use of the component: its definition
	// is shown for the lines that render it, and the components rendering
	// it are its callers. Lowercase elements are HTML.
	repo := fakeRepo{"app/ui.tsx": uiTSX, "app/page.tsx": pageTSX}

	t.Run("definition", func(t *testing.T) {
		line := lineOf(t, pageTSX, "<Badge tone=\"a\"")
		got := findRelated(t, repo, addDiff(repo, "app/page.tsx", line, line), RelatedOptions{})
		assert.Equal(t, []string{"app/ui.tsx:1-3 definition of Badge"}, labels(got))
	})
	t.Run("callers", func(t *testing.T) {
		line := lineOf(t, uiTSX, "<span>")
		got := findRelated(t, repo, addDiff(repo, "app/ui.tsx", line, line), RelatedOptions{})
		assert.Equal(t, []string{"app/page.tsx:3-5 Page calls Badge", "app/page.tsx:7-13 List calls Badge"}, labels(got))
	})
	t.Run("a tag only starting with its name isn't a caller", func(t *testing.T) {
		// <Badge.Icon /> renders Badge's member, <Badge-icon /> a custom
		// element; a type argument (Array<Badge>) and a comparison
		// (n <Badge) render nothing.
		other := `import { Badge, Badge as Tag } from './ui';

export function Icon() {
  return <Badge.Icon />;
}

export function Custom() {
  return <Badge-icon />;
}

export function Aliased() {
  return <Tag.Icon />;
}

export function Typed(list: Array<Badge>, n: number) {
  return n <Badge;
}
`
		repo := fakeRepo{"app/ui.tsx": uiTSX, "app/page.tsx": pageTSX, "app/other.tsx": other}
		line := lineOf(t, uiTSX, "<span>")
		got := findRelated(t, repo, addDiff(repo, "app/ui.tsx", line, line), RelatedOptions{})
		assert.Equal(t, []string{"app/page.tsx:3-5 Page calls Badge", "app/page.tsx:7-13 List calls Badge"}, labels(got))
	})
}

func TestRelated_JSMethodDefinitionIsNoCall(t *testing.T) {
	// A one-line object literal's method definition reads like a call of
	// its name (fixtures() {), but defines another function: it isn't a
	// caller of the imported module's fixtures.
	repo := fakeRepo{
		"src/fx.ts":    "export function fixtures() {\n  return 1;\n}\n",
		"src/api.ts":   "export const api = { fixtures() { return 2; } };\n",
		"src/class.ts": "export class Api { fixtures() { return 3; } }\n",
		"src/use.ts":   "import { fixtures } from './fx';\n\nexport function f() {\n  return fixtures();\n}\n",
	}
	got := findRelated(t, repo, addDiff(repo, "src/fx.ts", 2, 2), RelatedOptions{})
	assert.Equal(t, []string{"src/use.ts:3-5 f calls fixtures"}, labels(got))
}

func TestRelated_ObjectAndFieldFunctions(t *testing.T) {
	// Functions declared as members of a top-level object (an API client,
	// imported here through a barrel) or as class fields (NgRx updaters and
	// effects, arrow functions) are looked up and have callers like
	// methods. A same-named function elsewhere isn't them.
	apiTS := `export const api = {
  fixtures: (day: string) => fetch(day),
  ledger(limit: number) {
    return fetch(String(limit));
  },
};
`
	storeTS := `import { ComponentStore } from '@ngrx/component-store';
import { Observable } from 'rxjs';

export class ChartStore extends ComponentStore<object> {
  readonly setNodes = this.updater((state, nodes: string[]) => ({ ...state, nodes }));

  readonly load = this.effect((id$: Observable<string>) => id$);

  readonly reset = () => {
    this.setNodes([]);
  };

  init() {
    this.setNodes([]);
    this.load('a');
  }
}
`
	pageTS := `import { api } from './api';
import { ChartStore } from './chart.store';

export function showFixtures() {
  return api.fixtures('d');
}

export function showLedger() {
  return api.ledger(1);
}

export function start(store: ChartStore) {
  store.load('b');
}
`
	decoys := "export function fixtures() {\n  return 1;\n}\n\nexport function load() {\n  return 2;\n}\n"
	repo := fakeRepo{
		"app/client/api.ts": apiTS, "app/client/index.ts": "export * from './api';\n",
		"app/chart.store.ts": storeTS, "app/page.ts": strings.Replace(pageTS, "'./api'", "'./client'", 1), "app/decoys.ts": decoys,
	}

	tests := []struct {
		name, path, line string
		lines            int
		want             []string
	}{
		{
			name: "an object member's definition, through its import", path: "app/page.ts", line: "return api.fixtures", lines: 1,
			want: []string{"app/client/api.ts:2-2 definition of fixtures"},
		},
		{
			name: "a class field's definition", path: "app/page.ts", line: "store.load('b')", lines: 1,
			want: []string{"app/chart.store.ts:4-17 definition of ChartStore", "app/chart.store.ts:7-7 definition of load"},
		},
		{
			name: "an object member's callers", path: "app/client/api.ts", line: "return fetch(String(limit))", lines: 1,
			want: []string{"app/page.ts:8-10 showLedger calls ledger"},
		},
		{
			name: "an NgRx updater's callers", path: "app/chart.store.ts", line: "readonly setNodes", lines: 1,
			want: []string{"app/chart.store.ts:9-11 reset calls setNodes", "app/chart.store.ts:13-16 init calls setNodes"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := lineOf(t, repo[tt.path], tt.line)
			got := findRelated(t, repo, addDiff(repo, tt.path, first, first+tt.lines-1), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_Callers(t *testing.T) {
	storeLoad := lineOf(t, storeGo, "return s.data[key]")
	storeTest := "package store\n\nfunc TestLoad(t *testing.T) {\n\t(&Store{}).Load(\"k\")\n}\n"

	t.Run("production callers", func(t *testing.T) {
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": storeGo, "store/store_test.go": storeTest}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		// The change reads s.data, a field of Store.
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"}, labels(got))
	})

	t.Run("a test when nothing else calls it", func(t *testing.T) {
		repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": storeGo, "store/store_test.go": storeTest}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store_test.go:3-5 TestLoad calls Load"}, labels(got))
	})

	t.Run("many call sites", func(t *testing.T) {
		// Typed, no call is a same-named method's: past maxCallSites they
		// are still callers.
		repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": storeGo}
		for i := range maxCallSites + 1 {
			repo[fmt.Sprintf("app/f%02d.go", i)] = fmt.Sprintf("package app\n\nimport \"example.com/m/store\"\n\nfunc F%d(s *store.Store) {\n\ts.Load(\"k\")\n}\n", i)
		}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		want := []string{"store/store.go:3-5 definition of Store"}
		for i := range maxCallers {
			want = append(want, fmt.Sprintf("app/f%02d.go:5-7 F%d calls Load; %d of %d callers", i, i, maxCallers, maxCallSites+1))
		}
		assert.Equal(t, want, labels(got))
	})

	t.Run("a long caller shows the lines around the call", func(t *testing.T) {
		long := "package app\n\nimport \"example.com/m/store\"\n\nfunc Long(s *store.Store) {\n" + strings.Repeat("\t_ = 1\n", 30) + "\ts.Load(\"k\")\n" + strings.Repeat("\t_ = 2\n", 30) + "}\n"
		repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": storeGo, "app/long.go": long}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		call := lineOf(t, long, "s.Load")
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", fmt.Sprintf("app/long.go:%d-%d Long calls Load; lines around the call, Long is lines 5-67", call-callerWindow, call+callerWindow)}, labels(got))
	})
}

func TestRelated_CallersOverTheSiteCap(t *testing.T) {
	// Over maxCallSites, only callers whose call provably reaches the
	// changed function are shown: through the caller's imports, or bare in
	// its own file or Go package. The closest come first, and the label
	// says how many there are.
	many := func(repo fakeRepo, n int, name func(i int) string, content func(i int) string) fakeRepo {
		for i := range n {
			repo[name(i)] = content(i)
		}
		return repo
	}
	tests := []struct {
		name string
		repo fakeRepo
		path string // the changed file
		line string // the changed line
		want []string
	}{
		{
			name: "TypeScript, closest first; a call Bark can't follow is left out",
			repo: many(fakeRepo{
				"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n",
				"lib/cjs.js":    "const { format } = require('./format');\n\nfunction e() {\n  format(5);\n}\n",
				"lib/same.ts":   "import { format } from './format';\n\nexport function s() {\n  format(1);\n}\n",
			}, maxCallSites+1, func(i int) string { return fmt.Sprintf("app/a%02d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { format } from '../lib/format';\n\nexport function a%d() {\n  format(%d);\n}\n", i, i)
			}),
			path: "lib/format.ts", line: "return x",
			want: []string{
				"lib/same.ts:3-5 s calls format; 4 of 14 callers",
				"app/a00.ts:3-5 a0 calls format; 4 of 14 callers",
				"app/a01.ts:3-5 a1 calls format; 4 of 14 callers",
				"app/a02.ts:3-5 a2 calls format; 4 of 14 callers",
			},
		},
		{
			name: "Python, same-named methods of other values are left out",
			repo: many(fakeRepo{
				"pkg/__init__.py": "",
				"pkg/accounts.py": "def get(name):\n    return name\n",
				"pkg/use.py":      "from . import accounts\n\n\ndef a():\n    accounts.get('a')\n",
			}, maxCallSites+1, func(i int) string { return fmt.Sprintf("pkg/d%02d.py", i) }, func(i int) string {
				return fmt.Sprintf("def d%d(counts):\n    return counts.get('k')\n", i)
			}),
			path: "pkg/accounts.py", line: "return name",
			want: []string{"pkg/use.py:4-5 a calls get"},
		},
		{
			name: "Go package function",
			repo: many(fakeRepo{
				"go.mod":          "module example.com/m\n",
				"store/format.go": "package store\n\nfunc Format(x int) int {\n\treturn x\n}\n",
				"store/use.go":    "package store\n\nfunc use() int {\n\treturn Format(1)\n}\n",
			}, maxCallSites+1, func(i int) string { return fmt.Sprintf("app/f%02d.go", i) }, func(i int) string {
				return fmt.Sprintf("package app\n\nimport \"example.com/m/store\"\n\nfunc F%d() int {\n\treturn store.Format(%d)\n}\n", i, i)
			}),
			path: "store/format.go", line: "return x",
			want: []string{
				"store/use.go:3-5 use calls Format; 4 of 14 callers",
				"app/f00.go:5-7 F0 calls Format; 4 of 14 callers",
				"app/f01.go:5-7 F1 calls Format; 4 of 14 callers",
				"app/f02.go:5-7 F2 calls Format; 4 of 14 callers",
			},
		},
		{
			name: "a call that reaches it after one that doesn't, in the same caller",
			repo: many(fakeRepo{
				"pkg/__init__.py": "",
				"pkg/accounts.py": "def get(name):\n    return name\n",
				"pkg/use.py":      "from . import accounts\n\n\ndef a(counts):\n    counts.get('k')\n    accounts.get('a')\n",
			}, maxCallSites+1, func(i int) string { return fmt.Sprintf("pkg/d%02d.py", i) }, func(i int) string {
				return fmt.Sprintf("def d%d(counts):\n    return counts.get('k')\n", i)
			}),
			path: "pkg/accounts.py", line: "return name",
			want: []string{"pkg/use.py:4-6 a calls get"},
		},
		{
			name: "a long caller shows the lines around the call that reaches it",
			repo: many(fakeRepo{
				"pkg/__init__.py": "",
				"pkg/accounts.py": "def get(name):\n    return name\n",
				"pkg/use.py": "from . import accounts\n\n\ndef a(counts):\n    counts.get('k')\n" +
					strings.Repeat("    x = 1\n", 45) + "    accounts.get('a')\n",
			}, maxCallSites+1, func(i int) string { return fmt.Sprintf("pkg/d%02d.py", i) }, func(i int) string {
				return fmt.Sprintf("def d%d(counts):\n    return counts.get('k')\n", i)
			}),
			path: "pkg/accounts.py", line: "return name",
			want: []string{"pkg/use.py:41-51 a calls get; lines around the call, a is lines 4-51"},
		},
		{
			name: "named in over maxGrepFiles files",
			repo: many(fakeRepo{
				"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n",
			}, maxGrepFiles+5, func(i int) string { return fmt.Sprintf("app/a%02d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { format } from '../lib/format';\n\nexport function a%d() {\n  format(%d);\n}\n", i, i)
			}),
			path: "lib/format.ts", line: "return x",
			want: []string{
				"app/a00.ts:3-5 a0 calls format; 4 of 55 callers",
				"app/a01.ts:3-5 a1 calls format; 4 of 55 callers",
				"app/a02.ts:3-5 a2 calls format; 4 of 55 callers",
				"app/a03.ts:3-5 a3 calls format; 4 of 55 callers",
			},
		},
		{
			// Past maxGrepFiles most matches are same-named functions of
			// other packages (Intl.NumberFormat's format, prettier's), so only
			// callers that reach it count, however few call sites there are.
			name: "named in over maxGrepFiles files, few call sites",
			repo: many(many(fakeRepo{
				"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n",
				"app/right.ts":  "import { format } from '../lib/format';\n\nexport function right() {\n  format(1);\n}\n",
			}, 3, func(i int) string { return fmt.Sprintf("app/p%d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { format } from 'prettier';\n\nexport function p%d() {\n  format(%d);\n}\n", i, i)
			}), maxGrepFiles, func(i int) string { return fmt.Sprintf("docs/d%02d.ts", i) }, func(i int) string {
				return "// See format.\nexport const d = 1;\n"
			}),
			path: "lib/format.ts", line: "return x",
			want: []string{"app/right.ts:3-5 right calls format"},
		},
		{
			name: "named in over maxCallerGrepFiles files",
			repo: many(fakeRepo{
				"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n",
			}, maxCallerGrepFiles+1, func(i int) string { return fmt.Sprintf("app/a%03d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { format } from '../lib/format';\n\nexport function a%d() {\n  format(%d);\n}\n", i, i)
			}),
			path: "lib/format.ts", line: "return x",
		},
		{
			name: "a method named in over maxGrepFiles files",
			repo: many(fakeRepo{
				"lib/format.ts": "export class F {\n  format(x: number) {\n    return x;\n  }\n}\n",
			}, maxGrepFiles+1, func(i int) string { return fmt.Sprintf("app/a%02d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { F } from '../lib/format';\n\nexport function a%d(f: F) {\n  f.format(%d);\n}\n", i, i)
			}),
			path: "lib/format.ts", line: "return x",
		},
		{
			name: "only tests call it: the closest, labelled",
			repo: fakeRepo{
				"lib/format.ts":   "export function format(x: number) {\n  return x;\n}\n",
				"app/a.test.ts":   "import { format } from '../lib/format';\n\nexport function a() {\n  format(1);\n}\n",
				"app/b.test.ts":   "import { format } from '../lib/format';\n\nexport function b() {\n  format(2);\n}\n",
				"lib/one.test.ts": "import { format } from './format';\n\nexport function c() {\n  format(3);\n}\n",
			},
			path: "lib/format.ts", line: "return x",
			want: []string{"lib/one.test.ts:3-5 c calls format; 1 of 3 callers"},
		},
		{
			name: "under the cap, closest first too",
			repo: many(fakeRepo{
				"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n\nexport function all() {\n  return format(0);\n}\n",
			}, 5, func(i int) string { return fmt.Sprintf("app/a%d.ts", i) }, func(i int) string {
				return fmt.Sprintf("import { format } from '../lib/format';\n\nexport function a%d() {\n  format(%d);\n}\n", i, i)
			}),
			path: "lib/format.ts", line: "return x",
			want: []string{
				"lib/format.ts:5-7 all calls format; 4 of 6 callers",
				"app/a0.ts:3-5 a0 calls format; 4 of 6 callers",
				"app/a1.ts:3-5 a1 calls format; 4 of 6 callers",
				"app/a2.ts:3-5 a2 calls format; 4 of 6 callers",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := lineOf(t, tt.repo[tt.path], tt.line)

			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.path, changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_LongDefinitionIsCut(t *testing.T) {
	long := "package app\n\nfunc helper() {\n" + strings.Repeat("\t_ = 1\n", 80) + "}\n"
	repo := fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\thelper()\n}\n", "app/helper.go": long}

	got := findRelated(t, repo, addDiff(repo, "app/app.go", 4, 4), RelatedOptions{})

	require.Len(t, got, 1)
	assert.Equal(t, fmt.Sprintf("app/helper.go:3-%d definition of helper (first %d of 82 lines)", 2+maxDefinitionLines, maxDefinitionLines), labels(got)[0])
	assert.Len(t, got[0].Lines, maxDefinitionLines)
}

func TestRelated_Budget(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	// Store (3 lines) fits, Load (6) doesn't, helper (3) does.
	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{MaxLines: 6})

	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/helper.go:3-5 definition of helper"}, labels(got))
}

// On a tight budget every changed function gets its closest caller before
// any gets a second one: callers take turns, not files' order.
func TestRelated_CallersTakeTurns(t *testing.T) {
	caller := func(name, callee string) string {
		return "package app\n\nfunc " + name + "() {\n\t" + callee + "()\n" + strings.Repeat("\t_ = 1\n", 6) + "}\n"
	}
	repo := fakeRepo{
		"app/a.go":  "package app\n\nfunc A() {\n\t_ = 1\n}\n",
		"app/b.go":  "package app\n\nfunc B() {\n\t_ = 1\n}\n",
		"app/a1.go": caller("a1", "A"),
		"app/a2.go": caller("a2", "A"),
		"app/a3.go": caller("a3", "A"),
		"app/b1.go": caller("b1", "B"),
	}
	diff := addDiff(repo, "app/a.go", 4, 4) + addDiff(repo, "app/b.go", 4, 4)

	got := findRelated(t, repo, diff, RelatedOptions{MaxLines: 30})

	assert.Equal(t, []string{"app/a1.go:3-11 a1 calls A", "app/b1.go:3-11 b1 calls B", "app/a2.go:3-11 a2 calls A"}, labels(got))
}

func TestRelated_Skip(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{Skip: map[string]bool{"store/store.go": true}})

	assert.Equal(t, []string{"app/helper.go:3-5 definition of helper"}, labels(got))
}

// A definition the diff changes is shown by the diff itself.
func TestRelated_DefinitionInTheDiff(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo}
	diff := addDiff(repo, "app/app.go", lineOf(t, appGo, "helper(v, n)"), lineOf(t, appGo, "helper(v, n)")) +
		addDiff(repo, "app/helper.go", 4, 4)

	assert.Empty(t, findRelated(t, repo, diff, RelatedOptions{}))
}

func TestRelated_Focus(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	// The diff only touches helper's body; the finding is on Run.
	diff := addDiff(repo, "app/helper.go", 4, 4)
	run := lineOf(t, appGo, "return helper")

	got := findRelated(t, repo, diff, RelatedOptions{Focus: map[string][]int{"app/app.go": {run}}})

	// Every call and type in Run, not just the focused line; helper is in
	// the diff.
	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store.go:8-13 definition of Load"}, labels(got))
}

func TestRelated_FocusCallers(t *testing.T) {
	repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	diff := addDiff(repo, "app/helper.go", 4, 4)

	got := findRelated(t, repo, diff, RelatedOptions{Focus: map[string][]int{"store/store.go": {lineOf(t, storeGo, "return s.data")}}})

	// The focused line reads s.data, a field of Store.
	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"}, labels(got))
}

func TestRelated_OtherLanguages(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "typescript",
			repo: fakeRepo{
				"src/app.ts":  "import { format } from './fmt';\n\nexport function run(x: string) {\n  return format(x);\n}\n",
				"src/fmt.ts":  "export const format = (s: string) => {\n  return s.trim();\n};\n",
				"src/main.ts": "import { run } from './app';\n\nfunction main() {\n  run('x');\n}\n",
			},
			file: "src/app.ts", change: "return format(x)",
			want: []string{"src/fmt.ts:1-3 definition of format", "src/main.ts:3-5 main calls run"},
		},
		{
			name: "python",
			repo: fakeRepo{
				"app/run.py":  "from app.fmt import fmt\n\n\ndef run(x):\n    return fmt(x)\n",
				"app/fmt.py":  "def fmt(s):\n    return s.strip()\n",
				"app/main.py": "from app.run import run\n\n\ndef main():\n    run('x')\n",
			},
			file: "app/run.py", change: "return fmt(x)",
			want: []string{"app/fmt.py:1-2 definition of fmt", "app/main.py:4-5 main calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_UnreadableAndUnsupportedFiles(t *testing.T) {
	repo := fakeRepo{"notes.txt": "helper\n", "app/helper.go": helperGo}
	diff := "diff --git a/missing.go b/missing.go\n--- a/missing.go\n+++ b/missing.go\n@@ -1,0 +1 @@\n+helper()\n" +
		addDiff(repo, "notes.txt", 1, 1)

	assert.Empty(t, findRelated(t, repo, diff, RelatedOptions{}))
}

func TestFormatRelated(t *testing.T) {
	assert.Empty(t, FormatRelated(nil))

	got := FormatRelated([]piece.Piece{{Path: "a.go", Start: 7, End: 8, Label: "definition of F", Lines: []string{"func F() {", "}"}}})

	assert.True(t, strings.HasPrefix(got, "## Related code\n\n"), got)
	assert.Contains(t, got, "\n### a.go:7-8 (definition of F)\n\n7\tfunc F() {\n8\t}\n")
}

// git.ReviewDiff must keep matching ignoreChecker, or Related silently
// treats .barkignore'd files like any other.
var _ ignoreChecker = git.ReviewDiff{}

// ignoringRepo is a fakeRepo whose .barkignore leaves out the directories
// in ignored.
type ignoringRepo struct {
	fakeRepo
	ignored []string
}

func (r ignoringRepo) IgnoredFiles(context.Context) func(string) bool {
	return func(p string) bool { return slices.Contains(r.ignored, path.Dir(p)) }
}

func TestRelated_SameNamedDefinitionsInIgnoredFiles(t *testing.T) {
	load := func(pkg string) string {
		return "pub fn load() -> &'static str {\n    \"" + pkg + "\"\n}\n"
	}
	tests := []struct {
		name string
		pkgs []string
		want []string
	}{
		{"ignored files don't make a name ambiguous", []string{"store", "gen1", "gen2"}, []string{"store/f.rs:1-3 definition of load"}},
		{"two candidates are both shown, ignored or not", []string{"store", "gen1"}, []string{"gen1/f.rs:1-3 definition of load", "store/f.rs:1-3 definition of load"}},
		{"a definition only in an ignored file is shown", []string{"gen1"}, []string{"gen1/f.rs:1-3 definition of load"}},
		{"too many ignored candidates stay ambiguous", []string{"gen1", "gen2", "gen3"}, nil},
		{"too many others stay ambiguous", []string{"store", "cache", "disk", "gen1"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := ignoringRepo{fakeRepo{"app/app.rs": "fn run() {\n    load();\n}\n"}, []string{"gen1", "gen2", "gen3"}}
			for _, p := range tt.pkgs {
				repo.fakeRepo[p+"/f.rs"] = load(p)
			}
			got := Related(t.Context(), addDiff(repo.fakeRepo, "app/app.rs", 2, 2), repo, RelatedOptions{MaxLines: 1000})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_IgnoredFilesDontCountTowardsTooCommon(t *testing.T) {
	repo := ignoringRepo{fakeRepo{"app/app.rs": "fn run() {\n    helper();\n}\n", "app/helper.rs": rustHelper}, []string{"gen"}}
	for i := range maxGrepFiles {
		repo.fakeRepo[fmt.Sprintf("gen/f%d.rs", i)] = "// helper\n"
	}

	got := Related(t.Context(), addDiff(repo.fakeRepo, "app/app.rs", 2, 2), repo, RelatedOptions{MaxLines: 1000})
	assert.Equal(t, []string{"app/helper.rs:1-3 definition of helper"}, labels(got))
}

const rustHelper = "fn helper(v: &str) -> &str {\n    v\n}\n"

func TestRelated_SearchesAllNamesAtOnce(t *testing.T) {
	repo := fakeRepo{
		"app/app.rs":    "fn run(s: &Store) -> String {\n    let v = s.load(\"key\");\n    helper(&v).to_owned()\n}\n",
		"app/helper.rs": rustHelper,
		"app/store.rs":  "struct Store {}\n",
	}
	batches := 0

	got := Related(t.Context(), addDiff(repo, "app/app.rs", 1, 3), batchGrep{repo, &batches}, RelatedOptions{MaxLines: 1000})

	assert.Equal(t, []string{"app/store.rs:1-1 definition of Store", "app/helper.rs:1-3 definition of helper"}, labels(got))
	assert.Equal(t, 1, batches)
}

// batchGrep answers GrepWords from the fake repo and fails single-word
// searches, so the test shows nothing falls back to them.
type batchGrep struct {
	repo    fakeRepo
	batches *int
}

func (b batchGrep) NewSideFile(ctx context.Context, p string) ([]byte, error) {
	return b.repo.NewSideFile(ctx, p)
}

func (b batchGrep) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return b.repo.RepoFile(ctx, p)
}

func (b batchGrep) Grep(context.Context, string, ...string) ([]string, error) {
	return nil, errors.New("searched one word at a time")
}

func (b batchGrep) GrepWords(ctx context.Context, words []string, globs ...string) (map[string][]string, error) {
	*b.batches++
	out := map[string][]string{}
	for _, w := range words {
		if paths, _ := b.repo.Grep(ctx, w, globs...); len(paths) > 0 {
			out[w] = paths
		}
	}
	return out, nil
}

func TestRelated_TooCommonNames(t *testing.T) {
	repo := fakeRepo{"app/app.rs": "fn run() {\n    helper();\n}\n", "app/helper.rs": rustHelper}
	for i := range maxGrepFiles {
		repo[fmt.Sprintf("other/f%d.rs", i)] = "// helper\n"
	}

	assert.Empty(t, findRelated(t, repo, addDiff(repo, "app/app.rs", 2, 2), RelatedOptions{}))
}

func TestRelated_MethodSignaturesAreNotCallers(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "go interface",
			repo: fakeRepo{
				"go.mod":         "module example.com/m\n",
				"app/app.go":     appGo,
				"store/store.go": storeGo,
				"app/loader.go":  "package app\n\ntype Loader interface {\n\tLoad(key string) string\n}\n",
			},
			file: "store/store.go", change: "return s.data[key]",
			want: []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"},
		},
		{
			name: "typescript interface",
			repo: fakeRepo{
				"src/app.ts":    "export function run(x: string) {\n  return x.trim();\n}\n",
				"src/main.ts":   "import { run } from './app';\n\nfunction main() {\n  run('x');\n}\n",
				"src/runner.ts": "export interface Runner {\n  run(x: string): string;\n}\n",
			},
			file: "src/app.ts", change: "return x.trim()",
			want: []string{"src/main.ts:3-5 main calls run"},
		},
		{
			name: "rust trait",
			repo: fakeRepo{
				"src/app.rs":  "pub fn run(x: &str) -> String {\n    x.trim().to_owned()\n}\n",
				"src/main.rs": "fn main() {\n    run(\"x\");\n}\n",
				"src/lib.rs":  "pub trait Runner {\n    fn run(x: &str) -> String;\n}\n",
			},
			file: "src/app.rs", change: "x.trim()",
			want: []string{"src/main.rs:1-3 main calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A name followed by ( in a comment, docstring, string, regex or format
// specifier is text, not a call; a call in an f-string's or template's
// substitution, a nested format field included, is code.
func TestRelated_CommentsAndStringsAreNotCallers(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "go",
			repo: fakeRepo{
				"go.mod":         "module example.com/m\n",
				"app/app.go":     appGo,
				"store/store.go": storeGo,
				"app/report.go": "package app\n\nimport \"example.com/m/store\"\n\nfunc Report(s *store.Store) string {\n" +
					"\t// s.Load(key) is cached.\n\t/* s.Load(key) */\n\treturn \"s.Load(key) failed\" + `s.Load(x)`\n}\n",
			},
			file: "store/store.go", change: "return s.data[key]",
			want: []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"},
		},
		{
			name: "python",
			repo: fakeRepo{
				"app/fmt.py":  "def run(x):\n    return x\n",
				"app/main.py": "from app.fmt import run\n\n\ndef main():\n    run('x')\n",
				"app/doc.py": "from app.fmt import run\n\n\ndef doc():\n    \"\"\"Then:\n\n        run(...)\n    \"\"\"\n" +
					"    # run(x) first\n    return 'call run() first' + f\"run() {1}\" + f\"{1:run()}\"\n",
				"app/fstr.py": "from app.fmt import run\n\n\ndef show():\n    return f\"value: {run('x')}\"\n",
				"app/spec.py": "from app.fmt import run\n\n\ndef width():\n    return f\"{1:{run('x')}>10}\"\n",
			},
			file: "app/fmt.py", change: "return x",
			want: []string{"app/fstr.py:4-5 show calls run", "app/main.py:4-5 main calls run", "app/spec.py:4-5 width calls run"},
		},
		{
			name: "typescript",
			repo: fakeRepo{
				"src/app.ts":  "export function run(x: string) {\n  return x.trim();\n}\n",
				"src/main.ts": "import { run } from './app';\n\nfunction main() {\n  run('x');\n}\n",
				"src/doc.ts": "import { run } from './app';\n\nfunction doc() {\n  // run('x') first\n  /* run(x) */\n" +
					"  return 'run() failed' + \"run()\" + `run() ${1}` + /run()/.source;\n}\n",
				"src/tpl.ts": "import { run } from './app';\n\nfunction show() {\n  return `value: ${run('x')}`;\n}\n",
			},
			file: "src/app.ts", change: "return x.trim()",
			want: []string{"src/main.ts:3-5 main calls run", "src/tpl.ts:3-5 show calls run"},
		},
		{
			name: "jsx text",
			repo: fakeRepo{
				"src/app.tsx":  "export function run(x: string) {\n  return x.trim();\n}\n",
				"src/main.tsx": "import { run } from './app';\n\nfunction Main() {\n  return <p>{run('x')}</p>;\n}\n",
				"src/help.tsx": "import { run } from './app';\n\nfunction Help() {\n  return <p>Call run() first</p>;\n}\n",
			},
			file: "src/app.tsx", change: "return x.trim()",
			want: []string{"src/main.tsx:3-5 Main calls run"},
		},
		{
			name: "rust",
			repo: fakeRepo{
				"src/app.rs":  "pub fn run(x: &str) -> String {\n    x.trim().to_owned()\n}\n",
				"src/main.rs": "fn main() {\n    run(\"x\");\n}\n",
				"src/doc.rs":  "/// run(x) first\nfn doc() -> &'static str {\n    // run(x)\n    /* run(x) */\n    \"run() failed\"\n}\n",
			},
			file: "src/app.rs", change: "x.trim()",
			want: []string{"src/main.rs:1-3 main calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_CallersShownElsewhere(t *testing.T) {
	// A caller the diff shows, or that is already a piece, is left out
	// before the choice between production and test callers and before
	// the cut to maxCallers, so it doesn't take another caller's place.
	t.Run("a production caller the diff shows leaves the test", func(t *testing.T) {
		storeTest := "package store\n\nfunc TestLoad(t *testing.T) {\n\t(&Store{}).Load(\"k\")\n}\n"
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": storeGo, "store/store_test.go": storeTest}
		storeLoad := lineOf(t, storeGo, "return s.data[key]")
		appRun := lineOf(t, appGo, "n := len(v)")
		diff := addDiff(repo, "store/store.go", storeLoad, storeLoad) + addDiff(repo, "app/app.go", appRun, appRun)
		got := findRelated(t, repo, diff, RelatedOptions{})
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store_test.go:3-5 TestLoad calls Load"}, labels(got))
	})

	t.Run("a caller the diff shows takes no slot", func(t *testing.T) {
		repo := fakeRepo{
			"lib/format.ts": "export function format(x: number) {\n  return x;\n}\n",
			"lib/same.ts":   "import { format } from './format';\n\nexport function s() {\n  const y = 2;\n  format(y);\n}\n",
		}
		for i := range maxCallers {
			repo[fmt.Sprintf("app/a%d.ts", i)] = fmt.Sprintf("import { format } from '../lib/format';\n\nexport function a%d() {\n  format(%d);\n}\n", i, i)
		}
		diff := addDiff(repo, "lib/format.ts", 2, 2) + addDiff(repo, "lib/same.ts", 4, 4)
		got := findRelated(t, repo, diff, RelatedOptions{})
		assert.Equal(t, []string{
			"app/a0.ts:3-5 a0 calls format",
			"app/a1.ts:3-5 a1 calls format",
			"app/a2.ts:3-5 a2 calls format",
			"app/a3.ts:3-5 a3 calls format",
		}, labels(got))
	})

	t.Run("a caller already shown takes no slot", func(t *testing.T) {
		// a0 to a3 call both changed functions: they are shown once, as
		// callers of both, and second's slots go to a4.
		repo := fakeRepo{"lib/lib.ts": "export function first() {\n  return 1;\n}\n\nexport function second() {\n  return 2;\n}\n"}
		for i := range maxCallers {
			repo[fmt.Sprintf("app/a%d.ts", i)] = fmt.Sprintf("import { first, second } from '../lib/lib';\n\nexport function a%d() {\n  return first() + second();\n}\n", i)
		}
		repo["app/a4.ts"] = "import { second } from '../lib/lib';\n\nexport function a4() {\n  return second();\n}\n"
		diff := addDiff(repo, "lib/lib.ts", 2, 2) + addDiff(repo, "lib/lib.ts", 6, 6)
		got := findRelated(t, repo, diff, RelatedOptions{})
		assert.Equal(t, []string{
			// Callers take turns: second's closest after first's.
			"app/a0.ts:3-5 a0 calls first, second",
			"app/a4.ts:3-5 a4 calls second",
			"app/a1.ts:3-5 a1 calls first, second",
			"app/a2.ts:3-5 a2 calls first, second",
			"app/a3.ts:3-5 a3 calls first, second",
		}, labels(got))
	})

	t.Run("a definition that calls the change says so", func(t *testing.T) {
		repo := fakeRepo{
			"lib/lib.ts":  "export function search(x: number) {\n  return x;\n}\n",
			"lib/grep.ts": "import { search } from './lib';\n\nexport function grep(x: number) {\n  return search(x);\n}\n",
			"app/app.ts":  "import { grep } from '../lib/grep';\n\nexport function app() {\n  return grep(1);\n}\n",
		}
		diff := addDiff(repo, "lib/lib.ts", 2, 2) + addDiff(repo, "app/app.ts", 4, 4)
		got := findRelated(t, repo, diff, RelatedOptions{})
		assert.Equal(t, []string{"lib/grep.ts:3-5 definition of grep; calls search"}, labels(got))
	})

	t.Run("a long caller shown around two calls", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("import { first, second } from '../lib/lib';\n\nexport function app() {\n")
		for range 45 {
			b.WriteString("  const x = 1;\n")
		}
		b.WriteString("  return first() + second();\n}\n")
		repo := fakeRepo{
			"lib/lib.ts": "export function first() {\n  return 1;\n}\n\nexport function second() {\n  return 2;\n}\n",
			"app/app.ts": b.String(),
		}
		diff := addDiff(repo, "lib/lib.ts", 2, 2) + addDiff(repo, "lib/lib.ts", 6, 6)
		got := findRelated(t, repo, diff, RelatedOptions{})
		assert.Equal(t, []string{"app/app.ts:39-50 app calls first, second; lines around the call, app is lines 3-50"}, labels(got))
	})
}

func TestRelated_DeletionAboveADeclaration(t *testing.T) {
	// A deletion has no new-side line: the diff maps it to the line after
	// it. That line being a declaration's first line doesn't make the
	// deletion part of the declaration.
	const store = "package store\n\ntype Store struct {\n\tdata map[string]string\n}\n\nfunc (s *Store) Load(key string) string {\n\t_ = 1\n\treturn s.data[key]\n}\n"
	load := lineOf(t, store, "func (s *Store) Load")
	callers := func(t *testing.T, repo fakeRepo, diff string) []string {
		t.Helper()
		var out []string
		for _, l := range labels(findRelated(t, repo, diff, RelatedOptions{})) {
			if strings.Contains(l, " calls ") {
				out = append(out, l)
			}
		}
		return out
	}

	t.Run("a declaration deleted above it", func(t *testing.T) {
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": store}
		diff := deleteDiff(repo, "store/store.go", load, "func (s *Store) Old() {", "}", "")
		assert.Empty(t, callers(t, repo, diff))
	})

	t.Run("its doc comment deleted", func(t *testing.T) {
		// Documentation changes neither what it does nor how it is called.
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": store}
		diff := deleteDiff(repo, "store/store.go", load, "// Load is nil-safe.")
		assert.Empty(t, callers(t, repo, diff))
	})

	t.Run("a line deleted inside it", func(t *testing.T) {
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": store}
		diff := deleteDiff(repo, "store/store.go", load+1, "\tif s == nil {", "\t\treturn \"\"", "\t}")
		assert.Equal(t, []string{"app/app.go:5-9 Run calls Load"}, callers(t, repo, diff))
	})

	t.Run("a line deleted before its closing brace", func(t *testing.T) {
		repo := fakeRepo{"go.mod": "module example.com/m\n", "app/app.go": appGo, "store/store.go": store}
		diff := deleteDiff(repo, "store/store.go", lineOf(t, store, "\treturn s.data")+1, "\t_ = 2")
		assert.Equal(t, []string{"app/app.go:5-9 Run calls Load"}, callers(t, repo, diff))
	})

	t.Run("its decorator deleted", func(t *testing.T) {
		// A decorator changes how it is called.
		repo := fakeRepo{
			"pkg/__init__.py": "",
			"pkg/util.py":     "def describe(x):\n    return x\n",
			"pkg/use.py":      "from .util import describe\n\n\ndef a():\n    describe(1)\n",
		}
		diff := deleteDiff(repo, "pkg/util.py", 1, "@staticmethod")
		assert.Equal(t, []string{"pkg/use.py:4-5 a calls describe"}, callers(t, repo, diff))
	})

	t.Run("the types on its first line", func(t *testing.T) {
		// The line after the deletion is unchanged: what it names is no
		// definition the change needs.
		repo := fakeRepo{
			"store/config.go": "package store\n\ntype Config struct {\n\tName string\n}\n",
			"store/load.go":   "package store\n\nfunc Load(c Config) string {\n\treturn c.Name\n}\n",
		}
		diff := deleteDiff(repo, "store/load.go", 3, "func Old() {", "}", "")
		assert.Empty(t, labels(findRelated(t, repo, diff, RelatedOptions{})))
	})

	t.Run("a decorated field deleted above it", func(t *testing.T) {
		repo := fakeRepo{
			"lib/facade.ts": "export class Facade {\n  load() {\n    return 1;\n  }\n}\n",
			"app/a.ts":      "import { Facade } from '../lib/facade';\n\nexport function a(f: Facade) {\n  return f.load();\n}\n",
		}
		diff := deleteDiff(repo, "lib/facade.ts", 2, "  @Input() name: string;")
		assert.Empty(t, callers(t, repo, diff))
	})

	t.Run("a method deleted above it in a class", func(t *testing.T) {
		repo := fakeRepo{
			"lib/facade.ts": "export class Facade {\n  load() {\n    return 1;\n  }\n}\n",
			"app/a.ts":      "import { Facade } from '../lib/facade';\n\nexport function a(f: Facade) {\n  return f.load();\n}\n",
		}
		diff := deleteDiff(repo, "lib/facade.ts", 2, "  loadOld() {", "    return 0;", "  }", "")
		assert.Empty(t, callers(t, repo, diff))
	})
}

func TestDeletedAboveLines(t *testing.T) {
	// d is the line after the deleted block: true if the block is no part
	// of what is on d, false if it ends with d's decorators or attributes.
	tests := []struct {
		name    string
		file    string // a.ts if empty
		removed []string
		want    bool
	}{
		{"a function", "", []string{"func old() {", "}", ""}, true},
		{"a doc comment", "", []string{"// kept is one."}, true},
		{"a decorator", "", []string{"@staticmethod"}, false},
		{"a Rust attribute", "", []string{"#[inline]"}, false},
		{"a decorator then a blank line", "", []string{"@cache", ""}, false},
		{"a multi-line decorator", "", []string{"@pytest.mark.parametrize(", "    \"x\",", "    [1, 2],", ")"}, false},
		{"a multi-line Angular decorator", "", []string{"@Component({", "  selector: 'app-x',", "})"}, false},
		{"a multi-line Rust attribute", "", []string{"#[derive(", "    Debug,", ")]"}, false},
		{"a decorated function", "", []string{"@cache", "def old():", "    return 1", ""}, true},
		{"a decorated field", "", []string{"  @Input() name: string;"}, true},
		{"a decorator then its field", "", []string{"  @Input()", "  name: string;"}, true},
		{"a decorated method", "", []string{"  @HostListener('click')", "  onClick() {", "    return 1;", "  }"}, true},
		{"the end of a function before it", "", []string{"    return 1;", "  }", "@Component({", "})"}, false},
		{"a lone @", "", []string{"@"}, true},
		{"a decorator and a comment", "a.py", []string{"@cache  # memoized"}, false},
		{"a decorator with arguments and a comment", "", []string{"@Input() // the name"}, false},
		{"a bracket in a decorator's string", "", []string{`@deprecated("use foo() instead :)")`}, false},
		{"a bracket in a multi-line decorator's string", "a.py", []string{"@pytest.mark.parametrize(", `    "expr",`, `    [")"],`, ")"}, false},
		{"a bracket in a template string", "", []string{"@Component({", "  template: `<p>(</p>`,", "})"}, false},
		{"a bracket in a decorator's comment", "", []string{"@Component({", "  selector: 'app-x', // (was app-y", "})"}, false},
		{"a bracket in a decorator's Python comment", "a.py", []string{"@pytest.mark.parametrize(  # (cases", "    \"x\", [1],", ")"}, false},
		{"a bracket in a decorator's block comment", "", []string{"@Component({ /* ( */", "})"}, false},
		{"a decorated call with a bracket in a string", "", []string{`@foo("(") bar()`}, true},
		{"an escaped quote in a decorator's string", "", []string{`@deprecated("say \")\"")`}, false},
		{"a Rust attribute then a function with lifetimes", "a.rs", []string{"#[inline]", "fn f<'a>(x: &'a str) -> &'a str {", "    x", "}"}, true},
		{"a Rust function with bracket chars then an attribute", "a.rs", []string{"fn f(c: char) -> bool {", "    c == '(' || c == '\"'", "}", "#[inline]"}, false},
		{"a Rust function with escaped and multi-byte chars then an attribute", "a.rs", []string{"fn f(c: char) -> bool {", "    c == '\\'' || c == '\\u{28}' || c == 'é' || c == '('", "}", "#[inline]"}, false},
		{"a Rust attribute with a lifetime then a function", "a.rs", []string{"#[inline]", "fn f<'a>(x: &'a str) -> char {", "    '('", "}"}, true},
		{"a block comment before a decorator's arguments", "", []string{"@Component /* note */ ({", "  selector: 'app-x',", "})"}, false},
		{"a Rust line ending in a char's escape", "a.rs", []string{"let c = '\\"}, true},
		{"a string after a decorator's name", "a.scss", []string{`@import "foo.css";`}, true},
		{"a string between a decorator's name and arguments", "", []string{`@foo "bar" ()`}, true},
		{"a bracket in a Rust attribute's string", "a.rs", []string{"#[doc = \"(\"]"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := cmp.Or(tt.file, "a.ts")
			repo := fakeRepo{file: "x\nkept\n"}
			got := deletedAboveLines(deleteDiff(repo, file, 2, tt.removed...))
			assert.Equal(t, map[string]map[int]bool{file: {2: tt.want}}, got)
		})
	}

	t.Run("a deletion replaced by an added line", func(t *testing.T) {
		diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -2,2 +2,2 @@\n-old\n+new\n kept\n"
		assert.Empty(t, deletedAboveLines(diff)["a.go"])
	})
}

func TestRustChar(t *testing.T) {
	// How many bytes after the opening ' a char literal takes; 0 for a
	// lifetime or a quote that doesn't close on its line.
	tests := []struct {
		s    string
		want int
	}{
		{"'('", 2},
		{"'é'", 3},
		{`'\''`, 3},
		{`'\u{28}'`, 7},
		{"'a>", 0},
		{"'a", 0},
		{"'", 0},
		{`'\`, 0},
		{`'\'`, 0},
		{"'\\\nlet x = '('", 0},
		{"'\\u\nlet x = '('", 0},
		{"'\n'", 0},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, rustChar(tt.s), "%q", tt.s)
	}
}

func TestRelated_LocalFunctionCallers(t *testing.T) {
	// A function declared inside another one is a local name: only its
	// enclosing function calls it by that name. A same-named call
	// elsewhere, a namespace's function (fmt.odds()) or another
	// function's local, is another function's.
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "typescript",
			repo: fakeRepo{
				"src/format.ts": "export function odds(v: number) {\n  return v.toFixed(2);\n}\n",
				"src/cache.tsx": "export function Cache(props: { c: number[] }) {\n  const odds = () => props.c.filter(x => x > 0);\n" +
					"  const fresh = () => odds().length;\n  return <p>{fresh()}</p>;\n}\n\n" +
					"export function Other(props: { c: number[] }) {\n  const odds = () => props.c.length;\n  return <p>{odds()}</p>;\n}\n",
				"src/page.tsx": "import * as fmt from './format';\n\nexport function Page(props: { o: number }) {\n  return <p>{fmt.odds(props.o)}</p>;\n}\n",
				"src/bare.ts":  "import { odds } from './format';\n\nexport function label(o: number) {\n  return odds(o);\n}\n",
			},
			file: "src/cache.tsx", change: "props.c.filter",
			want: []string{"src/cache.tsx:3-3 fresh calls odds"},
		},
		{
			name: "jsx",
			repo: fakeRepo{
				"src/list.tsx": "export function List(props: { xs: string[] }) {\n  const Row = (p: { x: string }) => <li>{p.x.trim()}</li>;\n" +
					"  const Rows = () => <ul>{props.xs.map(x => <Row x={x} />)}</ul>;\n  return <Rows />;\n}\n",
				"src/ui.tsx":   "export function Row(p: { x: string }) {\n  return <p>{p.x}</p>;\n}\n",
				"src/page.tsx": "import { Row } from './ui';\n\nexport function Page() {\n  return <Row x=\"a\" />;\n}\n",
			},
			file: "src/list.tsx", change: "p.x.trim()",
			want: []string{"src/list.tsx:3-3 Rows calls Row"},
		},
		{
			name: "python",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/stats.py":    "def total(rows):\n    return len(rows)\n",
				"pkg/report.py": "def build(rows):\n    def total():\n        return sum(rows)\n\n    def double():\n        return total() * 2\n\n    return double()\n\n\n" +
					"def other(rows):\n    def total():\n        return 0\n\n    return total()\n",
				"pkg/main.py": "from pkg import stats\n\n\ndef run():\n    return stats.total([1])\n",
			},
			file: "pkg/report.py", change: "return sum(rows)",
			want: []string{"pkg/report.py:5-6 double calls total"},
		},
		{
			// A parameter of the name, in a function inside the scope,
			// is another value.
			name: "shadowed by a parameter",
			repo: fakeRepo{
				"src/outer.ts": "export function outer() {\n  function helper() {\n    return 1 + 1;\n  }\n" +
					"  function run(helper: () => number) {\n    return helper();\n  }\n" +
					"  function use() {\n    return helper();\n  }\n  return run(use);\n}\n",
			},
			file: "src/outer.ts", change: "return 1 + 1",
			want: []string{"src/outer.ts:8-10 use calls helper"},
		},
		{
			// let and const are the block's: after it, the name is the
			// module's function again.
			name: "block scope",
			repo: fakeRepo{
				"src/outer.ts": "function helper() {\n  return 0;\n}\n\nexport function outer() {\n  {\n" +
					"    const helper = () => 2 + 2;\n    const a = () => helper();\n    a();\n  }\n" +
					"  const b = () => helper();\n  return b();\n}\n",
			},
			file: "src/outer.ts", change: "2 + 2",
			want: []string{"src/outer.ts:8-8 a calls helper"},
		},
		{
			// A namespace's exported function is its member, not local.
			name: "namespace export",
			repo: fakeRepo{
				"src/fmt.ts":  "export namespace Fmt {\n  export function odds(v: number) {\n    return v.toFixed(2);\n  }\n}\n",
				"src/page.ts": "import { Fmt } from './fmt';\n\nexport function label(v: number) {\n  return Fmt.odds(v);\n}\n",
			},
			file: "src/fmt.ts", change: "v.toFixed(2)",
			want: []string{"src/page.ts:3-5 label calls odds"},
		},
		{
			// global makes a nested def the module's function.
			name: "python global",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/setup.py": "def init():\n    global helper\n\n    def helper():\n        return 3 + 3\n\n\n" +
					"def run():\n    return helper()\n",
			},
			file: "pkg/setup.py", change: "3 + 3",
			want: []string{"pkg/setup.py:8-9 run calls helper"},
		},
		{
			// nonlocal binds nothing: the call reaches outer's helper.
			name: "python call through nonlocal",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 4 + 4\n\n    def run():\n        nonlocal helper\n        return helper()\n\n" +
					"    return run()\n",
			},
			file: "pkg/outer.py", change: "4 + 4",
			want: []string{"pkg/outer.py:5-7 run calls helper"},
		},
		{
			// A def under nonlocal rebinds outer's helper, which outer also
			// binds to None: which one run calls can't be told. other
			// calls the module's helper.
			name: "python def rebinding a nonlocal",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def helper():\n    return 0\n\n\ndef outer():\n    helper = None\n\n    def setup():\n        nonlocal helper\n\n" +
					"        def helper():\n            return 5 + 5\n\n    def run():\n        return helper()\n\n    setup()\n    return run()\n\n\n" +
					"def other():\n    return helper()\n",
			},
			file: "pkg/outer.py", change: "5 + 5",
			want: nil,
		},
		{
			// A write through nonlocal is outer's: whether run calls the
			// def or None can't be told.
			name: "python write through nonlocal",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 7 + 7\n\n    def swap():\n        nonlocal helper\n        helper = None\n\n" +
					"    def run():\n        return helper()\n\n    swap()\n    return run()\n",
			},
			file: "pkg/outer.py", change: "7 + 7",
			want: nil,
		},
		{
			// del unbinds outer's helper: the call after it isn't the def's.
			name: "python del through nonlocal",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 6 + 6\n\n    def run():\n        nonlocal helper\n        del helper\n" +
					"        return helper()\n\n    return run()\n",
			},
			file: "pkg/outer.py", change: "6 + 6",
			want: nil,
		},
		{
			// An earlier sibling's own helper doesn't enclose run: the del
			// is still outer's.
			name: "python del through nonlocal after a sibling",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 8 + 8\n\n    def other():\n        helper = 1\n        return helper\n\n" +
					"    def run():\n        nonlocal helper\n        del helper\n        return helper()\n\n    return run()\n",
			},
			file: "pkg/outer.py", change: "8 + 8",
			want: nil,
		},
		{
			// A del after the call binds no other value: the call reaches
			// the def or fails.
			name: "python del after the call",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 9 + 9\n\n    def run():\n        return helper()\n\n" +
					"    x = run()\n    del helper\n    return x\n",
			},
			file: "pkg/outer.py", change: "9 + 9",
			want: []string{"pkg/outer.py:5-6 run calls helper"},
		},
		{
			// run is defined after the del: its call never reaches the def.
			name: "python del before the call",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 10 + 10\n\n    del helper\n\n" +
					"    def run():\n        return helper()\n\n    return run()\n",
			},
			file: "pkg/outer.py", change: "10 + 10",
			want: nil,
		},
		{
			// An assignment after the del is another value: which one run
			// calls can't be told.
			name: "python del then a rebinding",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 12 + 12\n\n    def run():\n        return helper()\n\n" +
					"    x = run()\n    del helper\n    helper = None\n    return run()\n",
			},
			file: "pkg/outer.py", change: "12 + 12",
			want: nil,
		},
		{
			// A del alone makes helper run's local: the call before it
			// isn't outer's def.
			name: "python del making the name local",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/outer.py": "def outer():\n    def helper():\n        return 11 + 11\n\n    def run():\n        x = helper()\n        del helper\n        return x\n\n" +
					"    return run()\n",
			},
			file: "pkg/outer.py", change: "11 + 11",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_LocalNameHidesTopLevelFunction(t *testing.T) {
	// In TypeScript, a bare call whose name a function or block binds (a
	// nested function calling itself, a parameter) is that local's, not a
	// top-level function's of another file, even when the file doesn't
	// import that function. A name destructured from a dynamic import is
	// what that module exports, comments (a bundler's) and all.
	repo := fakeRepo{
		"src/lazy.ts": "export async function viaDynamic() {\n  const { installedVersion } = await import('./version');\n" +
			"  return installedVersion('a');\n}\n\nexport async function viaOtherModule() {\n" +
			"  const { installedVersion } = await import('./other');\n  return installedVersion('a');\n}\n\n" +
			"export async function viaUnresolved() {\n  const { installedVersion } = await import('@ext/versions');\n" +
			"  return installedVersion('a');\n}\n\nexport async function viaCommented() {\n" +
			"  const { installedVersion } = await /* lazy */ import(/* webpackChunkName: \"v\" */ './version');\n" +
			"  return installedVersion('a');\n}\n",
		"src/other.ts":   "export function installedVersion(name: string) {\n  return name;\n}\n",
		"src/version.ts": "export function installedVersion(name: string) {\n  return name.trim();\n}\n",
		"src/migrate.ts": "function makeResolver() {\n  function installedVersion(n: string): string {\n" +
			"    return n ? installedVersion('') : n;\n  }\n  return installedVersion;\n}\n\n" +
			"export function viaParam(installedVersion: (n: string) => string) {\n  return installedVersion('a');\n}\n",
		"src/use.ts": "import { installedVersion } from './version';\n\nexport function viaImport() {\n  return installedVersion('a');\n}\n",
	}
	line := lineOf(t, repo["src/version.ts"], "name.trim()")

	got := findRelated(t, repo, addDiff(repo, "src/version.ts", line, line), RelatedOptions{})

	assert.Equal(t, []string{
		"src/lazy.ts:1-4 viaDynamic calls installedVersion",
		"src/lazy.ts:16-19 viaCommented calls installedVersion",
		"src/use.ts:3-5 viaImport calls installedVersion",
	}, labels(got))
}

func TestRelated_GoFunctionCallers(t *testing.T) {
	const rootGo = "package cmd\n\nfunc ExitCode(err error) int {\n\treturn 1\n}\n"
	change := lineOf(t, rootGo, "return 1")

	tests := []struct {
		name   string
		caller string // a file calling something named ExitCode
		path   string
		want   []string
	}{
		{
			name:   "unqualified in the same package",
			path:   "cmd/run.go",
			caller: "package cmd\n\nfunc Run() int {\n\treturn ExitCode(nil)\n}\n",
			want:   []string{"cmd/run.go:3-5 Run calls ExitCode"},
		},
		{
			name:   "qualified with the package name",
			path:   "main.go",
			caller: "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "qualified with an import alias",
			path:   "main.go",
			caller: "package main\n\nimport c \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(c.ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "unqualified through a dot import",
			path:   "main.go",
			caller: "package main\n\nimport . \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "an alias for another package",
			path:   "main.go",
			caller: "package main\n\nimport cmd \"example.com/m/other\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
		},
		{
			name:   "a method of the same name",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\tvar exitErr *exec.ExitError\n\treturn exitErr.ExitCode()\n}\n",
		},
		{
			name:   "a method on a call's result",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\treturn wait().ExitCode()\n}\n",
		},
		{
			name:   "unqualified in another package",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\tExitCode := func() int { return 0 }\n\treturn ExitCode()\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"go.mod": "module example.com/m\n", "cmd/root.go": rootGo, tt.path: tt.caller}
			got := findRelated(t, repo, addDiff(repo, "cmd/root.go", change, change), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_GoFunctionCallersByImport(t *testing.T) {
	const rootGo = "package cmd\n\nfunc ExitCode(err error) int {\n\treturn 1\n}\n"
	const libGo = "package lib\n\nfunc Do() int {\n\treturn 1\n}\n"

	tests := []struct {
		name   string
		repo   fakeRepo
		change string // the changed file
		want   []string
	}{
		{
			name: "an unaliased import of another package with the same name",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"github.com/other/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "an unaliased import of the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name: "a local variable named like the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"run/run.go":  "package run\n\nfunc Run() int {\n\tcmd := start()\n\treturn cmd.ExitCode()\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "a package named unlike its directory",
			repo: fakeRepo{
				"go.mod":        "module example.com/m\n",
				"genai/root.go": strings.Replace(rootGo, "package cmd", "package gemini", 1),
				"main.go":       "package main\n\nimport \"example.com/m/genai\"\n\nfunc main() {\n\tos.Exit(gemini.ExitCode(nil))\n}\n",
			},
			change: "genai/root.go",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name: "several dot imports",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport (\n\t. \"example.com/m/cmd\"\n\t. \"example.com/m/other\"\n)\n\nfunc main() {\n\tos.Exit(ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
			want:   []string{"main.go:8-10 main calls ExitCode"},
		},
		{
			name: "a method on an index or call that mentions the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\t_ = values[cmd].ExitCode()\n\t_ = fn(cmd).ExitCode()\n\t_ = fn(cmd) .ExitCode()\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "a package in a nested module",
			repo: fakeRepo{
				"go.mod":            "module example.com/m\n",
				"tools/go.mod":      "module example.com/tools\n",
				"tools/cmd/root.go": rootGo,
				"tools/main.go":     "package main\n\nimport \"example.com/tools/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "tools/cmd/root.go",
			want:   []string{"tools/main.go:5-7 main calls ExitCode"},
		},
		{
			name: "the root package through an alias",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport l \"example.com/lib\"\n\nfunc X() int {\n\treturn l.Do()\n}\n",
			},
			change: "lib.go",
			want:   []string{"sub/x.go:5-7 X calls Do"},
		},
		{
			name: "the root package without an alias",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport \"example.com/lib\"\n\nfunc X() int {\n\treturn lib.Do()\n}\n",
			},
			change: "lib.go",
			want:   []string{"sub/x.go:5-7 X calls Do"},
		},
		{
			name: "the root package without a go.mod",
			repo: fakeRepo{
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport t \"example.com/other/tasks\"\n\nfunc X() int {\n\treturn t.Do()\n}\n",
			},
			change: "lib.go",
		},
		{
			name: "another package's function named like a root one",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport \"example.com/other/tasks\"\n\nfunc X() int {\n\treturn tasks.Do()\n}\n",
			},
			change: "lib.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.change], "return 1")
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.change, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A Go function passed as a value, not called, is looked up only where it
// can be told: a function of an imported package (prreview.Withdraw), or a
// method value on a receiver of a known repository type (api.Fixtures).
func TestRelated_GoFunctionValues(t *testing.T) {
	const prGo = "package prreview\n\nfunc Withdraw(n int) error {\n\treturn nil\n}\n"
	const clientGo = "package client\n\ntype Client struct {\n\tRetry func() error\n}\n\nfunc (c *Client) Fixtures() error {\n\treturn nil\n}\n"
	const otherGo = "package other\n\ntype Other struct{}\n\nfunc (o *Other) Fixtures() error {\n\treturn nil\n}\n\nfunc (o *Other) Retry() error {\n\treturn nil\n}\n\nfunc Withdraw(n int) error {\n\treturn nil\n}\n"
	wantClient := []string{"client/client.go:3-5 definition of Client"}

	tests := []struct {
		name string
		body string // the changed line, in func Run(api *client.Client, x Unknown, s Source)
		want []string
	}{
		{
			name: "a package function as an argument",
			body: "conclude(prreview.Withdraw)",
			want: []string{"prreview/pr.go:3-5 definition of Withdraw"},
		},
		{
			name: "a package function assigned",
			body: "f := prreview.Withdraw",
			want: []string{"prreview/pr.go:3-5 definition of Withdraw"},
		},
		{
			name: "a package function in a composite literal",
			body: "_ = Hooks{Done: prreview.Withdraw}",
			want: []string{"prreview/pr.go:3-5 definition of Withdraw"},
		},
		{
			name: "a package function returned",
			body: "return prreview.Withdraw",
			want: []string{"prreview/pr.go:3-5 definition of Withdraw"},
		},
		{
			name: "a package outside the repository",
			body: "conclude(strings.Withdraw)",
		},
		{
			name: "a method value on a typed receiver",
			body: "fetch := api.Fixtures",
			want: append(slices.Clone(wantClient), "client/client.go:7-9 definition of Fixtures"),
		},
		{
			name: "a field of the name, not a method",
			body: "retry := api.Retry",
			want: wantClient,
		},
		{
			name: "an untyped receiver",
			body: "fetch := x.Fixtures",
		},
		{
			name: "an interface's method",
			body: "fetch := s.Fixtures",
			// The interface's declaration, then what implements it.
			want: []string{
				"app/app.go:10-12 definition of Source",
				"client/client.go:7-9 Client.Fixtures implements Source.Fixtures", "other/other.go:5-7 Other.Fixtures implements Source.Fixtures",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := "package app\n\nimport (\n\t\"strings\"\n\n\t\"example.com/m/client\"\n\t\"example.com/m/prreview\"\n)\n\n" +
				"type Source interface {\n\tFixtures() error\n}\n\n" +
				"func Run(api *client.Client, x Unknown, s Source) any {\n\t" + tt.body + "\n\treturn nil\n}\n"
			repo := fakeRepo{
				"go.mod":           "module example.com/m\n",
				"prreview/pr.go":   prGo,
				"client/client.go": clientGo,
				"other/other.go":   otherGo,
				"app/app.go":       app,
			}
			line := lineOf(t, app, tt.body)
			got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A bare call whose name a TypeScript or Python import or local function
// binds is that declaration, found without a search: one letter is enough
// then (<A>, c()), and a same-named declaration elsewhere isn't it.
func TestRelated_ImportedAndLocalFunctions(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "an imported one-letter component",
			repo: fakeRepo{
				"src/ui.tsx":   "export function A(props: { href: string }) {\n  return <a href={props.href} />;\n}\n",
				"src/page.tsx": "import { A } from './ui';\n\nexport function Page(props: { id: string }) {\n  return <A href={props.id} />;\n}\n",
			},
			file: "src/page.tsx", change: "<A href",
			want: []string{"src/ui.tsx:1-3 definition of A"},
		},
		{
			name: "an imported one-letter function",
			repo: fakeRepo{
				"src/fmt.ts":  "export function f(n: number) {\n  return n.toFixed(2);\n}\n",
				"src/page.ts": "import { f } from './fmt';\n\nexport function page(n: number) {\n  return f(n);\n}\n",
			},
			file: "src/page.ts", change: "return f(n)",
			want: []string{"src/fmt.ts:1-3 definition of f"},
		},
		{
			name: "a local one-letter arrow function",
			repo: fakeRepo{
				"src/cache.tsx": "export function Cache(props: { cache: () => number[] }) {\n  const c = () => props.cache();\n  const n = () => c().length;\n  return <p>{n()}</p>;\n}\n",
			},
			file: "src/cache.tsx", change: "c().length",
			want: []string{"src/cache.tsx:2-2 definition of c"},
		},
		{
			name: "a local function, not a same-named one elsewhere",
			repo: fakeRepo{
				"src/format.ts": "export function odds(v: number) {\n  return v.toFixed(2);\n}\n",
				"src/cache.tsx": "export function Cache(props: { c: number[] }) {\n  const odds = () => props.c.length;\n  const n = () => odds() + 1;\n  return <p>{n()}</p>;\n}\n",
			},
			file: "src/cache.tsx", change: "odds() + 1",
			want: []string{"src/cache.tsx:2-2 definition of odds"},
		},
		{
			name: "a one-letter parameter",
			repo: fakeRepo{
				"src/c.ts":    "export function c() {\n  return 1;\n}\n",
				"src/page.ts": "export function page(c: () => number) {\n  return c();\n}\n",
			},
			file: "src/page.ts", change: "return c()",
		},
		{
			name: "a one-letter name neither imported nor local",
			repo: fakeRepo{
				"src/c.ts":    "export function c() {\n  return 1;\n}\n",
				"src/page.ts": "export function page() {\n  return c();\n}\n",
			},
			file: "src/page.ts", change: "return c()",
		},
		{
			name: "a python import and a local function",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/ui.py":       "def A(x):\n    return x\n",
				"pkg/page.py":     "from pkg.ui import A\n\n\ndef page(n):\n    def c():\n        return n\n    return A(c())\n",
			},
			file: "pkg/page.py", change: "return A(c())",
			want: []string{"pkg/ui.py:1-2 definition of A", "pkg/page.py:5-6 definition of c"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// JavaScript names may hold $ (RxJS's flag$, jQuery's $el): they are
// declared, called and searched for like any other, and flag$ is not flag.
func TestRelated_DollarNames(t *testing.T) {
	const flagsTS = "export function flagState$(n: number) {\n  return n;\n}\n\nexport function flagState(n: number) {\n  return n;\n}\n"
	const authTS = "export class Auth {\n  canDelete$(id: string) {\n    return this.deletePermitted$(id);\n  }\n\n" +
		"  canEdit(id: string) {\n    return this.deletePermitted(id);\n  }\n\n" +
		"  private deletePermitted$(id: string) {\n    return id;\n  }\n\n" +
		"  private deletePermitted(id: string) {\n    return id;\n  }\n}\n"
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "a definition",
			repo: fakeRepo{
				"src/flags.ts": flagsTS,
				"src/page.ts":  "import { flagState$ } from './flags';\n\nexport function page() {\n  return flagState$(1).pipe();\n}\n",
			},
			file: "src/page.ts", change: "flagState$(1)",
			want: []string{"src/flags.ts:1-3 definition of flagState$"},
		},
		{
			name: "a definition found by name",
			repo: fakeRepo{
				"src/flags.ts": flagsTS,
				"src/page.ts":  "export function page(svc: { x: number }) {\n  return $loader(svc.x);\n}\n",
				"src/load.ts":  "export function $loader(n: number) {\n  return n;\n}\n",
			},
			file: "src/page.ts", change: "$loader(",
			want: []string{"src/load.ts:1-3 definition of $loader"},
		},
		{
			name: "callers of a $ method",
			repo: fakeRepo{"src/auth.ts": authTS},
			file: "src/auth.ts", change: "return id;",
			want: []string{"src/auth.ts:2-4 canDelete$ calls deletePermitted$"},
		},
		{
			name: "callers of the method without $",
			repo: fakeRepo{"src/auth.ts": authTS},
			file: "src/auth.ts", change: "private deletePermitted(",
			want: []string{"src/auth.ts:6-8 canEdit calls deletePermitted"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A TypeScript class field the change reads through this, whose value is
// derived by a call (an NgRx ComponentStore's this.select(...), a
// computed signal), is shown like a definition: what the observable or
// signal holds. Injected services, plain values and fields of other
// classes aren't.
func TestRelated_DerivedFieldsThroughThis(t *testing.T) {
	const storeTS = "export class Store {\n" +
		"  readonly items$ = this.select((s) => s.items);\n" + // 2
		"  readonly service = inject(Service);\n" + // 3
		"  count = 0;\n" + // 4
		"  readonly total = computed(() =>\n    this.count + 1,\n  );\n" + // 5-7
		"  readonly subject = new Subject<number>();\n" + // 8
		"  readonly long$ = this.select(\n    this.items$,\n    (xs) => xs.length,\n  );\n" + // 9-12
		"\n" +
		"  run() {\n" + // 14
		"    return [withLatestFrom(this.items$), this.total(), this.service, this.count, this.subject];\n" +
		"  }\n" +
		"}\n"
	tests := []struct {
		name   string
		change string
		want   []string
	}{
		{
			name:   "derived fields the change reads",
			change: "withLatestFrom",
			want:   []string{"src/store.ts:2-2 definition of items$", "src/store.ts:5-7 definition of total"},
		},
		{
			name:   "in another field's value",
			change: "    this.items$,",
			want:   []string{"src/store.ts:2-2 definition of items$"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/store.ts": storeTS}
			line := lineOf(t, storeTS, tt.change)
			got := findRelated(t, repo, addDiff(repo, "src/store.ts", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A change in a local function changes the functions around it too: their
// callers are looked up.
func TestRelated_ChangeInALocalFunction(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "typescript",
			repo: fakeRepo{
				"src/doc.ts": "export const patchDoc = (n: number) => {\n  const inner = () => {\n    return n + 1;\n  };\n  return inner();\n};\n",
				"src/app.ts": "import { patchDoc } from './doc';\n\nexport function save() {\n  return patchDoc(1);\n}\n",
			},
			file: "src/doc.ts", change: "return n + 1",
			want: []string{"src/app.ts:3-5 save calls patchDoc"},
		},
		{
			name: "python, two levels",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/doc.py":      "def patch_doc(n):\n    def outer():\n        def inner():\n            return n + 1\n        return inner()\n    return outer()\n",
				"pkg/app.py":      "from pkg.doc import patch_doc\n\n\ndef save():\n    return patch_doc(1)\n",
			},
			file: "pkg/doc.py", change: "return n + 1",
			want: []string{"pkg/app.py:4-5 save calls patch_doc"},
		},
		{
			name: "a local function in a one-line local function",
			repo: fakeRepo{
				"src/doc.ts": "export function patchDoc(n: number) {\n  const f = () => { const a = () => n + 1; return a(); };\n  return f();\n}\n",
				"src/app.ts": "import { patchDoc } from './doc';\n\nexport function save() {\n  return patchDoc(1);\n}\n",
			},
			file: "src/doc.ts", change: "n + 1",
			want: []string{"src/app.ts:3-5 save calls patchDoc"},
		},
		{
			name: "two local functions on one line",
			repo: fakeRepo{
				"src/doc.ts": "export function patchDoc(n: number) {\n  const a = () => n + 1, b = () => n + 2;\n  return a() + b();\n}\n",
				"src/app.ts": "import { patchDoc } from './doc';\n\nexport function save() {\n  return patchDoc(1);\n}\n",
			},
			file: "src/doc.ts", change: "n + 1",
			want: []string{"src/app.ts:3-5 save calls patchDoc"},
		},
		{
			name: "a method's local function",
			repo: fakeRepo{
				"src/store.ts": "export class Store {\n  load(n: number) {\n    const inner = () => n + 1;\n    return inner();\n  }\n}\n",
				"src/app.ts":   "import { Store } from './store';\n\nexport function save(s: Store) {\n  return s.load(1);\n}\n",
			},
			file: "src/store.ts", change: "n + 1",
			want: []string{"src/app.ts:3-5 save calls load"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			done := make(chan []piece.Piece, 1)
			go func() { done <- findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{}) }()
			select {
			case got := <-done:
				assert.Equal(t, tt.want, labels(got))
			case <-time.After(10 * time.Second):
				t.Fatal("Related did not return")
			}
		})
	}
}

// A TypeScript call may pass type arguments: createWorkspace<T>(...), also
// awaited, which the grammar parses as a call of await createWorkspace.
func TestRelated_TypeScriptTypeArguments(t *testing.T) {
	const wsTS = "export async function createWorkspace<T>(opts: T) {\n  return opts;\n}\n"
	tests := []struct {
		name   string
		app    string
		change string // in app.ts, or "" for the change in ws.ts
		want   []string
	}{
		{
			name:   "a definition, awaited",
			app:    "import { createWorkspace } from './ws';\n\nexport async function main() {\n  return await createWorkspace<Preset>({});\n}\n",
			change: "await createWorkspace",
			want:   []string{"src/ws.ts:1-3 definition of createWorkspace"},
		},
		{
			name:   "a definition",
			app:    "import { createWorkspace } from './ws';\n\nexport function main() {\n  return createWorkspace<Record<string, number[]>>({});\n}\n",
			change: "return createWorkspace",
			want:   []string{"src/ws.ts:1-3 definition of createWorkspace"},
		},
		{
			name: "a caller, awaited",
			app:  "import { createWorkspace } from './ws';\n\nexport async function main() {\n  return await createWorkspace<Preset>({});\n}\n",
			want: []string{"src/app.ts:3-5 main calls createWorkspace"},
		},
		{
			name: "a caller",
			app:  "import { createWorkspace } from './ws';\n\nexport function main() {\n  return createWorkspace<Record<string, number[]>>({});\n}\n",
			want: []string{"src/app.ts:3-5 main calls createWorkspace"},
		},
		{
			name: "a comparison is no call",
			app:  "import { createWorkspace } from './ws';\n\nexport function main(a: number) {\n  return createWorkspace < a && a > (1);\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/ws.ts": wsTS, "src/app.ts": tt.app}
			file, line := "src/ws.ts", 2
			if tt.change != "" {
				file, line = "src/app.ts", lineOf(t, tt.app, tt.change)
			}
			got := findRelated(t, repo, addDiff(repo, file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A default export is called under whatever name its import gives it.
func TestRelated_DefaultImportCallers(t *testing.T) {
	const genTS = "export default async function generator(tree: number) {\n  return tree;\n}\n"
	tests := []struct {
		name string
		spec string
		want []string
	}{
		{
			name: "another name",
			spec: "import runGenerator from './generator';\n\nexport async function setup() {\n  await runGenerator(1);\n}\n",
			want: []string{"src/run.ts:3-5 setup calls generator"},
		},
		{
			name: "another module's default",
			spec: "import runGenerator from './other';\n\nexport async function setup() {\n  await runGenerator(1);\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"src/generator.ts": genTS,
				"src/other.ts":     "export default function other() {\n  return 1;\n}\n",
				"src/run.ts":       tt.spec,
			}
			got := findRelated(t, repo, addDiff(repo, "src/generator.ts", 2, 2), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A call outside any declaration (a file's top level, a test framework's
// callbacks) is a caller too: the file around it is shown.
func TestRelated_CallersOutsideDeclarations(t *testing.T) {
	const sumTS = "export function sum(n: number) {\n  return n;\n}\n"
	var long strings.Builder
	long.WriteString("import { sum } from './sum';\n\ndescribe('sum', () => {\n")
	for range 40 {
		long.WriteString("  const x = 1;\n")
	}
	long.WriteString("  it('adds', () => {\n    expect(sum(1)).toBe(1);\n  });\n});\n")
	tests := []struct {
		name string
		repo fakeRepo
		want []string
	}{
		{
			name: "a top-level call",
			repo: fakeRepo{"src/main.ts": "import { sum } from './sum';\n\nconsole.info(sum(1));\n"},
			want: []string{"src/main.ts:1-3 main.ts calls sum"},
		},
		{
			name: "in test callbacks, around the call",
			repo: fakeRepo{"src/sum.spec.ts": long.String()},
			want: []string{"src/sum.spec.ts:35-47 sum.spec.ts calls sum; lines around the call"},
		},
		{
			name: "another function of the name",
			repo: fakeRepo{"src/main.ts": "import { sum } from './other';\n\nconsole.info(sum(1));\n", "src/other.ts": sumTS},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/sum.ts": sumTS}
			maps.Copy(repo, tt.repo)
			got := findRelated(t, repo, addDiff(repo, "src/sum.ts", 2, 2), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A call in a class field's value (an NgRx effect) is the field's: each
// field is a caller of its own, not one window of the class.
func TestRelated_CallersInClassFields(t *testing.T) {
	const apiTS = "export class Api {\n  getAbsences(id: string) {\n    return id;\n  }\n}\n"
	var b strings.Builder
	b.WriteString("import { inject } from '@angular/core';\nimport { Api } from './api';\n\nexport class Effects {\n  private readonly api = inject(Api);\n\n")
	b.WriteString("  load$ = createEffect(() =>\n    this.api.getAbsences('a'),\n  );\n\n")
	for range 40 {
		b.WriteString("  n = 1;\n")
	}
	b.WriteString("  other$ = createEffect(() => this.api.getAbsences('b'));\n}\n")
	repo := fakeRepo{"src/api.ts": apiTS, "src/effects.ts": b.String()}

	got := findRelated(t, repo, addDiff(repo, "src/api.ts", 3, 3), RelatedOptions{})

	assert.Equal(t, []string{
		"src/effects.ts:7-9 load$ calls getAbsences",
		"src/effects.ts:51-51 other$ calls getAbsences",
	}, labels(got))
}

// A line of a long type that declares two names the change uses is shown
// once, labelled with both names, the same on every run.
func TestRelated_MembersOnOneLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("package tui\n\ntype Model struct {\n\twidth, height int\n")
	for i := range 70 {
		fmt.Fprintf(&b, "\tfield%d string\n", i)
	}
	b.WriteString("}\n")
	repo := fakeRepo{
		"tui/model.go": b.String(),
		"tui/view.go":  "package tui\n\nfunc (m Model) View() int {\n\treturn m.width * m.height\n}\n",
	}

	// The members are a map, so one run may pass by chance.
	for range 20 {
		got := relatedTo(t, repo, "tui/view.go", "m.width * m.height")
		require.Equal(t, []string{"tui/model.go:4-4 height, width in Model, lines 3-75"}, got)
	}
}

// Members starting on one line and both cut to maxDefinitionLines end up
// with the same range; their order mustn't depend on the map.
func TestDefinitionPieces_SameCutRange(t *testing.T) {
	d := decl{path: "a.go", name: "T", start: 1, end: 400, members: map[string][]member{
		"a": {{span: span{10, 200}}},
		"b": {{span: span{10, 300}}},
	}}
	for range 20 {
		got := labels(definitionPieces(d, map[string]bool{"a": true, "b": true}))
		require.Equal(t, []string{"a.go:10-69 a in T, lines 1-400", "a.go:10-69 b in T, lines 1-400"}, got)
	}
}

// A minified file, such as Yarn's committed release bundle, is never shown
// as a definition: its lines are thousands of characters long.
func TestRelated_MinifiedFilesAreLeftOut(t *testing.T) {
	bundle := "#!/usr/bin/env node\n" +
		"function isArray(e){return Array.isArray(e)}" + strings.Repeat(";var a=1", 400) + "\n"
	app := "export function use(x: unknown) {\n  return Array.isArray(x);\n}\n"
	repo := fakeRepo{".yarn/releases/yarn-3.4.1.cjs": bundle, "src/app.ts": app}
	line := lineOf(t, app, "Array.isArray")

	got := findRelated(t, repo, addDiff(repo, "src/app.ts", line, line), RelatedOptions{})

	assert.Empty(t, labels(got), "the bundle's isArray isn't Array's")
}

// A piece is capped by bytes too: one line can hold a whole program.
func TestRelated_PieceOverTheByteCap(t *testing.T) {
	short := strings.Repeat("\t_ = 1\n", 40)
	tests := []struct {
		name, body string
		kept       bool
	}{
		{name: "short lines", body: short, kept: true},
		{name: "a line over maxLineChars", body: "\t_ = \"" + strings.Repeat("x", maxLineChars) + "\"\n"},
		{name: "lines over maxPieceChars together", body: strings.Repeat("\t_ = \""+strings.Repeat("x", maxLineChars-10)+"\"\n", maxPieceChars/(maxLineChars-10)+1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			helper := "package app\n\n" + strings.Repeat("// padding\n", 300) + "func helper() {\n" + tt.body + "}\n\nfunc other() {}\n"
			repo := fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\thelper()\n\tother()\n}\n", "app/helper.go": helper}

			got := strings.Join(labels(findRelated(t, repo, addDiff(repo, "app/app.go", 4, 5), RelatedOptions{})), "\n")

			assert.Equal(t, tt.kept, strings.Contains(got, "definition of helper"), got)
			assert.Contains(t, got, "definition of other")
		})
	}
}

// A file averaging over maxAverageLineChars a line is minified; a short
// file with long lines isn't.
func TestMinified(t *testing.T) {
	assert.True(t, minified([]byte(strings.Repeat("x", 2*maxAverageLineChars)+"\nyy\n")))
	assert.True(t, minified([]byte(strings.Repeat("x", maxAverageLineChars+1))), "no trailing newline")
	assert.False(t, minified([]byte("// "+strings.Repeat("x", 150)+"\nexport { a } from './a';\n")))
	assert.False(t, minified(nil))
}

// Names may hold letters outside ASCII (café, école, straße): they are
// looked up, and their calls found, as ASCII names are. A Python name
// that NFKC normalization changes (ﬁle is file to Python) is left out.
func TestRelated_NonASCIINames(t *testing.T) {
	gomod := "module example.com/m\n"
	tests := []struct {
		name         string
		repo         fakeRepo
		path, at     string
		want, reject []string
	}{
		{
			name: "go, a definition",
			repo: fakeRepo{"go.mod": gomod,
				"app/a.go": "package app\n\nfunc café() int {\n\treturn 1\n}\n\nfunc école() int {\n\treturn 2\n}\n",
				"app/b.go": "package app\n\nfunc use() int {\n\treturn café() + école()\n}\n"},
			path: "app/b.go", at: "return café()",
			want: []string{"app/a.go:3-5 definition of café", "app/a.go:7-9 definition of école"},
		},
		{
			name: "go, callers, bare and through the package",
			repo: fakeRepo{"go.mod": gomod,
				"lib/a.go": "package lib\n\nfunc Éclair() int {\n\treturn 1\n}\n\nfunc use() int {\n\treturn Éclair()\n}\n",
				"app/b.go": "package app\n\nimport \"example.com/m/lib\"\n\nfunc viaPackage() int {\n\treturn lib.Éclair()\n}\n",
				"app/c.go": "package app\n\nfunc notIt() int {\n\treturn xÉclair()\n}\n",
				"app/d.go": "package app\n\nfunc viaField(v struct{ Éclair func() int }) int {\n\treturn v.Éclair()\n}\n",
				"app/x.go": "package app\n\nfunc xÉclair() int {\n\treturn 0\n}\n",
			},
			path: "lib/a.go", at: "return 1",
			want:   []string{"lib/a.go:7-9 use calls Éclair", "app/b.go:5-7 viaPackage calls Éclair"},
			reject: []string{"notIt calls", "viaField calls"},
		},
		{
			name: "go, a method on a receiver of a typed name",
			repo: fakeRepo{"go.mod": gomod,
				"app/a.go": "package app\n\ntype Straße struct{}\n\nfunc (s *Straße) Load() {\n\t_ = 1\n}\n\ntype Other struct{}\n\nfunc (o *Other) Load() {}\n",
				"app/b.go": "package app\n\nfunc use(straße *Straße) {\n\tstraße.Load()\n}\n"},
			path: "app/b.go", at: "straße.Load()",
			want: []string{"app/a.go:5-7 definition of Load"}, reject: []string{"app/a.go:11-11 definition of Load"},
		},
		{
			name: "typescript, $ and letters outside ASCII",
			repo: fakeRepo{
				"src/a.ts":   "export function $refresh() {\n  return 1;\n}\nexport function café() {\n  return 2;\n}\n",
				"src/use.ts": "import { $refresh, café } from './a';\n\nexport function f() {\n  return $refresh() + café();\n}\n"},
			path: "src/use.ts", at: "return $refresh",
			want: []string{"src/a.ts:1-3 definition of $refresh", "src/a.ts:4-6 definition of café"},
		},
		{
			name: "typescript, a caller",
			repo: fakeRepo{
				"src/a.ts":   "export function café() {\n  return 1;\n}\n",
				"src/use.ts": "import { café } from './a';\n\nexport function f() {\n  return café();\n}\n"},
			path: "src/a.ts", at: "return 1",
			want: []string{"src/use.ts:3-5 f calls café"},
		},
		{
			name: "python, a definition",
			repo: fakeRepo{
				"app/a.py": "def café():\n    return 1\n",
				"app/b.py": "from app.a import café\n\n\ndef use():\n    return café()\n"},
			path: "app/b.py", at: "return café()",
			want: []string{"app/a.py:1-2 definition of café"},
		},
		{
			name: "python reads a name as NFKC normalizes it",
			repo: fakeRepo{"app/__init__.py": "",
				"app/a.py": "def ﬁnal():\n    return 1\n",
				"app/b.py": "from app.a import final\n\n\ndef use():\n    return ﬁnal()\n"},
			path: "app/b.py", at: "return ﬁnal()",
			want: []string{"app/a.py:1-2 definition of final"},
		},
		{
			name: "python, a parameter NFKC makes the name",
			repo: fakeRepo{"app/__init__.py": "",
				"app/a.py": "def final():\n    return 1\n",
				"app/b.py": "from app.a import final\n\n\ndef use(ﬁnal):\n    return final()\n"},
			path: "app/b.py", at: "return final()",
			reject: []string{"definition of final"},
		},
		{
			name: "go doesn't normalize names",
			repo: fakeRepo{"go.mod": gomod,
				"app/a.go": "package app\n\nfunc ﬁle() int {\n\treturn 1\n}\n\nfunc file() int {\n\treturn 2\n}\n",
				"app/b.go": "package app\n\nfunc use() int {\n\treturn ﬁle()\n}\n"},
			path: "app/b.go", at: "return ﬁle()",
			want: []string{"app/a.go:3-5 definition of ﬁle"}, reject: []string{"app/a.go:7-9"},
		},
		{
			name: "go, a package function inside a same-named method call",
			repo: fakeRepo{"go.mod": gomod,
				"app/a.go": "package app\n\nfunc Foo() int {\n\treturn 1\n}\n\ntype T struct{}\n\nfunc (T) Foo(n int) int {\n\treturn n\n}\n",
				"app/b.go": "package app\n\nfunc use(v T) int {\n\treturn v.Foo(Foo())\n}\n"},
			path: "app/a.go", at: "return 1",
			want: []string{"app/b.go:3-5 use calls Foo"},
		},
		{
			name: "typescript, a call with type arguments outside ASCII",
			repo: fakeRepo{
				"src/a.ts":   "export function café<T>() {\n  return 1;\n}\n",
				"src/use.ts": "import { café } from './a';\nimport { Élément } from './b';\n\nexport function f() {\n  return café<Élément>();\n}\n"},
			path: "src/a.ts", at: "return 1",
			want: []string{"src/use.ts:4-6 f calls café"},
		},
		{
			name: "tsx, a component rendered through a namespace outside ASCII",
			repo: fakeRepo{
				"src/badge.tsx": "export function Badge() {\n  return 1;\n}\n",
				"src/use.tsx":   "import * as équipe from './badge';\n\nexport function F() {\n  return <équipe.Badge />;\n}\n"},
			path: "src/badge.tsx", at: "return 1",
			want: []string{"src/use.tsx:3-5 F calls Badge"},
		},
		{
			name: "tsx, components start with a capital, whatever the script",
			repo: fakeRepo{
				"src/c.tsx":   "export function Éclair() {\n  return 1;\n}\nexport function école() {\n  return 2;\n}\n",
				"src/use.tsx": "import { Éclair, école } from './c';\n\nexport function A() {\n  return <Éclair />;\n}\nexport function B() {\n  return <école />;\n}\n"},
			path: "src/c.tsx", at: "return 1",
			want: []string{"src/use.tsx:3-5 A calls Éclair"},
		},
		{
			name: "tsx, only an ASCII lowercase tag is an element",
			repo: fakeRepo{
				"src/c.tsx":   "export function école() {\n  return 2;\n}\nexport function badge() {\n  return 3;\n}\n",
				"src/use.tsx": "import { école, badge } from './c';\n\nexport function B() {\n  return <école />;\n}\nexport function C() {\n  return <badge />;\n}\n"},
			path: "src/c.tsx", at: "return 2",
			want: []string{"src/use.tsx:3-5 B calls école"},
		},
		{
			name: "tsx, an ASCII lowercase tag isn't a caller",
			repo: fakeRepo{
				"src/c.tsx":   "export function badge() {\n  return 3;\n}\n",
				"src/use.tsx": "import { badge } from './c';\n\nexport function C() {\n  return <badge />;\n}\n"},
			path: "src/c.tsx", at: "return 3",
			reject: []string{"C calls badge"},
		},
		{
			name: "typescript, a middle dot continues a name",
			repo: fakeRepo{
				"src/a.ts":   "export function caf() {\n  return 1;\n}\n",
				"src/use.ts": "function caf·e() {\n  return 2;\n}\n\nexport function f() {\n  return caf·e();\n}\n"},
			path: "src/a.ts", at: "return 1",
			reject: []string{"f calls caf"},
		},
		{
			name: "python, a caller spelling the name in a compatibility form",
			repo: fakeRepo{"app/__init__.py": "",
				"app/a.py": "def final():\n    return 1\n",
				"app/b.py": "from app.a import ﬁnal\n\n\ndef use():\n    return ﬁnal()\n"},
			path: "app/a.py", at: "return 1",
			want: []string{"app/b.py:4-5 use calls final"},
		},
		{
			name: "typescript, a join control continues a name",
			repo: fakeRepo{
				"src/a.ts":   "export function café() {\n  return 1;\n}\n",
				"src/use.ts": "function pre\u200ccafé() {\n  return 2;\n}\n\nexport function f() {\n  return pre\u200ccafé();\n}\n"},
			path: "src/a.ts", at: "return 1",
			reject: []string{"f calls café"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := lineOf(t, tt.repo[tt.path], tt.at)
			got := strings.Join(labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.path, n, n), RelatedOptions{})), "\n")
			for _, w := range tt.want {
				assert.Contains(t, got, w)
			}
			for _, r := range tt.reject {
				assert.NotContains(t, got, r)
			}
		})
	}
}

// Files whose text outside ASCII, or escapes, spell no name differently,
// such as prose, a name Python's NFKC leaves as it is though Go's
// stream-safe form wouldn't, or a string's dash, don't count against
// maxGrepFiles: one
// caller spelling the name differently is still found among them.
func TestRelated_RespelledFilesAmongProse(t *testing.T) {
	tests := []struct {
		name, path, at, want string
		repo                 fakeRepo
		each                 func(i int) (string, string)
	}{
		{
			name: "python",
			repo: fakeRepo{"app/__init__.py": "",
				"app/a.py": "def final():\n    return 1\n",
				"app/b.py": "from app.a import ﬁnal\n\n\ndef use():\n    return ﬁnal()\n"},
			each: func(i int) (string, string) {
				return fmt.Sprintf("app/prose%d.py", i), "# Café, naïve.\nx = 'déjà vu'\n"
			},
			path: "app/a.py", at: "return 1",
			want: "app/b.py:4-5 use calls final",
		},
		{
			name: "python names past 30 marks of one class",
			repo: fakeRepo{"app/__init__.py": "",
				"app/a.py": "def final():\n    return 1\n",
				"app/b.py": "from app.a import ﬁnal\n\n\ndef use():\n    return ﬁnal()\n"},
			each: func(i int) (string, string) {
				return fmt.Sprintf("app/marks%d.py", i), "x" + strings.Repeat("\u0301", 31) + " = 1\n"
			},
			path: "app/a.py", at: "return 1",
			want: "app/b.py:4-5 use calls final",
		},
		{
			name: "typescript",
			repo: fakeRepo{
				"src/a.ts":   "export function refresh() {\n  return 1;\n}\n",
				"src/use.ts": "import { re\\u0066resh } from './a';\n\nexport function f() {\n  return re\\u0066resh();\n}\n"},
			each: func(i int) (string, string) {
				return fmt.Sprintf("src/dash%d.ts", i), "export const dash = '\\u2014\\u{1F600}';\n"
			},
			path: "src/a.ts", at: "return 1",
			want: "src/use.ts:3-5 f calls refresh",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i := range maxGrepFiles + 10 {
				p, c := tt.each(i)
				tt.repo[p] = c
			}
			n := lineOf(t, tt.repo[tt.path], tt.at)
			got := labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.path, n, n), RelatedOptions{}))
			assert.Contains(t, got, tt.want)
		})
	}
}

// escapesOnly is a piece.Repo that can search for escaped words but not for
// words outside ASCII.
type escapesOnly struct {
	piece.Repo
	f fakeRepo
}

func (e escapesOnly) GrepEscapedWords(ctx context.Context, keep func(string) bool, globs ...string) ([]string, error) {
	return e.f.GrepEscapedWords(ctx, keep, globs...)
}

// A piece.Repo that searches only for escapes still finds JavaScript callers
// that escape a name.
func TestRelated_EscapedSearchAlone(t *testing.T) {
	repo := fakeRepo{
		"src/a.ts":   "export function refresh() {\n  return 1;\n}\n",
		"src/use.ts": "import { re\\u0066resh } from './a';\n\nexport function f() {\n  return re\\u0066resh();\n}\n"}
	n := lineOf(t, repo["src/a.ts"], "return 1")
	got := Related(t.Context(), addDiff(repo, "src/a.ts", n, n), escapesOnly{repo, repo}, RelatedOptions{MaxLines: 1000})
	assert.Contains(t, labels(got), "src/use.ts:3-5 f calls refresh")
}

// A name's search, with the files that spell it only escaped, is capped
// as one: more files than maxGrepFiles together give none.
func TestRelated_RespelledFilesShareTheCap(t *testing.T) {
	repo := fakeRepo{"src/a.ts": "export function refresh() {\n  return 1;\n}\n"}
	for i := range 30 {
		repo[fmt.Sprintf("src/plain%d.ts", i)] = "import { refresh } from './a';\nrefresh();\n"
		repo[fmt.Sprintf("src/escaped%d.ts", i)] = "import { re\\u0066resh } from './a';\nre\\u0066resh();\n"
	}
	r := &related{ctx: t.Context(), repo: repo, files: map[string]*parsedFile{}, greps: map[string][]string{}, ignored: func(string) bool { return false }}
	assert.Empty(t, r.grep("refresh", jsSpec.globs))

	delete(repo, "src/plain0.ts")
	for i := range 21 {
		delete(repo, fmt.Sprintf("src/plain%d.ts", i+1))
	}
	r = &related{ctx: t.Context(), repo: repo, files: map[string]*parsedFile{}, greps: map[string][]string{}, ignored: func(string) bool { return false }}
	assert.Len(t, r.grep("refresh", jsSpec.globs), 8+30+1)
}

// A long supertype brought in by its subtype shows the members the change
// uses, but not those the subtype declares itself: they hide them. Not
// when the change reaches that member through the supertype (s.Base.Load),
// and not by a validator's field name; a Python instance field hides all
// but a property, which still handles self.name. A super call resolves as
// a call: an unrelated one keeps nothing.
func TestRelated_LongBaseMembersHiddenBySubclass(t *testing.T) {
	var py, gb strings.Builder
	py.WriteString("class Base:\n    def load(self):\n        pass\n\n    def save(self):\n        pass\n\n" +
		"    @property\n    def name(self):\n        return ''\n\n    title: str = ''\n")
	gb.WriteString("package app\n\ntype Base struct {\n\tName string\n\tLoad func()\n")
	for i := range 70 {
		fmt.Fprintf(&py, "\n    def pad%d(self):\n        pass\n", i)
		fmt.Fprintf(&gb, "\tpad%d string\n", i)
	}
	py.WriteString("\n    label = property(lambda self: '', lambda self, v: None)\n")
	gb.WriteString("}\n")
	tests := []struct {
		name, path string
		repo       fakeRepo
		keep       []string
		// shown and hidden are parts of labels, if any.
		shown, hidden string
	}{
		{
			name: "a Python subclass",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def load(self):\n        pass\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.load()\n    s.save()\n",
			},
			keep:   []string{"app/sub.py:4-6 definition of Sub", "app/base.py:5-6 definition of save"},
			hidden: "load in Base",
		},
		{
			// Not even its first lines.
			name: "a Python subclass hiding every member used",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def load(self):\n        pass\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.load()\n    return s\n",
			},
			keep:   []string{"app/sub.py:4-6 definition of Sub"},
			hidden: "app/base.py",
		},
		{
			name: "a Go embedding struct",
			path: "app/use.go",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"app/base.go": gb.String(),
				"app/sub.go":  "package app\n\ntype Sub struct {\n\tBase\n\tLoad func()\n}\n",
				"app/use.go":  "package app\n\nfunc Run(s Sub) {\n\ts.Load()\n\t_ = s.Name\n}\n",
			},
			keep:   []string{"app/sub.go:3-6 definition of Sub", "app/base.go:4-4 Name in Base, lines 3-76"},
			hidden: "Load in Base",
		},
		{
			name: "a Go embedded struct named",
			path: "app/use.go",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"app/base.go": gb.String(),
				"app/sub.go":  "package app\n\ntype Sub struct {\n\tBase\n\tLoad func()\n}\n",
				"app/use.go":  "package app\n\nfunc Run(s Sub) {\n\ts.Load()\n\t_ = s.Base.Load\n}\n",
			},
			keep: []string{"app/base.go:5-5 Load in Base, lines 3-76"},
		},
		{
			name: "a Python instance field",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def __init__(self):\n        self.name = 'x'\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.save()\n    return s.name\n",
			},
			shown: "name in Base",
		},
		{
			name: "a Python instance field over a property assigned",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def __init__(self):\n        self.label = 'x'\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.save()\n    return s.label\n",
			},
			shown: "label in Base",
		},
		{
			name: "a Python instance field over a class attribute",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def __init__(self):\n        self.title = 'x'\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.save()\n    return s.title\n",
			},
			keep:   []string{"app/base.py:5-6 definition of save"},
			hidden: "title in Base",
		},
		{
			name: "an unrelated super",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def load(self):\n        pass\n",
				"app/use.py": "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.load()\n    s.save()\n\n\n" +
					"class Other(Thing):\n    def load(self):\n        return super().load()\n",
			},
			keep:   []string{"app/base.py:5-6 definition of save"},
			hidden: "app/base.py:2-3", // load in Base, or its definition
		},
		{
			name: "a Python validator's field name",
			path: "app/use.py",
			repo: fakeRepo{
				"app/base.py": py.String(),
				"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    @validator('title')\n    def check(cls, v):\n        return v\n",
				"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.save()\n    return s.title\n",
			},
			shown: "title in Base",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := strings.Count(tt.repo[tt.path], "\n")
			got := labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.path, 4, n), RelatedOptions{}))

			for _, k := range tt.keep {
				assert.Contains(t, got, k)
			}
			if tt.shown != "" {
				assert.Contains(t, strings.Join(got, "\n"), tt.shown)
			}
			if tt.hidden != "" {
				assert.NotContains(t, strings.Join(got, "\n"), tt.hidden)
			}
		})
	}

	// The subtype's own super call reaches the base's method.
	t.Run("the subtype's super call", func(t *testing.T) {
		repo := fakeRepo{
			"app/base.py": py.String(),
			"app/sub.py":  "from app.base import Base\n\n\nclass Sub(Base):\n    def load(self):\n        return super().load()\n",
			"app/use.py":  "from app.sub import Sub\n\n\ndef run(s: Sub):\n    s.load()\n",
		}

		got := labels(findRelated(t, repo, addDiff(repo, "app/sub.py", 6, 6)+addDiff(repo, "app/use.py", 5, 5), RelatedOptions{}))

		assert.Contains(t, got, "app/base.py:2-3 definition of load")
	})
}

// pathspecRepo is a fakeRepo whose ListFiles matches globs as git
// pathspecs do: against the whole path, * crossing /, and a glob without
// one naming that path only (go.mod is the root's).
type pathspecRepo struct{ fakeRepo }

func (r pathspecRepo) ListFiles(_ context.Context, globs ...string) ([]string, error) {
	var out []string
	for p := range r.fakeRepo {
		for _, g := range globs {
			re := "^" + strings.ReplaceAll(regexp.QuoteMeta(g), `\*`, ".*") + "$"
			if regexp.MustCompile(re).MatchString(p) {
				out = append(out, p)
				break
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

func TestRelated_GoNestedModule(t *testing.T) {
	// A module nested in the repository is its own: an import of its path
	// is its directory's package, not an outside one.
	app := "package app\n\nimport \"example.org/kv\"\n\nfunc Run(s *kv.Session) {\n\t_, _ = s.Insert(1)\n}\n"
	repo := pathspecRepo{fakeRepo{
		"go.mod":            "module example.com/m\n",
		"lib/kv/go.mod":     "module example.org/kv\n",
		"lib/kv/session.go": "package kv\n\ntype Session struct{}\n\nfunc (s *Session) Insert(v any) (int, error) {\n\treturn 0, nil\n}\n",
		"app/app.go":        app,
	}}
	line := lineOf(t, app, "s.Insert")

	got := Related(t.Context(), addDiff(repo.fakeRepo, "app/app.go", line, line), repo, RelatedOptions{MaxLines: 1000})

	assert.Equal(t, []string{
		"lib/kv/session.go:3-3 definition of Session",
		"lib/kv/session.go:5-7 definition of Insert",
	}, labels(got))
}

func TestRelated_GoLongInterfaceShowsTheMethodCalled(t *testing.T) {
	// An interface too long to show whole shows the method the change
	// calls through it.
	var b strings.Builder
	b.WriteString("package store\n\ntype Store interface {\n")
	for i := range 70 {
		fmt.Fprintf(&b, "\tM%d()\n", i)
	}
	b.WriteString("\tLoad(key string) string\n}\n")
	app := "package app\n\nimport \"example.com/m/store\"\n\nfunc Run(s store.Store) {\n\t_ = s.Load(\"k\")\n}\n"
	repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": b.String(), "app/app.go": app}
	line := lineOf(t, app, "s.Load")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

	assert.Equal(t, []string{"store/store.go:74-74 Load in Store, lines 3-75"}, labels(got))
}

func TestChangedFiles(t *testing.T) {
	t.Parallel()

	diff := "" +
		"diff --git a/real.go b/real.go\n" +
		"--- a/real.go\n" +
		"+++ b/real.go\n" +
		"@@ -1 +1,3 @@\n" +
		" package p\n" +
		"+++ x.go\n" +
		"+++ b/fake.go\n" +
		"diff --git a/gone.go b/gone.go\n" +
		"deleted file mode 100644\n" +
		"--- a/gone.go\n" +
		"+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n" +
		"-package gone\n"

	assert.Equal(t, map[string]bool{"real.go": true}, changedFiles(diff))
}

func TestRelated_RustLeavesOutLibraryCalls(t *testing.T) {
	const cargo = `[package]
name = "app"
edition = "2021"

[dependencies]
serde_json = "1.0"
reqwest = "0.12"
`
	const helper = `pub struct Client;

pub fn from_str(s: &str) -> &str {
    s
}

pub fn builder() -> Client {
    Client
}

pub fn bind(addr: &str) -> &str {
    addr
}

pub fn take(x: &mut i32) -> i32 {
    *x
}

pub fn new() -> Client {
    Client
}
`
	tests := []struct {
		name string
		code string
		line string
		want []string
	}{
		{
			name: "crate path call does not match repo function",
			code: "fn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "top-level use super glob still leaves out crate path call",
			code: "use super::*;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "crate glob still leaves out crate path call",
			code: "use proptest::prelude::*;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "crate glob still leaves out crate associated function and type",
			code: "use proptest::prelude::*;\n\nfn run() {\n    reqwest::Client::builder();\n}\n",
			line: "reqwest::Client::builder()",
		},
		{
			name: "inline mod use super glob leaves out crate path call",
			code: "mod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "inline mod use super glob with parent mod of crate name still leaves out path call",
			code: "mod serde_json;\n\nmod tests {\n    use super::*;\n    fn t() {\n        serde_json::from_str(\"a\");\n    }\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "top-level use super glob still matches unqualified repo call",
			code: "use super::*;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{"src/helper.rs:3-5 definition of from_str"},
		},
		{
			name: "explicit local mod shadow still matches repo function",
			code: "mod serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{"src/helper.rs:3-5 definition of from_str"},
		},
		{
			name: "std path call does not match repo function",
			code: "fn run() {\n    std::net::TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
		},
		{
			name: "used std type associated function does not match repo function",
			code: "use std::net::TcpListener;\n\nfn run() {\n    TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
		},
		{
			name: "leading colon std path call does not match repo function",
			code: "fn run() {\n    ::std::net::TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
		},
		{
			name: "core path call does not match repo function",
			code: "fn run(mut x: i32) {\n    core::mem::take(&mut x);\n}\n",
			line: "core::mem::take",
		},
		{
			name: "alloc path call with extern crate alloc does not match repo function",
			code: "extern crate alloc;\n\nfn run() {\n    alloc::vec::Vec::new();\n}\n",
			line: "alloc::vec::Vec::new",
		},
		{
			name: "used alloc type with extern crate alloc does not match repo function",
			code: "extern crate alloc;\nuse alloc::vec::Vec;\n\nfn run() {\n    Vec::new();\n}\n",
			line: "Vec::new",
		},
		{
			name: "extern crate path call does not match repo function",
			code: "#[macro_use]\nextern crate serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
		},
		{
			name: "extern crate alias path call does not match repo function",
			code: "extern crate serde_json as sj;\n\nfn run() {\n    sj::from_str(\"a\");\n}\n",
			line: "sj::from_str",
		},
		{
			name: "extern crate self alias still matches repo function",
			code: "extern crate self as serde_json;\n\nfn run() {\n    serde_json::from_str(\"a\");\n}\n",
			line: "serde_json::from_str",
			want: []string{"src/helper.rs:3-5 definition of from_str"},
		},
		{
			name: "std path call alongside opaque glob does not match repo function",
			code: "use other::*;\n\nfn run() {\n    std::net::TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
		},
		{
			name: "used std type alongside opaque glob does not match repo function",
			code: "use other::*;\nuse std::net::TcpListener;\n\nfn run() {\n    TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
		},
		{
			name: "local mod std shadow still matches repo function",
			code: "mod std;\n\nfn run() {\n    std::net::TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
			want: []string{"src/helper.rs:11-13 definition of bind"},
		},
		{
			name: "local mod std shadow via use still matches repo function",
			code: "mod std;\nuse std::net::TcpListener;\n\nfn run() {\n    TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
			want: []string{"src/helper.rs:11-13 definition of bind"},
		},
		{
			name: "local struct shadow of used std type still matches its repo function",
			code: "use std::net::TcpListener;\n\nfn run() {\n    struct TcpListener;\n\n    impl TcpListener {\n        fn bind(_: &str) {}\n    }\n\n    TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
			want: []string{"src/run.rs:4-4 definition of TcpListener", "src/run.rs:7-7 definition of bind"},
		},
		{
			name: "aliased repo module named std still matches repo function",
			code: "use crate::local as std;\nuse std::net::TcpListener;\n\nfn run() {\n    TcpListener::bind(\"127.0.0.1:0\");\n}\n",
			line: "TcpListener::bind",
			want: []string{"src/helper.rs:11-13 definition of bind"},
		},
		{
			name: "used crate function does not match repo function",
			code: "use serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "used crate function alongside opaque glob still leaves out repo function",
			code: "use other::*;\nuse serde_json::from_str;\n\nfn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
		},
		{
			name: "aliased crate function does not match repo function",
			code: "use serde_json::from_str as parse;\n\nfn run() {\n    parse(\"a\");\n}\n",
			line: "parse(\"a\")",
		},
		{
			name: "used crate type associated function does not match repo type or function",
			code: "use reqwest::Client;\n\nfn run() {\n    Client::builder();\n}\n",
			line: "Client::builder()",
		},
		{
			name: "crate path associated function does not match repo type or function",
			code: "fn run() {\n    reqwest::Client::builder();\n}\n",
			line: "reqwest::Client::builder()",
		},
		{
			name: "repository path call still matches repo function",
			code: "fn run() {\n    crate::helper::from_str(\"a\");\n}\n",
			line: "crate::helper::from_str",
			want: []string{"src/helper.rs:3-5 definition of from_str"},
		},
		{
			name: "local call without crates.io use still matches repo function",
			code: "fn run() {\n    from_str(\"a\");\n}\n",
			line: "from_str(\"a\")",
			want: []string{"src/helper.rs:3-5 definition of from_str"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":    cargo,
				"src/helper.rs": helper,
				"src/run.rs":    tt.code,
			}
			line := lineOf(t, tt.code, tt.line)

			got := findRelated(t, repo, addDiff(repo, "src/run.rs", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_RustCallersLeaveOutLibraryCalls(t *testing.T) {
	const cargo = `[package]
name = "app"
edition = "2021"

[dependencies]
serde_json = "1.0"
`
	const helper = `pub fn from_str(s: &str) -> &str {
    s
}
`
	const libCaller = `fn call_crate() {
    serde_json::from_str("a");
}
`
	const usedLibCaller = `use serde_json::from_str;

fn call_used_crate() {
    from_str("a");
}
`
	const globCaller = `use super::*;

fn call_glob_crate() {
    serde_json::from_str("a");
}
`
	const modGlobCaller = `mod tests {
    use super::*;
    fn call_mod_glob_crate() {
        serde_json::from_str("a");
    }
}
`
	const stdCaller = `fn call_std() {
    std::fs::from_str("a");
}
`
	const externCrateCaller = `#[macro_use]
extern crate serde_json;

fn call_extern_crate() {
    serde_json::from_str("a");
}
`
	const repoCaller = `fn call_repo() {
    from_str("a");
}
`
	repo := fakeRepo{
		"Cargo.toml":                 cargo,
		"src/helper.rs":              helper,
		"src/lib_caller.rs":          libCaller,
		"src/used_caller.rs":         usedLibCaller,
		"src/glob_caller.rs":         globCaller,
		"src/mod_glob_caller.rs":     modGlobCaller,
		"src/std_caller.rs":          stdCaller,
		"src/extern_crate_caller.rs": externCrateCaller,
		"src/repo_caller.rs":         repoCaller,
	}
	line := lineOf(t, helper, "s")

	got := findRelated(t, repo, addDiff(repo, "src/helper.rs", line, line), RelatedOptions{})

	assert.Equal(t, []string{"src/repo_caller.rs:1-3 call_repo calls from_str"}, labels(got))
}
