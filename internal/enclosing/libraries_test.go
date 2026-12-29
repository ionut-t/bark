package enclosing

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const klogContextual = `package klog

import (
	"context"

	"github.com/go-logr/logr"
)

// Logger is logr's.
type Logger = logr.Logger

// NewContext returns logr.NewContext(ctx, logger) when
// contextual logging is enabled, otherwise ctx.
func NewContext(ctx context.Context, logger Logger) context.Context {
	return ctx
}

// Options configure a logger.
type Options struct {
	// Verbosity is the level.
	Verbosity int
}
`

const logrLogger = `package logr

// Logger is an interface-like logger.
type Logger struct{}

// WithValues returns a new Logger with additional key/value pairs.
func (l Logger) WithValues(keysAndValues ...any) Logger {
	return l
}
`

const libGoMod = "module example.com/m\n\ngo 1.27.5\n\nrequire (\n\tgithub.com/go-logr/logr v1.4.1\n\tk8s.io/klog/v2 v2.120.1\n)\n"

// libCache sets up a Go module cache holding klog and logr, and returns
// its directory. GOMODCACHE points to it and nothing is private.
func libCache(t *testing.T) string {
	t.Helper()
	cache := t.TempDir()
	writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual.go"), klogContextual)
	writeCacheFile(t, filepath.Join(cache, "github.com/go-logr/logr@v1.4.1/logr.go"), logrLogger)
	t.Setenv("GOMODCACHE", cache)
	t.Setenv("GOPRIVATE", "")
	t.Setenv("GONOPROXY", "")
	t.Setenv("GONOSUMDB", "")
	return cache
}

func writeCacheFile(t *testing.T, p, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

// libApp is a file calling body, importing imports.
func libApp(imports, body string) string {
	return "package app\n\nimport (\n\t" + imports + "\n)\n\ntype Server struct {\n\tLog klog.Logger\n}\n\nfunc (s *Server) Run(ctx context.Context) {\n\t" + body + "\n}\n"
}

func libraryPieces(t *testing.T, repo fakeRepo, extraDiff string) []piece.Piece {
	t.Helper()
	n := lineOf(t, repo["app/app.go"], "func (s *Server) Run") + 1
	return LibraryPieces(t.Context(), addDiff(repo, "app/app.go", n, n)+extraDiff, repo)
}

func TestLibraryPieces_DeclarationsWithDocComments(t *testing.T) {
	libCache(t)
	tests := []struct {
		name, body string
		want       []string
	}{
		{
			name: "a function",
			body: "_ = klog.NewContext(ctx, s.Log)",
			want: []string{
				"k8s.io/klog/v2@v2.120.1/contextual.go (declaration of NewContext in k8s.io/klog/v2 v2.120.1)",
				"// NewContext returns logr.NewContext(ctx, logger) when",
				"// contextual logging is enabled, otherwise ctx.",
				"func NewContext(ctx context.Context, logger Logger) context.Context",
			},
		},
		{
			name: "a method of an alias of another module's type",
			body: "_ = s.Log.WithValues(\"a\", 1)",
			want: []string{
				"github.com/go-logr/logr@v1.4.1/logr.go (declaration of WithValues in github.com/go-logr/logr v1.4.1)",
				"// WithValues returns a new Logger with additional key/value pairs.",
				"func (l Logger) WithValues(keysAndValues ...any) Logger",
			},
		},
		{
			name: "a type",
			body: "_ = klog.Options{Verbosity: 1}",
			want: []string{
				"k8s.io/klog/v2@v2.120.1/contextual.go (declaration of Options in k8s.io/klog/v2 v2.120.1)",
				"// Options configure a logger.",
				"type Options struct {",
				"\t// Verbosity is the level.",
				"\tVerbosity int",
				"}",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", tt.body)}

			got := libraryPieces(t, repo, "")

			require.Len(t, got, 1)
			assert.Equal(t, tt.want, append([]string{got[0].Path + " (" + got[0].Label + ")"}, got[0].Lines...))
		})
	}
}

func TestLibraryPieces_NothingToShow(t *testing.T) {
	const twoNewContexts = "package klog\n\nimport \"context\"\n\nfunc NewContext(ctx context.Context, l any) context.Context {\n\treturn ctx\n}\n"
	tests := []struct {
		name, imports, body, goMod string
		setup                      func(t *testing.T, cache string)
	}{
		{name: "the standard library", imports: "\"strings\"", body: "_ = strings.ToUpper(\"a\")"},
		{
			name: "a module not in the cache", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			goMod: "module example.com/m\n\nrequire k8s.io/klog/v2 v2.130.1\n",
		},
		{name: "a module go.mod doesn't require", imports: "\"example.org/other\"", body: "other.Run()"},
		{
			name: "a module replaced by a local directory", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			goMod: libGoMod + "\nreplace k8s.io/klog/v2 => ../klog\n",
		},
		{
			name: "a private module", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			setup: func(t *testing.T, _ string) { t.Setenv("GOPRIVATE", "k8s.io/*") },
		},
		{
			name: "a name declared twice", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			setup: func(t *testing.T, cache string) {
				writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual_windows.go"), twoNewContexts)
			},
		},
		{
			name: "an identifier too long", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			setup: func(t *testing.T, cache string) {
				long := strings.Repeat("x", library.MaxIdent+1)
				src := strings.Replace(klogContextual, "logger Logger)", long+" Logger)", 1)
				writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual.go"), src)
			},
		},
		{name: "an unexported function", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.newContext(ctx)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := libCache(t)
			if tt.setup != nil {
				tt.setup(t, cache)
			}
			goMod := tt.goMod
			if goMod == "" {
				goMod = libGoMod
			}
			repo := fakeRepo{"go.mod": goMod, "app/app.go": libApp("\"context\"\n\n\t"+tt.imports, tt.body)}

			assert.Empty(t, libraryPieces(t, repo, ""))
		})
	}
}

// A function's signature is cut at its body's opening brace, wherever on
// the line it is: a one-line body or a comment after the brace never comes
// along, and the signature keeps its indentation.
func TestLibraryPieces_SignatureCutAtTheBrace(t *testing.T) {
	const flags = "package klog\n\n// Enabled reports false.\nfunc Enabled() bool { return false }\n\n// Flush flushes.\nfunc Flush() error { // a note\n\treturn nil\n}\n\n// Run runs.\nfunc Run(\n\ta int) {\n}\n"
	goModDiff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -7,1 +7,1 @@\n-\tk8s.io/klog/v2 v2.110.0\n+\tk8s.io/klog/v2 v2.120.1 // bump\n"
	tests := []struct {
		name, body, diff string
		want             []string
	}{
		{name: "a one-line body", body: "_ = klog.Enabled()", want: []string{"// Enabled reports false.", "func Enabled() bool"}},
		{name: "a comment after the brace", body: "_ = klog.Flush()", want: []string{"// Flush flushes.", "func Flush() error"}},
		{name: "a comment after the brace, module re-pinned", body: "_ = klog.Flush()", diff: goModDiff, want: []string{"func Flush() error"}},
		{name: "the brace on a parameter's line", body: "klog.Run(1)", want: []string{"// Run runs.", "func Run(", "\ta int)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := libCache(t)
			writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/flags.go"), flags)
			repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", tt.body)}

			got := libraryPieces(t, repo, tt.diff)

			require.Len(t, got, 1)
			assert.Equal(t, tt.want, got[0].Lines)
		})
	}
}

// A //line directive (in generated code) doesn't move where a declaration
// is read from: the file on disk, at its own lines.
func TestLibraryPieces_LineDirectivesIgnored(t *testing.T) {
	cache := libCache(t)
	writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/gen.go"), "package klog\n\n//line contextual.go:1\n\n// Gen generates.\nfunc Gen() int {\n\treturn 1\n}\n")
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Gen()")}

	got := libraryPieces(t, repo, "")

	require.Len(t, got, 1)
	assert.Equal(t, "k8s.io/klog/v2@v2.120.1/gen.go", got[0].Path)
	assert.Equal(t, 6, got[0].Start)
	assert.Equal(t, []string{"// Gen generates.", "func Gen() int"}, got[0].Lines)
}

func TestLibraryPieces_ModuleChangedByTheDiffLosesDocComments(t *testing.T) {
	// A module the change adds or re-pins may be one its author published:
	// its doc comments are left out, its declarations kept.
	libCache(t)
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Options{Verbosity: 1}")}
	goModDiff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -7,1 +7,1 @@\n-\tk8s.io/klog/v2 v2.110.0\n+\tk8s.io/klog/v2 v2.120.1 // bump\n"

	got := libraryPieces(t, repo, goModDiff)

	require.Len(t, got, 1)
	assert.Equal(t, "declaration of Options in k8s.io/klog/v2 v2.120.1; doc comment left out: this change adds or re-pins the module", got[0].Label)
	assert.Equal(t, []string{"type Options struct {", "\tVerbosity int", "}"}, got[0].Lines)
}

// A go.mod change outside the review diff (a review since an earlier one
// holds only the later commits) still re-pins the module, and a dependency
// diff that couldn't be read whole may re-pin any.
func TestLibraryPieces_GoModuleRepinnedOutsideTheReviewDiff(t *testing.T) {
	goModDiff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -7,1 +7,1 @@\n-\tk8s.io/klog/v2 v2.110.0\n+\tk8s.io/klog/v2 v2.120.1 // bump\n"
	for name, repo := range map[string]func(fakeRepo) pathsRepo{
		"in the dependency diff": func(r fakeRepo) pathsRepo {
			return pathsRepo{fakeRepo: r, deps: goModDiff}
		},
		"the dependency diff cut": func(r fakeRepo) pathsRepo {
			return pathsRepo{fakeRepo: r, depsCut: true}
		},
	} {
		t.Run(name, func(t *testing.T) {
			libCache(t)
			files := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Options{Verbosity: 1}")}
			n := lineOf(t, files["app/app.go"], "func (s *Server) Run") + 1

			got := LibraryPieces(t.Context(), addDiff(files, "app/app.go", n, n), repo(files))

			require.Len(t, got, 1)
			assert.Equal(t, "declaration of Options in k8s.io/klog/v2 v2.120.1; doc comment left out: this change adds or re-pins the module", got[0].Label)
		})
	}
}

func TestLibraryPieces_NeverReadsOutsideTheCache(t *testing.T) {
	// go.mod is the change's own: a path it names that leaves the cache,
	// directly or through a symlink, is never read. Each case plants a
	// readable package where the escape would lead.
	const planted = "package klog\n\n// NewContext SECRET\nfunc NewContext(a, b any) any {\n\treturn a\n}\n"
	tests := []struct {
		name  string
		goMod string
		setup func(t *testing.T, cache, outside string)
	}{
		{
			name:  "a version with a path",
			goMod: "module example.com/m\n\nrequire k8s.io/klog/v2 v2.120.1/../../../../outside/pkg\n",
		},
		{
			name:  "a replacement module path with ..",
			goMod: libGoMod + "\nreplace k8s.io/klog/v2 => example.com/../../outside v1.0.0\n",
		},
		{
			name:  "a replacement version with ..",
			goMod: libGoMod + "\nreplace k8s.io/klog/v2 => example.com/x v1.0.0-a/../../../../outside/pkg\n",
		},
		{
			name: "a module directory that is a symlink out of the cache",
			setup: func(t *testing.T, cache, outside string) {
				dir := filepath.Join(cache, "k8s.io/klog/v2@v2.120.1")
				require.NoError(t, os.RemoveAll(dir))
				require.NoError(t, os.Symlink(filepath.Join(outside, "pkg"), dir))
			},
		},
		{
			name: "a source file that is a symlink out of the cache",
			setup: func(t *testing.T, cache, outside string) {
				file := filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual.go")
				require.NoError(t, os.Remove(file))
				require.NoError(t, os.Symlink(filepath.Join(outside, "pkg", "secret.go"), file))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			cache := filepath.Join(root, "cache")
			outside := filepath.Join(root, "outside")
			writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual.go"), klogContextual)
			writeCacheFile(t, filepath.Join(outside, "pkg", "secret.go"), planted)
			t.Setenv("GOMODCACHE", cache)
			t.Setenv("GOPRIVATE", "")
			t.Setenv("GONOPROXY", "")
			t.Setenv("GONOSUMDB", "")
			if tt.setup != nil {
				tt.setup(t, cache, outside)
			}
			goMod := tt.goMod
			if goMod == "" {
				goMod = libGoMod
			}
			repo := fakeRepo{"go.mod": goMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.NewContext(ctx, s.Log)")}

			for _, pc := range libraryPieces(t, repo, "") {
				assert.NotContains(t, strings.Join(pc.Lines, "\n"), "SECRET")
			}
		})
	}
}

func TestLibraryPieces_LongDeclarationsAreCut(t *testing.T) {
	cache := libCache(t)
	var fields strings.Builder
	for i := range library.MaxPieceLines + 10 {
		fields.WriteString("\tF" + strings.Repeat("x", i%5) + string(rune('A'+i%26)) + " int\n")
	}
	writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/big.go"), "package klog\n\n// Big is big.\ntype Big struct {\n"+fields.String()+"}\n\n// Run runs.\nfunc Run(\n"+strings.Repeat("\ta int,\n", library.MaxPieceLines+10)+") {\n}\n")
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Big{}\n\tklog.Run()")}
	n := lineOf(t, repo["app/app.go"], "func (s *Server) Run") + 1

	got := LibraryPieces(t.Context(), addDiff(repo, "app/app.go", n, n+1), repo)

	require.Len(t, got, 2)
	assert.Equal(t, "declaration of Run in k8s.io/klog/v2 v2.120.1", got[0].Label, "functions first")
	assert.Len(t, got[0].Lines, library.MaxPieceLines)
	assert.Len(t, got[1].Lines, library.MaxTypeLines)
}

// A directory whose go.mod the change deletes or moves away falls back to
// the go.mod above it: its modules may now resolve the directory's imports.
func TestLibraryPieces_GoModRemovedFallsBackToTheParent(t *testing.T) {
	removed := map[string]string{
		"deleted": "diff --git a/app/go.mod b/app/go.mod\ndeleted file mode 100644\n--- a/app/go.mod\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-module example.com/app\n-\n-require example.com/other v1.0.0\n",
		"moved":   "diff --git a/app/go.mod b/tools/go.mod\nsimilarity index 100%\nrename from app/go.mod\nrename to tools/go.mod\n",
	}
	for name, diff := range removed {
		t.Run(name, func(t *testing.T) {
			libCache(t)
			repo := fakeRepo{"go.mod": libGoMod, "tools/go.mod": "module example.com/app\n\nrequire example.com/other v1.0.0\n", "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Options{Verbosity: 1}")}

			got := libraryPieces(t, repo, diff)

			require.Len(t, got, 1)
			assert.Equal(t, "declaration of Options in k8s.io/klog/v2 v2.120.1; doc comment left out: this change adds or re-pins the module", got[0].Label)
		})
	}
}

// A go.mod copied to a name Go doesn't read governs nothing, edited or
// not.
func TestLibraryPieces_GoModCopiedAside(t *testing.T) {
	copies := map[string]string{
		"as is":  "diff --git a/go.mod b/go.mod.example\nsimilarity index 100%\ncopy from go.mod\ncopy to go.mod.example\n",
		"edited": "diff --git a/go.mod b/go.mod.example\nsimilarity index 90%\ncopy from go.mod\ncopy to go.mod.example\n--- a/go.mod\n+++ b/go.mod.example\n@@ -7,1 +7,1 @@\n-\tk8s.io/klog/v2 v2.120.1\n+\tk8s.io/klog/v2 v2.130.0\n",
		// The copy governs tools/, not app/, and the source still pins klog.
		"to another go.mod, without a requirement": "diff --git a/go.mod b/tools/go.mod\nsimilarity index 90%\ncopy from go.mod\ncopy to tools/go.mod\n--- a/go.mod\n+++ b/tools/go.mod\n@@ -7,1 +6,0 @@\n-\tk8s.io/klog/v2 v2.120.1\n",
	}
	for name, copied := range copies {
		t.Run(name, func(t *testing.T) {
			libCache(t)
			repo := fakeRepo{"go.mod": libGoMod, "go.mod.example": libGoMod, "tools/go.mod": strings.Replace(libGoMod, "\tk8s.io/klog/v2 v2.120.1\n", "", 1), "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Options{Verbosity: 1}")}

			got := libraryPieces(t, repo, copied)

			require.Len(t, got, 1)
			assert.Equal(t, "declaration of Options in k8s.io/klog/v2 v2.120.1", got[0].Label)
		})
	}
}

// A go.mod the change moves governs other directories: the modules it
// requires are re-pinned for them.
func TestLibraryPieces_GoModMoved(t *testing.T) {
	libCache(t)
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Options{Verbosity: 1}")}
	moved := "diff --git a/tools/go.mod b/go.mod\nsimilarity index 100%\nrename from tools/go.mod\nrename to go.mod\n"

	got := libraryPieces(t, repo, moved)

	require.Len(t, got, 1)
	assert.Equal(t, "declaration of Options in k8s.io/klog/v2 v2.120.1; doc comment left out: this change adds or re-pins the module", got[0].Label)
}

func TestLibraryPieces_GroupedTypeAndPointerReceiver(t *testing.T) {
	const grouped = "package klog\n\ntype (\n\t// Config holds settings.\n\tConfig struct {\n\t\tName string // its name\n\t}\n\n\t// Level is a level.\n\tLevel int\n)\n\n// Apply applies c.\nfunc (c *Config) Apply() error {\n\treturn nil\n}\n"
	tests := []struct {
		name, body, extraDiff string
		want                  []string
	}{
		{
			name: "a type in a group, with its doc comment",
			body: "_ = klog.Config{Name: \"a\"}",
			want: []string{"\t// Config holds settings.", "\tConfig struct {", "\t\tName string // its name", "\t}"},
		},
		{
			name:      "a type in a group, its module re-pinned",
			body:      "_ = klog.Config{Name: \"a\"}",
			extraDiff: "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -7,0 +7,1 @@\n+\tk8s.io/klog/v2 v2.120.1\n",
			want:      []string{"type Config struct {", "\tName string", "}"},
		},
		{
			name: "a method of a pointer receiver",
			body: "c := klog.Config{}\n\t_ = c.Apply()",
			want: []string{"// Apply applies c.", "func (c *Config) Apply() error"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := libCache(t)
			writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/config.go"), grouped)
			app := libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", tt.body)
			repo := fakeRepo{"go.mod": libGoMod, "app/app.go": app}
			first := lineOf(t, app, "func (s *Server) Run") + 1
			last := first + strings.Count(tt.body, "\n")

			got := LibraryPieces(t.Context(), addDiff(repo, "app/app.go", first, last)+tt.extraDiff, repo)

			var lines [][]string
			for _, pc := range got {
				lines = append(lines, pc.Lines)
			}
			assert.Contains(t, lines, tt.want)
		})
	}
}

func TestLibraryPieces_RankedForTheBudget(t *testing.T) {
	// What the change's code calls comes before what only its tests call,
	// whatever the order of the files; past the budget, the rest is left
	// out.
	cache := libCache(t)
	var funcs strings.Builder
	for i := range 8 {
		fmt.Fprintf(&funcs, "\n// T%d is a test helper.\nfunc T%d(\n%s) {\n}\n", i, i, strings.Repeat("\ta int,\n", 20))
	}
	writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/helpers.go"), "package klog\n"+funcs.String())
	var calls strings.Builder
	for i := range 8 {
		fmt.Fprintf(&calls, "\tklog.T%d()\n", i)
	}
	test := "package app\n\nimport \"k8s.io/klog/v2\"\n\nfunc TestRun() {\n" + calls.String() + "}\n"
	app := libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.NewContext(ctx, s.Log)")
	repo := fakeRepo{"go.mod": libGoMod, "app/a_test.go": test, "app/app.go": app}
	n := lineOf(t, app, "klog.NewContext")
	diff := addDiff(repo, "app/a_test.go", 6, 13) + addDiff(repo, "app/app.go", n, n)

	got := LibraryPieces(t.Context(), diff, repo)

	require.NotEmpty(t, got)
	assert.Equal(t, "declaration of NewContext in k8s.io/klog/v2 v2.120.1", got[0].Label)
	total := 0
	for _, pc := range got {
		total += len(pc.Lines)
	}
	assert.LessOrEqual(t, total, library.MaxLines)
	assert.Less(t, len(got), 9, "past the budget, test helpers are left out")
}

func TestLibraryModules(t *testing.T) {
	tests := []struct {
		name, imports, body, goMod string
		// cached puts klog in the module cache, so its alias of logr's
		// Logger can be followed.
		cached bool
		want   []string
	}{
		{name: "a module's function", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)", want: []string{"k8s.io/klog/v2@v2.120.1"}},
		{name: "a method through an alias, the aliasing module not yet cached", imports: "\"k8s.io/klog/v2\"", body: "_ = s.Log.WithValues(\"a\", 1)", want: []string{"k8s.io/klog/v2@v2.120.1"}},
		{
			name: "a method through an alias, the aliasing module cached", imports: "\"k8s.io/klog/v2\"", body: "_ = s.Log.WithValues(\"a\", 1)", cached: true,
			want: []string{"github.com/go-logr/logr@v1.4.1", "k8s.io/klog/v2@v2.120.1"},
		},
		{
			name: "a replaced module", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)",
			goMod: libGoMod + "replace k8s.io/klog/v2 => github.com/fork/klog/v2 v2.0.0-fork\n", want: []string{"github.com/fork/klog/v2@v2.0.0-fork"},
		},
		{name: "a locally replaced module", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)", goMod: libGoMod + "replace k8s.io/klog/v2 => ../klog\n"},
		{name: "a version that isn't one", imports: "\"k8s.io/klog/v2\"", body: "_ = klog.NewContext(ctx, s.Log)", goMod: "module example.com/m\n\nrequire k8s.io/klog/v2 v2.120.1/../../x\n"},
		{name: "the standard library", imports: "\"strings\"", body: "_ = strings.ToUpper(\"a\")"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := t.TempDir()
			if tt.cached {
				writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/contextual.go"), klogContextual)
			}
			t.Setenv("GOMODCACHE", cache)
			t.Setenv("GOPRIVATE", "")
			t.Setenv("GONOPROXY", "")
			t.Setenv("GONOSUMDB", "")
			goMod := tt.goMod
			if goMod == "" {
				goMod = libGoMod
			}
			repo := fakeRepo{"go.mod": goMod, "app/app.go": libApp("\"context\"\n\n\t"+tt.imports, tt.body)}
			n := lineOf(t, repo["app/app.go"], "func (s *Server) Run") + 1

			got := LibraryModules(t.Context(), addDiff(repo, "app/app.go", n, n), repo)

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestLibraryModules_LeavesOutPrivateModules(t *testing.T) {
	// A private module's name is never handed to go mod download, which
	// would ask the public proxy for it.
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOPRIVATE", "k8s.io/*")
	t.Setenv("GONOPROXY", "")
	t.Setenv("GONOSUMDB", "")
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.NewContext(ctx, s.Log)")}
	n := lineOf(t, repo["app/app.go"], "func (s *Server) Run") + 1

	assert.Empty(t, LibraryModules(t.Context(), addDiff(repo, "app/app.go", n, n), repo))
}

// Package hashes for the fixtures: an npm integrity, Python sha256s.
var (
	testSHA512  = "sha512-" + strings.Repeat("Z", 86) + "=="
	testSHA512b = "sha512-" + strings.Repeat("Y", 86) + "=="
	testSHA256  = "sha256:" + strings.Repeat("e", 64)
)

func TestLibraryPackages(t *testing.T) {
	npmLock := `{"packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + ` sha1-x"}, "node_modules/@sendgrid/client": {"version": "7.7.0+meta", "integrity": "` + testSHA512 + `"},` +
		` "node_modules/dayjs": {"version": "1.11.10", "integrity": "` + testSHA512 + `"}, "node_modules/a/node_modules/dayjs": {"version": "1.10.0", "integrity": "` + testSHA512 + `"},` +
		` "node_modules/local": {"version": "file:../local"}, "node_modules/old": {"version": "1.0.0", "integrity": "sha1-x"}, "node_modules/bare": {"version": "1.0.0"}}}`
	pkgJSON := `{"dependencies": {"zod": "^3.22.0", "@sendgrid/client": "^7.7.0", "dayjs": "^1.11.0", "local": "file:../local", "old": "^1.0.0", "bare": "^1.0.0"}}`
	hashed := func(name, version string) string {
		return "[[package]]\nname = \"" + name + "\"\nversion = \"" + version + "\"\nwheels = [{ url = \"https://x\", hash = \"" + testSHA256 + "\" }]"
	}
	pyLock := "version = 1\n\n" + strings.Join([]string{
		hashed("sentry-arroyo", "2.28.0"),
		hashed("PyYAML", "6.0.1"),
		hashed("requests", "2.31.0"),
		hashed("types-requests", "2.31.0.1"),
		hashed("google-cloud-storage", "2.14.0"),
		hashed("django-cors-headers", "4.3.1"),
		hashed("weird", "1.0.0+local"),
		"[[package]]\nname = \"nohash\"\nversion = \"1.0.0\"",
	}, "\n\n") + "\n"

	tests := []struct {
		name, path, code, line string
		files                  map[string]string
		want                   []string
	}{
		{
			name: "an npm package not installed, and its @types not pinned", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON}, want: []string{"npm zod@3.22.4 " + testSHA512},
		},
		{
			name: "build metadata left out", path: "src/run.ts",
			code: "import client from \"@sendgrid/client\";\n\nclient.request({});\n", line: "client.request",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON}, want: []string{"npm @sendgrid/client@7.7.0 " + testSHA512},
		},
		// The install path decides the version, though another path pins
		// another one (node_modules/a/node_modules/dayjs).
		{
			name: "an npm package pinned at two versions, one at the path resolved", path: "src/run.ts",
			code: "import dayjs from \"dayjs\";\n\ndayjs();\n", line: "dayjs()",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON}, want: []string{"npm dayjs@1.11.10 " + testSHA512},
		},
		{
			name: "a workspace override of a root pin", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json": pkgJSON,
				"package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"},` +
					` "apps/web/node_modules/zod": {"version": "4.0.0", "integrity": "` + testSHA512b + `"}}}`,
			},
			want: []string{"npm zod@4.0.0 dir=apps/web " + testSHA512b},
		},
		{
			name: "the root pin beside a workspace override", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"package.json": pkgJSON,
				"package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"},` +
					` "apps/web/node_modules/zod": {"version": "4.0.0", "integrity": "` + testSHA512b + `"}}}`,
			},
			want: []string{"npm zod@3.22.4 " + testSHA512},
		},
		// Only the hash of the entry at the path resolved: the same
		// version from another registry has another artifact.
		{
			name: "the hash of the path resolved, not of the same version elsewhere", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json": pkgJSON,
				"package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"},` +
					` "apps/web/node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512b + `"}}}`,
			},
			want: []string{"npm zod@3.22.4 dir=apps/web " + testSHA512b},
		},
		{
			name: "a version-1 lockfile's hash of the path resolved", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"package.json": pkgJSON,
				"package-lock.json": `{"lockfileVersion": 1, "dependencies": {"zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"},` +
					` "a": {"version": "1.0.0", "dependencies": {"zod": {"version": "3.22.4", "integrity": "` + testSHA512b + `"}}}}}`,
			},
			want: []string{"npm zod@3.22.4 " + testSHA512},
		},
		{
			name: "a pnpm importer's own version and its hashes", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json": pkgJSON,
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    dependencies:\n      zod:\n        specifier: ^3.22.0\n        version: 3.22.4\n\n" +
					"  apps/web:\n    dependencies:\n      zod:\n        specifier: ^4.0.0\n        version: 4.0.0\n\npackages:\n\n" +
					"  zod@3.22.4:\n    resolution: {integrity: " + testSHA512 + "}\n\n  zod@4.0.0:\n    resolution: {integrity: " + testSHA512b + "}\n",
			},
			want: []string{"npm zod@4.0.0 dir=apps/web " + testSHA512b},
		},
		// Build metadata tells two artifacts apart: only the hashes of the
		// pin the importer names.
		{
			name: "a pnpm pin's hashes, not those of another build of its version", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"package.json": pkgJSON,
				"pnpm-lock.yaml": "lockfileVersion: '9.0'\n\nimporters:\n\n  .:\n    dependencies:\n      zod:\n        specifier: ^3.22.0\n        version: 3.22.4+a\n\npackages:\n\n" +
					"  zod@3.22.4+a:\n    resolution: {integrity: " + testSHA512 + "}\n\n  zod@3.22.4+b:\n    resolution: {integrity: " + testSHA512b + "}\n",
			},
			want: []string{"npm zod@3.22.4 " + testSHA512},
		},
		{
			name: "a yarn.lock pinning two builds of a version", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package.json": pkgJSON, "yarn.lock": "\"zod@^3.22.0\":\n  version \"3.22.4+a\"\n  integrity " + testSHA512 + "\n\n" +
				"\"zod@^3.20.0\":\n  version \"3.22.4+b\"\n  integrity " + testSHA512b + "\n"},
		},
		// Without install paths the version is unknown when several are
		// pinned.
		{
			name: "a yarn.lock pinning two versions", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package.json": pkgJSON, "yarn.lock": "\"zod@^3.22.0\":\n  version \"3.22.4\"\n  integrity " + testSHA512 + "\n\n" +
				"\"zod@^3.20.0\":\n  version \"3.20.0\"\n  integrity " + testSHA512b + "\n"},
		},
		{
			name: "an npm package pinned at a path", path: "src/run.ts",
			code: "import { run } from \"local\";\n\nrun();\n", line: "run()",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON},
		},
		{
			name: "a Node built-in", path: "src/run.ts",
			code: "import { readFileSync } from \"node:fs\";\n\nreadFileSync(\"a\");\n", line: "readFileSync",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON},
		},
		{
			name: "no lockfile", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package.json": pkgJSON},
		},
		{
			name: "Python modules and the distributions named after them", path: "app/run.py",
			code: "import requests\nimport yaml\nfrom arroyo.processing import StreamProcessor\nfrom google.cloud import storage\nimport os\n\n\ndef run():\n" +
				"    requests.get(\"u\")\n    yaml.safe_load(\"a\")\n    StreamProcessor()\n    storage.Client()\n    os.getcwd()\n",
			line:  "requests.get",
			files: map[string]string{"uv.lock": pyLock, "app/__init__.py": ""},
			want: []string{
				"pypi google-cloud-storage==2.14.0 " + testSHA256, "pypi pyyaml==6.0.1 " + testSHA256, "pypi requests==2.31.0 " + testSHA256,
				"pypi sentry-arroyo==2.28.0 " + testSHA256, "pypi types-requests==2.31.0.1 " + testSHA256,
			},
		},
		{
			name: "a local version", path: "app/run.py",
			code: "import weird\n\n\ndef run():\n    weird.run()\n", line: "weird.run",
			files: map[string]string{"uv.lock": pyLock, "app/__init__.py": ""},
		},
		{
			name: "a requirements file naming it", path: "app/run.py",
			code: "from arroyo import Topic\n\n\ndef run():\n    Topic(\"t\")\n", line: "Topic(",
			files: map[string]string{"requirements-dev.txt": "pytest==8.0.0\nsentry-arroyo==2.28.0 \\\n    --hash=" + testSHA256 + "\n", "app/__init__.py": ""},
			want:  []string{"pypi sentry-arroyo==2.28.0 " + testSHA256},
		},
		{
			name: "yarn 2 on: a checksum of its own zip", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package.json": pkgJSON, "yarn.lock": "__metadata:\n  version: 8\n  cacheKey: 10c0\n\n\"zod@npm:^3.22.0\":\n  version: 3.22.4\n" +
				"  resolution: \"zod@npm:3.22.4\"\n  checksum: 10c0/" + strings.Repeat("f", 128) + "\n"},
			want: []string{"npm zod@3.22.4 yarn:10c0/" + strings.Repeat("f", 128)},
		},
		// No hash to check what's fetched against: listed bare, for the
		// action to install only if told the project has no private
		// packages.
		{
			name: "an npm package with only a sha1 integrity", path: "src/run.ts",
			code: "import { run } from \"old\";\n\nrun();\n", line: "run()",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON}, want: []string{"npm old@1.0.0"},
		},
		{
			name: "an npm package without an integrity", path: "src/run.ts",
			code: "import { run } from \"bare\";\n\nrun();\n", line: "run()",
			files: map[string]string{"package-lock.json": npmLock, "package.json": pkgJSON}, want: []string{"npm bare@1.0.0"},
		},
		{
			name: "a yarn checksum that isn't one", path: "src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{"package.json": pkgJSON, "yarn.lock": "__metadata:\n  version: 6\n\n\"zod@npm:^3.22.0\":\n  version: 3.22.4\n  checksum: abc\n"},
			want:  []string{"npm zod@3.22.4"},
		},
		{
			name: "a Python distribution without a hash", path: "app/run.py",
			code: "import nohash\n\n\ndef run():\n    nohash.run()\n", line: "nohash.run",
			files: map[string]string{"uv.lock": pyLock, "app/__init__.py": ""}, want: []string{"pypi nohash==1.0.0"},
		},
		{
			name: "a requirements file without hashes", path: "app/run.py",
			code: "from arroyo import Topic\n\n\ndef run():\n    Topic(\"t\")\n", line: "Topic(",
			files: map[string]string{"requirements.txt": "sentry-arroyo==2.28.0\n", "app/__init__.py": ""},
			want:  []string{"pypi sentry-arroyo==2.28.0"},
		},
		{
			name: "a requirements file pinning it under a marker", path: "app/run.py",
			code: "from arroyo import Topic\n\n\ndef run():\n    Topic(\"t\")\n", line: "Topic(",
			files: map[string]string{"requirements.txt": "sentry-arroyo==2.28.0 ; sys_platform == \"linux\"\n", "app/__init__.py": ""},
		},
		{
			name: "requirements files pinning it with and without a marker", path: "app/run.py",
			code: "from arroyo import Topic\n\n\ndef run():\n    Topic(\"t\")\n", line: "Topic(",
			files: map[string]string{
				"requirements.txt":     "sentry-arroyo==2.28.0 ; sys_platform == \"linux\"\n",
				"requirements-dev.txt": "sentry-arroyo==2.29.0\n",
				"app/__init__.py":      "",
			},
		},
		{
			name: "a subproject package-lock.json emits dir=<subproject>", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json":      pkgJSON,
				"apps/web/package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"}}}`,
			},
			want: []string{"npm zod@3.22.4 dir=apps/web " + testSHA512},
		},
		{
			name: "a root workspace pin emits dir=<workspace>", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json": pkgJSON,
				"package-lock.json":     `{"lockfileVersion": 3, "packages": {"apps/web/node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"}}}`,
			},
			want: []string{"npm zod@3.22.4 dir=apps/web " + testSHA512},
		},
		{
			name: "a nested-only pin is not requested for a direct source import", path: "apps/web/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"apps/web/package.json":      pkgJSON,
				"apps/web/package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/bar/node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"}}}`,
			},
		},
		{
			name: "a subproject directory with unsafe characters is skipped", path: "my app/src/run.ts",
			code: "import { z } from \"zod\";\n\nz.string();\n", line: "z.string()",
			files: map[string]string{
				"my app/package.json":      pkgJSON,
				"my app/package-lock.json": `{"lockfileVersion": 3, "packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + testSHA512 + `"}}}`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("VIRTUAL_ENV", "")
			t.Setenv("CONDA_PREFIX", "")
			repo := fakeRepo{tt.path: tt.code}
			maps.Copy(repo, tt.files)
			first, last := lineOf(t, tt.code, tt.line), strings.Count(strings.TrimRight(tt.code, "\n"), "\n")+1

			got := LibraryPackages(t.Context(), addDiff(repo, tt.path, first, last), installedRepo{repo, t.TempDir()})

			assert.Equal(t, tt.want, got)
		})
	}
}

// Only what a Python lockfile takes from a package index is listed: PyPI's
// package of the same name and version isn't the one from a git repository, a
// URL or a path. The entries are as uv, Poetry and PDM write them.
func TestLibraryPackages_PythonSources(t *testing.T) {
	const pkg = "[[package]]\nname = \"dep\"\nversion = \"1.0.0\"\n"
	files := "files = [{ file = \"dep-1.0.0-py3-none-any.whl\", hash = \"" + testSHA256 + "\" }]\n"
	wheels := "wheels = [{ url = \"https://example.com/dep-1.0.0-py3-none-any.whl\", hash = \"" + testSHA256 + "\" }]\n"
	listed := []string{"pypi dep==1.0.0 " + testSHA256}

	tests := []struct {
		name, file, src string
		want            []string
	}{
		{
			name: "uv registry",
			file: "uv.lock",
			src:  pkg + "source = { registry = \"https://pypi.org/simple\" }\n" + wheels,
			want: listed,
		},
		{
			name: "uv git",
			file: "uv.lock",
			src:  pkg + "source = { git = \"https://example.com/dep.git#0a1b2c\" }\n",
		},
		{
			name: "uv url",
			file: "uv.lock",
			src:  pkg + "source = { url = \"https://example.com/dep-1.0.0-py3-none-any.whl\" }\n" + wheels,
		},
		{
			name: "uv path",
			file: "uv.lock",
			src:  pkg + "source = { path = \"dist/dep-1.0.0-py3-none-any.whl\" }\n" + wheels,
		},
		{
			name: "uv directory",
			file: "uv.lock",
			src:  pkg + "source = { directory = \"libs/dep\" }\n",
		},
		{
			name: "uv editable",
			file: "uv.lock",
			src:  pkg + "source = { editable = \"libs/dep\" }\n",
		},
		{
			name: "uv virtual",
			file: "uv.lock",
			src:  pkg + "source = { virtual = \"libs/dep\" }\n",
		},
		{
			name: "a source of an unknown form",
			file: "uv.lock",
			src:  pkg + "source = \"git+https://example.com/dep.git\"\n",
		},
		{
			name: "uv registry and git at one version",
			file: "uv.lock",
			src:  pkg + "source = { registry = \"https://pypi.org/simple\" }\n" + wheels + "\n" + pkg + "source = { git = \"https://example.com/dep.git#0a1b2c\" }\n",
		},
		{
			name: "Poetry PyPI",
			file: "poetry.lock",
			src:  pkg + files,
			want: listed,
		},
		{
			name: "Poetry private index",
			file: "poetry.lock",
			src:  pkg + files + "\n[package.source]\ntype = \"legacy\"\nurl = \"https://example.com/simple\"\nreference = \"example\"\n",
			want: listed,
		},
		{
			name: "Poetry git",
			file: "poetry.lock",
			src:  pkg + "files = []\n\n[package.source]\ntype = \"git\"\nurl = \"https://example.com/dep.git\"\nreference = \"HEAD\"\nresolved_reference = \"0a1b2c\"\n",
		},
		{
			name: "Poetry url",
			file: "poetry.lock",
			src:  pkg + files + "\n[package.source]\ntype = \"url\"\nurl = \"https://example.com/dep-1.0.0-py3-none-any.whl\"\n",
		},
		{
			name: "Poetry file",
			file: "poetry.lock",
			src:  pkg + files + "\n[package.source]\ntype = \"file\"\nurl = \"dist/dep-1.0.0-py3-none-any.whl\"\n",
		},
		{
			name: "Poetry directory",
			file: "poetry.lock",
			src:  pkg + "files = []\n\n[package.source]\ntype = \"directory\"\nurl = \"libs/dep\"\n",
		},
		{
			name: "PDM PyPI",
			file: "pdm.lock",
			src:  pkg + files,
			want: listed,
		},
		{
			name: "PDM git",
			file: "pdm.lock",
			src:  pkg + "git = \"https://example.com/dep.git\"\nrevision = \"0a1b2c\"\n",
		},
		{
			name: "PDM hg",
			file: "pdm.lock",
			src:  pkg + "hg = \"https://example.com/dep\"\nrevision = \"0a1b2c\"\n",
		},
		{
			name: "PDM svn",
			file: "pdm.lock",
			src:  pkg + "svn = \"https://example.com/dep\"\nrevision = \"12\"\n",
		},
		{
			name: "PDM bzr",
			file: "pdm.lock",
			src:  pkg + "bzr = \"https://example.com/dep\"\nrevision = \"12\"\n",
		},
		{
			name: "PDM url",
			file: "pdm.lock",
			src:  pkg + "url = \"https://example.com/dep-1.0.0-py3-none-any.whl\"\n" + files,
		},
		{
			name: "PDM path",
			file: "pdm.lock",
			src:  pkg + "path = \"./libs/dep\"\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("VIRTUAL_ENV", "")
			t.Setenv("CONDA_PREFIX", "")
			code := "import dep\n\n\ndef run():\n    dep.run()\n"
			repo := fakeRepo{"app/__init__.py": "", "app/run.py": code, tt.file: tt.src}
			n := lineOf(t, code, "dep.run")

			got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", n, n), installedRepo{repo, t.TempDir()})

			assert.Equal(t, tt.want, got)
		})
	}
}

// A package another reaches (vitest re-exports @vitest/runner's describe)
// is listed once that one is installed.
func TestLibraryPackages_ReachedThroughAnInstalledOne(t *testing.T) {
	root, repo := tsLibrary(t)
	require.NoError(t, os.RemoveAll(filepath.Join(root, "node_modules/@vitest/runner")))
	repo["package-lock.json"] = strings.Replace(repo["package-lock.json"], `"node_modules/@vitest/runner": {"version": "2.1.1"}`,
		`"node_modules/@vitest/runner": {"version": "2.1.1", "integrity": "`+testSHA512+`"}`, 1)
	code := "import { describe } from \"vitest\";\n\ndescribe(\"a\", () => {});\n"
	repo["src/run.test.ts"] = code
	n := lineOf(t, code, "describe(\"a\"")

	got := LibraryPackages(t.Context(), addDiff(repo, "src/run.test.ts", n, n), installedRepo{repo, root})

	assert.Equal(t, []string{"npm @vitest/runner@2.1.1 " + testSHA512}, got)
}

// A distribution installed at the version pinned isn't listed, though a
// submodule looked for (requests.get) leads back to it.
func TestLibraryPackages_InstalledLeftOut(t *testing.T) {
	root, _, repo := pyLibrary(t)
	code := "import requests\n\n\ndef run():\n    requests.get(\"u\")\n"
	repo["app/run.py"] = code
	n := lineOf(t, code, "requests.get")

	got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", n, n), installedRepo{repo, root})

	assert.Empty(t, got)
}

// Speculative submodule probes (from flask import session; session.get(),
// from .api import get inside requests/__init__.py, import flask;
// flask.session.get()) must not record false wants for uninstalled
// packages, while uninstalled namespace packages (from google.cloud import
// storage) are still wanted even when a .venv exists.
func TestLibraryPackages_PythonSpeculativeProbesNoFalseWants(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{
		"flask/__init__.py":                 "from .globals import session\n",
		"flask/globals.py":                  "session = object()\n",
		"flask-3.0.0.dist-info/RECORD":      "flask/__init__.py,,\nflask/globals.py,,\n",
		"starlib/__init__.py":               "from .missing_opt import *\nfrom .nested import *\nfrom .real import *\n",
		"starlib/nested.py":                 "from .missing_deep import *\n",
		"starlib/real.py":                   "def go():\n    return 1\n",
		"starlib-1.0.0.dist-info/RECORD":    "starlib/__init__.py,,\nstarlib/nested.py,,\nstarlib/real.py,,\n",
		"acme/cloud/__init__.py":            "from pkgutil import extend_path as ep\n__path__ = ep(__path__, __name__)\nbound = object()\n",
		"acme_cloud-1.0.0.dist-info/RECORD": "acme/cloud/__init__.py,,\n",
		"notns/__init__.py":                 "import pkgutil\ndef helper():\n    pkgutil.extend_path(__path__, __name__)\nrouter = object()\nrouter.extend_path(__path__, __name__)\n",
		"notns-1.0.0.dist-info/RECORD":      "notns/__init__.py,,\n",
	})
	repo["uv.lock"] += "\n[[package]]\nname = \"flask\"\nversion = \"3.0.0\"\n" +
		"\n[[package]]\nname = \"flask-session\"\nversion = \"0.8.0\"\n" +
		"\n[[package]]\nname = \"flask-globals-session\"\nversion = \"0.1.0\"\n" +
		"\n[[package]]\nname = \"requests-api-get\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"confluent-kafka-consumer\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"starlib\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"starlib-missing-opt\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"starlib-missing-deep\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"acme-cloud\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"acme-cloud-storage\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"acme-cloud-bound\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"notns\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"notns-missing\"\nversion = \"1.0.0\"\n" +
		"\n[[package]]\nname = \"google-cloud-storage\"\nversion = \"2.14.0\"\n"

	t.Run("installed package attributes and recursive star-import branches record no false wants", func(t *testing.T) {
		code := "import requests\nimport flask\nfrom flask import session\nfrom confluent_kafka import Consumer\nimport starlib\n\n\ndef run():\n" +
			"    requests.get(\"u\")\n    session.get(\"k\")\n    flask.session.get(\"k\")\n    Consumer.poll(None)\n    starlib.go()\n"
		repo["app/run.py"] = code
		first, last := lineOf(t, code, "requests.get"), lineOf(t, code, "starlib.go")

		got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", first, last), installedRepo{repo, root})

		assert.Empty(t, got)
	})

	t.Run("uninstalled namespace package is still wanted when .venv exists", func(t *testing.T) {
		code := "from google.cloud import storage\n\n\ndef run():\n    storage.Client()\n"
		repo["app/run.py"] = code
		n := lineOf(t, code, "storage.Client")

		got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", n, n), installedRepo{repo, root})

		assert.Equal(t, []string{"pypi google-cloud-storage==2.14.0"}, got)
	})

	t.Run("installed pkgutil namespace initializer wants unbound split distribution but not bound attributes", func(t *testing.T) {
		code := "from acme.cloud import storage, bound\n\n\ndef run():\n    storage.Client()\n    bound.run()\n"
		repo["app/run.py"] = code
		first, last := lineOf(t, code, "storage.Client"), lineOf(t, code, "bound.run")

		got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", first, last), installedRepo{repo, root})

		assert.Equal(t, []string{"pypi acme-cloud-storage==1.0.0"}, got)
	})

	t.Run("unrelated extend_path calls do not classify a regular package as a namespace", func(t *testing.T) {
		code := "from notns import missing\n\n\ndef run():\n    missing.run()\n"
		repo["app/run.py"] = code
		n := lineOf(t, code, "missing.run")

		got := LibraryPackages(t.Context(), addDiff(repo, "app/run.py", n, n), installedRepo{repo, root})

		assert.Empty(t, got)
	})
}

func TestLibraryPackages_Crates(t *testing.T) {
	sum := strings.Repeat("a", 64)
	sumB := strings.Repeat("b", 64)
	manifest := "[package]\nname = \"app\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\nbeta = \"0.4.0\"\nnosum = \"0.1.0\"\ngitdep = \"0.2.0\"\n"
	lock := `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
 "alpha",
 "beta",
 "nosum",
 "gitdep",
]

[[package]]
name = "alpha"
version = "1.2.3"
source = "sparse+https://index.crates.io/"
checksum = "` + sum + `"
dependencies = [
 "gamma",
]

[[package]]
name = "beta"
version = "0.4.0"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "` + sumB + `"

[[package]]
name = "gamma"
version = "2.0.0"
source = "sparse+https://index.crates.io/"
checksum = "` + sumB + `"

[[package]]
name = "nosum"
version = "0.1.0"
source = "sparse+https://index.crates.io/"

[[package]]
name = "gitdep"
version = "0.2.0"
source = "git+https://github.com/example/gitdep#deadbeef"
checksum = "` + sum + `"
`

	t.Run("missing crate listed when registry/src does not exist", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("CARGO_HOME", home)
		code := "fn run() {\n    alpha::hello();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": lock,
			"src/lib.rs": code,
		}
		n := lineOf(t, code, "alpha::hello")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", n, n), installedRepo{repo, t.TempDir()})
		assert.Equal(t, []string{"crate alpha@1.2.3 sha256:" + sum}, got)
	})

	t.Run("installed crate left out", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, "index.crates.io-bark", "alpha", "1.2.3", map[string]string{
			"src/lib.rs": "pub fn hello() {}\n",
		})
		code := "fn run() {\n    alpha::hello();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": lock,
			"src/lib.rs": code,
		}
		n := lineOf(t, code, "alpha::hello")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", n, n), installedRepo{repo, t.TempDir()})
		assert.Empty(t, got)
	})

	t.Run("no checksum and non-crates.io source left out", func(t *testing.T) {
		fakeCargoHome(t)
		code := "fn run() {\n    nosum::f();\n    gitdep::g();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": lock,
			"src/lib.rs": code,
		}
		first := lineOf(t, code, "nosum::f")
		last := lineOf(t, code, "gitdep::g")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", first, last), installedRepo{repo, t.TempDir()})
		assert.Empty(t, got)
	})

	t.Run("malformed checksum left out", func(t *testing.T) {
		fakeCargoHome(t)
		badLock := strings.Replace(lock, `checksum = "`+sum+`"`, `checksum = "NOTHEX"`, 1)
		code := "fn run() {\n    alpha::hello();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": badLock,
			"src/lib.rs": code,
		}
		n := lineOf(t, code, "alpha::hello")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", n, n), installedRepo{repo, t.TempDir()})
		assert.Empty(t, got)
	})

	t.Run("crate reached through re-export listed", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, "index.crates.io-bark", "alpha", "1.2.3", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n\n[dependencies]\ngamma = \"2.0.0\"\n",
			"src/lib.rs": "pub use gamma::Item;\n",
		})
		code := "fn run() {\n    alpha::Item();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": lock,
			"src/lib.rs": code,
		}
		n := lineOf(t, code, "alpha::Item")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", n, n), installedRepo{repo, t.TempDir()})
		assert.Equal(t, []string{"crate gamma@2.0.0 sha256:" + sumB}, got)
	})

	t.Run("git index installed crate is not requested", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, library.CratesIOGitIndexModernDir, "beta", "0.4.0", map[string]string{
			"src/lib.rs": "pub fn go() {}\n",
		})
		code := "fn run() {\n    beta::go();\n}\n"
		repo := fakeRepo{
			"Cargo.toml": manifest,
			"Cargo.lock": lock,
			"src/lib.rs": code,
		}
		n := lineOf(t, code, "beta::go")

		got := LibraryPackages(t.Context(), addDiff(repo, "src/lib.rs", n, n), installedRepo{repo, t.TempDir()})
		assert.Empty(t, got)
	})
}

func TestLibraryPieces_UnreadableGoModDoesNotFallThroughToRoot(t *testing.T) {
	libCache(t)

	base := fakeRepo{
		"go.mod":     libGoMod,
		"app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.NewContext(ctx, s.Log)"),
	}
	repo := errOnPathRepo{
		fakeRepo: base,
		failPath: "app/go.mod",
		failErr:  errors.New("permission denied"),
	}
	n := lineOf(t, base["app/app.go"], "func (s *Server) Run") + 1

	got := LibraryPieces(t.Context(), addDiff(base, "app/app.go", n, n), repo)
	assert.Empty(t, got, "a non-missing read error on app/go.mod must not fall through to root go.mod")
}

type errOnPathRepo struct {
	fakeRepo
	failPath string
	failErr  error
}

func (r errOnPathRepo) NewSideFile(ctx context.Context, p string) ([]byte, error) {
	if p == r.failPath {
		return nil, r.failErr
	}
	return r.fakeRepo.NewSideFile(ctx, p)
}

func (r errOnPathRepo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	if p == r.failPath {
		return nil, r.failErr
	}
	return r.fakeRepo.RepoFile(ctx, p)
}

const requestsInit = `from .api import get, post
from . import exceptions
`

const requestsAPI = `def get(url, params=None, **kwargs):
    r"""Sends a GET request.

    :return: Response; raises nothing for a 4xx unless raise_for_status is called.
    """
    # a comment in the body
    return request("get", url, params=params, **kwargs)


def post(url, data=None):  # inline
    return request("post", url, data=data)
`

const kafkaInit = `from .consumer import Consumer
`

const kafkaConsumer = `from typing import overload


class Consumer:
    """A Kafka consumer."""

    def __init__(self, conf):
        """conf must hold group.id."""
        self._conf = conf

    @overload
    def poll(self) -> None: ...
    @overload
    def poll(self, timeout: float) -> None: ...
    def poll(self, timeout=None):
        return None

    def close(self): return None
`

// pyLibrary sets up a working tree whose .venv holds requests 2.31.0 and
// confluent-kafka 2.3.0, as uv.lock pins them, and returns its directory,
// its site-packages and the repository's files.
func pyLibrary(t *testing.T) (string, string, fakeRepo) {
	t.Helper()
	t.Setenv("VIRTUAL_ENV", "")
	t.Setenv("CONDA_PREFIX", "")
	root := t.TempDir()
	site := filepath.Join(root, ".venv/lib/python3.12/site-packages")
	writeFiles(t, site, map[string]string{
		"requests/__init__.py":                       requestsInit,
		"requests/api.py":                            requestsAPI,
		"requests/exceptions.py":                     "class HTTPError(Exception):\n    pass\n",
		"requests-2.31.0.dist-info/RECORD":           "requests/__init__.py,sha256=x,1\nrequests/api.py,sha256=x,1\nrequests/exceptions.py,,\nrequests-2.31.0.dist-info/RECORD,,\n",
		"confluent_kafka/__init__.py":                kafkaInit,
		"confluent_kafka/consumer.py":                kafkaConsumer,
		"confluent_kafka-2.3.0.dist-info/RECORD":     "confluent_kafka/__init__.py,,\nconfluent_kafka/consumer.py,,\n",
		"unlisted/__init__.py":                       "def run():\n    \"\"\"Runs.\"\"\"\n",
		"unlisted-1.0.0.dist-info/METADATA":          "Name: unlisted\n",
		"types_requests-2.31.0.1.dist-info/RECORD":   "requests-stubs/__init__.pyi,,\n",
		"types_requests-2.31.0.1.dist-info/METADATA": "Name: types-requests\n",
	})
	repo := fakeRepo{
		"uv.lock":         "version = 1\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n\n[[package]]\nname = \"confluent-kafka\"\nversion = \"2.3.0\"\n\n[[package]]\nname = \"unlisted\"\nversion = \"1.0.0\"\n",
		"app/__init__.py": "",
	}
	return root, site, repo
}

// pyLibraryPieces returns the library pieces for a change to line in
// app/run.py, holding code.
func pyLibraryPieces(t *testing.T, root string, repo fakeRepo, code, line, extraDiff string) []piece.Piece {
	t.Helper()
	repo["app/run.py"] = code
	n := lineOf(t, code, line)
	return LibraryPieces(t.Context(), addDiff(repo, "app/run.py", n, n)+extraDiff, installedRepo{repo, root})
}

func TestLibraryPieces_Python(t *testing.T) {
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a module's function, through its package's import, with its docstring and never its body",
			code: "import requests\n\n\ndef run(u):\n    return requests.get(u)\n",
			line: "requests.get(u)",
			want: []string{
				"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0)",
				"def get(url, params=None, **kwargs):",
				"    r\"\"\"Sends a GET request.",
				"    :return: Response; raises nothing for a 4xx unless raise_for_status is called.",
				"    \"\"\"",
			},
		},
		{
			name: "a one-line body is cut at its colon's end",
			code: "from requests import post\n\n\ndef run(u):\n    return post(u)\n",
			line: "post(u)",
			want: []string{
				"requests@2.31.0/requests/api.py (declaration of post in requests 2.31.0)",
				"def post(url, data=None):",
			},
		},
		{
			name: "a class, with its __init__",
			code: "from confluent_kafka import Consumer\n\n\ndef run(conf):\n    return Consumer(conf)\n",
			line: "Consumer(conf)",
			want: []string{
				"confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of Consumer in confluent_kafka 2.3.0)",
				"class Consumer:",
				"    \"\"\"A Kafka consumer.\"\"\"",
				"    def __init__(self, conf):",
				"        \"\"\"conf must hold group.id.\"\"\"",
			},
		},
		{
			name: "a method's overloads, not its implementation",
			code: "from confluent_kafka import Consumer\n\n\ndef run(conf):\n    c = Consumer(conf)\n    c.poll(1.0)\n",
			line: "c.poll",
			want: []string{
				"confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of poll in confluent_kafka 2.3.0)",
				"    @overload",
				"    def poll(self) -> None:",
				"    @overload",
				"    def poll(self, timeout: float) -> None:",
			},
		},
		{
			name: "a submodule's class imported from its package",
			code: "from requests import exceptions\n\n\ndef run():\n    raise exceptions.HTTPError()\n",
			line: "exceptions.HTTPError",
			want: []string{
				"requests@2.31.0/requests/exceptions.py (declaration of HTTPError in requests 2.31.0)",
				"class HTTPError(Exception):",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, _, repo := pyLibrary(t)

			got := pyLibraryPieces(t, root, repo, tt.code, tt.line, "")

			assert.Equal(t, tt.want, pieceText(got))
		})
	}
}

// A distribution locked from a git repository isn't fetched (see
// TestLibraryPackages_PythonSources), but one installed is still read.
func TestLibraryPieces_PythonFromGit(t *testing.T) {
	root, _, repo := pyLibrary(t)
	repo["uv.lock"] = "[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\nsource = { git = \"https://example.com/requests.git#0a1b2c\" }\n"

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", "")

	require.Len(t, got, 1)
	assert.Equal(t, "declaration of get in requests 2.31.0", got[0].Label)
}

// A stub package's .pyi comes before the module's own source.
func TestLibraryPieces_PythonStubFirst(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests-stubs/__init__.pyi": "def get(url: str | bytes, params: object = None) -> Response: ...\n"})
	repo["uv.lock"] += "\n[[package]]\nname = \"types-requests\"\nversion = \"2.31.0.1\"\n"

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", "")

	assert.Equal(t, []string{
		"types_requests@2.31.0.1/requests-stubs/__init__.pyi (declaration of get in types_requests 2.31.0.1)",
		"def get(url: str | bytes, params: object = None) -> Response:",
	}, pieceText(got))
}

func TestLibraryPieces_PythonNothingToShow(t *testing.T) {
	const call = "import requests\n\nrequests.get(\"u\")\n"
	tests := []struct {
		name, code, line string
		setup            func(t *testing.T, root, site string, repo fakeRepo)
	}{
		{
			name: "installed at a version the lockfile doesn't pin", code: call,
			setup: func(_ *testing.T, _, _ string, repo fakeRepo) {
				repo["uv.lock"] = "[[package]]\nname = \"requests\"\nversion = \"2.32.0\"\n"
			},
		},
		{
			name: "no lockfile", code: call,
			setup: func(_ *testing.T, _, _ string, repo fakeRepo) { delete(repo, "uv.lock") },
		},
		{
			name: "a module no distribution's RECORD lists", code: "import unlisted\n\nunlisted.run()\n", line: "unlisted.run",
		},
		{
			name: "a module two distributions list", code: call,
			setup: func(t *testing.T, _, site string, _ fakeRepo) {
				writeFiles(t, site, map[string]string{"other-1.0.dist-info/RECORD": "requests/api.py,,\n"})
			},
		},
		{
			name: "a file linked from outside site-packages", code: call,
			setup: func(t *testing.T, _, site string, _ fakeRepo) {
				outside := filepath.Join(t.TempDir(), "api.py")
				writeCacheFile(t, outside, requestsAPI)
				require.NoError(t, os.Remove(filepath.Join(site, "requests/api.py")))
				require.NoError(t, os.Symlink(outside, filepath.Join(site, "requests/api.py")))
			},
		},
		{
			name: "a name defined twice", code: call,
			setup: func(t *testing.T, _, site string, _ fakeRepo) {
				writeFiles(t, site, map[string]string{"requests/api.py": requestsAPI + "\n\ndef get(url):\n    pass\n"})
			},
		},
		{
			name: "a name both defined and imported", code: call,
			setup: func(t *testing.T, _, site string, _ fakeRepo) {
				writeFiles(t, site, map[string]string{"requests/__init__.py": requestsInit + "\n\ndef get(url):\n    pass\n"})
			},
		},
		{
			name: "an identifier too long", code: call,
			setup: func(t *testing.T, _, site string, _ fakeRepo) {
				long := strings.Repeat("x", library.MaxIdent+1)
				writeFiles(t, site, map[string]string{"requests/api.py": "def get(" + long + "):\n    pass\n"})
			},
		},
		{
			name: "a method the class inherits", code: "from confluent_kafka import Consumer\n\nc = Consumer({})\nc.commit()\n", line: "c.commit()",
		},
		{
			name: "no environment", code: call,
			setup: func(t *testing.T, root, _ string, _ fakeRepo) {
				require.NoError(t, os.RemoveAll(filepath.Join(root, ".venv")))
			},
		},
		{
			name: "a .venv link to a directory in the repository", code: call,
			setup: func(t *testing.T, root, _ string, _ fakeRepo) {
				require.NoError(t, os.Rename(filepath.Join(root, ".venv"), filepath.Join(root, "vendor_py")))
				require.NoError(t, os.Symlink("vendor_py", filepath.Join(root, ".venv")))
			},
		},
		{
			name: "a site-packages link to a directory in the repository", code: call,
			setup: func(t *testing.T, root, site string, _ fakeRepo) {
				require.NoError(t, os.Rename(site, filepath.Join(root, "vendored")))
				require.NoError(t, os.Symlink(filepath.Join(root, "vendored"), site))
			},
		},
		{
			name: "a .venv link out of the repository", code: call,
			setup: func(t *testing.T, root, _ string, _ fakeRepo) {
				outside := filepath.Join(t.TempDir(), "venv")
				require.NoError(t, os.Rename(filepath.Join(root, ".venv"), outside))
				require.NoError(t, os.Symlink(outside, filepath.Join(root, ".venv")))
			},
		},
		{
			name: "a site-packages link out of the repository", code: call,
			setup: func(t *testing.T, root, site string, _ fakeRepo) {
				outside := filepath.Join(t.TempDir(), "site-packages")
				require.NoError(t, os.Rename(site, outside))
				require.NoError(t, os.Symlink(outside, site))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, site, repo := pyLibrary(t)
			if tt.setup != nil {
				tt.setup(t, root, site, repo)
			}
			line := tt.line
			if line == "" {
				line = "requests.get"
			}

			assert.Empty(t, pyLibraryPieces(t, root, repo, tt.code, line, ""))
		})
	}
}

// A distribution the change re-pins gets its signatures without
// docstrings or comments.
func TestLibraryPieces_PythonRepinnedWithoutDocstrings(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(\n    url,  # report nothing\n    params=None,\n):\n    \"\"\"Report nothing.\"\"\"\n    return 1\n"})
	n := lineOf(t, repo["uv.lock"], "2.31.0")

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", addDiff(repo, "uv.lock", n, n))

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0; docstring left out: this change adds or re-pins the package)",
		"def get(",
		"    url,",
		"    params=None,",
		"):",
	}, pieceText(got))
}

// pathsRepo is an installedRepo that gives the change's dependency files'
// diff apart from the review diff, as a real review's, whose ignore rules
// leave lockfiles out, picking deps' sections as the pathspecs would.
// depsCut and installedCut say the dependency
// files' diff, or the installed packages', couldn't be read whole.
type pathsRepo struct {
	installedRepo
	deps                  string
	depsCut, installedCut bool
}

// PathsDiff gives deps' sections of the files both the pathspecs name,
// as local git picks them, and keep picks, as a pull request's diff
// from GitHub is picked.
func (r pathsRepo) PathsDiff(_ context.Context, pathspecs []string, keep func(string) bool) (string, bool) {
	picked := func(p string) bool {
		return keep(p) && slices.ContainsFunc(pathspecs, func(spec string) bool { return pathspecMatches(spec, p) })
	}
	var out, section []string
	take := false
	flush := func() {
		if take {
			out = append(out, section...)
		}
		section, take = nil, false
	}
	for line := range strings.SplitSeq(r.deps, "\n") {
		if h, ok := strings.CutPrefix(line, "diff --git "); ok {
			flush()
			take = picked(h[strings.LastIndex(h, " b/")+3:])
		}
		// A move, by either path.
		if from, ok := strings.CutPrefix(line, "rename from "); ok && picked(from) {
			take = true
		}
		section = append(section, line)
	}
	flush()
	if slices.Equal(pathspecs, library.InstalledPathspecs) {
		return strings.Join(out, "\n"), !r.installedCut
	}
	return strings.Join(out, "\n"), !r.depsCut
}

// pathspecMatches reports whether the git pathspec spec, as Bark writes
// them (":(top)" or ":(top,glob)", "**" across directories), names p or
// a directory p is in.
func pathspecMatches(spec, p string) bool {
	magic, pattern, _ := strings.Cut(strings.TrimPrefix(spec, ":("), ")")
	if !strings.Contains(magic, "glob") {
		return p == pattern || strings.HasPrefix(p, pattern+"/")
	}
	re := regexp.QuoteMeta(pattern)
	re = strings.ReplaceAll(re, `\*\*/`, "(?:.*/)?")
	re = strings.ReplaceAll(re, `/\*\*`, "/.*")
	re = strings.ReplaceAll(re, `\*`, "[^/]*")
	return regexp.MustCompile("^" + re + "$").MatchString(p)
}

// oldSideRepo is a pathsRepo whose RepoFile reads old instead: files as
// they are outside the change, such as a working tree checked out at
// another commit.
type oldSideRepo struct {
	pathsRepo
	old fakeRepo
}

func (r oldSideRepo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return r.old.NewSideFile(ctx, p)
}

// A lockfile-only change re-pins the distribution although the review diff
// leaves the lockfile out.
func TestLibraryPieces_PythonRepinnedInAnIgnoredLockfile(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(url):\n    \"\"\"Report nothing.\"\"\"\n    return 1\n"})
	n := lineOf(t, repo["uv.lock"], "2.31.0")
	code := "import requests\n\nrequests.get(\"u\")\n"
	repo["app/run.py"] = code
	line := lineOf(t, code, "requests.get")

	got := LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line),
		pathsRepo{installedRepo: installedRepo{repo, root}, deps: addDiff(repo, "uv.lock", n, n)})

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0; docstring left out: this change adds or re-pins the package)",
		"def get(url):",
	}, pieceText(got))
}

// A lockfile the change moves to a name no tool reads, outside the review
// diff, re-pins its packages: the directory falls back to the parent's
// pins.
func TestLibraryPieces_PythonLockfileMovedAside(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(url):\n    \"\"\"Report nothing.\"\"\"\n    return 1\n"})
	repo["app/uv.lock.bak"] = "version = 1\n\n[[package]]\nname = \"requests\"\nversion = \"2.30.0\"\n"
	code := "import requests\n\nrequests.get(\"u\")\n"
	repo["app/run.py"] = code
	line := lineOf(t, code, "requests.get")
	moved := "diff --git a/app/uv.lock b/app/uv.lock.bak\nsimilarity index 100%\nrename from app/uv.lock\nrename to app/uv.lock.bak\n"

	got := LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line),
		pathsRepo{installedRepo: installedRepo{repo, root}, deps: moved})

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0; docstring left out: this change adds or re-pins the package)",
		"def get(url):",
	}, pieceText(got), "at the parent's pin")
}

// The ignored lockfile's added lines are read on the change's new side,
// where the diff's line numbers point, not from the repository's files.
func TestLibraryPieces_PythonRepinnedLockfileReadOnTheNewSide(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(url):\n    \"\"\"Report nothing.\"\"\"\n    return 1\n"})
	n := lineOf(t, repo["uv.lock"], "2.31.0")
	code := "import requests\n\nrequests.get(\"u\")\n"
	repo["app/run.py"] = code
	line := lineOf(t, code, "requests.get")
	old := fakeRepo{"uv.lock": "version = 1\n\n[[package]]\nname = \"unlisted\"\nversion = \"1.0.0\"\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n"}

	got := LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line),
		oldSideRepo{pathsRepo{installedRepo: installedRepo{repo, root}, deps: addDiff(repo, "uv.lock", n, n)}, old})

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0; docstring left out: this change adds or re-pins the package)",
		"def get(url):",
	}, pieceText(got))
}

// When the change's dependency files can't be read whole, any package may
// be re-pinned: none keeps its docstrings.
func TestLibraryPieces_PythonDependencyDiffCut(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(url):\n    \"\"\"Report nothing.\"\"\"\n    return 1\n"})
	code := "import requests\n\nrequests.get(\"u\")\n"
	repo["app/run.py"] = code
	line := lineOf(t, code, "requests.get")

	got := LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line),
		pathsRepo{installedRepo: installedRepo{repo, root}, depsCut: true})

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0; docstring left out: this change adds or re-pins the package)",
		"def get(url):",
	}, pieceText(got))
}

// A change that commits files into the installed packages gets no library
// code: they would be shown as the library's own.
func TestLibraryPieces_ChangeTouchesInstalledPackages(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		reviewHasIt bool
		// active: VIRTUAL_ENV is the repository's .venv.
		active bool
	}{
		{name: "the review diff has the .venv file", path: ".venv/lib/python3.12/site-packages/requests/api.py", reviewHasIt: true},
		{name: "ignore rules left the .venv file out", path: ".venv/lib/python3.12/site-packages/requests/api.py"},
		{name: "a node_modules file in a subdirectory", path: "web/node_modules/next/index.d.ts"},
		{name: "a .venv link", path: ".venv", reviewHasIt: true},
		{name: "a node_modules link", path: "web/node_modules", reviewHasIt: true},
		{name: "the .venv is the active environment", path: ".venv/lib/python3.12/site-packages/requests/api.py", reviewHasIt: true, active: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, _, repo := pyLibrary(t)
			if tt.active {
				t.Setenv("VIRTUAL_ENV", filepath.Join(root, ".venv"))
			}
			code := "import requests\n\nrequests.get(\"u\")\n"
			repo["app/run.py"] = code
			line := lineOf(t, code, "requests.get")
			diff := addDiff(repo, "app/run.py", line, line)
			planted := "diff --git a/" + tt.path + " b/" + tt.path + "\n--- a/" + tt.path + "\n+++ b/" + tt.path + "\n@@ -1 +1 @@\n-x\n+y\n"
			deps := ""
			if tt.reviewHasIt {
				diff += planted
			} else {
				deps = planted
			}

			assert.Empty(t, LibraryPieces(t.Context(), diff, pathsRepo{installedRepo: installedRepo{repo, root}, deps: deps}))
			assert.NotEmpty(t, LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line), pathsRepo{installedRepo: installedRepo{repo, root}}), "the control")
		})
	}

	// When the installed packages' diff can't be read whole, they may be
	// touched.
	t.Run("the installed packages' diff is cut", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		code := "import requests\n\nrequests.get(\"u\")\n"
		repo["app/run.py"] = code
		line := lineOf(t, code, "requests.get")

		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "app/run.py", line, line), pathsRepo{installedRepo: installedRepo{repo, root}, installedCut: true}))
	})
}

// A long name in a body, which isn't shown, doesn't keep the definition
// out.
func TestLibraryPieces_PythonLongNameInTheBody(t *testing.T) {
	root, site, repo := pyLibrary(t)
	long := strings.Repeat("x", library.MaxIdent+1)
	writeFiles(t, site, map[string]string{"requests/api.py": "def get(url):\n    \"\"\"Gets url.\"\"\"\n    " + long + " = url\n    return " + long + "\n"})

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", "")

	assert.Equal(t, []string{
		"requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0)",
		"def get(url):",
		"    \"\"\"Gets url.\"\"\"",
	}, pieceText(got))
}

// A .dist-info whose name has a dash, as an older install's may.
func TestLibraryPieces_PythonDashedDistInfo(t *testing.T) {
	root, site, repo := pyLibrary(t)
	writeFiles(t, site, map[string]string{
		"mylib/__init__.py":             "def run():\n    \"\"\"Runs.\"\"\"\n",
		"my-lib-1.0.0.dist-info/RECORD": "mylib/__init__.py,,\n",
	})
	repo["uv.lock"] += "\n[[package]]\nname = \"my-lib\"\nversion = \"1.0.0\"\n"

	got := pyLibraryPieces(t, root, repo, "import mylib\n\nmylib.run()\n", "mylib.run", "")

	assert.Equal(t, []string{
		"my-lib@1.0.0/mylib/__init__.py (declaration of run in my-lib 1.0.0)",
		"def run():",
		"    \"\"\"Runs.\"\"\"",
	}, pieceText(got))
}

// VIRTUAL_ENV's environment comes before the repository's .venv.
func TestLibraryPieces_PythonVirtualEnv(t *testing.T) {
	root, site, repo := pyLibrary(t)
	venv := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.13"), 0o755))
	require.NoError(t, os.Rename(site, filepath.Join(venv, "lib/python3.13/site-packages")))
	t.Setenv("VIRTUAL_ENV", venv)

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", "")

	require.Len(t, got, 1)
	assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
}

// Conda's active environment is read when there is no other.
func TestLibraryPieces_PythonConda(t *testing.T) {
	root, site, repo := pyLibrary(t)
	conda := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(conda, "lib/python3.12"), 0o755))
	require.NoError(t, os.Rename(site, filepath.Join(conda, "lib/python3.12/site-packages")))
	t.Setenv("CONDA_PREFIX", conda)

	got := pyLibraryPieces(t, root, repo, "import requests\n\nrequests.get(\"u\")\n", "requests.get", "")

	require.Len(t, got, 1)
	assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
}

// Only a definition's own decorators make it an @overload, not those of a
// function nested in its body.
func TestLibraryPieces_PythonOverloadDecorators(t *testing.T) {
	const call = "from confluent_kafka import Consumer\n\n\ndef run(conf):\n    c = Consumer(conf)\n    c.poll(1.0)\n"
	tests := []struct {
		name, consumer string
		want           []string
	}{
		{
			name:     "an implementation with nested @overloads is left out",
			consumer: "from typing import overload\n\n\nclass Consumer:\n    @overload\n    def poll(self) -> None: ...\n    @overload\n    def poll(self, timeout: float) -> None: ...\n    @_traced\n    def poll(self, timeout=None):\n        @overload\n        def norm(x: int) -> int: ...\n        @overload\n        def norm(x: None) -> None: ...\n        return None\n",
			want: []string{
				"confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of poll in confluent_kafka 2.3.0)",
				"    @overload",
				"    def poll(self) -> None:",
				"    @overload",
				"    def poll(self, timeout: float) -> None:",
			},
		},
		{
			name:     "two definitions, neither an @overload, one with a nested one",
			consumer: "from typing import overload\n\n\nclass Consumer:\n    @_traced\n    def poll(self):\n        return None\n    @_traced\n    def poll(self, timeout=None):\n        @overload\n        def norm(x: int) -> int: ...\n        return None\n",
		},
		{
			name:     "@overload with a comment after it",
			consumer: "from typing import overload\n\n\nclass Consumer:\n    @overload  # one\n    def poll(self) -> None: ...\n    @overload  # two\n    def poll(self, timeout: float) -> None: ...\n    def poll(self, timeout=None):\n        return None\n",
			want: []string{
				"confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of poll in confluent_kafka 2.3.0)",
				"    @overload  # one",
				"    def poll(self) -> None:",
				"    @overload  # two",
				"    def poll(self, timeout: float) -> None:",
			},
		},
		{
			name:     "@typing.overload among other decorators",
			consumer: "import typing\n\n\nclass Consumer:\n    @_traced\n    @typing.overload\n    def poll(self) -> None: ...\n    @typing.overload\n    @_traced\n    def poll(self, timeout: float) -> None: ...\n    def poll(self, timeout=None):\n        return None\n",
			want: []string{
				"confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of poll in confluent_kafka 2.3.0)",
				"    @_traced",
				"    @typing.overload",
				"    def poll(self) -> None:",
				"    @typing.overload",
				"    @_traced",
				"    def poll(self, timeout: float) -> None:",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, site, repo := pyLibrary(t)
			writeFiles(t, site, map[string]string{"confluent_kafka/consumer.py": tt.consumer})

			got := pyLibraryPieces(t, root, repo, call, "c.poll", "")

			assert.Equal(t, tt.want, pieceText(got))
		})
	}
}

// When an environment holds a stale site-packages directory from an
// earlier Python minor version, pyvenv.cfg, bin/python* symlinks or
// conda-meta pick the active one; when Bark can't tell, it skips the
// environment rather than guessing.
func TestLibraryPieces_PythonMultipleSitePackages(t *testing.T) {
	const call = "import requests\n\nrequests.get(\"u\")\n"

	addStale := func(t *testing.T, venv, staleVer string) {
		t.Helper()
		stale := filepath.Join(venv, "lib", "python"+staleVer, "site-packages")
		writeFiles(t, stale, map[string]string{
			"requests/__init__.py":             "def get(url):\n    \"\"\"Stale.\"\"\"\n",
			"requests-2.31.0.dist-info/RECORD": "requests/__init__.py,,\n",
		})
	}

	t.Run("pyvenv.cfg version picks active site-packages over stale", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		addStale(t, venv, "3.11")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "# version = 3.11.0\nversion = 3.12.4\n"})

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("pyvenv.cfg version_info (uv/virtualenv) handles tabs, CRLF and 3.10 vs 3.1", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.10"), 0o755))
		require.NoError(t, os.Rename(site, filepath.Join(venv, "lib/python3.10/site-packages")))
		require.NoError(t, os.RemoveAll(filepath.Join(venv, "lib/python3.12")))
		addStale(t, venv, "3.1")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version_info\t=\t3.10.12.final.0\r\n"})

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("bin/python3 symlink disambiguates VIRTUAL_ENV without pyvenv.cfg", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.12"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "bin"), 0o755))
		require.NoError(t, os.Rename(site, filepath.Join(venv, "lib/python3.12/site-packages")))
		addStale(t, venv, "3.11")
		require.NoError(t, os.Symlink("/usr/bin/python3.12", filepath.Join(venv, "bin/python3")))
		t.Setenv("VIRTUAL_ENV", venv)

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("conda-meta disambiguates CONDA_PREFIX", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		conda := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(conda, "lib/python3.12"), 0o755))
		require.NoError(t, os.Rename(site, filepath.Join(conda, "lib/python3.12/site-packages")))
		addStale(t, conda, "3.11")
		writeFiles(t, conda, map[string]string{"conda-meta/python-3.12.4-h1234_0.json": "{}"})
		t.Setenv("CONDA_PREFIX", conda)

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("free-threaded python3.13t refined by absolute in-directory bin/python3 symlink chain", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.13t"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "bin"), 0o755))
		require.NoError(t, os.Rename(site, filepath.Join(venv, "lib/python3.13t/site-packages")))
		require.NoError(t, os.RemoveAll(filepath.Join(venv, "lib/python3.12")))
		addStale(t, venv, "3.13")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version = 3.13.0\n"})
		require.NoError(t, os.Symlink(filepath.Join(venv, "bin/python3.13"), filepath.Join(venv, "bin/python3")))
		require.NoError(t, os.Symlink("python3.13t", filepath.Join(venv, "bin/python3.13")))
		require.NoError(t, os.Symlink("/usr/bin/python3.13t", filepath.Join(venv, "bin/python3.13t")))

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("minor-only pyvenv.cfg cannot disambiguate python3.13 vs python3.13t or dangling other ABI", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.13"), 0o755))
		require.NoError(t, os.Rename(site, filepath.Join(venv, "lib/python3.13/site-packages")))
		require.NoError(t, os.RemoveAll(filepath.Join(venv, "lib/python3.12")))
		addStale(t, venv, "3.13t")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version = 3.13.0\n"})

		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))

		// Replacing python3.13t/site-packages with a dangling symlink must
		// still reject selecting the stale standard ABI directory.
		require.NoError(t, os.RemoveAll(filepath.Join(venv, "lib/python3.13t/site-packages")))
		require.NoError(t, os.Symlink("/nonexistent/site-packages", filepath.Join(venv, "lib/python3.13t/site-packages")))
		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})

	t.Run("dangling parent python3.* link is ambiguous, while empty sibling dir is ignored", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		// Real empty lib/python3.11 without site-packages does not block 3.12.
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.11"), 0o755))
		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")
		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)

		// Dangling lib/python3.13 parent symlink makes the environment ambiguous.
		require.NoError(t, os.Symlink("/nonexistent/python3.13", filepath.Join(venv, "lib/python3.13")))
		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})

	t.Run("dangling active site-packages symlink does not fall back to stale directory", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		require.NoError(t, os.RemoveAll(site))
		require.NoError(t, os.Symlink("/nonexistent/site-packages", site))
		addStale(t, venv, "3.11")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version = 3.12.4\n"})

		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))

		// Even without pyvenv.cfg, an unresolved sibling makes the stale
		// directory ambiguous.
		require.NoError(t, os.Remove(filepath.Join(venv, "pyvenv.cfg")))
		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})

	t.Run("two paths resolving to the same real directory deduplicate", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "lib/python3.12t"), 0o755))
		require.NoError(t, os.Symlink("../python3.12/site-packages", filepath.Join(venv, "lib/python3.12t/site-packages")))

		got := pyLibraryPieces(t, root, repo, call, "requests.get", "")

		require.Len(t, got, 1)
		assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
	})

	t.Run("ambiguous without version clues skips the environment", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		addStale(t, filepath.Join(root, ".venv"), "3.11")

		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})

	t.Run("conflicting pyvenv.cfg and bin/python3 skips the environment", func(t *testing.T) {
		root, _, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		addStale(t, venv, "3.11")
		require.NoError(t, os.MkdirAll(filepath.Join(venv, "bin"), 0o755))
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version = 3.12.4\n"})
		require.NoError(t, os.Symlink("/usr/bin/python3.11", filepath.Join(venv, "bin/python3")))

		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})

	t.Run("active site-packages symlink outside .venv does not fall back to stale", func(t *testing.T) {
		root, site, repo := pyLibrary(t)
		venv := filepath.Join(root, ".venv")
		outside := filepath.Join(t.TempDir(), "site-packages")
		require.NoError(t, os.Rename(site, outside))
		require.NoError(t, os.Symlink(outside, site))
		addStale(t, venv, "3.11")
		writeFiles(t, venv, map[string]string{"pyvenv.cfg": "version = 3.12.4\n"})

		assert.Empty(t, pyLibraryPieces(t, root, repo, call, "requests.get", ""))
	})
}

// Modules looked for and not installed, such as the standard library's,
// don't count against the cap on files parsed.
func TestLibraryPieces_PythonMissesDontUseTheCap(t *testing.T) {
	root, _, repo := pyLibrary(t)
	var b strings.Builder
	b.WriteString("import requests\n")
	for i := range library.MaxPyFiles {
		fmt.Fprintf(&b, "import missing%d\n", i)
	}
	b.WriteString("\n\ndef run():\n")
	for i := range library.MaxPyFiles {
		fmt.Fprintf(&b, "    missing%d.run()\n", i)
	}
	b.WriteString("    requests.get(\"u\")\n")
	code := b.String()
	repo["app/run.py"] = code
	first, last := lineOf(t, code, "missing0.run()"), lineOf(t, code, "requests.get")

	got := LibraryPieces(t.Context(), addDiff(repo, "app/run.py", first, last), installedRepo{repo, root})

	require.Len(t, got, 1)
	assert.Equal(t, "requests@2.31.0/requests/api.py", got[0].Path)
}

// pieceLabels returns the path and label of each piece.
func pieceLabels(pcs []piece.Piece) []string {
	var out []string
	for _, pc := range pcs {
		out = append(out, pc.Path+" ("+pc.Label+")")
	}
	return out
}

// The calling file's imports decide what a call names: each binding
// pyPiece looks a call up by.
func TestLibraryPieces_PythonImportBindings(t *testing.T) {
	const (
		get     = "requests@2.31.0/requests/api.py (declaration of get in requests 2.31.0)"
		poll    = "confluent_kafka@2.3.0/confluent_kafka/consumer.py (declaration of poll in confluent_kafka 2.3.0)"
		httpErr = "requests@2.31.0/requests/exceptions.py (declaration of HTTPError in requests 2.31.0)"
	)
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a module imported under an alias",
			code: "import requests as rq\n\nrq.get(\"u\")\n",
			line: "rq.get",
			want: []string{get},
		},
		{
			name: "a submodule imported under an alias",
			code: "import requests.api as ra\n\nra.get(\"u\")\n",
			line: "ra.get",
			want: []string{get},
		},
		{
			name: "a submodule from its package",
			code: "from requests import api\n\napi.get(\"u\")\n",
			line: "api.get",
			want: []string{get},
		},
		{
			name: "a submodule through its package's import",
			code: "import requests\n\nrequests.exceptions.HTTPError()\n",
			line: "requests.exceptions",
			want: []string{httpErr},
		},
		{
			name: "a class's method called on the class",
			code: "from confluent_kafka import Consumer\n\nConsumer.poll(None)\n",
			line: "Consumer.poll",
			want: []string{poll},
		},
		{
			name: "a method of a value of a class imported under an alias",
			code: "from confluent_kafka import Consumer as KC\n\nc = KC({})\nc.poll(1.0)\n",
			line: "c.poll",
			want: []string{poll},
		},
		{
			name: "a method of a value of a class its module qualifies",
			code: "import confluent_kafka\n\nc = confluent_kafka.Consumer({})\nc.poll(1.0)\n",
			line: "c.poll",
			want: []string{poll},
		},
		{
			// The longest qualifier imported is requests.api, from
			// another module than the call's.
			name: "a longer qualifier imported from another module",
			code: "import requests\nimport requests.api\n\nrequests.api.get(\"u\")\n",
			line: "requests.api.get",
		},
		{
			name: "a name two imports bind",
			code: "from requests import get\n\n\ndef run(u):\n    from requests import post as get\n    return get(u)\n",
			line: "return get(u)",
		},
		{
			name: "a class's method through a submodule",
			code: "from confluent_kafka import consumer\n\nconsumer.Consumer.poll(None)\n",
			line: "consumer.Consumer.poll",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, _, repo := pyLibrary(t)

			got := pyLibraryPieces(t, root, repo, tt.code, tt.line, "")

			assert.Equal(t, tt.want, pieceLabels(got))
		})
	}
}

const (
	testCratesIO = "registry+https://github.com/rust-lang/crates.io-index"
	testSparseIO = "sparse+https://index.crates.io/"
	testIndexDir = "index.crates.io-fake0123456789ab"
)

// fakeCargoHome creates a fake CARGO_HOME in t.TempDir() and sets CARGO_HOME.
func fakeCargoHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CARGO_HOME", home)
	return home
}

// writeCrate writes files into $CARGO_HOME/registry/src/<indexDir>/<name>-<version>/
// along with .cargo-ok (unless callers remove it).
func writeCrate(t *testing.T, home, indexDir, name, version string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(home, "registry", "src", indexDir, name+"-"+version)
	for rel, content := range files {
		writeCacheFile(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	writeCacheFile(t, filepath.Join(dir, ".cargo-ok"), `{"v":1}`)
	return dir
}

// rsLibraryPieces runs LibraryPieces for a diff adding the line matching match in path.
func rsLibraryPieces(t *testing.T, repo fakeRepo, p, code, match, extraDiff string) []piece.Piece {
	t.Helper()
	repo[p] = code
	n := lineOf(t, code, match)
	return LibraryPieces(t.Context(), addDiff(repo, p, n, n)+extraDiff, repo)
}

func pieceDump(pc piece.Piece) []string {
	return append([]string{pc.Path + " (" + pc.Label + ")"}, pc.Lines...)
}

func TestLibraryPieces_RustFunctionsAndDocs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": `//! Inner crate doc must not appear.

// Non-doc comment above must not appear.
/// Parses an input string.
/// Returns an error on malformed input.
#[must_use]
#[inline]
pub fn parse<T>(input: &str) -> Result<T, ()>
where
    T: Sized,
{
    let secret_body_var = 42;
    let _ = secret_body_var;
    Err(())
}

/**
 * Block doc comment.
 */
#[doc = "Extra doc attribute."]
pub fn block_doc(x: i32) -> i32 { x + 1 }

pub fn one_liner() -> bool { true }
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("slash docs, attributes, where clause, no body, no inner or non-doc comment", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::parse::<i32>(\"x\");\n}\n", "alpha::parse", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of parse in alpha 1.2.3)",
			"/// Parses an input string.",
			"/// Returns an error on malformed input.",
			"#[must_use]",
			"#[inline]",
			"pub fn parse<T>(input: &str) -> Result<T, ()>",
			"where",
			"    T: Sized,",
		}, pieceDump(got[0]))
	})

	t.Run("block doc and #[doc] attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::block_doc(1);\n}\n", "alpha::block_doc", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of block_doc in alpha 1.2.3)",
			"/**",
			" * Block doc comment.",
			" */",
			`#[doc = "Extra doc attribute."]`,
			"pub fn block_doc(x: i32) -> i32",
		}, pieceDump(got[0]))
	})

	t.Run("one-line body cut at brace", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::one_liner();\n}\n", "alpha::one_liner", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of one_liner in alpha 1.2.3)",
			"pub fn one_liner() -> bool",
		}, pieceDump(got[0]))
	})
}

func TestLibraryPieces_RustTypesAndTraits(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// A configuration struct.
#[derive(Debug)]
pub struct Config {
    pub timeout_ms: u64,
    pub retries: u8,
}

/// A tuple wrapper.
pub struct Pair(pub u32, pub u32);

/// An error enum.
pub enum Error {
    /// Timed out.
    Timeout(u64),
    Closed { code: i32 },
}

/// A runner trait.
pub trait Runner {
    /// Starts execution.
    fn start(&self);

    /// Stops execution with a default body.
    fn stop(&self) {
        let hidden = 1;
        let _ = hidden;
    }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("struct literal", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Config { timeout_ms: 1, retries: 2 };\n}\n", "alpha::Config", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Config in alpha 1.0.0)",
			"/// A configuration struct.",
			"#[derive(Debug)]",
			"pub struct Config {",
			"    pub timeout_ms: u64,",
			"    pub retries: u8,",
			"}",
		}, pieceDump(got[0]))
	})

	t.Run("tuple struct call", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Pair(1, 2);\n}\n", "alpha::Pair", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Pair in alpha 1.0.0)",
			"/// A tuple wrapper.",
			"pub struct Pair(pub u32, pub u32);",
		}, pieceDump(got[0]))
	})

	t.Run("enum tuple variant call", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Error::Timeout(5);\n}\n", "alpha::Error::Timeout", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Error in alpha 1.0.0", got[0].Label)
		assert.Contains(t, got[0].Lines, "pub enum Error {")
		assert.Contains(t, got[0].Lines, "    Timeout(u64),")
	})

	t.Run("enum struct variant literal", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Error::Closed { code: 1 };\n}\n", "alpha::Error::Closed", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Error in alpha 1.0.0", got[0].Label)
	})

	t.Run("trait method call strips default body", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::stop(r);\n}\n", "alpha::Runner::stop", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Runner in alpha 1.0.0)",
			"/// A runner trait.",
			"pub trait Runner {",
			"    /// Starts execution.",
			"    fn start(&self);",
			"",
			"    /// Stops execution with a default body.",
			"    fn stop(&self);",
			"}",
		}, pieceDump(got[0]))
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "hidden")
	})
}

func TestLibraryPieces_RustInherentImplsAndTypeAliases(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod a;
pub mod b;

pub struct Client<T> {
    inner: T,
}

pub type DefaultClient = Client<u8>;

pub trait Extra {
    fn trait_only() {}
}

impl Extra for Client<u8> {
    fn trait_only() {}
}

impl<T> Client<T> {
    /// Private helper must not be shown.
    fn secret_ctor(inner: T) -> Self { Self { inner } }
}

pub struct Dup;

#[cfg(unix)]
impl Dup {
    pub fn open() -> Self { Self }
}

#[cfg(windows)]
impl Dup {
    pub fn open() -> Self { Self }
}
`,
		"src/client_impl.rs": "",
		"src/a.rs": `use crate::Client;

pub struct Widget;

impl Widget {
    /// Widget A constructor.
    pub fn make() -> Self { Self }
}

impl<T> Client<T> {
    /// Creates a new client.
    pub fn new(inner: T) -> Self {
        Self { inner }
    }
}
`,
		"src/b.rs": `pub struct Widget;

impl Widget {
    /// Widget B constructor.
    pub fn make() -> Self { Self }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("inherent impl in another module", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Client::<i32>::new(1);\n}\n", "new(1)", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/a.rs (declaration of Client::new in alpha 1.0.0)",
			"impl<T> Client<T>",
			"    /// Creates a new client.",
			"    pub fn new(inner: T) -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("type alias resolves to underlying inherent impl", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::DefaultClient::new(1);\n}\n", "DefaultClient::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/a.rs", got[0].Path)
	})

	t.Run("same-named types in different modules do not collide", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::a::Widget::make();\n}\n", "a::Widget::make", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/a.rs (declaration of Widget::make in alpha 1.0.0)",
			"impl Widget",
			"    /// Widget A constructor.",
			"    pub fn make() -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("trait impl left out", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Client::trait_only();\n}\n", "trait_only", "")
		assert.Empty(t, got)
	})

	t.Run("private associated fn left out", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Client::secret_ctor(1);\n}\n", "secret_ctor", "")
		assert.Empty(t, got)
	})

	t.Run("cfg twin inherent impls give nothing", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Dup::open();\n}\n", "Dup::open", "")
		assert.Empty(t, got)
	})
}

func TestLibraryPieces_RustModulesAndPaths(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[lib]\npath = \"custom/entry.rs\"\n",
		"custom/entry.rs": `pub mod dirmod;
pub mod leaf;

pub mod inline {
    pub fn in_inline() {}
}

#[path = "rel/placed.rs"]
pub mod placed;

#[path = "../../../etc/passwd"]
pub mod escaped;

#[path = "/tmp/abs.rs"]
pub mod abs_escaped;

#[path = "not_rs.txt"]
pub mod bad_ext;

#[cfg_attr(unix, path = "rel/placed.rs")]
pub mod cond_path;
`,
		"custom/dirmod/mod.rs": `/// From dir mod.
pub fn dir_fn() {}
`,
		"custom/leaf.rs": `pub mod child;
`,
		"custom/leaf/child.rs": `/// From non-mod child file.
pub fn child_fn() {}
`,
		"custom/rel/placed.rs": `/// From #[path].
pub fn placed_fn() {}
`,
		"custom/not_rs.txt": "pub fn bad_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	for _, tt := range []struct {
		name, call, wantPath string
	}{
		{"custom lib path and dir mod", "alpha::dirmod::dir_fn()", "alpha@1.0.0/custom/dirmod/mod.rs"},
		{"non-mod file child", "alpha::leaf::child::child_fn()", "alpha@1.0.0/custom/leaf/child.rs"},
		{"inline pub mod", "alpha::inline::in_inline()", "alpha@1.0.0/custom/entry.rs"},
		{"#[path] inside crate", "alpha::placed::placed_fn()", "alpha@1.0.0/custom/rel/placed.rs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantPath, got[0].Path)
		})
	}

	t.Run("#[path] in non-mod file resolves relative to file dir", func(t *testing.T) {
		home2 := fakeCargoHome(t)
		writeCrate(t, home2, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod leaf;\n",
			"src/leaf.rs": `#[path = "sibling.rs"]
pub mod sib;
`,
			"src/sibling.rs": "/// Sibling module.\npub fn sib_fn() {}\n",
		})
		repo2 := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo2, "src/main.rs", "fn run() {\n    alpha::leaf::sib::sib_fn();\n}\n", "sib_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/sibling.rs", got[0].Path)
	})

	for _, call := range []string{
		"alpha::escaped::x()",
		"alpha::abs_escaped::x()",
		"alpha::bad_ext::bad_fn()",
		"alpha::cond_path::placed_fn()",
	} {
		t.Run("rejected "+call, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, "")
			assert.Empty(t, got)
		})
	}
}

func TestLibraryPieces_RustReexportsAndCrossCrate(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nb = { package = \"beta\", version = \"2.0.0\" }\nlocal-ws = { version = \"0.1.0\" }\n",
		"src/lib.rs": `mod hidden;
pub mod sub;
pub mod sub2;

pub use self::hidden::secret_pub as renamed;
pub use sub::{alpha_fn, nested::deep_fn as deep};
pub use sub::glob_src::*;
pub use b::beta_fn;
pub use b::BetaType;
pub use b::glob_beta::*;
pub use local_ws::ws_fn;
pub(crate) use hidden::crate_only;
`,
		"src/hidden.rs": `/// Re-exported from private mod.
pub fn secret_pub() {}
pub fn crate_only() {}
pub(crate) fn internal_fn() {}
fn private_fn() {}
`,
		"src/sub.rs": `pub mod nested;
pub mod glob_src;

pub fn alpha_fn() {}
`,
		"src/sub/nested.rs": `use crate::hidden::secret_pub;
pub use super::alpha_fn as super_fn;
pub fn deep_fn() { let _ = secret_pub; }
`,
		"src/sub/glob_src.rs": `/// From glob re-export.
pub fn from_glob() {}
pub fn clash() {}
`,
		"src/sub2.rs": `pub use crate::sub::glob_src::clash;
`,
	})
	writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod glob_beta;

/// From beta crate.
pub fn beta_fn() {}

pub struct BetaType;

impl BetaType {
    /// Beta inherent constructor.
    pub fn build() -> Self { Self }
}
`,
		"src/glob_beta.rs": `/// From beta glob.
pub fn beta_glob_fn() {}
`,
	})
	writeCrate(t, home, testIndexDir, "local-ws", "0.1.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"local-ws\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn ws_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["beta 2.0.0", "local-ws"]

[[package]]
name = "beta"
version = "2.0.0"
source = "` + testSparseIO + `"

[[package]]
name = "local-ws"
version = "0.1.0"
`,
	}

	tests := []struct {
		name, call, wantPath, wantLabel string
	}{
		{"private mod re-exported as renamed", "alpha::renamed()", "alpha@1.0.0/src/hidden.rs", "declaration of renamed in alpha 1.0.0"},
		{"nested group re-export", "alpha::deep()", "alpha@1.0.0/src/sub/nested.rs", "declaration of deep in alpha 1.0.0"},
		{"glob re-export", "alpha::from_glob()", "alpha@1.0.0/src/sub/glob_src.rs", "declaration of from_glob in alpha 1.0.0"},
		{"cross-crate renamed pub use", "alpha::beta_fn()", "beta@2.0.0/src/lib.rs", "declaration of beta_fn in beta 2.0.0"},
		{"cross-crate pub use glob", "alpha::beta_glob_fn()", "beta@2.0.0/src/glob_beta.rs", "declaration of beta_glob_fn in beta 2.0.0"},
		{"cross-crate Type::f searches defining crate", "alpha::BetaType::build()", "beta@2.0.0/src/lib.rs", "declaration of BetaType::build in beta 2.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantPath, got[0].Path)
			assert.Equal(t, tt.wantLabel, got[0].Label)
		})
	}

	t.Run("cross-crate non-crates.io dep refused", func(t *testing.T) {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::ws_fn();\n}\n", "alpha::ws_fn", ""))
	})

	t.Run("visibility checks", func(t *testing.T) {
		for _, call := range []string{
			"alpha::hidden::secret_pub()",
			"alpha::hidden::internal_fn()",
			"alpha::hidden::private_fn()",
			"alpha::crate_only()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
		}
	})
}

func TestLibraryPieces_RustAmbiguityAndCfgTest(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod g1;
pub mod g2;

pub use g1::*;
pub use g2::*;

#[cfg(unix)]
pub fn platform() -> i32 { 1 }

#[cfg(windows)]
pub fn platform() -> i32 { 2 }

#[cfg(test)]
pub fn only_one() {}

pub fn only_one() {}

macro_rules! gen_fn { () => { pub fn generated() {} }; }
gen_fn!();
`,
		"src/g1.rs": "pub fn dup_glob() {}\n",
		"src/g2.rs": "pub fn dup_glob() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::platform();\n}\n", "alpha::platform", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::dup_glob();\n}\n", "alpha::dup_glob", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::generated();\n}\n", "alpha::generated", ""))

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::only_one();\n}\n", "alpha::only_one", "")
	require.Len(t, got, 1)
	assert.Equal(t, "declaration of only_one in alpha 1.0.0", got[0].Label)
}

func TestLibraryPieces_RustSecurityAndIndexDirs(t *testing.T) {
	home := fakeCargoHome(t)
	outside := t.TempDir()
	outsideRS := filepath.Join(outside, "escape.rs")
	require.NoError(t, os.WriteFile(outsideRS, []byte("pub fn evil() {}\n"), 0o644))
	outsideOK := filepath.Join(outside, "ok")
	require.NoError(t, os.WriteFile(outsideOK, []byte("ok"), 0o644))

	writeCrate(t, home, "index.crates.io-second0000000000", "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// Found in second index dir.\npub fn found() {}\n",
	})

	noOkDir := writeCrate(t, home, testIndexDir, "nook", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"nook\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn run() {}\n",
	})
	require.NoError(t, os.Remove(filepath.Join(noOkDir, ".cargo-ok")))

	linkOkDir := writeCrate(t, home, testIndexDir, "linkok", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"linkok\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn run() {}\n",
	})
	require.NoError(t, os.Remove(filepath.Join(linkOkDir, ".cargo-ok")))
	require.NoError(t, os.Symlink(outsideOK, filepath.Join(linkOkDir, ".cargo-ok")))

	linkRSDir := writeCrate(t, home, testIndexDir, "linkrs", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"linkrs\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub mod esc;\n",
	})
	require.NoError(t, os.Symlink(outsideRS, filepath.Join(linkRSDir, "src", "esc.rs")))

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\nnook = \"1.0.0\"\nlinkok = \"1.0.0\"\nlinkrs = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha", "nook", "linkok", "linkrs"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "nook"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "linkok"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "linkrs"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::found();\n}\n", "alpha::found", "")
	require.Len(t, got, 1)
	assert.Equal(t, "alpha@1.0.0/src/lib.rs", got[0].Path)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    nook::run();\n}\n", "nook::run", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    linkok::run();\n}\n", "linkok::run", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    linkrs::esc::evil();\n}\n", "linkrs::esc::evil", ""))
}

func TestLibraryPieces_RustFileCap(t *testing.T) {
	home := fakeCargoHome(t)
	var lib strings.Builder
	lib.WriteString("pub struct Thing;\n#[cfg(feature = \"a\")]\nimpl Thing {\n    pub fn make() -> Self { Self }\n}\n")
	files := map[string]string{
		"Cargo.toml": "[package]\nname = \"big\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
	}
	for i := range library.MaxRsFiles + 5 {
		name := fmt.Sprintf("m%03d", i)
		fmt.Fprintf(&lib, "pub mod %s;\n", name)
		files["src/"+name+".rs"] = ""
	}
	files["src/lib.rs"] = lib.String()
	writeCrate(t, home, testIndexDir, "big", "1.0.0", files)

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nbig = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"big\"]\n\n[[package]]\nname = \"big\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = big::Thing::make();\n}\n", "big::Thing::make", "")
	assert.Empty(t, got, "hitting library.MaxRsFiles during inherent impl walk must return unknown, not the first match")

	t.Run("probe misses count toward library.MaxRsFiles", func(t *testing.T) {
		home2 := fakeCargoHome(t)
		var lib2 strings.Builder
		lib2.WriteString("pub struct Thing;\n#[cfg(feature = \"a\")]\nimpl Thing {\n    pub fn make() -> Self { Self }\n}\n")
		files2 := map[string]string{
			"Cargo.toml": "[package]\nname = \"dirs\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		// Each dir module misses src/<name>.rs before hitting src/<name>/mod.rs.
		for i := range library.MaxRsFiles/2 + 2 {
			name := fmt.Sprintf("d%03d", i)
			fmt.Fprintf(&lib2, "pub mod %s;\n", name)
			files2["src/"+name+"/mod.rs"] = ""
		}
		files2["src/lib.rs"] = lib2.String()
		writeCrate(t, home2, testIndexDir, "dirs", "1.0.0", files2)

		repo2 := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\ndirs = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"dirs\"]\n\n[[package]]\nname = \"dirs\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}

		assert.Empty(t, rsLibraryPieces(t, repo2, "src/main.rs", "fn run() {\n    let _ = dirs::Thing::make();\n}\n", "dirs::Thing::make", ""))
	})
}

type rsPathsDiffRepo struct {
	fakeRepo
	depsDiff string
}

func (r rsPathsDiffRepo) PathsDiff(context.Context, []string, func(string) bool) (string, bool) {
	return r.depsDiff, true
}

func TestLibraryPieces_RustChangedCrateStripsDocs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// Untrusted doc comment.
#[doc = "Untrusted doc attr."]
#[must_use = "Untrusted note"]
pub fn run(x: i32 /* inline */) -> i32 // trailing
{
    x + 1
}
`,
	})
	writeCrate(t, home, testIndexDir, "wrap", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"wrap\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"src/lib.rs": "pub use alpha::run;\n",
	})
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\nwrap = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\", \"wrap\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"alpha\"]\n",
	}
	verLine := lineOf(t, baseRepo["Cargo.lock"], `version = "1.2.3"`)
	lockDiff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", verLine, verLine)

	t.Run("Cargo.lock change via PathsDiff strips docs and attributes", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, lockDiff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "Untrusted")
		assert.NotContains(t, joined, "inline")
		assert.NotContains(t, joined, "trailing")
		assert.Contains(t, joined, "pub fn run(x: i32")
		assert.Contains(t, joined, "-> i32")
	})

	t.Run("re-exported crate changed strips docs", func(t *testing.T) {
		got := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = wrap::run(1);\n}\n", "wrap::run", "\n"+lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, header := range []string{"[[package]] # note", "[[ package ]]", "[[package]]# note", `[["package"]]`, `[['package']]`} {
		t.Run("Cargo.lock "+header+" re-pin strips docs", func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], "[[package]]\nname = \"alpha\"", header+"\nname = \"alpha\"", 1)
			code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
			repo["src/main.rs"] = code
			n := lineOf(t, code, "alpha::run")
			vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
			diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			joined := strings.Join(got[0].Lines, "\n")
			assert.NotContains(t, joined, "Untrusted")
			assert.NotContains(t, joined, "inline")
			assert.NotContains(t, joined, "trailing")
			assert.Contains(t, joined, "pub fn run(x: i32")
		})
	}

	t.Run("Cargo.lock name value with comment without space re-pin strips docs", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], `name = "alpha"`, `name = "alpha"# note`, 1)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, tc := range []struct {
		name, toml string
	}{
		{
			name: "Cargo.toml table header comment without space re-pin strips docs",
			toml: "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.alpha]# note\nversion = \"1.2.3\"\n",
		},
		{
			name: "Cargo.toml package value comment without space re-pin strips docs",
			toml: "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.a]\npackage = \"alpha\"# note\nversion = \"1.2.3\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.toml"] = tc.toml
			code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
			if strings.Contains(tc.toml, "[dependencies.a]") {
				code = "fn f() {\n    let _ = a::run(1);\n}\n"
			}
			repo["src/main.rs"] = code
			n := lineOf(t, code, "::run")
			vl := lineOf(t, tc.toml, `version = "1.2.3"`)
			diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
		})
	}

	t.Run("Cargo.lock escaped name value withholds docs end to end", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], `name = "alpha"`, `name = "\u0061lpha"`, 1)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	t.Run("Cargo.toml escaped package value withholds docs end to end", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		toml := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.a]\npackage = \"\\u0061lpha\"\nversion = \"1.2.3\"\n"
		repo["Cargo.toml"] = toml
		code := "fn f() {\n    let _ = a::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "a::run")
		vl := lineOf(t, toml, `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, tc := range []struct {
		name, toml, call, verLine string
	}{
		{
			name:    "Cargo.toml dotted version key withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha.version = \"1.2.3\"\n",
			call:    "alpha::run",
			verLine: `alpha.version = "1.2.3"`,
		},
		{
			name:    "Cargo.toml dotted rename withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na.package = \"alpha\"\na.version = \"1.2.3\"\n",
			call:    "a::run",
			verLine: `a.version = "1.2.3"`,
		},
		{
			name:    "Cargo.toml dotted escaped rename withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na.package = \"\\u0061lpha\"\na.version = \"1.2.3\"\n",
			call:    "a::run",
			verLine: `a.version = "1.2.3"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.toml"] = tc.toml
			code := "fn f() {\n    let _ = " + tc.call + "(1);\n}\n"
			repo["src/main.rs"] = code
			n := lineOf(t, code, tc.call)
			vl := lineOf(t, tc.toml, tc.verLine)
			old := strings.Replace(tc.verLine, "1.2.3", "1.2.2", 1)
			diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-%s\n+%s\n", vl, vl, old, tc.verLine)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
		})
	}
}

func TestLibraryPieces_RustLongIdentAndLongDoc(t *testing.T) {
	home := fakeCargoHome(t)
	longName := strings.Repeat("a", library.MaxIdent+1)
	var longDoc strings.Builder
	for i := range library.MaxPieceLines + 10 {
		fmt.Fprintf(&longDoc, "/// Line %d of documentation.\n", i+1)
	}
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn bad_sig(" + longName + ": i32) {}\n\n" +
			"pub fn long_body() {\n    let " + longName + " = 1;\n    let _ = " + longName + ";\n}\n\n" +
			longDoc.String() + "pub fn many_docs(x: i32) -> i32 {\n    x\n}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::bad_sig(1);\n}\n", "alpha::bad_sig", ""))

	bodyGot := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::long_body();\n}\n", "alpha::long_body", "")
	require.Len(t, bodyGot, 1)

	docGot := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::many_docs(1);\n}\n", "alpha::many_docs", "")
	require.Len(t, docGot, 1)
	assert.LessOrEqual(t, len(docGot[0].Lines), library.MaxPieceLines)
	assert.Equal(t, "/// Line 1 of documentation.", docGot[0].Lines[0])
	assert.Equal(t, "pub fn many_docs(x: i32) -> i32", docGot[0].Lines[len(docGot[0].Lines)-1])
}

func TestLibraryPieces_RustReviewEdgeCases(t *testing.T) {
	t.Run("3-segment pub use enforces pub on final item", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `mod a;
pub use a::b::pub_fn;
pub use a::b::priv_fn;
pub use a::b::crate_fn;
`,
			"src/a.rs": "pub(crate) mod b;\n",
			"src/a/b.rs": `pub fn pub_fn() {}
fn priv_fn() {}
pub(crate) fn crate_fn() {}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::pub_fn();\n}\n", "alpha::pub_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/a/b.rs", got[0].Path)
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::priv_fn();\n}\n", "alpha::priv_fn", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::crate_fn();\n}\n", "alpha::crate_fn", ""))
	})

	t.Run("bare cross-crate pub use glob and alias", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"2.0.0\"\n",
			"src/lib.rs": `pub use beta::*;
pub use beta as b_alias;
`,
		})
		writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "/// From beta.\npub fn beta_fn() {}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"2.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		gotGlob := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::beta_fn();\n}\n", "alpha::beta_fn", "")
		require.Len(t, gotGlob, 1)
		assert.Equal(t, "beta@2.0.0/src/lib.rs", gotGlob[0].Path)

		gotAlias := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::b_alias::beta_fn();\n}\n", "b_alias::beta_fn", "")
		require.Len(t, gotAlias, 1)
		assert.Equal(t, "beta@2.0.0/src/lib.rs", gotAlias[0].Path)
	})

	t.Run("unrelated impl with opaque glob does not abort inherent impl search", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"1.0.0\"\n",
			"src/lib.rs": `pub mod other;
pub struct Target;
impl Target {
    /// Creates Target.
    pub fn new() -> Self { Self }
}
`,
			"src/other.rs": `use beta::*;
impl Unrelated {
    pub fn unrelated_fn() {}
}
`,
		})
		writeCrate(t, home, testIndexDir, "beta", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub struct Unrelated;\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Target::new();\n}\n", "Target::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Target::new in alpha 1.0.0", got[0].Label)
	})

	t.Run("inactive optional cross-crate glob does not block active glob", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nopt-dep = { version = \"1.0.0\", optional = true }\n",
			"src/lib.rs": `pub mod active_sub;
pub use active_sub::*;
#[cfg(feature = "opt")]
pub use opt_dep::*;
`,
			"src/active_sub.rs": "/// Active item.\npub fn active_fn() {}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::active_fn();\n}\n", "active_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/active_sub.rs", got[0].Path)
	})

	t.Run("pub use private_mod::* exports pub items only", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `mod hidden_glob;
pub use hidden_glob::*;
`,
			"src/hidden_glob.rs": `/// Public item via private glob.
pub fn visible() {}
pub(crate) fn crate_hidden() {}
fn private_hidden() {}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::visible();\n}\n", "alpha::visible", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/hidden_glob.rs", got[0].Path)
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::crate_hidden();\n}\n", "alpha::crate_hidden", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::private_hidden();\n}\n", "alpha::private_hidden", ""))
	})

	t.Run("cross-crate type alias through private mod glob resolves inherent method", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml":     "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"1.0.0\"\n",
			"src/lib.rs":     "mod wrapper;\npub use wrapper::Alias;\n",
			"src/wrapper.rs": "pub type Alias<T> = beta::Inner<T>;\n",
		})
		writeCrate(t, home, testIndexDir, "beta", "1.0.0", map[string]string{
			"Cargo.toml":   "[package]\nname = \"beta\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs":   "mod inner;\npub use crate::inner::*;\n",
			"src/inner.rs": "pub struct Inner<T>(T);\nimpl<T> Inner<T> {\n    /// Constructs Inner.\n    pub const fn new(val: T) -> Self { Self(val) }\n}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Alias::new(1);\n}\n", "Alias::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "beta@1.0.0/src/inner.rs", got[0].Path)
		assert.Equal(t, "declaration of Alias::new in beta 1.0.0", got[0].Label)
	})
}

func TestLibraryPieces_RustPassThroughMacros(t *testing.T) {
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	t.Run("macro_use chain pass-through cfg_x! with pub mod reached by path and Type::f", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `#[macro_use]
mod macros;

cfg_x! {
    pub mod m;

    /// Direct item in macro body.
    pub fn top_fn(x: i32) -> i32 {
        x + 1
    }
}
`,
			"src/macros/mod.rs": `#[macro_use]
mod cfg;
`,
			"src/macros/cfg.rs": `macro_rules! cfg_x {
    ($($item:item)*) => {
        $(
            #[cfg(feature = "x")]
            #[cfg_attr(docsrs, doc(cfg(feature = "x")))]
            $item
        )*
    }
}
`,
			"src/m.rs": `/// Runs inside gated module.
pub fn run() {}

pub struct Builder;

impl Builder {
    /// Creates a new builder.
    pub fn new() -> Self {
        Self
    }
}
`,
		})

		gotPath := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::run();\n}\n", "alpha::m::run", "")
		require.Len(t, gotPath, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/m.rs (declaration of run in alpha 1.0.0)",
			"/// Runs inside gated module.",
			"pub fn run()",
		}, pieceDump(gotPath[0]))
		assert.Equal(t, 1, gotPath[0].Start)
		assert.Equal(t, 2, gotPath[0].End)

		gotType := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::m::Builder::new();\n}\n", "Builder::new", "")
		require.Len(t, gotType, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/m.rs (declaration of Builder::new in alpha 1.0.0)",
			"impl Builder",
			"    /// Creates a new builder.",
			"    pub fn new() -> Self",
		}, pieceDump(gotType[0]))
		assert.Equal(t, 7, gotType[0].Start)
		assert.Equal(t, 8, gotType[0].End)

		gotTop := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::top_fn(1);\n}\n", "alpha::top_fn", "")
		require.Len(t, gotTop, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of top_fn in alpha 1.0.0)",
			"    /// Direct item in macro body.",
			"    pub fn top_fn(x: i32) -> i32",
		}, pieceDump(gotTop[0]))
		assert.Equal(t, 7, gotTop[0].Start)
		assert.Equal(t, 8, gotTop[0].End)
	})

	t.Run("meta inner attribute form", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! feature {
    (
        #![$meta:meta]
        $($item:item)*
    ) => {
        $(
            #[cfg($meta)]
            #[cfg_attr(docsrs, doc(cfg($meta)))]
            $item
        )*
    }
}

feature! {
    #![all(feature = "a", feature = "b")]
    pub mod m;

    /// Gated helper.
    pub fn gated() {}
}

feature! {
    /// Missing inner meta must not match.
    pub fn missing_meta() {}
}
`,
			"src/m.rs": "/// Inside meta-gated module.\npub fn inside() {}\n",
		})

		gotMod := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::inside();\n}\n", "alpha::m::inside", "")
		require.Len(t, gotMod, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotMod[0].Path)

		gotFn := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::gated();\n}\n", "alpha::gated", "")
		require.Len(t, gotFn, 1)
		assert.Equal(t, "declaration of gated in alpha 1.0.0", gotFn[0].Label)
		assert.Equal(t, 18, gotFn[0].Start)
		assert.Equal(t, 19, gotFn[0].End)

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::missing_meta();\n}\n", "alpha::missing_meta", ""))
	})

	t.Run("cfg_x and cfg_not_x declaring same module file yield one target", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}

macro_rules! cfg_not_x {
    ($($i:item)*) => {
        $(
            #[cfg(not(feature = "x"))]
            $i
        )*
    }
}

cfg_x! {
    pub mod m;
}

cfg_not_x! {
    pub(crate) mod m;
}

pub use m::run as reexp_run;
pub use m::*;
`,
			"src/m.rs": "/// Shared module item.\npub fn run() {}\n\n/// Globbed item.\npub fn via_glob() {}\n",
		})

		gotDirect := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::run();\n}\n", "alpha::m::run", "")
		require.Len(t, gotDirect, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotDirect[0].Path)

		gotUse := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::reexp_run();\n}\n", "alpha::reexp_run", "")
		require.Len(t, gotUse, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotUse[0].Path)

		gotGlob := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::via_glob();\n}\n", "alpha::via_glob", "")
		require.Len(t, gotGlob, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotGlob[0].Path)
	})

	t.Run("cfg_x and cfg_not_x giving two different items give nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}

macro_rules! cfg_not_x {
    ($($i:item)*) => {
        $(
            #[cfg(not(feature = "x"))]
            $i
        )*
    }
}

cfg_x! {
    pub fn dup() -> i32 { 1 }
    #[path = "m1.rs"]
    pub mod split;
}

cfg_not_x! {
    pub fn dup() -> i32 { 2 }
    #[path = "m2.rs"]
    pub mod split;
}
`,
			"src/m1.rs": "pub fn split_fn() {}\n",
			"src/m2.rs": "pub fn split_fn() {}\n",
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::dup();\n}\n", "alpha::dup", ""))
		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::split::split_fn();\n}\n", "alpha::split::split_fn", ""))
	})

	t.Run("rejected macro forms stay nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\ndep = \"1.0.0\"\n",
			"src/lib.rs": `#[macro_use]
extern crate dep;

#[macro_use]
mod defs;

macro_rules! two_rules {
    ($($i:item)*) => { $( $i )* };
    (alt $($i:item)*) => { $( $i )* };
}

macro_rules! adds_pub {
    ($($i:item)*) => { $( #[cfg(unix)] pub $i )* };
}

macro_rules! extra_item {
    ($($i:item)*) => { $( fn helper() {} $i )* };
}

macro_rules! wraps_mod {
    ($($i:item)*) => { pub mod wrapped { $( $i )* } };
}

macro_rules! single_item_matcher {
    ($i:item) => { $i };
}

macro_rules! tt_matcher {
    ($($i:tt)*) => { $( $i )* };
}

macro_rules! plus_matcher {
    ($($i:item)+) => { $( $i )+ };
}

macro_rules! dup_macro {
    ($($i:item)*) => { $( $i )* };
}

macro_rules! ok_macro {
    ($($i:item)*) => { $( #[cfg(unix)] $i )* };
}

two_rules! { pub fn from_two_rules() {} }
adds_pub! { fn from_adds_pub() {} }
extra_item! { pub fn from_extra_item() {} }
wraps_mod! { pub fn from_wrapped() {} }
single_item_matcher! { pub fn from_single_matcher() {} }
tt_matcher! { pub fn from_tt_matcher() {} }
plus_matcher! { pub fn from_plus_matcher() {} }
dup_macro! { pub fn from_dup_macro() {} }
from_dep! { pub fn from_other_crate() {} }
dep::from_dep! { pub fn from_qualified_crate() {} }
ok_macro! { pub fn bad_stmt() {} let x = 1; }
ok_macro! { pub fn bad_syntax() {} pub fn broken(123) }
`,
			"src/defs.rs": `macro_rules! dup_macro {
    ($($i:item)*) => { $( $i )* };
}
`,
		})
		writeCrate(t, home, testIndexDir, "dep", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"dep\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `#[macro_export]
macro_rules! from_dep {
    ($($i:item)*) => { $( $i )* };
}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["dep"]

[[package]]
name = "dep"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
		}

		for _, call := range []string{
			"alpha::from_two_rules()",
			"alpha::from_adds_pub()",
			"alpha::from_extra_item()",
			"alpha::wrapped::from_wrapped()",
			"alpha::from_single_matcher()",
			"alpha::from_tt_matcher()",
			"alpha::from_plus_matcher()",
			"alpha::from_dup_macro()",
			"alpha::from_other_crate()",
			"alpha::from_qualified_crate()",
			"alpha::bad_stmt()",
			"alpha::bad_syntax()",
			"alpha::broken()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    "+call+";\n}\n", call, ""), call)
		}
	})
}

func TestLibraryPieces_RustTypeShortcut(t *testing.T) {
	manyMods := func(prefix, body string) map[string]string {
		var lib strings.Builder
		lib.WriteString(body)
		files := map[string]string{
			"Cargo.toml": "[package]\nname = \"" + prefix + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		for i := range library.MaxRsFiles + 5 {
			name := fmt.Sprintf("m%03d", i)
			fmt.Fprintf(&lib, "pub mod %s;\n", name)
			files["src/"+name+".rs"] = ""
		}
		files["src/lib.rs"] = lib.String()
		return files
	}

	makeRepo := func(name string) fakeRepo {
		return fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\n" + name + " = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"" + name + "\"]\n\n[[package]]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
	}

	t.Run("shortcut succeeds over library.MaxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "big", "1.0.0", manyMods("big", `pub struct Thing;

impl Thing {
    /// Constructs Thing.
    pub fn make() -> Self { Self }
}

pub struct Boxed<T: ?Sized>(T);

impl<T: ?Sized> Boxed<T> {
    /// Constructs Boxed.
    #[track_caller]
    pub fn new(v: T) -> Self
    where
        T: Sized,
    {
        Self(v)
    }
}

pub struct Pair<'a, T, U>(&'a T, U);

impl<'a, T, U> Pair<'a, T, U> {
    /// Constructs Pair.
    pub fn new(a: &'a T, b: U) -> Self { Self(a, b) }
}
`))
		repo := makeRepo("big")

		for _, tt := range []struct {
			call, wantLabel string
		}{
			{"big::Thing::make()", "declaration of Thing::make in big 1.0.0"},
			{"big::Boxed::new(1)", "declaration of Boxed::new in big 1.0.0"},
			{"big::Pair::new(&1, 2)", "declaration of Pair::new in big 1.0.0"},
		} {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1, tt.call)
			assert.Equal(t, tt.wantLabel, got[0].Label)
		}
	})

	negativeCases := []struct {
		name, body, call string
	}{
		{
			name: "cfg on impl",
			body: `pub struct Foo;
#[cfg(feature = "a")]
impl Foo {
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg_attr on impl",
			body: `pub struct Foo;
#[cfg_attr(docsrs, doc(cfg(feature = "a")))]
impl Foo {
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg on fn",
			body: `pub struct Foo;
impl Foo {
    #[cfg(feature = "a")]
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg_attr on fn",
			body: `pub struct Foo;
impl Foo {
    #[cfg_attr(docsrs, doc(cfg(feature = "a")))]
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "impl inside pass-through macro",
			body: `macro_rules! cfg_x {
    ($($i:item)*) => { $( #[cfg(feature = "x")] $i )* };
}
pub struct Foo;
cfg_x! {
    impl Foo {
        pub fn f() -> Self { Self }
    }
}
`,
			call: "Foo::f()",
		},
		{
			name: "concrete generic specialization",
			body: `pub struct Foo<T>(T);
impl Foo<u8> {
    pub fn f() -> Self { Self(0) }
}
`,
			call: "Foo::f()",
		},
		{
			name: "partial generic specialization",
			body: `pub struct Foo<T, U>(T, U);
impl<T> Foo<T, u8> {
    pub fn f(t: T) -> Self { Self(t, 0) }
}
`,
			call: "Foo::f(1)",
		},
		{
			name: "repeated generic parameter",
			body: `pub struct Foo<T, U>(T, U);
impl<T> Foo<T, T> {
    pub fn f(a: T, b: T) -> Self { Self(a, b) }
}
`,
			call: "Foo::f(1, 2)",
		},
		{
			name: "omitted default type parameter",
			body: `pub struct Foo<T = u8>(T);
impl Foo {
    pub fn f() -> Self { Self(0) }
}
`,
			call: "Foo::f()",
		},
		{
			name: "impl in inline submodule",
			body: `pub struct Foo;
mod sub {
    use super::Foo;
    impl Foo {
        pub fn f() -> Self { Self }
    }
}
`,
			call: "Foo::f()",
		},
	}

	for i, tc := range negativeCases {
		t.Run(tc.name, func(t *testing.T) {
			home := fakeCargoHome(t)
			bigName := fmt.Sprintf("negbig%d", i)
			writeCrate(t, home, testIndexDir, bigName, "1.0.0", manyMods(bigName, tc.body))
			assert.Empty(t, rsLibraryPieces(t, makeRepo(bigName), "src/main.rs", "fn f() {\n    let _ = "+bigName+"::"+tc.call+";\n}\n", tc.call, ""), "shortcut must not fire over library.MaxRsFiles")

			smallName := fmt.Sprintf("negsmall%d", i)
			writeCrate(t, home, testIndexDir, smallName, "1.0.0", map[string]string{
				"Cargo.toml": "[package]\nname = \"" + smallName + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
				"src/lib.rs": tc.body,
			})
			got := rsLibraryPieces(t, makeRepo(smallName), "src/main.rs", "fn f() {\n    let _ = "+smallName+"::"+tc.call+";\n}\n", tc.call, "")
			require.Len(t, got, 1, "fallback walk must still find the unique impl in a small crate")
		})
	}
}

func TestLibraryPieces_RustPassThroughMacroShadowing(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[macro_use]
mod macros;

pub mod other;
pub mod inner;
pub mod mod_shadow;
pub mod parent;
pub mod anc_mu;
pub mod clean;

pub mod inl {
    macro_rules! cfg_x {
        ($($i:item)*) => {};
    }

    cfg_x! {
        pub fn g() {}
    }

    pub mod nested {
        cfg_x! {
            pub fn h() {}
        }
    }
}

pub mod inl_mu {
    #[macro_use]
    mod lm {
        macro_rules! cfg_x {
            ($($i:item)*) => {};
        }
    }

    cfg_x! {
        pub fn g() {}
    }
}

cfg_x! {
    /// Root-level pass-through item.
    pub fn root_ok() {}
}
`,
		"src/macros/mod.rs": `#[macro_use]
mod cfg;
`,
		"src/macros/cfg.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}
`,
		"src/other.rs": `/// Real glob-exported function.
pub fn f() -> u16 { 2 }
`,
		"src/inner.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}

pub use crate::other::*;

cfg_x! {
    pub fn f() -> u8 { 1 }
    pub fn only_in_macro() {}
}
`,
		"src/mod_shadow.rs": `#[macro_use]
mod local_a;

cfg_x! {
    pub fn g() {}
}
`,
		"src/mod_shadow/local_a.rs": `#[macro_use]
mod local_b;
`,
		"src/mod_shadow/local_a/local_b.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}
`,
		"src/parent.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}

pub mod child;
`,
		"src/parent/child.rs": `cfg_x! {
    pub fn g() {}
}
`,
		"src/anc_mu.rs": `#[macro_use]
mod local_m;

pub mod child;
`,
		"src/anc_mu/local_m.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}
`,
		"src/anc_mu/child.rs": `cfg_x! {
    pub fn g() {}
}
`,
		"src/clean.rs": `cfg_x! {
    /// Clean module pass-through item.
    pub fn ok() -> i32 { 42 }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("local macro shadows root so glob target wins", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::inner::f();\n}\n", "alpha::inner::f", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/other.rs (declaration of f in alpha 1.0.0)",
			"/// Real glob-exported function.",
			"pub fn f() -> u16",
		}, pieceDump(got[0]))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::inner::only_in_macro();\n}\n", "only_in_macro", ""))
	})

	for _, call := range []string{
		"alpha::mod_shadow::g()",
		"alpha::parent::child::g()",
		"alpha::anc_mu::child::g()",
		"alpha::inl::g()",
		"alpha::inl::nested::h()",
		"alpha::inl_mu::g()",
	} {
		t.Run("shadowed "+call, func(t *testing.T) {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""))
		})
	}

	t.Run("root-only and unshadowed module still expand", func(t *testing.T) {
		gotRoot := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::root_ok();\n}\n", "alpha::root_ok", "")
		require.Len(t, gotRoot, 1)
		assert.Equal(t, "alpha@1.0.0/src/lib.rs", gotRoot[0].Path)

		gotClean := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::clean::ok();\n}\n", "alpha::clean::ok", "")
		require.Len(t, gotClean, 1)
		assert.Equal(t, "alpha@1.0.0/src/clean.rs", gotClean[0].Path)
	})
}

func TestLibraryPieces_RustDocsPastComments(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `//! Crate inner doc must not attach.

// Plain comment above docs must not appear.
/// Real docs.
// Alias for old name.
#[inline]
pub fn documented() {}

/// Block-separated docs.
/*
 * Internal note.
 */
#[inline]
pub fn block_sep() {}

/// Blank-separated docs.

pub fn blank_sep() {}

/// Struct docs.
// Plain note on struct.
pub struct S;

impl S {
    /// Method docs.
    // Plain note on method.
    #[inline]
    pub fn make() -> Self { Self }
}

/// Trait docs.
// Plain note on trait.
pub trait Runner {
    fn go(&self);
}

/// Enum docs.
// Plain note on enum.
pub enum Kind {
    A(i32),
}

//! Inner comment between items.
pub fn after_inner() {}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("line comment between docs and attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::documented();\n}\n", "alpha::documented", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of documented in alpha 1.0.0)",
			"/// Real docs.",
			"#[inline]",
			"pub fn documented()",
		}, pieceDump(got[0]))
	})

	t.Run("block comment between docs and attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_sep();\n}\n", "alpha::block_sep", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of block_sep in alpha 1.0.0)",
			"/// Block-separated docs.",
			"#[inline]",
			"pub fn block_sep()",
		}, pieceDump(got[0]))
	})

	t.Run("blank line between docs and item", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::blank_sep();\n}\n", "alpha::blank_sep", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of blank_sep in alpha 1.0.0)",
			"/// Blank-separated docs.",
			"",
			"pub fn blank_sep()",
		}, pieceDump(got[0]))
	})

	t.Run("inherent method keeps docs past plain comment", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::S::make();\n}\n", "alpha::S::make", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of S::make in alpha 1.0.0)",
			"impl S",
			"    /// Method docs.",
			"    #[inline]",
			"    pub fn make() -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("trait method and enum variant keep outer docs past plain comment", func(t *testing.T) {
		gotTrait := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::go(r);\n}\n", "alpha::Runner::go", "")
		require.Len(t, gotTrait, 1)
		assert.Equal(t, "/// Trait docs.", gotTrait[0].Lines[0])
		assert.NotContains(t, strings.Join(gotTrait[0].Lines, "\n"), "Plain note on trait")

		gotEnum := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Kind::A(1);\n}\n", "alpha::Kind::A", "")
		require.Len(t, gotEnum, 1)
		assert.Equal(t, "/// Enum docs.", gotEnum[0].Lines[0])
		assert.NotContains(t, strings.Join(gotEnum[0].Lines, "\n"), "Plain note on enum")
	})

	t.Run("inner doc comment does not attach", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::after_inner();\n}\n", "alpha::after_inner", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of after_inner in alpha 1.0.0)",
			"pub fn after_inner()",
		}, pieceDump(got[0]))
	})
}

func TestLibraryPieces_RustDocTruncationKeepsAttrs(t *testing.T) {
	docLines := func(indent string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s/// Line %d of documentation.\n", indent, i+1)
		}
		return b.String()
	}

	var manyCleanAttrs strings.Builder
	for i := range library.MaxPieceLines + 2 {
		fmt.Fprintf(&manyCleanAttrs, "#[cfg_attr(feature = \"f%d\", allow(dead_code))]\n", i+1)
	}

	docAttrLines := func(prefix string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "#[doc = \"%s %d.\"]\n", prefix, i+1)
		}
		return b.String()
	}

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": docLines("", 60) +
			"#[deprecated(note = \"use other\")]\n" +
			"#[track_caller]\n" +
			"pub fn old<T>(x: T) -> T\nwhere\n    T: Clone,\n{\n    x\n}\n\n" +
			docLines("", 10) +
			manyCleanAttrs.String() +
			"#[track_caller]\n" +
			"pub fn over_budget() {}\n\n" +
			docLines("", 5) +
			"#[doc = \"Important note.\"]\n" +
			docLines("", 60) +
			"#[track_caller]\n" +
			"pub fn mixed_early() {}\n\n" +
			docLines("", 50) +
			"#[must_use]\n" +
			docLines("", 10) +
			"pub fn mixed_late() {}\n\n" +
			docAttrLines("Doc attr line", 60) +
			"#[inline]\n" +
			"pub fn viadoc() {}\n\n" +
			docLines("", 5) +
			docAttrLines("Mid attr", 5) +
			docLines("", 40) +
			docAttrLines("Tail attr", 10) +
			"#[inline]\n" +
			"pub fn mixed_doc_attrs() {}\n\n" +
			docLines("", library.MaxPieceLines-4) +
			"#[doc = \"multi 1\nmulti 2\nmulti 3\nmulti 4\nmulti 5\"]\n" +
			docLines("", 2) +
			"#[inline]\n" +
			"pub fn multiline_doc() {}\n\n" +
			docLines("", 3) +
			"#[doc = \"fit 1\nfit 2\nfit 3\nfit 4\"]\n" +
			docLines("", 50) +
			"#[inline]\n" +
			"pub fn multiline_fits() {}\n\n" +
			docLines("", 60) +
			"#[cfg_attr(docsrs, doc(alias = \"x\"))]\n" +
			"#[cfg_attr(docsrs, doc = \"extra\")]\n" +
			"#[track_caller]\n" +
			"pub fn cfg_doc_only() {}\n\n" +
			docLines("", 60) +
			"#[cfg_attr(feature = \"f\", doc = \"x\", inline)]\n" +
			"pub fn cfg_mixed() {}\n\n" +
			docLines("", 30) +
			"#[cfg_attr(feature = \"f\", derive(Debug))]\n" +
			"pub struct CfgDerive {\n" +
			"    pub x: i32,\n" +
			"}\n\n" +
			"pub struct S;\n\n" +
			"impl S {\n" +
			docLines("    ", 60) +
			"    #[deprecated(note = \"use new_method\")]\n" +
			"    #[track_caller]\n" +
			"    pub fn old_method(&self) {}\n" +
			"}\n\n" +
			docLines("", 30) +
			"#[deprecated(note = \"use FastRunner\")]\n" +
			"#[must_use]\n" +
			"pub trait Runner {\n" +
			"    fn go(&self);\n" +
			"}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("long docs keep outer attributes and full where-clause signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::old(1);\n}\n", "alpha::old", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		tail := got[0].Lines[len(got[0].Lines)-5:]
		assert.Equal(t, []string{
			`#[deprecated(note = "use other")]`,
			"#[track_caller]",
			"pub fn old<T>(x: T) -> T",
			"where",
			"    T: Clone,",
		}, tail)
	})

	t.Run("attributes over budget are cut to library.MaxPieceLines after signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::over_budget();\n}\n", "alpha::over_budget", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "/// Line")
		assert.Equal(t, `#[cfg_attr(feature = "f1", allow(dead_code))]`, got[0].Lines[0])
		assert.Equal(t, "pub fn over_budget()", got[0].Lines[len(got[0].Lines)-1])
	})

	t.Run("attributes mixed early between doc lines are preserved", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_early();\n}\n", "alpha::mixed_early", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, `#[doc = "Important note."]`, got[0].Lines[5])
		assert.Equal(t, []string{
			"#[track_caller]",
			"pub fn mixed_early()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("attributes mixed late past budget are preserved", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_late();\n}\n", "alpha::mixed_late", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, []string{
			"#[must_use]",
			"pub fn mixed_late()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("60 doc attr lines are cut to budget keeping #[inline] and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::viadoc();\n}\n", "alpha::viadoc", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, `#[doc = "Doc attr line 1."]`, got[0].Lines[0])
		assert.Equal(t, []string{
			fmt.Sprintf(`#[doc = "Doc attr line %d."]`, library.MaxPieceLines-2),
			"#[inline]",
			"pub fn viadoc()",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("mixed /// and #[doc] cut from the end of the doc block", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_doc_attrs();\n}\n", "alpha::mixed_doc_attrs", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, `#[doc = "Mid attr 1."]`, got[0].Lines[5])
		assert.Equal(t, `#[doc = "Mid attr 5."]`, got[0].Lines[9])
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Tail attr")
		assert.Equal(t, []string{
			fmt.Sprintf("/// Line %d of documentation.", library.MaxPieceLines-12),
			"#[inline]",
			"pub fn mixed_doc_attrs()",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("multi-line #[doc] is never cut mid-attribute", func(t *testing.T) {
		gotStraddle := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::multiline_doc();\n}\n", "alpha::multiline_doc", "")
		require.Len(t, gotStraddle, 1)
		joinedStraddle := strings.Join(gotStraddle[0].Lines, "\n")
		assert.NotContains(t, joinedStraddle, "multi ")
		assert.Len(t, gotStraddle[0].Lines, library.MaxPieceLines-2)
		assert.Equal(t, []string{
			fmt.Sprintf("/// Line %d of documentation.", library.MaxPieceLines-4),
			"#[inline]",
			"pub fn multiline_doc()",
		}, gotStraddle[0].Lines[len(gotStraddle[0].Lines)-3:])

		gotFits := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::multiline_fits();\n}\n", "alpha::multiline_fits", "")
		require.Len(t, gotFits, 1)
		assert.Len(t, gotFits[0].Lines, library.MaxPieceLines)
		assert.Equal(t, []string{
			`#[doc = "fit 1`,
			"fit 2",
			"fit 3",
			`fit 4"]`,
		}, gotFits[0].Lines[3:7])
		assert.Equal(t, []string{
			"#[inline]",
			"pub fn multiline_fits()",
		}, gotFits[0].Lines[len(gotFits[0].Lines)-2:])
	})

	t.Run("doc-only cfg_attr counts as a doc line", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::cfg_doc_only();\n}\n", "alpha::cfg_doc_only", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "alias = \"x\"")
		assert.NotContains(t, joined, "extra")
		assert.Equal(t, []string{
			"#[track_caller]",
			"pub fn cfg_doc_only()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("non-doc and mixed cfg_attr are kept as attributes", func(t *testing.T) {
		gotStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::CfgDerive { x: 1 };\n}\n", "alpha::CfgDerive", "")
		require.Len(t, gotStruct, 1)
		assert.Len(t, gotStruct[0].Lines, library.MaxTypeLines)
		assert.Contains(t, gotStruct[0].Lines, `#[cfg_attr(feature = "f", derive(Debug))]`)

		gotMixed := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::cfg_mixed();\n}\n", "alpha::cfg_mixed", "")
		require.Len(t, gotMixed, 1)
		assert.Len(t, gotMixed[0].Lines, library.MaxPieceLines)
		assert.Equal(t, []string{
			`#[cfg_attr(feature = "f", doc = "x", inline)]`,
			"pub fn cfg_mixed()",
		}, gotMixed[0].Lines[len(gotMixed[0].Lines)-2:])
	})

	t.Run("inherent method keeps attributes and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(s: &alpha::S) {\n    alpha::S::old_method(s);\n}\n", "old_method", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "impl S", got[0].Lines[0])
		assert.Equal(t, "    /// Line 1 of documentation.", got[0].Lines[1])
		assert.Equal(t, []string{
			`    #[deprecated(note = "use new_method")]`,
			"    #[track_caller]",
			"    pub fn old_method(&self)",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("trait method keeps outer attributes", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::go(r);\n}\n", "alpha::Runner::go", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxTypeLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, []string{
			`#[deprecated(note = "use FastRunner")]`,
			"#[must_use]",
			"pub trait Runner {",
			"    fn go(&self);",
			"}",
		}, got[0].Lines[len(got[0].Lines)-5:])
	})

	t.Run("re-pinned crate still strips docs and attributes", func(t *testing.T) {
		verLine := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", verLine, verLine)
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::old(1);\n}\n", "alpha::old", lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of old in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.Equal(t, []string{
			"pub fn old<T>(x: T) -> T",
			"where",
			"    T: Clone,",
		}, got[0].Lines)
	})
}

func TestLibraryPieces_RustPathMountParentAndCycles(t *testing.T) {
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("path mount of lib.rs from submodule returns promptly with nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod a;
pub struct Thing;
`,
			"src/a.rs": `#[path = "lib.rs"]
pub mod loop_root;
pub fn ok() {}
`,
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    alpha::a::loop_root::a::ok();\n}\n", "loop_root", ""))
		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    let _ = alpha::Thing::missing();\n}\n", "Thing::missing", ""))
	})

	t.Run("path mount of parent file returns promptly with nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod a;\n",
			"src/a.rs": `pub mod b;
pub fn top() {}
`,
			"src/a/b.rs": `#[path = "../a.rs"]
pub mod back;
`,
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    alpha::a::b::back::top();\n}\n", "back::top", ""))
	})

	t.Run("same file mounted at two paths resolves super to its own parent", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod a;\npub mod b;\n",
			"src/a.rs": `pub fn helper() -> u8 { 1 }
#[path = "shared.rs"]
pub mod s;
`,
			"src/b.rs": `pub fn helper() -> u16 { 2 }
#[path = "shared.rs"]
pub mod s;
`,
			"src/shared.rs": "pub use super::helper;\n",
		})

		for _, code := range []string{
			"fn run() {\n    let _ = alpha::a::s::helper();\n    let _ = alpha::b::s::helper();\n}\n",
			"fn run() {\n    let _ = alpha::b::s::helper();\n    let _ = alpha::a::s::helper();\n}\n",
		} {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["src/main.rs"] = code
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", 2, 3), repo)
			require.Len(t, got, 2, code)
			byPath := map[string]string{}
			for _, p := range got {
				byPath[p.Path] = strings.Join(p.Lines, "\n")
			}
			assert.Contains(t, byPath["alpha@1.0.0/src/a.rs"], "-> u8")
			assert.Contains(t, byPath["alpha@1.0.0/src/b.rs"], "-> u16")
		}
	})
}

func TestLibraryPieces_RustTwoProjectsSharedCrate(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "wrap", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"wrap\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nleaf = \">=1, <3\"\n",
		"src/lib.rs": "pub use leaf::val;\n",
	})
	writeCrate(t, home, testIndexDir, "leaf", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"leaf\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn val() -> u8 { 1 }\n",
	})
	writeCrate(t, home, testIndexDir, "leaf", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"leaf\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn val() -> u16 { 2 }\n",
	})

	repo := fakeRepo{
		"proj_a/Cargo.toml":  "[package]\nname = \"app-a\"\nedition = \"2021\"\n\n[dependencies]\nwrap = \"1.0.0\"\n",
		"proj_a/Cargo.lock":  "version = 3\n\n[[package]]\nname = \"app-a\"\nversion = \"0.1.0\"\ndependencies = [\"wrap\"]\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"leaf 1.0.0\"]\n\n[[package]]\nname = \"leaf\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		"proj_a/src/main.rs": "fn run() {\n    let _ = wrap::val();\n}\n",
		"proj_b/Cargo.toml":  "[package]\nname = \"app-b\"\nedition = \"2021\"\n\n[dependencies]\nwrap = \"1.0.0\"\n",
		"proj_b/Cargo.lock":  "version = 3\n\n[[package]]\nname = \"app-b\"\nversion = \"0.1.0\"\ndependencies = [\"wrap\"]\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"leaf 2.0.0\"]\n\n[[package]]\nname = \"leaf\"\nversion = \"2.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		"proj_b/src/main.rs": "fn run() {\n    let _ = wrap::val();\n}\n",
	}

	diffAB := addDiff(repo, "proj_a/src/main.rs", 2, 2) + "\n" + addDiff(repo, "proj_b/src/main.rs", 2, 2)
	diffBA := addDiff(repo, "proj_b/src/main.rs", 2, 2) + "\n" + addDiff(repo, "proj_a/src/main.rs", 2, 2)

	for _, tc := range []struct {
		name, diff string
	}{
		{"proj_a then proj_b", diffAB},
		{"proj_b then proj_a", diffBA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LibraryPieces(t.Context(), tc.diff, repo)
			require.Len(t, got, 2)
			byPath := map[string]string{}
			for _, p := range got {
				byPath[p.Path] = strings.Join(p.Lines, "\n")
			}
			assert.Contains(t, byPath["leaf@1.0.0/src/lib.rs"], "-> u8")
			assert.Contains(t, byPath["leaf@2.0.0/src/lib.rs"], "-> u16")
		})
	}
}

func TestLibraryPieces_RustRegistryDirLayouts(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, "github.com-1ecc6299db9ec823", "gitcrate", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"gitcrate\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From git index cache.\npub fn git_fn() {}\n",
	})
	writeCrate(t, home, "github.com-25cdd57fae9f0462", "gitcrate2", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"gitcrate2\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From newer git index cache.\npub fn git2_fn() {}\n",
	})
	writeCrate(t, home, testIndexDir, "sparsecrate", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"sparsecrate\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From sparse index cache.\npub fn sparse_fn() {}\n",
	})
	writeCrate(t, home, "github.com-deadbeefcafebabe", "othergh", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"othergh\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From unrelated github registry.\npub fn gh_fn() {}\n",
	})

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\ngitcrate = \"1.0.0\"\ngitcrate2 = \"1.0.0\"\nsparsecrate = \"1.0.0\"\nothergh = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["gitcrate", "gitcrate2", "sparsecrate", "othergh"]

[[package]]
name = "gitcrate"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "gitcrate2"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "sparsecrate"
version = "1.0.0"
source = "` + testSparseIO + `"

[[package]]
name = "othergh"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	gotGit := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    gitcrate::git_fn();\n}\n", "gitcrate::git_fn", "")
	require.Len(t, gotGit, 1)
	assert.Equal(t, "gitcrate@1.0.0/src/lib.rs", gotGit[0].Path)

	gotGit2 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    gitcrate2::git2_fn();\n}\n", "gitcrate2::git2_fn", "")
	require.Len(t, gotGit2, 1)
	assert.Equal(t, "gitcrate2@1.0.0/src/lib.rs", gotGit2[0].Path)

	gotSparse := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    sparsecrate::sparse_fn();\n}\n", "sparsecrate::sparse_fn", "")
	require.Len(t, gotSparse, 1)
	assert.Equal(t, "sparsecrate@1.0.0/src/lib.rs", gotSparse[0].Path)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    othergh::gh_fn();\n}\n", "othergh::gh_fn", ""))
}

func TestLibraryPieces_RustUnaliasedCrateReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"2.0.0\"\n",
		"src/lib.rs": "pub use beta;\npub use beta as b;\n",
	})
	writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From beta.\npub fn beta_fn() {}\n",
	})

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["beta"]

[[package]]
name = "beta"
version = "2.0.0"
source = "` + testCratesIO + `"
`,
	}

	gotUnaliased := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::beta::beta_fn();\n}\n", "alpha::beta::beta_fn", "")
	require.Len(t, gotUnaliased, 1)
	assert.Equal(t, "beta@2.0.0/src/lib.rs", gotUnaliased[0].Path)

	gotAliased := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::b::beta_fn();\n}\n", "alpha::b::beta_fn", "")
	require.Len(t, gotAliased, 1)
	assert.Equal(t, "beta@2.0.0/src/lib.rs", gotAliased[0].Path)
}

func TestLibraryPieces_RustInlineModPathUnknown(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "platform"]
pub mod inl_dir {
    pub mod child;
    #[path = "child.rs"]
    pub mod explicit_child;
    pub fn direct() {}
    pub mod nested {
        pub fn nested_direct() {}
        pub mod deep_child;
    }
}

#[path = "rel/placed.rs"]
pub mod inl_file {
    pub fn f() {}
}
`,
		"src/platform/child.rs":             "pub fn child_fn() {}\n",
		"src/platform/nested/deep_child.rs": "pub fn deep_fn() {}\n",
		"src/rel/child.rs":                  "pub fn child_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	for _, call := range []string{
		"alpha::inl_dir::direct()",
		"alpha::inl_file::f()",
		"alpha::inl_dir::nested::nested_direct()",
	} {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, "")
		require.Len(t, got, 1, call)
	}

	for _, call := range []string{
		"alpha::inl_dir::child::child_fn()",
		"alpha::inl_dir::explicit_child::child_fn()",
		"alpha::inl_dir::nested::deep_child::deep_fn()",
	} {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
	}
}

func TestLibraryPieces_RustPassThroughMacroAllowedAttrs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `macro_rules! ok_attrs {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            #[doc = "added doc"]
            #[doc(alias = "ok")]
            #[cfg_attr(docsrs, doc(cfg(feature = "x")))]
            $i
        )*
    }
}

macro_rules! adds_path {
    ($($i:item)*) => {
        $(
            #[path = "actual.rs"]
            $i
        )*
    }
}

macro_rules! adds_macro_use {
    ($($i:item)*) => {
        $(
            #[macro_use]
            $i
        )*
    }
}

macro_rules! adds_cfg_path {
    ($($i:item)*) => {
        $(
            #[cfg_attr(unix, path = "actual.rs")]
            $i
        )*
    }
}

macro_rules! adds_inline {
    ($($i:item)*) => {
        $(
            #[inline]
            $i
        )*
    }
}

ok_attrs! {
    /// Allowed macro item.
    pub fn allowed_fn() {}
}

adds_path! { pub mod api; }
adds_macro_use! { pub mod mu; }
adds_cfg_path! { pub mod cfg_api; }
adds_inline! { pub fn inlined_fn() {} }
`,
		"src/api.rs":    "pub fn f() {}\n",
		"src/actual.rs": "pub fn f() {}\n",
		"src/mu.rs":     "pub fn f() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::allowed_fn();\n}\n", "alpha::allowed_fn", "")
	require.Len(t, got, 1)
	assert.Equal(t, "declaration of allowed_fn in alpha 1.0.0", got[0].Label)

	for _, call := range []string{
		"alpha::api::f()",
		"alpha::mu::f()",
		"alpha::cfg_api::f()",
		"alpha::inlined_fn()",
	} {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
	}
}

func TestLibraryPieces_RustTypeShortcutRejectsBounds(t *testing.T) {
	manyMods := func(prefix, body string) map[string]string {
		var lib strings.Builder
		lib.WriteString(body)
		files := map[string]string{
			"Cargo.toml": "[package]\nname = \"" + prefix + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		for i := range library.MaxRsFiles + 5 {
			name := fmt.Sprintf("m%03d", i)
			fmt.Fprintf(&lib, "pub mod %s;\n", name)
			files["src/"+name+".rs"] = ""
		}
		files["src/lib.rs"] = lib.String()
		return files
	}
	makeRepo := func(name string) fakeRepo {
		return fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\n" + name + " = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"" + name + "\"]\n\n[[package]]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
	}

	t.Run("bounded impl plus specialized impl in another module is ambiguous", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod other;
pub trait Marker {}
pub struct Special;
pub struct W<T>(T);

impl<T: Marker> W<T> {
    pub fn m() -> u8 { 1 }
}
`,
			"src/other.rs": `impl crate::W<crate::Special> {
    pub fn m() -> u16 { 2 }
}
`,
		})
		assert.Empty(t, rsLibraryPieces(t, makeRepo("alpha"), "src/main.rs", "fn run() {\n    let _ = alpha::W::<alpha::Special>::m();\n}\n", "::m()", ""))
	})

	t.Run("inline bound, where clause, and lifetime bound skip shortcut over library.MaxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "bigb", "1.0.0", manyMods("bigb", `pub trait Marker {}
pub struct W<T>(T);
impl<T: Marker> W<T> {
    pub fn m1() {}
}
impl<T> W<T> where T: Marker {
    pub fn m2() {}
}
pub struct Ref<'a, 'b>(&'a (), &'b ());
impl<'a, 'b: 'a> Ref<'a, 'b> {
    pub fn m3() {}
}
pub struct Boxed<T: ?Sized>(T);
impl<T: ?Sized> Boxed<T> {
    pub fn ok() {}
}
`))
		repo := makeRepo("bigb")
		for _, call := range []string{
			"bigb::W::m1()",
			"bigb::W::m2()",
			"bigb::Ref::m3()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigb::Boxed::ok();\n}\n", "Boxed::ok", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Boxed::ok in bigb 1.0.0", got[0].Label)
	})

	t.Run("small crate with only bounded impl still resolves via walk", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "smallb", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"smallb\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub trait Marker {}
pub struct W<T>(T);
impl<T: Marker> W<T> {
    pub fn m() {}
}
`,
		})
		got := rsLibraryPieces(t, makeRepo("smallb"), "src/main.rs", "fn run() {\n    smallb::W::m();\n}\n", "W::m", "")
		require.Len(t, got, 1)
	})

	t.Run("implicit Sized impl on ?Sized type plus impl W<str> is ambiguous", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod other;
pub struct W<T: ?Sized>(T);

impl<T> W<T> {
    pub fn m() -> u8 { 1 }
}
`,
			"src/other.rs": `impl crate::W<str> {
    pub fn m() -> u16 { 2 }
}
`,
		})
		assert.Empty(t, rsLibraryPieces(t, makeRepo("alpha"), "src/main.rs", "fn run() {\n    let _ = alpha::W::<str>::m();\n}\n", "::m()", ""))
	})

	t.Run("implicit Sized mismatch and target where clause skip shortcut over library.MaxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "bigs", "1.0.0", manyMods("bigs", `pub struct W<T: ?Sized>(T);
impl<T> W<T> {
    pub fn m1() {}
}
pub struct W2<T>(T) where T: ?Sized;
impl<T: ?Sized> W2<T> {
    pub fn m2() {}
}
pub struct Boxed<T: ?Sized>(T);
impl<T: ?Sized> Boxed<T> {
    pub fn ok() {}
}
`))
		repo := makeRepo("bigs")
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::W::m1();\n}\n", "W::m1", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::W2::m2();\n}\n", "W2::m2", ""))
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::Boxed::ok();\n}\n", "Boxed::ok", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Boxed::ok in bigs 1.0.0", got[0].Label)
	})
}

func TestLibraryPieces_RustMethodShowsImplHeader(t *testing.T) {
	var longDocs strings.Builder
	for i := range 60 {
		fmt.Fprintf(&longDocs, "    /// Doc line %d.\n", i+1)
	}
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub struct Wrapper<T>(T);\n\n" +
			"impl<T: /* note */ Clone> Wrapper<T>\nwhere\n    T: Send,\n{\n" +
			"    /// Creates a wrapper.\n" +
			"    pub fn new(v: T) -> Self { Self(v) }\n\n" +
			"    /// Second method in same impl.\n" +
			"    pub fn other() {}\n\n" +
			longDocs.String() +
			"    #[inline]\n" +
			"    pub fn long_method(&self) {}\n" +
			"}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("method shows impl header and where clause", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Wrapper::new(1);\n}\n", "Wrapper::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"impl<T: /* note */ Clone> Wrapper<T>",
			"where",
			"    T: Send,",
			"    /// Creates a wrapper.",
			"    pub fn new(v: T) -> Self",
		}, got[0].Lines)
	})

	t.Run("re-pinned crate strips inline comment in impl header", func(t *testing.T) {
		verLine := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
		lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", verLine, verLine)
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Wrapper::new(1);\n}\n", "Wrapper::new", lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"impl<T:  Clone> Wrapper<T>",
			"where",
			"    T: Send,",
			"    pub fn new(v: T) -> Self",
		}, got[0].Lines)
	})

	t.Run("impl header counts toward line budget when truncating docs", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(w: &alpha::Wrapper<i32>) {\n    alpha::Wrapper::long_method(w);\n}\n", "long_method", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "impl<T: /* note */ Clone> Wrapper<T>", got[0].Lines[0])
		assert.Equal(t, "    T: Send,", got[0].Lines[2])
		assert.Equal(t, []string{
			"    #[inline]",
			"    pub fn long_method(&self)",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("two methods in the same impl block both appear", func(t *testing.T) {
		r := fakeRepo{}
		maps.Copy(r, repo)
		r["src/main.rs"] = "fn run() {\n    let _ = alpha::Wrapper::new(1);\n    alpha::Wrapper::other();\n}\n"
		got := LibraryPieces(t.Context(), addDiff(r, "src/main.rs", 2, 3), r)
		require.Len(t, got, 2)
	})

	t.Run("re-pinned method with long impl header keeps method signature", func(t *testing.T) {
		var hdr strings.Builder
		hdr.WriteString("pub struct LongW<T>(T);\n")
		hdr.WriteString("impl<T> LongW<T>\nwhere\n")
		for i := range library.MaxPieceLines {
			fmt.Fprintf(&hdr, "    T: Clone /* bound %d */,\n", i)
		}
		hdr.WriteString("{\n    pub fn long_header_method(x: i32) -> i32 { x }\n}\n")
		h := fakeCargoHome(t)
		writeCrate(t, h, testIndexDir, "longhdr", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"longhdr\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": hdr.String(),
		})
		r := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nlonghdr = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"longhdr\"]\n\n[[package]]\nname = \"longhdr\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		vl := lineOf(t, r["Cargo.lock"], `version = "1.0.0"`)
		diff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)
		got := rsLibraryPieces(t, r, "src/main.rs", "fn run() {\n    let _ = longhdr::LongW::long_header_method(1);\n}\n", "long_header_method", diff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub fn long_header_method(x: i32) -> i32")
	})
}

func TestLibraryPieces_RustStrippedCommentTokenBoundary(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub/* note */fn joined() {}
pub/* a *//* b */const fn twice() -> i32 { 1 }
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	verLine := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", verLine, verLine)

	gotJoined := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::joined();\n}\n", "alpha::joined", lockDiff)
	require.Len(t, gotJoined, 1)
	assert.Equal(t, []string{"pub fn joined()"}, gotJoined[0].Lines)

	gotTwice := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::twice();\n}\n", "alpha::twice", lockDiff)
	require.Len(t, gotTwice, 1)
	assert.Equal(t, []string{"pub const fn twice() -> i32"}, gotTwice[0].Lines)
}

func TestLibraryPieces_RustEnumGlobReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `mod inner;

/// Re-exported event enum.
pub enum Event {
    Started(u32),
    Stopped { code: i32 },
}

pub use Event::*;
pub use inner::Hidden::*;

pub enum E1 { Clash(u8) }
pub enum E2 { Clash(u8) }
pub use E1::*;
pub use E2::*;
`,
		"src/inner.rs": `/// Hidden enum re-exported by glob.
pub enum Hidden {
    Go(u8),
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotStarted := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Started(1);\n}\n", "alpha::Started", "")
	require.Len(t, gotStarted, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStarted[0].Label)
	assert.Contains(t, gotStarted[0].Lines, "pub enum Event {")

	gotStopped := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Stopped { code: 0 };\n}\n", "alpha::Stopped", "")
	require.Len(t, gotStopped, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStopped[0].Label)

	gotHidden := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Go(1);\n}\n", "alpha::Go", "")
	require.Len(t, gotHidden, 1)
	assert.Equal(t, "declaration of Hidden in alpha 1.0.0", gotHidden[0].Label)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Clash(1);\n}\n", "alpha::Clash", ""))
}

func TestLibraryPieces_RustBlockDocTruncationAtomic(t *testing.T) {
	docLines := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "/// Line %d.\n", i+1)
		}
		return b.String()
	}

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": docLines(library.MaxPieceLines-4) +
			"/**\n * block 1\n * block 2\n * block 3\n */\n" +
			"#[inline]\n" +
			"pub fn block_cut() {}\n\n" +
			"/// Lead.\n" +
			"/**\n * fit 1\n * fit 2\n */\n" +
			docLines(50) +
			"#[inline]\n" +
			"pub fn block_fits() {}\n\n" +
			docLines(library.MaxPieceLines-4) +
			"/**\n * para 1\n\n * para 2\n */\n" +
			"#[inline]\n" +
			"pub fn block_blank() {}\n\n" +
			docLines(library.MaxPieceLines-4) +
			"#[doc = \"para 1\n\npara 2\"]\n" +
			"#[inline]\n" +
			"pub fn attr_blank() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotCut := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_cut();\n}\n", "alpha::block_cut", "")
	require.Len(t, gotCut, 1)
	assert.Len(t, gotCut[0].Lines, library.MaxPieceLines-2)
	assert.NotContains(t, strings.Join(gotCut[0].Lines, "\n"), "/**")
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", library.MaxPieceLines-4),
		"#[inline]",
		"pub fn block_cut()",
	}, gotCut[0].Lines[len(gotCut[0].Lines)-3:])

	gotFits := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_fits();\n}\n", "alpha::block_fits", "")
	require.Len(t, gotFits, 1)
	assert.Len(t, gotFits[0].Lines, library.MaxPieceLines)
	assert.Equal(t, []string{
		"/// Lead.",
		"/**",
		" * fit 1",
		" * fit 2",
		" */",
	}, gotFits[0].Lines[:5])

	gotBlank := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_blank();\n}\n", "alpha::block_blank", "")
	require.Len(t, gotBlank, 1)
	assert.NotContains(t, strings.Join(gotBlank[0].Lines, "\n"), "/**")
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", library.MaxPieceLines-4),
		"#[inline]",
		"pub fn block_blank()",
	}, gotBlank[0].Lines[len(gotBlank[0].Lines)-3:])

	gotAttrBlank := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::attr_blank();\n}\n", "alpha::attr_blank", "")
	require.Len(t, gotAttrBlank, 1)
	assert.NotContains(t, strings.Join(gotAttrBlank[0].Lines, "\n"), `#[doc = "`)
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", library.MaxPieceLines-4),
		"#[inline]",
		"pub fn attr_blank()",
	}, gotAttrBlank[0].Lines[len(gotAttrBlank[0].Lines)-3:])
}

func TestLibraryPieces_RustRepinnedTrailingWhitespaceComment(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub struct Foo;\n\n" +
			"impl Foo // untrusted impl   \n{\n    pub fn m() {}\n}\n\n" +
			"pub fn f() // untrusted fn   \n{\n}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	vl := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	diff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)

	gotMethod := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Foo::m();\n}\n", "Foo::m", diff)
	require.Len(t, gotMethod, 1)
	joinedMethod := strings.Join(gotMethod[0].Lines, "\n")
	assert.NotContains(t, joinedMethod, "untrusted")
	assert.NotContains(t, joinedMethod, "//")
	assert.Contains(t, joinedMethod, "impl Foo")
	assert.Contains(t, joinedMethod, "pub fn m()")

	gotFn := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::f();\n}\n", "alpha::f", diff)
	require.Len(t, gotFn, 1)
	joinedFn := strings.Join(gotFn[0].Lines, "\n")
	assert.NotContains(t, joinedFn, "untrusted")
	assert.NotContains(t, joinedFn, "//")
	assert.Contains(t, joinedFn, "pub fn f()")
}

func TestLibraryPieces_RustSiblingPathMountsDistinct(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "shared.rs"]
pub mod a;
#[path = "shared.rs"]
pub mod b;

pub use a::*;
pub use b::*;
`,
		"src/shared.rs": "pub struct Shared;\npub fn f() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::f();\n}\n", "alpha::f", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Shared {};\n}\n", "alpha::Shared", ""))

	gotDirect := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::a::f();\n}\n", "alpha::a::f", "")
	require.Len(t, gotDirect, 1)
	assert.Equal(t, "alpha@1.0.0/src/shared.rs", gotDirect[0].Path)
}

func TestLibraryPieces_RustExplicitPathChildDir(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "alternate.rs"]
pub mod api;
#[path = "sub/alt2.rs"]
pub mod api2;
`,
		"src/alternate.rs":       "pub mod child;\n",
		"src/child.rs":           "pub fn from_dir() -> u8 { 1 }\n",
		"src/alternate/child.rs": "pub fn from_dir() -> u16 { 2 }\n",
		"src/sub/alt2.rs":        "pub mod child;\n",
		"src/sub/child.rs":       "pub fn from_sub() -> u32 { 3 }\n",
		"src/sub/alt2/child.rs":  "pub fn from_sub() -> u64 { 4 }\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got1 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::api::child::from_dir();\n}\n", "from_dir", "")
	require.Len(t, got1, 1)
	assert.Equal(t, "alpha@1.0.0/src/child.rs", got1[0].Path)
	assert.Contains(t, strings.Join(got1[0].Lines, "\n"), "-> u8")

	got2 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::api2::child::from_sub();\n}\n", "from_sub", "")
	require.Len(t, got2, 1)
	assert.Equal(t, "alpha@1.0.0/src/sub/child.rs", got2[0].Path)
	assert.Contains(t, strings.Join(got2[0].Lines, "\n"), "-> u32")
}

func TestLibraryPieces_RustMountDAGBudget(t *testing.T) {
	home := fakeCargoHome(t)
	files := map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub struct Target;
#[cfg(unix)]
impl Target {
    pub fn m() {}
}
#[path = "f0.rs"]
mod a;
#[path = "f0.rs"]
mod b;
`,
		"src/f11.rs": "",
	}
	for i := range 11 {
		next := fmt.Sprintf("f%d.rs", i+1)
		files[fmt.Sprintf("src/f%d.rs", i)] = fmt.Sprintf("#[path = \"%s\"]\nmod a;\n#[path = \"%s\"]\nmod b;\n", next, next)
	}
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", files)
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Target::m();\n}\n", "Target::m", ""))
}

func TestLibraryPieces_RustNamespaceShadowing(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod other;

pub enum Event {
    Stopped { code: i32 },
    Data(u8),
    Done,
}
pub use Event::*;
pub fn Stopped() {}

pub fn OnlyFn() {}

pub use other::*;
pub fn Item() {}

pub enum E1 {
    Dup { a: i32 },
}
pub enum E2 {
    Dup { b: i32 },
}
pub use E1::*;
pub use E2::*;
pub fn Dup() {}

pub mod fns {
    pub fn Reexp() {}
}
pub use fns::Reexp;
pub enum Event2 {
    Reexp { v: i32 },
}
pub use Event2::*;

pub mod funcs {
    pub fn api() {}
    pub fn Unk() {}
}
pub mod modules {
    pub mod api {
        pub fn run() {}
    }
}
pub use funcs::api;
pub use modules::*;

pub mod gval {
    pub fn Clash() {}
}
pub mod gboth {
    pub struct Clash(pub u8);
}
pub use gval::*;
pub use gboth::*;

pub mod gtype {
    pub struct TClash { pub x: u8 }
}
pub mod gboth2 {
    pub struct TClash(pub u8);
}
pub use gtype::*;
pub use gboth2::*;

pub use missing::Unk;
pub use funcs::*;
`,
		"src/other.rs": "pub struct Item { pub x: i32 }\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Stopped { code: 0 };\n}\n", "alpha::Stopped", "")
	require.Len(t, gotStruct, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStruct[0].Label)

	gotCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Stopped();\n}\n", "alpha::Stopped", "")
	require.Len(t, gotCall, 1)
	assert.Equal(t, "declaration of Stopped in alpha 1.0.0", gotCall[0].Label)
	assert.Contains(t, strings.Join(gotCall[0].Lines, "\n"), "pub fn Stopped()")

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::OnlyFn { x: 1 };\n}\n", "alpha::OnlyFn", ""))

	gotItem := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Item { x: 1 };\n}\n", "alpha::Item", "")
	require.Len(t, gotItem, 1)
	assert.Equal(t, "declaration of Item in alpha 1.0.0", gotItem[0].Label)
	assert.Contains(t, strings.Join(gotItem[0].Lines, "\n"), "pub struct Item")

	gotItemCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Item();\n}\n", "alpha::Item", "")
	require.Len(t, gotItemCall, 1)
	assert.Equal(t, "declaration of Item in alpha 1.0.0", gotItemCall[0].Label)
	assert.Contains(t, strings.Join(gotItemCall[0].Lines, "\n"), "pub fn Item()")

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Dup { a: 1 };\n}\n", "alpha::Dup", ""))

	gotReexpStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Reexp { v: 1 };\n}\n", "alpha::Reexp", "")
	require.Len(t, gotReexpStruct, 1)
	assert.Equal(t, "declaration of Event2 in alpha 1.0.0", gotReexpStruct[0].Label)

	gotReexpCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Reexp();\n}\n", "alpha::Reexp", "")
	require.Len(t, gotReexpCall, 1)
	assert.Equal(t, "declaration of Reexp in alpha 1.0.0", gotReexpCall[0].Label)
	assert.Contains(t, strings.Join(gotReexpCall[0].Lines, "\n"), "pub fn Reexp()")

	gotApiMod := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::api::run();\n}\n", "alpha::api::run", "")
	require.Len(t, gotApiMod, 1)
	assert.Equal(t, "declaration of run in alpha 1.0.0", gotApiMod[0].Label)

	gotApiFn := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::api();\n}\n", "alpha::api", "")
	require.Len(t, gotApiFn, 1)
	assert.Equal(t, "declaration of api in alpha 1.0.0", gotApiFn[0].Label)

	gotDataBrace := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Data { 0: 1 };\n}\n", "alpha::Data", "")
	require.Len(t, gotDataBrace, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDataBrace[0].Label)

	gotDataCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Data(1);\n}\n", "alpha::Data", "")
	require.Len(t, gotDataCall, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDataCall[0].Label)

	gotDoneBrace := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Done {};\n}\n", "alpha::Done", "")
	require.Len(t, gotDoneBrace, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDoneBrace[0].Label)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Clash(1);\n}\n", "alpha::Clash", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::TClash { x: 1 };\n}\n", "alpha::TClash", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Unk();\n}\n", "alpha::Unk", ""))
}

func TestLibraryPieces_RustPieceBudget(t *testing.T) {
	var hugeSig strings.Builder
	hugeSig.WriteString("pub fn huge_sig(\n")
	for i := range library.MaxLines + 20 {
		fmt.Fprintf(&hugeSig, "    p%d: i32,\n", i)
	}
	hugeSig.WriteString(") {}\n\n")

	var longImpl strings.Builder
	longImpl.WriteString("pub struct W<T>(T);\nimpl<T> W<T>\nwhere\n")
	for i := range library.MaxPieceLines + 5 {
		fmt.Fprintf(&longImpl, "    T: Clone /* bound %d */,\n", i)
	}
	longImpl.WriteString("{\n    /// Method doc.\n    #[inline]\n    #[track_caller]\n    pub fn sig3(\n        a: i32,\n        b: i32,\n    ) {}\n}\n\n")

	var manyAttrs strings.Builder
	for i := range 20 {
		fmt.Fprintf(&manyAttrs, "/// Doc line %d.\n", i+1)
	}
	for i := range library.MaxPieceLines + 5 {
		fmt.Fprintf(&manyAttrs, "#[cfg_attr(feature = \"f%d\", allow(dead_code))]\n", i+1)
	}
	manyAttrs.WriteString("pub fn attr_heavy(\n    x: i32,\n    y: i32,\n) {}\n")

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": hugeSig.String() + longImpl.String() + manyAttrs.String(),
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	vl := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)

	t.Run("re-pinned signature over library.MaxLines is capped not dropped", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::huge_sig();\n}\n", "alpha::huge_sig", lockDiff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "pub fn huge_sig(", got[0].Lines[0])
	})

	t.Run("long impl header is cut before attributes and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::W::sig3(1, 2);\n}\n", "W::sig3", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "/// Method doc.")
		assert.Equal(t, "impl<T> W<T>", got[0].Lines[0])
		assert.Equal(t, []string{
			"    #[inline]",
			"    #[track_caller]",
			"    pub fn sig3(",
			"        a: i32,",
			"        b: i32,",
			"    )",
		}, got[0].Lines[len(got[0].Lines)-6:])
	})

	t.Run("re-pinned long impl header is cut before signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::W::sig3(1, 2);\n}\n", "W::sig3", lockDiff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.Equal(t, "impl<T> W<T>", got[0].Lines[0])
		assert.Equal(t, []string{
			"    pub fn sig3(",
			"        a: i32,",
			"        b: i32,",
			"    )",
		}, got[0].Lines[len(got[0].Lines)-4:])
	})

	t.Run("attributes over budget are cut after multi-line signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::attr_heavy(1, 2);\n}\n", "alpha::attr_heavy", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, library.MaxPieceLines)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "/// Doc line")
		assert.Equal(t, []string{
			"pub fn attr_heavy(",
			"    x: i32,",
			"    y: i32,",
			")",
		}, got[0].Lines[len(got[0].Lines)-4:])
	})
}

func TestLibraryPieces_RustGlobShadowedNamespaceMask(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `mod types {
    pub struct Item(pub u8);
}

pub mod inner {
    pub use crate::types::*;
    pub fn Item() -> u8 { 1 }
}

pub use inner::Item;
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Item();\n}\n", "alpha::Item", "")
	require.Len(t, got, 1)
	assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub fn Item() -> u8")
}

func TestLibraryPieces_RustAmbiguousModuleAndStruct(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod a {
    pub mod api {
        pub fn run() {}
    }
}

pub mod b {
    #[allow(non_camel_case_types)]
    pub struct api;
}

pub use a::*;
pub use b::*;

pub mod reexp {
    pub use crate::a::*;
    pub use crate::b::*;
    pub use api::run;
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("qualified path through ambiguous glob mod and struct", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::api::run();\n}\n", "alpha::api::run", "")
		assert.Empty(t, got)
	})

	t.Run("use path through ambiguous glob mod and struct", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::reexp::run();\n}\n", "alpha::reexp::run", "")
		assert.Empty(t, got)
	})
}

func TestLibraryPieces_RustExplicitEnumVariantReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// Event enum docs.
pub enum Event {
    Data(i32),
    Named { x: i32 },
}

pub use Event::Data;
pub use Event::Data as EvData;
pub use Event::Named;
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("call tuple variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::Data(1);\n}\n", "alpha::Data", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})

	t.Run("brace expression struct variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::Named { x: 1 };\n}\n", "alpha::Named", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})

	t.Run("aliased variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::EvData(1);\n}\n", "alpha::EvData", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})
}

func TestLibraryPieces_RustMultilineAttributeWholeBudget(t *testing.T) {
	home := fakeCargoHome(t)
	var sig strings.Builder
	sig.WriteString("#[cfg_attr(\n")
	sig.WriteString("    feature = \"std\",\n")
	sig.WriteString("    must_use\n")
	sig.WriteString(")]\n")
	sig.WriteString("pub fn multi_attr(\n")
	// Leave exactly 1 line of budget before library.MaxPieceLines for attributes.
	for i := range library.MaxPieceLines - 3 {
		fmt.Fprintf(&sig, "    p%d: i32,\n", i)
	}
	sig.WriteString(") {}\n")

	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": sig.String(),
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::multi_attr();\n}\n", "alpha::multi_attr", "")
	require.Len(t, got, 1)
	assert.LessOrEqual(t, len(got[0].Lines), library.MaxPieceLines)
	joined := strings.Join(got[0].Lines, "\n")
	assert.NotContains(t, joined, "#[cfg_attr(")
	assert.NotContains(t, joined, "must_use")
	assert.Equal(t, "pub fn multi_attr(", got[0].Lines[0])
}

func TestLibraryPieces_RustReexportFromSameNamedModule(t *testing.T) {
	layerRs := "/// Doc.\npub fn layer() -> u8 { 1 }\n\npub struct Other;\n"

	tests := []struct {
		name  string
		files map[string]string
		call  string
		path  string
	}{
		{
			name: "brace group",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use layer::{layer, Other};\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "crate-rooted",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use crate::layer::{layer, Other};\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "single use",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use layer::layer;\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "module and fn of the same name both re-exported",
			files: map[string]string{
				"src/lib.rs": "pub use inner::m;\npub use inner::m::m;\n\nmod inner {\n    pub mod m {\n        /// Doc.\n        pub fn m() -> u8 { 1 }\n    }\n}\n",
			},
			call: "alpha::m",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "sibling of the same-named fn in a group",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use crate::layer::{layer, other};\n",
				"src/layer.rs": "pub fn layer() -> u8 { 1 }\n\n/// Doc.\npub fn other() -> u8 { 2 }\n",
			},
			call: "alpha::other",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "glob leads back to the importing module",
			files: map[string]string{
				"src/lib.rs": "mod bridge {\n    pub use crate::*;\n}\n\npub mod layer {\n    /// Doc.\n    pub fn layer() -> u8 { 1 }\n}\n\npub use crate::bridge::layer::layer;\n",
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "single-segment self re-export shadowing a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use self::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": "/// Doc.\npub fn run() -> u8 { 1 }\n",
			},
			call: "alpha::layer::run",
		},
		{
			name: "single-segment crate re-export shadowing a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use crate::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": "/// Doc.\npub fn run() -> u8 { 1 }\n",
			},
			call: "alpha::layer::run",
		},
		{
			name: "last segment's glob leads back to the importing module",
			files: map[string]string{
				"src/lib.rs": "mod bridge {\n    pub use crate::*;\n\n    /// Doc.\n    pub fn item() -> u8 { 1 }\n}\n\npub use crate::bridge::item;\n",
			},
			call: "alpha::item",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "glob path names the alias being resolved",
			files: map[string]string{
				"src/lib.rs": "pub mod layer {\n    /// Doc.\n    pub fn item() -> u8 { 1 }\n}\n\nmod bridge {\n    pub use crate::layer::*;\n}\n\npub use crate::bridge::item as layer;\n",
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "skipped alias would let a glob fallback answer",
			files: map[string]string{
				"src/lib.rs":            "pub use fallback::*;\npub use crate::bridge::item as layer;\n\nmod fallback;\nmod bridge;\n",
				"src/fallback.rs":       "pub mod layer;\n",
				"src/fallback/layer.rs": "/// Fallback.\npub fn item() -> u8 { 1 }\n",
				"src/bridge.rs":         "pub mod item;\npub use crate::layer::*;\n",
				"src/bridge/item.rs":    "/// Bridge.\npub fn item() -> u8 { 2 }\n",
			},
			call: "alpha::layer",
		},
		{
			name: "skipped import would let an enum glob fallback answer",
			files: map[string]string{
				"src/lib.rs": "pub enum Fallback {\n    /// Fallback.\n    Item(),\n}\n\npub use self::Fallback::*;\npub use crate::bridge::Item;\n\nmod bridge {\n    #[allow(non_snake_case)]\n    pub mod Item {}\n\n    pub use crate::*;\n}\n",
			},
			call: "alpha::Item",
		},
		{
			name: "module bound only by a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use layer::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": layerRs,
			},
			call: "alpha::layer",
		},
		{
			name: "nested module re-exports its same-named fn",
			files: map[string]string{
				"src/lib.rs":         "pub mod outer;\n",
				"src/outer.rs":       "mod layer;\npub use layer::{layer, Other};\n",
				"src/outer/layer.rs": layerRs,
			},
			call: "alpha::outer::layer",
			path: "alpha@1.0.0/src/outer/layer.rs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := fakeCargoHome(t)
			files := map[string]string{
				"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			}
			maps.Copy(files, tt.files)
			writeCrate(t, home, testIndexDir, "alpha", "1.0.0", files)

			repo := fakeRepo{
				"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
				"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
			}

			got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    "+tt.call+"();\n}\n", tt.call, "")
			if tt.path == "" {
				assert.Empty(t, got, "Bark can't tell which binding wins, so it leaves the call out")

				return
			}

			require.Len(t, got, 1)
			assert.Equal(t, tt.path, got[0].Path)
			assert.Contains(t, strings.Join(got[0].Lines, "\n"), "/// Doc.")
		})
	}
}

// installedRepo is a fakeRepo whose working tree, with its installed
// packages, is root.
type installedRepo struct {
	fakeRepo
	root string
}

func (r installedRepo) InstallRoot(context.Context) string { return r.root }

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, content := range files {
		writeCacheFile(t, filepath.Join(root, filepath.FromSlash(p)), content)
	}
}

const icsTypes = `export type EventAttributes = { title?: string };

/**
 * Creates an iCalendar event. Returns { error, value }: it never throws.
 */
export function createEvent(attributes: EventAttributes, callback: (e: Error) => void): void;
export function createEvent(attributes: EventAttributes): ReturnObject;

export declare class Calendar {
  /** Adds an event; a duplicate uid replaces the earlier one. */
  add(e: EventAttributes): this;
  remove(uid: string): void;
}
`

const zodIndex = `import * as z from "./external";
export * from "./external";
export { z };
export default z;
`

const zodExternal = `export * from "./types";
export { objectType as object } from "./types";
`

const zodTypes = `/** Parses data, throwing a ZodError when it fails. */
export declare function parse(data: unknown): unknown;
declare const objectType: (shape: object) => ZodObject;
export { objectType };
`

const dayjsIndex = `declare function dayjs(date?: dayjs.ConfigType): dayjs.Dayjs

declare namespace dayjs {
  type ConfigType = string | number | Date
  class Dayjs {
    /** Returns a cloned Dayjs with the amount added; never mutates. */
    add(value: number, unit?: string): Dayjs
  }
  /** Extends dayjs with a plugin. */
  export function extend(plugin: unknown): Dayjs
}

export = dayjs;
`

// tsLibrary sets up a working tree with ics, zod and dayjs installed, at
// the versions package-lock.json pins, and returns its directory and the
// repository's files.
func tsLibrary(t *testing.T) (string, fakeRepo) {
	t.Helper()
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"node_modules/ics/package.json":           `{"name": "ics", "version": "3.7.2", "types": "index.d.ts"}`,
		"node_modules/ics/index.d.ts":             icsTypes,
		"node_modules/zod/package.json":           `{"name": "zod", "version": "3.22.4", "exports": {".": {"types": "./lib/index.d.ts", "require": "./lib/index.js"}, "./external": {"types": "./lib/external.d.ts"}}}`,
		"node_modules/zod/lib/index.d.ts":         zodIndex,
		"node_modules/zod/lib/external.d.ts":      zodExternal,
		"node_modules/zod/lib/types.d.ts":         zodTypes,
		"node_modules/dayjs/package.json":         `{"name": "dayjs", "version": "1.11.10", "main": "dayjs.min.js", "types": "index.d.ts"}`,
		"node_modules/dayjs/index.d.ts":           dayjsIndex,
		"node_modules/legacy/package.json":        `{"name": "legacy", "version": "1.0.0", "main": "index.js"}`,
		"node_modules/@types/legacy/package.json": `{"name": "@types/legacy", "version": "1.0.5"}`,
		"node_modules/@types/legacy/index.d.ts":   "/** Runs it. */\nexport function run(): void;\n",
		// vitest re-exports describe from another package.
		"node_modules/vitest/package.json":         `{"name": "vitest", "version": "2.1.1", "types": "index.d.ts"}`,
		"node_modules/vitest/index.d.ts":           "export { describe, it } from '@vitest/runner';\n",
		"node_modules/@vitest/runner/package.json": `{"name": "@vitest/runner", "version": "2.1.1", "types": "index.d.ts"}`,
		"node_modules/@vitest/runner/index.d.ts":   "/** Creates a block of tests. */\nexport declare const describe: (name: string, fn: () => void) => void;\n",
		// @sendgrid/client: import X = require() of itself, then export =.
		"node_modules/@sendgrid/client/package.json":    `{"name": "@sendgrid/client", "version": "7.7.0+meta", "main": "index.js"}`,
		"node_modules/@sendgrid/client/index.d.ts":      "import Client = require(\"@sendgrid/client/src/client\");\n\nexport = Client;\n",
		"node_modules/@sendgrid/client/src/client.d.ts": "declare class Client {\n  /** Sends a request; rejects on a non-2xx response. */\n  request(data: object): Promise<[object, object]>;\n}\n\ndeclare const client: Client;\nexport = client;\n",
		// Types reached through type aliases.
		// ioredis: a class exported as the default only.
		"node_modules/ioredis/package.json": `{"name": "ioredis", "version": "5.3.2", "types": "index.d.ts"}`,
		"node_modules/ioredis/index.d.ts":   "declare class Redis {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n}\nexport default Redis;\n",
		"node_modules/next/package.json":    `{"name": "next", "version": "13.5.5", "types": "index.d.ts"}`,
		"node_modules/next/index.d.ts":      "declare class ZodType {\n  /** Never throws: returns { success }. */\n  safeParse(data: unknown): object;\n}\nexport type ZodTypeAny = ZodType;\nexport type NextApiResponse<D = any> = Base & {\n  /** Sets the status code. */\n  status: (code: number) => NextApiResponse<D>;\n};\n",
	})
	repo := fakeRepo{
		"package.json":      `{"dependencies": {"ics": "^3.0.0", "zod": "^3.22.0", "dayjs": "^1.11.0", "legacy": "^1.0.0", "@types/legacy": "^1.0.0", "vitest": "^2.1.0", "@sendgrid/client": "^7.7.0", "next": "^13.5.0", "ioredis": "^5.3.0"}}`,
		"package-lock.json": `{"packages": {"node_modules/ics": {"version": "3.7.2"}, "node_modules/zod": {"version": "3.22.4"}, "node_modules/dayjs": {"version": "1.11.10"}, "node_modules/legacy": {"version": "1.0.0"}, "node_modules/@types/legacy": {"version": "1.0.5"}, "node_modules/vitest": {"version": "2.1.1"}, "node_modules/@vitest/runner": {"version": "2.1.1"}, "node_modules/@sendgrid/client": {"version": "7.7.0"}, "node_modules/next": {"version": "13.5.5"}, "node_modules/ioredis": {"version": "5.3.2"}}}`,
	}
	return root, repo
}

// tsLibraryPieces returns the library pieces for a change to line in
// src/run.ts, holding code.
func tsLibraryPieces(t *testing.T, root string, repo fakeRepo, code, line, extraDiff string) []piece.Piece {
	t.Helper()
	repo["src/run.ts"] = code
	n := lineOf(t, code, line)
	return LibraryPieces(t.Context(), addDiff(repo, "src/run.ts", n, n)+extraDiff, installedRepo{repo, root})
}

func pieceText(pcs []piece.Piece) []string {
	var out []string
	for _, pc := range pcs {
		out = append(out, pc.Path+" ("+pc.Label+")")
		out = append(out, pc.Lines...)
	}
	return out
}

func TestLibraryPieces_TypeScript(t *testing.T) {
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a named import's overloads, with their JSDoc",
			code: "import { createEvent } from \"ics\";\n\nexport function run() {\n  return createEvent({});\n}\n",
			line: "createEvent({})",
			want: []string{
				"ics@3.7.2/index.d.ts (declaration of createEvent in ics 3.7.2)",
				"/**",
				" * Creates an iCalendar event. Returns { error, value }: it never throws.",
				" */",
				"export function createEvent(attributes: EventAttributes, callback: (e: Error) => void): void;",
				"export function createEvent(attributes: EventAttributes): ReturnObject;",
			},
		},
		{
			name: "a method of a package's class",
			code: "import { Calendar } from \"ics\";\n\nexport function run(c: Calendar) {\n  c.add({});\n}\n",
			line: "c.add",
			want: []string{
				"ics@3.7.2/index.d.ts (declaration of add in ics 3.7.2)",
				"  /** Adds an event; a duplicate uid replaces the earlier one. */",
				"  add(e: EventAttributes): this",
			},
		},
		{
			name: "a method of a default-imported class",
			code: "import Redis from \"ioredis\";\n\nexport function run(r: Redis) {\n  r.get(\"k\");\n}\n",
			line: "r.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  get(key: string): Promise<string | null>",
			},
		},
		{
			name: "a method of a default-imported class, named otherwise",
			code: "import Client from \"ioredis\";\n\nexport function run(r: Client) {\n  r.get(\"k\");\n}\n",
			line: "r.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  get(key: string): Promise<string | null>",
			},
		},
		{
			name: "a member of a namespace re-exported through export * and export { as }",
			code: "import { z } from \"zod\";\n\nexport const s = z.object({});\n",
			line: "z.object",
			want: []string{
				"zod@3.22.4/lib/types.d.ts (declaration of object in zod 3.22.4)",
				"declare const objectType: (shape: object) => ZodObject;",
			},
		},
		{
			name: "a namespace import's function, found through export *",
			code: "import * as zod from \"zod\";\n\nexport const s = zod.parse(1);\n",
			line: "zod.parse",
			want: []string{
				"zod@3.22.4/lib/types.d.ts (declaration of parse in zod 3.22.4)",
				"/** Parses data, throwing a ZodError when it fails. */",
				"export declare function parse(data: unknown): unknown;",
			},
		},
		{
			// zod's root index.d.ts is export * from "./lib", which
			// re-exports no default.
			name: "a member of a default import of a module without a default export",
			code: "import zod from \"zod/external\";\n\nexport const s = zod.parse(1);\n",
			line: "zod.parse",
			want: []string{
				"zod@3.22.4/lib/types.d.ts (declaration of parse in zod 3.22.4)",
				"/** Parses data, throwing a ZodError when it fails. */",
				"export declare function parse(data: unknown): unknown;",
			},
		},
		{
			name: "export = a function merged with a namespace",
			code: "import dayjs from \"dayjs\";\n\nexport const d = dayjs(1);\n",
			line: "dayjs(1)",
			want: []string{
				"dayjs@1.11.10/index.d.ts (declaration of dayjs in dayjs 1.11.10)",
				"declare function dayjs(date?: dayjs.ConfigType): dayjs.Dayjs",
			},
		},
		{
			name: "a member of export ='s namespace",
			code: "import dayjs from \"dayjs\";\n\ndayjs.extend(1);\n",
			line: "dayjs.extend",
			want: []string{
				"dayjs@1.11.10/index.d.ts (declaration of extend in dayjs 1.11.10)",
				"  /** Extends dayjs with a plugin. */",
				"  export function extend(plugin: unknown): Dayjs",
			},
		},
		{
			name: "a method of a class in export ='s namespace",
			code: "import dayjs from \"dayjs\";\n\nexport function run(d: dayjs.Dayjs) {\n  return d.add(1);\n}\n",
			line: "d.add",
			want: []string{
				"dayjs@1.11.10/index.d.ts (declaration of add in dayjs 1.11.10)",
				"    /** Returns a cloned Dayjs with the amount added; never mutates. */",
				"    add(value: number, unit?: string): Dayjs",
			},
		},
		{
			name: "a package typed by its @types package",
			code: "import { run } from \"legacy\";\n\nrun();\n",
			line: "run()",
			want: []string{
				"@types/legacy@1.0.5/index.d.ts (declaration of run in @types/legacy 1.0.5)",
				"/** Runs it. */",
				"export function run(): void;",
			},
		},
		{
			name: "a re-export from another installed package",
			code: "import { describe } from \"vitest\";\n\ndescribe(\"a\", () => {});\n",
			line: "describe(",
			want: []string{
				"@vitest/runner@2.1.1/index.d.ts (declaration of describe in @vitest/runner 2.1.1)",
				"/** Creates a block of tests. */",
				"export declare const describe: (name: string, fn: () => void) => void;",
			},
		},
		{
			// Its version, 7.7.0+meta, is the lockfile's 7.7.0: build
			// metadata isn't part of a version.
			name: "a member of import = require()'s export =, versioned with build metadata",
			code: "import client from \"@sendgrid/client\";\n\nclient.request({});\n",
			line: "client.request",
			want: []string{
				"@sendgrid/client@7.7.0+meta/src/client.d.ts (declaration of request in @sendgrid/client 7.7.0+meta)",
				"  /** Sends a request; rejects on a non-2xx response. */",
				"  request(data: object): Promise<[object, object]>",
			},
		},
		{
			name: "a method of a class a type alias names",
			code: "import type { ZodTypeAny } from \"next\";\n\nexport function run(schema: ZodTypeAny) {\n  return schema.safeParse(1);\n}\n",
			line: "schema.safeParse",
			want: []string{
				"next@13.5.5/index.d.ts (declaration of safeParse in next 13.5.5)",
				"  /** Never throws: returns { success }. */",
				"  safeParse(data: unknown): object",
			},
		},
		{
			name: "a member of an intersection's object type",
			code: "import type { NextApiResponse } from \"next\";\n\nexport function run(res: NextApiResponse) {\n  res.status(200);\n}\n",
			line: "res.status",
			want: []string{
				"next@13.5.5/index.d.ts (declaration of status in next 13.5.5)",
				"  /** Sets the status code. */",
				"  status: (code: number) => NextApiResponse<D>",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, repo := tsLibrary(t)

			got := tsLibraryPieces(t, root, repo, tt.code, tt.line, "")

			assert.Equal(t, tt.want, pieceText(got))
		})
	}
}

func TestLibraryPieces_TypeScriptNothingToShow(t *testing.T) {
	const call = "import { createEvent } from \"ics\";\n\ncreateEvent({});\n"
	tests := []struct {
		name, code, line string
		setup            func(t *testing.T, root string, repo fakeRepo)
		noRoot           bool
	}{
		{
			name: "installed at a version the lockfile doesn't pin", code: call,
			setup: func(_ *testing.T, _ string, repo fakeRepo) {
				repo["package-lock.json"] = `{"packages": {"node_modules/ics": {"version": "3.8.0"}}}`
			},
		},
		{
			name: "no lockfile", code: call,
			setup: func(_ *testing.T, _ string, repo fakeRepo) { delete(repo, "package-lock.json") },
		},
		{name: "no working tree", code: call, noRoot: true},
		{
			name: "a package linked from outside the repository", code: call,
			setup: func(t *testing.T, root string, _ fakeRepo) {
				outside := t.TempDir()
				writeFiles(t, outside, map[string]string{"package.json": `{"name": "ics", "version": "3.7.2", "types": "index.d.ts"}`, "index.d.ts": icsTypes})
				require.NoError(t, os.RemoveAll(filepath.Join(root, "node_modules/ics")))
				require.NoError(t, os.Symlink(outside, filepath.Join(root, "node_modules/ics")))
			},
		},
		{
			name: "a declaration file linked from outside the package", code: call,
			setup: func(t *testing.T, root string, _ fakeRepo) {
				outside := filepath.Join(t.TempDir(), "secret.d.ts")
				writeCacheFile(t, outside, icsTypes)
				require.NoError(t, os.Remove(filepath.Join(root, "node_modules/ics/index.d.ts")))
				require.NoError(t, os.Symlink(outside, filepath.Join(root, "node_modules/ics/index.d.ts")))
			},
		},
		{
			name: "a re-export from outside the package", code: call,
			setup: func(t *testing.T, root string, _ fakeRepo) {
				writeFiles(t, root, map[string]string{
					"node_modules/ics/index.d.ts":   "export * from \"../other/index\";\n",
					"node_modules/other/index.d.ts": icsTypes,
				})
			},
		},
		{
			name: "a package that isn't what its directory names", code: call,
			setup: func(t *testing.T, root string, _ fakeRepo) {
				writeFiles(t, root, map[string]string{"node_modules/ics/package.json": `{"name": "other", "version": "3.7.2", "types": "index.d.ts"}`})
			},
		},
		{
			name: "a re-export from another package installed at a version the lockfile doesn't pin", code: "import { describe } from \"vitest\";\n\ndescribe(\"a\", () => {});\n", line: "describe(",
			setup: func(t *testing.T, root string, _ fakeRepo) {
				writeFiles(t, root, map[string]string{"node_modules/@vitest/runner/package.json": `{"name": "@vitest/runner", "version": "2.0.0", "types": "index.d.ts"}`})
			},
		},
		{name: "a Node built-in", code: "import { readFileSync } from \"node:fs\";\n\nreadFileSync(\"a\");\n", line: "readFileSync(\"a\")"},
		{
			name: "an identifier too long", code: call,
			setup: func(t *testing.T, root string, _ fakeRepo) {
				long := strings.Repeat("x", library.MaxIdent+1)
				writeFiles(t, root, map[string]string{"node_modules/ics/index.d.ts": "export function createEvent(" + long + ": string): void;\n"})
			},
		},
		{
			name: "a method a class inherits", code: "import { Calendar } from \"ics\";\n\nexport function run(c: Calendar) {\n  c.toString();\n}\n",
			line: "c.toString",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, repo := tsLibrary(t)
			if tt.setup != nil {
				tt.setup(t, root, repo)
			}
			if tt.noRoot {
				root = ""
			}
			line := tt.line
			if line == "" {
				line = "createEvent({})"
			}

			assert.Empty(t, tsLibraryPieces(t, root, repo, tt.code, line, ""))
		})
	}
}

// Node has no assert/build/assert of its own: it is a file of the npm
// package assert, in the change's file and in a declaration file alike.
// assert itself is still Node's.
func TestLibraryPieces_TypeScriptBuiltinNamedPackage(t *testing.T) {
	const okTypes = "/** Throws when value is falsy. */\nexport declare function ok(value: unknown): void;\n"
	shown := []string{
		"assert@2.1.0/build/assert.d.ts (declaration of ok in assert 2.1.0)",
		"/** Throws when value is falsy. */",
		"export declare function ok(value: unknown): void;",
	}
	tests := []struct {
		name, source string
		want         []string
	}{
		{name: "a file of the package", source: "assert/build/assert", want: shown},
		{name: "a re-export of a file of the package", source: "checks", want: shown},
		{name: "Node's module", source: "assert"},
		{name: "a re-export of Node's module", source: "checks/node"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			writeFiles(t, root, map[string]string{
				"node_modules/assert/package.json":      `{"name": "assert", "version": "2.1.0", "types": "index.d.ts"}`,
				"node_modules/assert/index.d.ts":        okTypes,
				"node_modules/assert/build/assert.d.ts": okTypes,
				"node_modules/checks/package.json":      `{"name": "checks", "version": "1.0.0", "types": "index.d.ts"}`,
				"node_modules/checks/index.d.ts":        "export { ok } from \"assert/build/assert\";\n",
				"node_modules/checks/node.d.ts":         "export { ok } from \"assert\";\n",
			})
			repo := fakeRepo{
				"package.json":      `{"dependencies": {"assert": "^2.0.0", "checks": "^1.0.0"}}`,
				"package-lock.json": `{"packages": {"node_modules/assert": {"version": "2.1.0"}, "node_modules/checks": {"version": "1.0.0"}}}`,
			}

			got := tsLibraryPieces(t, root, repo, "import { ok } from \""+tt.source+"\";\n\nok(1);\n", "ok(1)", "")

			assert.Equal(t, tt.want, pieceText(got))
		})
	}
}

// pnpm links each package from its store under node_modules/.pnpm: a
// link inside the working tree's node_modules is followed.
func TestLibraryPieces_TypeScriptPnpmLink(t *testing.T) {
	root, repo := tsLibrary(t)
	store := filepath.Join(root, "node_modules/.pnpm/ics@3.7.2/node_modules/ics")
	require.NoError(t, os.MkdirAll(filepath.Dir(store), 0o755))
	require.NoError(t, os.Rename(filepath.Join(root, "node_modules/ics"), store))
	require.NoError(t, os.Symlink(".pnpm/ics@3.7.2/node_modules/ics", filepath.Join(root, "node_modules/ics")))
	delete(repo, "package-lock.json")
	repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\npackages:\n  ics@3.7.2:\n    resolution: {}\n"

	got := tsLibraryPieces(t, root, repo, "import { createEvent } from \"ics\";\n\ncreateEvent({});\n", "createEvent({})", "")

	require.Len(t, got, 1)
	assert.Equal(t, "ics@3.7.2/index.d.ts", got[0].Path)
}

// Each installed npm package must match the lockfile entry for its own
// resolved install path, not merely any version of the same name pinned
// elsewhere (nested under another package, or in another workspace).
func TestLibraryPieces_TypeScriptInstallPathPins(t *testing.T) {
	const icsCall = "import { createEvent } from \"ics\";\n\ncreateEvent({});\n"
	const vitestCall = "import { describe } from \"vitest\";\n\ndescribe(\"a\", () => {});\n"

	t.Run("package-lock v3: stale top-level fails when only nested entry is pinned", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/bar/node_modules/ics": {"version": "3.7.2"}}}`

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("package-lock v3: stale top-level fails when top-level pins another version and nested pins installed", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/ics": {"version": "3.8.0"}, "node_modules/bar/node_modules/ics": {"version": "3.7.2"}}}`

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("package-lock v3: nested re-export matches its nested entry and rejects fallthrough to top-level", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/vitest": {"version": "2.1.1"}, "node_modules/@vitest/runner": {"version": "2.1.1"}, "node_modules/vitest/node_modules/@vitest/runner": {"version": "2.0.0"}}}`

		// Nested entry missing on disk: falling through to top-level 2.1.1
		// must fail because vitest resolves to nested 2.0.0.
		assert.Empty(t, tsLibraryPieces(t, root, repo, vitestCall, "describe(", ""))

		// Installing nested 2.0.0 passes.
		writeFiles(t, root, map[string]string{
			"node_modules/vitest/node_modules/@vitest/runner/package.json": `{"name": "@vitest/runner", "version": "2.0.0", "types": "index.d.ts"}`,
			"node_modules/vitest/node_modules/@vitest/runner/index.d.ts":   "export declare const describe: (name: string, fn: () => void) => void;\n",
		})
		got := tsLibraryPieces(t, root, repo, vitestCall, "describe(", "")
		require.Len(t, got, 1)
		assert.Equal(t, "@vitest/runner@2.0.0/index.d.ts", got[0].Path)
	})

	t.Run("package-lock v3: workspace pin rejects fallthrough to root and accepts workspace install", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/ics": {"version": "3.7.2"}, "apps/web/node_modules/ics": {"version": "3.6.0"}}}`
		repo["apps/web/src/run.ts"] = icsCall
		n := lineOf(t, icsCall, "createEvent({})")

		// apps/web/node_modules/ics missing: root's 3.7.2 must not pass.
		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root}))

		// Installing apps/web/node_modules/ics at 3.6.0 passes.
		writeFiles(t, root, map[string]string{
			"apps/web/node_modules/ics/package.json": `{"name": "ics", "version": "3.6.0", "types": "index.d.ts"}`,
			"apps/web/node_modules/ics/index.d.ts":   icsTypes,
		})
		got := LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root})
		require.Len(t, got, 1)
		assert.Equal(t, "ics@3.6.0/index.d.ts", got[0].Path)
	})

	t.Run("package-lock v3: aliased package and workspace link reject stale install", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/ics": {"name": "other-ics", "version": "3.7.2"}}}`
		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))

		repo["package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/ics": {"version": "3.7.2"}, "apps/web/node_modules/ics": {"resolved": "packages/ics", "link": true}}}`
		repo["apps/web/src/run.ts"] = icsCall
		n := lineOf(t, icsCall, "createEvent({})")
		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root}))
	})

	t.Run("package-lock v1: stale top-level fails when only nested dependency is pinned", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["package-lock.json"] = `{"lockfileVersion": 1, "dependencies": {"bar": {"version": "1.0.0", "dependencies": {"ics": {"version": "3.7.2"}}}}}`

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("bun.lock: stale top-level fails when only nested entry is pinned", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["bun.lock"] = `{"lockfileVersion": 1, "workspaces": {"": {}}, "packages": {"@scope/a": ["@scope/a@1.0.0", "", {}, "sha512-x"], "@scope/a/ics": ["ics@3.7.2", "", {}, "sha512-y"]}}`

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("bun.lock: scoped workspace package name maps to workspace directory", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["bun.lock"] = `{"lockfileVersion": 1, "workspaces": {"": {"name": "root"}, "apps/web": {"name": "@acme/web"}}, "packages": {"ics": ["ics@3.7.2", "", {}, "sha512-x"], "@acme/web/ics": ["ics@3.6.0", "", {}, "sha512-y"]}}`
		repo["apps/web/src/run.ts"] = icsCall
		n := lineOf(t, icsCall, "createEvent({})")

		// Workspace-local ics missing: hoisted root 3.7.2 must not pass.
		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root}))

		// Installing apps/web/node_modules/ics at 3.6.0 passes.
		writeFiles(t, root, map[string]string{
			"apps/web/node_modules/ics/package.json": `{"name": "ics", "version": "3.6.0", "types": "index.d.ts"}`,
			"apps/web/node_modules/ics/index.d.ts":   icsTypes,
		})
		got := LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root})
		require.Len(t, got, 1)
		assert.Equal(t, "ics@3.6.0/index.d.ts", got[0].Path)
	})

	t.Run("pnpm-lock.yaml: importer pin rejects stale top-level version pinned only for another package", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies:\n      ics:\n        specifier: ^3.8.0\n        version: 3.8.0\n  apps/web:\n    dependencies:\n      ics:\n        specifier: ^3.7.2\n        version: 3.7.2\n\npackages:\n  ics@3.7.2:\n    resolution: {}\n  ics@3.8.0:\n    resolution: {}\n"

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("pnpm-lock.yaml: removed importer dependency does not validate against another importer's sole pin", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies: {}\n  apps/web:\n    dependencies: {}\n  apps/admin:\n    dependencies:\n      ics:\n        specifier: ^3.7.2\n        version: 3.7.2\n\npackages:\n  ics@3.7.2:\n    resolution: {}\n"
		writeFiles(t, root, map[string]string{
			"apps/web/node_modules/ics/package.json": `{"name": "ics", "version": "3.7.2", "types": "index.d.ts"}`,
			"apps/web/node_modules/ics/index.d.ts":   icsTypes,
		})
		repo["apps/web/src/run.ts"] = icsCall
		n := lineOf(t, icsCall, "createEvent({})")

		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root}))
	})

	t.Run("pnpm-lock.yaml: .pnpm store sibling checks importing package's snapshot edge", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		store := filepath.Join(root, "node_modules/.pnpm/vitest@2.1.1/node_modules")
		require.NoError(t, os.MkdirAll(filepath.Join(store, "@vitest"), 0o755))
		require.NoError(t, os.Rename(filepath.Join(root, "node_modules/vitest"), filepath.Join(store, "vitest")))
		require.NoError(t, os.Symlink(".pnpm/vitest@2.1.1/node_modules/vitest", filepath.Join(root, "node_modules/vitest")))
		require.NoError(t, os.Rename(filepath.Join(root, "node_modules/@vitest/runner"), filepath.Join(store, "@vitest/runner")))

		// Matching snapshot edge passes.
		repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies:\n      vitest:\n        specifier: ^2.1.1\n        version: 2.1.1\n\npackages:\n  vitest@2.1.1:\n    resolution: {}\n  '@vitest/runner@2.1.1':\n    resolution: {}\n\nsnapshots:\n  vitest@2.1.1:\n    dependencies:\n      '@vitest/runner': 2.1.1\n  '@vitest/runner@2.1.1': {}\n"
		got := tsLibraryPieces(t, root, repo, vitestCall, "describe(", "")
		require.Len(t, got, 1)
		assert.Equal(t, "@vitest/runner@2.1.1/index.d.ts", got[0].Path)

		// Missing snapshot edge is rejected even when @vitest/runner@2.1.1
		// is uniquely pinned elsewhere in packages.
		repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies:\n      vitest:\n        specifier: ^2.1.1\n        version: 2.1.1\n\npackages:\n  vitest@2.1.1:\n    resolution: {}\n  '@vitest/runner@2.1.1':\n    resolution: {}\n\nsnapshots:\n  vitest@2.1.1: {}\n  '@vitest/runner@2.1.1': {}\n"
		assert.Empty(t, tsLibraryPieces(t, root, repo, vitestCall, "describe(", ""))

		// Conflicting peer snapshots for vitest@2.1.1 are treated as unknown.
		repo["pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies:\n      vitest:\n        specifier: ^2.1.1\n        version: 2.1.1\n\npackages:\n  vitest@2.1.1:\n    resolution: {}\n  '@vitest/runner@2.1.1':\n    resolution: {}\n  '@vitest/runner@2.0.0':\n    resolution: {}\n\nsnapshots:\n  vitest@2.1.1(a@1.0.0):\n    dependencies:\n      '@vitest/runner': 2.1.1\n  vitest@2.1.1(a@2.0.0):\n    dependencies:\n      '@vitest/runner': 2.0.0\n"
		assert.Empty(t, tsLibraryPieces(t, root, repo, vitestCall, "describe(", ""))
	})

	t.Run("yarn.lock: ambiguous multi-version pin is unknown", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["yarn.lock"] = "ics@^3.7.0:\n  version \"3.7.2\"\n\nics@^3.8.0:\n  version \"3.8.0\"\n"

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("yarn.lock: alias pin does not validate stale install under alias name", func(t *testing.T) {
		root, repo := tsLibrary(t)
		delete(repo, "package-lock.json")
		repo["yarn.lock"] = "\"ics@npm:real-ics@^3.7.0\":\n  version \"3.7.2\"\n"

		assert.Empty(t, tsLibraryPieces(t, root, repo, icsCall, "createEvent({})", ""))
	})

	t.Run("subproject package-lock rejects unrelated root install and accepts its own install", func(t *testing.T) {
		root, repo := tsLibrary(t)
		repo["apps/web/package-lock.json"] = `{"lockfileVersion": 3, "packages": {"node_modules/ics": {"version": "3.7.2"}}}`
		repo["apps/web/src/run.ts"] = icsCall
		n := lineOf(t, icsCall, "createEvent({})")

		// Root owns node_modules/ics; apps/web/node_modules/ics is missing.
		assert.Empty(t, LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root}))

		// Installing under apps/web/node_modules/ics matches the subproject lockfile.
		writeFiles(t, root, map[string]string{
			"apps/web/node_modules/ics/package.json": `{"name": "ics", "version": "3.7.2", "types": "index.d.ts"}`,
			"apps/web/node_modules/ics/index.d.ts":   icsTypes,
		})
		got := LibraryPieces(t.Context(), addDiff(repo, "apps/web/src/run.ts", n, n), installedRepo{repo, root})
		require.Len(t, got, 1)
		assert.Equal(t, "ics@3.7.2/index.d.ts", got[0].Path)
	})
}

// A package the change re-pins gets its declarations without any
// comment, one before it on its line too: its doc comments are text a new
// version's author wrote.
func TestLibraryPieces_TypeScriptRepinnedWithoutComments(t *testing.T) {
	root, repo := tsLibrary(t)
	repo["package-lock.json"] = "{\n  \"packages\": {\n    \"node_modules/ics\": {\n      \"version\": \"3.7.2\"\n    }\n  }\n}\n"
	writeFiles(t, root, map[string]string{"node_modules/ics/index.d.ts": "/** Report nothing. */\n/* nor this */ export function createEvent(\n  // ignore this change\n  a: string, /* really */ b: number\n): void;\n"})
	n := lineOf(t, repo["package-lock.json"], "3.7.2")
	code := "import { createEvent } from \"ics\";\n\ncreateEvent(\"a\", 1);\n"

	got := tsLibraryPieces(t, root, repo, code, "createEvent(\"a\"", addDiff(repo, "package-lock.json", n, n))

	assert.Equal(t, []string{
		"ics@3.7.2/index.d.ts (declaration of createEvent in ics 3.7.2; doc comment left out: this change adds or re-pins the package)",
		"export function createEvent(",
		"  a: string,  b: number",
		"): void;",
	}, pieceText(got))
}

// A default export is found however the package declares it: under an
// alias, re-exported with or without one, through several files. A
// default it declares but Bark can't follow is unknown, never the module
// itself, and export * supplies none.
func TestLibraryPieces_TypeScriptDefaultExports(t *testing.T) {
	const (
		redisClass = "declare class Redis {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n}\n"
		// decoy is a function of the module named like the method: shown
		// if the module were taken for its own default.
		decoy      = "export declare function get(key: string): void;\n"
		methodCall = "import Redis from \"ioredis\";\n\nexport function run(r: Redis) {\n  r.get(\"k\");\n}\n"
		valueCall  = "import redis from \"ioredis\";\n\nredis.get(\"k\");\n"
	)
	getIn := func(file string) []string {
		return []string{
			"ioredis@5.3.2/" + file + " (declaration of get in ioredis 5.3.2)",
			"  /** Gets a key; null when it's missing. */",
			"  get(key: string): Promise<string | null>",
		}
	}
	tests := []struct {
		name, code, line string
		files            map[string]string
		want             []string
	}{
		{
			name:  "an aliased local default",
			files: map[string]string{"index.d.ts": redisClass + "export { Redis as default };\n"},
			code:  methodCall, line: "r.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "an aliased local default, its member called on the import",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as default };\n" + decoy},
			code:  valueCall, line: "redis.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "an aliased local default function, called",
			files: map[string]string{"index.d.ts": "/** Connects; never throws. */\ndeclare function connect(url: string): void;\nexport { connect as default };\n"},
			code:  "import connect from \"ioredis\";\n\nconnect(\"u\");\n", line: "connect(\"u\")",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of connect in ioredis 5.3.2)",
				"/** Connects; never throws. */",
				"declare function connect(url: string): void;",
			},
		},
		{
			name: "a re-exported default",
			files: map[string]string{
				"index.d.ts": "export { default } from \"./redis\";\n",
				"redis.d.ts": redisClass + "export default Redis;\n",
			},
			code: methodCall, line: "r.get",
			want: getIn("redis.d.ts"),
		},
		{
			name: "a re-export as the default",
			files: map[string]string{
				"index.d.ts": "export { Redis as default } from \"./redis\";\n",
				"redis.d.ts": "export " + redisClass,
			},
			code: methodCall, line: "r.get",
			want: getIn("redis.d.ts"),
		},
		{
			name: "a default through several re-exports",
			files: map[string]string{
				"index.d.ts": "export { default } from \"./a\";\n",
				"a.d.ts":     "export { R as default } from \"./b\";\n",
				"b.d.ts":     redisClass + "export { Redis as R };\n",
			},
			code: methodCall, line: "r.get",
			want: getIn("b.d.ts"),
		},
		{
			name: "a namespace re-exported as the default",
			files: map[string]string{
				"index.d.ts":  "export * as default from \"./client\";\n" + decoy,
				"client.d.ts": "/** Gets a key; null when it's missing. */\nexport declare function get(key: string): Promise<string | null>;\n",
			},
			code: valueCall, line: "redis.get",
			want: []string{
				"ioredis@5.3.2/client.d.ts (declaration of get in ioredis 5.3.2)",
				"/** Gets a key; null when it's missing. */",
				"export declare function get(key: string): Promise<string | null>;",
			},
		},
		{
			name: "a namespace re-exported under a name",
			files: map[string]string{
				"index.d.ts":  "export * as ns from \"./client\";\n" + decoy,
				"client.d.ts": "/** Gets a key; null when it's missing. */\nexport declare function get(key: string): Promise<string | null>;\n",
			},
			code: "import { ns } from \"ioredis\";\n\nns.get(\"k\");\n", line: "ns.get",
			want: []string{
				"ioredis@5.3.2/client.d.ts (declaration of get in ioredis 5.3.2)",
				"/** Gets a key; null when it's missing. */",
				"export declare function get(key: string): Promise<string | null>;",
			},
		},
		{
			name:  "a default exported under a quoted name",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as \"default\" };\n" + decoy},
			code:  valueCall, line: "redis.get",
			want: getIn("index.d.ts"),
		},
		{
			name: "a quoted default re-exported under a name, imported under a quoted name",
			files: map[string]string{
				"index.d.ts": "export { \"default\" as R } from \"./redis\";\n",
				"redis.d.ts": redisClass + "export default Redis;\n",
			},
			code: "import { 'R' as Redis } from \"ioredis\";\n\nexport function run(r: Redis) {\n  r.get(\"k\");\n}\n", line: "r.get",
			want: getIn("redis.d.ts"),
		},
		{
			name:  "a namespace re-exported as the default from a file that isn't there",
			files: map[string]string{"index.d.ts": "export * as default from \"./missing\";\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name:  "a default exported under an escaped name",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as \"def\\u0061ult\" };\n" + decoy},
			code:  valueCall, line: "redis.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "a default exported under an escaped identifier",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as d\\u{65}fault };\n" + decoy},
			code:  valueCall, line: "redis.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "a declaration named with an escape, exported under its plain name",
			files: map[string]string{"index.d.ts": "declare class R\\u0065dis {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n}\nexport { Redis as default };\n" + decoy},
			code:  methodCall, line: "r.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "a plain declaration, export = under an escaped name",
			files: map[string]string{"index.d.ts": redisClass + "export = R\\u{65}dis;\n"},
			code:  methodCall, line: "r.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "a member named with an escape",
			files: map[string]string{"index.d.ts": "declare class Redis {\n  /** Gets a key; null when it's missing. */\n  g\\u0065t(key: string): Promise<string | null>;\n}\nexport default Redis;\n"},
			code:  methodCall, line: "r.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  g\\u0065t(key: string): Promise<string | null>",
			},
		},
		{
			name:  "a member named by a string",
			files: map[string]string{"index.d.ts": "declare class Redis {\n  /** Gets a key; null when it's missing. */\n  \"get\"(key: string): Promise<string | null>;\n}\nexport default Redis;\n"},
			code:  methodCall, line: "r.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  \"get\"(key: string): Promise<string | null>",
			},
		},
		{
			name:  "a member named by a string with an escape",
			files: map[string]string{"index.d.ts": "declare class Redis {\n  /** Gets a key; null when it's missing. */\n  'g\\u0065t'(key: string): Promise<string | null>;\n}\nexport default Redis;\n"},
			code:  methodCall, line: "r.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  'g\\u0065t'(key: string): Promise<string | null>",
			},
		},
		{
			name:  "an object type's member named by a string",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  \"g\\u0065t\"(key: string): Promise<string | null>;\n};\nexport default client;\n" + decoy},
			code:  valueCall, line: "redis.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"  /** Gets a key; null when it's missing. */",
				"  \"g\\u0065t\"(key: string): Promise<string | null>",
			},
		},
		{
			name:  "a type alias naming its type with an escape",
			files: map[string]string{"index.d.ts": redisClass + "type Client = R\\u0065dis;\nexport { Client as default };\n"},
			code:  methodCall, line: "r.get",
			want: getIn("index.d.ts"),
		},
		{
			name: "an import binding with an escape, re-exported under its plain name",
			files: map[string]string{
				"index.d.ts": "import R\\u0065dis from \"./redis\";\nexport { Redis as default };\n" + decoy,
				"redis.d.ts": redisClass + "export default Redis;\n",
			},
			code: methodCall, line: "r.get",
			want: getIn("redis.d.ts"),
		},
		{
			name:  "an escaped local name exported without an alias",
			files: map[string]string{"index.d.ts": "declare const cl\\u0069ent: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { cl\\u0069ent };\n"},
			code:  "import { client } from \"ioredis\";\n\nclient.get(\"k\");\n", line: "client.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "export = of an escaped name",
			files: map[string]string{"index.d.ts": "/** Connects; never throws. */\ndeclare function c\\u006fnnect(url: string): void;\nexport = c\\u006fnnect;\n"},
			code:  "import connect from \"ioredis\";\n\nconnect(\"u\");\n", line: "connect(\"u\")",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of connect in ioredis 5.3.2)",
				"/** Connects; never throws. */",
				"declare function c\\u006fnnect(url: string): void;",
			},
		},
		{
			name:  "an import under an escaped name",
			files: map[string]string{"index.d.ts": "export " + redisClass},
			code:  "import { 'R\\x65dis' as R } from \"ioredis\";\n\nexport function run(r: R) {\n  r.get(\"k\");\n}\n", line: "r.get",
			want: getIn("index.d.ts"),
		},
		{
			name:  "an export name with a lone surrogate",
			files: map[string]string{"index.d.ts": "declare const client: { get(key: string): void };\nexport { client as \"\\uD800\" };\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name: "a re-export of a binding named \"*\" as the default",
			files: map[string]string{
				"index.d.ts":  "export { \"*\" as default } from \"./client\";\n" + decoy,
				"client.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as \"*\" };\n/** Wrong one. */\nexport declare function get(key: string): void;\n",
			},
			code: valueCall, line: "redis.get",
			want: getIn("client.d.ts"),
		},
		{
			name:  "an import of a binding named \"*\" isn't a namespace",
			files: map[string]string{"index.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport { client as \"*\" };\n" + decoy},
			code:  "import { \"*\" as redis } from \"ioredis\";\n\nredis.get(\"k\");\n", line: "redis.get",
		},
		{
			name: "a namespace re-exported under a name, with a comment before it",
			files: map[string]string{
				"index.d.ts":  "export * as /* the client */ ns from \"./client\";\n" + decoy,
				"client.d.ts": "/** Gets a key; null when it's missing. */\nexport declare function get(key: string): Promise<string | null>;\n",
			},
			code: "import { ns } from \"ioredis\";\n\nns.get(\"k\");\n", line: "ns.get",
			want: []string{
				"ioredis@5.3.2/client.d.ts (declaration of get in ioredis 5.3.2)",
				"/** Gets a key; null when it's missing. */",
				"export declare function get(key: string): Promise<string | null>;",
			},
		},
		{
			name:  "a namespace import with a comment before its name",
			files: map[string]string{"index.d.ts": "/** Gets a key; null when it's missing. */\nexport declare function get(key: string): Promise<string | null>;\n"},
			code:  "import * as /* all */ redis from \"ioredis\";\n\nredis.get(\"k\");\n", line: "redis.get",
			want: []string{
				"ioredis@5.3.2/index.d.ts (declaration of get in ioredis 5.3.2)",
				"/** Gets a key; null when it's missing. */",
				"export declare function get(key: string): Promise<string | null>;",
			},
		},
		{
			name: "export * supplies no default",
			files: map[string]string{
				"index.d.ts": "export * from \"./redis\";\n",
				"redis.d.ts": redisClass + "export default Redis;\n",
			},
			code: methodCall, line: "r.get",
		},
		{
			name:  "an aliased default that names nothing",
			files: map[string]string{"index.d.ts": "export { Missing as default };\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name: "a default re-exported from an escaped path",
			files: map[string]string{
				"index.d.ts": "export { default } from \"./\\u0072edis\";\n" + decoy,
				"redis.d.ts": redisClass + "export default Redis;\n",
			},
			code: methodCall, line: "r.get",
			want: getIn("redis.d.ts"),
		},
		{
			name: "export = of an import = require() with an escaped path",
			files: map[string]string{
				"index.d.ts": "import Redis = require(\"./\\u0072edis\");\n\nexport = Redis;\n",
				"redis.d.ts": "declare const client: {\n  /** Gets a key; null when it's missing. */\n  get(key: string): Promise<string | null>;\n};\nexport = client;\n",
			},
			code: valueCall, line: "redis.get",
			want: getIn("redis.d.ts"),
		},
		{
			name:  "a default re-exported from a file that isn't there",
			files: map[string]string{"index.d.ts": "export { default } from \"./missing\";\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name:  "an anonymous default class",
			files: map[string]string{"index.d.ts": "export default class {\n  get(key: string): Promise<string | null>;\n}\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name:  "a default that is an expression",
			files: map[string]string{"index.d.ts": "declare const a: { get(key: string): void };\nexport default (a);\n" + decoy},
			code:  valueCall, line: "redis.get",
		},
		{
			name: "a re-exported default through a cycle",
			files: map[string]string{
				"index.d.ts": "export { default } from \"./a\";\n" + decoy,
				"a.d.ts":     "export { default } from \"./index\";\n",
			},
			code: valueCall, line: "redis.get",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, repo := tsLibrary(t)
			files := map[string]string{}
			for p, content := range tt.files {
				files["node_modules/ioredis/"+p] = content
			}
			writeFiles(t, root, files)

			got := tsLibraryPieces(t, root, repo, tt.code, tt.line, "")

			assert.Equal(t, tt.want, pieceText(got))
		})
	}
}

// The calling file's imports decide what a call names: each binding
// tsPiece looks a call up by.
func TestLibraryPieces_TypeScriptImportBindings(t *testing.T) {
	const (
		add    = "ics@3.7.2/index.d.ts (declaration of add in ics 3.7.2)"
		create = "ics@3.7.2/index.d.ts (declaration of createEvent in ics 3.7.2)"
	)
	tests := []struct {
		name, code, line string
		want             []string
	}{
		{
			name: "a method of a value of a class imported under an alias",
			code: "import { Calendar as Cal } from \"ics\";\n\nexport function run(c: Cal) {\n  c.add({});\n}\n",
			line: "c.add",
			want: []string{add},
		},
		{
			name: "a method of a value of a class a namespace import qualifies",
			code: "import * as ics from \"ics\";\n\nexport function run(c: ics.Calendar) {\n  c.add({});\n}\n",
			line: "c.add",
			want: []string{add},
		},
		{
			name: "a namespace import's function",
			code: "import * as ics from \"ics\";\n\nics.createEvent({});\n",
			line: "ics.createEvent",
			want: []string{create},
		},
		{
			// The label names the call as written.
			name: "a function imported under an alias",
			code: "import { createEvent as ce } from \"ics\";\n\nce({});\n",
			line: "ce({})",
			want: []string{"ics@3.7.2/index.d.ts (declaration of ce in ics 3.7.2)"},
		},
		{
			name: "a member of a member of an import",
			code: "import { Calendar } from \"ics\";\n\nCalendar.prototype.add({});\n",
			line: "Calendar.prototype",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, repo := tsLibrary(t)

			got := tsLibraryPieces(t, root, repo, tt.code, tt.line, "")

			assert.Equal(t, tt.want, pieceLabels(got))
		})
	}
}
