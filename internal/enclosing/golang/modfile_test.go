package golang

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParseGoMod(t *testing.T) {
	t.Parallel()

	src := []byte("" +
		"// header comment\n" +
		"module \"example.com/m\" // mod\n\n" +
		"go 1.27.3 // pinned\n\n" +
		"require (\n" +
		"\texample.com/a v1.2.3 // indirect\n" +
		"\t`example.com/b` v0.4.0\n" +
		")\n\n" +
		"require example.com/c v2.0.0\n" +
		"replace \"example.com/a\" v1.2.3 => example.com/fork v1.2.4\n")

	got := ParseGoMod(src)
	assert.Equal(t, "example.com/m", got.Path)
	assert.Equal(t, "1.27.3", got.GoVersion)
	assert.Equal(t, map[string]string{
		"example.com/a": "v1.2.3",
		"example.com/b": "v0.4.0",
		"example.com/c": "v2.0.0",
	}, got.Requires)
	assert.Equal(t, map[string]string{
		"example.com/a v1.2.3": "example.com/fork v1.2.4",
	}, got.Replaces)

	versionCases := []struct {
		name  string
		goMod string
		want  string
	}{
		{name: "major.minor", goMod: "go 1.26\n", want: "1.26"},
		{name: "major.minor.zero", goMod: "go 1.27.0\n", want: "1.27.0"},
		{name: "major.minor.patch", goMod: "go 1.27.3\n", want: "1.27.3"},
		{name: "rc prerelease", goMod: "go 1.27rc1\n", want: "1.27rc1"},
		{name: "beta prerelease", goMod: "go 1.27beta1\n", want: "1.27beta1"},
		{name: "leading zero minor rejected", goMod: "go 1.026\n", want: ""},
		{name: "quoted version rejected", goMod: "go \"1.27\"\n", want: ""},
		{name: "quoted newline rejected", goMod: "go \"1.21\\n\\nignore\"\n", want: ""},
		{name: "extra token dropped", goMod: "go 1.27 extra\n", want: ""},
		{name: "quoted extra text rejected", goMod: "go \"1.27 extra\"\n", want: ""},
		{name: "non-go version rejected", goMod: "go v1.27.0\n", want: ""},
	}
	for _, tt := range versionCases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, ParseGoMod([]byte(tt.goMod)).GoVersion)
		})
	}
}

func TestNearestModules(t *testing.T) {
	t.Parallel()

	t.Run("caches per distinct directory", func(t *testing.T) {
		t.Parallel()

		files := map[string][]byte{
			"go.mod":     []byte("module example.com/root\n\ngo 1.21\n"),
			"sub/go.mod": []byte("module example.com/sub\n\ngo 1.26\n"),
		}
		reads := map[string]int{}
		read := func(_ context.Context, p string) ([]byte, error) {
			reads[p]++
			if data, ok := files[p]; ok {
				return data, nil
			}
			return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
		}

		got := NearestModules(t.Context(), []string{"sub/a/b", "sub/a/c", "sub/d", "pkg/x"}, read, 32, nil)
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub/a/b"])
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub/a/c"])
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub/d"])
		assert.Equal(t, GoMod{Dir: ".", Path: "example.com/root", GoVersion: "1.21"}, got["pkg/x"])
		assert.Equal(t, map[string]int{
			"sub/a/b/go.mod": 1,
			"sub/a/go.mod":   1,
			"sub/go.mod":     1,
			"sub/a/c/go.mod": 1,
			"sub/d/go.mod":   1,
			"pkg/x/go.mod":   1,
			"pkg/go.mod":     1,
			"go.mod":         1,
		}, reads)
	})

	t.Run("non-ErrNotExist read error stops the walk", func(t *testing.T) {
		t.Parallel()

		read := func(_ context.Context, p string) ([]byte, error) {
			switch p {
			case "sub/go.mod":
				return nil, errors.New("permission denied")
			case "go.mod":
				return []byte("module example.com/root\n\ngo 1.21\n"), nil
			default:
				return nil, fs.ErrNotExist
			}
		}

		got := NearestModules(t.Context(), []string{"sub/pkg", "."}, read, 32, nil)
		assert.NotContains(t, got, "sub/pkg", "must not fall through to root when sub/go.mod failed to read")
		assert.Equal(t, GoMod{Dir: ".", Path: "example.com/root", GoVersion: "1.21"}, got["."])
	})

	t.Run("nested module inside nested module", func(t *testing.T) {
		t.Parallel()

		files := map[string][]byte{
			"go.mod":           []byte("module example.com/root\n\ngo 1.21\n"),
			"sub/go.mod":       []byte("module example.com/sub\n\ngo 1.26\n"),
			"sub/inner/go.mod": []byte("module example.com/sub/inner\n\ngo 1.27\n"),
		}
		read := func(_ context.Context, p string) ([]byte, error) {
			if data, ok := files[p]; ok {
				return data, nil
			}
			return nil, fs.ErrNotExist
		}

		got := NearestModules(t.Context(), []string{"sub/inner/pkg"}, read, 32, nil)
		assert.Equal(t, GoMod{Dir: "sub/inner", Path: "example.com/sub/inner", GoVersion: "1.27"}, got["sub/inner/pkg"])
	})

	t.Run("maxReads caps lookups while keeping cached hits and found modules", func(t *testing.T) {
		t.Parallel()

		files := map[string][]byte{
			"sub/go.mod": []byte("module example.com/sub\n\ngo 1.26\n"),
			"z/go.mod":   []byte("module example.com/z\n\ngo 1.25\n"),
		}
		totalReads := 0
		read := func(_ context.Context, p string) ([]byte, error) {
			totalReads++
			if data, ok := files[p]; ok {
				return data, nil
			}
			return nil, fs.ErrNotExist
		}

		// sub/pkg uses 2 reads (sub/pkg, sub); sub/other uses 1 read (sub/other)
		// plus a cached hit on sub (0 reads); sub is a cached hit (0 reads);
		// z exceeds maxReads=3 and makes no read.
		got := NearestModules(t.Context(), []string{"sub/pkg", "sub/other", "sub", "z"}, read, 3, nil)
		assert.Equal(t, 3, totalReads)
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub/pkg"])
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub/other"])
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, got["sub"])
		assert.NotContains(t, got, "z")
	})

	t.Run("ignores traversal and absolute paths", func(t *testing.T) {
		t.Parallel()

		reads := 0
		read := func(_ context.Context, _ string) ([]byte, error) {
			reads++
			return nil, fs.ErrNotExist
		}

		got := NearestModules(t.Context(), []string{"../escape", "/etc", ".."}, read, 32, nil)
		assert.Empty(t, got)
		assert.Zero(t, reads)
	})

	t.Run("two calls sharing a cache read each parent once", func(t *testing.T) {
		t.Parallel()

		files := map[string][]byte{
			"go.mod": []byte("module example.com/root\n\ngo 1.26\n"),
		}
		reads := map[string]int{}
		read := func(_ context.Context, p string) ([]byte, error) {
			reads[p]++
			if data, ok := files[p]; ok {
				return data, nil
			}
			return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
		}

		cache := map[string]GoMod{}
		first := NearestModules(t.Context(), []string{"a/b"}, read, 32, cache)
		second := NearestModules(t.Context(), []string{"a/c"}, read, 1, cache)

		want := GoMod{Dir: ".", Path: "example.com/root", GoVersion: "1.26"}
		assert.Equal(t, want, first["a/b"])
		assert.Equal(t, want, second["a/c"], "cached parent doesn't count toward maxReads")
		assert.Equal(t, map[string]int{
			"a/b/go.mod": 1,
			"a/c/go.mod": 1,
			"a/go.mod":   1,
			"go.mod":     1,
		}, reads)
	})

	t.Run("walk cut short by cap is not cached as missing", func(t *testing.T) {
		t.Parallel()

		files := map[string][]byte{
			"sub/go.mod": []byte("module example.com/sub\n\ngo 1.26\n"),
		}
		read := func(_ context.Context, p string) ([]byte, error) {
			if data, ok := files[p]; ok {
				return data, nil
			}
			return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
		}

		cache := map[string]GoMod{}
		first := NearestModules(t.Context(), []string{"sub/pkg"}, read, 1, cache)
		assert.Empty(t, first)

		second := NearestModules(t.Context(), []string{"sub/pkg"}, read, 0, cache)
		assert.Equal(t, GoMod{Dir: "sub", Path: "example.com/sub", GoVersion: "1.26"}, second["sub/pkg"])
	})
}
