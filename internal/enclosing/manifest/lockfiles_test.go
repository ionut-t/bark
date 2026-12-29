package manifest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPnpmKey(t *testing.T) {
	for key, want := range map[string]string{
		"zod@3.22.4":                     "zod 3.22.4",
		"/zod@3.22.4":                    "zod 3.22.4",
		"'@scope/a@1.0.0(react@18.2.0)'": "@scope/a 1.0.0",
		"/@scope/a/1.0.0_react@18.2.0":   "@scope/a 1.0.0",
		"/zod/3.22.4":                    "zod 3.22.4",
	} {
		name, version, ok := pnpmKey(key)
		assert.True(t, ok, key)
		assert.Equal(t, want, strings.Join([]string{name, version}, " "), key)
	}
}

// A pnpm lockfile gives the same pins however its YAML is written.
func TestPnpmLockPins_YAMLForms(t *testing.T) {
	type result struct {
		pins   Pins
		hashes Hashes
		paths  LockPathPins
	}

	want := result{
		pins: Pins{
			"a":        {"1.0.0"},
			"@scope/b": {"2.0.0"},
		},
		hashes: Hashes{
			"a@1.0.0":        {"sha512-a"},
			"@scope/b@2.0.0": {"sha512-b"},
		},
		paths: LockPathPins{
			Paths: map[string]string{
				"node_modules/a":                 "1.0.0",
				"apps/web/node_modules/@scope/b": "2.0.0",
			},
			PkgDeps: map[string]map[string]string{
				"a@1.0.0":        {"@scope/b": "2.0.0"},
				"@scope/b@2.0.0": {},
			},
			HasImporters: true,
		},
	}

	tests := []struct {
		name, src string
	}{
		{
			name: "block maps, as pnpm writes them",
			src: `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      a:
        specifier: ^1.0.0
        version: 1.0.0

  apps/web:
    devDependencies:
      '@scope/b':
        specifier: ^2.0.0
        version: 2.0.0(a@1.0.0)

packages:

  a@1.0.0:
    resolution: {integrity: sha512-a}

  '@scope/b@2.0.0':
    resolution: {integrity: sha512-b}

snapshots:

  a@1.0.0:
    dependencies:
      '@scope/b': 2.0.0(a@1.0.0)

  '@scope/b@2.0.0(a@1.0.0)': {}
`,
		},
		{
			name: "inline dependency groups",
			src: `importers:
  .:
    dependencies: {a: {specifier: ^1.0.0, version: 1.0.0}}
  apps/web:
    devDependencies: {'@scope/b': {specifier: ^2.0.0, version: 2.0.0}}
packages:
  a@1.0.0: {resolution: {integrity: sha512-a}}
  '@scope/b@2.0.0': {resolution: {integrity: sha512-b}}
snapshots:
  a@1.0.0: {dependencies: {'@scope/b': 2.0.0}}
  '@scope/b@2.0.0': {}
`,
		},
		{
			name: "inline sections",
			src: `importers: {.: {dependencies: {a: {version: 1.0.0}}}, apps/web: {devDependencies: {'@scope/b': {version: 2.0.0}}}}
packages: {a@1.0.0: {resolution: {integrity: sha512-a}}, '@scope/b@2.0.0': {resolution: {integrity: sha512-b}}}
snapshots: {a@1.0.0: {dependencies: {'@scope/b': 2.0.0}}, '@scope/b@2.0.0': {}}
`,
		},
		{
			name: "explicit keys",
			src: `importers:
  ? .
  : dependencies:
      ? a
      : version: 1.0.0
  ? apps/web
  : devDependencies:
      ? '@scope/b'
      : version: 2.0.0
packages:
  ? a@1.0.0
  : resolution: {integrity: sha512-a}
  ? '@scope/b@2.0.0'
  : resolution: {integrity: sha512-b}
snapshots:
  ? a@1.0.0
  : dependencies:
      ? '@scope/b'
      : 2.0.0
  ? '@scope/b@2.0.0'
  : {}
`,
		},
		{
			name: "split over two documents",
			src: `---
importers:
  .:
    dependencies:
      a:
        version: 1.0.0
packages:
  a@1.0.0:
    resolution: {integrity: sha512-a}
snapshots:
  a@1.0.0:
    dependencies:
      '@scope/b': 2.0.0
---
importers:
  apps/web:
    devDependencies:
      '@scope/b':
        version: 2.0.0
packages:
  '@scope/b@2.0.0':
    resolution: {integrity: sha512-b}
snapshots:
  '@scope/b@2.0.0': {}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := result{pins: Pins{}, hashes: Hashes{}}

			PnpmLockPins([]byte(tt.src), got.pins, got.hashes, &got.paths)

			assert.Equal(t, want, got)
		})
	}
}

// A section or dependency group counts even with nothing in it: the
// packages it doesn't list aren't installed for the importer.
func TestPnpmLockPins_HasImporters(t *testing.T) {
	for src, want := range map[string]bool{
		"packages: {}\n":                  false,
		"importers: {}\n":                 true,
		"importers:\npackages: {}\n":      true,
		"dependencies: {}\n":              true,
		"dependencies:\n":                 true,
		"devDependencies: null\n":         true,
		"packages: {}\n---\nimporters:\n": true,
	} {
		var lp LockPathPins

		PnpmLockPins([]byte(src), Pins{}, Hashes{}, &lp)

		assert.Equal(t, want, lp.HasImporters, src)
	}
}

// A lockfile Bark can't read in full pins nothing, not the part before the
// error.
func TestPnpmLockPins_Unreadable(t *testing.T) {
	const valid = "importers:\n  .:\n    dependencies:\n      a:\n        version: 1.0.0\npackages:\n  a@1.0.0:\n    resolution: {integrity: sha512-a}\n"

	for name, src := range map[string]string{
		"a malformed later document": valid + "---\npackages: [\n",
		"a package listed twice":     valid + "  a@1.0.0: {}\n",
		"a dependency listed twice":  valid + "snapshots:\n  a@1.0.0:\n    dependencies:\n      b: 1.0.0\n      b: 2.0.0\n",
		"a section that isn't a map": valid + "snapshots: [a]\n",
		"an alias":                   valid + "snapshots:\n  a@1.0.0: &a {}\n  b@1.0.0: *a\n",
		"a list as a key":            valid + "snapshots:\n  ? [a]\n  : {}\n",
		"a map as a key":             valid + "snapshots:\n  ? {a: b}\n  : {}\n",
		"a null key":                 valid + "snapshots:\n  a@1.0.0:\n    dependencies:\n      null: 1.0.0\n",
		"a merge at the root":        valid + "<<: {devDependencies: {b: 1.0.0}}\n",
		"a merge in a section":       valid + "snapshots:\n  <<: {b@1.0.0: {}}\n",
	} {
		t.Run(name, func(t *testing.T) {
			ps, hs := Pins{}, Hashes{}
			var lp LockPathPins

			PnpmLockPins([]byte(src), ps, hs, &lp)

			assert.Empty(t, ps)
			assert.Empty(t, hs)
			assert.Equal(t, LockPathPins{}, lp)
		})
	}
}

// Quoted, null and << are ordinary names.
func TestPnpmLockPins_QuotedKeys(t *testing.T) {
	var lp LockPathPins

	PnpmLockPins([]byte("dependencies:\n  'null': 1.0.0\n  \"<<\": 2.0.0\n"), Pins{}, Hashes{}, &lp)

	assert.Equal(t, map[string]string{
		"node_modules/null": "1.0.0",
		"node_modules/<<":   "2.0.0",
	}, lp.Paths)
}

func TestTOMLLockPins(t *testing.T) {
	hash := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	for name, tt := range map[string]struct {
		src    string
		pins   Pins
		hashes Hashes
	}{
		"comments after a header, a name and a version": {
			src:    "[[package]] # note\nname = \"Alpha\" # note\nversion = \"1.0.0\" # note\nfiles = [{ file = \"a.whl\", hash = \"" + hash("a") + "\" }]\n",
			pins:   Pins{"alpha": {"1.0.0"}},
			hashes: Hashes{"alpha==1.0.0": {hash("a")}},
		},
		"a hash commented out": {
			src:    "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nfiles = [\n    { file = \"a.whl\", hash = \"" + hash("a") + "\" },\n    # { file = \"b.whl\", hash = \"" + hash("b") + "\" },\n]\n",
			pins:   Pins{"alpha": {"1.0.0"}},
			hashes: Hashes{"alpha==1.0.0": {hash("a")}},
		},
		"wheels as tables, and no version": {
			src:    "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n\n[[package.wheels]]\nurl = \"x\"\nhash = \"" + hash("a") + "\"\n\n[[package]]\nname = \"app\"\nsource = { virtual = \".\" }\n",
			pins:   Pins{"alpha": {"1.0.0"}},
			hashes: Hashes{"alpha==1.0.0": {hash("a")}},
		},
		"another algorithm's hash": {
			src:    "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsdist = { url = \"x\", hash = \"md5:abc\" }\n",
			pins:   Pins{"alpha": {"1.0.0"}},
			hashes: Hashes{},
		},
		"hashes in poetry's metadata, unless two versions share a name": {
			src:    "[[package]]\nname = \"Alpha\"\nversion = \"1.0.0\"\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\n\n[[package]]\nname = \"beta\"\nversion = \"2.0.0\"\n\n[metadata.files]\nalpha = [{ file = \"a.whl\", hash = \"" + hash("a") + "\" }]\nbeta = [{ file = \"b.whl\", hash = \"" + hash("b") + "\" }]\n",
			pins:   Pins{"alpha": {"1.0.0"}, "beta": {"1.0.0", "2.0.0"}},
			hashes: Hashes{"alpha==1.0.0": {hash("a")}},
		},
		"hashes in pdm's metadata, by version": {
			src:    "[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\n\n[[package]]\nname = \"beta\"\nversion = \"2.0.0\"\n\n[metadata.files]\n\"beta 1.0.0\" = [{ url = \"a.whl\", hash = \"" + hash("a") + "\" }]\n\"beta 2.0.0\" = [{ url = \"b.whl\", hash = \"" + hash("b") + "\" }]\n\"gone 1.0.0\" = [{ url = \"c.whl\", hash = \"" + hash("c") + "\" }]\n",
			pins:   Pins{"beta": {"1.0.0", "2.0.0"}},
			hashes: Hashes{"beta==1.0.0": {hash("a")}, "beta==2.0.0": {hash("b")}},
		},
		"not TOML": {
			src:    "[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\n<<<<<<< HEAD\n",
			pins:   Pins{},
			hashes: Hashes{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ps, hs := Pins{}, Hashes{}

			TOMLLockPins([]byte(tt.src), ps, hs)

			assert.Equal(t, tt.pins, ps)
			assert.Equal(t, tt.hashes, hs)
		})
	}
}

func TestRequirementsPins_Markers(t *testing.T) {
	hash := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }

	for name, tt := range map[string]struct {
		src    string
		pins   Pins
		hashes Hashes
	}{
		"a version per platform": {
			src:    "pkg==1.0 ; sys_platform == \"linux\"\npkg==2.0 ; sys_platform == \"win32\"\n",
			pins:   Pins{"pkg": {""}},
			hashes: Hashes{},
		},
		"one marked line, no spaces, with extras": {
			src:    "Pkg[extra]==1.0;python_version>='3.9'\n",
			pins:   Pins{"pkg": {""}},
			hashes: Hashes{},
		},
		"a marked line's hashes": {
			src:    "pkg==1.0 ; sys_platform == \"linux\" \\\n    --hash=" + hash("a") + "\nother==3.0 \\\n    --hash=" + hash("b") + "\n",
			pins:   Pins{"pkg": {""}, "other": {"3.0"}},
			hashes: Hashes{"other==3.0": {hash("b")}},
		},
		"an unmarked line too": {
			src:    "pkg==1.0\npkg==2.0 ; sys_platform == \"win32\"\n",
			pins:   Pins{"pkg": {"1.0", ""}},
			hashes: Hashes{},
		},
		"parenthesized versions": {
			src:    "pkg (==2.0) ; sys_platform == \"win32\"\nother[extra] ( == 3.0 )\n",
			pins:   Pins{"pkg": {""}, "other": {"3.0"}},
			hashes: Hashes{},
		},
		"a marker in a comment": {
			src:    "pkg==1.0  # ; sys_platform == \"linux\"\n",
			pins:   Pins{"pkg": {"1.0"}},
			hashes: Hashes{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ps, hs := Pins{}, Hashes{}

			RequirementsPins([]byte(tt.src), ps, hs)

			assert.Equal(t, tt.pins, ps)
			assert.Equal(t, tt.hashes, hs)
		})
	}
}
