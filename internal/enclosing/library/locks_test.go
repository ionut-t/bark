package library

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/repotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	addDiff = repotest.AddDiff
	lineOf  = repotest.LineOf
)

func TestLockPins(t *testing.T) {
	tests := []struct {
		name, file, src string
		want            manifest.Pins
	}{
		{
			name: "package-lock.json, version 3", file: "package-lock.json",
			src:  `{"lockfileVersion": 3, "packages": {"": {"name": "app"}, "node_modules/zod": {"version": "3.22.4"}, "node_modules/a/node_modules/zod": {"version": "3.20.0"}, "node_modules/@node_modules/tool": {"version": "1.2.3"}, "packages/ui": {"version": "1.0.0"}, "my_node_modules/fake": {"version": "9.0.0"}}}`,
			want: manifest.Pins{"zod": {"3.20.0", "3.22.4"}, "@node_modules/tool": {"1.2.3"}},
		},
		{
			name: "package-lock.json, version 1", file: "package-lock.json",
			src:  `{"lockfileVersion": 1, "dependencies": {"@scope/a": {"version": "1.0.0", "dependencies": {"zod": {"version": "3.0.0"}}}}}`,
			want: manifest.Pins{"@scope/a": {"1.0.0"}, "zod": {"3.0.0"}},
		},
		{
			name: "pnpm-lock.yaml, version 9", file: "pnpm-lock.yaml",
			src:  "lockfileVersion: '9.0'\n\nimporters:\n  .:\n    dependencies:\n      zod:\n        specifier: ^3.22.0\n        version: 3.22.4\n\npackages:\n  zod@3.22.4:\n    resolution: {integrity: sha512-x}\n  '@scope/a@1.0.0':\n    resolution: {integrity: sha512-y}\n\nsnapshots:\n  react-dom@18.2.0(react@18.2.0):\n    dependencies: {}\n",
			want: manifest.Pins{"zod": {"3.22.4"}, "@scope/a": {"1.0.0"}, "react-dom": {"18.2.0"}},
		},
		{
			name: "pnpm-lock.yaml, versions 5 and 6", file: "pnpm-lock.yaml",
			src:  "packages:\n  /zod@3.22.4:\n    resolution: {}\n  /@scope/a/1.0.0_react@18.2.0:\n    resolution: {}\n",
			want: manifest.Pins{"zod": {"3.22.4"}, "@scope/a": {"1.0.0"}},
		},
		{
			name: "yarn.lock, version 1", file: "yarn.lock",
			src:  "# yarn lockfile v1\n\n\"@babel/core@^7.0.0\", \"@babel/core@^7.1.0\":\n  version \"7.22.5\"\n  resolved \"https://x\"\n\nzod@^3.22.0:\n  version \"3.22.4\"\n",
			want: manifest.Pins{"@babel/core": {"7.22.5"}, "zod": {"3.22.4"}},
		},
		{
			name: "yarn.lock, berry", file: "yarn.lock",
			src:  "__metadata:\n  version: 6\n\n\"zod@npm:^3.22.0\":\n  version: 3.22.4\n  resolution: \"zod@npm:3.22.4\"\n",
			want: manifest.Pins{"zod": {"3.22.4"}},
		},
		{
			// Dependencies named version: the package's own field only.
			name: "yarn.lock, a dependency named version", file: "yarn.lock",
			src:  "\"a@npm:^1.0.0\":\n  version: 1.0.0\n  dependencies:\n    version: \"npm:^2.0.0\"\n\nb@^1.0.0:\n  version \"1.0.0\"\n  dependencies:\n    version \"^2.0.0\"\n",
			want: manifest.Pins{"a": {"1.0.0"}, "b": {"1.0.0"}},
		},
		{
			name: "yarn.lock, single-quoted version and header", file: "yarn.lock",
			src:  "__metadata:\n  version: 8\n\n'zod@npm:^3.22.0':\n  version: '3.22.4'\n  checksum: '10c0/abc'\n\n'@babel/core@npm:^7.0.0, @babel/core@npm:^7.1.0':\n  version: '7.22.5'\n",
			want: manifest.Pins{"zod": {"3.22.4"}, "@babel/core": {"7.22.5"}},
		},
		{
			name: "yarn.lock, patch protocol and tab indentation", file: "yarn.lock",
			src:  "\"zod@patch:zod@npm%3A3.22.4#./fix.patch\": # comment, fake@1.0.0\n\tversion: # next line\n\t\t'3.22.4'\n\tdependencies:\n\t\tversion: \"npm:^9.0.0\"\n\n\"@scope/a@patch:@scope/a@npm%3A1.0.0#./fix.patch\":\n\tversion: '1.0.0'\n",
			want: manifest.Pins{"zod": {"3.22.4"}, "@scope/a": {"1.0.0"}},
		},
		{
			name: "yarn.lock, aliases are not recorded as pins for the alias name", file: "yarn.lock",
			src:  "\"my-zod@npm:zod@^3.22.0\":\n  version \"3.22.4\"\n\n\"my-scoped@npm:@scope/real@^1.0.0\":\n  version: 1.0.0\n  resolution: \"@scope/real@npm:1.0.0\"\n\n\"alias-and-real@npm:real@^2.0.0\", \"real@^2.0.0\":\n  version \"2.0.0\"\n\n\"other@npm:^1.0.0\":\n  version: 1.0.0\n  resolution: \"different@npm:1.0.0\"\n",
			want: manifest.Pins{"real": {"2.0.0"}},
		},
		{
			name: "bun.lock", file: "bun.lock",
			src:  "{\n  \"lockfileVersion\": 1,\n  \"workspaces\": { \"\": { \"dependencies\": { \"zod\": \"^3.22.0\", }, }, },\n  \"packages\": {\n    \"zod\": [\"zod@3.22.4\", \"\", {}, \"sha512-x\"],\n    \"@scope/a\": [\"@scope/a@1.0.0\", \"\", {}, \"sha512-y\"],\n    \"@scope/a/zod\": [\"zod@3.20.0\", \"\", {}, \"sha512-z\"],\n  },\n}\n",
			want: manifest.Pins{"zod": {"3.20.0", "3.22.4"}, "@scope/a": {"1.0.0"}},
		},
		{
			name: "requirements-dev.txt", file: "requirements-dev.txt",
			src:  "pytest==8.0.0\n",
			want: manifest.Pins{"pytest": {"8.0.0"}},
		},
		{
			name: "uv.lock", file: "uv.lock",
			src:  "version = 1\n\n[[package]]\nname = \"Confluent_Kafka\"\nversion = \"2.3.0\"\nsource = { registry = \"https://pypi.org/simple\" }\n\n[[package.wheels]]\nurl = \"x\"\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n",
			want: manifest.Pins{"confluent-kafka": {"2.3.0"}, "requests": {"2.31.0"}},
		},
		{
			name: "Pipfile.lock", file: "Pipfile.lock",
			src:  `{"default": {"requests": {"version": "==2.31.0"}}, "develop": {"types_requests": {"version": "==2.31.0.1"}, "loose": {"version": "*"}}}`,
			want: manifest.Pins{"requests": {"2.31.0"}, "types-requests": {"2.31.0.1"}},
		},
		{
			name: "requirements.txt", file: "requirements.txt",
			src:  "# pinned\nrequests==2.31.0 \\\n    --hash=sha256:x\nuvicorn[standard]==0.23.0 ; python_version >= \"3.8\"\nflask>=2\n-r other.txt\n",
			want: manifest.Pins{"requests": {"2.31.0"}, "uvicorn": {"0.23.0"}},
		},
		{
			name: "requirements.txt, tab-indented options and split lines", file: "requirements.txt",
			src:  "requests==2.31.0 \\\n\t--hash=sha256:x\nidna==3.6\t--hash=sha256:y\nclick==8.1.\\\n7\nhttpx==0.27.0 ; python_version >= \"3.9\"\t--hash=sha256:z\nattrs==23.2.0\t-C --build-option=foo\n",
			want: manifest.Pins{"requests": {"2.31.0"}, "idna": {"3.6"}, "click": {"8.1.7"}, "httpx": {"0.27.0"}, "attrs": {"23.2.0"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{tt.file: tt.src}
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, locks: map[string]manifest.Pins{}}

			got, ok := l.lockPins(tt.file)

			assert.True(t, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The nearest lockfile decides; with none, nothing is pinned.
func TestPinned_NearestLockfile(t *testing.T) {
	repo := fakeRepo{
		"package-lock.json":          `{"packages": {"node_modules/zod": {"version": "3.22.4"}}}`,
		"apps/web/yarn.lock":         "zod@^3.0.0:\n  version \"3.20.0\"\n",
		"services/api/uv.lock":       "[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n",
		"services/api/app/x.py":      "",
		"apps/web/src/x.ts":          "",
		"src/x.ts":                   "",
		"services/worker/handler.py": "",
	}
	l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, locks: map[string]manifest.Pins{}}

	assert.True(t, l.pinned("src/x.ts", "zod", "3.22.4", false))
	assert.False(t, l.pinned("apps/web/src/x.ts", "zod", "3.22.4", false))
	assert.True(t, l.pinned("apps/web/src/x.ts", "zod", "3.20.0", false))
	assert.True(t, l.pinned("services/api/app/x.py", "Requests", "2.31.0", true))
	assert.False(t, l.pinned("services/worker/handler.py", "requests", "2.31.0", true))
}

// npm-shrinkwrap.json takes precedence over package-lock.json in the same
// directory, as npm does; a closer directory's package-lock.json still
// wins over a parent's shrinkwrap.
func TestPinned_ShrinkwrapWinsOverPackageLock(t *testing.T) {
	shaA := "sha512-" + strings.Repeat("A", 86) + "=="
	shaB := "sha512-" + strings.Repeat("B", 86) + "=="
	repo := fakeRepo{
		"npm-shrinkwrap.json":        `{"packages": {"node_modules/zod": {"version": "3.20.0", "integrity": "` + shaA + `"}}}`,
		"package-lock.json":          `{"packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + shaB + `"}, "node_modules/only-lock": {"version": "1.0.0"}}}`,
		"apps/web/package-lock.json": `{"packages": {"node_modules/zod": {"version": "3.21.0"}}}`,
		"src/x.ts":                   "",
		"apps/web/src/x.ts":          "",
	}
	l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, locks: map[string]manifest.Pins{}}

	assert.True(t, l.pinned("src/x.ts", "zod", "3.20.0", false))
	assert.False(t, l.pinned("src/x.ts", "zod", "3.22.4", false))
	assert.False(t, l.pinned("src/x.ts", "only-lock", "1.0.0", false), "shrinkwrap supersedes package-lock.json")
	got, ok := l.npmInstallDir(libraryWant{from: "src/x.ts", name: "zod"})
	assert.True(t, ok)
	assert.Equal(t, npmTarget{dir: ".", version: "3.20.0", hashes: []string{shaA}}, got)
	assert.True(t, l.pinned("apps/web/src/x.ts", "zod", "3.21.0", false), "closer directory still wins")
	assert.False(t, l.pinned("apps/web/src/x.ts", "zod", "3.20.0", false))
}

// Every requirements file of the nearest directory with any counts:
// requirements.txt, requirements-*.txt, requirements/*.txt.
func TestPinned_RequirementsFiles(t *testing.T) {
	repo := fakeRepo{
		"requirements.txt":             "requests==2.31.0\n",
		"requirements-dev.txt":         "pytest==8.0.0\nSQLAlchemy==2.0.29\nzope.interface==6.0\n",
		"requirements/kafka.txt":       "confluent-kafka==2.3.0\n",
		"app/x.py":                     "",
		"tools/requirements/build.txt": "build==1.0.0\nrequests==2.30.0\n",
		"tools/lint/x.py":              "",
		"other/requirements.txt":       "flask==3.0.0\n",
		"other/dev-requirements.txt":   "black==24.1.0\n",
		"other/x.py":                   "",
	}
	l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, locks: map[string]manifest.Pins{}}

	assert.True(t, l.pinned("app/x.py", "requests", "2.31.0", true))
	assert.True(t, l.pinned("app/x.py", "pytest", "8.0.0", true))
	assert.True(t, l.pinned("app/x.py", "sqlalchemy", "2.0.29", true), "pip ignores case")
	assert.True(t, l.pinned("app/x.py", "zope-interface", "6.0", true), "and takes . for -")
	assert.True(t, l.pinned("app/x.py", "confluent_kafka", "2.3.0", true))
	assert.False(t, l.pinned("app/x.py", "pytest", "8.1.0", true))
	assert.True(t, l.pinned("tools/lint/x.py", "build", "1.0.0", true))
	assert.False(t, l.pinned("tools/lint/x.py", "requests", "2.31.0", true), "tools pins its own")
	assert.True(t, l.pinned("other/x.py", "black", "24.1.0", true))
	assert.False(t, l.pinned("other/x.py", "pytest", "8.0.0", true))
}

func TestChangedPackages(t *testing.T) {
	const pkgLock = "{\n  \"packages\": {\n    \"node_modules/zod\": {\n      \"version\": \"3.22.4\",\n      \"resolved\": \"x\"\n    },\n    \"node_modules/dayjs\": {\n      \"version\": \"1.11.10\"\n    }\n  }\n}\n"
	const uvLock = "[[package]]\nname = \"confluent-kafka\"\nversion = \"2.3.0\"\nsource = { registry = \"x\" }\n\n[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\n"
	const yarnLock = "zod@^3.22.0:\n  version \"3.22.4\"\n\ndayjs@^1.0.0:\n  version \"1.11.10\"\n"
	tests := []struct {
		name, file, src, line string
		want, notWant         []string
	}{
		{name: "package-lock.json's version line", file: "package-lock.json", src: pkgLock, line: "\"3.22.4\"", want: []string{"zod"}, notWant: []string{"dayjs"}},
		{name: "uv.lock's version line", file: "uv.lock", src: uvLock, line: "\"2.3.0\"", want: []string{"confluent-kafka"}, notWant: []string{"requests"}},
		{name: "yarn.lock's version line", file: "yarn.lock", src: yarnLock, line: "\"1.11.10\"", want: []string{"dayjs"}, notWant: []string{"zod"}},
		{name: "package.json's dependency", file: "package.json", src: "{\n  \"dependencies\": {\n    \"@scope/a\": \"^1.0.0\"\n  }\n}\n", line: "@scope/a", want: []string{"@scope/a"}},
		{name: "requirements.txt's pin", file: "requirements.txt", src: "Confluent_Kafka==2.3.0\n", line: "2.3.0", want: []string{"confluent-kafka"}},
		{name: "a requirements directory's pin", file: "requirements/dev.txt", src: "pytest==8.0.0\n", line: "8.0.0", want: []string{"pytest"}},
		{name: "bun.lock's entry", file: "bun.lock", src: "{\n  \"packages\": {\n    \"zod\": [\"zod@3.23.0\", \"\", {}, \"sha512-x\"],\n  },\n}\n", line: "3.23.0", want: []string{"zod"}},
		{name: "Pipfile.lock's hash line", file: "Pipfile.lock", src: "{\n    \"default\": {\n        \"requests\": {\n            \"hashes\": [\n                \"sha256:aaa\"\n            ],\n            \"version\": \"==2.31.0\"\n        },\n        \"idna\": {\n            \"version\": \"==3.6\"\n        }\n    }\n}\n", line: "sha256:aaa", want: []string{"requests"}, notWant: []string{"idna"}},
		{name: "requirements.txt's unindented hash continuation", file: "requirements.txt", src: "idna==3.6\nrequests==2.31.0 \\\n--hash=sha256:aaa \\\n--hash=sha256:bbb\n", line: "sha256:bbb", want: []string{"requests"}, notWant: []string{"idna"}},
		{name: "Pipfile.lock's hash line at column zero", file: "Pipfile.lock", src: "{\n\"default\": {\n\"requests\": {\n\"hashes\": [\n\"sha256:aaa\"\n],\n\"version\": \"==2.31.0\"\n},\n\"idna\": {\n\"version\": \"==3.6\"\n}\n}\n}\n", line: "sha256:aaa", want: []string{"requests"}, notWant: []string{"idna"}},
		{name: "package.json's version on the line after its key", file: "package.json", src: "{\n  \"dependencies\": {\n    \"dayjs\": \"^1.0.0\",\n    \"zod\":\n      \"^3.22.0\"\n  }\n}\n", line: "^3.22.0", want: []string{"zod"}, notWant: []string{"dayjs"}},
		{name: "package-lock.json's escaped key", file: "package-lock.json", src: "{\n  \"packages\": {\n    \"node_modules/\\u007aod\": {\n      \"version\": \"3.22.4\"\n    }\n  }\n}\n", line: "3.22.4", want: []string{"zod"}},
		{name: "bun.lock's comment with a bracket", file: "bun.lock", src: "{\n  \"packages\": {\n    \"zod\": [\n      \"zod@3.23.0\",\n      // ] /* [\n      /* \"x\": [ */ {},\n      \"sha512-x\"\n    ],\n  },\n}\n", line: "sha512-x", want: []string{"zod"}},
		{name: "package.json's colon on the value's line", file: "package.json", src: "{\n  \"dependencies\": {\n    \"zod\"\n      : \"^3.22.0\",\n    \"dayjs\": \"^1.0.0\"\n  }\n}\n", line: "^3.22.0", want: []string{"zod"}, notWant: []string{"dayjs"}},
		{name: "package.json's value ending before another key", file: "package.json", src: "{\n  \"dependencies\": {\n    \"zod\":\n      \"^3.22.0\", \"dayjs\": \"^1.0.0\"\n  }\n}\n", line: "^3.22.0", want: []string{"zod", "dayjs"}},
		{name: "a file that isn't a dependency file", file: "src/zod.ts", src: "export const zod = 1;\n", line: "zod", notWant: []string{"zod"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{tt.file: tt.src}
			n := lineOf(t, tt.src, tt.line)
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(addDiff(repo, tt.file, n, n))

			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
			for _, w := range tt.notWant {
				assert.False(t, got[w], "%s changed", w)
			}
		})
	}
}

// A Python TOML lockfile's change is read by decoding both sides: what its
// lines look like, or which one is last, doesn't say whose they are.
func TestChangedPackages_PythonLockDecodeAndCompare(t *testing.T) {
	const alphaBeta = "[[package]]\nname = \"alpha\"\nversion = \"1.2.4\"\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\n"
	hash := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	tests := []struct {
		name, file, src string
		// The line of src the change writes, and what it replaces.
		line, old     string
		want, notWant []string
	}{
		{
			name: "a comment after the header", file: "uv.lock",
			src:  strings.Replace(alphaBeta, "[[package]]", "[[package]] # note", 1),
			line: `version = "1.2.4"`, old: `version = "1.2.3"`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
		{
			name: "a quoted header", file: "pdm.lock",
			src:  strings.Replace(alphaBeta, "[[package]]", `[["package"]]`, 1),
			line: `version = "1.2.4"`, old: `version = "1.2.3"`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
		{
			name: "a comment after the name", file: "poetry.lock",
			src:  strings.Replace(alphaBeta, `"alpha"`, `"alpha" # note`, 1),
			line: `version = "1.2.4"`, old: `version = "1.2.3"`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
		{
			name: "the metadata after the last package", file: "poetry.lock",
			src:  alphaBeta + "\n[metadata]\nlock-version = \"2.1\"\ncontent-hash = \"bbb\"\n",
			line: `content-hash = "bbb"`, old: `content-hash = "aaa"`,
			notWant: []string{"alpha", "beta"},
		},
		{
			name: "a file's hash in the metadata", file: "poetry.lock",
			src:  alphaBeta + "\n[metadata.files]\nalpha = [\n    { file = \"a.whl\", hash = \"" + hash("b") + "\" },\n]\nbeta = []\n",
			line: `    { file = "a.whl", hash = "` + hash("b") + `" },`, old: `    { file = "a.whl", hash = "` + hash("a") + `" },`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
		{
			name: "a file's hash in the metadata, by name and version", file: "pdm.lock",
			src:  alphaBeta + "\n[metadata.files]\n\"alpha 1.2.4\" = [\n    { file = \"a.whl\", hash = \"" + hash("b") + "\" },\n]\n",
			line: `    { file = "a.whl", hash = "` + hash("b") + `" },`, old: `    { file = "a.whl", hash = "` + hash("a") + `" },`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
		{
			name: "another of two locked versions depended on, uv", file: "uv.lock",
			src:  alphaBeta + "dependencies = [\n    { name = \"gamma\", version = \"2.0\" },\n    { name = \"delta\" },\n]\n",
			line: `    { name = "gamma", version = "2.0" },`, old: `    { name = "gamma", version = "1.0" },`,
			want: []string{"beta", "gamma"}, notWant: []string{"alpha", "delta"},
		},
		{
			name: "another of two locked versions depended on, poetry", file: "poetry.lock",
			src:  alphaBeta + "\n[package.dependencies]\ngamma = \">=2\"\ndelta = \"*\"\n",
			line: `gamma = ">=2"`, old: `gamma = ">=1"`,
			want: []string{"beta", "gamma"}, notWant: []string{"alpha", "delta"},
		},
		{
			name: "another of two locked versions depended on, pdm", file: "pdm.lock",
			src:  alphaBeta + "dependencies = [\n    \"gamma>=2\",\n    \"delta\",\n]\n",
			line: `    "gamma>=2",`, old: `    "gamma>=1",`,
			want: []string{"beta", "gamma"}, notWant: []string{"alpha", "delta"},
		},
		{
			name: "an extra's dependency, uv", file: "uv.lock",
			src:  alphaBeta + "\n[package.optional-dependencies]\nfast = [\n    { name = \"gamma\", version = \"2.0\" },\n]\n",
			line: `    { name = "gamma", version = "2.0" },`, old: `    { name = "gamma", version = "1.0" },`,
			want: []string{"beta", "gamma"}, notWant: []string{"alpha", "fast"},
		},
		{
			name: "a dependency moved to another extra, uv", file: "uv.lock",
			src:  alphaBeta + "\n[package.optional-dependencies]\nslow = [{ name = \"gamma\" }]\n",
			line: `slow = [{ name = "gamma" }]`, old: `fast = [{ name = "gamma" }]`,
			want: []string{"beta", "gamma"}, notWant: []string{"alpha"},
		},
		{
			name: "a workspace's dependency group, uv", file: "uv.lock",
			src:  "[manifest]\nmembers = [\"app\"]\n\n[manifest.dependency-groups]\ndev = [\n    { name = \"gamma\", specifier = \">=2\" },\n    { name = \"delta\" },\n]\n\n" + alphaBeta,
			line: `    { name = "gamma", specifier = ">=2" },`, old: `    { name = "gamma", specifier = ">=1" },`,
			want: []string{"gamma"}, notWant: []string{"alpha", "beta", "delta", "app"},
		},
		{
			name: "a workspace's override, uv", file: "uv.lock",
			src:  "[manifest]\noverrides = [{ name = \"gamma\", specifier = \">=2\" }]\n\n" + alphaBeta,
			line: `overrides = [{ name = "gamma", specifier = ">=2" }]`, old: "",
			want: []string{"gamma"}, notWant: []string{"alpha", "beta"},
		},
		{
			name: "the project's extras, poetry", file: "poetry.lock",
			src:  alphaBeta + "\n[extras]\nfast = [\"gamma\"]\n",
			line: `fast = ["gamma"]`, old: `fast = ["delta"]`,
			want: []string{"gamma", "delta"}, notWant: []string{"alpha", "beta"},
		},
		{
			name: "the project's first extra, poetry", file: "poetry.lock",
			src:  "extras.fast = [\"gamma\"]\n\n" + alphaBeta,
			line: `extras.fast = ["gamma"]`, old: "",
			want: []string{"gamma"}, notWant: []string{"alpha", "beta"},
		},
		{
			name: "one of a package's two versions drops a dependency the other keeps", file: "uv.lock",
			src: "[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\ndependencies = []\n\n" +
				"[[package]]\nname = \"beta\"\nversion = \"2.0.0\"\ndependencies = [{ name = \"gamma\" }, { name = \"delta\" }]\n",
			line: `dependencies = []`, old: `dependencies = [{ name = "gamma" }]`,
			want: []string{"beta", "gamma"}, notWant: []string{"delta"},
		},
		{
			name: "a version bump leaves its dependencies", file: "uv.lock",
			src:  "[[package]]\nname = \"alpha\"\nversion = \"1.2.4\"\ndependencies = [{ name = \"beta\" }]\n",
			line: `version = "1.2.4"`, old: `version = "1.2.3"`,
			want: []string{"alpha"}, notWant: []string{"beta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{tt.file: tt.src}
			n := lineOf(t, tt.src, tt.line)
			diff := fmt.Sprintf("diff --git a/%[1]s b/%[1]s\n--- a/%[1]s\n+++ b/%[1]s\n@@ -%[2]d,1 +%[2]d,1 @@\n-%[3]s\n+%[4]s\n", tt.file, n, tt.old, tt.line)
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(diff)

			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
			for _, w := range tt.notWant {
				assert.False(t, got[w], "%s changed", w)
			}
		})
	}
}

// A Python lockfile the change adds or deletes re-pins all it pins; one it
// moves and edits, also what only its old side pinned.
func TestChangedPackages_PythonLockWholeFile(t *testing.T) {
	const lock = "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n"
	tests := []struct {
		name string
		repo fakeRepo
		diff string
		want []string
	}{
		{
			name: "added", repo: fakeRepo{"uv.lock": lock},
			diff: "diff --git a/uv.lock b/uv.lock\nnew file mode 100644\n--- /dev/null\n+++ b/uv.lock\n@@ -0,0 +1,3 @@\n+[[package]]\n+name = \"alpha\"\n+version = \"1.0.0\"\n",
			want: []string{"alpha"},
		},
		{
			name: "deleted", repo: fakeRepo{},
			diff: "diff --git a/uv.lock b/uv.lock\ndeleted file mode 100644\n--- a/uv.lock\n+++ /dev/null\n@@ -1,3 +0,0 @@\n-[[package]]\n-name = \"alpha\"\n-version = \"1.0.0\"\n",
			want: []string{"alpha"},
		},
		{
			name: "moved and edited", repo: fakeRepo{"app/uv.lock": lock},
			diff: "diff --git a/uv.lock b/app/uv.lock\nsimilarity index 60%\nrename from uv.lock\nrename to app/uv.lock\n--- a/uv.lock\n+++ b/app/uv.lock\n@@ -4,3 +3,0 @@\n-[[package]]\n-name = \"beta\"\n-version = \"2.0.0\"\n",
			want: []string{"alpha", "beta"},
		},
		{
			name: "moved aside and edited", repo: fakeRepo{"uv.lock.bak": lock},
			diff: "diff --git a/uv.lock b/uv.lock.bak\nsimilarity index 60%\nrename from uv.lock\nrename to uv.lock.bak\n--- a/uv.lock\n+++ b/uv.lock.bak\n@@ -4,3 +3,0 @@\n-[[package]]\n-name = \"beta\"\n-version = \"2.0.0\"\n",
			want: []string{"alpha", "beta"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := &libraryLookup{r: newTestCore(t.Context(), tt.diff, tt.repo), ctx: t.Context(), repo: tt.repo}

			got, ok := l.changedPackages(tt.diff)

			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
		})
	}
}

// A Python lockfile moved or copied into place re-pins what it pins, and
// no word of its comments; one that can't be decoded may pin anything.
func TestChangedPackages_PythonLockMovedOrCopied(t *testing.T) {
	const lock = "# beta is gone\n[[package]]\nname = \"\\u0061lpha\"\nversion = \"1.0.0\"\n"

	for _, how := range []string{"rename", "copy"} {
		diff := "diff --git a/old/uv.lock b/uv.lock\nsimilarity index 100%\n" + how + " from old/uv.lock\n" + how + " to uv.lock\n"

		t.Run(how, func(t *testing.T) {
			repo := fakeRepo{"uv.lock": lock}
			l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(diff)

			assert.True(t, ok)
			assert.True(t, got["alpha"], "alpha not changed: %v", got)
			assert.False(t, got["beta"], "beta changed")
		})

		t.Run(how+", not TOML", func(t *testing.T) {
			repo := fakeRepo{"uv.lock": lock + "<<<<<<< HEAD\n"}
			l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

			_, ok := l.changedPackages(diff)

			assert.False(t, ok)
		})
	}
}

// A dependency file git calls binary (-diff in .gitattributes) comes
// without its lines: any package may be re-pinned.
func TestChangedPackages_BinaryDependencyFile(t *testing.T) {
	for file, want := range map[string]bool{
		"uv.lock":           false,
		"Cargo.lock":        false,
		"package-lock.json": false,
		"logo.png":          true,
	} {
		t.Run(file, func(t *testing.T) {
			repo := fakeRepo{file: ""}
			diff := fmt.Sprintf("diff --git a/%[1]s b/%[1]s\nindex 1..2 100644\nBinary files a/%[1]s and b/%[1]s differ\n", file)
			l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

			_, ok := l.changedPackages(diff)

			assert.Equal(t, want, ok)
		})
	}
}

// Locking another version of a package, or one fewer, leaves the
// dependencies of the version that stays; bumping one of two compares only
// that one's.
func TestChangedPackages_PythonLockVersionsAddedAndRemoved(t *testing.T) {
	entry := func(version, deps string) string {
		return "[[package]]\nname = \"alpha\"\nversion = \"" + version + "\"\ndependencies = [" + deps + "]\n"
	}
	const beta, gamma = `{ name = "beta" }`, `{ name = "gamma" }`
	one, two := entry("1.0.0", beta), entry("1.0.0", beta)+entry("2.0.0", gamma)
	tests := []struct {
		name, old, src string
		want, notWant  []string
	}{
		{name: "one to two", old: one, src: two, want: []string{"alpha"}, notWant: []string{"beta", "gamma"}},
		{name: "two to one", old: two, src: one, want: []string{"alpha"}, notWant: []string{"beta", "gamma"}},
		{
			name: "one of two bumped, with another dependency",
			old:  entry("1.0.0", beta) + entry("2.0.0", ""),
			src:  entry("1.0.0", beta) + entry("2.1.0", gamma),
			want: []string{"alpha", "gamma"}, notWant: []string{"beta"},
		},
		{
			name: "one to two, and an extra of the one that stays edited (poetry)",
			old:  one + "\n[package.extras]\nfast = [\"delta\"]\n\n",
			src:  one + "\n[package.extras]\nfast = [\"delta (>=2)\"]\n\n" + entry("2.0.0", gamma),
			want: []string{"alpha", "delta"}, notWant: []string{"beta", "gamma"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldLines, newLines := strings.Split(strings.TrimSuffix(tt.old, "\n"), "\n"), strings.Split(strings.TrimSuffix(tt.src, "\n"), "\n")
			diff := fmt.Sprintf("diff --git a/uv.lock b/uv.lock\n--- a/uv.lock\n+++ b/uv.lock\n@@ -1,%d +1,%d @@\n-%s\n+%s\n",
				len(oldLines), len(newLines), strings.Join(oldLines, "\n-"), strings.Join(newLines, "\n+"))
			repo := fakeRepo{"uv.lock": tt.src}
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(diff)

			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
			for _, w := range tt.notWant {
				assert.False(t, got[w], "%s changed", w)
			}
		})
	}
}

// A binary lockfile copied aside stays in place, with its pins.
func TestChangedPackages_BinaryLockfileCopiedAside(t *testing.T) {
	repo := fakeRepo{"uv.lock.bak": ""}
	diff := "diff --git a/uv.lock b/uv.lock.bak\nsimilarity index 90%\ncopy from uv.lock\ncopy to uv.lock.bak\nindex 1..2 100644\nBinary files a/uv.lock and b/uv.lock.bak differ\n"
	l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

	_, ok := l.changedPackages(diff)

	assert.True(t, ok)
}

// A plain diff (diff -u, piped in) has no section to rebuild the old side
// of a decoded file from: any package may be re-pinned.
func TestChangedPackages_PlainDiffOfADecodedFile(t *testing.T) {
	for _, file := range []string{"uv.lock", "Cargo.lock"} {
		for name, hunk := range map[string]string{
			"added":   "@@ -3,0 +3 @@\n+version = \"1.0.0\"\n",
			"deleted": "@@ -4 +3,0 @@\n-version = \"0.9.0\"\n",
		} {
			t.Run(file+", "+name, func(t *testing.T) {
				repo := fakeRepo{file: "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n"}
				diff := "--- " + file + "\t2026-01-01 00:00:00\n+++ " + file + "\t2026-01-02 00:00:00\n" + hunk
				l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

				_, ok := l.changedPackages(diff)

				assert.False(t, ok)
			})
		}
	}
}

// A Python lockfile whose sides can't both be rebuilt and decoded may
// re-pin anything.
func TestChangedPackages_PythonLockUnknown(t *testing.T) {
	const header = "diff --git a/uv.lock b/uv.lock\n--- a/uv.lock\n+++ b/uv.lock\n"
	tests := []struct {
		name, src, hunk string
	}{
		{
			name: "the new side isn't TOML",
			src:  "[[package]]\nname = \"alpha\"\nversion = \n",
			hunk: "@@ -3,1 +3,1 @@\n-version = \"1.0.0\"\n+version = \n",
		},
		{
			name: "the old side isn't TOML",
			src:  "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n",
			hunk: "@@ -3,1 +3,1 @@\n-version = \n+version = \"1.0.0\"\n",
		},
		{
			name: "the diff doesn't fit the file",
			src:  "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n",
			hunk: "@@ -3,1 +3,1 @@\n-version = \"1.0.0\"\n+version = \"2.0.0\"\n",
		},
		{
			name: "a package whose name isn't a string",
			src:  "[[package]]\nname = []\nversion = \"2.0.0\"\n",
			hunk: "@@ -3,1 +3,1 @@\n-version = \"1.0.0\"\n+version = \"2.0.0\"\n",
		},
		{
			name: "a package without a name",
			src:  "[[package]]\nversion = \"2.0.0\"\n",
			hunk: "@@ -2,1 +2,1 @@\n-version = \"1.0.0\"\n+version = \"2.0.0\"\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"uv.lock": tt.src}
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			_, ok := l.changedPackages(header + tt.hunk)

			assert.False(t, ok)
		})
	}
}

// A lockfile the change deletes re-pins what it pinned: lookups fall
// back to a parent directory's lockfile, at another version.
func TestChangedPackages_DeletedLockfile(t *testing.T) {
	repo := fakeRepo{"package-lock.json": "{}\n"}
	diff := "diff --git a/apps/web/package-lock.json b/apps/web/package-lock.json\ndeleted file mode 100644\n--- a/apps/web/package-lock.json\n+++ /dev/null\n@@ -1,7 +0,0 @@\n" +
		"-{\n-  \"packages\": {\n-    \"node_modules/zod\": {\n-      \"version\": \"3.22.4\"\n-    }\n-  }\n-}\n" +
		"diff --git a/src/zod.ts b/src/zod.ts\n--- a/src/zod.ts\n+++ b/src/zod.ts\n@@ -1,1 +1,0 @@\n-export const dayjs = 1;\n"
	l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

	got, ok := l.changedPackages(diff)

	assert.True(t, ok)
	assert.True(t, got["zod"], "zod not changed: %v", got)
	assert.False(t, got["dayjs"], "not a dependency file")
}

// A lockfile the change moves re-pins all it pins: the old directory falls
// back to another lockfile, the new one takes its pins.
func TestChangedPackages_RenamedLockfile(t *testing.T) {
	repo := fakeRepo{"apps/other/package-lock.json": "{\n  \"packages\": {\n    \"node_modules/zod\": {\n      \"version\": \"3.22.4\"\n    }\n  }\n}\n"}
	diff := "diff --git a/apps/web/package-lock.json b/apps/other/package-lock.json\nsimilarity index 100%\nrename from apps/web/package-lock.json\nrename to apps/other/package-lock.json\n"
	l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

	got, ok := l.changedPackages(diff)

	assert.True(t, ok)
	assert.True(t, got["zod"], "zod not changed: %v", got)
}

// A lockfile copied to a name no tool reads pins nothing more.
func TestChangedPackages_LockfileCopiedAside(t *testing.T) {
	repo := fakeRepo{"package-lock.json.bak": "{\n  \"packages\": {\n    \"node_modules/zod\": {\n      \"version\": \"3.22.4\"\n    }\n  }\n}\n"}
	diff := "diff --git a/package-lock.json b/package-lock.json.bak\nsimilarity index 100%\ncopy from package-lock.json\ncopy to package-lock.json.bak\n"
	l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

	got, ok := l.changedPackages(diff)

	assert.True(t, ok)
	assert.False(t, got["zod"])
}

// An edited copy's deleted lines are its source's, which stays in place.
func TestChangedPackages_EditedLockfileCopy(t *testing.T) {
	repo := fakeRepo{"package-lock.json.bak": "{}\n"}
	diff := "diff --git a/package-lock.json b/package-lock.json.bak\nsimilarity index 90%\ncopy from package-lock.json\ncopy to package-lock.json.bak\n--- a/package-lock.json\n+++ b/package-lock.json.bak\n@@ -1,1 +1,1 @@\n-    \"node_modules/zod\": {\n+    \"node_modules/other\": {\n"
	l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

	got, ok := l.changedPackages(diff)

	assert.True(t, ok)
	assert.False(t, got["zod"])
}

// A dependency file whose new side can't be read may re-pin anything.
func TestChangedPackages_UnreadableFile(t *testing.T) {
	repo := fakeRepo{}
	diff := "diff --git a/package-lock.json b/package-lock.json\n--- a/package-lock.json\n+++ b/package-lock.json\n@@ -1,0 +2,1 @@\n+      \"integrity\": \"sha512-x\"\n"
	l := &libraryLookup{r: newTestCore(t.Context(), diff, repo), ctx: t.Context(), repo: repo}

	_, ok := l.changedPackages(diff)

	assert.False(t, ok)
}

func TestLockHashes(t *testing.T) {
	sha512 := "sha512-" + strings.Repeat("A", 86) + "=="
	sha256a, sha256b := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	tests := []struct {
		name, file, src string
		want            manifest.Hashes
	}{
		{
			name: "package-lock.json, version 3", file: "package-lock.json",
			src:  `{"packages": {"node_modules/zod": {"version": "3.22.4", "integrity": "` + sha512 + `"}, "node_modules/@node_modules/tool": {"version": "1.2.3", "integrity": "` + sha512 + `"}, "node_modules/local": {"version": "1.0.0"}}}`,
			want: manifest.Hashes{"zod@3.22.4": {sha512}, "@node_modules/tool@1.2.3": {sha512}},
		},
		{
			name: "package-lock.json, version 1", file: "package-lock.json",
			src:  `{"dependencies": {"a": {"version": "1.0.0", "integrity": "` + sha512 + ` sha1-x", "dependencies": {"zod": {"version": "3.0.0", "integrity": "sha1-y"}}}}}`,
			want: manifest.Hashes{"a@1.0.0": {sha512, "sha1-x"}, "zod@3.0.0": {"sha1-y"}},
		},
		{
			name: "pnpm-lock.yaml", file: "pnpm-lock.yaml",
			src:  "packages:\n# comment inside packages\n\n  zod@3.22.4:\n    resolution: {integrity: " + sha512 + "}\n    engines: {node: '>=16'}\n\n  '@scope/a@1.0.0':\n    resolution: {tarball: https://x/a.tgz}\n\nsnapshots:\n\n  zod@3.22.4:\n    dependencies:\n      integrity: 1.0.0\n",
			want: manifest.Hashes{"zod@3.22.4": {sha512}},
		},
		{
			name: "yarn.lock, version 1", file: "yarn.lock",
			src:  "zod@^3.22.0, zod@^3.22.4:\n  version \"3.22.4\"\n  resolved \"https://x\"\n  integrity " + sha512 + "\n",
			want: manifest.Hashes{"zod@3.22.4": {sha512}},
		},
		{
			// A checksum of yarn's own zip, not the tarball's.
			name: "yarn.lock, version 2 on", file: "yarn.lock",
			src:  "__metadata:\n  version: 6\n\n\"zod@npm:^3.22.0\":\n  version: 3.22.4\n  resolution: \"zod@npm:3.22.4\"\n  checksum: abc\n",
			want: manifest.Hashes{"zod@3.22.4": {"yarn:abc"}},
		},
		{
			name: "yarn.lock, nested fields and a quoted checksum", file: "yarn.lock",
			src:  "\"zod@npm:^3.22.0\":\n  version: 3.22.4\n  checksum: \"abc\"\n  dependencies:\n    checksum: \"npm:^1.0.0\"\n    integrity: \"npm:^1.0.0\"\n",
			want: manifest.Hashes{"zod@3.22.4": {"yarn:abc"}},
		},
		{
			name: "yarn.lock, single-quoted version and checksum, reordered fields, multi-hash integrity", file: "yarn.lock",
			src:  "'zod@npm:^3.22.0':\n  checksum: '10c0/abc'\n  version: '3.22.4'\n\na@^1.0.0:\n  integrity \"" + sha512 + " sha1-x\"\n  version '1.0.0'\n\n\"alias@npm:real@^1.0.0\":\n  version \"1.0.0\"\n  integrity " + sha512 + "\n",
			want: manifest.Hashes{"zod@3.22.4": {"yarn:10c0/abc"}, "a@1.0.0": {sha512, "sha1-x"}},
		},
		{
			name: "bun.lock", file: "bun.lock",
			src:  `{"lockfileVersion": 1, "packages": {"zod": ["zod@3.22.4", "", {}, "` + sha512 + `"], "a": ["a@workspace:packages/a"],}}`,
			want: manifest.Hashes{"zod@3.22.4": {sha512}},
		},
		{
			name: "uv.lock", file: "uv.lock",
			src: "[[package]]\nname = \"Requests\"\nversion = \"2.31.0\"\nsdist = { url = \"https://x\", hash = \"" + sha256a + "\", size = 1 }\nwheels = [\n    { url = \"https://y\", hash = \"" + sha256b + "\", size = 1 },\n]\n\n" +
				"[package.metadata]\nrequires-dist = [{ name = \"x\", hash = \"sha256:" + strings.Repeat("c", 64) + "\" }]\n",
			want: manifest.Hashes{"requests==2.31.0": {sha256a, sha256b}},
		},
		{
			name: "poetry.lock", file: "poetry.lock",
			src:  "[[package]]\nname = \"requests\"\nversion = \"2.31.0\"\nfiles = [\n    {file = \"requests-2.31.0-py3-none-any.whl\", hash = \"" + sha256a + "\"},\n]\n",
			want: manifest.Hashes{"requests==2.31.0": {sha256a}},
		},
		{
			name: "Pipfile.lock", file: "Pipfile.lock",
			src:  `{"default": {"requests": {"version": "==2.31.0", "hashes": ["` + sha256a + `"]}}}`,
			want: manifest.Hashes{"requests==2.31.0": {sha256a}},
		},
		{
			name: "requirements.txt with --generate-hashes", file: "requirements.txt",
			src:  "requests==2.31.0 \\\n    --hash=" + sha256a + " \\\n    --hash=" + sha256b + "\n    # via -r requirements.in\nidna==3.6\n",
			want: manifest.Hashes{"requests==2.31.0": {sha256a, sha256b}},
		},
		{
			name: "requirements.txt with tab-indented, quoted, commented, single-space and overlong hashes", file: "requirements.txt",
			src: "requests==2.31.0 \\\n\t--hash=\"" + sha256a + "\" \\\n\t--hash\t'" + sha256b + "' # --hash=sha256:" + strings.Repeat("c", 64) + "\n" +
				"httpx==0.27.0 --hash=" + sha256a + " --hash=" + sha256b + "\n" +
				"idna==3.6\t--hash=" + sha256a + "f\n",
			want: manifest.Hashes{"requests==2.31.0": {sha256a, sha256b}, "httpx==0.27.0": {sha256a, sha256b}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{tt.file: tt.src}
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, locks: map[string]manifest.Pins{}}

			_, ok := l.lockPins(tt.file)

			require.True(t, ok)
			assert.Equal(t, tt.want, l.lockHashes[tt.file])
		})
	}
}

func TestCargoDependencyFiles(t *testing.T) {
	for _, p := range []string{"Cargo.toml", "Cargo.lock", "crates/app/Cargo.toml", "crates/app/Cargo.lock"} {
		assert.True(t, isDependencyFile(p), "isDependencyFile(%q)", p)
		assert.True(t, isDiffedDependency(p), "isDiffedDependency(%q)", p)
	}
	assert.Contains(t, dependencyPathspecs, ":(top,glob)**/Cargo.toml")
	assert.Contains(t, dependencyPathspecs, ":(top,glob)**/Cargo.lock")
}

func TestChangedPackages_Cargo(t *testing.T) {
	const cargoLock = `version = 3

[[package]]
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "aaa"

[[package]]
name = "beta"
version = "0.5.0"
source = "sparse+https://index.crates.io/"
checksum = "bbb"

[metadata]
"checksum alpha 1.2.3 (registry+https://github.com/rust-lang/crates.io-index)" = "ccc"
`
	const cargoToml = `[package]
name = "app"
edition = "2021"

[dependencies]
alpha = "1.2.3"

[dependencies.beta]
version = "0.5.0"

[dependencies.my_gamma]
package = "real-gamma"
version = "0.9.0"

[workspace.dependencies.delta]
version = "2.0.0"
`
	tests := []struct {
		name, file, src, line string
		want, notWant         []string
		wantUnknown           bool
	}{
		{
			name:    "Cargo.lock version line marks its package",
			file:    "Cargo.lock",
			src:     cargoLock,
			line:    `"1.2.3"`,
			want:    []string{"alpha"},
			notWant: []string{"beta"},
		},
		{
			name:    "Cargo.lock checksum line marks its package",
			file:    "Cargo.lock",
			src:     cargoLock,
			line:    `"bbb"`,
			want:    []string{"beta"},
			notWant: []string{"alpha"},
		},
		{
			name:        "Cargo.lock metadata does not bleed from last package",
			file:        "Cargo.lock",
			src:         cargoLock,
			line:        `"ccc"`,
			notWant:     []string{"alpha", "beta"},
			wantUnknown: true,
		},
		{
			name:    "Cargo.toml inline dependency",
			file:    "Cargo.toml",
			src:     cargoToml,
			line:    `alpha = "1.2.3"`,
			want:    []string{"alpha"},
			notWant: []string{"beta"},
		},
		{
			name:    "Cargo.toml table version-only edit",
			file:    "Cargo.toml",
			src:     cargoToml,
			line:    `version = "0.5.0"`,
			want:    []string{"beta"},
			notWant: []string{"alpha", "real-gamma"},
		},
		{
			name:    "Cargo.toml renamed table version-only edit",
			file:    "Cargo.toml",
			src:     cargoToml,
			line:    `version = "0.9.0"`,
			want:    []string{"my_gamma", "real-gamma"},
			notWant: []string{"alpha", "beta"},
		},
		{
			name:    "Cargo.toml workspace dependency table version-only edit",
			file:    "Cargo.toml",
			src:     cargoToml,
			line:    `version = "2.0.0"`,
			want:    []string{"delta"},
			notWant: []string{"alpha", "beta"},
		},
		{
			name: "Cargo.lock package header with trailing comment",
			file: "Cargo.lock",
			src: `version = 3

[[package]] # note
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line: `"1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.lock package header with spaces inside brackets",
			file: "Cargo.lock",
			src: `version = 3

[[ package ]]
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line: `"1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.toml table header with spaces and trailing comment",
			file: "Cargo.toml",
			src: `[package]
name = "app"
edition = "2021"

[ dependencies.beta ] # note
version = "0.5.0"
`,
			line: `version = "0.5.0"`,
			want: []string{"beta"},
		},
		{
			name: "Cargo.lock package header with comment without space",
			file: "Cargo.lock",
			src: `version = 3

[[package]]# note
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line: `"1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.lock double-quoted package header",
			file: "Cargo.lock",
			src: `version = 3

[["package"]]
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line: `"1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.lock single-quoted package header",
			file: "Cargo.lock",
			src: `version = 3

[['package']]
name = "alpha"
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line: `"1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.lock name value with comment without space",
			file: "Cargo.lock",
			src: `version = 3

[[package]]
name = "alpha"# note
version = "1.2.3"
source = "registry+https://github.com/rust-lang/crates.io-index"
`,
			line:    `"1.2.3"`,
			want:    []string{"alpha"},
			notWant: []string{"note"},
		},
		{
			name: "Cargo.toml table header with comment without space",
			file: "Cargo.toml",
			src: `[package]
name = "app"
edition = "2021"

[dependencies.beta]# note
version = "0.5.0"
`,
			line: `version = "0.5.0"`,
			want: []string{"beta"},
		},
		{
			name: "Cargo.toml package value with comment without space",
			file: "Cargo.toml",
			src: `[package]
name = "app"
edition = "2021"

[dependencies.my_gamma]
package = "real-gamma"# note
version = "0.9.0"
`,
			line:    `version = "0.9.0"`,
			want:    []string{"my_gamma", "real-gamma"},
			notWant: []string{"note"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{tt.file: tt.src}
			n := lineOf(t, tt.src, tt.line)
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(addDiff(repo, tt.file, n, n))

			if tt.wantUnknown {
				assert.False(t, ok)
				return
			}
			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
			for _, w := range tt.notWant {
				assert.False(t, got[w], "%s changed unexpectedly", w)
			}
		})
	}
}

func TestChangedPackages_CargoEscapedTOMLUnknown(t *testing.T) {
	decodedCases := []struct {
		name, file, src, line string
		want                  []string
	}{
		{
			name: "Cargo.lock escaped name value",
			file: "Cargo.lock",
			src:  "version = 3\n\n[[package]]\nname = \"\\u0061lpha\"\nversion = \"1.2.3\"\n",
			line: `version = "1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.lock escaped package header key",
			file: "Cargo.lock",
			src:  "version = 3\n\n[[\"\\u0070ackage\"]]\nname = \"alpha\"\nversion = \"1.2.3\"\n",
			line: `version = "1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.toml escaped package value",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.a]\npackage = \"\\u0061lpha\"\nversion = \"1.2.3\"\n",
			line: `version = "1.2.3"`,
			want: []string{"a", "alpha"},
		},
		{
			name: "Cargo.toml escaped table header key",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.\"\\u0061lpha\"]\nversion = \"1.2.3\"\n",
			line: `version = "1.2.3"`,
			want: []string{"alpha"},
		},
		{
			name: "Cargo.toml inline table escaped package value",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na = { package = \"\\u0061lpha\", version = \"1.2.3\" }\n",
			line: `version = "1.2.3"`,
			want: []string{"a", "alpha"},
		},
		{
			name: "escaped dotted dependency key",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\n\"\\u0061lpha\".version = \"1.2\"\n",
			line: `version = "1.2"`,
			want: []string{"alpha"},
		},
		{
			name: "escaped dotted package value",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nx.package = \"\\u0061lpha\"\nx.version = \"1.2\"\n",
			line: `x.version = "1.2"`,
			want: []string{"x", "alpha"},
		},
		{
			name: "escaped dotted package key",
			file: "Cargo.toml",
			src:  "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nx.\"\\u0070ackage\" = \"alpha\"\nx.version = \"1.2\"\n",
			line: `x.version = "1.2"`,
			want: []string{"x", "alpha"},
		},
	}

	for _, tc := range decodedCases {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{tc.file: tc.src}
			n := lineOf(t, tc.src, tc.line)
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(addDiff(repo, tc.file, n, n))
			assert.True(t, ok)
			for _, w := range tc.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
		})
	}

	t.Run("target cfg header with escaped quotes remains known", func(t *testing.T) {
		src := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[target.\"cfg(target_os = \\\"windows\\\")\".dependencies]\nalpha = \"1.2.3\"\n"
		repo := fakeRepo{"Cargo.toml": src}
		n := lineOf(t, src, `alpha = "1.2.3"`)
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(addDiff(repo, "Cargo.toml", n, n))
		assert.True(t, ok)
		assert.True(t, got["alpha"])
	})
}

func TestChangedPackages_CargoDottedKeys(t *testing.T) {
	const head = "[package]\nname = \"app\"\nedition = \"2021\"\n\n"
	tests := []struct {
		name, src, line string
		want, notWant   []string
	}{
		{
			name:    "dependencies dotted version",
			src:     head + "[dependencies]\nbeta = \"0.5\"\nalpha.version = \"1.2\"\n",
			line:    `alpha.version = "1.2"`,
			want:    []string{"alpha"},
			notWant: []string{"beta"},
		},
		{
			name: "workspace dependencies dotted version",
			src:  "[workspace]\nmembers = []\n\n[workspace.dependencies]\nalpha.version = \"1.2\"\n",
			line: `alpha.version = "1.2"`,
			want: []string{"alpha"},
		},
		{
			name: "dev-dependencies dotted version",
			src:  head + "[dev-dependencies]\nalpha.version = \"1.2\"\n",
			line: `alpha.version = "1.2"`,
			want: []string{"alpha"},
		},
		{
			name: "build-dependencies dotted version",
			src:  head + "[build-dependencies]\nalpha.version = \"1.2\"\n",
			line: `alpha.version = "1.2"`,
			want: []string{"alpha"},
		},
		{
			name: "target cfg dependencies dotted version",
			src:  head + "[target.'cfg(unix)'.dependencies]\nalpha.version = \"1.2\"\n",
			line: `alpha.version = "1.2"`,
			want: []string{"alpha"},
		},
		{
			name: "dotted rename version line",
			src:  head + "[dependencies]\nx.package = \"alpha\"\nx.version = \"1.2\"\n",
			line: `x.version = "1.2"`,
			want: []string{"alpha", "x"},
		},
		{
			name: "dotted rename package line",
			src:  head + "[dependencies]\nx.package = \"alpha\"\nx.version = \"1.2\"\n",
			line: `x.package = "alpha"`,
			want: []string{"alpha", "x"},
		},
		{
			name: "dotted rename with version before package",
			src:  head + "[dependencies]\nx.version = \"1.2\"\nx.package = \"alpha\"\n",
			line: `x.version = "1.2"`,
			want: []string{"alpha", "x"},
		},
		{
			name: "quoted dotted dependency key",
			src:  head + "[dependencies]\n\"a.b\".version = \"1.2\"\n",
			line: `version = "1.2"`,
			want: []string{"a.b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"Cargo.toml": tt.src}
			n := lineOf(t, tt.src, tt.line)
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

			got, ok := l.changedPackages(addDiff(repo, "Cargo.toml", n, n))

			assert.True(t, ok)
			for _, w := range tt.want {
				assert.True(t, got[w], "%s not changed: %v", w, got)
			}
			for _, w := range tt.notWant {
				assert.False(t, got[w], "%s changed unexpectedly", w)
			}
		})
	}
}

func TestChangedPackages_CargoDecodeAndCompare(t *testing.T) {
	t.Run("inline table escaped package key and value", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na = { \"\\u0070ackage\" = \"\\u0061lpha\", version = \"1.2.3\" }\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -6,1 +6,1 @@\n-a = { \"\\u0070ackage\" = \"\\u0061lpha\", version = \"1.2.2\" }\n+a = { \"\\u0070ackage\" = \"\\u0061lpha\", version = \"1.2.3\" }\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["a"], "expected alias a in %v", got)
		assert.True(t, got["alpha"], "expected package alpha in %v", got)
	})

	t.Run("root-level dotted dependencies", func(t *testing.T) {
		newSrc := "dependencies.a.package = \"alpha\"\ndependencies.a.version = \"1.2.3\"\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -1,2 +1,2 @@\n dependencies.a.package = \"alpha\"\n-dependencies.a.version = \"1.2.2\"\n+dependencies.a.version = \"1.2.3\"\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["a"], "expected alias a in %v", got)
		assert.True(t, got["alpha"], "expected package alpha in %v", got)
	})

	t.Run("workspace table dotted dependencies", func(t *testing.T) {
		newSrc := "[workspace]\nmembers = []\ndependencies.a.package = \"alpha\"\ndependencies.a.version = \"1.2.3\"\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -3,2 +3,2 @@\n dependencies.a.package = \"alpha\"\n-dependencies.a.version = \"1.2.2\"\n+dependencies.a.version = \"1.2.3\"\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["a"], "expected alias a in %v", got)
		assert.True(t, got["alpha"], "expected package alpha in %v", got)
	})

	t.Run("Cargo.lock triple-quoted package name", func(t *testing.T) {
		newSrc := "version = 3\n\n[[package]]\nname = \"\"\"alpha\"\"\"\nversion = \"1.2.3\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n"
		repo := fakeRepo{"Cargo.lock": newSrc}
		diff := "diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -4,2 +4,2 @@\n name = \"\"\"alpha\"\"\"\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["alpha"], "expected alpha in %v", got)
	})

	t.Run("multi-line dotted features continuation line", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na.package = \"alpha\"\na.version = \"1.2.3\"\na.features = [\n    \"one\",\n    \"two\",\n]\nbeta = \"0.5.0\"\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -9,3 +9,3 @@\n     \"one\",\n-    \"old\",\n+    \"two\",\n ]\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["a"], "expected alias a in %v", got)
		assert.True(t, got["alpha"], "expected package alpha in %v", got)
		assert.False(t, got["beta"], "beta should not be marked changed")
	})

	t.Run("new Cargo.toml has empty old side", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na = { package = \"alpha\", version = \"1.2.3\" }\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\nnew file mode 100644\n--- /dev/null\n+++ b/Cargo.toml\n@@ -0,0 +1,6 @@\n+[package]\n+name = \"app\"\n+edition = \"2021\"\n+\n+[dependencies]\n+a = { package = \"alpha\", version = \"1.2.3\" }\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["a"])
		assert.True(t, got["alpha"])
	})

	t.Run("hunk context mismatch returns unknown", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -5,2 +5,2 @@\n [wrong-context]\n-alpha = \"1.2.2\"\n+alpha = \"1.2.3\"\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("old side decode error returns unknown", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -6,1 +6,1 @@\n-alpha = [\n+alpha = \"1.2.3\"\n"
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("lockfile edge switch marks dependency when both versions stay locked", func(t *testing.T) {
		newSrc := strings.Join([]string{
			"version = 3",
			"",
			"[[package]]",
			`name = "app"`,
			`version = "0.1.0"`,
			`dependencies = ["foo 2.0.0"]`,
			"",
			"[[package]]",
			`name = "other"`,
			`version = "0.1.0"`,
			`dependencies = ["foo 1.0.0"]`,
			"",
			"[[package]]",
			`name = "foo"`,
			`version = "1.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			"",
			"[[package]]",
			`name = "foo"`,
			`version = "2.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			"",
		}, "\n")
		repo := fakeRepo{"Cargo.lock": newSrc}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"--- a/Cargo.lock",
			"+++ b/Cargo.lock",
			"@@ -4,3 +4,3 @@",
			` name = "app"`,
			` version = "0.1.0"`,
			`-dependencies = ["foo 1.0.0"]`,
			`+dependencies = ["foo 2.0.0"]`,
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["app"], "expected owner app in %v", got)
		assert.True(t, got["foo"], "expected dependency foo in %v", got)
		assert.False(t, got["other"], "other should not be marked changed")
	})

	t.Run("legacy underscore dependency tables", func(t *testing.T) {
		for _, tc := range []struct {
			name, table string
		}{
			{name: "dev_dependencies", table: "[dev_dependencies]"},
			{name: "build_dependencies", table: "[build_dependencies]"},
			{name: "target dev_dependencies", table: "[target.'cfg(unix)'.dev_dependencies]"},
			{name: "target build_dependencies", table: "[target.'cfg(unix)'.build_dependencies]"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				newSrc := "[package]\nname = \"app\"\nedition = \"2018\"\n\n" + tc.table + "\nalpha = \"2.0.0\"\n"
				repo := fakeRepo{"Cargo.toml": newSrc}
				diff := "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -5,2 +5,2 @@\n " + tc.table + "\n-alpha = \"1.0.0\"\n+alpha = \"2.0.0\"\n"
				l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

				got, ok := l.changedPackages(diff)
				assert.True(t, ok)
				assert.True(t, got["alpha"], "expected alpha in %v", got)
			})
		}
	})

	t.Run("incomplete deletion hunk returns unknown", func(t *testing.T) {
		repo := fakeRepo{}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"deleted file mode 100644",
			"--- a/Cargo.lock",
			"+++ /dev/null",
			"@@ -1,6 +0,0 @@",
			"-[[package]]",
			`-name = "alpha"`,
			`-version = "1.0.0"`,
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("replace table change returns unknown", func(t *testing.T) {
		newSrc := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[replace]\n\"foo:1.2.3\" = { git = \"https://example.com/foo.git\", rev = \"bbb\" }\n"
		repo := fakeRepo{"Cargo.toml": newSrc}
		diff := strings.Join([]string{
			"diff --git a/Cargo.toml b/Cargo.toml",
			"--- a/Cargo.toml",
			"+++ b/Cargo.toml",
			"@@ -5,2 +5,2 @@",
			" [replace]",
			`-"foo:1.2.3" = { git = "https://example.com/foo.git", rev = "aaa" }`,
			`+"foo:1.2.3" = { git = "https://example.com/foo.git", rev = "bbb" }`,
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("Cargo.lock metadata change returns unknown", func(t *testing.T) {
		newSrc := strings.Join([]string{
			"[[package]]",
			`name = "foo"`,
			`version = "1.2.3"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			"",
			"[metadata]",
			`"checksum foo 1.2.3 (registry+https://github.com/rust-lang/crates.io-index)" = "newsum"`,
			"",
		}, "\n")
		repo := fakeRepo{"Cargo.lock": newSrc}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"--- a/Cargo.lock",
			"+++ b/Cargo.lock",
			"@@ -6,2 +6,2 @@",
			" [metadata]",
			`-"checksum foo 1.2.3 (registry+https://github.com/rust-lang/crates.io-index)" = "oldsum"`,
			`+"checksum foo 1.2.3 (registry+https://github.com/rust-lang/crates.io-index)" = "newsum"`,
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("lockfile edge swap across two owner versions marks both dependencies", func(t *testing.T) {
		newSrc := strings.Join([]string{
			"version = 3",
			"",
			"[[package]]",
			`name = "parent"`,
			`version = "1.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			`dependencies = ["bar"]`,
			"",
			"[[package]]",
			`name = "parent"`,
			`version = "2.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			`dependencies = ["foo"]`,
			"",
			"[[package]]",
			`name = "foo"`,
			`version = "1.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			"",
			"[[package]]",
			`name = "bar"`,
			`version = "1.0.0"`,
			`source = "registry+https://github.com/rust-lang/crates.io-index"`,
			"",
		}, "\n")
		repo := fakeRepo{"Cargo.lock": newSrc}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"--- a/Cargo.lock",
			"+++ b/Cargo.lock",
			"@@ -4,10 +4,10 @@",
			` name = "parent"`,
			` version = "1.0.0"`,
			` source = "registry+https://github.com/rust-lang/crates.io-index"`,
			`-dependencies = ["foo"]`,
			`+dependencies = ["bar"]`,
			" ",
			" [[package]]",
			` name = "parent"`,
			` version = "2.0.0"`,
			` source = "registry+https://github.com/rust-lang/crates.io-index"`,
			`-dependencies = ["bar"]`,
			`+dependencies = ["foo"]`,
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		got, ok := l.changedPackages(diff)
		assert.True(t, ok)
		assert.True(t, got["parent"], "expected parent in %v", got)
		assert.True(t, got["foo"], "expected foo in %v", got)
		assert.True(t, got["bar"], "expected bar in %v", got)
	})

	t.Run("both legacy and hyphenated dependency tables in same scope return unknown", func(t *testing.T) {
		for _, tc := range []struct {
			name, newSrc, diff string
		}{
			{
				name: "root dev tables",
				newSrc: strings.Join([]string{
					"[package]",
					`name = "app"`,
					`edition = "2018"`,
					"",
					"[dev-dependencies]",
					`alpha = "1.0.0"`,
					"",
					"[dev_dependencies]",
					`beta = "1.0.0"`,
					"",
				}, "\n"),
				diff: "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -7,0 +8,2 @@\n+[dev_dependencies]\n+beta = \"1.0.0\"\n",
			},
			{
				name: "root build tables",
				newSrc: strings.Join([]string{
					"[package]",
					`name = "app"`,
					`edition = "2018"`,
					"",
					"[build-dependencies]",
					`alpha = "1.0.0"`,
					"",
					"[build_dependencies]",
					`beta = "1.0.0"`,
					"",
				}, "\n"),
				diff: "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -7,0 +8,2 @@\n+[build_dependencies]\n+beta = \"1.0.0\"\n",
			},
			{
				name: "target dev tables",
				newSrc: strings.Join([]string{
					"[package]",
					`name = "app"`,
					`edition = "2018"`,
					"",
					"[target.'cfg(unix)'.dev-dependencies]",
					`alpha = "1.0.0"`,
					"",
					"[target.'cfg(unix)'.dev_dependencies]",
					`beta = "1.0.0"`,
					"",
				}, "\n"),
				diff: "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -7,0 +8,2 @@\n+[target.'cfg(unix)'.dev_dependencies]\n+beta = \"1.0.0\"\n",
			},
			{
				name: "target build tables",
				newSrc: strings.Join([]string{
					"[package]",
					`name = "app"`,
					`edition = "2018"`,
					"",
					"[target.'cfg(unix)'.build-dependencies]",
					`alpha = "1.0.0"`,
					"",
					"[target.'cfg(unix)'.build_dependencies]",
					`beta = "1.0.0"`,
					"",
				}, "\n"),
				diff: "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -7,0 +8,2 @@\n+[target.'cfg(unix)'.build_dependencies]\n+beta = \"1.0.0\"\n",
			},
			{
				name: "both tables only on old side",
				newSrc: strings.Join([]string{
					"[package]",
					`name = "app"`,
					`edition = "2018"`,
					"",
					"[dev-dependencies]",
					`alpha = "1.0.0"`,
					"",
				}, "\n"),
				diff: "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -6,3 +6,1 @@\n alpha = \"1.0.0\"\n-[dev_dependencies]\n-beta = \"1.0.0\"\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				repo := fakeRepo{"Cargo.toml": tc.newSrc}
				l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

				_, ok := l.changedPackages(tc.diff)
				assert.False(t, ok)
			})
		}
	})

	t.Run("deleted file starting at old line 5 returns unknown", func(t *testing.T) {
		repo := fakeRepo{}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"deleted file mode 100644",
			"--- a/Cargo.lock",
			"+++ /dev/null",
			"@@ -5,3 +0,0 @@",
			"-[[package]]",
			`-name = "alpha"`,
			`-version = "1.0.0"`,
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})

	t.Run("deleted file with no hunk returns unknown", func(t *testing.T) {
		repo := fakeRepo{}
		diff := strings.Join([]string{
			"diff --git a/Cargo.lock b/Cargo.lock",
			"deleted file mode 100644",
			"--- a/Cargo.lock",
			"+++ /dev/null",
			"",
		}, "\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo}

		_, ok := l.changedPackages(diff)
		assert.False(t, ok)
	})
}

func TestCargoLock_SourcesAndDeps(t *testing.T) {
	assert.True(t, isCratesIOSource("registry+https://github.com/rust-lang/crates.io-index"))
	assert.True(t, isCratesIOSource("sparse+https://index.crates.io/"))
	assert.False(t, isCratesIOSource(""))
	assert.False(t, isCratesIOSource("git+https://github.com/org/repo.git"))
	assert.False(t, isCratesIOSource("registry+https://corp.example/index"))

	const cratesIO = "registry+https://github.com/rust-lang/crates.io-index"
	const sparseIO = "sparse+https://index.crates.io/"
	const lockSrc = `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = [
    "alpha",
    "beta",
    "gamma 0.3.4",
    "ambig",
    "dup 1.0.0",
    "dup 2.0.0",
    "v1dep 1.0.0 (registry+https://github.com/rust-lang/crates.io-index)",
    "gitdep",
    "altreg",
    "localdep",
]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + cratesIO + `"
dependencies = [
    "gamma 0.2.15",
]

[[package]]
name = "beta"
version = "2.0.0"
source = "` + sparseIO + `"

[[package]]
name = "gamma"
version = "0.2.15"
source = "` + cratesIO + `"

[[package]]
name = "gamma"
version = "0.3.4"
source = "` + cratesIO + `"

[[package]]
name = "ambig"
version = "1.0.0"
source = "` + cratesIO + `"

[[package]]
name = "ambig"
version = "2.0.0"
source = "` + cratesIO + `"

[[package]]
name = "dup"
version = "1.0.0"
source = "` + cratesIO + `"

[[package]]
name = "dup"
version = "2.0.0"
source = "` + cratesIO + `"

[[package]]
name = "v1dep"
version = "1.0.0"
source = "` + cratesIO + `"

[[package]]
name = "gitdep"
version = "1.0.0"
source = "git+https://github.com/example/gitdep.git"

[[package]]
name = "altreg"
version = "1.0.0"
source = "registry+https://corp.example/index"

[[package]]
name = "localdep"
version = "0.1.0"
`
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n",
		"Cargo.lock": lockSrc,
	}
	l := &libraryLookup{
		r:          newTestCore(t.Context(), "", repo),
		ctx:        t.Context(),
		repo:       repo,
		cargoLocks: map[string]*manifest.CargoLock{},
	}

	lockPath, lock, root := l.cargoLockFor("src/lib.rs")
	require.NotNil(t, lock)
	require.NotNil(t, root)
	assert.Equal(t, "Cargo.lock", lockPath)

	alpha := resolveCargoLockDep(lock, root, "alpha")
	require.NotNil(t, alpha)
	assert.Equal(t, "1.0.0", alpha.Version)

	beta := resolveCargoLockDep(lock, root, "beta")
	require.NotNil(t, beta)
	assert.Equal(t, "2.0.0", beta.Version)

	gammaApp := resolveCargoLockDep(lock, root, "gamma")
	require.NotNil(t, gammaApp)
	assert.Equal(t, "0.3.4", gammaApp.Version)

	gammaAlpha := resolveCargoLockDep(lock, alpha, "gamma")
	require.NotNil(t, gammaAlpha)
	assert.Equal(t, "0.2.15", gammaAlpha.Version)

	v1 := resolveCargoLockDep(lock, root, "v1dep")
	require.NotNil(t, v1)
	assert.Equal(t, "1.0.0", v1.Version)

	assert.Nil(t, resolveCargoLockDep(lock, root, "ambig"))
	assert.Nil(t, resolveCargoLockDep(lock, root, "dup"))
	assert.Nil(t, resolveCargoLockDep(lock, root, "gitdep"))
	assert.Nil(t, resolveCargoLockDep(lock, root, "altreg"))
	assert.Nil(t, resolveCargoLockDep(lock, root, "localdep"))
	assert.Nil(t, resolveCargoLockDep(lock, root, "missing"))
}

func TestCargoLock_WorkspaceAndVendoredAndInvalid(t *testing.T) {
	t.Run("workspace member uses workspace root Cargo.lock", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":            "[workspace]\nmembers = [\"crates/app\"]\n",
			"Cargo.lock":            "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"registry+https://github.com/rust-lang/crates.io-index\"\n",
			"crates/app/Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, root := l.cargoLockFor("crates/app/src/lib.rs")
		require.NotNil(t, lock)
		require.NotNil(t, root)
		assert.Equal(t, "Cargo.lock", lockPath)
		assert.Equal(t, "1.0.0", resolveCargoLockDep(lock, root, "alpha").Version)
	})

	t.Run("explicit workspace path uses that workspace root Cargo.lock", func(t *testing.T) {
		repo := fakeRepo{
			"ws/Cargo.toml":       "[workspace]\nmembers = [\"../apps/app\"]\n",
			"ws/Cargo.lock":       "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"sparse+https://index.crates.io/\"\n",
			"apps/app/Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\nworkspace = \"../../ws\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, root := l.cargoLockFor("apps/app/src/lib.rs")
		require.NotNil(t, lock)
		require.NotNil(t, root)
		assert.Equal(t, "ws/Cargo.lock", lockPath)
	})

	t.Run("vendored source replacement in .cargo/config.toml disables lookup", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":         "[package]\nname = \"app\"\nedition = \"2021\"\n",
			"Cargo.lock":         "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n",
			".cargo/config.toml": "[source.crates-io]\nreplace-with = \"vendored-sources\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("vendored source replacement in legacy .cargo/config disables lookup", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\n",
			"Cargo.lock":    "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n",
			".cargo/config": "[source.crates-io]\nreplace-with = \"vendor\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("repo .cargo/config takes precedence over .cargo/config.toml", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":         "[package]\nname = \"app\"\nedition = \"2021\"\n",
			"Cargo.lock":         "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n",
			".cargo/config":      "[net]\noffline = true\n",
			".cargo/config.toml": "[source.crates-io]\nreplace-with = \"vendor\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, _ := l.cargoLockFor("src/lib.rs")
		require.NotNil(t, lock)
		assert.Equal(t, "Cargo.lock", lockPath)
	})

	t.Run("missing or malformed Cargo.lock or duplicate local package returns nil", func(t *testing.T) {
		cases := []fakeRepo{
			{"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n"},
			{"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n", "Cargo.lock": "[[[broken"},
			{"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n", "Cargo.lock": "version = 3\n\n[[package]]\nname = \"other\"\nversion = \"0.1.0\"\n"},
			{"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n", "Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"app\"\nversion = \"0.2.0\"\n"},
		}
		for _, repo := range cases {
			l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
			_, lock, root := l.cargoLockFor("src/lib.rs")
			assert.True(t, lock == nil || root == nil)
		}
	})
}

func TestCargoLock_CargoHomeSourceReplacement(t *testing.T) {
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\n",
	}

	t.Run("config.toml replaces crates-io", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config.toml"), "[source.crates-io]\nreplace-with = \"vendored-sources\"\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("legacy config replaces crates-io", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config"), "[source.crates-io]\nreplace-with = \"mirror\"\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("malformed config.toml disables lookup", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config.toml"), "[source.crates-io\nbroken")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("config.toml without replacement allows lookup", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config.toml"), "[net]\noffline = true\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, _ := l.cargoLockFor("src/lib.rs")
		require.NotNil(t, lock)
		assert.Equal(t, "Cargo.lock", lockPath)
	})

	t.Run("CARGO_HOME config takes precedence over config.toml replacement", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config"), "[net]\noffline = true\n")
		writeCacheFile(t, filepath.Join(home, "config.toml"), "[source.crates-io]\nreplace-with = \"vendor\"\n")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, _ := l.cargoLockFor("src/lib.rs")
		require.NotNil(t, lock)
		assert.Equal(t, "Cargo.lock", lockPath)
	})

	t.Run("CARGO_HOME config takes precedence over malformed config.toml", func(t *testing.T) {
		home := t.TempDir()
		writeCacheFile(t, filepath.Join(home, "config"), "[net]\noffline = true\n")
		writeCacheFile(t, filepath.Join(home, "config.toml"), "[source.crates-io\nbroken")
		l := &libraryLookup{r: newTestCore(t.Context(), "", baseRepo), ctx: t.Context(), repo: baseRepo, cargoHome: home, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, _ := l.cargoLockFor("src/lib.rs")
		require.NotNil(t, lock)
		assert.Equal(t, "Cargo.lock", lockPath)
	})
}

func TestCargoLock_StandaloneDoesNotBorrowAncestorLock(t *testing.T) {
	t.Run("missing own Cargo.lock returns nil", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":     "[package]\nname = \"root\"\nedition = \"2021\"\n",
			"Cargo.lock":     "version = 3\n\n[[package]]\nname = \"root\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"sub\"\nversion = \"0.1.0\"\n",
			"sub/Cargo.toml": "[package]\nname = \"sub\"\nedition = \"2021\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("sub/src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("malformed own Cargo.lock does not fall back to ancestor", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":     "[package]\nname = \"root\"\nedition = \"2021\"\n",
			"Cargo.lock":     "version = 3\n\n[[package]]\nname = \"root\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"sub\"\nversion = \"0.1.0\"\n",
			"sub/Cargo.toml": "[package]\nname = \"sub\"\nedition = \"2021\"\n",
			"sub/Cargo.lock": "[[[broken",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		_, lock, _ := l.cargoLockFor("sub/src/lib.rs")
		assert.Nil(t, lock)
	})

	t.Run("own valid Cargo.lock is used", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":     "[package]\nname = \"root\"\nedition = \"2021\"\n",
			"Cargo.lock":     "version = 3\n\n[[package]]\nname = \"root\"\nversion = \"0.1.0\"\n\n[[package]]\nname = \"sub\"\nversion = \"0.1.0\"\n",
			"sub/Cargo.toml": "[package]\nname = \"sub\"\nedition = \"2021\"\n",
			"sub/Cargo.lock": "version = 3\n\n[[package]]\nname = \"sub\"\nversion = \"0.2.0\"\n",
		}
		l := &libraryLookup{r: newTestCore(t.Context(), "", repo), ctx: t.Context(), repo: repo, cargoLocks: map[string]*manifest.CargoLock{}}
		lockPath, lock, root := l.cargoLockFor("sub/src/lib.rs")
		require.NotNil(t, lock)
		require.NotNil(t, root)
		assert.Equal(t, "sub/Cargo.lock", lockPath)
		assert.Equal(t, "0.2.0", root.Version)
	})
}

func TestDecodedDiffSections_HunkHeaders(t *testing.T) {
	unknown := diffHunk{oldCount: -1, newCount: -1}
	tests := []struct {
		name   string
		header string
		want   diffHunk
	}{
		{"all four numbers", "@@ -1,2 +3,4 @@ [dependencies]", diffHunk{oldStart: 1, oldCount: 2, newStart: 3, newCount: 4}},
		{"missing counts are 1", "@@ -5 +7 @@", diffHunk{oldStart: 5, oldCount: 1, newStart: 7, newCount: 1}},
		{"zero counts", "@@ -5,0 +7,0 @@", diffHunk{oldStart: 5, newStart: 7}},
		{"text right after the closing @@", "@@ -5 +7 @@junk", diffHunk{oldStart: 5, oldCount: 1, newStart: 7, newCount: 1}},
		{"nonsense", "@@ nonsense @@", unknown},
		{"no closing @@", "@@ -5 +7", unknown},
		{"a number too large to read", "@@ -5 +7,99999999999999999999 @@", unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secs := decodedDiffSections("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n" + tt.header + "\n")
			require.Len(t, secs, 1)
			assert.Equal(t, []diffHunk{tt.want}, secs[0].hunks)
		})
	}
}
