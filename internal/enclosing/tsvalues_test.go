package enclosing

import (
	"maps"
	"testing"

	"github.com/stretchr/testify/assert"
)

// ruleIDTS declares functions and a method named like the members the tests
// call on imported values.
const ruleIDTS = `export function fromRule(source: string) {
  return source;
}

export class Unrelated {
  hasPermission(p: string) {
    return p;
  }
}
`

const sessionTS = `export class Base {
  signOut() {
    return 1;
  }
}

export class Session extends Base {
  hasPermission(p: string) {
    return p !== '';
  }

  static create() {
    return new Session();
  }
}
`

func TestRelated_TSMemberCallsOnImports(t *testing.T) {
	const (
		fromRule      = "src/groupId.ts:1-3 definition of fromRule"
		hasPermission = "src/session.ts:8-10 definition of hasPermission"
	)

	tests := []struct {
		name  string
		files map[string]string
		// imports and call are the calling file's import and the line
		// under change.
		imports, call string
		want          []string
	}{
		{
			name:    "an object's shorthand property",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{fromRule},
		},
		{
			name:    "a property naming a function, as const, aliased",
			files:   map[string]string{"src/groupId.ts": "function make(r: string) {\n  return r;\n}\nexport const groupId = { fromRule: make } as const;\n"},
			imports: "import { groupId as g } from './groupId';",
			call:    "g.fromRule('a');",
			want:    []string{"src/groupId.ts:1-3 definition of make"},
		},
		{
			name: "a shorthand property imported from another module",
			files: map[string]string{
				"src/make.ts":    "export function fromRule(r: string) {\n  return r;\n}\n",
				"src/groupId.ts": "import { fromRule } from './make';\nexport const groupId = { fromRule };\n",
			},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/make.ts:1-3 definition of fromRule"},
		},
		{
			name:    "a default export's object",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport default { fromRule };\n"},
			imports: "import groupId from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{fromRule},
		},
		{
			name:    "a default export's method",
			files:   map[string]string{"src/groupId.ts": "export default {\n  fromRule(r: string) {\n    return r;\n  },\n};\n"},
			imports: "import groupId from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/groupId.ts:2-4 definition of fromRule"},
		},
		{
			name:    "a member the object doesn't have",
			files:   map[string]string{"src/groupId.ts": "export const groupId = { other: 1 };\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
		},
		{
			name:    "a property a later spread may replace",
			files:   map[string]string{"src/groupId.ts": "import { more } from './more';\nfunction fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule, ...more };\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
		},
		{
			name:    "a property after a spread",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { ...{}, fromRule };\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{fromRule},
		},
		{
			name:    "an object variable set again",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport let groupId = { fromRule };\nexport function set(o: any) {\n  groupId = o;\n}\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
		},
		{
			name:    "a value that can't be told",
			files:   map[string]string{"src/groupId.ts": "export const groupId = window.groups || build();\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.hasPermission('a');",
		},
		{
			name:    "a namespace's value that can't be told",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib.client.hasPermission('a');",
		},
		{
			name:    "a field of a value that can't be told",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import { client } from './lib';",
			call:    "client.session.hasPermission('a');",
		},
		{
			name:    "a field of a default export that can't be told",
			files:   map[string]string{"src/lib.ts": "export default build();\n"},
			imports: "import lib from './lib';",
			call:    "lib.client.hasPermission('a');",
		},
		{
			name:    "the result of a call on a namespace's value",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib.client.open().hasPermission('a');",
		},
		{
			name:    "the result of a function imported by name",
			files:   map[string]string{"src/lib.ts": "export const connect = build();\n"},
			imports: "import { connect } from './lib';",
			call:    "connect('a').hasPermission('a');",
			want:    []string{"src/lib.ts:1-1 definition of connect"},
		},
		{
			name:    "a member a namespace doesn't export",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib.hasPermission('a');",
		},
		{
			name:    "a namespace's instance",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib.client.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a namespace's instance, awaited",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a value that may be a promise, awaited",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client: Session | Promise<Session> = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).hasPermission('a');",
		},
		{
			name:    "an instance of a class with a then, awaited",
			files:   map[string]string{"src/lib.ts": "class Query {\n  then(done: any) {\n    done([]);\n  }\n\n  hasPermission(p: string) {\n    return p;\n  }\n}\nexport const client = new Query();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).hasPermission('a');",
		},
		{
			name:    "an interface that inherits a then, awaited",
			files:   map[string]string{"src/lib.ts": "interface Thenable {\n  then(done: any): void;\n}\ninterface Builder extends Thenable {\n  limit: number;\n}\ninterface Query extends Builder {\n  hasPermission(p: string): string;\n}\nclass Impl implements Query {\n  hasPermission(p: string) {\n    return p;\n  }\n}\nexport const client: Query = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).hasPermission('a');",
		},
		{
			name:    "an instance of a class extending a package's, awaited",
			files:   map[string]string{"package.json": `{"dependencies": {"kit": "^1.0.0"}}`, "src/lib.ts": "import { Base } from 'kit';\nclass Query extends Base {\n  hasPermission(p: string) {\n    return p;\n  }\n}\nexport const client = new Query();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).hasPermission('a');",
		},
		{
			name:    "a field of an awaited instance",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nclass Root {\n  session: Session;\n}\nexport const client = new Root();\n"},
			imports: "import * as lib from './lib';",
			call:    "(await lib.client).session.hasPermission('a');",
		},
		{
			name:    "a value that can't be told, checked with satisfies",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "(lib.client satisfies Lib).hasPermission('a');",
		},
		{
			name:    "a namespace's instance, checked with satisfies",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "(lib.client satisfies Lib).hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "an element of a value that can't be told",
			files:   map[string]string{"src/lib.ts": "export const clients = build();\n"},
			imports: "import { clients } from './lib';",
			call:    "clients[0].hasPermission('a');",
		},
		{
			name:    "a cast tells the type, not the import",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "(lib as Lib).client.hasPermission('a');",
			want:    []string{"src/ruleId.ts:6-8 definition of hasPermission", hasPermission},
		},
		{
			name:    "a namespace's instance, optional",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib?.client?.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a namespace's instance, by its key",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "lib['client'].hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name: "a key that is no name, spelled like an instance in a namespace",
			files: map[string]string{
				"src/inner.ts": "import { Session } from './session';\nexport const client = new Session();\n",
				"src/lib.ts":   "export * as a from './inner';\n",
			},
			imports: "import * as lib from './lib';",
			call:    "lib['a.client'].hasPermission('a');",
		},
		{
			name:    "a namespace's instance, not null, in parentheses",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import * as lib from './lib';",
			call:    "(lib /* the */ .client!).hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "an instance, not null",
			files:   map[string]string{"src/lib.ts": "import { Session } from './session';\nexport const client = new Session();\n"},
			imports: "import { client } from './lib';",
			call:    "client!.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a field of a parameter named like the import",
			files:   map[string]string{"src/lib.ts": "export const client = build();\n"},
			imports: "import * as lib from './lib';",
			call:    "[1].forEach((lib: any) => lib.client.hasPermission('a'));",
			want:    []string{"src/ruleId.ts:6-8 definition of hasPermission", hasPermission},
		},
		{
			name:    "a field of an import that doesn't resolve",
			imports: "import * as lib from '~/lib';",
			call:    "lib.client.hasPermission('a');",
			want:    []string{"src/ruleId.ts:6-8 definition of hasPermission", hasPermission},
		},
		{
			name:    "a parameter named like the import",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\n"},
			imports: "import { groupId } from './groupId';",
			call:    "[1].forEach((groupId: any) => groupId.fromRule('a'));",
		},
		{
			name:    "an instance, exported by a list and aliased",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nlet session = new Session();\nexport { session };\nexport const set = (s: Session) => {\n  session = s;\n};\n"},
			imports: "import { session as ctx } from './ctx';",
			call:    "ctx.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "an instance's inherited method",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport const session = new Session();\n"},
			imports: "import { session } from './ctx';",
			call:    "session.signOut();",
			want:    []string{"src/session.ts:2-4 definition of signOut"},
		},
		{
			name:    "a declared variable without a value",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport let session: Session;\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a default export's instance",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport default new Session();\n"},
			imports: "import session from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "an interface reaches only the classes implementing it",
			files:   map[string]string{"src/ctx.ts": "export interface Ctx {\n  hasPermission(p: string): boolean;\n}\nclass Impl implements Ctx {\n  hasPermission(p: string) {\n    return !p;\n  }\n}\nexport const session: Ctx = new Impl();\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{"src/ctx.ts:5-7 definition of hasPermission"},
		},
		{
			name:    "an instance of a package's class",
			files:   map[string]string{"src/ctx.ts": "import { Client } from 'client';\nexport const session = new Client();\n", "package.json": `{"dependencies": {"client": "^1.0.0"}}`},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
		},
		{
			name:    "a class's static method",
			imports: "import { Session } from './session';",
			call:    "Session.create();",
			want: []string{
				"src/session.ts:7-15 definition of Session",
				"src/session.ts:12-14 definition of create",
				"src/session.ts:1-5 definition of Base",
			},
		},
		{
			name: "a namespace a barrel exports",
			files: map[string]string{
				"src/make.ts":  "export function fromRule(r: string) {\n  return r;\n}\n",
				"src/index.ts": "export * as groupId from './make';\n",
			},
			imports: "import { groupId } from './index';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/make.ts:1-3 definition of fromRule"},
		},
		{
			name: "a namespace in a namespace",
			files: map[string]string{
				"src/make.ts":  "export function fromRule(r: string) {\n  return r;\n}\n",
				"src/index.ts": "import * as groupId from './make';\nexport { groupId };\n",
			},
			imports: "import * as ids from './index';",
			call:    "ids.groupId.fromRule('a');",
			want:    []string{"src/make.ts:1-3 definition of fromRule"},
		},
		{
			name:    "a TypeScript namespace",
			files:   map[string]string{"src/groupId.ts": "export namespace groupId {\n  export function fromRule(r: string) {\n    return r;\n  }\n}\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/groupId.ts:2-4 definition of fromRule"},
		},
		{
			name:    "a declared interface, and the class its value is made of",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport interface Ctx {\n  hasPermission(p: string): boolean;\n}\nexport const session: Ctx = new Session();\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "a declared interface whose variable is set again",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport interface Ctx {\n  hasPermission(p: string): boolean;\n}\nexport let session: Ctx = new Session();\nexport const set = (c: Ctx) => {\n  session = c;\n};\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
		},
		{
			name:    "a variable without a value named like an interface",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport interface session {\n  a: string;\n}\nexport let session: Session;\n"},
			imports: "import { session as ctx } from './ctx';",
			call:    "ctx.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name:    "an ambient variable",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport declare const session: Session;\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{hasPermission},
		},
		{
			name: "a function an instance's field holds",
			files: map[string]string{
				"src/make.ts": "export function format(r: string) {\n  return r;\n}\n",
				"src/ctx.ts":  "import { format } from './make';\nclass Printer {\n  format = format;\n}\nexport const printer = new Printer();\n",
			},
			imports: "import { printer } from './ctx';",
			call:    "printer.format('a');",
			want:    []string{"src/make.ts:1-3 definition of format"},
		},
		{
			name:    "the declared result of a class's static method",
			files:   map[string]string{"src/ctx.ts": "class Conn {\n  static get(): Conn {\n    return new Conn();\n  }\n\n  hasPermission(p: string) {\n    return p;\n  }\n}\nexport const session = Conn.get();\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
			want:    []string{"src/ctx.ts:6-8 definition of hasPermission"},
		},
		{
			name:    "an instance's method, not the static one of the name",
			files:   map[string]string{"src/client.ts": "export class Client {\n  static open() {\n    return 1;\n  }\n\n  open() {\n    return 2;\n  }\n}\nexport const client = new Client();\n"},
			imports: "import { client } from './client';",
			call:    "client.open();",
			want:    []string{"src/client.ts:6-8 definition of open"},
		},
		{
			name:    "a class's static method, not its instances' of the name",
			files:   map[string]string{"src/client.ts": "export class Client {\n  static open() {\n    return 1;\n  }\n\n  open() {\n    return 2;\n  }\n}\n"},
			imports: "import { Client } from './client';",
			call:    "Client.open();",
			want:    []string{"src/client.ts:1-9 definition of Client", "src/client.ts:2-4 definition of open"},
		},
		{
			name:    "a method of an instance's field set again",
			files:   map[string]string{"src/root.ts": "class Child {\n  run() {\n    return 1;\n  }\n}\nclass Special extends Child {\n  run() {\n    return 2;\n  }\n}\nclass Root {\n  child: Child;\n}\nexport const root = new Root();\nroot.child = new Special();\n"},
			imports: "import { root } from './root';",
			call:    "root.child.run();",
		},
		{
			name:    "a method of an instance's field, another one set again",
			files:   map[string]string{"src/root.ts": "class Child {\n  run() {\n    return 1;\n  }\n}\nclass Root {\n  child: Child;\n  size: number;\n}\nexport const root = new Root();\nroot.size = 2;\n"},
			imports: "import { root } from './root';",
			call:    "root.child.run();",
			want:    []string{"src/root.ts:2-4 definition of run"},
		},
		{
			name:    "a property set again",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nfunction other(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\ngroupId.fromRule = other;\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/groupId.ts:4-6 definition of other"},
		},
		{
			name:    "a property a function sets",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\nexport function set(f: any) {\n  groupId.fromRule = f;\n}\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
		},
		{
			name:    "a property of a local of the object's name",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\nexport function set(groupId: any) {\n  groupId.fromRule = null;\n}\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
			want:    []string{fromRule},
		},
		{
			name:    "properties Object.assign may change",
			files:   map[string]string{"src/groupId.ts": "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\nObject.assign(groupId, more);\n"},
			imports: "import { groupId } from './groupId';",
			call:    "groupId.fromRule('a');",
		},
		{
			name:    "an instance's method set again",
			files:   map[string]string{"src/ctx.ts": "import { Session } from './session';\nexport const session = new Session();\nsession.hasPermission = () => true;\n"},
			imports: "import { session } from './ctx';",
			call:    "session.hasPermission('a');",
		},
		{
			name: "a namespace exported as the default",
			files: map[string]string{
				"src/make.ts":  "export function fromRule(r: string) {\n  return r;\n}\n",
				"src/index.ts": "export * as default from './make';\n",
			},
			imports: "import groupId from './index';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/make.ts:1-3 definition of fromRule"},
		},
		{
			name: "a namespace that is the default, re-exported",
			files: map[string]string{
				"src/make.ts":  "export function fromRule(r: string) {\n  return r;\n}\n",
				"src/ids.ts":   "import * as ids from './make';\nexport default ids;\n",
				"src/index.ts": "export { default } from './ids';\n",
			},
			imports: "import groupId from './index';",
			call:    "groupId.fromRule('a');",
			want:    []string{"src/make.ts:1-3 definition of fromRule"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := tt.imports + "\n\nexport function run() {\n  " + tt.call + "\n}\n"
			repo := fakeRepo{
				"src/ruleId.ts":  ruleIDTS,
				"src/session.ts": sessionTS,
				"src/app.ts":     app,
			}
			maps.Copy(repo, tt.files)

			got := findRelated(t, repo, addDiff(repo, "src/app.ts", 4, 4), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TSMemberCallsAreNotTopLevelFunctions(t *testing.T) {
	const utils = "export function waitFor(fn: () => unknown) {\n  return fn();\n}\n"

	tests := []struct {
		name, app, line string
		want            []string
	}{
		{
			name: "a value of a type not known",
			app:  "import { test } from './fixtures';\n\ntest('a', async ({ page }) => {\n  await page.getByTestId('toast').waitFor();\n});\n",
			line: "waitFor",
		},
		{
			name: "a value of an interface",
			app:  "interface Loc {\n  waitFor(): void;\n}\nexport function f(l: Loc) {\n  l.waitFor();\n}\n",
			line: "l.waitFor",
			want: []string{"e2e/login.ts:1-3 definition of Loc"},
		},
		{
			name: "a namespace import of its module",
			app:  "import * as utils from './testUtils';\n\nexport function f() {\n  utils.waitFor(g);\n}\n",
			line: "utils.waitFor",
			want: []string{"e2e/testUtils.ts:1-3 definition of waitFor"},
		},
		{
			name: "a parameter named like a namespace import of its module",
			app:  "import * as utils from './testUtils';\n\nexport function f(utils: any) {\n  utils.waitFor(g);\n}\n",
			line: "  utils.waitFor",
		},
		{
			name: "a bare call",
			app:  "import { waitFor } from './testUtils';\n\nexport function f() {\n  waitFor(g);\n}\n",
			line: "  waitFor",
			want: []string{"e2e/testUtils.ts:1-3 definition of waitFor"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"e2e/testUtils.ts": utils, "e2e/login.ts": tt.app}
			line := lineOf(t, tt.app, tt.line)

			got := findRelated(t, repo, addDiff(repo, "e2e/login.ts", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TSMemberCallsOnLoadedModules(t *testing.T) {
	// require and import() load a module: what they are assigned to is
	// followed as import * as is.
	const (
		utils  = "export function format(x: string) {\n  return x;\n}\n"
		common = "function format(x) {\n  return x;\n}\n"
		format = "src/utils.ts:1-3 definition of format"
	)

	tests := []struct {
		name      string
		path, app string
		utils     map[string]string
		want      []string
	}{
		{
			name:  "require",
			path:  "src/app.js",
			app:   "const u = require('./utils');\n\nfunction run() {\n  u.format('a');\n}\n",
			utils: map[string]string{"src/utils.js": common + "module.exports = { format };\n"},
			want:  []string{"src/utils.js:1-3 definition of format"},
		},
		{
			name:  "require, a property naming another function",
			path:  "src/app.js",
			app:   "const u = require('./utils');\n\nfunction run() {\n  u.format('a');\n}\n",
			utils: map[string]string{"src/utils.js": "function make(x) {\n  return x;\n}\n" + common + "module.exports = { format: make };\n"},
			want:  []string{"src/utils.js:1-3 definition of make"},
		},
		{
			name: "require in a function",
			path: "src/app.js",
			app:  "function run() {\n  const u = require('./utils');\n  u.format('a');\n}\n",
			want: []string{format},
		},
		{
			name: "import = require",
			path: "src/app.ts",
			app:  "import u = require('./utils');\n\nexport function run() {\n  u.format('a');\n}\n",
			want: []string{format},
		},
		{
			name: "an awaited import",
			path: "src/app.ts",
			app:  "export async function run() {\n  const u = await import('./utils');\n  u.format('a');\n}\n",
			want: []string{format},
		},
		{
			name: "an awaited import with options",
			path: "src/app.ts",
			app:  "export async function run() {\n  const u = await import('./utils', {});\n  u.format('a');\n}\n",
			want: []string{format},
		},
		{
			name: "an import's then",
			path: "src/app.ts",
			app:  "export function run() {\n  return import('./utils').then((u) => u.format('a'));\n}\n",
			want: []string{format},
		},
		{
			name: "a promise's then",
			path: "src/app.ts",
			app:  "export function run(p: any) {\n  return p.then((u) => u.format('a'));\n}\n",
		},
		{
			name: "a variable set again",
			path: "src/app.js",
			app:  "let u = require('./utils');\nu = other();\n\nfunction run() {\n  u.format('a');\n}\n",
		},
		{
			name: "a parameter named like the module",
			path: "src/app.js",
			app:  "const u = require('./utils');\n\nfunction run(u) {\n  u.format('a');\n}\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := tt.utils
			if files == nil {
				files = map[string]string{"src/utils.ts": utils}
			}

			repo := fakeRepo{tt.path: tt.app}
			maps.Copy(repo, files)
			line := lineOf(t, tt.app, "u.format")

			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_CommonJSExports(t *testing.T) {
	// What a CommonJS module exports is read once, for require, import()
	// and a default import alike. The private functions named like a
	// member, and another class's method, are never taken for it.
	const (
		fns = "function make(x) {\n  return 1;\n}\nfunction format(x) {\n  return 2;\n}\n"
		api = "class Api {\n  format() {\n    return 3;\n  }\n}\n"
	)

	const (
		makeDef   = "src/utils.js:1-3 definition of make"
		formatDef = "src/utils.js:4-6 definition of format"
		methodDef = "src/utils.js:8-10 definition of format"
	)

	tests := []struct {
		name, utils string
		want        []string
	}{
		{name: "an object", utils: fns + "module.exports = { format };\n", want: []string{formatDef}},
		{name: "an object by name", utils: fns + "const api = { format: make };\nmodule.exports = api;\n", want: []string{makeDef}},
		{name: "an instance", utils: fns + api + "module.exports = new Api();\n", want: []string{methodDef}},
		{name: "an instance by name", utils: fns + api + "const it = new Api();\nmodule.exports = it;\n", want: []string{methodDef}},
		{name: "a call's result", utils: fns + "module.exports = build();\n"},
		{name: "set twice", utils: fns + "module.exports = { format };\nmodule.exports = other;\n"},
		{name: "set in a condition", utils: fns + "if (x) {\n  module.exports = { format };\n}\n"},
		{name: "set with exports", utils: fns + "exports = module.exports = { format };\n", want: []string{formatDef}},
		{name: "set with exports, the other way round", utils: fns + "module.exports = exports = { format };\n", want: []string{formatDef}},
		{name: "exports.x once set with exports", utils: fns + "exports = module.exports = {};\nexports.format = make;\n", want: []string{makeDef}},
		{name: "exports.x once exports is module.exports again", utils: fns + "module.exports = { format };\nexports = module.exports;\nexports.format = make;\n", want: []string{makeDef}},
		{name: "exports.x once exports may be module.exports again", utils: fns + "module.exports = { format };\nexports ||= module.exports;\nexports.format = make;\n", want: []string{formatDef}},
		{name: "set to exports itself", utils: fns + "exports.format = make;\nmodule.exports = exports;\n", want: []string{makeDef}},
		{name: "set on a parameter named module", utils: fns + "module.exports = { format };\nfunction configure(module) {\n  module.exports = {};\n}\n", want: []string{formatDef}},
		{name: "set again in a function", utils: fns + "module.exports = { format };\nfunction configure() {\n  module.exports = {};\n}\n"},
		{name: "a member of an escaped name set later", utils: fns + "module.exports = { format };\nmodule.exports['fo\\u0072mat'] = make;\n"},
		{name: "a member it doesn't have", utils: "module.exports = { other: 1 };\n"},
		{name: "exports.x", utils: fns + "exports.format = make;\n", want: []string{makeDef}},
		{name: "module.exports.x", utils: fns + "module.exports = {};\nmodule.exports.format = make;\n", want: []string{makeDef}},
		{name: "exports['x']", utils: fns + "exports['format'] = make;\n", want: []string{makeDef}},
		{name: "Object.assign", utils: fns + "Object.assign(module.exports, { format: make });\n"},
		{name: "Object.defineProperty", utils: fns + "Object.defineProperty(exports, 'format', { get: () => make });\n"},
		{name: "exports.x once module.exports is replaced", utils: fns + "module.exports = { format };\nexports.format = make;\n", want: []string{formatDef}},
		{name: "a computed member set later", utils: fns + "module.exports = { format };\nmodule.exports[key] = make;\n"},
		{name: "a computed member defined later", utils: fns + "module.exports = { format };\nObject.defineProperty(module.exports, key, { value: make });\n"},
		{name: "a member a function sets", utils: fns + "function set() {\n  module.exports.format = other;\n}\nmodule.exports = { format };\n"},
		{name: "a member of a named object set later", utils: fns + "const api = { format };\nmodule.exports = api;\nmodule.exports.format = make;\n", want: []string{makeDef}},
		{name: "exports.x without x", utils: fns + "exports.make = make;\n"},
	}

	apps := []struct{ name, code string }{
		{name: "require", code: "const u = require('./utils');\n\nfunction run() {\n  u.format('a');\n}\n"},
		{name: "import()", code: "async function run() {\n  const u = await import('./utils');\n  u.format('a');\n}\n"},
		{name: "a default import", code: "import u from './utils';\n\nfunction run() {\n  u.format('a');\n}\n"},
	}

	for _, tt := range tests {
		for _, app := range apps {
			t.Run(tt.name+", "+app.name, func(t *testing.T) {
				repo := fakeRepo{
					"src/app.js":   app.code,
					"src/utils.js": tt.utils,
					"src/other.ts": "export class Other {\n  format() {\n    return 4;\n  }\n}\n",
				}
				line := lineOf(t, app.code, "u.format")

				got := findRelated(t, repo, addDiff(repo, "src/app.js", line, line), RelatedOptions{})

				assert.Equal(t, tt.want, labels(got))
			})
		}
	}
}

func TestRelated_CommonJSReexports(t *testing.T) {
	const (
		lib = "function format(x) {\n  return x;\n}\nmodule.exports = { format };\n"
		esm = "export function format(x) {\n  return x;\n}\n"
	)

	for _, index := range []string{
		"module.exports = require('./lib');\n",
		"const lib = require('./lib');\nmodule.exports = lib;\n",
		"exports = module.exports = require('./lib');\n",
		"module.exports = require('./lib');\nmodule.exports.extra = extra;\n",
		"const lib = require('./lib');\nmodule.exports = lib;\nmodule.exports.extra = extra;\n",
		"module.exports = require('./bridge');\nmodule.exports.extra = extra;\n",
	} {
		for _, load := range []string{"const u = require('./index');", "import u from './index';"} {
			for kind, lib := range map[string]string{"CommonJS": lib, "ES": esm} {
				t.Run(kind+" "+load+" "+index, func(t *testing.T) {
					repo := fakeRepo{
						"src/app.js":    load + "\n\nfunction run() {\n  u.format('a');\n}\n",
						"src/index.js":  index,
						"src/bridge.js": "module.exports = require('./lib');\n",
						"src/lib.js":    lib,
					}

					got := findRelated(t, repo, addDiff(repo, "src/app.js", 4, 4), RelatedOptions{})

					assert.Equal(t, []string{"src/lib.js:1-3 definition of format"}, labels(got))
				})
			}
		}
	}
}

func TestRelated_CommonJSReexportsChanged(t *testing.T) {
	// A re-exported module's member set again, and modules that re-export
	// each other.
	tests := []struct {
		name, index string
		want        []string
	}{
		{
			name:  "to a function",
			index: "function make(x) {\n  return x;\n}\nmodule.exports = require('./lib');\nmodule.exports.format = make;\n",
			want:  []string{"src/index.js:1-3 definition of make"},
		},
		{name: "to an unknown value", index: "module.exports = require('./lib');\nmodule.exports.format = build();\n"},
		{name: "any member", index: "module.exports = require('./lib');\nObject.assign(module.exports, more);\n"},
		{name: "a cycle", index: "module.exports = require('./loop');\nmodule.exports.extra = extra;\n"},
	}

	for _, tt := range tests {
		for _, load := range []string{"const u = require('./index');", "import u from './index';"} {
			t.Run(tt.name+" "+load, func(t *testing.T) {
				repo := fakeRepo{
					"src/app.js":   load + "\n\nfunction run() {\n  u.format('a');\n}\n",
					"src/index.js": tt.index,
					"src/lib.js":   "function format(x) {\n  return x;\n}\nmodule.exports = { format };\n",
					"src/loop.js":  "module.exports = require('./index');\nmodule.exports.more = more;\n",
				}

				got := findRelated(t, repo, addDiff(repo, "src/app.js", 4, 4), RelatedOptions{})

				assert.Equal(t, tt.want, labels(got))
			})
		}
	}
}

func TestRelated_TSInlineLoads(t *testing.T) {
	// A module used where it is loaded, and an import()'s default.
	const (
		esm   = "export function format(x) {\n  return x;\n}\nexport default { format };\n"
		cjs   = "function format(x) {\n  return x;\n}\nmodule.exports = { format };\n"
		store = "class Store {\n  format(x) {\n    return x;\n  }\n}\nmodule.exports = new Store();\n"
		other = "export class Other {\n  format(x) {\n    return x;\n  }\n}\n"
	)

	fn, method := []string{"src/utils.js:1-3 definition of format"}, []string{"src/utils.js:2-4 definition of format"}

	tests := []struct {
		name, call, utils string
		want              []string
	}{
		{name: "require", call: "require('./utils').format('a');", utils: cjs, want: fn},
		{name: "require of an instance", call: "require('./utils').format('a');", utils: store, want: method},
		{name: "require of a module without the member", call: "require('./utils').format('a');", utils: "exports.a = 1;\n"},
		{name: "import()", call: "(await import('./utils')).format('a');", utils: esm, want: fn},
		{name: "import()'s default", call: "(await import('./utils')).default.format('a');", utils: esm, want: fn},
		{name: "import()'s default, CommonJS", call: "(await import('./utils')).default.format('a');", utils: cjs, want: fn},
		{name: "import()'s default, a CommonJS module exporting an ES one", call: "(await import('./wrap')).default.format('a');", utils: "export function format(x) {\n  return x;\n}\nfunction make(x) {\n  return x;\n}\nexport default { format: make };\n", want: fn},
		{name: "a variable's default", call: "const u = await import('./utils'); u.default.format('a');", utils: cjs, want: fn},
		{name: "a variable's default, an instance", call: "const u = await import('./utils'); u.default.format('a');", utils: store, want: method},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"src/app.js":   "async function run() {\n  " + tt.call + "\n}\n",
				"src/wrap.js":  "module.exports = require('./utils');\n",
				"src/utils.js": tt.utils,
				"src/other.ts": other,
			}

			got := findRelated(t, repo, addDiff(repo, "src/app.js", 2, 2), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TSExportCycles(t *testing.T) {
	// Modules exporting each other end the search, not the process.
	tests := []struct{ name, a, b string }{
		{name: "export =", a: "import b from './b';\nexport = b;\n", b: "import a from './a';\nexport = a;\n"},
		{name: "require", a: "module.exports = require('./b');\n", b: "module.exports = require('./a');\n"},
	}

	for _, tt := range tests {
		for _, load := range []string{"const u = require('./a');", "import u from './a';"} {
			t.Run(tt.name+", "+load, func(t *testing.T) {
				repo := fakeRepo{
					"src/app.ts": load + "\n\nfunction run() {\n  u.format('a');\n}\n",
					"src/a.ts":   tt.a,
					"src/b.ts":   tt.b,
				}

				got := findRelated(t, repo, addDiff(repo, "src/app.ts", 4, 4), RelatedOptions{})

				assert.Empty(t, labels(got))
			})
		}
	}
}

func TestRelated_TSOwnMembers(t *testing.T) {
	// A module's call on its own exports, and an object's method's on
	// this, reach what those hold.
	const helper = "function format(x) {\n  return x;\n}\n"

	tests := []struct {
		name, code string
		want       []string
	}{
		{name: "exports", code: helper + "exports.format = format;\nfunction run() {\n  exports.format('a');\n}\n", want: []string{"src/app.js:1-3 definition of format"}},
		{name: "module.exports", code: helper + "module.exports = { format };\nfunction run() {\n  module.exports.format('a');\n}\n", want: []string{"src/app.js:1-3 definition of format"}},
		{name: "this in a method", code: helper + "const api = {\n  format,\n  run() {\n    this.format('a');\n  },\n};\n", want: []string{"src/app.js:1-3 definition of format"}},
		{name: "this in a function property", code: helper + "const api = {\n  format,\n  run: function () {\n    this.format('a');\n  },\n};\n", want: []string{"src/app.js:1-3 definition of format"}},
		{name: "this without the property", code: helper + "const api = {\n  run() {\n    this.format('a');\n  },\n};\n"},
		{name: "this, a property holding a parameter", code: helper + "function build(format) {\n  return {\n    format,\n    run() {\n      this.format('a');\n    },\n  };\n}\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/app.js": tt.code}
			line := lineOf(t, tt.code, ".format('a')")

			got := findRelated(t, repo, addDiff(repo, "src/app.js", line, line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TSExportAssignment(t *testing.T) {
	const utils = "function make(x: string) {\n  return x;\n}\nfunction format(x: string) {\n  return x;\n}\nconst api = { format: make };\nexport = api;\n"

	for _, imp := range []string{"import u from './utils';", "import u = require('./utils');"} {
		t.Run(imp, func(t *testing.T) {
			app := imp + "\n\nexport function run() {\n  u.format('a');\n}\n"
			repo := fakeRepo{"src/app.ts": app, "src/utils.ts": utils}

			got := findRelated(t, repo, addDiff(repo, "src/app.ts", 4, 4), RelatedOptions{})

			assert.Equal(t, []string{"src/utils.ts:1-3 definition of make"}, labels(got))
		})
	}
}

func TestRelated_TSAmbiguousMethodsStayUnknown(t *testing.T) {
	// Three declarations of a name are too many to pick from: that one is
	// a function the call can't reach doesn't make the other two likelier.
	app := "export function f(page: any) {\n  page.getAll();\n}\n"
	repo := fakeRepo{
		"a/one.ts":   "export class One {\n  getAll() {\n    return 1;\n  }\n}\n",
		"b/two.ts":   "export class Two {\n  getAll() {\n    return 2;\n  }\n}\n",
		"c/three.ts": "export function getAll() {\n  return 3;\n}\n",
		"src/app.ts": app,
	}

	got := findRelated(t, repo, addDiff(repo, "src/app.ts", 2, 2), RelatedOptions{})

	assert.Empty(t, labels(got))
}

func TestRelated_TSCallersOnImports(t *testing.T) {
	const (
		groupIDTS = "function fromRule(r: string) {\n  return r;\n}\nexport const groupId = { fromRule };\n"
		storeTS   = "export interface Store {\n  hasPermission(p: string): boolean;\n}\nexport const store: Store = build();\n"
	)

	tests := []struct {
		name, path, app string
		line            int
		want            []string
	}{
		{
			name: "a function an imported object holds",
			path: "src/groupId.ts",
			line: 2,
			app:  "import { groupId } from './groupId';\n\nexport function run() {\n  groupId.fromRule('a');\n}\n",
			want: []string{"src/app.ts:3-5 run calls fromRule"},
		},
		{
			name: "another function of the name",
			path: "src/ruleId.ts",
			line: 2,
			app:  "import { groupId } from './groupId';\n\nexport function run() {\n  groupId.fromRule('a');\n}\n",
		},
		{
			name: "a parameter named like the object",
			path: "src/groupId.ts",
			line: 2,
			app:  "import { groupId } from './groupId';\n\nexport function run(groupId) {\n  groupId.fromRule('a');\n}\n",
		},
		{
			name: "a method of an imported instance",
			path: "src/session.ts",
			line: 9,
			app:  "import { session } from './ctx';\n\nexport function run() {\n  session.hasPermission('a');\n}\n",
			want: []string{"src/app.ts:3-5 run calls hasPermission"},
		},
		{
			name: "a method of another class",
			path: "src/ruleId.ts",
			line: 7,
			app:  "import { session } from './ctx';\n\nexport function run() {\n  session.hasPermission('a');\n}\n",
		},
		{
			name: "a method of a class that doesn't implement the interface",
			path: "src/ruleId.ts",
			line: 7,
			app:  "import { store } from './store';\n\nexport function run() {\n  store.hasPermission('a');\n}\n",
		},
		{
			name: "an override, on an exact instance of its base",
			path: "src/admin.ts",
			line: 4,
			app:  "import { session } from './ctx';\n\nexport function run() {\n  session.hasPermission('a');\n}\n",
		},
		{
			name: "an override, on a value declared as its base",
			path: "src/admin.ts",
			line: 4,
			app:  "import { anySession } from './ctx';\n\nexport function run() {\n  anySession.hasPermission('a');\n}\n",
			want: []string{"src/app.ts:3-5 run calls hasPermission"},
		},
		{
			name: "a function an imported instance's field holds",
			path: "src/make.ts",
			line: 2,
			app:  "import { printer } from './printer';\n\nexport function run() {\n  printer.format('a');\n}\n",
			want: []string{"src/app.ts:3-5 run calls format"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"src/make.ts":    "export function format(r: string) {\n  return r;\n}\n",
				"src/printer.ts": "import { format } from './make';\nclass Printer {\n  format = format;\n}\nexport const printer = new Printer();\n",
				"src/groupId.ts": groupIDTS,
				"src/ruleId.ts":  ruleIDTS,
				"src/session.ts": sessionTS,
				"src/ctx.ts":     "import { Session } from './session';\nexport const session = new Session();\nexport let anySession: Session;\n",
				"src/admin.ts":   "import { Session } from './session';\nexport class Admin extends Session {\n  hasPermission(p: string) {\n    return true;\n  }\n}\n",
				"src/store.ts":   storeTS,
				"src/app.ts":     tt.app,
			}

			got := findRelated(t, repo, addDiff(repo, tt.path, tt.line, tt.line), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}
