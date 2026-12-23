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
			name: "copied to another argument",
			files: fakeRepo{
				"lib/store.ts": "import _ from 'kit';\nimport { api } from './api';\n\n_.extend(api, {\n    " + method + ",\n});\n",
				"lib/api.ts":   "export const api = {};\n",
				"app/use.ts":   "import { api } from '../lib/api';\n\nexport function viaTarget() {\n  return api.add(1);\n}\n",
			},
			want: []string{"viaTarget"},
		},
		{
			name: "copied to this",
			files: fakeRepo{
				"lib/store.ts": "import _ from 'kit';\n\nexport class Page {\n  constructor() {\n    _.extend(this, {\n    " + method + ",\n    });\n  }\n\n" +
					"  viaThis() {\n    this.add(1);\n  }\n}\n",
			},
			want: []string{"viaThis", "viaOther", "viaParam"},
		},
		{
			name: "copied to a field",
			files: fakeRepo{
				"lib/store.ts": "import _ from 'kit';\n\nexport class Page {\n  constructor() {\n    _.extend(this.api, {\n    " + method + ",\n    });\n  }\n\n" +
					"  viaField() {\n    this.api.add(1);\n  }\n\n  viaOtherField() {\n    this.items.add(1);\n  }\n}\n",
			},
			want: []string{"viaField"},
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
			name: "copied to a prototype",
			files: fakeRepo{
				"lib/store.ts": "import _ from 'kit';\nimport { Page } from './page';\n\n_.extend(Page.prototype, {\n    " + method + ",\n});\n",
			},
			want: []string{"viaOther", "viaParam"},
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
