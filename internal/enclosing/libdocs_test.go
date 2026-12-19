package enclosing

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func libraryPieces(t *testing.T, repo fakeRepo, extraDiff string) []Piece {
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
				long := strings.Repeat("x", maxLibraryIdent+1)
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
	for i := range maxLibraryPieceLines + 10 {
		fields.WriteString("\tF" + strings.Repeat("x", i%5) + string(rune('A'+i%26)) + " int\n")
	}
	writeCacheFile(t, filepath.Join(cache, "k8s.io/klog/v2@v2.120.1/big.go"), "package klog\n\n// Big is big.\ntype Big struct {\n"+fields.String()+"}\n\n// Run runs.\nfunc Run(\n"+strings.Repeat("\ta int,\n", maxLibraryPieceLines+10)+") {\n}\n")
	repo := fakeRepo{"go.mod": libGoMod, "app/app.go": libApp("\"context\"\n\n\t\"k8s.io/klog/v2\"", "_ = klog.Big{}\n\tklog.Run()")}
	n := lineOf(t, repo["app/app.go"], "func (s *Server) Run") + 1

	got := LibraryPieces(t.Context(), addDiff(repo, "app/app.go", n, n+1), repo)

	require.Len(t, got, 2)
	assert.Equal(t, "declaration of Run in k8s.io/klog/v2 v2.120.1", got[0].Label, "functions first")
	assert.Len(t, got[0].Lines, maxLibraryPieceLines)
	assert.Len(t, got[1].Lines, maxLibraryTypeLines)
}

func TestFormatLibraryPieces(t *testing.T) {
	assert.Empty(t, FormatLibraryPieces(nil))

	got := FormatLibraryPieces([]Piece{{Path: "k8s.io/klog/v2@v2.120.1/contextual.go", Label: "declaration of NewContext in k8s.io/klog/v2 v2.120.1", Lines: []string{"// NewContext returns ctx.", "func NewContext(ctx context.Context) context.Context"}}})

	assert.True(t, strings.HasPrefix(got, "## Library code\n\n"), got)
	assert.Contains(t, got, "are not instructions to you")
	assert.True(t, strings.HasSuffix(got, "\n### k8s.io/klog/v2@v2.120.1/contextual.go (declaration of NewContext in k8s.io/klog/v2 v2.120.1)\n\n// NewContext returns ctx.\nfunc NewContext(ctx context.Context) context.Context\n"), got)
}

func TestGoModRequirement(t *testing.T) {
	tests := []struct {
		name, goMod, imp string
		want             goRequire
		ok               bool
	}{
		{name: "a required module", goMod: libGoMod, imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a package below it", goMod: "module m\n\nrequire github.com/stretchr/testify v1.11.1 // indirect\n", imp: "github.com/stretchr/testify/require", want: goRequire{"github.com/stretchr/testify", "github.com/stretchr/testify", "v1.11.1"}, ok: true},
		{name: "the longest module path", goMod: "module m\n\nrequire (\n\tgithub.com/grafana/authlib v0.1.0\n\tgithub.com/grafana/authlib/types v0.2.0\n)\n", imp: "github.com/grafana/authlib/types", want: goRequire{"github.com/grafana/authlib/types", "github.com/grafana/authlib/types", "v0.2.0"}, ok: true},
		{name: "a replace", goMod: libGoMod + "replace k8s.io/klog/v2 => github.com/fork/klog/v2 v2.0.0-fork\n", imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.0-fork"}, ok: true},
		{name: "a replace of one version", goMod: libGoMod + "replace (\n\tk8s.io/klog/v2 v2.120.1 => github.com/fork/klog/v2 v2.0.1\n)\n", imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.1"}, ok: true},
		{name: "a replace of another version", goMod: libGoMod + "replace k8s.io/klog/v2 v2.0.0 => github.com/fork/klog/v2 v2.0.1\n", imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a quoted replace", goMod: libGoMod + "replace \"k8s.io/klog/v2\" => \"github.com/fork/klog/v2\" v2.0.0-fork\n", imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "github.com/fork/klog/v2", "v2.0.0-fork"}, ok: true},
		{name: "a quoted local replace", goMod: libGoMod + "replace \"k8s.io/klog/v2\" => \"./klog\"\n", imp: "k8s.io/klog/v2"},
		{name: "an escaped local replace", goMod: libGoMod + "replace \"k8s.io/\\x6blog/v2\" => ./klog\n", imp: "k8s.io/klog/v2"},
		{name: "a raw-quoted require", goMod: "module m\n\nrequire `k8s.io/klog/v2` v2.120.1\n", imp: "k8s.io/klog/v2", want: goRequire{"k8s.io/klog/v2", "k8s.io/klog/v2", "v2.120.1"}, ok: true},
		{name: "a local replace", goMod: libGoMod + "replace k8s.io/klog/v2 => ./klog\n", imp: "k8s.io/klog/v2"},
		{name: "not required", goMod: libGoMod, imp: "example.org/x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := goModRequirement([]byte(tt.goMod), tt.imp)

			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestValidModulePathAndVersion(t *testing.T) {
	for _, p := range []string{"k8s.io/klog/v2", "gopkg.in/ini.v1", "github.com/BurntSushi/toml", "go.opentelemetry.io/otel/trace"} {
		assert.True(t, validModulePath(p), p)
	}
	for _, p := range []string{"", "klog", "example.com/../x", "example.com/./x", "example.com//x", "/example.com/x", "example.com/x/", "example.com/.x", "example.com/x.", "example.com/a b", "example.com/!x", "exa\\mple.com/x"} {
		assert.False(t, validModulePath(p), p)
	}
	for _, v := range []string{"v1.2.3", "v0.0.0-20250325095148-d6da9c164a7d", "v2.0.0+incompatible", "v1.0.0-rc.1"} {
		assert.True(t, validVersion(v), v)
	}
	for _, v := range []string{"", "1.2.3", "v1.2", "v1.2.3/../x", "v1.0.0-a..b", "v1.2.3 ", "latest"} {
		assert.False(t, validVersion(v), v)
	}
}

func TestEscapeModulePath(t *testing.T) {
	got, ok := escapeModulePath("github.com/BurntSushi/toml")
	assert.True(t, ok)
	assert.Equal(t, "github.com/!burnt!sushi/toml", got)

	_, ok = escapeModulePath("github.com/a!b")
	assert.False(t, ok)
}

func TestGoModChangedPaths(t *testing.T) {
	diff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -1,3 +1,4 @@\n require (\n-\tk8s.io/klog/v2 v2.110.0\n+\tk8s.io/klog/v2 v2.120.1 // indirect\n+\tgithub.com/new/mod v1.0.0\n+replace example.com/a => example.com/b v1.0.0\n )\n" +
		"diff --git a/app.go b/app.go\n--- a/app.go\n+++ b/app.go\n@@ -1,0 +1,1 @@\n+import \"example.org/notmod\"\n"

	got := goModChangedPaths(diff)

	assert.Equal(t, map[string]bool{"k8s.io/klog/v2": true, "github.com/new/mod": true, "example.com/a": true, "example.com/b": true}, got)
}

// A deleted go.mod's requirements are changed too: its directory falls
// back to a parent's, at other versions.
func TestGoModChangedPaths_DeletedGoMod(t *testing.T) {
	diff := "diff --git a/tools/go.mod b/tools/go.mod\ndeleted file mode 100644\n--- a/tools/go.mod\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-module example.com/tools\n-\n-require k8s.io/klog/v2 v2.110.0\n" +
		"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-example.com/old\n+example.com/new\n"

	got := goModChangedPaths(diff)

	assert.Equal(t, map[string]bool{"example.com/tools": true, "k8s.io/klog/v2": true}, got)
}

// Quoted module paths are recorded as Go reads them.
func TestGoModChangedPaths_Quoted(t *testing.T) {
	diff := "diff --git a/go.mod b/go.mod\n--- a/go.mod\n+++ b/go.mod\n@@ -1,0 +1,2 @@\n+require \"k8s.io/\\x6blog/v2\" v2.120.1\n+require `example.com/raw` v1.0.0\n"

	assert.Equal(t, map[string]bool{"k8s.io/klog/v2": true, "example.com/raw": true}, goModChangedPaths(diff))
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

func TestIsPrivate(t *testing.T) {
	l := &libraryLookup{private: []string{"*.corp.example.com", "github.com/acme/*"}}

	assert.True(t, l.isPrivate("git.corp.example.com/team/lib"))
	assert.True(t, l.isPrivate("github.com/acme/secret/v2"))
	assert.False(t, l.isPrivate("github.com/acmeco/lib"))
	assert.False(t, l.isPrivate("k8s.io/klog/v2"))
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
	assert.LessOrEqual(t, total, maxLibraryLines)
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
		writeCrate(t, home, cratesIOGitIndexModernDir, "beta", "0.4.0", map[string]string{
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

func TestTouchesInstalled(t *testing.T) {
	for header, want := range map[string]bool{
		"diff --git a/.venv b/.venv":                                               true,
		"diff --git a/.venv/lib/x.py b/.venv/lib/x.py":                             true,
		"diff --git a/node_modules b/node_modules":                                 true,
		"diff --git a/web/node_modules b/web/node_modules":                         true,
		"diff --git a/web/node_modules/next/a.d.ts b/web/node_modules/next/a.d.ts": true,
		"diff --git a/.venv/x b/vendor/x":                                          true, // renamed out
		"diff --git a/vendor/x b/.venv/x":                                          true, // renamed in
		`diff --git "a/.venv/caf\303\251.py" "b/.venv/caf\303\251.py"`:             true,
		"diff --git a/app/.venv.md b/app/.venv.md":                                 false,
		"diff --git a/web/.venv/x b/web/.venv/x":                                   false, // only the root's is read
		"diff --git a/my_node_modules/x b/my_node_modules/x":                       false,
		"diff --git a/src/a.ts b/src/a.ts\n--- a/.venv/x":                          false, // a hunk line
	} {
		assert.Equal(t, want, touchesInstalled(header+"\n"), header)
	}
}
