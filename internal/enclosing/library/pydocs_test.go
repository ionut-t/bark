package library

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPyLibFileAbsolute(t *testing.T) {
	mod := &pyLibFile{module: "a.b.c"}
	pkg := &pyLibFile{module: "a.b", pkg: true}

	assert.Equal(t, "a.b.d", mod.absolute(".d"))
	assert.Equal(t, "a.b", mod.absolute("."))
	assert.Equal(t, "a.x", mod.absolute("..x"))
	assert.Equal(t, "a.b.d", pkg.absolute(".d"))
	assert.Equal(t, "", mod.absolute("....x"))
	assert.Equal(t, "os.path", mod.absolute("os.path"))
}

// parsePy parses src as Python.
func parsePy(t *testing.T, src string) *node {
	t.Helper()
	tree, err := gotreesitter.NewParser(pyLanguage()).Parse([]byte(src))
	require.NoError(t, err)
	return tree.RootNode()
}

func TestPyNamespaceInit(t *testing.T) {
	for _, tt := range []struct {
		name, src  string
		stub, want bool
	}{
		{name: "extend_path assigned to __path__", src: "from pkgutil import extend_path\n__path__ = extend_path(__path__, __name__)\n", want: true},
		{name: "through the module", src: "import pkgutil\n__path__ = pkgutil.extend_path(__path__, __name__)\n", want: true},
		{name: "through __import__", src: "__path__ = __import__('pkgutil').extend_path(__path__, __name__)\n", want: true},
		{name: "in a try block", src: "try:\n    __import__('pkg_resources').declare_namespace(__name__)\nexcept ImportError:\n    pass\n", want: true},
		{name: "declare_namespace", src: "import pkg_resources\npkg_resources.declare_namespace(__name__)\n", want: true},
		{name: "extend_path's result thrown away", src: "import pkgutil\npkgutil.extend_path(__path__, __name__)\n"},
		{name: "extend_path assigned elsewhere", src: "import pkgutil\npaths = pkgutil.extend_path(__path__, __name__)\n"},
		{name: "another package's name", src: "import pkgutil\n__path__ = pkgutil.extend_path(__path__, 'other_package')\n"},
		{name: "declare_namespace of another name", src: "import pkg_resources\npkg_resources.declare_namespace('other')\n"},
		{name: "an alias reassigned", src: "from pkgutil import extend_path as ep\nep = lambda path, name: path\n__path__ = ep(__path__, __name__)\n"},
		{name: "an alias redefined", src: "from pkgutil import extend_path as ep\nif True:\n    def ep(path, name):\n        return path\n__path__ = ep(__path__, __name__)\n"},
		{name: "the module reassigned", src: "import pkgutil\npkgutil = object()\n__path__ = pkgutil.extend_path(__path__, __name__)\n"},
		{name: "a chained assignment", src: "import pkgutil\n__path__ = saved = pkgutil.extend_path(__path__, __name__)\n", want: true},
		{name: "a chained assignment, __path__ inner", src: "import pkgutil\nsaved = __path__ = pkgutil.extend_path(__path__, __name__)\n", want: true},
		{name: "a comment among the arguments", src: "import pkgutil\n__path__ = pkgutil.extend_path(\n    __path__,  # this package's path\n    __name__,\n    # done\n)\n", want: true},
		{name: "__import__ redefined", src: "def __import__(name):\n    return object()\n__path__ = __import__('pkgutil').extend_path(__path__, __name__)\n"},
		{name: "__import__ reassigned", src: "__import__ = lambda name: object()\n__path__ = __import__('pkgutil').extend_path(__path__, __name__)\n"},
		{name: "an alias rebound by a loop", src: "from pkgutil import extend_path as ep\nfor ep in [lambda path, name: path]:\n    pass\n__path__ = ep(__path__, __name__)\n"},
		{name: "an alias rebound by with", src: "from pkgutil import extend_path as ep\nwith ctx() as ep:\n    pass\n__path__ = ep(__path__, __name__)\n"},
		{name: "the module rebound by except", src: "import pkgutil\ntry:\n    pass\nexcept Exception as pkgutil:\n    pass\n__path__ = pkgutil.extend_path(__path__, __name__)\n"},
		{name: "an alias rebound by :=", src: "from pkgutil import extend_path as ep\nif (ep := None):\n    pass\n__path__ = ep(__path__, __name__)\n"},
		{name: "__import__ bound by a dotted import", src: "import __import__.helpers\n__path__ = __import__('pkgutil').extend_path(__path__, __name__)\n"},
		{name: "an alias rebound by a match capture", src: "from pkgutil import extend_path as ep\nmatch x:\n    case _ as ep:\n        pass\n__path__ = ep(__path__, __name__)\n"},
		{name: "an alias rebound by := in a subscript target", src: "from pkgutil import extend_path as ep\nitems[(ep := None)] = 0\n__path__ = ep(__path__, __name__)\n"},
		{name: "an alias rebound by := in a lambda default", src: "from pkgutil import extend_path as ep\nitems[(lambda i=(ep := None): i)()] = 0\n__path__ = ep(__path__, __name__)\n"},
		{name: "an alias rebound under another spelling", src: "from pkgutil import extend_path as ep\nmatch x:\n    case ｅｐ:\n        pass\n__path__ = ep(__path__, __name__)\n"},
		{name: "a non-ASCII name elsewhere", src: "import pkgutil\nnaïve = 1\n__path__ = pkgutil.extend_path(__path__, __name__)\n"},
		{name: "inside a function", src: "import pkgutil\ndef f():\n    global __path__\n    __path__ = pkgutil.extend_path(__path__, __name__)\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, pyNamespaceInit(parsePy(t, tt.src), []byte(tt.src), tt.stub))
		})
	}
}

func TestPyTopBindings(t *testing.T) {
	src := "import a.b\nimport c.d as e\nfrom x import y as z\nv = 1\nann: int = 2\nbare: object\n" +
		"if True:\n    class storage:\n        inner = 1\n    @dec\n    def helper():\n        local = 1\n" +
		"try:\n    from .compat import shim\nexcept ImportError as err:\n    shim = None\n" +
		"for i, (j, k) in pairs:\n    pass\nwith open('f') as fh, ctx() as (p, q):\n    pass\nif (w := 1):\n    pass\n" +
		"squares = [n * n for n in range(3)]\nlast = [(seen := n) for n in range(3)]\nitems[(idx := 0)] = 1\n" +
		"def f(x=(dflt := 1)) -> (ret := int):\n    inner = 1\nclass K((base := object)):\n    attr = 1\ng = lambda y=(lam := 2): (body := y)\n" +
		"match subject:\n    case _ as whole:\n        pass\n    case [first, *rest] | {\"k\": first, **rest}:\n        pass\n" +
		"    case [s1, *srest]:\n        pass\n    case {\"k\": m1, **mrest}:\n        pass\n" +
		"    case Point(x=px) as pt:\n        pass\n    case Color.RED | _:\n        pass\n"
	root := parsePy(t, src)

	got := pyTopBindings(root, []byte(src), false, true)
	assert.Equal(t, map[string]bool{
		"a": true, "e": true, "z": true, "v": true, "ann": true, "storage": true, "helper": true, "shim": true, "err": true,
		"i": true, "j": true, "k": true, "fh": true, "p": true, "q": true, "w": true, "squares": true, "last": true, "seen": true,
		"idx": true, "whole": true, "first": true, "rest": true, "px": true, "pt": true,
		"f": true, "dflt": true, "ret": true, "K": true, "base": true, "g": true, "lam": true,
		"s1": true, "srest": true, "m1": true, "mrest": true,
	}, got)

	stub := pyTopBindings(root, []byte(src), true, false)
	assert.True(t, stub["bare"], "a stub's annotation declares the name")
	assert.False(t, stub["z"], "imports left out")
}

// A link's target is resolved as the filesystem does: bin/alias/.. is
// alias's parent, not bin, so bin/python3 -> bin/alias/../python3.13
// leaves bin, and bin's own python3.13 (-> python3.13t) isn't followed.
func TestPyBinSymlinkTag_DotDotAfterALink(t *testing.T) {
	venv := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(venv, "bin"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(venv, "other/deep"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(venv, "other/python3.13"), nil, 0o755))
	require.NoError(t, os.Symlink(filepath.Join(venv, "other/deep"), filepath.Join(venv, "bin/alias")))
	require.NoError(t, os.Symlink(filepath.Join(venv, "bin")+"/alias/../python3.13", filepath.Join(venv, "bin/python3")))
	require.NoError(t, os.Symlink("python3.13t", filepath.Join(venv, "bin/python3.13")))

	got, ok := pyBinSymlinkTag(venv, false)

	want, _ := parsePyBinName("python3.13")
	assert.True(t, ok)
	assert.Equal(t, want, got)
}
