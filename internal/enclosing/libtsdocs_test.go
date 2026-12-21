package enclosing

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
				long := strings.Repeat("x", maxLibraryIdent+1)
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

func TestDtsCandidates(t *testing.T) {
	for in, want := range map[string][]string{
		"./lib/index.d.ts": {"lib/index.d.ts"},
		"./lib/index.js":   {"lib/index.d.ts"},
		"./lib/index.mjs":  {"lib/index.d.mts"},
		"lib":              {"lib.d.ts", "lib/index.d.ts"},
		".":                {"index.d.ts"},
		"./src/index.ts":   nil,
		"../escape.d.ts":   nil,
		"/abs/index.d.ts":  nil,
	} {
		assert.Equal(t, want, dtsCandidates(in), in)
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
