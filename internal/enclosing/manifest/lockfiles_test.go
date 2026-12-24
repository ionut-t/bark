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
