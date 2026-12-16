package golang

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memRepo is a repository in memory, by path.
type memRepo map[string]string

func (m memRepo) Read(_ context.Context, p string) ([]byte, error) {
	src, ok := m[p]
	if !ok {
		return nil, context.Canceled
	}

	return []byte(src), nil
}

func (m memRepo) Grep(_ context.Context, word string, globs ...string) ([]string, error) {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(word) + `\b`)

	var out []string
	for _, p := range m.match(globs) {
		if re.MatchString(m[p]) {
			out = append(out, p)
		}
	}

	return out, nil
}

// ListFiles matches globs as git pathspecs do: against the whole path, *
// crossing /.
func (m memRepo) ListFiles(_ context.Context, globs ...string) ([]string, error) {
	return m.match(globs), nil
}

func (m memRepo) match(globs []string) []string {
	var out []string
	for p := range m {
		for _, g := range globs {
			re := "^" + strings.ReplaceAll(regexp.QuoteMeta(g), `\*`, ".*") + "$"
			if regexp.MustCompile(re).MatchString(p) {
				out = append(out, p)
				break
			}
		}
	}
	slices.Sort(out)

	return out
}

// newChecker returns the Checker of repo, with the packages of full
// checked with bodies.
func newChecker(t *testing.T, repo memRepo, full ...string) *Checker {
	t.Helper()

	return newCheckerWithTests(t, repo, nil, full...)
}

// newCheckerWithTests returns the Checker of repo, with the packages of
// full checked with bodies, and those of tests with their test files too.
func newCheckerWithTests(t *testing.T, repo memRepo, tests []string, full ...string) *Checker {
	t.Helper()

	dirs := map[string]bool{}
	withTests := map[string]bool{}
	for _, d := range full {
		dirs[d] = true
	}
	for _, d := range tests {
		dirs[d] = true
		withTests[d] = true
	}

	c, err := New(t.Context(), repo, Options{
		Full:               dirs,
		Tests:              withTests,
		MaxGrepFiles:       100,
		MaxImplementations: 2,
	})
	require.NoError(t, err)

	return c
}

func TestModulePath(t *testing.T) {
	tests := map[string]string{
		"module example.com/m\n":                  "example.com/m",
		"// c\nmodule \"example.com/q\" // why\n": "example.com/q",
		"modules example.com/no\n":                "",
		"go 1.22\n":                               "",
		"\tmodule\texample.com/tab\n\ngo 1.22\n":  "example.com/tab",
	}

	for src, want := range tests {
		assert.Equal(t, want, ParseGoMod([]byte(src)).Path, src)
	}
}

func TestChecker_NestedModules(t *testing.T) {
	// A module nested in the repository owns its tree: its directories'
	// import paths are its own, not the outer module's.
	repo := memRepo{
		"go.mod":        "module example.com/m\n",
		"app/a.go":      "package app\n",
		"lib/kv/go.mod": "module example.org/kv\n",
		"lib/kv/kv.go":  "package kv\n",
		"lib/kv/x/x.go": "package x\n",
		"loose/l.go":    "package loose\n",
	}
	c := newChecker(t, repo)

	assert.Equal(t, "example.com/m/app", c.importPath("app"))
	assert.Equal(t, "example.org/kv/x", c.importPath("lib/kv/x"))
	assert.Equal(t, "lib/kv", c.dirOf("example.org/kv"))
	assert.Equal(t, "lib/kv/x", c.dirOf("example.org/kv/x"))
	assert.Empty(t, c.dirOf("example.com/m/lib/kv"), "the nested module's, not the outer one's")
	assert.Empty(t, c.dirOf("example.com/m/none"))
}

func TestChecker_BuildConstraints(t *testing.T) {
	// The package is checked for linux/amd64: a file another build takes
	// is left out of it, and its own types come from the files every
	// build takes.
	repo := memRepo{
		"go.mod":           "module example.com/m\n",
		"store/store.go":   "package store\n\ntype Store struct{}\n",
		"store/linux.go":   "package store\n\ntype Disk struct{}\n",
		"store/windows.go": "//go:build windows\n\npackage store\n\ntype Disk struct{ Win bool }\n",
	}
	c := newChecker(t, repo, "store")

	pkg, xtest := c.files("store", false)
	assert.Len(t, pkg, 2)
	assert.Empty(t, xtest)

	tf := c.fileOf("store/windows.go")
	require.NotNil(t, tf)
	assert.NotNil(t, tf.pkg.Scope().Lookup("Store"), "a file every build takes")
}

// lineOf returns the line of src that holds text, which must be there once.
func lineOf(t *testing.T, src, text string) int {
	t.Helper()

	require.Equal(t, 1, strings.Count(src, text), text)
	return strings.Count(src[:strings.Index(src, text)], "\n") + 1
}

func TestChecker_ArchitectureFeatureTags(t *testing.T) {
	// The build is linux/amd64 wherever Bark runs: a file for amd64.v1
	// is in it, one for another architecture's level isn't.
	repo := memRepo{
		"go.mod":         "module example.com/m\n",
		"store/store.go": "package store\n",
		"store/v1.go":    "//go:build amd64.v1\n\npackage store\n",
		"store/arm.go":   "//go:build arm64.v8.0\n\npackage store\n",
	}
	c := newChecker(t, repo, "store")

	pkg, _ := c.files("store", false)

	var names []string
	for _, f := range pkg {
		names = append(names, c.fset.File(f.Pos()).Name())
	}
	assert.Equal(t, []string{"store/store.go", "store/v1.go"}, names)
}

func TestChecker_PackageNamedLikeATest(t *testing.T) {
	// A package clause ending in _test in a file that isn't a test file
	// is the package's own name.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"fixtures/fixtures.go":  "package fixtures_test\n\nfunc Load() {}\n",
		"fixtures/x_test.go":    "package fixtures_test\n",
		"fixtures/more_test.go": "package fixtures_test\n",
	}
	c := newChecker(t, repo, "fixtures")

	pkg, _ := c.files("fixtures", false)
	assert.Len(t, pkg, 1)
}

func TestChecker_PlatformExternalTestPackage(t *testing.T) {
	// A platform's external test is its own package, app_test.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"app/app.go":            "package app\n",
		"app/x_windows_test.go": "package app_test\n",
	}
	c := newChecker(t, repo, "app")

	tf := c.fileOf("app/x_windows_test.go")
	require.NotNil(t, tf)
	assert.Equal(t, "example.com/m/app_test", tf.pkg.Path())
}

func TestChecker_PlatformExternalTestOfAPlatformPackage(t *testing.T) {
	// The package is Windows' alone: its external test is still app_test.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"app/app_windows.go":    "package app\n",
		"app/x_windows_test.go": "package app_test\n",
	}
	c := newChecker(t, repo, "app")

	tf := c.fileOf("app/x_windows_test.go")
	require.NotNil(t, tf)
	assert.Equal(t, "example.com/m/app_test", tf.pkg.Path())
}

func TestChecker_ExternalTestOfABuildWithNoPackageFiles(t *testing.T) {
	// The Windows build takes no file of package app: its external test
	// is still app_test.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"app/app_linux.go":      "package app\n",
		"app/x_windows_test.go": "package app_test\n",
	}
	c := newChecker(t, repo, "app")

	tf := c.fileOf("app/x_windows_test.go")
	require.NotNil(t, tf)
	assert.Equal(t, "example.com/m/app_test", tf.pkg.Path())
}
