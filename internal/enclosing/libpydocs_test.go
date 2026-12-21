package enclosing

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/odvcencio/gotreesitter"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
				long := strings.Repeat("x", maxLibraryIdent+1)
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
	if slices.Equal(pathspecs, installedPathspecs) {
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
	long := strings.Repeat("x", maxLibraryIdent+1)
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

// Modules looked for and not installed, such as the standard library's,
// don't count against the cap on files parsed.
func TestLibraryPieces_PythonMissesDontUseTheCap(t *testing.T) {
	root, _, repo := pyLibrary(t)
	var b strings.Builder
	b.WriteString("import requests\n")
	for i := range maxPyFiles {
		fmt.Fprintf(&b, "import missing%d\n", i)
	}
	b.WriteString("\n\ndef run():\n")
	for i := range maxPyFiles {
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
