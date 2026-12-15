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

	dirs := map[string]bool{}
	for _, d := range full {
		dirs[d] = true
	}

	c, err := New(t.Context(), repo, Options{
		Full:               dirs,
		Tests:              map[string]bool{},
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
		assert.Equal(t, want, modulePath([]byte(src)), src)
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
