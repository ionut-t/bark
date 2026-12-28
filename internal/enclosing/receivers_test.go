package enclosing

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// site is a one-line method definition: the file and line it is on.
type site struct {
	path string
	line int
	name string
}

func (s site) String() string {
	return fmt.Sprintf("%s:%d-%d definition of %s", s.path, s.line, s.line, s.name)
}

// receiverCase is a file whose lines the diff adds, from the first one
// holding from (from the first line when empty), and the method definitions
// that must and must not be found for its calls.
type receiverCase struct {
	name, path, code, from string
	keep, reject           []site
	// has are pieces' labels that must be found too (path:start-end
	// label), such as an implementation's.
	has []string
}

func runReceiverCases(t *testing.T, base fakeRepo, cases []receiverCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{tc.path: tc.code}
			maps.Copy(repo, base)
			n := len(strings.Split(strings.TrimSuffix(tc.code, "\n"), "\n"))
			first := 1
			if tc.from != "" {
				first = lineOf(t, tc.code, tc.from)
			}
			got := labels(findRelated(t, repo, addDiff(repo, tc.path, first, n), RelatedOptions{}))
			for _, s := range tc.keep {
				assert.Contains(t, got, s.String())
			}
			for _, s := range tc.reject {
				assert.NotContains(t, got, s.String())
			}
			for _, l := range tc.has {
				assert.Contains(t, got, l)
			}
		})
	}
}

// Go: Store and Server both declare Load and Stop.
var goScopeRepo = fakeRepo{
	"go.mod": "module example.com/m\n",
	"app/types.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {}\n\nfunc (st *Store) Stop() {}\n\n" +
		"type Server struct{}\n\nfunc (sv *Server) Load() {}\n\nfunc (sv *Server) Stop() {}\n\n" +
		"type Clock struct{}\n\nfunc (ck *Clock) Tick() {}\n",
}

var (
	storeLoad  = site{"app/types.go", 5, "Load"}
	storeStop  = site{"app/types.go", 7, "Stop"}
	serverLoad = site{"app/types.go", 11, "Load"}
	serverStop = site{"app/types.go", 13, "Stop"}
	clockTick  = site{"app/types.go", 17, "Tick"}
)

func TestReceivers_GoScopes(t *testing.T) {
	// Every form that declares a name hides an outer one of that name, and
	// types it as Go does. A call through an unnamed interface has no
	// declaration to show.
	runReceiverCases(t, goScopeRepo, []receiverCase{
		{
			name: "a range variable",
			path: "app/use.go",
			code: "package app\n\nfunc (s *Server) Run(stores []*Store) {\n\ts.Stop()\n\tfor _, s := range stores {\n\t\ts.Load()\n\t}\n}\n",
			keep: []site{serverStop, storeLoad}, reject: []site{storeStop, serverLoad},
		},
		{
			name: "a closure's typed parameter",
			path: "app/use.go",
			code: "package app\n\nfunc each(f func(*Store)) {}\n\nfunc (s *Server) Run() {\n\teach(func(s *Store) {\n\t\ts.Load()\n\t})\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		},
		{
			name: "a type switch's variable",
			path: "app/use.go",
			code: "package app\n\nfunc (s *Server) Run(v any) {\n\ts.Stop()\n\tswitch s := v.(type) {\n\tcase *Store:\n\t\ts.Load()\n\t}\n}\n",
			keep: []site{serverStop, storeLoad}, reject: []site{storeStop, serverLoad},
		},
		{
			name: "a select case's variable",
			path: "app/use.go",
			code: "package app\n\nfunc Run(s *Server, ch chan *Store) {\n\ts.Stop()\n\tselect {\n\tcase s := <-ch:\n\t\ts.Load()\n\t}\n}\n",
			keep: []site{serverStop, storeLoad}, reject: []site{storeStop, serverLoad},
		},
		{
			name: "a var whose written type isn't known",
			path: "app/use.go",
			code: "package app\n\nfunc Run(st *Store) {\n\tst.Stop()\n\tvar sv interface{ Load() } = &Store{}\n\tsv.Load()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop, storeLoad, serverLoad},
		},
		{
			name: "a named result",
			path: "app/use.go",
			code: "package app\n\nfunc Open() (st *Store) {\n\tst.Load()\n\treturn\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		},
		{
			name: "a range variable named like a package",
			path: "app/use.go",
			code: "package app\n\nimport \"time\"\n\nfunc Run(clocks []*Clock) {\n\t_ = time.Now()\n\tfor _, time := range clocks {\n\t\ttime.Tick()\n\t}\n}\n",
			keep: []site{clockTick},
		},
	})
}

// TypeScript: Panel and Draft both declare close and save.
var tsScopeRepo = fakeRepo{
	"src/types.ts": "export class Panel {\n  close() {}\n  save() {}\n}\nexport class Draft {\n  close() {}\n  save() {}\n}\n",
	"src/api.ts":   "export function reload() {}\n",
	"src/store.ts": "export class Store {\n  reload() {}\n}\n",
}

var (
	panelClose = site{"src/types.ts", 2, "close"}
	panelSave  = site{"src/types.ts", 3, "save"}
	draftClose = site{"src/types.ts", 6, "close"}
	draftSave  = site{"src/types.ts", 7, "save"}
)

func TestReceivers_TSScopes(t *testing.T) {
	const imp = "import { Panel, Draft } from './types';\n\n"
	runReceiverCases(t, tsScopeRepo, []receiverCase{
		{
			name: "an arrow function's untyped parameter",
			path: "src/use.ts",
			code: imp + "export function run(item: Panel, drafts: Draft[]) {\n  item.close();\n  drafts.forEach((item) => item.save());\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			name: "an arrow function's typed parameter",
			path: "src/use.ts",
			code: imp + "export function run(item: Panel, drafts: Draft[]) {\n  drafts.forEach((item: Draft) => item.save());\n}\n",
			keep: []site{draftSave}, reject: []site{panelSave},
		},
		{
			name: "a for-of variable",
			path: "src/use.ts",
			code: imp + "export function run(item: Panel, drafts: Draft[]) {\n  item.close();\n  for (const item of drafts) {\n    item.save();\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			name: "a catch parameter",
			path: "src/use.ts",
			code: imp + "export function run(item: Panel) {\n  try {\n    item.close();\n  } catch (item) {\n    item.save();\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			name: "a destructured variable",
			path: "src/use.ts",
			code: imp + "export function run(item: Panel, deps: any) {\n  item.close();\n  {\n    const { item } = deps;\n    item.save();\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			// Strict code keeps it in its block, other code may not (Annex
			// B.3.3): the function's api is unknown, not the import.
			name: "a function declared in a block makes its name unknown",
			path: "src/use.ts",
			code: "import * as api from './api';\n\nexport function run(ready: boolean) {\n  if (ready) {\n    function api() {}\n  }\n  api.reload();\n}\n",
			keep: []site{{"src/api.ts", 1, "reload"}, {"src/store.ts", 2, "reload"}},
		},
		{
			name: "a class named like a parameter",
			path: "src/use.ts",
			code: imp + "export function run(Panel: any, other: Draft) {\n  other.close();\n  const item = new Panel();\n  item.save();\n}\n",
			keep: []site{draftClose, panelSave, draftSave}, reject: []site{panelClose},
		},
		{
			name: "an annotation isn't a parameter's value",
			path: "src/use.ts",
			code: imp + "export function run(Panel: unknown, input: Panel) {\n  const item: Panel = input;\n  item.save();\n}\n",
			keep: []site{panelSave}, reject: []site{draftSave},
		},
		{
			name: "a var in a block of a JavaScript file",
			path: "src/use.js",
			code: "import * as api from './api';\n\nexport function run(ready) {\n  if (ready) {\n    var api = new Store();\n  }\n  api.reload();\n}\n",
			keep: []site{{"src/store.ts", 2, "reload"}}, reject: []site{{"src/api.ts", 1, "reload"}},
		},
		{
			name: "a file-level declaration leaves a parameter be",
			path: "src/use.ts",
			code: imp + "export function run(Panel: unknown, item: Panel) {\n  item.save();\n}\nconst item = new Draft();\n",
			keep: []site{panelSave}, reject: []site{draftSave},
		},
		{
			name: "a function declared in a block of a script",
			path: "src/legacy.js",
			code: "function run(flag, other) {\n  var item = new Panel();\n  if (flag) {\n    function item() {}\n  }\n  item.save();\n}\n",
			keep: []site{panelSave, draftSave},
		},
		{
			name: "a var belongs to its own function",
			path: "src/use.ts",
			code: imp + "export function run(item: Draft, xs: Draft[]) {\n  xs.forEach(() => {\n    var item = new Panel();\n  });\n  item.save();\n}\n",
			keep: []site{draftSave}, reject: []site{panelSave},
		},
		{
			name: "an unannotated let assigned again",
			path: "src/use.ts",
			code: imp + "export function run() {\n  let item = new Panel();\n  item = new Draft();\n  item.save();\n  const other = new Panel();\n  other.close();\n}\n",
			keep: []site{panelSave, draftSave, panelClose}, reject: []site{draftClose},
		},
		{
			name: "an annotated let assigned again",
			path: "src/use.ts",
			code: imp + "export function run(make: () => Panel) {\n  let item: Panel = new Panel();\n  item = make();\n  item.save();\n}\n",
			keep: []site{panelSave}, reject: []site{draftSave},
		},
		{
			name: "this in a function expression",
			path: "src/use.ts",
			code: imp + "export class Board extends Panel {\n  run(xs: Draft[]) {\n    this.close();\n    xs.forEach(function () {\n      this.save();\n    });\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			name: "this in an object's method",
			path: "src/use.ts",
			code: imp + "export class Board extends Panel {\n  run() {\n    this.close();\n    const handler = {\n      go() {\n        this.save();\n      },\n    };\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
	})
}

// Python: Panel and Draft both declare close and save.
var pyScopeRepo = fakeRepo{
	"app/types.py": "class Panel:\n    def close(self): pass\n    def save(self): pass\n\n\nclass Draft:\n    def close(self): pass\n    def save(self): pass\n",
}

var (
	pyPanelClose = site{"app/types.py", 2, "close"}
	pyPanelSave  = site{"app/types.py", 3, "save"}
	pyDraftClose = site{"app/types.py", 7, "close"}
	pyDraftSave  = site{"app/types.py", 8, "save"}
)

func TestReceivers_PyScopes(t *testing.T) {
	const imp = "from app.types import Panel, Draft\n\n\n"
	runReceiverCases(t, pyScopeRepo, []receiverCase{
		{
			name: "a name assigned in two branches",
			path: "app/use.py",
			code: imp + "def run(flag, other: Panel):\n    other.close()\n    if flag:\n        item = Panel()\n    else:\n        item = Draft()\n    item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "a parameter assigned again",
			path: "app/use.py",
			code: imp + "def run(item: Panel, other: Panel):\n    other.close()\n    item = Draft()\n    item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "a for target",
			path: "app/use.py",
			code: imp + "def run(item: Panel, other: Panel, items):\n    other.close()\n    for item in items:\n        item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "a with target",
			path: "app/use.py",
			code: imp + "def run(item: Panel, other: Panel):\n    other.close()\n    with open_item() as item:\n        item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "an except target",
			path: "app/use.py",
			code: imp + "def run(item: Panel, other: Panel):\n    other.close()\n    try:\n        pass\n    except ValueError as item:\n        item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "a comprehension's variable is its own",
			path: "app/use.py",
			code: imp + "def run(item: Panel, items):\n    item.close()\n    return [item.save() for item in items]\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "a nested function's variable is its own",
			path: "app/use.py",
			code: imp + "def run(item: Draft):\n    def inner():\n        item = Panel()\n        return item\n    item.save()\n",
			keep: []site{pyDraftSave}, reject: []site{pyPanelSave},
		},
		{
			name: "self captured by a nested function",
			path: "app/use.py",
			code: imp + "class Board(Panel):\n    def run(self):\n        def inner():\n            self.close()\n        return inner\n",
			keep: []site{pyPanelClose}, reject: []site{pyDraftClose},
		},
		{
			name: "self after a comment",
			path: "app/use.py",
			code: imp + "class Board(Panel):\n    def run(  # the board\n        self,\n    ):\n        self.close()\n",
			keep: []site{pyPanelClose}, reject: []site{pyDraftClose},
		},
		{
			name: "a static method's first parameter",
			path: "app/use.py",
			code: imp + "class Board(Panel):\n    @staticmethod\n    def make(self):\n        self.save()\n\n    def run(self):\n        self.close()\n",
			keep: []site{pyPanelSave, pyDraftSave, pyPanelClose}, reject: []site{pyDraftClose},
		},
	})
}

// with returns base with more files.
func with(base fakeRepo, files fakeRepo) fakeRepo {
	out := maps.Clone(base)
	maps.Copy(out, files)
	return out
}

func TestReceivers_GoTypeExpressions(t *testing.T) {
	// A type's outer name is the value's type: Box in Box[Tag] and
	// *Box[Tag]. A type parameter has only its constraint's methods,
	// whatever its name.
	repo := with(goScopeRepo, fakeRepo{
		"app/box.go": "package app\n\ntype Box[T any] struct{}\n\nfunc (bx *Box[T]) Open() {}\n\ntype Tag struct{}\n\n" +
			"type Door struct{}\n\nfunc (dr *Door) Open() {}\n\ntype Pair[T any] struct{}\n\nfunc (pr *Pair[T]) Fetch() {}\n\n" +
			"func (dr *Door) Fetch() {}\n",
	})
	boxOpen, doorOpen := site{"app/box.go", 5, "Open"}, site{"app/box.go", 11, "Open"}
	pairFetch, doorFetch := site{"app/box.go", 15, "Fetch"}, site{"app/box.go", 17, "Fetch"}
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "an embedded generic type",
			path: "app/use.go",
			code: "package app\n\ntype Crate struct {\n\tBox[Tag]\n}\n\nfunc Run(cr *Crate) {\n\tcr.Open()\n}\n",
			keep: []site{boxOpen}, reject: []site{doorOpen},
		},
		{
			name: "a generic parameter",
			path: "app/use.go",
			code: "package app\n\nfunc Run(pr *Pair[Door]) {\n\tpr.Fetch()\n}\n",
			keep: []site{pairFetch}, reject: []site{doorFetch},
		},
		{
			name: "a type parameter named like a type",
			path: "app/use.go",
			code: "package app\n\nfunc Run[Store any](st Store, sv *Server) {\n\tsv.Stop()\n\tst.Load()\n}\n",
			keep: []site{serverStop}, reject: []site{storeStop, storeLoad, serverLoad},
		},
		{
			name:   "a receiver's type parameter",
			path:   "app/use.go",
			code:   "package app\n\nfunc (bx *Box[Server]) Run(sv Server) {\n\tsv.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
	})
}

func TestReceivers_TSTypeExpressions(t *testing.T) {
	// An array, a tuple or a string has no method of the repository; a
	// type parameter, or typeof, isn't known.
	repo := with(tsScopeRepo, fakeRepo{"src/grid.ts": "export class Grid {\n  find() {}\n}\n"})
	gridFind := site{"src/grid.ts", 2, "find"}
	const imp = "import { Panel, Draft } from './types';\nimport { Grid } from './grid';\n\n"
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "arrays and tuples",
			path: "src/use.ts",
			code: imp + "export function run(rows: Grid[], cols: readonly Grid[], pair: [Grid], item: Panel) {\n" +
				"  rows.find();\n  cols.find();\n  pair.find();\n  item.save();\n}\n",
			keep: []site{panelSave}, reject: []site{gridFind, draftSave},
		},
		{
			name: "a union with an array",
			path: "src/use.ts",
			code: imp + "export function run(rows: Grid | Grid[]) {\n  rows.find();\n}\n",
			keep: []site{gridFind},
		},
		{
			name: "a function's type parameter named like a class",
			path: "src/use.ts",
			code: imp + "export function run<Panel>(item: Panel, other: Grid) {\n  other.find();\n  item.save();\n}\n",
			keep: []site{gridFind, panelSave, draftSave},
		},
		{
			name: "a class's type parameter named like a class",
			path: "src/use.ts",
			code: imp + "export class Holder<Draft> {\n  run(item: Draft) {\n    item.save();\n  }\n}\n",
			keep: []site{panelSave, draftSave},
		},
		{
			name: "typeof",
			path: "src/use.ts",
			code: imp + "export function run(kind: typeof Panel, item: Panel) {\n  kind.save();\n  item.close();\n}\n",
			keep: []site{panelSave, draftSave, panelClose}, reject: []site{draftClose},
		},
	})
}

func TestReceivers_PyTypeExpressions(t *testing.T) {
	// Optional[X], Annotated[X, ...] and a string are X; Union[...] each
	// of its branches, by their outer names; type[X] isn't known.
	const imp = "from typing import Annotated, Optional, Union\nfrom app.types import Panel, Draft\n\n\n"
	runReceiverCases(t, pyScopeRepo, []receiverCase{
		{
			name: "type[X]",
			path: "app/use.py",
			code: imp + "def run(kind: type[Panel], other: Panel):\n    other.close()\n    kind.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "Annotated with metadata",
			path: "app/use.py",
			code: imp + "def run(item: Annotated[Panel, Depends(get_draft)]):\n    item.save()\n",
			keep: []site{pyPanelSave}, reject: []site{pyDraftSave},
		},
		{
			name: "a Union with a generic branch",
			path: "app/use.py",
			code: imp + "def run(item: Union[Panel, list[Draft]]):\n    item.save()\n",
			keep: []site{pyPanelSave}, reject: []site{pyDraftSave},
		},
		{
			name: "a union with typing.Any",
			path: "app/use.py",
			code: "import typing\n" + imp + "def run(item: Union[Panel, typing.Any], other: Panel):\n    other.close()\n    item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "typing.Any through an alias",
			path: "app/use.py",
			code: "import typing as tp\n" + imp + "def run(item: Union[Panel, tp.Any], other: Panel):\n    other.close()\n    item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
		{
			name: "Optional",
			path: "app/use.py",
			code: imp + "def run(item: Optional[Panel]):\n    item.save()\n",
			keep: []site{pyPanelSave}, reject: []site{pyDraftSave},
		},
		{
			name: "a forward reference",
			path: "app/use.py",
			code: imp + "def run(item: \"Panel\"):\n    item.save()\n",
			keep: []site{pyPanelSave}, reject: []site{pyDraftSave},
		},
	})
}

func TestReceivers_PyRepositoryAny(t *testing.T) {
	// Only typing's Any is any type: a module of the repository may declare
	// a class of the name.
	repo := with(pyScopeRepo, fakeRepo{"app/__init__.py": "", "app/models.py": "class Any:\n    def save(self): pass\n"})
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "a repository class named Any",
			path: "app/use.py",
			code: "from app import models\n\n\ndef run(item: models.Any):\n    item.save()\n",
			keep: []site{{"app/models.py", 2, "save"}}, reject: []site{pyPanelSave, pyDraftSave},
		},
	})
}

func TestReceivers_GoCallResults(t *testing.T) {
	// A variable is typed by the result of the function it is assigned
	// from, by position, as Go types it. A method of an outside type has an
	// unknown result.
	repo := with(goScopeRepo, fakeRepo{
		"app/make.go": "package app\n\nfunc Both() (*Store, *Server) {\n\treturn nil, nil\n}\n\n" +
			"type Factory struct{}\n\nfunc (fc *Factory) Build() *Server {\n\treturn nil\n}\n\n" +
			"func (ck *Clock) NewTimer() *Clock {\n\treturn ck\n}\n",
	})
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "results by position",
			path: "app/use.go",
			code: "package app\n\nfunc Run() {\n\tst, sv := Both()\n\tst.Load()\n\tsv.Stop()\n}\n",
			keep: []site{storeLoad, serverStop}, reject: []site{serverLoad, storeStop},
		},
		{
			name: "a method's result",
			path: "app/use.go",
			code: "package app\n\nimport \"bytes\"\n\nfunc Run(bf *bytes.Buffer, sv *Server) {\n\tsv.Stop()\n\tres := bf.Build()\n\tres.Load()\n}\n",
			keep: []site{serverStop}, reject: []site{storeStop, storeLoad, serverLoad},
		},
		{
			name: "a parameter named like a function",
			path: "app/use.go",
			code: "package app\n\nfunc newStore() *Store {\n\treturn nil\n}\n\nfunc Run(newStore func() *Server, st *Store) {\n\tst.Stop()\n\tsv := newStore()\n\tsv.Load()\n}\n",
			keep: []site{storeStop, serverLoad}, reject: []site{serverStop, storeLoad},
		},
		{
			name: "a local named like a package",
			path: "app/use.go",
			code: "package app\n\nimport \"time\"\n\nfunc Run(sv *Server) {\n\t_ = time.Now()\n\tsv.Stop()\n\ttime := Clock{}\n\ttm := time.NewTimer()\n\ttm.Tick()\n}\n",
			keep: []site{serverStop, clockTick}, reject: []site{storeStop},
		},
		{
			name: "a package-level var leaves a local be",
			path: "app/use.go",
			code: "package app\n\nfunc Make() (*Server, *Store) {\n\treturn nil, nil\n}\n\nfunc Run() {\n\tsv, _ := Make()\n\tsv.Stop()\n}\n\nvar st, sv = Both()\n",
			keep: []site{serverStop}, reject: []site{storeStop},
		},
		{
			name: "a comment among the variables",
			path: "app/use.go",
			code: "package app\n\nfunc Run() {\n\tst, /* main */ sv := Both()\n\tst.Load()\n\tsv.Stop()\n}\n",
			keep: []site{storeLoad, serverStop}, reject: []site{serverLoad, storeStop},
		},
		{
			name: "a comment among the results",
			path: "app/use.go",
			code: "package app\n\nfunc twin() (*Store, /* fallback */ *Server) {\n\treturn nil, nil\n}\n\nfunc Run() {\n\t_, sv := twin()\n\tsv.Stop()\n}\n",
			keep: []site{serverStop}, reject: []site{storeStop},
		},
		{
			name: "a parameter named like a package",
			path: "app/use.go",
			code: "package app\n\nimport \"time\"\n\nfunc Run(time *Clock, sv *Server) {\n\tsv.Stop()\n\ttm := time.NewTimer()\n\ttm.Tick()\n}\n",
			keep: []site{serverStop, clockTick}, reject: []site{storeStop},
		},
	})
}

func TestReceivers_GoAliases(t *testing.T) {
	// A type alias is its target: its methods are the target's, and
	// those declared on the alias. An alias of an interface, or of a
	// type outside the repository, is as its target is: error has no
	// Load, an interface's Load is its declaration's and what implements
	// it.
	repo := with(goScopeRepo, fakeRepo{
		"app/alias.go": "package app\n\nimport \"bytes\"\n\ntype Alias = Store\n\nfunc (al *Alias) Extra() {}\n\n" +
			"type Buf = bytes.Buffer\n\ntype Err = error\n\ntype Twice = Alias\n\nfunc (tw Twice) Deep() {}\n",
		"app/wrap.go": "package app\n\ntype Wrap = Server\n\nfunc (wr *Wrap) Extra() {}\n\ntype Own Store\n\nfunc (ow Own) Solo() {}\n",
	})
	aliasExtra, twiceDeep := site{"app/alias.go", 7, "Extra"}, site{"app/alias.go", 15, "Deep"}
	wrapExtra, ownSolo := site{"app/wrap.go", 5, "Extra"}, site{"app/wrap.go", 9, "Solo"}
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "an alias of a repository type",
			path: "app/use.go",
			code: "package app\n\nfunc Run(al *Alias) {\n\tal.Load()\n\tal.Extra()\n}\n",
			keep: []site{storeLoad, aliasExtra}, reject: []site{serverLoad, wrapExtra},
		},
		{
			name: "a method declared on an alias, called on its target",
			path: "app/use.go",
			code: "package app\n\nfunc Run(st *Store) {\n\tst.Extra()\n\tst.Deep()\n}\n",
			keep: []site{aliasExtra, twiceDeep}, reject: []site{wrapExtra},
		},
		{
			name: "a method declared on another alias of the target",
			path: "app/use.go",
			code: "package app\n\nfunc Run(tw Twice) {\n\ttw.Extra()\n}\n",
			keep: []site{aliasExtra}, reject: []site{wrapExtra},
		},
		{
			name:   "a type defined from the target isn't it",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run(st *Store) {\n\tst.Solo()\n}\n",
			reject: []site{ownSolo},
		},
		{
			name: "an alias of an alias",
			path: "app/use.go",
			code: "package app\n\nfunc Run(tw Twice) {\n\ttw.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		},
		{
			name:   "an alias of a type outside the repository",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run(bf *Buf) {\n\tbf.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
		{
			name:   "an alias of an interface",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run(er Err) {\n\ter.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
	})
	t.Run("an embedded alias is its target's depth", func(t *testing.T) {
		// Outer embeds Alias (Store's Load, depth 1) and Mid, which embeds
		// Inner (Load at depth 2): Store's is the one called.
		repo := with(goScopeRepo, fakeRepo{
			"app/emb.go": "package app\n\ntype Inner struct{}\n\nfunc (in *Inner) Load() {}\n\ntype Mid struct {\n\tInner\n}\n\n" +
				"type Alias = Store\n\ntype Outer struct {\n\tAlias\n\tMid\n}\n",
		})
		runReceiverCases(t, repo, []receiverCase{{
			name: "outer", path: "app/use.go",
			code: "package app\n\nfunc Run(ou *Outer) {\n\tou.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{{"app/emb.go", 5, "Load"}, serverLoad},
		}})
	})
	t.Run("an alias of an interface is the interface", func(t *testing.T) {
		// Neither the alias nor its target declares Load: the interface's
		// is called, as on the target itself.
		repo := with(goScopeRepo, fakeRepo{
			"app/iface.go": "package app\n\ntype Loader interface{ Load() }\n\ntype Same = Loader\n\ntype Other Loader\n\ntype Again = Other\n",
		})
		runReceiverCases(t, repo, []receiverCase{
			{
				name: "of an interface", path: "app/use.go",
				code: "package app\n\nfunc Run(sm Same) {\n\tsm.Load()\n}\n",
				has:  []string{"app/types.go:5-5 Store.Load implements Loader.Load", "app/types.go:11-11 Server.Load implements Loader.Load"},
			},
			{
				name: "of a type defined from one", path: "app/use.go",
				code: "package app\n\nfunc Run(ag Again) {\n\tag.Load()\n}\n",
				has:  []string{"app/types.go:5-5 Store.Load implements Loader.Load", "app/types.go:11-11 Server.Load implements Loader.Load"},
			},
		})
	})
	t.Run("an alias of a struct literal", func(t *testing.T) {
		repo := with(goScopeRepo, fakeRepo{"app/lit.go": "package app\n\ntype Lit = struct {\n\tStore\n}\n"})
		runReceiverCases(t, repo, []receiverCase{{
			name: "embedded", path: "app/use.go",
			code: "package app\n\nfunc Run(lt Lit) {\n\tlt.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		}})
	})
	t.Run("a long chain of aliases isn't an embedding", func(t *testing.T) {
		// Outer embeds A0 (= A1 = ... = Store, Load at depth 1) and Mid,
		// which embeds Inner (Load at depth 2). Past the alias budget the
		// chain can't be told: Store's Load is kept.
		var b strings.Builder
		b.WriteString("package app\n\ntype Inner struct{}\n\nfunc (in *Inner) Load() {}\n\ntype Mid struct {\n\tInner\n}\n\n" +
			"type Outer struct {\n\tA0\n\tMid\n}\n")
		for i := range 13 {
			fmt.Fprintf(&b, "\ntype A%d = A%d\n", i, i+1)
		}
		b.WriteString("\ntype A13 = Store\n")
		repo := fakeRepo{
			"go.mod":       "module example.com/m\n",
			"app/types.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {}\n",
			"app/emb.go":   b.String(),
		}
		runReceiverCases(t, repo, []receiverCase{{
			name: "outer", path: "app/use.go",
			code: "package app\n\nfunc Run(ou *Outer) {\n\tou.Load()\n}\n",
			keep: []site{storeLoad},
		}})
	})
	t.Run("a chain of aliases as long as the budget", func(t *testing.T) {
		// Six alias edges, the last to a struct literal embedding Store:
		// the search ends with nothing left to follow.
		var b strings.Builder
		b.WriteString("package app\n")
		for i := range 5 {
			fmt.Fprintf(&b, "\ntype B%d = B%d\n", i, i+1)
		}
		b.WriteString("\ntype B5 = Last\n\ntype Last = struct {\n\tStore\n}\n")
		repo := with(goScopeRepo, fakeRepo{"app/chain.go": b.String()})
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/use.go",
			code: "package app\n\nfunc Run(bb B0) {\n\tbb.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		}})
	})
	t.Run("an alias of a parenthesized struct literal", func(t *testing.T) {
		repo := with(goScopeRepo, fakeRepo{"app/lit.go": "package app\n\ntype Lit = (struct {\n\tStore\n})\n"})
		runReceiverCases(t, repo, []receiverCase{{
			name: "embedded", path: "app/use.go",
			code: "package app\n\nfunc Run(lt Lit) {\n\tlt.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		}})
	})
	t.Run("a comment in the parentheses of a struct literal", func(t *testing.T) {
		repo := with(goScopeRepo, fakeRepo{"app/lit.go": "package app\n\ntype Lit = (/* docs */ struct {\n\tStore\n})\n"})
		runReceiverCases(t, repo, []receiverCase{{
			name: "embedded", path: "app/use.go",
			code: "package app\n\nfunc Run(lt Lit) {\n\tlt.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		}})
	})
	t.Run("another package's alias of the name", func(t *testing.T) {
		// package app_test's Thing isn't package app's, whose alias
		// declares Extra.
		repo := fakeRepo{
			"go.mod":             "module example.com/m\n",
			"app/thing.go":       "package app\n\ntype Thing struct{}\n\ntype Alias = Thing\n\nfunc (al Alias) Extra() {}\n",
			"app/helper_test.go": "package app_test\n\ntype Thing struct{}\n",
		}
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/x_test.go",
			code:   "package app_test\n\nfunc run() {\n\tx := Thing{}\n\tx.Extra()\n}\n",
			reject: []site{{"app/thing.go", 7, "Extra"}},
		}})
	})
	t.Run("an alias in an ignored file, there", func(t *testing.T) {
		// Go leaves _draft.go out, but reviewed, its alias's methods are
		// Thing's there, wherever Thing is declared.
		for _, name := range []string{"app/_draft.go", "app/.draft.go"} {
			repo := fakeRepo{"go.mod": "module example.com/m\n", "app/thing.go": "package app\n\ntype Thing struct{}\n"}
			runReceiverCases(t, repo, []receiverCase{{
				name: name, path: name,
				code: "package app\n\ntype Alias = Thing\n\nfunc (al Alias) Extra() {}\n\nfunc run() {\n\tx := Thing{}\n\tx.Extra()\n}\n",
				from: "func run",
				keep: []site{{name, 5, "Extra"}},
			}})
		}
	})
	t.Run("an alias in a file Go leaves out", func(t *testing.T) {
		for _, name := range []string{"app/_old.go", "app/.old.go"} {
			repo := fakeRepo{
				"go.mod":       "module example.com/m\n",
				"app/thing.go": "package app\n\ntype Thing struct{}\n",
				name:           "package app\n\ntype Alias = Thing\n\nfunc (al Alias) Extra() {}\n",
			}
			runReceiverCases(t, repo, []receiverCase{{
				name: name, path: "app/use.go",
				code:   "package app\n\nfunc run() {\n\tx := Thing{}\n\tx.Extra()\n}\n",
				reject: []site{{name, 5, "Extra"}},
			}})
		}
	})
	t.Run("callers", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod": "module example.com/m\n",
			"app/store.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {\n\t_ = 1\n}\n\n" +
				"type Cache struct{}\n\nfunc (ca *Cache) Load() {\n\t_ = 2\n}\n\ntype Alias = Store\n",
			"app/use.go": "package app\n\nfunc viaAlias(al *Alias) {\n\tal.Load()\n}\n",
		}
		assertCallers(t, repo, "app/store.go", "_ = 1", []string{"viaAlias calls Load"}, nil)
		assertCallers(t, repo, "app/store.go", "_ = 2", nil, []string{"viaAlias calls Load"})
	})
	t.Run("callers of a method declared on an alias", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod":       "module example.com/m\n",
			"app/store.go": "package app\n\ntype Store struct{}\n\ntype Cache struct{}\n\nfunc (ca *Cache) Extra() {\n\t_ = 2\n}\n",
			"app/alias.go": "package app\n\ntype Alias = Store\n\nfunc (al *Alias) Extra() {\n\t_ = 1\n}\n",
			"app/use.go":   "package app\n\nfunc viaStore(st *Store) {\n\tst.Extra()\n}\n\nfunc viaCache(ca *Cache) {\n\tca.Extra()\n}\n",
		}
		assertCallers(t, repo, "app/alias.go", "_ = 1", []string{"viaStore calls Extra"}, []string{"viaCache calls Extra"})
	})
}

func TestReceivers_GoDefinedTypes(t *testing.T) {
	// A type defined from another (type Report Base) has its own methods
	// and those its underlying struct's embedded fields promote, not
	// Base's own; from an interface, the interface's.
	repo := with(goScopeRepo, fakeRepo{
		"app/def.go": "package app\n\ntype Base struct {\n\tStore\n}\n\ntype Report Base\n\nfunc (rp Report) Load() {}\n\n" +
			"type Wrapped Base\n\ntype Again Report\n\ntype Paren (struct {\n\tStore\n})\n\n" +
			"type Noted (/* docs */ struct {\n\tStore\n})\n\ntype Level int\n\nfunc (lv Level) Load() {}\n",
	})
	levelLoad := site{"app/def.go", 25, "Load"}
	reportLoad := site{"app/def.go", 9, "Load"}
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "its own method",
			path: "app/use.go",
			code: "package app\n\nfunc Run(rp Report) {\n\trp.Load()\n}\n",
			keep: []site{reportLoad}, reject: []site{storeLoad, serverLoad},
		},
		{
			name: "promoted by its underlying struct",
			path: "app/use.go",
			code: "package app\n\nfunc Run(wr Wrapped) {\n\twr.Stop()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop},
		},
		{
			name: "defined from a defined type",
			path: "app/use.go",
			code: "package app\n\nfunc Run(ag Again) {\n\tag.Stop()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop},
		},
		{
			name: "a parenthesized struct",
			path: "app/use.go",
			code: "package app\n\nfunc Run(pr Paren) {\n\tpr.Stop()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop},
		},
		{
			name: "a comment in the parentheses",
			path: "app/use.go",
			code: "package app\n\nfunc Run(nt Noted) {\n\tnt.Stop()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop},
		},
		{
			name: "defined from a predeclared type",
			path: "app/use.go",
			code: "package app\n\nfunc Run(lv Level) {\n\tlv.Load()\n}\n",
			keep: []site{levelLoad}, reject: []site{storeLoad, serverLoad},
		},
	})
	t.Run("from the package's own type of a predeclared name", func(t *testing.T) {
		// type int struct{ Store } hides the predeclared int, in the file
		// or in another of the package: Report has what Store promotes,
		// and nothing else.
		for name, files := range map[string]fakeRepo{
			"another file":  {"app/def.go": "package app\n\ntype Report int\n", "app/int.go": "package app\n\ntype int struct {\n\tStore\n}\n"},
			"the same file": {"app/def.go": "package app\n\ntype Report int\n\ntype int struct {\n\tStore\n}\n"},
		} {
			t.Run(name, func(t *testing.T) {
				runReceiverCases(t, with(goScopeRepo, files), []receiverCase{{
					name: "use", path: "app/use.go",
					code: "package app\n\nfunc Run(rp Report) {\n\trp.Load()\n}\n",
					keep: []site{storeLoad}, reject: []site{serverLoad},
				}})
			})
		}
		t.Run("embedded beside a deeper method", func(t *testing.T) {
			repo := with(goScopeRepo, fakeRepo{
				"app/def.go": "package app\n\ntype Level int\n\ntype Mid struct {\n\tStore\n}\n\ntype Outer struct {\n\tLevel\n\tMid\n}\n",
				"app/int.go": "package app\n\ntype int struct{}\n",
			})
			runReceiverCases(t, repo, []receiverCase{{
				name: "use", path: "app/use.go",
				code: "package app\n\nfunc Run(ou *Outer) {\n\tou.Load()\n}\n",
				keep: []site{storeLoad}, reject: []site{serverLoad},
			}})
		})
		// Packages are checked as a linux/amd64 build takes their files:
		// int is Level's when a file of that build declares it, and Server's
		// Load, at depth 2, comes before Store's, at depth 3.
		def := "package app\n\ntype Level int\n\ntype Inner struct {\n\tStore\n}\n\n" +
			"type Mid struct {\n\tInner\n}\n\ntype Outer struct {\n\tLevel\n\tMid\n}\n"
		for name, tc := range map[string]struct {
			shadow       fakeRepo
			keep, reject site
		}{
			"another system's file":     {fakeRepo{"app/shadow_windows.go": "package app\n\ntype int struct {\n\tServer\n}\n"}, storeLoad, serverLoad},
			"another build line's file": {fakeRepo{"app/shadow.go": "//go:build windows\n\npackage app\n\ntype int struct {\n\tServer\n}\n"}, storeLoad, serverLoad},
			"a file Go leaves out":      {fakeRepo{"app/_shadow.go": "package app\n\ntype int struct {\n\tServer\n}\n"}, storeLoad, serverLoad},
			"a test file":               {fakeRepo{"app/shadow_test.go": "package app\n\ntype int struct {\n\tServer\n}\n"}, storeLoad, serverLoad},
			"the build's system's file": {fakeRepo{"app/shadow_linux.go": "package app\n\ntype int struct {\n\tServer\n}\n"}, serverLoad, storeLoad},
			"a cgo file":                {fakeRepo{"app/shadow.go": "package app\n\nimport \"C\"\n\ntype int struct {\n\tServer\n}\n"}, serverLoad, storeLoad},
			"a +build line Go ignores":  {fakeRepo{"app/shadow.go": "// +build windows\npackage app\n\ntype int struct {\n\tServer\n}\n"}, serverLoad, storeLoad},
		} {
			t.Run(name, func(t *testing.T) {
				runReceiverCases(t, with(goScopeRepo, with(fakeRepo{"app/def.go": def}, tc.shadow)), []receiverCase{{
					name: "use", path: "app/use.go",
					code: "package app\n\nfunc Run(ou *Outer) {\n\tou.Load()\n}\n",
					keep: []site{tc.keep}, reject: []site{tc.reject},
				}})
			})
		}
		t.Run("a changed file another build takes", func(t *testing.T) {
			// Checked with the files its build, Windows, takes: there int
			// is Level's, and Server's Load comes first.
			repo := with(goScopeRepo, fakeRepo{
				"app/def_windows.go":    def,
				"app/shadow_windows.go": "package app\n\ntype int struct {\n\tServer\n}\n",
			})
			runReceiverCases(t, repo, []receiverCase{{
				name: "use", path: "app/use_windows.go",
				code:   "package app\n\nfunc Run(ou *Outer, st *Store) {\n\tst.Stop()\n\tou.Load()\n}\n",
				keep:   []site{storeStop, serverLoad},
				reject: []site{storeLoad},
			}})
		})
		t.Run("an interface", func(t *testing.T) {
			repo := with(goScopeRepo, fakeRepo{
				"app/def.go": "package app\n\ntype Report int\n",
				"app/int.go": "package app\n\ntype int interface{ Load() }\n",
			})
			runReceiverCases(t, repo, []receiverCase{{
				name: "use", path: "app/use.go",
				code: "package app\n\nfunc Run(rp Report) {\n\trp.Load()\n}\n",
				has:  []string{"app/types.go:5-5 Store.Load implements int.Load", "app/types.go:11-11 Server.Load implements int.Load"},
			}})
		})
	})
	t.Run("an underlying type seven definitions away", func(t *testing.T) {
		// D0's underlying type, an interface, is seven edges away: Outer
		// has its Load at depth 1, before Store's at depth 2.
		var b strings.Builder
		b.WriteString("package app\n\ntype Loader interface{ Load() }\n")
		for i := range 6 {
			fmt.Fprintf(&b, "\ntype D%d D%d\n", i, i+1)
		}
		b.WriteString("\ntype D6 Loader\n\ntype Mid struct {\n\tStore\n}\n\ntype Outer struct {\n\tD0\n\tMid\n}\n")
		repo := with(goScopeRepo, fakeRepo{"app/chain.go": b.String()})
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/use.go",
			code: "package app\n\nfunc Run(ou Outer) {\n\tou.Load()\n}\n",
			has:  []string{"app/types.go:5-5 Store.Load implements Loader.Load", "app/types.go:11-11 Server.Load implements Loader.Load"},
		}})
	})
	t.Run("from an interface", func(t *testing.T) {
		repo := with(goScopeRepo, fakeRepo{"app/def.go": "package app\n\ntype Loader interface{ Load() }\n\ntype Iface Loader\n\ntype MyErr error\n"})
		runReceiverCases(t, repo, []receiverCase{
			{
				name: "any type's", path: "app/use.go",
				code: "package app\n\nfunc Run(ic Iface) {\n\tic.Load()\n}\n",
				has:  []string{"app/types.go:5-5 Store.Load implements Loader.Load", "app/types.go:11-11 Server.Load implements Loader.Load"},
			},
			{
				name: "a predeclared interface", path: "app/use.go",
				code:   "package app\n\nfunc Run(me MyErr) {\n\tme.Load()\n}\n",
				reject: []site{storeLoad, serverLoad},
			},
		})
	})
	t.Run("callers", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod": "module example.com/m\n",
			"app/store.go": "package app\n\ntype Base struct{}\n\ntype Report Base\n\nfunc (rp Report) Load() {\n\t_ = 1\n}\n\n" +
				"type Server struct{}\n\nfunc (sv *Server) Load() {\n\t_ = 2\n}\n",
			"app/use.go": "package app\n\nfunc viaReport(rp Report) {\n\trp.Load()\n}\n",
		}
		assertCallers(t, repo, "app/store.go", "_ = 1", []string{"viaReport calls Load"}, nil)
		assertCallers(t, repo, "app/store.go", "_ = 2", nil, []string{"viaReport calls Load"})
	})
}

func TestReceivers_GoNew(t *testing.T) {
	// new(T) is a *T, unless new or T names a parameter or local there:
	// then it's what that is, as Go types it, and a value isn't a type.
	runReceiverCases(t, goScopeRepo, []receiverCase{
		{
			name: "new of a type",
			path: "app/use.go",
			code: "package app\n\nfunc Run() {\n\tst := new(Store)\n\tst.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		},
		{
			name: "a package-level var",
			path: "app/use.go",
			code: "package app\n\nvar st = new(Store)\n\nfunc Run() {\n\tst.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		},
		{
			name: "a parameter named new",
			path: "app/use.go",
			code: "package app\n\nfunc Run(new func(any) *Server) {\n\tst := new(Store)\n\tst.Load()\n}\n",
			keep: []site{serverLoad}, reject: []site{storeLoad},
		},
		{
			name: "a function named new",
			path: "app/use.go",
			code: "package app\n\nfunc new(any) *Server {\n\treturn nil\n}\n\nfunc Run() {\n\tst := new(Store)\n\tst.Load()\n}\n",
			from: "func Run",
			keep: []site{serverLoad}, reject: []site{storeLoad},
		},
		{
			name:   "new of a value named like a type",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run(Store *Server) {\n\tst := new(Store)\n\tst.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
		{
			name:   "new of a field",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run(opts struct{ Store *Server }) {\n\tst := new(opts.Store)\n\tst.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
		{
			name:   "new of a value from outside the repository",
			path:   "app/use.go",
			code:   "package app\n\nimport \"example.org/ext\"\n\nfunc Run() {\n\tst := new(ext.Default)\n\tst.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
		{
			name:   "new of a type parameter",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run[Store interface{ Load() }]() {\n\tst := new(Store)\n\tst.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
		{
			name:   "new of a pointer",
			path:   "app/use.go",
			code:   "package app\n\nfunc Run() {\n\tst := new(*Store)\n\tst.Load()\n}\n",
			reject: []site{storeLoad, serverLoad},
		},
	})
	t.Run("a new in a file Go leaves out", func(t *testing.T) {
		for _, name := range []string{"app/_old.go", "app/.old.go"} {
			repo := with(goScopeRepo, fakeRepo{name: "package app\n\nfunc new(any) *Server {\n\treturn nil\n}\n"})
			runReceiverCases(t, repo, []receiverCase{{
				name: name, path: "app/use.go",
				code: "package app\n\nfunc Run() {\n\tst := new(Store)\n\tst.Load()\n}\n",
				keep: []site{storeLoad}, reject: []site{serverLoad},
			}})
		}
	})
	t.Run("a new an ignored file declares, there", func(t *testing.T) {
		// Go leaves _draft.go out, but its own new still hides the builtin:
		// it's checked with the files every build takes.
		for _, name := range []string{"app/_draft.go", "app/.draft.go"} {
			runReceiverCases(t, goScopeRepo, []receiverCase{{
				name: name, path: name,
				code: "package app\n\nfunc new(any) *Server {\n\treturn nil\n}\n\nfunc Run() {\n\tst := new(Store)\n\tst.Load()\n}\n",
				from: "func Run",
				keep: []site{serverLoad}, reject: []site{storeLoad},
			}})
		}
	})
	t.Run("an external test package's new", func(t *testing.T) {
		repo := with(goScopeRepo, fakeRepo{"app/new_test.go": "package app_test\n\nfunc new(any) {}\n"})
		runReceiverCases(t, repo, []receiverCase{{
			name: "use", path: "app/use.go",
			code: "package app\n\nfunc Run() {\n\tst := new(Store)\n\tst.Load()\n}\n",
			keep: []site{storeLoad}, reject: []site{serverLoad},
		}})
	})
	t.Run("callers", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod":       "module example.com/m\n",
			"app/store.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {\n\t_ = 1\n}\n",
			"app/use.go":   "package app\n\nfunc viaNew() {\n\tst := new(Store)\n\tst.Load()\n}\n",
		}
		assertCallers(t, repo, "app/store.go", "_ = 1", []string{"viaNew calls Load"}, nil)
	})
}

func TestReceivers_TSCallResults(t *testing.T) {
	repo := with(tsScopeRepo, fakeRepo{
		"src/make.ts": "import { Panel, Draft } from './types';\n\nexport function either(): Panel | Draft {\n  return new Panel();\n}\n" +
			"export function later(): Promise<Panel> {\n  return Promise.resolve(new Panel());\n}\n" +
			"export class Shop {\n  build(): Panel {\n    return new Panel();\n  }\n}\n",
	})
	const imp = "import { Panel, Draft } from './types';\nimport { either, later, Shop } from './make';\n\n"
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "a union result",
			path: "src/use.ts",
			code: imp + "export function run() {\n  const item = either();\n  item.save();\n}\n",
			keep: []site{panelSave, draftSave},
		},
		{
			name:   "a promise isn't its value",
			path:   "src/use.ts",
			code:   imp + "export function run() {\n  const item = later();\n  item.save();\n}\n",
			reject: []site{panelSave, draftSave},
		},
		{
			name: "a method's result",
			path: "src/use.ts",
			code: imp + "export function run(shop: any, other: Panel) {\n  other.close();\n  const item = shop.build();\n  item.save();\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
	})
}

func TestReceivers_PyCallResults(t *testing.T) {
	repo := with(pyScopeRepo, fakeRepo{
		"app/make.py": "from app.types import Panel, Draft\n\n\ndef either() -> Panel | Draft:\n    return Panel()\n\n\n" +
			"class Shop:\n    def build(self) -> Panel:\n        return Panel()\n",
	})
	const imp = "from app.types import Panel, Draft\nfrom app.make import either\n\n\n"
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "a union result",
			path: "app/use.py",
			code: imp + "def run():\n    item = either()\n    item.save()\n",
			keep: []site{pyPanelSave, pyDraftSave},
		},
		{
			name: "a method's result",
			path: "app/use.py",
			code: imp + "def run(shop, other: Panel):\n    other.close()\n    item = shop.build()\n    item.save()\n",
			keep: []site{pyPanelClose, pyPanelSave, pyDraftSave}, reject: []site{pyDraftClose},
		},
	})
}

func TestReceivers_Outside(t *testing.T) {
	// A type named like a builtin is the repository's when the file, or
	// its Go package, declares it. Go's error has no method but Error.
	goRepo := with(goScopeRepo, fakeRepo{
		"app/errors.go": "package app\n\ntype Error struct{}\n\nfunc (er *Error) Unwrap() error { return nil }\n\n" +
			"type AppError struct{}\n\nfunc (ae *AppError) Unwrap() error { return nil }\n",
	})
	errorUnwrap, appErrorUnwrap := site{"app/errors.go", 5, "Unwrap"}, site{"app/errors.go", 9, "Unwrap"}
	runReceiverCases(t, goRepo, []receiverCase{
		{
			name: "a Go type named Error",
			path: "app/use.go",
			code: "package app\n\nfunc Run(er *Error) {\n\ter.Unwrap()\n}\n",
			keep: []site{errorUnwrap}, reject: []site{appErrorUnwrap},
		},
		{
			name: "Go's error",
			path: "app/use.go",
			code: "package app\n\nfunc Run(err error, sv *Server) {\n\tsv.Stop()\n\t_ = err.Unwrap()\n}\n",
			keep: []site{serverStop}, reject: []site{storeStop, errorUnwrap, appErrorUnwrap},
		},
	})
	runReceiverCases(t, tsScopeRepo, []receiverCase{
		{
			name: "a TypeScript class named like a builtin",
			path: "src/use.ts",
			code: "import { Panel, Draft } from './types';\n\nexport class Signal {\n  save() {}\n}\n\n" +
				"export function run(sg: Signal) {\n  sg.save();\n}\n",
			from: "export function run",
			keep: []site{{"src/use.ts", 4, "save"}}, reject: []site{panelSave, draftSave},
		},
	})
	runReceiverCases(t, pyScopeRepo, []receiverCase{
		{
			name: "a Python class named like a builtin",
			path: "app/use.py",
			code: "from app.types import Panel, Draft\n\n\nclass Field:\n    def save(self): pass\n\n\n" +
				"def run(fd: Field):\n    fd.save()\n",
			from: "def run",
			keep: []site{{"app/use.py", 5, "save"}}, reject: []site{pyPanelSave, pyDraftSave},
		},
	})
}

func TestReceivers_GoChains(t *testing.T) {
	// A struct's own method hides the ones it embeds. One that only an
	// embedded interface has is the interface's, and what implements it. A type defined from another
	// has none of its methods (TestReceivers_GoDefinedTypes). An alias is
	// its target (TestReceivers_GoAliases).
	repo := with(goScopeRepo, fakeRepo{
		"app/chain.go": "package app\n\ntype Loader interface{ Fetch() }\n\ntype FileLoader struct{}\n\nfunc (fl *FileLoader) Fetch() {}\n\n" +
			"type NetLoader struct{}\n\nfunc (nl *NetLoader) Fetch() {}\n",
	})
	fileFetch, netFetch := site{"app/chain.go", 7, "Fetch"}, site{"app/chain.go", 11, "Fetch"}
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "an embedded interface's method",
			path: "app/use.go",
			code: "package app\n\ntype Service struct {\n\tLoader\n}\n\nfunc Run(sv *Service, st *Store) {\n\tst.Stop()\n\tsv.Fetch()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop},
			has: []string{"app/chain.go:7-7 FileLoader.Fetch implements Loader.Fetch", "app/chain.go:11-11 NetLoader.Fetch implements Loader.Fetch"},
		},
		{
			name: "an override of an embedded interface's method",
			path: "app/use.go",
			code: "package app\n\ntype Service struct {\n\tLoader\n}\n\nfunc (sv *Service) Fetch() {}\n\nfunc Run(sv *Service) {\n\tsv.Fetch()\n}\n",
			from: "func Run",
			keep: []site{{"app/use.go", 7, "Fetch"}}, reject: []site{fileFetch, netFetch},
		},
		{
			name: "an alias",
			path: "app/use.go",
			code: "package app\n\ntype Cache = Store\n\nfunc Run(ca *Cache, st *Store) {\n\tst.Stop()\n\tca.Load()\n}\n",
			keep: []site{storeStop, storeLoad}, reject: []site{serverStop, serverLoad},
		},
		{
			name: "a type defined from another",
			path: "app/use.go",
			code: "package app\n\ntype Cache Store\n\nfunc Run(ca *Cache, st *Store) {\n\tst.Stop()\n\tca.Load()\n}\n",
			keep: []site{storeStop}, reject: []site{serverStop, storeLoad, serverLoad}, // Store's methods aren't Cache's
		},
		{
			name:   "a field holding a function",
			path:   "app/use.go",
			code:   "package app\n\nfunc Tick() {}\n\ntype Hooks struct {\n\tTick func()\n}\n\nfunc Run(hk *Hooks) {\n\thk.Tick()\n}\n",
			from:   "func Run",
			reject: []site{{"app/use.go", 3, "Tick"}, clockTick}, // a field, not a function
		},
	})
	// Two types of one name, through a dot import: a nearer type's method
	// hides both.
	dotted := fakeRepo{
		"go.mod":       "module example.com/m\n",
		"lib/store.go": "package lib\n\ntype Base struct{}\n\nfunc (bs *Base) Load() {}\n\ntype Store struct {\n\tBase\n}\n",
		"alt/store.go": "package alt\n\ntype Store struct{}\n\nfunc (st *Store) Load() {}\n",
	}
	runReceiverCases(t, dotted, []receiverCase{
		{
			// A nearer type's method hides both declarations' past it.
			name: "an override before a type name with two declarations",
			path: "app/use.go",
			code: "package app\n\nimport (\n\t. \"example.com/m/alt\"\n\t. \"example.com/m/lib\"\n)\n\ntype Wrap struct {\n\tStore\n}\n\nfunc (w *Wrap) Load() {}\n\n" +
				"func Run(w *Wrap) {\n\tw.Load()\n}\n",
			from: "func Run",
			keep: []site{{"app/use.go", 12, "Load"}}, reject: []site{{"lib/store.go", 5, "Load"}, {"alt/store.go", 5, "Load"}},
		},
	})
}

func TestReceivers_TSChains(t *testing.T) {
	const imp = "import { Panel, Draft } from './types';\n\n"
	runReceiverCases(t, tsScopeRepo, []receiverCase{
		{
			name: "a mixin's base",
			path: "src/use.ts",
			code: imp + "function Mixin(base: any) {\n  return base;\n}\n\nexport class Board extends Mixin(Panel) {\n" +
				"  run(other: Panel) {\n    other.close();\n    this.save();\n  }\n}\n",
			keep: []site{panelClose, panelSave, draftSave}, reject: []site{draftClose},
		},
		{
			name: "a namespace's class as base",
			path: "src/use.ts",
			code: "import * as types from './types';\n\nexport class Board extends types.Panel {\n  run() {\n    this.save();\n  }\n}\n",
			keep: []site{panelSave}, reject: []site{draftSave},
		},
		{
			// An abstract method is a subclass's: Panel and Draft don't
			// extend Base, so their save isn't it.
			name: "an abstract method",
			path: "src/use.ts",
			code: imp + "export abstract class Base {\n  abstract save(): void;\n\n  run(other: Panel) {\n    other.close();\n    this.save();\n  }\n}\n",
			keep: []site{panelClose}, reject: []site{panelSave, draftSave, draftClose},
		},
		{
			name: "a field holding a function",
			path: "src/use.ts",
			code: imp + "export function check() {}\n\nexport class Form {\n  check = check;\n\n  run() {\n    this.check();\n  }\n}\n",
			from: "  run()",
			keep: []site{{"src/use.ts", 3, "check"}},
		},
	})
}

func TestReceivers_PyChains(t *testing.T) {
	// With more than one base, Python's lookup order (C3) isn't followed:
	// every base's method counts. A base that can't be read, or
	// __getattr__, may supply any method.
	repo := with(pyScopeRepo, fakeRepo{
		"app/mro.py": "class Root:\n    def load(self): pass\n\n\nclass Left(Root):\n    pass\n\n\nclass Right:\n    def load(self): pass\n\n\n" +
			"class Child(Left, Right):\n    pass\n\n\nclass Other:\n    def load(self): pass\n\n\nclass Mid(Child):\n    def load(self): pass\n\n\n" +
			"class Leaf(Mid):\n    pass\n\n\nclass Both(Left, Right):\n    def load(self): pass\n",
		"app/repo.py": "from typing import Generic, TypeVar\n\nTT = TypeVar(\"TT\")\n\n\nclass BaseRepo(Generic[TT]):\n    def save(self): pass\n\n\n" +
			"class UserRepo(BaseRepo[int]):\n    pass\n",
		"app/vl.py": "def validate(): pass\n",
	})
	const imp = "from app.types import Panel, Draft\n\n\n"
	runReceiverCases(t, repo, []receiverCase{
		{
			name: "multiple bases",
			path: "app/use.py",
			code: "from app.mro import Child\n\n\ndef run(ch: Child):\n    ch.load()\n",
			keep: []site{{"app/mro.py", 2, "load"}, {"app/mro.py", 10, "load"}}, reject: []site{{"app/mro.py", 18, "load"}},
		},
		{
			// A class comes before its bases in any lookup order: its own
			// method, or a nearer single-base class's, hides the bases'
			// past it.
			name: "an override before multiple bases",
			path: "app/use.py",
			code: "from app.mro import Mid\n\n\ndef run(md: Mid):\n    md.load()\n",
			keep: []site{{"app/mro.py", 22, "load"}}, reject: []site{{"app/mro.py", 2, "load"}, {"app/mro.py", 10, "load"}},
		},
		{
			name: "an inherited override before multiple bases",
			path: "app/use.py",
			code: "from app.mro import Leaf\n\n\ndef run(lf: Leaf):\n    lf.load()\n",
			keep: []site{{"app/mro.py", 22, "load"}}, reject: []site{{"app/mro.py", 2, "load"}, {"app/mro.py", 10, "load"}},
		},
		{
			name: "an override in the class with multiple bases",
			path: "app/use.py",
			code: "from app.mro import Both\n\n\ndef run(bt: Both):\n    bt.load()\n",
			keep: []site{{"app/mro.py", 30, "load"}}, reject: []site{{"app/mro.py", 2, "load"}, {"app/mro.py", 10, "load"}},
		},
		{
			name: "a generic base",
			path: "app/use.py",
			code: "from app.repo import UserRepo\n\n\ndef run(rp: UserRepo):\n    rp.save()\n",
			keep: []site{{"app/repo.py", 7, "save"}}, reject: []site{pyPanelSave, pyDraftSave},
		},
		{
			name: "a base that can't be read",
			path: "app/use.py",
			code: imp + "class Board(make_base()):\n    pass\n\n\ndef run(bd: Board, other: Draft):\n    other.save()\n    bd.close()\n",
			from: "def run",
			keep: []site{pyDraftSave, pyPanelClose, pyDraftClose}, reject: []site{pyPanelSave},
		},
		{
			name: "__getattr__",
			path: "app/use.py",
			code: imp + "class Proxy:\n    def __getattr__(self, name):\n        return None\n\n\ndef run(px: Proxy, other: Draft):\n    other.save()\n    px.close()\n",
			from: "def run",
			keep: []site{pyDraftSave, pyPanelClose, pyDraftClose}, reject: []site{pyPanelSave},
		},
		{
			name: "a field holding a function",
			path: "app/use.py",
			code: imp + "from app.vl import validate\n\n\nclass Form:\n    def __init__(self):\n        self.validate = validate\n\n" +
				"    def run(self, other: Panel):\n        other.close()\n        self.validate()\n",
			from: "    def run",
			keep: []site{pyPanelClose, {"app/vl.py", 1, "validate"}}, reject: []site{pyDraftClose},
		},
		{
			// One assignment can't be told: the field may hold anything,
			// not only the other one's Panel, so its type is unknown and
			// no save is shown, as with y.make() alone.
			name: "a field with an assignment that can't be resolved",
			path: "app/use.py",
			code: imp + "class Form:\n    def __init__(self):\n        self.s = Panel()\n\n    def reset(self, y):\n        self.s = y.make()\n\n" +
				"    def run(self, other: Draft):\n        other.close()\n        self.s.save()\n",
			from: "    def run",
			keep: []site{pyDraftClose}, reject: []site{pyPanelClose, pyPanelSave, pyDraftSave},
		},
		{
			name: "a field with every assignment resolved",
			path: "app/use.py",
			code: imp + "class Form:\n    def __init__(self):\n        self.s = Panel()\n\n    def reset(self):\n        self.s = Panel()\n\n" +
				"    def run(self, other: Draft):\n        other.close()\n        self.s.save()\n",
			from: "    def run",
			keep: []site{pyDraftClose, pyPanelSave}, reject: []site{pyPanelClose, pyDraftSave},
		},
	})
}

// assertCallers changes the line of path holding changed, and checks which
// functions are shown calling it: "viaStore calls Load".
func assertCallers(t *testing.T, repo fakeRepo, path, changed string, keep, reject []string) {
	t.Helper()
	n := lineOf(t, repo[path], changed)
	got := strings.Join(labels(findRelated(t, repo, addDiff(repo, path, n, n), RelatedOptions{})), "\n")
	for _, k := range keep {
		assert.Contains(t, got, " "+k)
	}
	for _, r := range reject {
		assert.NotContains(t, got, " "+r)
	}
}

func TestReceivers_Callers(t *testing.T) {
	// A call reaches the changed method when the receiver's type finds it
	// first (its own type's, or the nearest supertype's), and in
	// TypeScript and Python when the receiver's type is a superclass of
	// the method's class: a value of the subclass may be behind it. A
	// receiver whose type can't be told (an interface literal) isn't one.
	t.Run("go", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod": "module example.com/m\n",
			"app/store.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {\n\t_ = 1\n}\n\n" +
				"type Cache struct {\n\tStore\n}\n\nfunc (ca *Cache) Load() {\n\t_ = 2\n}\n\ntype Mirror struct {\n\tStore\n}\n",
			"app/use.go": "package app\n\nfunc viaStore(st *Store) {\n\tst.Load()\n}\n\nfunc viaCache(ca *Cache) {\n\tca.Load()\n}\n\n" +
				"func viaMirror(mr *Mirror) {\n\tmr.Load()\n}\n\nfunc viaAny(v interface{ Load() }) {\n\tv.Load()\n}\n",
		}
		assertCallers(t, repo, "app/store.go", "_ = 1",
			[]string{"viaStore calls Load", "viaMirror calls Load"}, []string{"viaCache calls Load", "viaAny calls Load"})
	})
	t.Run("go, a composite literal names its type", func(t *testing.T) {
		repo := fakeRepo{
			"go.mod": "module example.com/m\n",
			"app/store.go": "package app\n\ntype Store struct{}\n\nfunc (st Store) Load() {\n\t_ = 1\n}\n\n" +
				"type Cache struct{}\n\nfunc (ca Cache) Load() {\n\t_ = 2\n}\n",
			"app/use.go": "package app\n\nfunc viaPointer() {\n\t(&Store{}).Load()\n}\n\nfunc viaValue() {\n\tStore{}.Load()\n}\n\n" +
				"func viaFields() {\n\t(Store{ }).Load()\n}\n\nfunc viaCache() {\n\t(&Cache{}).Load()\n}\n\n" +
				"type Box[T any] struct{}\n\nfunc (bx Box[T]) Load() {}\n\nfunc viaGeneric() {\n\t(&Box[int]{}).Load()\n}\n",
			"cmd/main.go": "package main\n\nimport \"example.com/m/app\"\n\nfunc viaPackage() {\n\t(&app.Store{}).Load()\n}\n\nfunc viaOtherPackage() {\n\t(&app.Cache{}).Load()\n}\n",
		}
		assertCallers(t, repo, "app/store.go", "_ = 1",
			[]string{"viaPointer calls Load", "viaValue calls Load", "viaFields calls Load", "viaPackage calls Load"},
			// A generic type isn't read from its literal: unknown, left out.
			[]string{"viaCache calls Load", "viaOtherPackage calls Load", "viaGeneric calls Load"})
	})
	tsRepo := fakeRepo{
		"src/types.ts": "export class Base {\n  load() {\n    return 1;\n  }\n}\nexport class Sub1 extends Base {\n  load() {\n    return 2;\n  }\n}\n" +
			"export class Sub2 extends Base {}\n",
		"src/use.ts": "import { Base, Sub1, Sub2 } from './types';\n\nexport function viaBase(bs: Base) {\n  bs.load();\n}\n" +
			"export function viaSub1(s1: Sub1) {\n  s1.load();\n}\nexport function viaSub2(s2: Sub2) {\n  s2.load();\n}\n",
	}
	t.Run("ts, a subclass's method", func(t *testing.T) {
		assertCallers(t, tsRepo, "src/types.ts", "return 2;",
			[]string{"viaBase calls load", "viaSub1 calls load"}, []string{"viaSub2 calls load"})
	})
	t.Run("ts, an overridden method", func(t *testing.T) {
		assertCallers(t, tsRepo, "src/types.ts", "return 1;",
			[]string{"viaBase calls load", "viaSub2 calls load"}, []string{"viaSub1 calls load"})
	})
	// A base is read however it's written: in JavaScript the
	// class_heritage's own expression (its grammar has no extends_clause),
	// past a comment, a namespace or parentheses. Other's load, which no
	// subclass inherits, isn't the call's, though where the base is ns's
	// the bare Base is Other: only the qualified lookup finds Base.
	for _, ext := range []string{".js", ".ts"} {
		for _, group := range []struct{ imports, subs string }{
			{"import { Base } from './base';", "Sub extends Base, NotedSub extends /* shared */ Base, ParenSub extends (Base)"},
			{"import { Other as Base } from './base';\nimport * as ns from './base';", "NsSub extends ns.Base, ParenNsSub extends (ns).Base"},
		} {
			sub := group.imports + "\n\n"
			var names, vias []string
			for decl := range strings.SplitSeq(group.subs, ", ") {
				sub += "export class " + decl + " {}\n"
				names = append(names, strings.Fields(decl)[0])
			}
			use := "import { " + strings.Join(names, ", ") + " } from './sub';\n"
			for _, name := range names {
				use += fmt.Sprintf("\nexport function via%s() {\n  const s = new %s();\n  s.load();\n}\n", name, name)
				vias = append(vias, "via"+name+" calls load")
			}
			repo := fakeRepo{
				"src/base" + ext: "export class Base {\n  load() {\n    return 1;\n  }\n}\n" +
					"export class Other {\n  load() {\n    return 2;\n  }\n}\n",
				"src/sub" + ext: sub,
				"src/use" + ext: use,
			}
			t.Run(ext+" "+names[0]+", an inherited method's callers", func(t *testing.T) {
				assertCallers(t, repo, "src/base"+ext, "return 1;", vias, nil)
				assertCallers(t, repo, "src/base"+ext, "return 2;", nil, vias)
			})
			t.Run(ext+" "+names[0]+", an inherited method's definition", func(t *testing.T) {
				for i, line := range strings.Split(use, "\n") {
					if strings.TrimSpace(line) != "s.load();" {
						continue
					}
					got := labels(findRelated(t, repo, addDiff(repo, "src/use"+ext, i+1, i+1), RelatedOptions{}))
					assert.Equal(t, []string{"src/base" + ext + ":2-4 definition of load"}, got, "line %d", i+1)
				}
			})
		}
	}
	t.Run("python, an overridden method", func(t *testing.T) {
		repo := fakeRepo{
			"app/types.py": "class Base:\n    def load(self):\n        return 1\n\n\nclass Sub1(Base):\n    def load(self):\n        return 2\n\n\n" +
				"class Sub2(Base):\n    pass\n",
			"app/use.py": "from app.types import Base, Sub1, Sub2\n\n\ndef via_base(bs: Base):\n    bs.load()\n\n\n" +
				"def via_sub1(s1: Sub1):\n    s1.load()\n\n\ndef via_sub2(s2: Sub2):\n    s2.load()\n",
		}
		assertCallers(t, repo, "app/types.py", "return 1",
			[]string{"via_base calls load", "via_sub2 calls load"}, []string{"via_sub1 calls load"})
	})
	// A class in a test file that declares the method itself: its own
	// calls reach its method, not the changed one.
	t.Run("python, a test class's own method", func(t *testing.T) {
		repo := fakeRepo{
			"app/store.py":      "class Store:\n    def provider(self):\n        return 1\n",
			"tests/test_a.py":   "from app.store import Store\n\n\ndef test_store():\n    st = Store()\n    st.provider()\n",
			"app/test_other.py": "class TestOther:\n    def provider(self, days):\n        return days\n\n    def test_days(self):\n        assert self.provider([]) == []\n",
		}
		assertCallers(t, repo, "app/store.py", "return 1",
			[]string{"test_store calls provider"}, []string{"test_days calls provider"})
	})
	// Rust values aren't typed and paths aren't resolved: only self. and
	// Self:: in the changed method's own file reach it: in its impl block,
	// or in another impl of Popup when the file is one module and the
	// impls name no path. Anything else is unknown, left out.
	rust := func(popup string) fakeRepo {
		return fakeRepo{
			"src/popup.rs": "pub struct Popup;\n\nimpl Popup {\n    pub fn render(&self) {\n        let _ = 1;\n    }\n}\n" + popup,
			"src/use.rs": "use crate::popup::Popup;\n\nfn via_path(p: &Popup) {\n    Popup::render(p);\n}\n\n" +
				"fn via_value(p: &Popup) {\n    p.render();\n}\n\nimpl Popup {\n    fn via_self(&self) {\n        self.render();\n    }\n}\n",
			"src/pane.rs": "pub struct Pane;\n\nimpl Pane {\n    pub fn render(&self) {}\n\n    fn paint(&self) {\n        self.render();\n    }\n}\n",
		}
	}
	others := []string{"via_path calls render", "via_value calls render", "via_self calls render", "paint calls render"}
	t.Run("rust, the method's own file", func(t *testing.T) {
		repo := rust("\nimpl Draw for Popup {\n    fn draw(&self) {\n        self.render();\n    }\n\n" +
			"    fn again(&self) {\n        Self::render(self);\n    }\n\n    fn named(&self) {\n        Popup::render(self);\n    }\n\n" +
			"    fn qualified(&self) {\n        <Popup as Draw>::render(self);\n    }\n\n" +
			"    fn bracketed(&self) {\n        <Popup>::render(self);\n    }\n\n    fn generic(&self) {\n        Popup::<u8>::render(self);\n    }\n\n" +
			"    fn module(&self) {\n        crate::popup::Popup::render(self);\n    }\n\n    fn bare(&self) {\n        render();\n    }\n\n" +
			"    fn field(&self) {\n        self.inner.render();\n    }\n\n    fn wrapped(&self) {\n        let _ = vec![Self::render(self)];\n    }\n}\n")
		assertCallers(t, repo, "src/popup.rs", "let _ = 1",
			[]string{"draw calls render", "again calls render"},
			// A local type Popup may shadow the owner's name.
			append([]string{"named calls render", "qualified calls render", "bracketed calls render", "generic calls render", "module calls render",
				"bare calls render", "field calls render", "wrapped calls render"}, others...))
	})
	t.Run("rust, the method's own impl block", func(t *testing.T) {
		popup := "pub struct Popup;\n\nimpl self::Popup {\n    pub fn render(&self) {\n        let _ = 1;\n    }\n\n" +
			"    fn draw(&self) {\n        self.render();\n    }\n\n    fn spaced(&self) {\n        Self /* the type */ :: render(self);\n    }\n\n" +
			"    fn module(&self) {\n        self /* the module */ :: render();\n    }\n\n" +
			"    fn shadowed(&self, other: &crate::other::Popup) {\n        type Popup = crate::other::Popup;\n        Popup::render(other);\n    }\n}\n\n" +
			"fn render() {}\n\n#[cfg(test)]\nmod tests {\n    use super::*;\n}\n"
		repo := fakeRepo{"src/popup.rs": popup}
		assertCallers(t, repo, "src/popup.rs", "let _ = 1",
			[]string{"draw calls render", "spaced calls render"}, []string{"module calls render", "shadowed calls render"})
	})
	// An inherent method comes before a trait's of the same name, and may
	// be declared in any file: a trait impl's method is unknown.
	trait := map[string]string{
		"src/popup.rs": "pub struct Popup;\n\nimpl Popup {\n    pub fn render(&self) {\n        let _ = 1;\n    }\n}\n\n" +
			"impl Draw for Popup {\n    fn render(&self) {\n        let _ = 2;\n    }\n\n    fn draw(&self) {\n        self.render();\n    }\n}\n",
	}
	t.Run("rust, a trait impl's method", func(t *testing.T) {
		assertCallers(t, fakeRepo(trait), "src/popup.rs", "let _ = 2", nil, []string{"draw calls render"})
	})
	t.Run("rust, an inherent method called from a trait impl", func(t *testing.T) {
		assertCallers(t, fakeRepo(trait), "src/popup.rs", "let _ = 1", []string{"draw calls render"}, nil)
	})
	// self.m() finds the first method whose self type fits, an inherent
	// one first at each step: an inherent method is shown reached only
	// when the caller takes self the same way. Self::m() is a path, where
	// inherent methods come first.
	t.Run("rust, how self is taken", func(t *testing.T) {
		repo := fakeRepo{
			"src/popup.rs": "pub struct Popup;\n\nimpl Popup {\n    pub fn render(&mut self) {\n        let _ = 1;\n    }\n\n" +
				"    fn show(&mut self) {\n        self.render();\n    }\n\n    fn peek(&self) {\n        self.render();\n    }\n\n" +
				"    fn take(self) {\n        self.render();\n    }\n\n    fn boxed(self: Box<Self>) {\n        self.render();\n    }\n}\n\n" +
				"impl Draw for Popup {\n    fn render(&self) {}\n\n    fn draw(&self) {\n        self.render();\n    }\n\n" +
				"    fn redraw(&mut self) {\n        self.render();\n    }\n\n    fn named(&self, other: &mut Self) {\n        Self::render(other);\n    }\n}\n\n" +
				"trait Draw {\n    fn render(&self);\n    fn draw(&self);\n    fn redraw(&mut self);\n    fn named(&self, other: &mut Self);\n}\n",
		}
		assertCallers(t, repo, "src/popup.rs", "let _ = 1",
			[]string{"show calls render", "redraw calls render", "named calls render"},
			[]string{"peek calls render", "take calls render", "boxed calls render", "draw calls render"})
	})
	t.Run("rust, comments in how self is taken", func(t *testing.T) {
		repo := fakeRepo{
			"src/popup.rs": "pub struct Popup;\n\nimpl Popup {\n    pub fn render(&mut/* exclusive */ self) {\n        let _ = 1;\n    }\n\n" +
				"    fn show(&mut /* note: mutable */ self) {\n        self.render();\n    }\n\n    fn peek(&self) {\n        self.render();\n    }\n}\n",
		}
		assertCallers(t, repo, "src/popup.rs", "let _ = 1", []string{"show calls render"}, []string{"peek calls render"})
	})
	t.Run("rust, an inline module", func(t *testing.T) {
		repo := rust("\nmod other {\n    pub struct Popup;\n\n    impl Popup {\n        pub fn render(&self) {}\n\n" +
			"        fn draw(&self) {\n            self.render();\n        }\n    }\n}\n")
		assertCallers(t, repo, "src/popup.rs", "let _ = 1", nil, append([]string{"draw calls render"}, others...))
	})
	t.Run("rust, an impl of another module's type", func(t *testing.T) {
		repo := rust("\nimpl crate::other::Popup {\n    fn draw(&self) {\n        self.render();\n    }\n}\n")
		assertCallers(t, repo, "src/popup.rs", "let _ = 1", nil, append([]string{"draw calls render"}, others...))
	})
	// A method call on a value of a known class reaches a top-level
	// TypeScript function only through a property holding it, and only
	// when the property's class's file or the caller's file imports the
	// function: a method or abstract method of its name can't hold it, and
	// a property set from elsewhere (opts.lockAll) is unknown.
	t.Run("ts, a class member named like a top-level function", func(t *testing.T) {
		repo := fakeRepo{
			"src/lock.ts":         "export function lockAll() {\n  return 1;\n}\n",
			"src/lock.service.ts": "export abstract class LockService {\n  abstract lockAll(): Promise<void>;\n}\n",
			"src/switcher.ts": "import { LockService } from './lock.service';\n\nexport class Switcher {\n" +
				"  constructor(private lockService: LockService) {}\n\n  viaAbstract() {\n    this.lockService.lockAll();\n  }\n}\n",
			"src/migrator.ts": "export class Migrator {\n  readonly lockAll: () => number;\n\n" +
				"  constructor(opts: { lockAll: () => number }) {\n    this.lockAll = opts.lockAll;\n  }\n\n" +
				"  viaProperty() {\n    return this.lockAll();\n  }\n}\n",
			"src/holder.ts": "import { lockAll } from './lock';\n\nexport class Holder {\n  lockAll = lockAll;\n\n" +
				"  viaImported() {\n    return this.lockAll();\n  }\n}\n",
			"src/runner.ts": "import { lockAll as lock } from './lock';\nimport { Migrator } from './migrator';\n\n" +
				"export function viaCallerImport() {\n  const m = new Migrator({ lockAll: lock });\n  return m.lockAll();\n}\n",
		}
		assertCallers(t, repo, "src/lock.ts", "return 1",
			[]string{"viaImported calls lockAll", "viaCallerImport calls lockAll"},
			[]string{"viaAbstract calls lockAll", "viaProperty calls lockAll"})
	})
	// A class of the same name in another module isn't the changed
	// method's class or one of its supertypes: its value can't reach the
	// method, while a value of the changed class or of its base still does.
	t.Run("python, a same-named class in another module", func(t *testing.T) {
		repo := fakeRepo{
			"app/__init__.py": "",
			"app/odds.py": "class Base:\n    def describe(self):\n        return 0\n\n\nclass Quota(Base):\n    def describe(self):\n        return 1\n\n\n" +
				"def via_own(q: Quota):\n    return q.describe()\n\n\ndef via_base(b: Base):\n    return b.describe()\n",
			"app/football.py": "class Quota:\n    def describe(self):\n        return 2\n\n\nclass Provider:\n    def __init__(self):\n" +
				"        self._last = Quota()\n\n    def via_other(self):\n        return self._last.describe()\n",
		}
		assertCallers(t, repo, "app/odds.py", "return 1",
			[]string{"via_own calls describe", "via_base calls describe"}, []string{"via_other calls describe"})
	})
	t.Run("ts, a same-named class in another module", func(t *testing.T) {
		repo := fakeRepo{
			"src/odds.ts": "export class Base {\n  describe() {\n    return 0;\n  }\n}\n\nexport class Quota extends Base {\n  describe() {\n    return 1;\n  }\n}\n\n" +
				"export function viaOwn(q: Quota) {\n  return q.describe();\n}\n\nexport function viaBase(b: Base) {\n  return b.describe();\n}\n",
			"src/football.ts": "class Quota {\n  describe() {\n    return 2;\n  }\n}\n\nexport class Provider {\n  private last = new Quota();\n\n" +
				"  viaOther() {\n    return this.last.describe();\n  }\n}\n",
		}
		assertCallers(t, repo, "src/odds.ts", "return 1",
			[]string{"viaOwn calls describe", "viaBase calls describe"}, []string{"viaOther calls describe"})
	})
	// A call on an abstract class's value reaches its subclasses' methods
	// (an Angular DI service: the abstract class is the token), not a
	// same-named method of a class outside its hierarchy.
	t.Run("ts, an abstract class's method", func(t *testing.T) {
		repo := fakeRepo{
			"src/abstractions/cipher.service.ts": "export abstract class CipherService {\n  abstract createWithServer(c: string): Promise<void>;\n}\n",
			"src/abstractions/sdk.service.ts":    "export abstract class SdkService {\n  abstract createWithServer(c: string): Promise<void>;\n}\n",
			"src/services/cipher.service.ts": "import { CipherService as CipherServiceAbstraction } from '../abstractions/cipher.service';\n\n" +
				"export class DefaultCipherService implements CipherServiceAbstraction {\n  async createWithServer(c: string) {\n    return;\n  }\n}\n",
			"src/services/sdk.service.ts": "import { SdkService } from '../abstractions/sdk.service';\n\n" +
				"export class DefaultSdkService implements SdkService {\n  async createWithServer(c: string) {\n    return;\n  }\n}\n",
			"src/form.ts": "import { CipherService } from './abstractions/cipher.service';\nimport { SdkService } from './abstractions/sdk.service';\n\n" +
				"export class Form {\n  constructor(\n    private cipherService: CipherService,\n    private sdk: SdkService,\n  ) {}\n\n" +
				"  viaCipher() {\n    return this.cipherService.createWithServer('a');\n  }\n\n" +
				"  viaSdk() {\n    return this.sdk.createWithServer('a');\n  }\n}\n",
		}
		assertCallers(t, repo, "src/services/sdk.service.ts", "return;",
			[]string{"viaSdk calls createWithServer"}, []string{"viaCipher calls createWithServer"})
	})
	// The types a class implements are its supertypes too, through any
	// number of implements: a value of one may be the class. A type name
	// with two declarations, one concrete and one only a signature, may be
	// either. An implements inside an extends expression is that class's.
	t.Run("ts, implemented types", func(t *testing.T) {
		repo := fakeRepo{
			"src/base.ts":    "export class Base {\n  load() {\n    return 0;\n  }\n}\n",
			"src/outer.ts":   "export abstract class Outer {\n  abstract load(): number;\n}\n",
			"src/mid.ts":     "import { Outer } from './outer';\n\nexport abstract class Mid implements Outer {\n  abstract load(): number;\n}\n",
			"lib/a/store.ts": "export abstract class Store {\n  abstract load(): number;\n}\n",
			"lib/b/store.ts": "export class Store {\n  load() {\n    return 2;\n  }\n}\n",
			"src/other.ts":   "export abstract class Other {\n  abstract load(): number;\n}\n",
			"src/impl.ts": "import { Base } from './base';\nimport { Mid } from './mid';\nimport { Store } from '../lib/a/store';\nimport { Other } from './other';\n\n" +
				"export class Impl extends (class implements Other {\n  load() {\n    return 3;\n  }\n}) implements Base, Mid, Store {\n" +
				"  load() {\n    return 1;\n  }\n}\n",
			"src/use.ts": "import { Base } from './base';\nimport { Outer } from './outer';\nimport { Other } from './other';\n\n" +
				"export function viaBase(b: Base) {\n  return b.load();\n}\n\nexport function viaOuter(o: Outer) {\n  return o.load();\n}\n\n" +
				"export function viaOther(o: Other) {\n  return o.load();\n}\n",
			"src/global.ts": "export function viaAmbiguous(s: Store) {\n  return s.load();\n}\n",
		}
		assertCallers(t, repo, "src/impl.ts", "return 1;",
			[]string{"viaBase calls load", "viaOuter calls load", "viaAmbiguous calls load"}, []string{"viaOther calls load"})
	})
	// In Python too, a method call doesn't reach a top-level function, on
	// a value of a known class (self, a typed parameter) or of an unknown
	// one (settings from a call). A module's function (routes.leagues,
	// under any alias) is a plain call, and so is a bare one.
	t.Run("python, a method named like a top-level function", func(t *testing.T) {
		repo := fakeRepo{
			"app/__init__.py": "",
			"app/routes.py":   "def leagues():\n    return 1\n",
			"app/config.py":   "class Settings:\n    def leagues(self):\n        return []\n\n\ndef get_settings():\n    return Settings()\n",
			"app/capture.py": "from app.config import Settings, get_settings\n\n\ndef via_unknown():\n    settings = get_settings()\n" +
				"    return settings.leagues()\n\n\ndef via_typed(s: Settings):\n    return s.leagues()\n\n\n" +
				"class Live:\n    def leagues(self):\n        return 2\n\n    def via_self(self):\n        return self.leagues()\n",
			"app/web.py": "from app import routes\nimport app.routes as r\nfrom app.routes import leagues\n\n\n" +
				"def via_module():\n    return routes.leagues()\n\n\ndef via_alias():\n    return r.leagues()\n\n\n" +
				"def via_import():\n    return leagues()\n",
		}
		assertCallers(t, repo, "app/routes.py", "return 1",
			[]string{"via_module calls leagues", "via_alias calls leagues", "via_import calls leagues"},
			[]string{"via_unknown calls leagues", "via_typed calls leagues", "via_self calls leagues"})
	})
	t.Run("ts, a test class's own method", func(t *testing.T) {
		repo := fakeRepo{
			"src/store.ts":      "export class Store {\n  provider() {\n    return 1;\n  }\n}\n",
			"src/store.spec.ts": "import { Store } from './store';\n\nexport function viaStore(st: Store) {\n  st.provider();\n}\n",
			"src/other.spec.ts": "class Harness {\n  provider() {\n    return 2;\n  }\n  run() {\n    return this.provider();\n  }\n}\n",
		}
		assertCallers(t, repo, "src/store.ts", "return 1",
			[]string{"viaStore calls provider"}, []string{"run calls provider"})
	})
}

func TestReceivers_TestHelperResults(t *testing.T) {
	// A Go test sees what its package's test files declare: a helper's
	// result types a local, and so does a fake. Neither is shown as a
	// definition, but they tell which method the test calls. A test file of
	// another package, or the external test package, isn't in scope: the
	// local stays unknown, so its call isn't a caller. In TypeScript and
	// Python, the test file's own helpers resolve as any file's do.
	goBase := fakeRepo{
		"go.mod": "module example.com/m\n",
		"app/store.go": "package app\n\ntype Store struct{}\n\nfunc (st *Store) Load() {\n\t_ = 1\n}\n\n" +
			"type Cache struct{}\n\nfunc (ca *Cache) Load() {\n\t_ = 2\n}\n",
	}
	const cacheHelper = "func newCache() *Cache {\n\treturn nil\n}\n\n"
	const useCache = "func TestCache(t *testing.T) {\n\tca := newCache()\n\tca.Load()\n}\n"
	tests := []struct {
		name         string
		files        fakeRepo
		keep, reject []string
	}{
		{
			name:   "a helper in the test file",
			files:  fakeRepo{"app/use_test.go": "package app\n\n" + cacheHelper + useCache},
			reject: []string{"TestCache calls Load"},
		},
		{
			name:   "a helper in another test file of the package",
			files:  fakeRepo{"app/helpers_test.go": "package app\n\n" + cacheHelper, "app/use_test.go": "package app\n\n" + useCache},
			reject: []string{"TestCache calls Load"},
		},
		{
			name: "a helper of the changed method's type",
			files: fakeRepo{
				"app/helpers_test.go": "package app\n\nfunc newStore() *Store {\n\treturn nil\n}\n",
				"app/use_test.go":     "package app\n\nfunc TestStore(t *testing.T) {\n\tst := newStore()\n\tst.Load()\n}\n",
			},
			keep: []string{"TestStore calls Load"},
		},
		{
			name: "a fake declared in a test file",
			files: fakeRepo{
				"app/fake_test.go": "package app\n\ntype fakeStore struct{}\n\nfunc (fk *fakeStore) Load() {}\n",
				"app/use_test.go":  "package app\n\nfunc TestFake(t *testing.T) {\n\tfk := &fakeStore{}\n\tfk.Load()\n}\n",
			},
			reject: []string{"TestFake calls Load"},
		},
		{
			name: "a fake embedding the type and overriding the method",
			files: fakeRepo{
				"app/fake_test.go": "package app\n\ntype fakeStore struct {\n\tStore\n}\n\nfunc (fk *fakeStore) Load() {}\n",
				"app/use_test.go":  "package app\n\nfunc TestFake(t *testing.T) {\n\tfk := &fakeStore{}\n\tfk.Load()\n}\n",
			},
			reject: []string{"TestFake calls Load"},
		},
		{
			name: "a fake embedding the type without overriding the method",
			files: fakeRepo{
				"app/fake_test.go": "package app\n\ntype fakeStore struct {\n\tStore\n}\n",
				"app/use_test.go":  "package app\n\nfunc TestFake(t *testing.T) {\n\tfk := &fakeStore{}\n\tfk.Load()\n}\n",
			},
			keep: []string{"TestFake calls Load"},
		},
		{
			name: "a helper named like another package's function",
			files: fakeRepo{
				"lib/make.go":     "package lib\n\nfunc newCache() *Store {\n\treturn nil\n}\n",
				"app/use_test.go": "package app\n\n" + cacheHelper + useCache,
			},
			reject: []string{"TestCache calls Load"},
		},
		{
			name: "a helper in another package's test file",
			files: fakeRepo{
				"other/helpers_test.go": "package other\n\n" + strings.ReplaceAll(cacheHelper, "*Cache", "*app.Store"),
				"app/use_test.go":       "package app\n\n" + useCache,
			},
			reject: []string{"TestCache calls Load"},
		},
		{
			name: "a helper in the external test package",
			files: fakeRepo{
				"app/helpers_test.go": "package app_test\n\n" + strings.ReplaceAll(cacheHelper, "*Cache", "*app.Store"),
				"app/use_test.go":     "package app\n\n" + useCache,
			},
			reject: []string{"TestCache calls Load"},
		},
	}
	for _, tt := range tests {
		t.Run("go, "+tt.name, func(t *testing.T) {
			assertCallers(t, with(goBase, tt.files), "app/store.go", "_ = 1", tt.keep, tt.reject)
		})
	}

	tsRepo := fakeRepo{
		"src/types.ts": "export class Panel {\n  load() {\n    return 1;\n  }\n}\nexport class Draft {\n  load() {\n    return 2;\n  }\n}\n",
		"src/use.spec.ts": "import { Panel, Draft } from './types';\n\nfunction makeDraft(): Draft {\n  return new Draft();\n}\n\n" +
			"export function viaHelper() {\n  const d = makeDraft();\n  d.load();\n}\n",
	}
	t.Run("ts, a helper in the test file", func(t *testing.T) {
		assertCallers(t, tsRepo, "src/types.ts", "return 1;", nil, []string{"viaHelper calls load"})
	})

	pyRepo := fakeRepo{
		"app/types.py": "class Panel:\n    def load(self):\n        return 1\n\n\nclass Draft:\n    def load(self):\n        return 2\n",
		"app/test_use.py": "from app.types import Panel, Draft\n\n\ndef make_draft() -> Draft:\n    return Draft()\n\n\n" +
			"def test_load():\n    d = make_draft()\n    d.load()\n",
	}
	t.Run("python, a helper in the test file", func(t *testing.T) {
		assertCallers(t, pyRepo, "app/types.py", "return 1", nil, []string{"test_load calls load"})
	})
}

// sizeGo declares two models with a setSize method each, and an interface
// that both satisfy.
const sizeGo = `package tui

type Sizer interface {
	setSize(n int)
}

type listModel struct{}

func (l *listModel) setSize(n int) {
	_ = n
}

type otherModel struct{}

func (o *otherModel) setSize(n int) {
	_ = n
}
`

func TestRelated_MethodCallsByReceiverType(t *testing.T) {
	// A method call is looked up among the methods of its receiver's type,
	// when the receiver's type is known: a parameter, the method's
	// receiver, a local variable, a field of one, or the result of a call.
	// A type from outside the repository has no methods here.
	tests := []struct {
		name, code string
		fn         string // the function whose body the diff adds
		want       []string
	}{
		{
			name: "receivers of types from outside the repository",
			code: "package tui\n\nimport (\n\t\"bytes\"\n\t\"os\"\n\t\"sync/atomic\"\n\t\"time\"\n)\n\n" +
				"type flags struct {\n\tstarted atomic.Bool\n}\n\n" +
				"func run(f *flags) {\n\tr, w, _ := os.Pipe()\n\t_ = r.Close()\n\t_ = w.Close()\n" +
				"\tvar buf bytes.Buffer\n\t_ = buf.Bytes()\n\t_ = f.started.Load()\n" +
				"\ttimer := time.NewTimer(time.Second)\n\ttimer.Stop()\n}\n",
			fn:   "func run",
			want: []string{"tui/use.go:10-12 definition of flags"},
		},
		{
			name: "a field's type picks the method",
			code: "package tui\n\ntype model struct {\n\tlist listModel\n}\n\nfunc (m *model) resize() {\n\tm.list.setSize(1)\n}\n",
			fn:   "func (m *model) resize",
			want: []string{"tui/use.go:3-5 definition of model", "tui/size.go:7-7 definition of listModel", "tui/size.go:9-11 definition of setSize"},
		},
		{
			name: "a local variable's type picks the method",
			code: "package tui\n\nfunc resize() {\n\to := &otherModel{}\n\to.setSize(1)\n}\n",
			fn:   "func resize",
			want: []string{"tui/size.go:13-13 definition of otherModel", "tui/size.go:15-17 definition of setSize"},
		},
		{
			name: "an interface: its declaration, then what implements it",
			code: "package tui\n\nfunc resize(s Sizer) {\n\ts.setSize(1)\n}\n",
			fn:   "func resize",
			want: []string{"tui/size.go:3-5 definition of Sizer", "tui/size.go:9-11 listModel.setSize implements Sizer.setSize", "tui/size.go:15-17 otherModel.setSize implements Sizer.setSize"},
		},
		{
			name: "the result of a function returning an outside type",
			code: "package tui\n\nimport \"github.com/spf13/cobra\"\n\nfunc newCmd() *cobra.Command {\n\treturn nil\n}\n\n" +
				"func main() {\n\tcmd := newCmd()\n\t_ = cmd.Execute()\n}\n",
			fn:   "func main",
			want: []string{"tui/use.go:5-7 definition of newCmd"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"go.mod":      "module example.com/m\n",
				"tui/size.go": sizeGo,
				"tui/use.go":  tt.code,
				// Same-named methods elsewhere in the repository.
				"tui/render.go": "package tui\n\ntype renderer struct{}\n\nfunc (r *renderer) Close() string {\n\treturn \"\"\n}\n\n" +
					"func (r *renderer) Bytes() int {\n\treturn 0\n}\n\nfunc (r *renderer) Load() int {\n\treturn 0\n}\n\n" +
					"func (r *renderer) Stop() {\n}\n\nfunc Execute() {\n}\n",
			}
			lines := strings.Split(strings.TrimSuffix(tt.code, "\n"), "\n")
			first := lineOf(t, tt.code, tt.fn) + 1
			got := findRelated(t, repo, addDiff(repo, "tui/use.go", first, len(lines)-1), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_MethodCallersByReceiverType(t *testing.T) {
	// Only calls whose receiver can be the changed method's type count:
	// calls on another type's values are neither shown nor counted towards
	// maxCallSites, and calls through an interface still count.
	callers := "package tui\n\ntype model struct {\n\tlist  listModel\n\tother otherModel\n}\n\n" +
		"func (m *model) resize() {\n\tm.list.setSize(1)\n}\n\n" +
		"func (m *model) resizeOther() {\n\tm.other.setSize(1)\n}\n\n" +
		"func resizeAny(s Sizer) {\n\ts.setSize(1)\n}\n"
	repo := fakeRepo{"go.mod": "module example.com/m\n", "tui/size.go": sizeGo, "tui/model.go": callers}
	for i := range maxCallSites + 1 {
		repo[fmt.Sprintf("tui/other%d.go", i)] = fmt.Sprintf("package tui\n\nfunc other%d(o *otherModel) {\n\to.setSize(1)\n}\n", i)
	}
	changed := lineOf(t, sizeGo, "func (l *listModel) setSize") + 1

	got := findRelated(t, repo, addDiff(repo, "tui/size.go", changed, changed), RelatedOptions{})

	assert.Equal(t, []string{"tui/model.go:8-10 resize calls setSize", "tui/model.go:16-18 resizeAny calls setSize through Sizer"}, labels(got))
}

func TestRelated_GoDirectCallersBeforeInterfaceCallers(t *testing.T) {
	// Callers of the changed functions take turns, but every direct call
	// comes before any call through an interface: one function's calls
	// through an interface don't push out another's direct ones.
	size := "package tui\n\n" +
		"type Sizer interface {\n\tsetSize(n int)\n}\n\n" +
		"type list struct{}\n\n" +
		"func (l *list) setSize(n int) {\n\t_ = n\n}\n\n" +
		"func reset(n int) {\n\t_ = n\n}\n"
	use := "package tui\n\n" +
		"func a(s Sizer) {\n\ts.setSize(1)\n}\n\n" +
		"func b(s Sizer) {\n\ts.setSize(2)\n}\n\n" +
		"func c() {\n\treset(1)\n}\n\n" +
		"func d() {\n\treset(2)\n}\n"
	repo := fakeRepo{"go.mod": "module example.com/m\n", "tui/size.go": size, "tui/use.go": use}
	// Lines 10-14: the end of setSize and all of reset.
	got := findRelated(t, repo, addDiff(repo, "tui/size.go", 10, 14), RelatedOptions{})

	var callers []string
	for _, l := range labels(got) {
		if strings.Contains(l, " calls ") {
			callers = append(callers, l)
		}
	}
	assert.Equal(t, []string{
		"tui/use.go:11-13 c calls reset",
		"tui/use.go:15-17 d calls reset",
		"tui/use.go:3-5 a calls setSize through Sizer",
		"tui/use.go:7-9 b calls setSize through Sizer",
	}, callers)
}

func TestRelated_GoTestCallersBesideInterfaceCallers(t *testing.T) {
	// A call through an interface is weaker than a direct one: when every
	// production caller calls through one, a direct test caller shows too;
	// a direct production caller still hides the test callers.
	prod := "package tui\n\nfunc resizeAny(s Sizer) {\n\ts.setSize(1)\n}\n"
	test := "package tui\n\nimport \"testing\"\n\nfunc TestSetSize(t *testing.T) {\n\tl := &listModel{}\n\tl.setSize(1)\n}\n"
	direct := "package tui\n\nfunc resize(l *listModel) {\n\tl.setSize(1)\n}\n"
	changed := lineOf(t, sizeGo, "func (l *listModel) setSize") + 1

	tests := []struct {
		name string
		more map[string]string
		want []string
	}{
		{
			name: "only through an interface",
			// The test's call is direct: it comes first.
			want: []string{
				"tui/size_test.go:5-8 TestSetSize calls setSize",
				"tui/model.go:3-5 resizeAny calls setSize through Sizer",
			},
		},
		{
			name: "a direct production caller",
			more: map[string]string{"tui/direct.go": direct},
			want: []string{
				"tui/direct.go:3-5 resize calls setSize",
				"tui/model.go:3-5 resizeAny calls setSize through Sizer",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"go.mod":           "module example.com/m\n",
				"tui/size.go":      sizeGo,
				"tui/model.go":     prod,
				"tui/size_test.go": test,
			}
			maps.Copy(repo, tt.more)

			got := findRelated(t, repo, addDiff(repo, "tui/size.go", changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// teamStoreTS and plannerStoreTS are two Angular stores with a
// selectTeammate method each; teamComponentTS calls both, and a method of an
// rxjs Observable that the repository also declares (subscribe).
const (
	teamStoreTS = `export class TeamStore {
  selectTeammate(id: string) {
    return id;
  }
}
`
	plannerStoreTS = `export class PlannerStore {
  selectTeammate(id: string) {
    return id;
  }

  changeView() {
    this.selectTeammate('a');
  }
}
`
	eventsTS = `export class Events {
  subscribe() {
    return 1;
  }
}
`
	teamComponentTS = `import { inject } from '@angular/core';
import { Observable } from 'rxjs';
import { PlannerStore } from './planner.store';
import { TeamStore } from './team.store';

export class TeamComponent {
  private readonly _planner = inject(PlannerStore);

  constructor(private readonly _store: TeamStore, private readonly _items$: Observable<string>) {}

  select() {
    this._store.selectTeammate('a');
    this._items$.subscribe();
  }

  plan() {
    this._planner.selectTeammate('b');
  }

  local() {
    const s = new PlannerStore();
    s.selectTeammate('c');
  }
}
`
)

func tsStores() fakeRepo {
	return fakeRepo{
		"app/team.store.ts":     teamStoreTS,
		"app/planner.store.ts":  plannerStoreTS,
		"app/events.ts":         eventsTS,
		"app/team.component.ts": teamComponentTS,
	}
}

func TestRelated_TSMethodCallsByReceiverType(t *testing.T) {
	// A TypeScript method call is looked up among the methods of its
	// receiver's class: this, a field typed or injected (inject(T),
	// constructor(private x: T)), or a local; a class from a package
	// (rxjs) has no methods in the repository.
	tests := []struct {
		name, fn string
		want     []string
	}{
		{
			name: "an injected field's class, and none for a package's class",
			fn:   "select() {",
			want: []string{"app/team.store.ts:1-5 definition of TeamStore", "app/team.store.ts:2-4 definition of selectTeammate"},
		},
		{
			name: "a field from inject()",
			fn:   "plan() {",
			want: []string{"app/planner.store.ts:1-9 definition of PlannerStore", "app/planner.store.ts:2-4 definition of selectTeammate"},
		},
		{
			name: "a local from new",
			fn:   "local() {",
			want: []string{"app/planner.store.ts:1-9 definition of PlannerStore", "app/planner.store.ts:2-4 definition of selectTeammate"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := tsStores()
			first := lineOf(t, teamComponentTS, tt.fn) + 1
			last := first + 1
			if tt.fn == "plan() {" {
				last = first
			}
			got := findRelated(t, repo, addDiff(repo, "app/team.component.ts", first, last), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_TSMethodCallersByReceiverType(t *testing.T) {
	// Only calls on receivers that can be TeamStore call its
	// selectTeammate: PlannerStore's own this.selectTeammate, and calls on
	// PlannerStore fields and locals, don't.
	repo := tsStores()
	changed := lineOf(t, teamStoreTS, "return id")

	got := findRelated(t, repo, addDiff(repo, "app/team.store.ts", changed, changed), RelatedOptions{})

	assert.Equal(t, []string{"app/team.component.ts:11-14 select calls selectTeammate"}, labels(got))
}

func TestRelated_TSCallersOutsideMethods(t *testing.T) {
	// this in a class field's initialiser (an NgRx effect) is the class,
	// and a method call on a value of a known class, or on this, can't
	// call a top-level function of the same name.
	effects := `export class OtherStore {
  readonly pick = this.effect(() => {
    this.selectTeammate('a');
  });

  selectTeammate(id: string) {
    return id;
  }
}
`
	util := "export const selectTeammate = (id: string) => {\n  return id;\n};\n"
	tests := []struct {
		name, path, content, changed string
	}{
		{name: "this in a field's initialiser", path: "app/team.store.ts", content: teamStoreTS, changed: "return id"},
		{name: "a top-level function", path: "app/util.ts", content: util, changed: "return id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := tsStores()
			repo["app/other.store.ts"] = effects
			repo[tt.path] = tt.content
			repo["app/planner.store.ts"] = strings.ReplaceAll(plannerStoreTS, "selectTeammate", "selectPlanner")
			changed := lineOf(t, tt.content, tt.changed)

			got := findRelated(t, repo, addDiff(repo, tt.path, changed, changed), RelatedOptions{})

			want := []string{"app/team.component.ts:11-14 select calls selectTeammate"}
			if tt.path == "app/util.ts" {
				want = nil
			}
			assert.Equal(t, want, labels(got))
		})
	}
}

func TestRelated_TSPrivateFields(t *testing.T) {
	// A private field (#client) is the one of the innermost class around
	// the call that declares it, whatever the receiver's type: a subclass's
	// #client is another field, as is one named by the string '#client'.
	job := func(body string) string {
		return "import { Client } from 'lib';\nimport { Session } from './session';\n\nexport class Job {\n" + body + "}\n"
	}
	const (
		session = "app/session.ts:2-4 definition of run"
		other   = "app/other.ts:2-4 definition of run"
	)

	tests := []struct {
		name, src   string
		has, hasNot []string
	}{
		{
			name: "a typed field",
			src:  job("  #client: Session;\n\n  start() {\n    this.#client.run();\n  }\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "in parentheses, asserted non-null",
			src:  job("  #client: Session;\n\n  start() {\n    (this.#client)!.run();\n  }\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name:   "a package's type",
			src:    job("  #client: Client;\n\n  start() {\n    this.#client.run();\n  }\n"),
			hasNot: []string{session, other},
		},
		{
			name: "a private field of a private field",
			src:  job("  #next: Job;\n  #client: Session;\n\n  start() {\n    this.#next.#client.run();\n  }\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a public field of the same name",
			src:  job("  client: Client;\n  #client: Session;\n\n  start() {\n    this.#client.run();\n  }\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a string key is another property",
			src:  job("  #client: Session;\n\n  start() {\n    this['#client'].run();\n  }\n"),
			has:  []string{session, other},
		},
		{
			name: "a subclass's value",
			src:  job("  #client: Session;\n\n  start(s: Sub) {\n    s.#client.run();\n  }\n") + "\nclass Sub extends Job {\n  #client: Client;\n}\n",
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a value of unknown type",
			src:  job("  #client: Session;\n\n  start(s) {\n    s.#client.run();\n  }\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a nested class's field hides the outer one",
			src:  job("  #client: Client;\n\n  inner = class {\n    #client = new Session();\n\n    start() {\n      this.#client.run();\n    }\n  };\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a nested class without the field",
			src:  job("  #client: Session;\n\n  inner = class {\n    start(j: Job) {\n      j.#client.run();\n    }\n  };\n"),
			has:  []string{session}, hasNot: []string{other},
		},
		{
			name: "a nested class's getter hides the outer field",
			src:  job("  #client: Session;\n\n  inner = class {\n    get #client() {\n      return make();\n    }\n\n    start() {\n      this.#client.run();\n    }\n  };\n"),
			has:  []string{session, other},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"package.json":   `{"name": "app", "dependencies": {"lib": "^1.0.0"}}`,
				"app/session.ts": "export class Session {\n  run() {\n    return 1;\n  }\n}\n",
				"app/other.ts":   "export class Other {\n  run() {\n    return 2;\n  }\n}\n",
				"app/job.ts":     tt.src,
			}
			changed := lineOf(t, tt.src, ".run()")

			got := labels(findRelated(t, repo, addDiff(repo, "app/job.ts", changed, changed), RelatedOptions{}))

			assert.Subset(t, got, tt.has)
			for _, l := range tt.hasNot {
				assert.NotContains(t, got, l)
			}
		})
	}

	t.Run("a JavaScript field", func(t *testing.T) {
		src := job("  #client = new Session();\n\n  start() {\n    this.#client.run();\n  }\n")
		repo := fakeRepo{
			"app/session.js": "export class Session {\n  run() {\n    return 1;\n  }\n}\n",
			"app/other.js":   "export class Other {\n  run() {\n    return 2;\n  }\n}\n",
			"app/job.js":     src,
		}
		changed := lineOf(t, src, ".run()")

		got := findRelated(t, repo, addDiff(repo, "app/job.js", changed, changed), RelatedOptions{})

		assert.Equal(t, []string{"app/session.js:1-5 definition of Session", "app/session.js:2-4 definition of run"}, labels(got))
	})

	t.Run("callers", func(t *testing.T) {
		repo := fakeRepo{
			"app/session.ts": "export class Session {\n  run() {\n    return 1;\n  }\n}\n",
			"app/job.ts":     job("  #client: Session;\n\n  start() {\n    this.#client.run();\n  }\n"),
		}

		got := findRelated(t, repo, addDiff(repo, "app/session.ts", 3, 3), RelatedOptions{})

		assert.Equal(t, []string{"app/job.ts:7-9 start calls run"}, labels(got))
	})
}

func TestRelated_JSPublicFields(t *testing.T) {
	// A JavaScript class field has no declared type: it is an instance of
	// the class its value makes, unless the class sets it to anything else.
	job := func(body string) string {
		return "import { Client } from 'lib';\nimport { Other } from './other';\nimport { Session } from './session';\n\nexport class Job {\n" + body + "\n  start() {\n    this.client.run();\n  }\n}\n"
	}
	const (
		session = "app/session.js:2-4 definition of run"
		other   = "app/other.js:2-4 definition of run"
	)

	tests := []struct {
		name, src string
		want      []string
	}{
		{
			name: "a value made by new",
			src:  job("  client = new Session();\n"),
			want: []string{session},
		},
		{
			name: "a package's class",
			src:  job("  client = new Client();\n"),
		},
		{
			name: "set again to the same class, or cleared",
			src:  job("  client = new Session();\n\n  reset() {\n    this.client = null;\n    this.client = new Session();\n  }\n"),
			want: []string{session},
		},
		{
			name: "a field of the field set",
			src:  job("  client = new Session();\n\n  reset() {\n    this.client.id = make();\n  }\n"),
			want: []string{session},
		},
		{
			name: "set to another class",
			src:  job("  client = new Session();\n\n  reset() {\n    this.client = new Other();\n  }\n"),
			want: []string{other, session},
		},
		{
			name: "set if empty",
			src:  job("  client = new Session();\n\n  reset(c) {\n    this.client ??= c;\n  }\n"),
			want: []string{other, session},
		},
		{
			name: "cleared with undefined",
			src:  job("  client = new Session();\n\n  reset() {\n    this.client = undefined;\n  }\n"),
			want: []string{session},
		},
		{
			name: "set by destructuring",
			src:  job("  client = new Session();\n\n  reset(o) {\n    ({ client: this.client } = o);\n  }\n"),
			want: []string{other, session},
		},
		{
			name: "set by a loop",
			src:  job("  client = new Session();\n\n  reset(cs) {\n    for (this.client of cs) {\n      break;\n    }\n  }\n"),
			want: []string{other, session},
		},
		{
			name: "a private field set through another instance",
			src:  strings.ReplaceAll(job("  client = new Session();\n\n  copy(job) {\n    job.client = new Other();\n  }\n"), "client", "#client"),
			want: []string{other, session},
		},
		{
			name: "without a value",
			src:  job("  client;\n"),
			want: []string{other, session},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"package.json":   `{"name": "app", "dependencies": {"lib": "^1.0.0"}}`,
				"app/session.js": "export class Session {\n  run() {\n    return 1;\n  }\n}\n",
				"app/other.js":   "export class Other {\n  run() {\n    return 2;\n  }\n}\n",
				"app/job.js":     tt.src,
			}
			changed := lineOf(t, tt.src, ".run()")

			got := labels(findRelated(t, repo, addDiff(repo, "app/job.js", changed, changed), RelatedOptions{}))

			// The field's class is shown too, as in TypeScript.
			got = slices.DeleteFunc(got, func(l string) bool { return !strings.HasSuffix(l, "definition of run") })
			assert.ElementsMatch(t, tt.want, got)
		})
	}

	t.Run("callers", func(t *testing.T) {
		repo := fakeRepo{
			"app/session.js": "export class Session {\n  run() {\n    return 1;\n  }\n}\n",
			"app/other.js":   "export class Other {\n  run() {\n    return 2;\n  }\n}\n",
			"app/job.js":     job("  client = new Session();\n"),
		}

		got := findRelated(t, repo, addDiff(repo, "app/session.js", 3, 3), RelatedOptions{})
		assert.Equal(t, []string{"app/job.js:8-10 start calls run"}, labels(got))

		got = findRelated(t, repo, addDiff(repo, "app/other.js", 3, 3), RelatedOptions{})
		assert.Empty(t, labels(got))
	})
}

func TestRelated_ParameterNamedLikeAPackage(t *testing.T) {
	// The parameter store, named like the package it comes from, is a
	// value: store.Load() calls the method.
	caller := "package app\n\nimport \"example.com/m/store\"\n\nfunc Run(store *store.Store) string {\n\treturn store.Load(\"k\")\n}\n"
	repo := fakeRepo{"go.mod": "module example.com/m\n", "store/store.go": storeGo, "app/app.go": caller}
	changed := lineOf(t, storeGo, "return s.data[key]")

	got := findRelated(t, repo, addDiff(repo, "store/store.go", changed, changed), RelatedOptions{})

	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/app.go:5-7 Run calls Load"}, labels(got))
}

func TestRelated_NamespaceCallsAreNotMethodCallers(t *testing.T) {
	// Actions.acknowledge(), a function of a namespace import, isn't a call
	// of a class's acknowledge method.
	service := "export class Service {\n  acknowledge(id: number) {\n    return id;\n  }\n}\n"
	actions := "export function acknowledge(id: number) {\n  return id;\n}\n"
	facade := "import * as Actions from './actions';\n\nexport function ack() {\n  Actions.acknowledge(1);\n}\n"
	repo := fakeRepo{"app/service.ts": service, "app/actions.ts": actions, "app/facade.ts": facade}
	changed := lineOf(t, service, "return id")

	got := findRelated(t, repo, addDiff(repo, "app/service.ts", changed, changed), RelatedOptions{})

	assert.Empty(t, labels(got))
}

// pyStores are two Python stores with a list_bets method each, and a
// service that calls them through a typed parameter, fields set in
// __init__, locals and a factory.
func pyStores() fakeRepo {
	return fakeRepo{
		"pkg/__init__.py": "",
		"pkg/store.py":    "class LedgerStore:\n    def list_bets(self):\n        return []\n",
		"pkg/other.py":    "class ResultsStore:\n    def list_bets(self):\n        return []\n\n    def refresh(self):\n        self.list_bets()\n",
		"pkg/service.py": `from .other import ResultsStore
from .store import LedgerStore


def make_store() -> LedgerStore:
    return LedgerStore()


class Service:
    def __init__(self, ledger: LedgerStore):
        self.ledger = ledger
        self.results = ResultsStore()

    def a(self):
        self.ledger.list_bets()

    def b(self):
        self.results.list_bets()

    def c(self):
        store = ResultsStore()
        store.list_bets()

    def d(self):
        store = make_store()
        store.list_bets()
`,
	}
}

func TestRelated_PyMethodCallsByReceiverType(t *testing.T) {
	// A Python method call is looked up among the methods of its
	// receiver's class: self, a typed parameter, a field set in __init__,
	// or a local made by calling a class or a function returning one.
	tests := []struct {
		fn   string
		want []string
	}{
		{fn: "def a(self):", want: []string{"pkg/store.py:1-3 definition of LedgerStore", "pkg/store.py:2-3 definition of list_bets"}},
		{fn: "def b(self):", want: []string{"pkg/other.py:2-3 definition of list_bets"}},
		{fn: "def c(self):", want: []string{"pkg/other.py:1-6 definition of ResultsStore", "pkg/other.py:2-3 definition of list_bets"}},
		{fn: "def d(self):", want: []string{"pkg/service.py:5-6 definition of make_store", "pkg/store.py:2-3 definition of list_bets", "pkg/store.py:1-3 definition of LedgerStore"}},
	}
	for _, tt := range tests {
		t.Run(tt.fn, func(t *testing.T) {
			repo := pyStores()
			code := repo["pkg/service.py"]
			first := lineOf(t, code, tt.fn) + 1
			last := first
			if tt.fn == "def c(self):" || tt.fn == "def d(self):" {
				last++
			}
			got := findRelated(t, repo, addDiff(repo, "pkg/service.py", first, last), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_PyMethodCallersByReceiverType(t *testing.T) {
	// Only calls on receivers that can be LedgerStore call its list_bets:
	// a subclass's caller too, not ResultsStore's own self.list_bets() or
	// calls on ResultsStore fields and locals.
	repo := pyStores()
	repo["pkg/special.py"] = "from .store import LedgerStore\n\n\nclass SpecialStore(LedgerStore):\n    def total(self):\n        return len(self.list_bets())\n"
	changed := lineOf(t, repo["pkg/store.py"], "return []")

	got := findRelated(t, repo, addDiff(repo, "pkg/store.py", changed, changed), RelatedOptions{})

	assert.Equal(t, []string{"pkg/service.py:14-15 a calls list_bets", "pkg/service.py:24-26 d calls list_bets", "pkg/special.py:5-6 total calls list_bets"}, labels(got))
}

func TestRelated_PyModuleFunctionsAreNotMethodCallers(t *testing.T) {
	// ledger_db is a module (from . import ledger as ledger_db):
	// ledger_db.list_bets() calls its function, not a class's method.
	repo := pyStores()
	repo["pkg/ledger.py"] = "def list_bets():\n    return []\n"
	repo["pkg/cli.py"] = "from . import ledger as ledger_db\n\n\ndef show():\n    ledger_db.list_bets()\n"
	changed := lineOf(t, repo["pkg/store.py"], "return []")

	got := findRelated(t, repo, addDiff(repo, "pkg/store.py", changed, changed), RelatedOptions{})

	assert.NotContains(t, labels(got), "pkg/cli.py:4-5 show calls list_bets")
}

func TestRelated_MethodCallersOnAChainsContinuationLine(t *testing.T) {
	// A method called on a chain's continuation line (this._store
	// \n .selectTeammate()) is typed by its receiver like one on a line of
	// its own: a call on another type's value isn't a caller.
	tests := []struct {
		name, path, changed string
		repo                func() fakeRepo
		want                []string
	}{
		{
			name: "TypeScript",
			repo: func() fakeRepo {
				repo := tsStores()
				repo["app/team.component.ts"] = strings.NewReplacer(
					"this._store.selectTeammate('a');", "this._store\n      .selectTeammate('a');",
					"this._planner.selectTeammate('b');", "this._planner\n      .selectTeammate('b');",
					"s.selectTeammate('c');", "s\n      .selectTeammate('c');",
				).Replace(teamComponentTS)
				return repo
			},
			path:    "app/team.store.ts",
			changed: "return id",
			want:    []string{"app/team.component.ts:11-15 select calls selectTeammate"},
		},
		{
			name: "Go",
			repo: func() fakeRepo {
				callers := "package tui\n\ntype model struct {\n\tlist  listModel\n\tother otherModel\n}\n\n" +
					"func (m *model) resize() {\n\tm.list.\n\t\tsetSize(1)\n}\n\n" +
					"func (m *model) resizeOther() {\n\tm.other.\n\t\tsetSize(1)\n}\n"
				return fakeRepo{"go.mod": "module example.com/m\n", "tui/size.go": sizeGo, "tui/model.go": callers}
			},
			path:    "tui/size.go",
			changed: "_ = n",
			want:    []string{"tui/model.go:8-11 resize calls setSize"},
		},
		{
			name: "Python",
			repo: func() fakeRepo {
				repo := pyStores()
				repo["pkg/service.py"] = strings.NewReplacer(
					"self.ledger.list_bets()", "(self.ledger\n            .list_bets())",
					"self.results.list_bets()", "(self.results\n            .list_bets())",
					"        store.list_bets()\n\n    def d", "        (store\n            .list_bets())\n\n    def d",
				).Replace(repo["pkg/service.py"])
				return repo
			},
			path:    "pkg/store.py",
			changed: "return []",
			want:    []string{"pkg/service.py:14-16 a calls list_bets", "pkg/service.py:27-29 d calls list_bets"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := tt.repo()
			changed := lineOf(t, repo[tt.path], tt.changed)

			got := findRelated(t, repo, addDiff(repo, tt.path, changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_ReceiverTypesKeepCallers(t *testing.T) {
	// A method of a type that may be reached through another type's name
	// keeps those callers: a TypeScript class extending the receiver's
	// class, and a Go type embedded in the receiver's struct; extending the
	// same package class doesn't relate two classes. A class the
	// repository declares isn't a package's, however it is imported.
	t.Run("a TypeScript subclass", func(t *testing.T) {
		special := "import { TeamStore } from './team.store';\n\nexport class SpecialStore extends TeamStore {\n  selectTeammate(id: string) {\n    return id + '!';\n  }\n}\n"
		caller := "import { TeamStore } from './team.store';\n\nexport function pick(s: TeamStore) {\n  s.selectTeammate('a');\n}\n"
		repo := fakeRepo{"app/team.store.ts": teamStoreTS, "app/special.store.ts": special, "app/pick.ts": caller}
		changed := lineOf(t, special, "return id")

		got := findRelated(t, repo, addDiff(repo, "app/special.store.ts", changed, changed), RelatedOptions{})

		assert.Equal(t, []string{"app/pick.ts:3-5 pick calls selectTeammate"}, labels(got))
	})
	t.Run("not classes extending the same package class", func(t *testing.T) {
		store := func(name string) string {
			return "import { ComponentStore } from '@ngrx/component-store';\n\nexport class " + name +
				" extends ComponentStore<object> {\n  selectTeammate(id: string) {\n    return id;\n  }\n}\n"
		}
		caller := "import { OtherStore } from './other.store';\n\nexport function pick(s: OtherStore) {\n  s.selectTeammate('a');\n}\n"
		repo := fakeRepo{"app/team.store.ts": store("TeamStore"), "app/other.store.ts": store("OtherStore"), "app/pick.ts": caller}
		changed := lineOf(t, repo["app/team.store.ts"], "return id")

		got := findRelated(t, repo, addDiff(repo, "app/team.store.ts", changed, changed), RelatedOptions{})

		assert.Empty(t, labels(got))
	})
	t.Run("a class imported through a workspace package", func(t *testing.T) {
		// @m/js isn't mapped in a tsconfig (a pnpm workspace link), but the
		// repository declares the class: it isn't a package's.
		caller := "import { TeamStore } from '@m/js/app/team.store';\n\nexport function pick() {\n  const s = new TeamStore();\n  s.selectTeammate('a');\n}\n"
		repo := fakeRepo{"app/team.store.ts": teamStoreTS, "tools/pick.ts": caller}
		changed := lineOf(t, teamStoreTS, "return id")

		got := findRelated(t, repo, addDiff(repo, "app/team.store.ts", changed, changed), RelatedOptions{})

		assert.Equal(t, []string{"tools/pick.ts:3-6 pick calls selectTeammate"}, labels(got))
	})
	t.Run("a Go embedded type", func(t *testing.T) {
		outer := "package tui\n\ntype outerModel struct {\n\tlistModel\n}\n\nfunc resize(o *outerModel) {\n\to.setSize(1)\n}\n"
		repo := fakeRepo{"go.mod": "module example.com/m\n", "tui/size.go": sizeGo, "tui/outer.go": outer}
		changed := lineOf(t, sizeGo, "func (l *listModel) setSize") + 1

		got := findRelated(t, repo, addDiff(repo, "tui/size.go", changed, changed), RelatedOptions{})

		assert.Equal(t, []string{"tui/outer.go:7-9 resize calls setSize"}, labels(got))
	})
}

func TestRelated_ReceiverTypesEdgeCases(t *testing.T) {
	// Typing a receiver must not drop a call that may be the method's:
	// through an import alias, a union, or a variable an inner block
	// shadowed. A receiver whose type it can't tell (a generic function's
	// result, a Python name bound twice) leaves the call out: a caller
	// shown must be one. Where it can rule a declaration
	// out, it does: Go embedding passes methods outward only, a closed
	// receiver's method isn't a same-named one elsewhere, and a parameter
	// shadowing an import isn't the import.
	goMod := "module example.com/m\n"
	pick := func(sig, body string) string {
		return "import { PlannerStore } from './planner.store';\nimport { TeamStore } from './team.store';\n\nexport function pick(" + sig + ") {\n" + body + "}\n"
	}
	stores := func(extra fakeRepo) fakeRepo {
		repo := fakeRepo{"app/team.store.ts": teamStoreTS, "app/planner.store.ts": plannerStoreTS}
		maps.Copy(repo, extra)
		return repo
	}
	tests := []struct {
		name        string
		repo        fakeRepo
		path, line  string
		has, hasNot []string
	}{
		{
			name: "a class imported under an alias",
			repo: stores(fakeRepo{"app/pick.ts": "import { TeamStore as Store } from './team.store';\n\nexport function pick(s: Store) {\n  s.selectTeammate('a');\n}\n"}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:3-5 pick calls selectTeammate"},
		},
		{
			name: "a superclass imported under an alias",
			repo: stores(fakeRepo{
				"app/special.ts": "import { TeamStore as Base } from './team.store';\n\nexport class Special extends Base {}\n",
				"app/pick.ts":    "import { Special } from './special';\n\nexport function pick(s: Special) {\n  s.selectTeammate('a');\n}\n",
			}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:3-5 pick calls selectTeammate"},
		},
		{
			name: "a TypeScript union",
			repo: stores(fakeRepo{"app/pick.ts": pick("s: PlannerStore | TeamStore", "  s.selectTeammate('a');\n")}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:4-6 pick calls selectTeammate"},
		},
		{
			name: "a Python union",
			repo: func() fakeRepo {
				repo := pyStores()
				repo["pkg/pick.py"] = "from .other import ResultsStore\nfrom .store import LedgerStore\n\n\ndef pick(s: ResultsStore | LedgerStore):\n    s.list_bets()\n"
				return repo
			}(),
			path: "pkg/store.py", line: "return []",
			has: []string{"pkg/pick.py:5-6 pick calls list_bets"},
		},
		{
			name: "a local from inject() is the injected class",
			repo: stores(fakeRepo{"app/pick.ts": "import { inject } from '@angular/core';\n" + pick("", "  const s = inject(TeamStore);\n  s.selectTeammate('a');\n")}),
			path: "app/pick.ts", line: "s.selectTeammate('a')",
			has: []string{"app/team.store.ts:2-4 definition of selectTeammate"}, hasNot: []string{"app/planner.store.ts:2-4 definition of selectTeammate"},
		},
		{
			name: "the result of a generic package function stays unknown, leaving out its callers",
			repo: fakeRepo{
				"go.mod":       goMod,
				"tui/items.go": "package tui\n\ntype items []int\n\nfunc (i items) refresh() {\n\t_ = i\n}\n",
				"tui/use.go":   "package tui\n\nimport \"slices\"\n\nfunc use(x items) {\n\ty := slices.Clone(x)\n\ty.refresh()\n}\n",
			},
			path: "tui/items.go", line: "_ = i",
			hasNot: []string{"tui/use.go:5-8 use calls refresh"},
		},
		{
			name: "a Go variable shadowed in an inner block",
			repo: fakeRepo{"go.mod": goMod, "tui/size.go": sizeGo, "tui/resize.go": "package tui\n\nfunc resize(l *listModel, ready bool) {\n\tif ready {\n\t\tl := &otherModel{}\n\t\tl.setSize(2)\n\t}\n\tl.setSize(1)\n}\n"},
			path: "tui/size.go", line: "func (l *listModel) setSize",
			has: []string{"tui/resize.go:3-9 resize calls setSize"},
		},
		{
			name: "a TypeScript variable shadowed in an inner block",
			repo: stores(fakeRepo{"app/pick.ts": pick("s: TeamStore, ready: boolean", "  if (ready) {\n    const s = new PlannerStore();\n    s.selectTeammate('b');\n  }\n  s.selectTeammate('a');\n")}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:4-10 pick calls selectTeammate"},
		},
		{
			name: "a Go var shadowed in an inner block",
			repo: fakeRepo{"go.mod": goMod, "tui/size.go": sizeGo, "tui/resize.go": "package tui\n\nfunc resize(l *listModel, ready bool) {\n\tif ready {\n\t\tvar l otherModel\n\t\tl.setSize(2)\n\t}\n\tl.setSize(1)\n}\n"},
			path: "tui/size.go", line: "func (l *listModel) setSize",
			has: []string{"tui/resize.go:3-9 resize calls setSize"},
		},
		{
			name: "a superclass named like its subclass",
			repo: fakeRepo{
				"app/base.ts":  "export class Root {\n  refresh() {\n    return 1;\n  }\n}\n\nexport class Store extends Root {}\n",
				"app/child.ts": "import { Store as Base } from './base';\n\nexport class Store extends Base {}\n",
				"app/other.ts": "export class Other {\n  refresh() {\n    return 2;\n  }\n}\n",
				"app/use.ts":   "import { Store } from './child';\n\nexport function run(s: Store) {\n  return s.refresh();\n}\n",
			},
			path: "app/use.ts", line: "return s.refresh()",
			has: []string{"app/base.ts:2-4 definition of refresh"}, hasNot: []string{"app/other.ts:2-4 definition of refresh"},
		},
		{
			name: "a TypeScript union with any",
			repo: fakeRepo{
				"app/store.ts": "export class Store {\n  load() {\n    return 1;\n  }\n}\n",
				"app/other.ts": "export class Other {\n  refresh() {\n    return 2;\n  }\n}\n",
				"app/use.ts":   "import { Store } from './store';\n\nexport function run(s: Store | any) {\n  return s.refresh();\n}\n",
			},
			path: "app/use.ts", line: "return s.refresh()",
			has: []string{"app/other.ts:2-4 definition of refresh"},
		},
		{
			name: "an initializer doesn't type a variable annotated any",
			repo: fakeRepo{
				"app/store.ts": "export class Store {\n  load() {\n    return 1;\n  }\n}\n",
				"app/other.ts": "export class Other {\n  refresh() {\n    return 2;\n  }\n}\n",
				"app/use.ts":   "import { Store } from './store';\n\nexport function run() {\n  let s: Store | any = new Store();\n  return s.refresh();\n}\n",
			},
			path: "app/use.ts", line: "return s.refresh()",
			has: []string{"app/other.ts:2-4 definition of refresh"},
		},
		{
			name: "None is a TypeScript class name",
			repo: fakeRepo{
				"app/store.ts": "export class Store {\n  load() {\n    return 1;\n  }\n}\n",
				"app/none.ts":  "export class None {\n  refresh() {\n    return 2;\n  }\n}\n",
				"app/use.ts":   "import { Store } from './store';\nimport { None } from './none';\n\nexport function run(s: Store | None) {\n  return s.refresh();\n}\n",
			},
			path: "app/use.ts", line: "return s.refresh()",
			has: []string{"app/none.ts:2-4 definition of refresh"},
		},
		{
			name: "a grouped union of null and undefined",
			repo: fakeRepo{
				"app/store.ts": "export class Store {\n  refresh() {\n    return 1;\n  }\n}\n",
				"app/other.ts": "export class Other {\n  refresh() {\n    return 2;\n  }\n}\n",
				"app/use.ts":   "import { Store } from './store';\n\nexport function run(s: Store | (null | undefined)) {\n  return s.refresh();\n}\n",
			},
			path: "app/use.ts", line: "return s.refresh()",
			has: []string{"app/store.ts:2-4 definition of refresh"}, hasNot: []string{"app/other.ts:2-4 definition of refresh"},
		},
		{
			name: "a Python union with Any",
			repo: func() fakeRepo {
				repo := pyStores()
				repo["pkg/use.py"] = "from typing import Any\n\nfrom .store import LedgerStore\n\n\ndef run(s: LedgerStore | Any):\n    s.refresh()\n"
				return repo
			}(),
			path: "pkg/use.py", line: "s.refresh()",
			has: []string{"pkg/other.py:5-6 definition of refresh"},
		},
		{
			name: "a TypeScript variable shadowed in a block on one line",
			repo: stores(fakeRepo{"app/pick.ts": pick("s: TeamStore, ready: boolean", "  if (ready) { const s = new PlannerStore(); s.selectTeammate('b'); } s.selectTeammate('a');\n")}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:4-6 pick calls selectTeammate"},
		},
		{
			name: "a generic function's result stays unknown, leaving out its callers",
			repo: fakeRepo{
				"go.mod":      goMod,
				"app/errs.go": "package app\n\ntype codeErr struct{}\n\nfunc (e *codeErr) Code() int {\n\treturn 1\n}\n\nfunc (e *codeErr) Error() string {\n\treturn \"code\"\n}\n",
				"app/use.go": "package app\n\nimport \"errors\"\n\nfunc code(err error) int {\n\tif e, ok := errors.AsType[*codeErr](err); ok {\n\t\treturn e.Code()\n\t}\n\treturn 0\n}\n\n" +
					"type sizer struct{}\n\nfunc (sz *sizer) Code() int {\n\treturn 2\n}\n\nfunc size(sz *sizer) int {\n\treturn sz.Code()\n}\n",
			},
			path: "app/errs.go", line: "return 1",
			hasNot: []string{"app/use.go:5-10 code calls Code", "app/use.go:18-20 size calls Code"},
		},
		{
			name: "a parameter shadowing a package picks its own type's override",
			repo: fakeRepo{
				"go.mod": goMod, "store/store.go": storeGo,
				"cache/cache.go": "package cache\n\nimport \"example.com/m/store\"\n\ntype Cache struct {\n\tstore.Store\n}\n\nfunc (c *Cache) Load(key string) string {\n\treturn key\n}\n",
				"app/run.go":     "package app\n\nimport (\n\t\"example.com/m/cache\"\n\t\"example.com/m/store\"\n)\n\nvar _ = store.Store{}\n\nfunc run(store *cache.Cache) string {\n\treturn store.Load(\"k\")\n}\n",
			},
			path: "app/run.go", line: "return store.Load",
			has: []string{"cache/cache.go:9-11 definition of Load"}, hasNot: []string{"store/store.go:8-13 definition of Load"},
		},
		{
			name: "a use right after a block's closing brace",
			repo: stores(fakeRepo{"app/pick.ts": pick("s: TeamStore, ready: boolean", "  if (ready) { const s = new PlannerStore(); }s.selectTeammate('a');\n")}),
			path: "app/team.store.ts", line: "return id",
			has: []string{"app/pick.ts:4-6 pick calls selectTeammate"},
		},
		{
			name: "a Go declaration's initializer sees the outer variable",
			repo: fakeRepo{
				"go.mod":   goMod,
				"app/a.go": "package app\n\ntype Alpha struct{}\n\nfunc (a Alpha) Measure() int {\n\treturn 1\n}\n\ntype Beta struct{ n int }\n\nfunc (b Beta) Measure() int {\n\treturn 2\n}\n",
				"app/f.go": "package app\n\nfunc f(s Alpha) {\n\t{\n\t\tvar s Beta = Beta{n: s.Measure()}\n\t\t_ = s\n\t}\n}\n\nfunc g(s Alpha) {\n\t{\n\t\ts := Beta{n: s.Measure()}\n\t\t_ = s\n\t}\n}\n\nfunc h(s Alpha) {\n\t{\n\t\ts := Beta{}\n\t\t_ = s.Measure()\n\t}\n}\n",
			},
			path: "app/a.go", line: "return 1",
			has: []string{"app/f.go:3-8 f calls Measure", "app/f.go:10-15 g calls Measure"}, hasNot: []string{"app/f.go:17-22 h calls Measure"},
		},
		{
			name: "a Python name bound twice is unknown, even on the right side",
			repo: func() fakeRepo {
				repo := pyStores()
				repo["pkg/run.py"] = "from .other import ResultsStore\nfrom .store import LedgerStore\n\n\ndef run(s: LedgerStore):\n    s = ResultsStore(s.list_bets())\n"
				return repo
			}(),
			path: "pkg/store.py", line: "return []",
			hasNot: []string{"pkg/run.py:5-6 run calls list_bets"},
		},
		{
			name: "Go embedding passes methods outward only",
			repo: fakeRepo{
				"go.mod": goMod, "tui/size.go": sizeGo,
				"tui/outer.go":  "package tui\n\ntype outerModel struct {\n\tlistModel\n}\n\nfunc (o *outerModel) setSize(n int) {\n\t_ = n + 1\n}\n",
				"tui/shrink.go": "package tui\n\nfunc shrink(l *listModel) {\n\tl.setSize(1)\n}\n",
			},
			path: "tui/outer.go", line: "_ = n + 1",
			hasNot: []string{"tui/shrink.go:3-5 shrink calls setSize"},
		},
		{
			name: "a method promoted from a package type isn't a repository one",
			repo: fakeRepo{
				"go.mod":      goMod,
				"app/wrap.go": "package app\n\nimport \"os\"\n\ntype Wrapper struct {\n\t*os.File\n}\n\nfunc shut(w *Wrapper) {\n\tw.Close()\n}\n",
				"app/rend.go": "package app\n\ntype Renderer struct{}\n\nfunc (r *Renderer) Close() error {\n\treturn nil\n}\n",
			},
			path: "app/wrap.go", line: "w.Close()",
			hasNot: []string{"app/rend.go:5-7 definition of Close"},
		},
		{
			name: "a TypeScript parameter shadowing a namespace import",
			repo: fakeRepo{
				"app/api.ts":    "export function load() {\n  return 1;\n}\n",
				"app/store.ts":  "export class Store {\n  load() {\n    return 2;\n  }\n}\n",
				"app/render.ts": "import * as api from './api';\nimport { Store } from './store';\n\nexport function render(api: Store) {\n  return api.load();\n}\n",
			},
			path: "app/render.ts", line: "return api.load()",
			has: []string{"app/store.ts:2-4 definition of load"}, hasNot: []string{"app/api.ts:1-3 definition of load"},
		},
		{
			name: "a Go parameter shadowing a package",
			repo: fakeRepo{
				"go.mod": goMod, "store/store.go": storeGo,
				"cache/cache.go": "package cache\n\ntype Cache struct{}\n\nfunc (c *Cache) Load(key string) string {\n\treturn key\n}\n",
				"app/run.go":     "package app\n\nimport (\n\t\"example.com/m/cache\"\n\t\"example.com/m/store\"\n)\n\nvar _ = store.Store{}\n\nfunc run(store *cache.Cache) string {\n\treturn store.Load(\"k\")\n}\n",
			},
			path: "app/run.go", line: "return store.Load",
			has: []string{"cache/cache.go:5-7 definition of Load"},
		},
		{
			name: "a namespace call in the function's own file",
			repo: fakeRepo{
				"app/other.ts": "export function sortData(a: number[]) {\n  return a;\n}\n",
				"app/util.ts":  "import * as other from './other';\n\nexport function sortData(a: number[]) {\n  return a.sort();\n}\n\nexport function view() {\n  return other.sortData([]);\n}\n\nexport function main() {\n  return sortData([1]);\n}\n",
			},
			path: "app/util.ts", line: "return a.sort()",
			has: []string{"app/util.ts:11-13 main calls sortData"}, hasNot: []string{"app/util.ts:7-9 view calls sortData"},
		},
		{
			name: "a component imported under an alias",
			repo: fakeRepo{"app/ui.tsx": uiTSX, "app/card.tsx": "import { Badge as StatusBadge } from './ui';\n\nexport function Card() {\n  return <StatusBadge tone=\"c\" />;\n}\n"},
			path: "app/ui.tsx", line: "<span>",
			has: []string{"app/card.tsx:3-5 Card calls Badge"},
		},
		{
			name: "an alias's spelling that isn't the import",
			repo: fakeRepo{
				"app/helper.ts": "export function format(x: string) {\n  return x;\n}\n",
				"app/use.ts":    "import { format as fmt } from './helper';\n\nexport function log(logger: any) {\n  logger.fmt('a');\n}\n\nexport function local() {\n  const fmt = (s: string) => s;\n  return fmt('b');\n}\n\nexport function show() {\n  return fmt('c');\n}\n",
			},
			path: "app/helper.ts", line: "return x",
			has:    []string{"app/use.ts:12-14 show calls format"},
			hasNot: []string{"app/use.ts:3-5 log calls format", "app/use.ts:7-10 local calls format"},
		},
		{
			name: "an untyped Python parameter shadowing an alias",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/helper.py":   "def format(x):\n    return x\n",
				"pkg/use.py":      "from .helper import format as fmt\n\n\ndef show(fmt):\n    return fmt('a')\n\n\ndef real():\n    return fmt('b')\n",
			},
			path: "pkg/helper.py", line: "return x",
			has: []string{"pkg/use.py:8-9 real calls format"}, hasNot: []string{"pkg/use.py:4-5 show calls format"},
		},
		{
			name: "destructured TypeScript parameters shadowing an alias",
			repo: fakeRepo{
				"app/helper.ts": "export function format(x: string) {\n  return x;\n}\n",
				"app/use.ts": "import { format as fmt } from './helper';\n\n" +
					"export function show({ fmt }: { fmt: (s: string) => string }) {\n  return fmt('a');\n}\n\n" +
					"export function list([fmt]: Array<(s: string) => string>) {\n  return fmt('b');\n}\n\n" +
					"export function pick({ f: fmt }: { f: (s: string) => string }) {\n  return fmt('c');\n}\n\n" +
					"export function real() {\n  return fmt('d');\n}\n",
			},
			path: "app/helper.ts", line: "return x",
			has:    []string{"app/use.ts:15-17 real calls format"},
			hasNot: []string{"app/use.ts:3-5 show calls format", "app/use.ts:7-9 list calls format", "app/use.ts:11-13 pick calls format"},
		},
		{
			name: "a Python local shadows an alias in its whole function",
			repo: fakeRepo{
				"pkg/__init__.py": "",
				"pkg/helper.py":   "def format(x):\n    return x\n",
				"pkg/use.py":      "from .helper import format as fmt\n\n\ndef show(items):\n    for i in items:\n        if i:\n            fmt('a')\n        fmt = str\n\n\ndef real():\n    return fmt('b')\n",
			},
			path: "pkg/helper.py", line: "return x",
			has: []string{"pkg/use.py:11-12 real calls format"}, hasNot: []string{"pkg/use.py:4-8 show calls format"},
		},
		{
			name: "a function imported under an alias",
			repo: fakeRepo{
				"app/helper.ts": "export function format(x: string) {\n  return x;\n}\n",
				"app/use.ts":    "import { format as fmt } from './helper';\n\nexport function show() {\n  return fmt('a');\n}\n",
			},
			path: "app/helper.ts", line: "return x",
			has: []string{"app/use.ts:3-5 show calls format"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := lineOf(t, tt.repo[tt.path], tt.line)
			got := labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.path, changed, changed), RelatedOptions{}))
			for _, want := range tt.has {
				assert.Contains(t, got, want)
			}
			for _, unwanted := range tt.hasNot {
				assert.NotContains(t, got, unwanted)
			}
		})
	}
}

// A Go type assertion names its type: root, ok := m.(model) and
// m.(model).View() call model's View, m.(other).View() another's.
func TestRelated_GoTypeAssertionReceivers(t *testing.T) {
	const modelGo = "package ui\n\ntype model struct{}\n\nfunc (m model) View() string {\n\treturn \"\"\n}\n\ntype other struct{}\n\nfunc (o other) View() string {\n\treturn \"\"\n}\n"
	tests := []struct {
		name   string
		caller string
		want   []string
	}{
		{
			name:   "assigned with comma ok",
			caller: "package ui\n\nfunc render(m any) string {\n\troot, ok := m.(model)\n\tif !ok {\n\t\treturn \"\"\n\t}\n\treturn root.View()\n}\n",
			want:   []string{"ui/render.go:3-9 render calls View"},
		},
		{
			name:   "assigned",
			caller: "package ui\n\nfunc render(m any) string {\n\troot := m.(*model)\n\treturn root.View()\n}\n",
			want:   []string{"ui/render.go:3-6 render calls View"},
		},
		{
			name:   "called on the assertion",
			caller: "package ui\n\nfunc render(m any) string {\n\treturn m.(model).View()\n}\n",
			want:   []string{"ui/render.go:3-5 render calls View"},
		},
		{
			name:   "a local type of the name in another function",
			caller: "package ui\n\nfunc local() any {\n\ttype model struct{}\n\treturn model{}\n}\n\nfunc render(m any) string {\n\treturn m.(model).View()\n}\n",
			want:   []string{"ui/render.go:8-10 render calls View"},
		},
		{
			name:   "a parameter, with a local type of the name in another function",
			caller: "package ui\n\nfunc local() any {\n\ttype model struct{}\n\treturn model{}\n}\n\nfunc render(m model) string {\n\treturn m.View()\n}\n",
			want:   []string{"ui/render.go:8-10 render calls View"},
		},
		{
			name:   "a parameter of a type local to the function",
			caller: "package ui\n\nfunc render() string {\n\ttype model struct{ other }\n\tvar m model\n\treturn m.View()\n}\n",
		},
		{
			name:   "another type",
			caller: "package ui\n\nfunc render(m any) string {\n\troot, _ := m.(other)\n\treturn root.View() + m.(other).View()\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"go.mod": "module example.com/m\n", "ui/model.go": modelGo, "ui/render.go": tt.caller}
			line := lineOf(t, modelGo, "return") // model's View
			got := findRelated(t, repo, addDiff(repo, "ui/model.go", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}
