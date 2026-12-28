package enclosing

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRelated_CallersOfLibraryObjectMethods(t *testing.T) {
	// A method of an object passed to a library's function is called by the
	// library, or through what that call returned: a call on any other value
	// isn't one of its callers, whatever its name. An object passed to a
	// function of the repository, or one Bark can't place, keeps every call
	// of the name.
	pkg := `{"name": "app", "dependencies": {"kit": "^1.0.0", "jackson": "^1.0.0"}}`
	other := "import jackson from 'jackson';\n\nexport async function viaOther(q: string) {\n" +
		"  const { ctl } = await jackson();\n  return ctl.add(q);\n}\n\nexport function viaParam(x) {\n  return x.add(1);\n}\n"
	const method = "add(x) {\n      return x;\n    }"

	tests := []struct {
		name  string
		files fakeRepo // lib/store.ts holds the changed method
		want  []string
	}{
		{
			name: "nested in an exported object",
			files: fakeRepo{
				"lib/store.ts": "import Provider from 'kit/provider';\n\nexport const options = {\n  providers: [Provider({ " + method + " })],\n};\n",
				"app/use.ts":   "import { options } from '../lib/store';\n\nexport function viaOptions() {\n  return options.providers[0].add(1);\n}\n",
			},
			want: []string{"viaOptions"},
		},
		{
			// this in a sibling is the library's object; in an object
			// passed to another call, or with an add of its own, isn't.
			name: "this",
			files: fakeRepo{
				"lib/store.ts": "import { defineStore } from 'kit';\n\nexport const useStore = defineStore('s', {\n  actions: {\n    " + method + ",\n" +
					"    addTwice(x) {\n      this.add(x);\n    },\n    nested() {\n      defineStore('t', {\n        inner() {\n          this.add(1);\n        },\n      });\n    },\n  },\n" +
					"  getters: {\n    add: function () {},\n    total() {\n      this.add(1);\n    },\n  },\n});\n",
			},
			want: []string{"addTwice"},
		},
		{
			name: "members taken off the result and exported",
			files: fakeRepo{
				"lib/store.ts": "import { createSlice } from 'kit';\n\nconst slice = createSlice({\n  reducers: {\n    " + method + ",\n  },\n});\n\nexport const { add } = slice.actions;\n",
				"app/use.ts":   "import { add } from '../lib/store';\n\nexport function viaAction(dispatch) {\n  dispatch(add(1));\n}\n",
				"app/own.ts":   "function add(x) {\n  return 2;\n}\n\nexport function viaOwn() {\n  return add(1);\n}\n",
			},
			want: []string{"viaAction"},
		},
		{
			name: "an anonymous default export",
			files: fakeRepo{
				"lib/store.ts": "import { reactive } from 'kit';\n\nexport default reactive({\n    " + method + ",\n});\n",
				"app/use.ts":   "import store from '../lib/store';\n\nexport function viaDefault() {\n  return store.add(1);\n}\n",
			},
			want: []string{"viaDefault"},
		},
		{
			name: "passed to a package's function on a line of its own",
			files: fakeRepo{
				"lib/store.ts": "import kit from 'kit';\n\nexport const store = kit\n  .helpers\n  .define({\n    " + method + ",\n  });\n",
				"app/use.ts":   "import { store } from '../lib/store';\n\nexport function viaChain() {\n  return store.add(1);\n}\n",
			},
			want: []string{"viaChain"},
		},
		{
			name: "returned by a function",
			files: fakeRepo{
				"lib/store.ts": "import { reactive } from 'kit';\n\nexport function makeStore() {\n  return reactive({\n    " + method + ",\n  });\n}\n",
				"app/use.ts":   "import { makeStore } from '../lib/store';\n\nexport function viaMade() {\n  const s = makeStore();\n  return s.add(1);\n}\n",
			},
			want: []string{"viaMade"},
		},
		{
			name: "a class's field",
			files: fakeRepo{
				"lib/store.ts": "import { reactive } from 'kit';\n\nexport class Page {\n  store = reactive({\n    " + method + ",\n  });\n\n" +
					"  viaField() {\n    this.store.add(1);\n  }\n\n  viaOtherField() {\n    this.stores.add(1);\n  }\n}\n",
			},
			want: []string{"viaField"},
		},
		{
			name: "a field set in a constructor",
			files: fakeRepo{
				"lib/store.ts": "import { reactive } from 'kit';\n\nexport class Page {\n  constructor() {\n    this.store = reactive({\n    " + method + ",\n    });\n  }\n\n" +
					"  viaField() {\n    this.store.add(1);\n  }\n}\n\nexport class Other {\n  viaOtherClass() {\n    this.store.add(1);\n  }\n}\n",
			},
			want: []string{"viaField"},
		},
		{
			name: "assigned later",
			files: fakeRepo{
				"lib/store.ts": "import { reactive } from 'kit';\n\nlet store;\nstore = reactive({\n    " + method + ",\n});\n\nexport function viaAssigned() {\n  return store.add(1);\n}\n",
			},
			want: []string{"viaAssigned"},
		},
		{
			// The methods may end up on another argument, or the library.
			name: "passed to a function that copies methods",
			files: fakeRepo{
				"lib/store.ts": "import { expect } from 'kit';\n\nexpect.extend({\n    " + method + ",\n});\n",
			},
			want: []string{"viaOther", "viaParam"},
		},

		{
			name: "destructured from an array",
			files: fakeRepo{
				"lib/store.ts": "import { createStore } from 'kit';\n\nexport const [state, setState] = createStore({\n    " + method + ",\n});\n",
				"app/use.ts":   "import { state } from '../lib/store';\n\nexport function viaElement() {\n  return state.add(1);\n}\n",
			},
			want: []string{"viaElement"},
		},

		{
			name: "passed to a function of the repository",
			files: fakeRepo{
				"lib/store.ts":    "import { register } from './register';\n\nregister({\n    " + method + ",\n});\n",
				"lib/register.ts": "export function register(p) {\n  p.add(1);\n}\n",
			},
			want: []string{"register", "viaOther", "viaParam"},
		},
		{
			name: "passed to an import that can't be placed",
			files: fakeRepo{
				"lib/store.ts": "import { register } from '@/register';\n\nregister({\n    " + method + ",\n});\n",
			},
			want: []string{"viaOther", "viaParam"},
		},
		{
			name: "passed to a parameter named like the import",
			files: fakeRepo{
				"lib/store.ts": "import { register } from 'kit';\n\nexport function setup(register) {\n  register({\n    " + method + ",\n  });\n}\n",
			},
			want: []string{"viaOther", "viaParam"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := with(fakeRepo{"package.json": pkg, "app/other.ts": other}, tt.files)
			assert.ElementsMatch(t, tt.want, addCallers(t, repo))
		})
	}
}

func TestRelated_CallersThroughALibraryCallsResult(t *testing.T) {
	// Each use is a file of its own, with one call of the name add.
	repo := fakeRepo{
		"package.json": `{"name": "app", "dependencies": {"kit": "^1.0.0"}}`,
		"lib/store.ts": "import { defineStore } from 'kit';\n\nexport const useStore = defineStore('s', {\n  actions: {\n" +
			"    add(x) {\n      return x;\n    },\n  },\n});\n\nexport default useStore;\n",
		"lib/index.ts": "export * from './store';\n",
		"app/cart.ts":  "export const useCart = () => ({});\n",
	}
	const imp = "import { useStore } from '../lib';\n"

	tests := []struct {
		name, imports, params, body string
		want                        bool
	}{
		{"the call's result", imp, "", "useStore().add(1);", true},
		{"through a field", imp, "", "useStore().actions.add(1);", true},
		{"a local", imp, "", "const s = useStore();\n  s.add(1);", true},
		{"a local of a local", imp, "", "const s = useStore();\n  const a = s.actions;\n  a.add(1);", true},
		{"awaited", imp, "", "const s = await useStore();\n  s.add(1);", true},
		{"destructured", imp, "", "const { add } = useStore();\n  add(1);", true},
		{"destructured under the name of another member", imp, "", "const { remove: add } = useStore();\n  add(1);", false},
		{"read off the result", imp, "", "const add = useStore().add;\n  add(1);", true},
		{"another member read under the name", imp, "", "const add = useStore().remove;\n  add(1);", false},
		{"another member read by a string", imp, "", "const add = useStore()['remove'];\n  add(1);", false},
		{"selected", imp, "", "const add = useStore((s) => s.add);\n  add(1);", true},
		{"the default export", "import useIt from '../lib/store';\n", "", "useIt().add(1);", true},
		{"a namespace", "import * as stores from '../lib';\n", "", "stores.useStore().add(1);", true},
		{"another export of a namespace", "import * as stores from '../lib';\n", "", "stores.useOther().add(1);", false},
		{"a parameter named like the import", imp, "useStore", "useStore().add(1);", false},
		{"set again", imp, "c", "let s = useStore();\n  s = c;\n  s.add(1);", false},
		{"another function of the repository", "import { useCart } from './cart';\n", "", "useCart().add(1);", false},
		{"an argument, not the callee", imp + "import { useCart } from './cart';\n", "", "useCart(useStore()).add(1);", false},
		{"a parameter", "", "s", "s.add(1);", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			use := tt.imports + "\nexport async function use(" + tt.params + ") {\n  " + tt.body + "\n}\n"

			var want []string
			if tt.want {
				want = []string{"use"}
			}

			assert.ElementsMatch(t, want, addCallers(t, with(repo, fakeRepo{"app/use.ts": use})))
		})
	}
}

func TestRelated_CallersFollowTheLibraryCallsValue(t *testing.T) {
	// A call sharing a name with the library call's result, but not its
	// value, isn't a caller: another property, another binding of the same
	// declaration, the variable before it is set.
	const (
		imp  = "import { mount, reactive } from 'kit';\n\n"
		made = "reactive({\n    add(x) {\n      return x;\n    },\n})"
	)
	fn := func(name, body string) string { return "\nexport function " + name + "(c) {\n  " + body + "\n}\n" }

	tests := []struct {
		name  string
		store string // lib/store.ts, after its imports
		files fakeRepo
		want  []string
	}{
		{
			name:  "a function that doesn't return it",
			store: "function make(c) {\n  " + made + ";\n  return c;\n}\n" + fn("viaMake", "make(c).add(1);"),
		},
		{
			name:  "a function returning it in an object",
			store: "const make = () => ({ store: " + made + " });\n" + fn("viaStore", "make().store.add(1);") + fn("viaRest", "make().rest.add(1);"),
			want:  []string{"viaStore"},
		},
		{
			name: "another property",
			store: "const options = { store: " + made + ", other: {} };\n" + fn("viaStore", "options.store.add(1);") +
				fn("viaOther", "options.other.add(1);") + fn("viaPattern", "const { store } = options;\n  store.add(1);"),
			want: []string{"viaStore", "viaPattern"},
		},

		{
			name:  "set after the call",
			store: "export function early(c) {\n  const use = () => 1;\n  let s = c;\n  s.add(1);\n}\n\nlet store = old;\nconst first = [store.add(1)];\nstore = " + made + ";\n" + fn("viaStore", "store.add(1);"),
			want:  []string{"viaStore"},
		},
		{
			name:  "set again after the call",
			store: "const useStore = " + made + ";\n" + fn("viaBefore", "let s = useStore();\n  s.add(1);\n  s = c;") + fn("viaAfter", "let s = useStore();\n  s = c;\n  s.add(1);"),
			want:  []string{"viaBefore"},
		},
		{
			name: "another binding of the declaration",
			store: "let { primary, secondary } = sources;\nprimary = " + made + ";\n" +
				fn("viaPrimary", "primary.add(1);") + fn("viaSecondary", "secondary.add(1);"),
			want: []string{"viaPrimary"},
		},

		{
			name:  "the method read in place",
			store: "const add = " + made + ".add;\n" + fn("viaRead", "add(1);"),
			want:  []string{"viaRead"},
		},
		{
			name: "selectors",
			store: "const useStore = " + made + ";\n" + fn("viaSelected", "const add = useStore((s) => s.add);\n  add(1);") +
				fn("viaOther", "const add = useStore((s) => s.remove);\n  add(1);") + fn("viaUnknown", "const add = useStore(c);\n  add(1);"),
			want: []string{"viaSelected"},
		},
		{
			name: "static and instance fields",
			store: "export class Page {\n  static store = " + made + ";\n  store = other;\n\n  static viaStatic() {\n    this.store.add(1);\n  }\n\n" +
				"  viaInstance() {\n    this.store.add(1);\n  }\n}\n",
			want: []string{"viaStatic"},
		},
		{
			name: "a field in brackets, or read from this first",
			store: "export class Page {\n  store = " + made + ";\n\n  viaBrackets() {\n    this['store'].add(1);\n  }\n\n" +
				"  viaPattern() {\n    const { store } = this;\n    store.add(1);\n  }\n}\n",
			want: []string{"viaBrackets", "viaPattern"},
		},
		{
			name:  "a private name of a module exporting another",
			store: "const store = " + made + ";\nexport * from './public';\n",
			files: fakeRepo{
				"lib/public.ts": "export const store = {};\n",
				"app/use.ts":    "import { store } from '../lib/store';\n" + fn("viaPublic", "store.add(1);"),
			},
		},
		{
			name: "a value kept in the object",
			store: "const s = reactive({\n    add(x) {\n      return x;\n    },\n    items: new Set(),\n    state: () => ({ list: [] }),\n});\n" +
				fn("viaItems", "s.items.add(1);") + fn("viaPattern", "const { items } = s;\n  items.add(1);") +
				fn("viaList", "s.list.add(1);") + fn("viaActions", "s.actions.add(1);"),
			want: []string{"viaActions"},
		},
		{
			name:  "another argument",
			store: "const app = mount();\nmount(app, {\n    add(x) {\n      return x;\n    },\n});\n" + fn("viaArgument", "app.add(1);"),
		},
		{
			name:  "a property set again",
			store: "const o = { store: " + made + " };\n" + fn("viaSet", "o.store = c;\n  o.store.add(1);"),
		},
		{
			name:  "a field set again",
			store: "export class Page {\n  store = " + made + ";\n\n  viaSet(c) {\n    this.store = c;\n    this.store.add(1);\n  }\n}\n",
		},
		{
			name: "elements and unknown keys",
			store: "const o = [{}, " + made + "];\n" + fn("viaElement", "o[1].add(1);") +
				fn("viaOther", "o[0].add(1);") + fn("viaKey", "o[c].add(1);"),
			want: []string{"viaElement"},
		},
		{
			name:  "another element of the result",
			store: "const [state, other] = " + made + ";\n" + fn("viaState", "state.add(1);") + fn("viaOther", "other.add(1);"),
			want:  []string{"viaState"},
		},
		{
			name:  "the left side of &&",
			store: "const s = " + made + " && c();\n" + fn("viaRight", "s.add(1);"),
		},
		{
			name:  "compared",
			store: "const s = old == " + made + ";\n" + fn("viaResult", "s.add(1);"),
		},
		{
			name:  "either value",
			store: "const s = old ?? " + made + ";\n" + fn("viaResult", "s.add(1);"),
			want:  []string{"viaResult"},
		},
		{
			name:  "set unless it is",
			store: "let s;\ns ??= " + made + ";\n" + fn("viaResult", "s.add(1);"),
			want:  []string{"viaResult"},
		},
		{
			name:  "an angle-bracket cast",
			store: "const s = <any>" + made + ";\n" + fn("viaResult", "s.add(1);"),
			want:  []string{"viaResult"},
		},
		{
			name:  "getters",
			store: "const o = {\n  get store() {\n    return " + made + ";\n  },\n};\n" + fn("viaGetter", "o.store.add(1);"),
			want:  []string{"viaGetter"},
		},
		{
			name:  "a class's getter",
			store: "export class Page {\n  get store() {\n    return " + made + ";\n  }\n\n  viaGetter() {\n    this.store.add(1);\n  }\n}\n",
			want:  []string{"viaGetter"},
		},
		{
			name: "functions returning a name",
			store: "const useStore = " + made + ";\nconst useCart = () => useStore();\n" +
				"function either(c) {\n  if (c) {\n    return c;\n  }\n  return useStore();\n}\n" +
				fn("viaWrapper", "useCart().add(1);") + fn("viaOther", "useCart.add(1);") + fn("viaEither", "either(c).add(1);"),
			want: []string{"viaWrapper"},
		},
		{
			name:  "a local returned",
			store: "function makeStore(c) {\n  const s = " + made + ";\n  c(() => {\n    return 1;\n  });\n  return s;\n}\n" + fn("viaMade", "makeStore(c).add(1);"),
			want:  []string{"viaMade"},
		},
		{
			name:  "a selector's block",
			store: "const useStore = " + made + ";\n" + fn("viaBlock", "const add = useStore((s) => {\n    return s.add;\n  });\n  add(1);"),
			want:  []string{"viaBlock"},
		},
		{
			name:  "the rest of the result",
			store: "const useStore = " + made + ";\n" + fn("viaRest", "const { items, ...actions } = useStore();\n  actions.add(1);") + fn("viaTaken", "const { add, ...rest } = useStore();\n  rest.add(1);"),
			want:  []string{"viaRest"},
		},
		{
			name:  "an expression exported as default",
			store: "const slice = " + made + ";\n\nexport default slice.actions;\n",
			files: fakeRepo{"app/use.ts": "import actions from '../lib/store';\n" + fn("viaDefault", "actions.add(1);")},
			want:  []string{"viaDefault"},
		},
		{
			name:  "this in another argument",
			store: "mount({\n    add(x) {\n      return x;\n    },\n}, {\n    run() {\n      this.add(1);\n    },\n});\n",
		},
		{
			name: "a field set after the call",
			store: "export class Page {\n  early() {\n    this.store?.add(1);\n    this.store = " + made + ";\n  }\n\n" +
				"  viaField() {\n    this.store.add(1);\n  }\n}\n",
			want: []string{"viaField"},
		},
		{
			name: "cleared or deleted before the call",
			store: "const o = { store: " + made + " };\n" + fn("viaCleared", "o.store.add = null;\n  o.store.add?.(1);") +
				fn("viaDeleted", "delete o.store;\n  o.store?.add(1);") + fn("clear", "o.store = null;") + fn("viaStore", "o.store.add(1);"),
			want: []string{"viaStore"},
		},
		{
			name: "spread into another object",
			store: "const s = { items: old, ..." + made + ", list: [] };\n" + fn("viaSpread", "s.add(1);") +
				fn("viaBefore", "s.items.add(1);") + fn("viaAfter", "s.list.add(1);"),
			want: []string{"viaSpread"},
		},
		{
			name:  "replaced after a spread",
			store: "const s = { ..." + made + ", add: old };\n" + fn("viaReplaced", "s.add(1);"),
		},
		{
			name: "selectors of another value",
			store: "const useStore = " + made + ";\n" + fn("viaPattern", "const add = useStore(({ items }) => items.add);\n  add(1);") +
				fn("viaRebound", "const add = useStore((s) => {\n    s = c;\n    return s.add;\n  });\n  add(1);"),
		},
		{
			name: "names in the object",
			store: "const s = reactive({\n    add(x) {\n      return x;\n    },\n    reset() {\n      const local = { actions: [] };\n      local.actions = [];\n    },\n" +
				"    data() {\n      return { items: [] };\n    },\n    0: old,\n});\n" +
				fn("viaActions", "s.actions.add(1);") + fn("viaItems", "s.items.add(1);") + fn("viaZero", "s[0].add(1);"),
			want: []string{"viaActions"},
		},
		{
			name:  "a member starting with a digit",
			store: "const s = " + made + ";\n" + fn("viaDigit", "s['2fa'].add(1);") + fn("viaIndex", "s[2].add(1);"),
			want:  []string{"viaDigit"},
		},
		{
			name:  "a quoted getter",
			store: "const o = {\n  get 'store'() {\n    return " + made + ";\n  },\n};\n" + fn("viaGetter", "o.store.add(1);"),
			want:  []string{"viaGetter"},
		},
		{
			// What it returns can't be told: not the whole store.
			name: "selectors that can't be read",
			store: "const useStore = " + made + ";\n" + fn("viaShallow", "useStore(shallow((s) => s.items)).add(1);") +
				fn("viaPattern", "const items = useStore(({ items }) => items);\n  items.add(1);") +
				fn("viaObject", "useStore(() => ({ add: c })).add(1);") + fn("viaInstance", "useStore(c).add(1);"),
			want: []string{"viaInstance"},
		},
		{
			name:  "a namespace exported again",
			store: "export const store = " + made + ";\n",
			files: fakeRepo{
				"lib/index.ts": "export * as stores from './store';\n",
				"app/use.ts":   "import { stores } from '../lib';\n" + fn("viaNamespace", "stores.store.add(1);"),
			},
			want: []string{"viaNamespace"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := with(fakeRepo{"package.json": `{"dependencies": {"kit": "^1.0.0"}}`, "lib/store.ts": imp + tt.store}, tt.files)
			assert.ElementsMatch(t, tt.want, addCallers(t, repo))
		})
	}
}

// addCallers returns the names of the callers shown for the method add of
// lib/store.ts, whose body is return x.
func addCallers(t *testing.T, repo fakeRepo) []string {
	t.Helper()

	n := lineOf(t, repo["lib/store.ts"], "return x;")

	var out []string
	for _, l := range labels(findRelated(t, repo, addDiff(repo, "lib/store.ts", n, n), RelatedOptions{})) {
		if _, label, _ := strings.Cut(l, " "); strings.Contains(label, " calls add") {
			name, _, _ := strings.Cut(label, " calls add")
			out = append(out, name)
		}
	}

	return out
}
