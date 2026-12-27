package enclosing

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nxRepo is an Nx workspace: apps/web imports @org/models, a library whose
// index re-exports its files. Other libraries declare a Project of their
// own, too many for a lookup by name to pick from.
func nxRepo(component string) fakeRepo {
	repo := fakeRepo{
		"tsconfig.base.json": `{
  // Path aliases for the libraries.
  "compilerOptions": {
    "baseUrl": ".",
    "paths": {
      "@org/models": ["libs/models/src/index.ts"],
      "@org/*": ["libs/*/src/index.ts"], // the rest
    },
  },
}
`,
		"apps/web/tsconfig.json":                "{ \"extends\": \"../../tsconfig.base.json\" }\n",
		"libs/models/src/index.ts":              "export * from './lib/team';\nexport * from './lib/project';\nexport { ProjectModel as Renamed } from './lib/model';\n",
		"libs/models/src/lib/team.ts":           "export interface Team {\n  name: string;\n}\n",
		"libs/models/src/lib/project.ts":        projectTS,
		"libs/models/src/lib/model.ts":          "export interface ProjectModel {\n  id: string;\n}\n",
		"apps/web/src/app/project.component.ts": component,
	}
	for i := range 3 {
		repo[fmt.Sprintf("libs/other%d/src/project.ts", i)] = projectTS
	}
	return repo
}

func TestRelated_TypeScriptImports(t *testing.T) {
	tests := []struct {
		name      string
		component string
		want      []string
	}{
		{
			name:      "a path alias and a barrel",
			component: "import { Project } from '@org/models';\n\nexport function names(p: Project) {\n  return p.teamMembers.map((m) => m);\n}\n",
			want:      []string{"libs/models/src/lib/project.ts:1-4 definition of Project"},
		},
		{
			name:      "an alias, on the import and in the barrel",
			component: "import { Renamed as R } from '@org/models';\n\nexport function names(p: R) {\n  return p.teamMembers.map((m) => m);\n}\n",
			want:      []string{"libs/models/src/lib/model.ts:1-3 definition of ProjectModel"},
		},
		{
			name:      "a namespace import",
			component: "import * as models from '@org/models';\n\nexport function names(p: models.Project) {\n  return p.teamMembers.map((m) => m);\n}\n",
			want:      []string{"libs/models/src/lib/project.ts:1-4 definition of Project"},
		},
		{
			name:      "a wildcard path alias",
			component: "import { Project } from '@org/models';\nimport { Team } from '@org/teams';\n\nexport function names(p: Project, t: Team) {\n  return t.name;\n}\n",
			want:      []string{"libs/teams/src/lib/team.ts:1-3 definition of Team"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := nxRepo(tt.component)
			repo["libs/teams/src/index.ts"] = "export { Team } from './lib/team';\n"
			repo["libs/teams/src/lib/team.ts"] = "export interface Team {\n  name: string;\n}\n"
			line := lineOf(t, tt.component, "return")
			got := findRelated(t, repo, addDiff(repo, "apps/web/src/app/project.component.ts", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TypeScriptRelativeImports(t *testing.T) {
	tests := []struct {
		name string
		repo fakeRepo
		want []string
	}{
		{
			name: "a default export",
			repo: fakeRepo{
				"src/def.ts": "export default interface Thing {\n  a: number;\n}\n",
				"src/app.ts": "import Def from './def';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/def.ts:1-3 definition of Thing"},
		},
		{
			name: "a default export under an alias",
			repo: fakeRepo{
				"src/def.ts": "interface Thing {\n  a: number;\n}\nexport { Thing as default };\n",
				"src/app.ts": "import Def from './def';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/def.ts:1-3 definition of Thing"},
		},
		{
			name: "a re-exported default",
			repo: fakeRepo{
				"src/models/def.ts":   "export default interface Thing {\n  a: number;\n}\n",
				"src/models/index.ts": "export { default } from './def';\n",
				"src/app.ts":          "import Def from './models';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/models/def.ts:1-3 definition of Thing"},
		},
		{
			name: "a re-export as the default",
			repo: fakeRepo{
				"src/models/def.ts":   "export interface Thing {\n  a: number;\n}\n",
				"src/models/index.ts": "export { Thing as default } from './def';\n",
				"src/app.ts":          "import Def from './models';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/models/def.ts:1-3 definition of Thing"},
		},
		{
			name: "a default alias of an import, not of a like-named export",
			repo: fakeRepo{
				"src/real.ts": "export interface Real {\n  a: number;\n}\n",
				"src/def.ts":  "import type { Real as Local } from './real';\ninterface Fake {\n  a: number;\n}\nexport { Local as default, Fake as Local };\n",
				"src/app.ts":  "import Def from './def';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/real.ts:1-3 definition of Real"},
		},
		{
			name: "a named alias of an import, not of a like-named export",
			repo: fakeRepo{
				"src/real.ts": "export interface Real {\n  a: number;\n}\n",
				"src/def.ts":  "import type { Real as Local } from './real';\ninterface Fake {\n  a: number;\n}\nexport { Local as Thing, Fake as Local };\n",
				"src/app.ts":  "import { Thing } from './def';\n\nexport function f(d: Thing) {\n  return d.a;\n}\n",
			},
			want: []string{"src/real.ts:1-3 definition of Real"},
		},
		{
			name: "export default of an import, not of a like-named export",
			repo: fakeRepo{
				"src/real.ts": "export interface Real {\n  a: number;\n}\n",
				"src/def.ts":  "import type { Real as Local } from './real';\ninterface Fake {\n  a: number;\n}\nexport default Local;\nexport { Fake as Local };\n",
				"src/app.ts":  "import Def from './def';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/real.ts:1-3 definition of Real"},
		},
		{
			name: "an export alias, not a private declaration of its name",
			repo: fakeRepo{
				"src/def.ts": "interface Thing {\n  fake: string;\n}\ninterface Real {\n  a: number;\n}\nexport { Real as Thing };\n",
				"src/app.ts": "import { Thing } from './def';\n\nexport function f(d: Thing) {\n  return d.a;\n}\n",
			},
			want: []string{"src/def.ts:4-6 definition of Real"},
		},
		{
			name: "a re-export, not a private declaration of its name",
			repo: fakeRepo{
				"src/real.ts":         "export interface Real {\n  a: number;\n}\n",
				"src/models/index.ts": "interface Thing {\n  fake: string;\n}\nexport { Real as \"Th\\u0069ng\" } from '../real';\n",
				"src/app.ts":          "import { Thing } from './models';\n\nexport function f(d: Thing) {\n  return d.a;\n}\n",
			},
			want: []string{"src/real.ts:1-3 definition of Real"},
		},
		{
			name: "a default exported under a quoted name",
			repo: fakeRepo{
				"src/def.ts": "interface Thing {\n  a: number;\n}\nexport { Thing as \"default\" };\n",
				"src/app.ts": "import Def from './def';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
			want: []string{"src/def.ts:1-3 definition of Thing"},
		},
		{
			name: "export * supplies no default",
			repo: fakeRepo{
				"src/models/def.ts":   "export default interface Thing {\n  a: number;\n}\n",
				"src/models/index.ts": "export * from './def';\n",
				"src/app.ts":          "import Def from './models';\n\nexport function f(d: Def) {\n  return d.a;\n}\n",
			},
		},
		{
			name: "an ESM import of the compiled file",
			repo: fakeRepo{
				"src/models/project.ts": projectTS,
				"src/app.ts":            "import type { Project } from './models/project.js';\n\nexport function f(d: Project) {\n  return d.teamMembers;\n}\n",
			},
			want: []string{"src/models/project.ts:1-4 definition of Project"},
		},
		{
			name: "a directory's index re-exporting an import",
			repo: fakeRepo{
				"src/models/project.ts": projectTS,
				"src/models/index.ts":   "import { Project } from './project';\n\nexport { Project };\n",
				"src/app.ts":            "import { Project } from './models';\n\nexport function f(d: Project) {\n  return d.teamMembers;\n}\n",
			},
			want: []string{"src/models/project.ts:1-4 definition of Project"},
		},
		{
			// The type is inferred from a schema: the type, then the schema.
			name: "a zod schema",
			repo: fakeRepo{
				"src/schema.ts": "import { z } from 'zod';\n\nexport const ProjectSchema = z.object({\n  teamMembers: z.array(z.string()).optional(),\n});\n\nexport type Project = z.infer<typeof ProjectSchema>;\n",
				"src/app.ts":    "import { Project } from './schema';\n\nexport function f(d: Project) {\n  return d.teamMembers;\n}\n",
			},
			want: []string{"src/schema.ts:7-7 definition of Project", "src/schema.ts:3-5 definition of ProjectSchema"},
		},
		{
			name: "a package outside the repository, by name",
			repo: fakeRepo{
				"src/project.ts": projectTS,
				"src/app.ts":     "import { Project } from 'some-package';\n\nexport function f(d: Project) {\n  return d.teamMembers;\n}\n",
			},
			want: []string{"src/project.ts:1-4 definition of Project"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo["src/app.ts"], "return")
			got := findRelated(t, tt.repo, addDiff(tt.repo, "src/app.ts", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A function passed as a value, not called, is looked up through its
// import only: a name nothing imports is searched for nowhere.
func TestRelated_TypeScriptImportedFunctionValues(t *testing.T) {
	links := "export function createLinks(ids: string[]) {\n  return ids;\n}\n"
	tests := []struct {
		name string
		app  string
		at   string // the changed line, if not the one with return
		more fakeRepo
		want []string
	}{
		{
			name: "an argument",
			app:  "import { createLinks } from './links';\n\nexport function f(xs: string[][]) {\n  return xs.map(createLinks);\n}\n",
			want: []string{"src/links.ts:1-3 definition of createLinks"},
		},
		{
			name: "array elements, const arrow functions",
			app:  "import { guardA } from './guards';\nimport { guardB } from './more/guards';\n\nexport const routes = [\n  { path: '', canActivate: [guardA, guardB] },\n];\n",
			at:   "canActivate",
			more: fakeRepo{
				"src/guards.ts":      "export const guardA = () => {\n  return true;\n};\n",
				"src/more/guards.ts": "export const guardB = async () => {\n  return false;\n};\n",
			},
			want: []string{"src/guards.ts:1-3 definition of guardA", "src/more/guards.ts:1-3 definition of guardB"},
		},
		{
			name: "an escaped binding, imported and referenced",
			app:  "import { createLinks as m\\u0061ke } from './links';\n\nexport function f(xs: string[][]) {\n  return xs.map(m\\u0061ke);\n}\n",
			want: []string{"src/links.ts:1-3 definition of createLinks"},
		},
		{
			name: "a property's value, under another name",
			app:  "import { createLinks as make } from './links';\n\nexport function f() {\n  return { transform: make };\n}\n",
			want: []string{"src/links.ts:1-3 definition of createLinks"},
		},
		{
			name: "a shorthand property",
			app:  "import { createLinks } from './links';\n\nexport function f() {\n  return { createLinks };\n}\n",
			want: []string{"src/links.ts:1-3 definition of createLinks"},
		},
		{
			name: "a shorthand property of a parameter of the name",
			app:  "import { createLinks } from './links';\n\nexport function f(createLinks: () => void) {\n  return { createLinks };\n}\n",
		},
		{
			name: "not imported: no search",
			app:  "export function f(xs: string[][]) {\n  return xs.map(createLinks);\n}\n",
		},
		{
			name: "a parameter of the name",
			app:  "import { createLinks } from './links';\n\nexport function f(xs: string[][], createLinks: (ids: string[]) => string[]) {\n  return xs.map(createLinks);\n}\n",
		},
		{
			name: "a library's",
			app:  "import { identity } from 'rxjs';\n\nexport function f(xs: string[][]) {\n  return xs.map(identity);\n}\n",
			more: fakeRepo{"src/identity.ts": "export function identity<T>(x: T) {\n  return x;\n}\n"},
		},
		{
			name: "a class, not a function",
			app:  "import { Store } from './store';\n\nexport function f() {\n  return [Store];\n}\n",
			more: fakeRepo{"src/store.ts": "export class Store {\n  n = 1;\n}\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/links.ts": links, "src/app.ts": tt.app}
			maps.Copy(repo, tt.more)
			line := lineOf(t, tt.app, cmp.Or(tt.at, "return"))
			got := findRelated(t, repo, addDiff(repo, "src/app.ts", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestTsPathsCandidates(t *testing.T) {
	c := tsPaths{base: "root", baseURL: "root", paths: map[string][]string{
		"@org/*":      {"libs/*/src/index.ts"},
		"@org/ui/*":   {"libs/ui/*/index.ts"},
		"@org/models": {"libs/models/src/index.ts"},
	}}

	assert.Equal(t, []string{"root/libs/models/src/index.ts", "root/@org/models"}, c.candidates("@org/models"))
	assert.Equal(t, []string{"root/libs/ui/button/index.ts", "root/@org/ui/button"}, c.candidates("@org/ui/button"), "the longest prefix wins")
	assert.Equal(t, []string{"root/libs/teams/src/index.ts", "root/@org/teams"}, c.candidates("@org/teams"))
	assert.Equal(t, []string{"root/rxjs"}, c.candidates("rxjs"))
}

// Between patterns with prefixes of the same length, the first one written
// wins, as in tsc, on every run: not the map's order.
func TestTsPathsCandidates_FirstWrittenWins(t *testing.T) {
	for _, tt := range []struct {
		paths string
		want  string
	}{
		{`{ "@org/*/src": ["a/*"], "@org/*": ["b/*"] }`, "root/a/x"},
		{`{ "@org/*": ["b/*"], "@org/*/src": ["a/*"] }`, "root/b/x/src"},
	} {
		repo := fakeRepo{"root/tsconfig.json": `{ "compilerOptions": { "paths": ` + tt.paths + ` } }`}
		r := &related{ctx: t.Context(), repo: repo}
		c, ok := r.loadTsconfig("root/tsconfig.json", 0)
		require.True(t, ok)
		for range 20 {
			assert.Equal(t, []string{tt.want}, c.candidates("@org/x/src"), tt.paths)
		}
	}
}

// Paths are relative to baseUrl when any config in the extends chain sets
// it, inherited or not, and otherwise to the config that declares them.
// Checked against tsc 6.0.3's --traceResolution: with the parent's baseUrl
// "./libs" and the child's paths, @m resolved to libs/models/index.ts.
func TestRelated_TsconfigPathsBase(t *testing.T) {
	tests := []struct {
		name, parent string
		want         []string
	}{
		{
			name:   "an inherited baseUrl",
			parent: `{ "compilerOptions": { "baseUrl": "./libs" } }`,
			want:   []string{"libs/models/index.ts:1-4 definition of Project"},
		},
		{
			name:   "no baseUrl",
			parent: `{ "compilerOptions": {} }`,
			want:   []string{"app/models/index.ts:1-4 definition of Project"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			main := "import { Project } from '@m';\n\nexport function f(p: Project) {\n  return p.teamMembers;\n}\n"
			repo := fakeRepo{
				"tsconfig.base.json":   tt.parent,
				"app/tsconfig.json":    `{ "extends": "../tsconfig.base.json", "compilerOptions": { "paths": { "@m": ["models/index.ts"] } } }`,
				"libs/models/index.ts": projectTS,
				"app/models/index.ts":  projectTS,
				"app/main.ts":          main,
			}
			line := lineOf(t, main, "return")
			got := findRelated(t, repo, addDiff(repo, "app/main.ts", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// wsRepo is a pnpm workspace without tsconfig paths: packages/app imports
// @org/devkit, a workspace package whose entry is a barrel. Other
// libraries declare a Project of their own, too many for a lookup by name
// to pick from, so an import Bark can't follow shows nothing.
func wsRepo(spec string) fakeRepo {
	repo := fakeRepo{
		"package.json":                   `{ "name": "root", "private": true }`,
		"pnpm-workspace.yaml":            "packages:\n  - 'packages/*' # all of them\n",
		"packages/devkit/package.json":   `{ "name": "@org/devkit", "version": "1.2.0", "exports": { ".": { "types": "./index.d.ts", "default": "./index.js" }, "./testing": "./testing.js", "./package.json": "./package.json" } }`,
		"packages/devkit/index.ts":       "export * from './src/project';\n",
		"packages/devkit/testing.ts":     "export * from './src/project';\n",
		"packages/devkit/src/project.ts": projectTS,
		"packages/app/package.json":      `{ "name": "@org/app", "dependencies": { "@org/devkit": "` + spec + `" } }`,
		"packages/app/src/main.ts":       wsMain("@org/devkit"),
	}
	for i := range 3 {
		repo[fmt.Sprintf("libs/other%d/src/project.ts", i)] = projectTS
	}
	return repo
}

// wsWith returns wsRepo(spec) with files set, as path and content pairs;
// an empty content removes the file.
func wsWith(spec string, files ...string) fakeRepo {
	repo := wsRepo(spec)
	for i := 0; i+1 < len(files); i += 2 {
		if files[i+1] == "" {
			delete(repo, files[i])
		} else {
			repo[files[i]] = files[i+1]
		}
	}
	return repo
}

func wsMain(source string) string {
	return "import { Project } from '" + source + "';\n\nexport function f(p: Project) {\n  return p.teamMembers;\n}\n"
}

// A bare import reaches a workspace package only if the nearest
// package.json that declares it links it there, or none declares it and
// one member of the workspace has its name; anything else may be a
// published version, so it stays unknown.
func TestRelated_TypeScriptWorkspacePackages(t *testing.T) {
	devkit := []string{"packages/devkit/src/project.ts:1-4 definition of Project"}
	tests := []struct {
		name string
		repo fakeRepo
		file string // the importer, if not packages/app/src/main.ts
		want []string
	}{
		{name: "workspace:", repo: wsRepo("workspace:*"), want: devkit},
		{name: "*", repo: wsRepo("*"), want: devkit},
		{name: "the package's own version", repo: wsRepo("1.2.0"), want: devkit},
		{name: "link: to its directory", repo: wsRepo("link:../devkit"), want: devkit},
		{name: "file: to its directory", repo: wsRepo("file:../devkit"), want: devkit},
		{name: "a pinned version", repo: wsRepo("^20.0.0")},
		{name: "link: elsewhere", repo: wsRepo("link:../vendored-devkit")},
		{
			name: "declared further up",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/app/package.json"] = `{ "name": "@org/app" }`
				r["package.json"] = `{ "name": "root", "devDependencies": { "@org/devkit": "workspace:*" } }`
				return r
			}(),
			want: devkit,
		},
		{
			name: "the nearest declaration pins it",
			repo: func() fakeRepo {
				r := wsRepo("20.0.0")
				r["package.json"] = `{ "name": "root", "devDependencies": { "@org/devkit": "workspace:*" } }`
				return r
			}(),
		},
		{
			name: "undeclared",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`),
			want: devkit,
		},
		{
			name: "undeclared, two members of that name",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"packages/devkit-old/package.json", `{ "name": "@org/devkit" }`,
				"packages/devkit-old/index.ts", projectTS),
		},
		{
			name: "undeclared, another package of that name outside the workspace",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"examples/devkit/package.json", `{ "name": "@org/devkit" }`,
				"examples/devkit/index.ts", projectTS),
			want: devkit,
		},
		{
			name: "undeclared, no workspace",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"pnpm-workspace.yaml", ""),
		},
		{
			name: "undeclared, an importer outside the workspace",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"pnpm-workspace.yaml", "packages:\n  - packages/devkit\n"),
		},
		{
			name: "undeclared, a marker package.json inside the importer",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"packages/app/src/package.json", `{ "type": "module" }`),
			want: devkit,
		},
		{
			name: "undeclared, a bare package.json at the workspace's root",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"package.json", `{ "private": true }`,
				"main.ts", wsMain("@org/devkit")),
			file: "main.ts",
			want: devkit,
		},
		{
			name: "undeclared, a marker inside an importer outside the workspace",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"examples/demo/package.json", `{ "name": "demo" }`,
				"examples/demo/src/package.json", `{ "type": "module" }`,
				"examples/demo/src/main.ts", wsMain("@org/devkit")),
			file: "examples/demo/src/main.ts",
		},
		{
			name: "undeclared, a nameless importer outside the workspace",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"examples/demo/package.json", `{ "dependencies": { "chalk": "^4.1.0" } }`,
				"examples/demo/main.ts", wsMain("@org/devkit")),
			file: "examples/demo/main.ts",
		},
		{
			name: "undeclared, a package.json Bark can't read",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"package.json", `{ "name": `),
		},
		{
			name: "undeclared, a package importing its own name",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/devkit" }`,
				"packages/app/index.ts", "export * from '../devkit/src/project';\n",
				"packages/devkit/package.json", ""),
		},
		{
			// Node's own module wins over an installed package.
			name: "undeclared, a member named like a Node builtin",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"packages/devkit/package.json", `{ "name": "events" }`,
				"packages/app/src/main.ts", wsMain("events")),
		},
		{
			// Node has no events/testing of its own.
			name: "undeclared, a subpath of a member named like a Node builtin",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app" }`,
				"packages/devkit/package.json", `{ "name": "events" }`,
				"packages/app/src/main.ts", wsMain("events/testing")),
			want: devkit,
		},
		{
			name: "declared, a member named like a Node builtin",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app", "dependencies": { "events": "workspace:*" } }`,
				"packages/devkit/package.json", `{ "name": "events" }`,
				"packages/app/src/main.ts", wsMain("events")),
		},
		{
			// As tsc with Node's types: its module wins over paths.
			name: "a Node builtin that tsconfig paths maps",
			repo: wsWith("",
				"tsconfig.json", `{ "compilerOptions": { "paths": { "events": ["./packages/devkit/index.ts"] } } }`,
				"packages/app/src/main.ts", wsMain("events")),
		},
		{
			name: "a directory under baseUrl named like a Node builtin",
			repo: wsWith("",
				"tsconfig.json", `{ "compilerOptions": { "baseUrl": "." } }`,
				"events/index.ts", projectTS,
				"packages/app/src/main.ts", wsMain("events")),
		},
		{
			name: "a subpath in exports",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/app/src/main.ts"] = wsMain("@org/devkit/testing")
				return r
			}(),
			want: devkit,
		},
		{
			name: "a subpath not in exports",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/app/src/main.ts"] = wsMain("@org/devkit/src/project")
				return r
			}(),
		},
		{
			name: "no exports: types mapped back to the source",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit/package.json"] = `{ "name": "@org/devkit", "types": "index.d.ts", "main": "index.js" }`
				return r
			}(),
			want: devkit,
		},
		{
			name: "no exports: main mapped back to the source",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit/package.json"] = `{ "name": "@org/devkit", "main": "./index.js" }`
				return r
			}(),
			want: devkit,
		},
		{
			name: "no exports: main in build output",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit/package.json"] = `{ "name": "@org/devkit", "main": "./dist/index.js" }`
				return r
			}(),
		},
		{
			name: "no entry: its index",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit/package.json"] = `{ "name": "@org/devkit" }`
				return r
			}(),
			want: devkit,
		},
		{
			name: "an entry in build output",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit/package.json"] = `{ "name": "@org/devkit", "exports": { ".": "./dist/index.js" } }`
				return r
			}(),
		},
		{
			name: "two packages of that name",
			repo: func() fakeRepo {
				r := wsRepo("workspace:*")
				r["packages/devkit-old/package.json"] = `{ "name": "@org/devkit" }`
				r["packages/devkit-old/index.ts"] = projectTS
				return r
			}(),
		},
		{
			name: "two packages of that name, one linked by path",
			repo: wsWith("link:../devkit", "packages/devkit-old/package.json", `{ "name": "@org/devkit" }`, "packages/devkit-old/index.ts", projectTS),
			want: devkit,
		},
		{
			name: "npm workspaces",
			repo: wsWith("*", "pnpm-workspace.yaml", "", "package.json", `{ "name": "root", "workspaces": { "packages": ["packages/**"] } }`),
			want: devkit,
		},
		{
			name: "no workspace",
			repo: wsWith("workspace:*", "pnpm-workspace.yaml", ""),
		},
		{
			name: "no workspace, linked by path",
			repo: wsWith("link:../devkit", "pnpm-workspace.yaml", ""),
			want: devkit,
		},
		{
			// examples/ and fixtures/ have package.json files of their own.
			name: "a package outside the workspace",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages:\n  - packages/app\n"),
		},
		{
			name: "a package the workspace excludes",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages:\n  - \"packages/*\"\n  - '!packages/devkit'\n"),
		},
		{
			name: "an importer outside the workspace",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages:\n  - packages/devkit\n"),
		},
		{
			name: "a workspace config Bark can't read",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages: [packages/*\n"),
		},
		{
			name: "a flow list of packages",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages: ['packages/*']\n"),
			want: devkit,
		},
		{
			name: "a list at the key's indentation",
			repo: wsWith("*", "pnpm-workspace.yaml", "catalog:\n  chalk: ^4.1.0\npackages:\n- packages/*\n"),
			want: devkit,
		},
		{
			// pnpm: without packages, the workspace is the root package alone.
			name: "a workspace config without packages",
			repo: wsWith("*", "pnpm-workspace.yaml", "catalog:\n  chalk: ^4.1.0\n"),
		},
		{
			name: "brace alternatives",
			repo: wsWith("*", "pnpm-workspace.yaml", "packages:\n  - '{apps,packages}/*'\n"),
			want: devkit,
		},
		{
			name: "workspace: and a path",
			repo: wsRepo("workspace:../devkit"),
			want: devkit,
		},
		{
			name: "workspace: and a path outside the workspace",
			repo: wsWith("workspace:../devkit", "pnpm-workspace.yaml", "packages:\n  - packages/app\n"),
		},
		{
			name: "an ES module importing a require-only package",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "require": "./index.ts" } } }`,
				"packages/app/src/main.mts", wsMain("@org/devkit")),
			file: "packages/app/src/main.mts",
		},
		{
			name: "no exports: main names a directory",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "lib/" }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/lib/index.ts", "export * from '../src/project';\n"),
			want: devkit,
		},
		{
			name: "no exports: main is the package's directory",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "./" }`,
				"packages/devkit.ts", projectTS),
			want: devkit,
		},
		{
			name: "no exports: main names a directory next to a file",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "lib/" }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/lib.ts", projectTS,
				"packages/devkit/lib/index.ts", "export * from '../src/project';\n"),
			want: devkit,
		},
		{
			// tsc 6.0.3 takes packages/devkit.ts, outside the package.
			name: "no exports: main is the package's directory, without a slash",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "." }`,
				"packages/devkit.ts", projectTS),
		},
		{
			name: "no exports: main is the package's directory, without a slash or a file next to it",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "." }`),
			want: devkit,
		},
		{
			// tsc 6.0.3 drops the dot and takes lib.ts, as Node takes lib.js.
			name: "no exports: main names a directory with a dot segment",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "lib/." }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/lib.ts", "export * from './src/project';\n",
				"packages/devkit/lib/index.ts", ""),
			want: devkit,
		},
		{
			name: "no exports: main outside the package",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "main": "../other/index.ts" }`,
				"packages/devkit/index.ts", "",
				"packages/other/index.ts", projectTS),
		},
		{
			name: "types next to a .tsx source",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "types": "index.d.ts" }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/index.tsx", "export * from './src/project';\n"),
			want: devkit,
		},
		{
			name: "a .mjs entry with only its declaration",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": "./index.mjs" }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/index.d.mts", "export * from './src/project';\n"),
			want: devkit,
		},
		{
			name: "a pnpm alias",
			repo: wsWith("",
				"packages/app/package.json", `{ "name": "@org/app", "dependencies": { "kit": "workspace:@org/devkit@*" } }`,
				"packages/app/src/main.ts", wsMain("kit"),
				"packages/kit/package.json", `{ "name": "kit" }`,
				"packages/kit/index.ts", projectTS),
			want: devkit,
		},
		{
			name: "optionalDependencies override dependencies",
			repo: wsWith("*", "packages/app/package.json", `{ "name": "@org/app", "dependencies": { "@org/devkit": "*" }, "optionalDependencies": { "@org/devkit": "20.0.0" } }`),
		},
		{
			name: "a types entry not built: the next condition",
			repo: wsWith("workspace:*", "packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "types": "./dist/index.d.ts", "default": "./index.ts" } } }`),
			want: devkit,
		},
		{
			name: "conditions in the manifest's order",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "default": "./index.ts", "import": "./esm.ts" } } }`,
				"packages/devkit/esm.ts", projectTS),
			want: devkit,
		},
		{
			name: "import and require differ",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "import": "./index.ts", "require": "./cjs.ts" } } }`,
				"packages/devkit/cjs.ts", projectTS),
		},
		{
			name: "an entry outside the package",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": "../other/index.ts" } }`,
				"packages/other/index.ts", projectTS),
		},
		{
			name: "a .d.mts entry",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "types": "./index.d.mts" } } }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/index.mts", "export * from './src/project';\n"),
			want: devkit,
		},
		{
			name: "a .mjs entry",
			repo: wsWith("workspace:*",
				"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": "./index.mjs" }`,
				"packages/devkit/index.ts", "",
				"packages/devkit/index.mts", "export * from './src/project';\n"),
			want: devkit,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := cmp.Or(tt.file, "packages/app/src/main.ts")
			line := lineOf(t, tt.repo[file], "return")
			got := findRelated(t, tt.repo, addDiff(tt.repo, file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A file that exists but can't be read or parsed may change what an import means, so
// Bark doesn't resolve the import, or take it for a registry package, as if
// the file were missing.
func TestRelated_TypeScriptUnreadableWorkspaceFiles(t *testing.T) {
	const app = `{ "name": "@org/app" }`

	// packages/emails calls paint from chalk, which lib/paint.ts declares
	// too. Unless chalk is known to be the registry's, the call is a caller.
	chalk := func(emails, web string) fakeRepo {
		return fakeRepo{
			"package.json":                 `{ "private": true, "workspaces": ["packages/*"] }`,
			"packages/emails/package.json": emails,
			"packages/web/package.json":    web,
			"packages/api/package.json":    `{ "name": "api", "dependencies": { "chalk": "^5.0.0" } }`,
			"lib/paint.ts":                 "export const paint = (x: number) => {\n  return x;\n};\n",
			"packages/emails/mail.ts":      "import { paint } from 'chalk';\n\nexport function mail() {\n  return paint(1);\n}\n",
		}
	}

	tests := []struct {
		name string
		repo fakeRepo
		fail string // the file whose read fails, if any
		file string
		want []string
	}{
		{
			name: "the importer's package.json",
			repo: wsRepo("^20.0.0"),
			fail: "packages/app/package.json",
			file: "packages/app/src/main.ts",
		},
		{
			name: "another member of that name",
			repo: wsWith("",
				"packages/app/package.json", app,
				"packages/devkit-old/package.json", `{ "name": "@org/devkit" }`),
			fail: "packages/devkit-old/package.json",
			file: "packages/app/src/main.ts",
		},
		{
			name: "a nearer workspace's config",
			repo: wsWith("",
				"pnpm-workspace.yaml", "packages:\n  - 'packages/*'\n  - 'sub/packages/*'\n",
				"sub/pnpm-workspace.yaml", "packages:\n  - 'packages/*'\n",
				"sub/packages/app/package.json", app,
				"sub/packages/app/src/main.ts", wsMain("@org/devkit")),
			fail: "sub/pnpm-workspace.yaml",
			file: "sub/packages/app/src/main.ts",
		},
		{
			name: "the importer's package.json, which doesn't parse",
			repo: chalk(`{ "name": `, `{ "name": "web" }`),
			file: "lib/paint.ts",
			want: []string{"packages/emails/mail.ts:3-5 mail calls paint"},
		},
		{
			name: "another member's package.json, declaring a directory",
			repo: chalk(`{ "name": "emails" }`, `{ "name": "web", "dependencies": { "chalk": "file:../../vendor/chalk" } }`),
			fail: "packages/web/package.json",
			file: "lib/paint.ts",
			want: []string{"packages/emails/mail.ts:3-5 mail calls paint"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := errOnPathRepo{
				fakeRepo: tt.repo,
				failPath: tt.fail,
				failErr:  errors.New("HTTP 403: rate limit exceeded"),
			}

			line := lineOf(t, tt.repo[tt.file], "return")
			got := Related(t.Context(), addDiff(tt.repo, tt.file, line, line), repo, RelatedOptions{MaxLines: 1000})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// The workspace's setup is read once for a directory's imports, and not at
// all for a package the repository doesn't have.
func TestUndeclaredMember_WorkspaceReads(t *testing.T) {
	repo := &countingRepo{fakeRepo: wsWith("",
		"packages/app/package.json", `{ "name": "@org/app" }`,
		"packages/other/package.json", `{ "name": "@org/other" }`)}
	r := newRelated(t.Context(), "", repo)

	assert.Empty(t, r.undeclaredMember("packages/app/src", "chalk"))
	assert.Zero(t, repo.reads["pnpm-workspace.yaml"])

	assert.Equal(t, "packages/devkit", r.undeclaredMember("packages/app/src", "@org/devkit"))
	assert.Equal(t, "packages/other", r.undeclaredMember("packages/app/src", "@org/other"))
	assert.Equal(t, 1, repo.reads["pnpm-workspace.yaml"])
}

// A builtin is a package from outside the repository even when a workspace
// member has its name; a subpath Node doesn't have is that member's.
func TestTsPackageImport_NodeBuiltins(t *testing.T) {
	repo := fakeRepo{
		"package.json":                 `{ "private": true, "workspaces": ["packages/*"], "dependencies": { "assert": "^2.0.0" } }`,
		"packages/events/package.json": `{ "name": "events" }`,
		"packages/events/index.ts":     projectTS,
	}
	r := newRelated(t.Context(), "", repo)

	for source, want := range map[string]bool{
		"events":              true,
		"events/missing":      false, // the member's, a file Bark can't find
		"assert/build/assert": true,  // from the registry
		"util/other":          false, // no package.json declares util
	} {
		assert.Equal(t, want, r.tsPackageImport("main.ts", source), source)
	}
}

// An import of a member no package.json declares shows that member's type,
// not another package's copy of it.
func TestRelated_TypeScriptUndeclaredMemberCopy(t *testing.T) {
	hours := "export type WorkingHours = {\n  days: number[];\n  startTime: number;\n};\n"
	repo := fakeRepo{
		"package.json":                   `{ "private": true, "workspaces": ["apps/*", "packages/*"] }`,
		"packages/types/package.json":    `{ "name": "@acme/types" }`,
		"packages/types/schedule.d.ts":   hours,
		"apps/web/package.json":          `{ "name": "@acme/web" }`,
		"apps/web/lib/types/schedule.ts": hours,
		"packages/api/package.json":      `{ "name": "@acme/api" }`,
		"packages/api/slots.ts":          "import type { WorkingHours } from '@acme/types/schedule';\n\nexport function slots(h: WorkingHours) {\n  return h.days;\n}\n",
	}

	got := findRelated(t, repo, addDiff(repo, "packages/api/slots.ts", 4, 4), RelatedOptions{})
	assert.Equal(t, []string{"packages/types/schedule.d.ts:1-4 definition of WorkingHours"}, labels(got))
}

// An ES module (.mts) and a CommonJS one (.cts) in the same directory
// import the same package, whose exports differ by module kind.
func TestRelated_TypeScriptWorkspaceModuleKinds(t *testing.T) {
	repo := wsWith("workspace:*",
		"packages/devkit/package.json", `{ "name": "@org/devkit", "exports": { ".": { "import": "./esm.ts", "require": "./index.ts" } } }`,
		"packages/devkit/esm.ts", projectTS,
		"packages/app/src/main.ts", "",
		"packages/app/src/a.mts", wsMain("@org/devkit"),
		"packages/app/src/b.cts", wsMain("@org/devkit"))
	line := lineOf(t, repo["packages/app/src/a.mts"], "return")

	got := findRelated(t, repo, addDiff(repo, "packages/app/src/a.mts", line, line)+addDiff(repo, "packages/app/src/b.cts", line, line), RelatedOptions{})

	assert.ElementsMatch(t, []string{"packages/devkit/esm.ts:1-4 definition of Project", "packages/devkit/src/project.ts:1-4 definition of Project"}, labels(got))
}

// export * fans out: a barrel of barrels visits many files before it finds
// a name, though no chain is long. Only a cycle stops the lookup.
func TestRelated_TypeScriptWideBarrels(t *testing.T) {
	repo := fakeRepo{
		"src/app.ts":           "import { Project } from './lib';\n\nexport function f(p: Project) {\n  return p.teamMembers;\n}\n",
		"src/lib/z/project.ts": projectTS,
	}
	var index strings.Builder
	for i := range 30 {
		fmt.Fprintf(&index, "export * from './m%02d';\n", i)
		// Each module re-exports the index back: a cycle.
		repo[fmt.Sprintf("src/lib/m%02d.ts", i)] = fmt.Sprintf("export * from './index';\nexport interface M%d {\n  a: number;\n}\n", i)
	}
	index.WriteString("export * from './z/project';\n")
	repo["src/lib/index.ts"] = index.String()
	for i := range 3 {
		repo[fmt.Sprintf("libs/other%d/src/project.ts", i)] = projectTS
	}

	line := lineOf(t, repo["src/app.ts"], "return")
	got := findRelated(t, repo, addDiff(repo, "src/app.ts", line, line), RelatedOptions{})

	assert.Equal(t, []string{"src/lib/z/project.ts:1-4 definition of Project"}, labels(got))
}

func TestPackageTarget(t *testing.T) {
	for target, want := range map[string]string{
		"./index.ts":            "pkg/index.ts",
		"./src/../index.ts":     "",
		"../other/index.ts":     "",
		"index.ts":              "",
		"./node_modules/x/a.ts": "",
		"./a//b.ts":             "",
		"./src/./a.ts":          "",
	} {
		assert.Equal(t, want, packageTarget("pkg", target), target)
	}
}

func TestWorkspaceGlob(t *testing.T) {
	for _, tt := range []struct {
		glob, dir string
		want      bool
		unknown   bool // the glob can't be matched against dir
	}{
		{glob: "packages/*", dir: "packages/a", want: true},
		{glob: "packages/*", dir: "packages/a/b"},
		{glob: "packages/**", dir: "packages/a/b", want: true},
		{glob: "libs/**/*", dir: "libs/a", want: true},
		{glob: "libs/**/*", dir: "libs/a/b/c", want: true},
		{glob: "libs/**/*", dir: "libs"},
		{glob: "./apps/*", dir: "apps/web", want: true},
		{glob: "apps/*/", dir: "apps/web", want: true},
		{glob: "e2e", dir: "e2e", want: true},
		{glob: "{apps,packages}/*", dir: "packages/a", want: true},
		{glob: "{apps,packages}/*", dir: "libs/a"},
		{glob: "libs/{a,b{1,2}}", dir: "libs/b2", want: true},
		{glob: `packages/\{a,b\}`, dir: "packages/{a,b}", want: true}, // escaped: literal
		{glob: `packages/\{a,b\}`, dir: "packages/a"},
		{glob: "p/[{]x,y}", dir: "p/{x,y}", want: true}, // in a character class: literal
		// An unclosed { is literal to some matchers, expands what it holds
		// in others: Bark can't tell.
		{glob: "p/{x{a,b}", dir: "p/{x{a,b}", unknown: true},
		{glob: "p/{x{a,b}", dir: "p/{xa", unknown: true},
		{glob: "p/{a,b", dir: "p/{a,b", unknown: true},
		{glob: "{a,b}/{x", dir: "a/{x", unknown: true},
		{glob: "p/a}", dir: "p/a}", want: true},                           // a } alone is literal
		{glob: "packages/{devkit}", dir: "packages/{devkit}", want: true}, // no alternatives: literal
		{glob: "packages/{devkit}", dir: "packages/devkit"},
		{glob: "p/{{a,b}}", dir: "p/{b}", want: true},
		{glob: `packages\/devkit`, dir: "packages/devkit", want: true}, // an escaped separator
		{glob: "packages/[", dir: "packages/a", unknown: true},
		{glob: "packages/missing/[", dir: "packages/a", unknown: true}, // malformed past a mismatch
		{glob: `packages\/devkit\/`, dir: "packages/devkit", want: true},
		{glob: `.\/packages/*`, dir: "packages/devkit", want: true},
		// Past maxGlobSteps the glob can't be matched: the last of 4,096
		// alternatives is never tried, nor the first of 2,000 groups.
		{glob: strings.Repeat("{a,b}", 12), dir: strings.Repeat("a", 12), want: true},
		{glob: strings.Repeat("{a,b}", 12), dir: strings.Repeat("b", 12), unknown: true},
		{glob: strings.Repeat("{a,b}", 2000), dir: strings.Repeat("a", 2000), unknown: true},
	} {
		got, ok := workspaceGlob(tt.glob, tt.dir)
		assert.Equal(t, tt.want, got, tt.glob+" "+tt.dir)
		assert.Equal(t, !tt.unknown, ok, tt.glob+" "+tt.dir)
	}
}

func TestWorkspaceGlob_NestedLiteralBraces(t *testing.T) {
	// Comma-less groups are literal, found in one pass (see
	// BenchmarkWorkspaceGlob_NestedLiteralBraces).
	glob := strings.Repeat("{", 50000) + "x" + strings.Repeat("}", 50000)
	match, ok := workspaceGlob(glob, "x")
	assert.False(t, match)
	assert.True(t, ok)
}

func BenchmarkWorkspaceGlob_NestedLiteralBraces(b *testing.B) {
	for _, depth := range []int{1000, 10000, 50000} {
		glob := strings.Repeat("{", depth) + "x" + strings.Repeat("}", depth)
		b.Run(fmt.Sprint(depth), func(b *testing.B) {
			for b.Loop() {
				workspaceGlob(glob, "x")
			}
		})
	}
}

func TestWorkspaceMember(t *testing.T) {
	globs := func(neg string) []string { return []string{"packages/*", "!" + neg} }
	assert.True(t, workspaceMember(".", globs("packages/b"), "packages/a"))
	assert.False(t, workspaceMember(".", globs("packages/a"), "packages/a"))
	assert.False(t, workspaceMember(".", globs("packages/["), "packages/a"), "an exclusion that can't be matched")
	assert.False(t, workspaceMember(".", globs("packages/missing/["), "packages/a"), "malformed past a mismatch")
	assert.False(t, workspaceMember(".", globs("packages/"+strings.Repeat("{x,y}", 12)), "packages/a"),
		"an exclusion past maxGlobSteps")
}

func TestPnpmWorkspacePackages(t *testing.T) {
	globs, ok := pnpmWorkspacePackages([]byte("# comment\npackages:\n  - 'packages/*'\n  - \"e2e/*\" # e2e\n  - tools\n\ncatalog:\n  chalk: '^4.1.0'\n"))
	assert.True(t, ok)
	assert.Equal(t, []string{"packages/*", "e2e/*", "tools"}, globs)

	globs, ok = pnpmWorkspacePackages([]byte("packages: [a, b]\n"))
	assert.True(t, ok, "a flow list")
	assert.Equal(t, []string{"a", "b"}, globs)

	globs, ok = pnpmWorkspacePackages([]byte("catalog:\n  a: '1'\n"))
	assert.True(t, ok, "no packages: the root alone")
	assert.Empty(t, globs)

	_, ok = pnpmWorkspacePackages([]byte("packages: [a\n"))
	assert.False(t, ok, "not YAML")
	_, ok = pnpmWorkspacePackages([]byte("packages:\n  a: b\n"))
	assert.False(t, ok, "not a list")
}

// A TypeScript name written with escapes (R\u0065dis) is the name it
// spells: an import, a declaration and a reference match whichever way
// each is written. An escape that spells a keyword, or no name, isn't
// decoded: the name stays unknown.
func TestRelated_TypeScriptEscapedNames(t *testing.T) {
	redis := "export default class Redis {\n  get() {\n    return 1;\n  }\n}\n"
	otherRedis := "export class Redis {\n  get() {\n    return 2;\n  }\n}\n"
	tests := []struct {
		name         string
		repo         fakeRepo
		path, at     string
		want, reject []string
	}{
		{
			name: "an escaped default import passed as a value",
			repo: fakeRepo{
				"src/links.ts": "export default function links() {\n  return 1;\n}\n",
				"src/use.ts":   "import l\\u006finks from './links';\n\nexport function f(xs: number[]) {\n  return xs.map(l\\u006finks);\n}\n"},
			path: "src/use.ts", at: "xs.map",
			want: []string{"src/links.ts:1-3 definition of links"},
		},
		{
			name: "an escaped import, referenced as spelled plainly",
			repo: fakeRepo{"src/redis.ts": redis, "src/other.ts": otherRedis,
				"src/use.ts": "import R\\u0065dis from './redis';\n\nexport function f() {\n  return new Redis();\n}\n"},
			path: "src/use.ts", at: "new Redis",
			want: []string{"src/redis.ts:1-5 definition of Redis"}, reject: []string{"src/other.ts"},
		},
		{
			name: "a plain import, referenced escaped",
			repo: fakeRepo{"src/redis.ts": redis, "src/other.ts": otherRedis,
				"src/use.ts": "import Redis from './redis';\n\nexport function f() {\n  return new R\\u{65}dis();\n}\n"},
			path: "src/use.ts", at: "new R",
			want: []string{"src/redis.ts:1-5 definition of Redis"}, reject: []string{"src/other.ts"},
		},
		{
			name: "an escaped declaration's caller",
			repo: fakeRepo{
				"src/a.ts":   "export function caf\\u00e9() {\n  return 1;\n}\n",
				"src/use.ts": "import { café } from './a';\n\nexport function f() {\n  return café();\n}\n"},
			path: "src/a.ts", at: "return 1",
			want: []string{"src/use.ts:3-5 f calls café"},
		},
		{
			name: "an escaped method name on a typed receiver",
			repo: fakeRepo{"src/redis.ts": redis, "src/other.ts": otherRedis,
				"src/use.ts": "import Redis from './redis';\n\nexport function f(r: Redis) {\n  return r.g\\u0065t();\n}\n"},
			path: "src/use.ts", at: "return r.",
			want: []string{"src/redis.ts:2-4 definition of get"}, reject: []string{"src/other.ts"},
		},
		{
			name: "an escaped contextual keyword called as a name",
			repo: fakeRepo{
				"src/a.ts":   "export function async() {\n  return 1;\n}\n",
				"src/use.ts": "import { async } from './a';\n\nexport function f() {\n  return \\u0061sync();\n}\n"},
			path: "src/use.ts", at: "return",
			want: []string{"src/a.ts:1-3 definition of async"},
		},
		{
			name: "an escaped method named like a keyword",
			repo: fakeRepo{
				"src/c.ts":   "export class Cache {\n  d\\u0065fault() {\n    return 1;\n  }\n}\n",
				"src/use.ts": "import { Cache } from './c';\n\nexport function f(c: Cache) {\n  return c.default();\n}\n"},
			path: "src/c.ts", at: "return 1",
			want: []string{"src/use.ts:3-5 f calls default"},
		},
		{
			name: "callers that spell the name only escaped",
			repo: fakeRepo{
				"src/a.ts":       "export function refresh() {\n  return 1;\n}\n",
				"src/plain.ts":   "import { refresh } from './a';\n\nexport function viaPlain() {\n  return refresh();\n}\n",
				"src/escaped.ts": "import { re\\u0066resh } from './a';\n\nexport function viaEscaped() {\n  return re\\u0066resh();\n}\n",
				"src/strings.ts": "export function other() {\n  return 're\\u0066resh()';\n}\n"},
			path: "src/a.ts", at: "return 1",
			want:   []string{"src/plain.ts:3-5 viaPlain calls refresh", "src/escaped.ts:3-5 viaEscaped calls refresh"},
			reject: []string{"other calls"},
		},
		{
			name: "a caller that spells the name only escaped, alone",
			repo: fakeRepo{
				"src/a.ts":       "export function refresh() {\n  return 1;\n}\n",
				"src/escaped.ts": "import { re\\u{66}resh } from './a';\n\nexport function viaEscaped() {\n  return re\\u{66}resh();\n}\n"},
			path: "src/a.ts", at: "return 1",
			want: []string{"src/escaped.ts:3-5 viaEscaped calls refresh"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := lineOf(t, tt.repo[tt.path], tt.at)
			got := strings.Join(labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.path, n, n), RelatedOptions{})), "\n")
			for _, w := range tt.want {
				assert.Contains(t, got, w)
			}
			for _, r := range tt.reject {
				assert.NotContains(t, got, r)
			}
		})
	}
}

// A module path is its literal's value: only the literal's own quotes are
// cut, and its escapes are decoded. One that doesn't decode names no module,
// even with a tsconfig wildcard.
func TestRelated_TypeScriptModulePaths(t *testing.T) {
	const (
		helper   = "export function helper() {\n  return 1;\n}\n"
		def      = "src/util.ts:1-3 definition of helper"
		call     = "\n\nexport function run() {\n  return helper();\n}\n"
		loadCall = "\n\nexport function run() {\n  return u.helper();\n}\n"
		decoy    = "export function helper() {\n  return 2;\n}\n"
	)

	tests := []struct {
		name  string
		app   string
		files fakeRepo
		want  []string
	}{
		{
			name: "an escape in an import",
			app:  `import { helper } from './\u0075til';` + call,
			want: []string{def},
		},
		{
			name:  "an escape in a re-export",
			app:   `import { helper } from './barrel';` + call,
			files: fakeRepo{"src/barrel.ts": `export { helper } from './\x75til';` + "\n"},
			want:  []string{def},
		},
		{
			name:  "an escape in export *",
			app:   `import { helper } from './barrel';` + call,
			files: fakeRepo{"src/barrel.ts": `export * from './\u{75}til';` + "\n"},
			want:  []string{def},
		},
		{
			name: "an escape in require",
			app:  `const u = require('./\u0075til');` + loadCall,
			want: []string{def},
		},
		{
			name: "an escape in import = require",
			app:  `import u = require('./\u0075til');` + loadCall,
			want: []string{def},
		},
		{
			name: "an escape in import()",
			app:  "export async function run() {\n  const u = await import('./\\u0075til');\n  return u.helper();\n}\n",
			want: []string{def},
		},
		{
			name:  "another kind of quote that ends the path",
			app:   `import { helper } from "./it'";` + call,
			files: fakeRepo{"src/it'.ts": helper, "src/it.ts": decoy},
			want:  []string{"src/it'.ts:1-3 definition of helper"},
		},
		{
			name:  "an escaped quote that ends the path",
			app:   `import { helper } from './it\'';` + call,
			files: fakeRepo{"src/it'.ts": helper, "src/it.ts": decoy},
			want:  []string{"src/it'.ts:1-3 definition of helper"},
		},
		{
			// Looked up by name, as an import of a missing file is, not taken
			// for the file the wildcard names.
			name:  "an import that doesn't decode, with a wildcard path",
			app:   `import * as u from '\1';` + loadCall,
			files: fakeRepo{"tsconfig.json": `{"compilerOptions": {"paths": {"*": ["src/util.ts"]}}}`},
			want:  []string{"src/decoy.ts:1-3 definition of helper", def},
		},
		{
			name: "a require that doesn't decode",
			app:  `const u = require('./\1');` + loadCall,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The decoy: a path that isn't followed can't pass for one that
			// is by the lookup by name finding the only helper.
			repo := fakeRepo{"src/util.ts": helper, "src/decoy.ts": decoy, "src/app.ts": tt.app}
			maps.Copy(repo, tt.files)
			line := lineOf(t, tt.app, "helper()")

			got := findRelated(t, repo, addDiff(repo, "src/app.ts", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestDecodeTSNames(t *testing.T) {
	tests := []struct {
		name, src, want string
	}{
		{name: "no escapes", src: "const a = 'x\\u0041';\n"},
		{
			name: "names decoded; strings, templates, regexes and comments kept",
			src:  "// R\\u0065dis\nconst R\\u0065dis = 'R\\u0065dis' + `R\\u0065dis` + /R\\u0065dis/.source;\nR\\u{65}dis.g\\u0065t();\n",
			want: "// R\\u0065dis\nconst Redis = 'R\\u0065dis' + `R\\u0065dis` + /R\\u0065dis/.source;\nRedis.get();\n",
		},
		{
			name: "a private name and a method named like a keyword",
			src:  "class C {\n  #c\\u0061che = 1;\n  d\\u0065fault() {\n    return this.#c\\u0061che;\n  }\n}\n",
			want: "class C {\n  #cache = 1;\n  default() {\n    return this.#cache;\n  }\n}\n",
		},
		{
			name: "a contextual keyword used as a name",
			src:  "const x = \\u0061sync(1);\n",
			want: "const x = async(1);\n",
		},
		{
			name: "a keyword that would read as one stays",
			src:  "\\u0074his.load();\nconst f = \\u0061sync (x) => x;\nconst a = R\\u0065dis;\n",
			want: "\\u0074his.load();\nconst f = \\u0061sync (x) => x;\nconst a = Redis;\n",
		},
		{
			name: "a join control in a name",
			src:  "const pre\\u200ccafé = 1;\n",
			want: "const pre\u200ccafé = 1;\n",
		},
		{
			name: "a middle dot in a name",
			src:  "const caf\\u00b7e = 1;\n",
			want: "const caf·e = 1;\n",
		},
		{name: "an escape that spells no name", src: "const a\\u0020b = 1;\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := parse("a.ts", []byte(tt.src))
			require.NotNil(t, f)
			want := cmp.Or(tt.want, tt.src)
			assert.Equal(t, strings.Split(strings.TrimSuffix(want, "\n"), "\n"), f.lines)
		})
	}
}

// A piece shows the code as written, escapes and all, though Bark reads
// its names decoded.
func TestRelated_EscapedNamesShownAsWritten(t *testing.T) {
	repo := fakeRepo{
		"src/a.ts":   "export function caf\\u00e9() {\n  return 're\\u0066resh';\n}\n",
		"src/use.ts": "import { café } from './a';\n\nexport function f() {\n  return café();\n}\n",
	}
	got := findRelated(t, repo, addDiff(repo, "src/use.ts", 4, 4), RelatedOptions{})
	require.Len(t, got, 1)
	assert.Equal(t, "src/a.ts:1-3 definition of café", labels(got)[0])
	assert.Equal(t, []string{"export function caf\\u00e9() {", "  return 're\\u0066resh';", "}"}, got[0].Lines)
}
