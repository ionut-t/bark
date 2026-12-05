package enclosing

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRepo is a repository in memory: path -> content.
type fakeRepo map[string]string

func (f fakeRepo) NewSideFile(_ context.Context, p string) ([]byte, error) {
	if c, ok := f[p]; ok {
		return []byte(c), nil
	}
	return nil, errors.New("no such file")
}

func (f fakeRepo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return f.NewSideFile(ctx, p)
}

func (f fakeRepo) Grep(_ context.Context, word string, globs ...string) ([]string, error) {
	re := regexp.MustCompile(`\b` + regexp.QuoteMeta(word) + `\b`)
	var out []string
	for p, c := range f {
		match := false
		for _, g := range globs {
			if ok, _ := path.Match(g, path.Base(p)); ok {
				match = true
			}
		}
		if match && re.MatchString(c) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}

// addDiff returns a diff that adds lines first..last of p's content, as if
// they were new.
func addDiff(repo fakeRepo, p string, first, last int) string {
	lines := strings.Split(repo[p], "\n")
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -%d,0 +%d,%d @@\n", p, p, p, p, first-1, first, last-first+1)
	for _, l := range lines[first-1 : last] {
		b.WriteString("+")
		b.WriteString(l)
		b.WriteString("\n")
	}
	return b.String()
}

// lineOf returns the 1-based line of the first line containing s.
func lineOf(t *testing.T, content, s string) int {
	t.Helper()
	for i, l := range strings.Split(content, "\n") {
		if strings.Contains(l, s) {
			return i + 1
		}
	}
	t.Fatalf("%q not found", s)
	return 0
}

func labels(pieces []Piece) []string {
	var out []string
	for _, p := range pieces {
		out = append(out, fmt.Sprintf("%s:%d-%d %s", p.Path, p.Start, p.End, p.Label))
	}
	return out
}

func findRelated(t *testing.T, repo fakeRepo, diff string, opt RelatedOptions) []Piece {
	t.Helper()
	if opt.MaxLines == 0 {
		opt.MaxLines = 1000
	}
	return Related(t.Context(), diff, repo, opt)
}

const appGo = `package app

import "example.com/m/store"

func Run(s *store.Store) string {
	v := s.Load("key")
	n := len(v)
	return helper(v, n)
}
`

const helperGo = `package app

func helper(v string, n int) string {
	return v
}
`

const storeGo = `package store

type Store struct {
	data map[string]string
}

// Load is nil-safe.
func (s *Store) Load(key string) string {
	if s == nil {
		return ""
	}
	return s.data[key]
}
`

func TestRelated_Definitions(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{})

	// Types first: the changed lines use s, a *store.Store. len is a
	// builtin.
	assert.Equal(t, []string{
		"store/store.go:3-5 definition of Store",
		"store/store.go:8-13 definition of Load",
		"app/helper.go:3-5 definition of helper",
	}, labels(got))
	assert.Equal(t, strings.Split(strings.TrimSpace(helperGo), "\n")[2:5], got[2].Lines)
}

func TestRelated_OnlyAddedLinesAreSearchedForCalls(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	line := lineOf(t, appGo, "helper(v, n)")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", line, line), RelatedOptions{})

	assert.Equal(t, []string{"app/helper.go:3-5 definition of helper"}, labels(got))
}

func TestRelated_SameNamedDefinitions(t *testing.T) {
	load := func(pkg string) string {
		return "package " + pkg + "\n\nfunc Load() string {\n\treturn \"" + pkg + "\"\n}\n"
	}
	caller := func(call string) string {
		return "package app\n\nfunc Run() {\n\t" + call + "\n}\n"
	}

	tests := []struct {
		name string
		call string
		pkgs []string
		want []string
	}{
		{"a package qualifier picks its directory", "store.Load()", []string{"store", "cache", "disk"}, []string{"store/f.go:3-5 definition of Load"}},
		{"two candidates are both shown", "x.Load()", []string{"store", "cache"}, []string{"cache/f.go:3-5 definition of Load", "store/f.go:3-5 definition of Load"}},
		{"more candidates are too ambiguous", "x.Load()", []string{"store", "cache", "disk"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"app/app.go": caller(tt.call)}
			for _, p := range tt.pkgs {
				repo[p+"/f.go"] = load(p)
			}
			got := findRelated(t, repo, addDiff(repo, "app/app.go", 4, 4), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_ImportedPackageCalls(t *testing.T) {
	// time.Since and strings.Cut name packages outside the repository, so
	// the repository's Since and Cut methods aren't theirs; a call on a
	// variable, or on a package of the repository, is still looked up.
	const reviewGo = "package review\n\nimport (\n\t\"strings\"\n\t\"time\"\n\n\t\"example.com/m/store\"\n)\n\n" +
		"func Run(d *Diff, start time.Time) {\n\t_ = time.Since(start)\n\t_, _, _ = strings.Cut(\"a.b\", \".\")\n\t_ = d.Grep(\"x\")\n\t_ = store.Open()\n}\n"
	const diffGo = "package review\n\ntype Diff struct{}\n\nfunc (d *Diff) Grep(word string) []string {\n\treturn nil\n}\n"
	const paramsGo = "package params\n\ntype Params struct{}\n\nfunc (p Params) Since() string {\n\treturn \"\"\n}\n"
	const rulesGo = "package rules\n\ntype Source struct{}\n\nfunc (s Source) Cut() {\n}\n"
	const storeGo = "package store\n\nfunc Open() int {\n\treturn 1\n}\n"
	repo := fakeRepo{
		"go.mod":           "module example.com/m\n",
		"review/review.go": reviewGo,
		"review/diff.go":   diffGo,
		"params/params.go": paramsGo,
		"rules/rules.go":   rulesGo,
		"store/store.go":   storeGo,
	}
	first, last := lineOf(t, reviewGo, "time.Since"), lineOf(t, reviewGo, "store.Open")

	got := findRelated(t, repo, addDiff(repo, "review/review.go", first, last), RelatedOptions{})

	assert.Equal(t, []string{
		"review/diff.go:3-3 definition of Diff",
		"review/diff.go:5-7 definition of Grep",
		"store/store.go:3-5 definition of Open",
	}, labels(got))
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
			name: "an interface keeps every method of the name",
			code: "package tui\n\nfunc resize(s Sizer) {\n\ts.setSize(1)\n}\n",
			fn:   "func resize",
			want: []string{"tui/size.go:3-5 definition of Sizer", "tui/size.go:9-11 definition of setSize", "tui/size.go:15-17 definition of setSize"},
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

	assert.Equal(t, []string{"tui/model.go:8-10 resize calls setSize", "tui/model.go:16-18 resizeAny calls setSize"}, labels(got))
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

func TestRelated_CallersByImport(t *testing.T) {
	// A caller of a top-level TypeScript or Python function must reach it
	// through its imports: a file that declares or imports another function
	// of the name calls that one. A call Bark can't follow (CommonJS
	// require, a star import) still counts, and so does one in the same file.
	tests := []struct {
		name string
		repo fakeRepo
		path string // the changed file
		want []string
	}{
		{
			name: "TypeScript",
			repo: fakeRepo{
				"app/util.ts":      "export function sortData(x: number) {\n  return x;\n}\n\nexport function all() {\n  return sortData(0);\n}\n",
				"app/named.ts":     "import { sortData } from './util';\n\nexport function a() {\n  sortData(1);\n}\n",
				"app/local.ts":     "function sortData(x: number) {\n  return x;\n}\n\nexport function b() {\n  sortData(2);\n}\n",
				"app/other.ts":     "export function sortData(x: number) {\n  return x;\n}\n",
				"app/elsewhere.ts": "import { sortData } from './other';\n\nexport function c() {\n  sortData(3);\n}\n",
				"app/ns.ts":        "import * as util from './util';\n\nexport function d() {\n  util.sortData(4);\n}\n",
				"app/cjs.js":       "const { sortData } = require('./util');\n\nfunction e() {\n  sortData(5);\n}\n",
			},
			path: "app/util.ts",
			want: []string{"app/cjs.js:3-5 e calls sortData", "app/named.ts:3-5 a calls sortData", "app/ns.ts:3-5 d calls sortData", "app/util.ts:5-7 all calls sortData"},
		},
		{
			name: "Python",
			repo: fakeRepo{
				"pkg/__init__.py":  "",
				"pkg/util.py":      "def describe(x):\n    return x\n",
				"pkg/named.py":     "from .util import describe\n\n\ndef a():\n    describe(1)\n",
				"pkg/module.py":    "from . import util\n\n\ndef b():\n    util.describe(2)\n",
				"pkg/local.py":     "def describe(x):\n    return x\n\n\ndef c():\n    describe(3)\n",
				"pkg/other.py":     "def describe(x):\n    return x\n",
				"pkg/elsewhere.py": "from .other import describe\n\n\ndef d():\n    describe(4)\n",
				"pkg/method.py":    "class Report:\n    def describe(self):\n        return 1\n\n    def run(self):\n        self.describe()\n",
			},
			path: "pkg/util.py",
			want: []string{"pkg/module.py:4-5 b calls describe", "pkg/named.py:4-5 a calls describe"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			changed := lineOf(t, tt.repo[tt.path], "return x")

			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.path, changed, changed), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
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

// uiTSX declares a component, and pageTSX renders it, self-closing and
// with children, next to HTML elements.
const (
	uiTSX = `export function Badge(props: { tone: string }) {
  return <span>{props.tone}</span>;
}
`
	pageTSX = `import { Badge } from './ui';

export function Page() {
  return <Badge tone="a" />;
}

export function List() {
  return (
    <div>
      <Badge tone="b"></Badge>
    </div>
  );
}
`
)

func TestRelated_JSXElements(t *testing.T) {
	// A capitalised JSX element is a use of the component: its definition
	// is shown for the lines that render it, and the components rendering
	// it are its callers. Lowercase elements are HTML.
	repo := fakeRepo{"app/ui.tsx": uiTSX, "app/page.tsx": pageTSX}

	t.Run("definition", func(t *testing.T) {
		line := lineOf(t, pageTSX, "<Badge tone=\"a\"")
		got := findRelated(t, repo, addDiff(repo, "app/page.tsx", line, line), RelatedOptions{})
		assert.Equal(t, []string{"app/ui.tsx:1-3 definition of Badge"}, labels(got))
	})
	t.Run("callers", func(t *testing.T) {
		line := lineOf(t, uiTSX, "<span>")
		got := findRelated(t, repo, addDiff(repo, "app/ui.tsx", line, line), RelatedOptions{})
		assert.Equal(t, []string{"app/page.tsx:3-5 Page calls Badge", "app/page.tsx:7-13 List calls Badge"}, labels(got))
	})
}

func TestRelated_ObjectAndFieldFunctions(t *testing.T) {
	// Functions declared as members of a top-level object (an API client,
	// imported here through a barrel) or as class fields (NgRx updaters and
	// effects, arrow functions) are looked up and have callers like
	// methods. A same-named function elsewhere isn't them.
	apiTS := `export const api = {
  fixtures: (day: string) => fetch(day),
  ledger(limit: number) {
    return fetch(String(limit));
  },
};
`
	storeTS := `import { ComponentStore } from '@ngrx/component-store';
import { Observable } from 'rxjs';

export class ChartStore extends ComponentStore<object> {
  readonly setNodes = this.updater((state, nodes: string[]) => ({ ...state, nodes }));

  readonly load = this.effect((id$: Observable<string>) => id$);

  readonly reset = () => {
    this.setNodes([]);
  };

  init() {
    this.setNodes([]);
    this.load('a');
  }
}
`
	pageTS := `import { api } from './api';
import { ChartStore } from './chart.store';

export function showFixtures() {
  return api.fixtures('d');
}

export function showLedger() {
  return api.ledger(1);
}

export function start(store: ChartStore) {
  store.load('b');
}
`
	decoys := "export function fixtures() {\n  return 1;\n}\n\nexport function load() {\n  return 2;\n}\n"
	repo := fakeRepo{
		"app/client/api.ts": apiTS, "app/client/index.ts": "export * from './api';\n",
		"app/chart.store.ts": storeTS, "app/page.ts": strings.Replace(pageTS, "'./api'", "'./client'", 1), "app/decoys.ts": decoys,
	}

	tests := []struct {
		name, path, line string
		lines            int
		want             []string
	}{
		{
			name: "an object member's definition, through its import", path: "app/page.ts", line: "return api.fixtures", lines: 1,
			want: []string{"app/client/api.ts:2-2 definition of fixtures"},
		},
		{
			name: "a class field's definition", path: "app/page.ts", line: "store.load('b')", lines: 1,
			want: []string{"app/chart.store.ts:4-17 definition of ChartStore", "app/chart.store.ts:7-7 definition of load"},
		},
		{
			name: "an object member's callers", path: "app/client/api.ts", line: "return fetch(String(limit))", lines: 1,
			want: []string{"app/page.ts:8-10 showLedger calls ledger"},
		},
		{
			name: "an NgRx updater's callers", path: "app/chart.store.ts", line: "readonly setNodes", lines: 1,
			want: []string{"app/chart.store.ts:9-11 reset calls setNodes", "app/chart.store.ts:13-16 init calls setNodes"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first := lineOf(t, repo[tt.path], tt.line)
			got := findRelated(t, repo, addDiff(repo, tt.path, first, first+tt.lines-1), RelatedOptions{})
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
	// Typing a receiver must not drop a call it can't rule out: through an
	// import alias, a union, a function whose result it can't see, or a
	// variable an inner block shadowed. Where it can rule a declaration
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
			name: "the result of a package function may be a repository type",
			repo: fakeRepo{
				"go.mod":       goMod,
				"tui/items.go": "package tui\n\ntype items []int\n\nfunc (i items) refresh() {\n\t_ = i\n}\n",
				"tui/use.go":   "package tui\n\nimport \"slices\"\n\nfunc use(x items) {\n\ty := slices.Clone(x)\n\ty.refresh()\n}\n",
			},
			path: "tui/items.go", line: "_ = i",
			has: []string{"tui/use.go:5-8 use calls refresh"},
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
			name: "a generic function's result stays unknown, keeping its callers",
			repo: fakeRepo{
				"go.mod":      goMod,
				"app/errs.go": "package app\n\ntype codeErr struct{}\n\nfunc (e *codeErr) Code() int {\n\treturn 1\n}\n\nfunc (e *codeErr) Error() string {\n\treturn \"code\"\n}\n",
				"app/use.go":  "package app\n\nimport \"errors\"\n\nfunc code(err error) int {\n\tif e, ok := errors.AsType[*codeErr](err); ok {\n\t\treturn e.Code()\n\t}\n\treturn 0\n}\n",
			},
			path: "app/errs.go", line: "return 1",
			has: []string{"app/use.go:5-10 code calls Code"},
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
			name: "a Python assignment's right side sees the earlier value",
			repo: func() fakeRepo {
				repo := pyStores()
				repo["pkg/run.py"] = "from .other import ResultsStore\nfrom .store import LedgerStore\n\n\ndef run(s: LedgerStore):\n    s = ResultsStore(s.list_bets())\n"
				return repo
			}(),
			path: "pkg/store.py", line: "return []",
			has: []string{"pkg/run.py:5-6 run calls list_bets"},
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

func TestRelated_Callers(t *testing.T) {
	storeLoad := lineOf(t, storeGo, "return s.data[key]")
	storeTest := "package store\n\nfunc TestLoad(t *testing.T) {\n\t(&Store{}).Load(\"k\")\n}\n"

	t.Run("production callers", func(t *testing.T) {
		repo := fakeRepo{"app/app.go": appGo, "store/store.go": storeGo, "store/store_test.go": storeTest}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		// The change reads s.data, a field of Store.
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"}, labels(got))
	})

	t.Run("a test when nothing else calls it", func(t *testing.T) {
		repo := fakeRepo{"store/store.go": storeGo, "store/store_test.go": storeTest}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store_test.go:3-5 TestLoad calls Load"}, labels(got))
	})

	t.Run("too many call sites", func(t *testing.T) {
		repo := fakeRepo{"store/store.go": storeGo}
		for i := range maxCallSites + 1 {
			repo[fmt.Sprintf("app/f%d.go", i)] = fmt.Sprintf("package app\n\nfunc F%d(s *store.Store) {\n\ts.Load(\"k\")\n}\n", i)
		}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store"}, labels(got))
	})

	t.Run("a long caller shows the lines around the call", func(t *testing.T) {
		long := "package app\n\nfunc Long(s *store.Store) {\n" + strings.Repeat("\t_ = 1\n", 30) + "\ts.Load(\"k\")\n" + strings.Repeat("\t_ = 2\n", 30) + "}\n"
		repo := fakeRepo{"store/store.go": storeGo, "app/long.go": long}
		got := findRelated(t, repo, addDiff(repo, "store/store.go", storeLoad, storeLoad), RelatedOptions{})
		call := lineOf(t, long, "s.Load")
		assert.Equal(t, []string{"store/store.go:3-5 definition of Store", fmt.Sprintf("app/long.go:%d-%d Long calls Load; lines around the call, Long is lines 3-65", call-callerWindow, call+callerWindow)}, labels(got))
	})
}

func TestRelated_LongDefinitionIsCut(t *testing.T) {
	long := "package app\n\nfunc helper() {\n" + strings.Repeat("\t_ = 1\n", 80) + "}\n"
	repo := fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\thelper()\n}\n", "app/helper.go": long}

	got := findRelated(t, repo, addDiff(repo, "app/app.go", 4, 4), RelatedOptions{})

	require.Len(t, got, 1)
	assert.Equal(t, fmt.Sprintf("app/helper.go:3-%d definition of helper (first %d of 82 lines)", 2+maxDefinitionLines, maxDefinitionLines), labels(got)[0])
	assert.Len(t, got[0].Lines, maxDefinitionLines)
}

func TestRelated_Budget(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	// Store (3 lines) fits, Load (6) doesn't, helper (3) does.
	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{MaxLines: 6})

	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/helper.go:3-5 definition of helper"}, labels(got))
}

func TestRelated_Skip(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")

	got := findRelated(t, repo, addDiff(repo, "app/app.go", run, run+4), RelatedOptions{Skip: map[string]bool{"store/store.go": true}})

	assert.Equal(t, []string{"app/helper.go:3-5 definition of helper"}, labels(got))
}

// A definition the diff changes is shown by the diff itself.
func TestRelated_DefinitionInTheDiff(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo}
	diff := addDiff(repo, "app/app.go", lineOf(t, appGo, "helper(v, n)"), lineOf(t, appGo, "helper(v, n)")) +
		addDiff(repo, "app/helper.go", 4, 4)

	assert.Empty(t, findRelated(t, repo, diff, RelatedOptions{}))
}

func TestRelated_Focus(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	// The diff only touches helper's body; the finding is on Run.
	diff := addDiff(repo, "app/helper.go", 4, 4)
	run := lineOf(t, appGo, "return helper")

	got := findRelated(t, repo, diff, RelatedOptions{Focus: map[string][]int{"app/app.go": {run}}})

	// Every call and type in Run, not just the focused line; helper is in
	// the diff.
	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store.go:8-13 definition of Load"}, labels(got))
}

func TestRelated_FocusCallers(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	diff := addDiff(repo, "app/helper.go", 4, 4)

	got := findRelated(t, repo, diff, RelatedOptions{Focus: map[string][]int{"store/store.go": {lineOf(t, storeGo, "return s.data")}}})

	// The focused line reads s.data, a field of Store.
	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"}, labels(got))
}

func TestRelated_OtherLanguages(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "typescript",
			repo: fakeRepo{
				"src/app.ts":  "import { format } from './fmt';\n\nexport function run(x: string) {\n  return format(x);\n}\n",
				"src/fmt.ts":  "export const format = (s: string) => {\n  return s.trim();\n};\n",
				"src/main.ts": "import { run } from './app';\n\nfunction main() {\n  run('x');\n}\n",
			},
			file: "src/app.ts", change: "return format(x)",
			want: []string{"src/fmt.ts:1-3 definition of format", "src/main.ts:3-5 main calls run"},
		},
		{
			name: "python",
			repo: fakeRepo{
				"app/run.py":  "from app.fmt import fmt\n\n\ndef run(x):\n    return fmt(x)\n",
				"app/fmt.py":  "def fmt(s):\n    return s.strip()\n",
				"app/main.py": "from app.run import run\n\n\ndef main():\n    run('x')\n",
			},
			file: "app/run.py", change: "return fmt(x)",
			want: []string{"app/fmt.py:1-2 definition of fmt", "app/main.py:4-5 main calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_UnreadableAndUnsupportedFiles(t *testing.T) {
	repo := fakeRepo{"notes.txt": "helper\n", "app/helper.go": helperGo}
	diff := "diff --git a/missing.go b/missing.go\n--- a/missing.go\n+++ b/missing.go\n@@ -1,0 +1 @@\n+helper()\n" +
		addDiff(repo, "notes.txt", 1, 1)

	assert.Empty(t, findRelated(t, repo, diff, RelatedOptions{}))
}

func TestFormatRelated(t *testing.T) {
	assert.Empty(t, FormatRelated(nil))

	got := FormatRelated([]Piece{{Path: "a.go", Start: 7, End: 8, Label: "definition of F", Lines: []string{"func F() {", "}"}}})

	assert.True(t, strings.HasPrefix(got, "## Related code\n\n"), got)
	assert.Contains(t, got, "\n### a.go:7-8 (definition of F)\n\n7\tfunc F() {\n8\t}\n")
}

// git.ReviewDiff must keep matching ignoreChecker, or Related silently
// treats .barkignore'd files like any other.
var _ ignoreChecker = git.ReviewDiff{}

// ignoringRepo is a fakeRepo whose .barkignore leaves out the directories
// in ignored.
type ignoringRepo struct {
	fakeRepo
	ignored []string
}

func (r ignoringRepo) IgnoredFiles(context.Context) func(string) bool {
	return func(p string) bool { return slices.Contains(r.ignored, path.Dir(p)) }
}

func TestRelated_SameNamedDefinitionsInIgnoredFiles(t *testing.T) {
	load := func(pkg string) string {
		return "package " + pkg + "\n\nfunc Load() string {\n\treturn \"" + pkg + "\"\n}\n"
	}
	tests := []struct {
		name string
		call string
		pkgs []string
		want []string
	}{
		{"ignored files don't make a name ambiguous", "x.Load()", []string{"store", "gen1", "gen2"}, []string{"store/f.go:3-5 definition of Load"}},
		{"a qualifier still picks an ignored directory", "gen1.Load()", []string{"store", "gen1", "gen2"}, []string{"gen1/f.go:3-5 definition of Load"}},
		{"two candidates are both shown, ignored or not", "x.Load()", []string{"store", "gen1"}, []string{"gen1/f.go:3-5 definition of Load", "store/f.go:3-5 definition of Load"}},
		{"a definition only in an ignored file is shown", "x.Load()", []string{"gen1"}, []string{"gen1/f.go:3-5 definition of Load"}},
		{"too many ignored candidates stay ambiguous", "x.Load()", []string{"gen1", "gen2", "gen3"}, nil},
		{"too many others stay ambiguous", "x.Load()", []string{"store", "cache", "disk", "gen1"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := ignoringRepo{fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\t" + tt.call + "\n}\n"}, []string{"gen1", "gen2", "gen3"}}
			for _, p := range tt.pkgs {
				repo.fakeRepo[p+"/f.go"] = load(p)
			}
			got := Related(t.Context(), addDiff(repo.fakeRepo, "app/app.go", 4, 4), repo, RelatedOptions{MaxLines: 1000})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_IgnoredFilesDontCountTowardsTooCommon(t *testing.T) {
	repo := ignoringRepo{fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\thelper()\n}\n", "app/helper.go": helperGo}, []string{"gen"}}
	for i := range maxGrepFiles {
		repo.fakeRepo[fmt.Sprintf("gen/f%d.go", i)] = "package gen\n\n// helper\n"
	}

	got := Related(t.Context(), addDiff(repo.fakeRepo, "app/app.go", 4, 4), repo, RelatedOptions{MaxLines: 1000})
	assert.Equal(t, []string{"app/helper.go:3-5 definition of helper"}, labels(got))
}

func TestRelated_SearchesAllNamesAtOnce(t *testing.T) {
	repo := fakeRepo{"app/app.go": appGo, "app/helper.go": helperGo, "store/store.go": storeGo}
	run := lineOf(t, appGo, "func Run")
	batches := 0

	got := Related(t.Context(), addDiff(repo, "app/app.go", run, run+4), batchGrep{repo, &batches}, RelatedOptions{MaxLines: 1000})

	assert.Equal(t, []string{"store/store.go:3-5 definition of Store", "store/store.go:8-13 definition of Load", "app/helper.go:3-5 definition of helper"}, labels(got))
	assert.Equal(t, 1, batches)
}

// batchGrep answers GrepWords from the fake repo and fails single-word
// searches, so the test shows nothing falls back to them.
type batchGrep struct {
	repo    fakeRepo
	batches *int
}

func (b batchGrep) NewSideFile(ctx context.Context, p string) ([]byte, error) {
	return b.repo.NewSideFile(ctx, p)
}

func (b batchGrep) RepoFile(ctx context.Context, p string) ([]byte, error) {
	return b.repo.RepoFile(ctx, p)
}

func (b batchGrep) Grep(context.Context, string, ...string) ([]string, error) {
	return nil, errors.New("searched one word at a time")
}

func (b batchGrep) GrepWords(ctx context.Context, words []string, globs ...string) (map[string][]string, error) {
	*b.batches++
	out := map[string][]string{}
	for _, w := range words {
		if paths, _ := b.repo.Grep(ctx, w, globs...); len(paths) > 0 {
			out[w] = paths
		}
	}
	return out, nil
}

func TestRelated_TooCommonNames(t *testing.T) {
	repo := fakeRepo{"app/app.go": "package app\n\nfunc Run() {\n\thelper()\n}\n", "app/helper.go": helperGo}
	for i := range maxGrepFiles {
		repo[fmt.Sprintf("other/f%d.go", i)] = "package other\n\n// helper\n"
	}

	assert.Empty(t, findRelated(t, repo, addDiff(repo, "app/app.go", 4, 4), RelatedOptions{}))
}

func TestRelated_MethodSignaturesAreNotCallers(t *testing.T) {
	tests := []struct {
		name   string
		repo   fakeRepo
		file   string
		change string
		want   []string
	}{
		{
			name: "go interface",
			repo: fakeRepo{
				"app/app.go":     appGo,
				"store/store.go": storeGo,
				"app/loader.go":  "package app\n\ntype Loader interface {\n\tLoad(key string) string\n}\n",
			},
			file: "store/store.go", change: "return s.data[key]",
			want: []string{"store/store.go:3-5 definition of Store", "app/app.go:5-9 Run calls Load"},
		},
		{
			name: "typescript interface",
			repo: fakeRepo{
				"src/app.ts":    "export function run(x: string) {\n  return x.trim();\n}\n",
				"src/main.ts":   "import { run } from './app';\n\nfunction main() {\n  run('x');\n}\n",
				"src/runner.ts": "export interface Runner {\n  run(x: string): string;\n}\n",
			},
			file: "src/app.ts", change: "return x.trim()",
			want: []string{"src/main.ts:3-5 main calls run"},
		},
		{
			name: "rust trait",
			repo: fakeRepo{
				"src/app.rs":  "pub fn run(x: &str) -> String {\n    x.trim().to_owned()\n}\n",
				"src/main.rs": "fn main() {\n    run(\"x\");\n}\n",
				"src/lib.rs":  "pub trait Runner {\n    fn run(x: &str) -> String;\n}\n",
			},
			file: "src/app.rs", change: "x.trim()",
			want: []string{"src/main.rs:1-3 main calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.file], tt.change)
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.file, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_GoFunctionCallers(t *testing.T) {
	const rootGo = "package cmd\n\nfunc ExitCode(err error) int {\n\treturn 1\n}\n"
	change := lineOf(t, rootGo, "return 1")

	tests := []struct {
		name   string
		caller string // a file calling something named ExitCode
		path   string
		want   []string
	}{
		{
			name:   "unqualified in the same package",
			path:   "cmd/run.go",
			caller: "package cmd\n\nfunc Run() int {\n\treturn ExitCode(nil)\n}\n",
			want:   []string{"cmd/run.go:3-5 Run calls ExitCode"},
		},
		{
			name:   "qualified with the package name",
			path:   "main.go",
			caller: "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "qualified with an import alias",
			path:   "main.go",
			caller: "package main\n\nimport c \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(c.ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "unqualified through a dot import",
			path:   "main.go",
			caller: "package main\n\nimport . \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(ExitCode(nil))\n}\n",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name:   "an alias for another package",
			path:   "main.go",
			caller: "package main\n\nimport cmd \"example.com/m/other\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
		},
		{
			name:   "a method of the same name",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\tvar exitErr *exec.ExitError\n\treturn exitErr.ExitCode()\n}\n",
		},
		{
			name:   "a method on a call's result",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\treturn wait().ExitCode()\n}\n",
		},
		{
			name:   "unqualified in another package",
			path:   "git/git.go",
			caller: "package git\n\nfunc Run() int {\n\tExitCode := func() int { return 0 }\n\treturn ExitCode()\n}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"cmd/root.go": rootGo, tt.path: tt.caller}
			got := findRelated(t, repo, addDiff(repo, "cmd/root.go", change, change), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_GoFunctionCallersByImport(t *testing.T) {
	const rootGo = "package cmd\n\nfunc ExitCode(err error) int {\n\treturn 1\n}\n"
	const libGo = "package lib\n\nfunc Do() int {\n\treturn 1\n}\n"

	tests := []struct {
		name   string
		repo   fakeRepo
		change string // the changed file
		want   []string
	}{
		{
			name: "an unaliased import of another package with the same name",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"github.com/other/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "an unaliased import of the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name: "a local variable named like the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"run/run.go":  "package run\n\nfunc Run() int {\n\tcmd := start()\n\treturn cmd.ExitCode()\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "a package named unlike its directory",
			repo: fakeRepo{
				"go.mod":        "module example.com/m\n",
				"genai/root.go": strings.Replace(rootGo, "package cmd", "package gemini", 1),
				"main.go":       "package main\n\nimport \"example.com/m/genai\"\n\nfunc main() {\n\tos.Exit(gemini.ExitCode(nil))\n}\n",
			},
			change: "genai/root.go",
			want:   []string{"main.go:5-7 main calls ExitCode"},
		},
		{
			name: "several dot imports",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport (\n\t. \"example.com/m/cmd\"\n\t. \"example.com/m/other\"\n)\n\nfunc main() {\n\tos.Exit(ExitCode(nil))\n}\n",
			},
			change: "cmd/root.go",
			want:   []string{"main.go:8-10 main calls ExitCode"},
		},
		{
			name: "a method on an index or call that mentions the package",
			repo: fakeRepo{
				"go.mod":      "module example.com/m\n",
				"cmd/root.go": rootGo,
				"main.go":     "package main\n\nimport \"example.com/m/cmd\"\n\nfunc main() {\n\t_ = values[cmd].ExitCode()\n\t_ = fn(cmd).ExitCode()\n\t_ = fn(cmd) .ExitCode()\n}\n",
			},
			change: "cmd/root.go",
		},
		{
			name: "a package in a nested module",
			repo: fakeRepo{
				"go.mod":            "module example.com/m\n",
				"tools/go.mod":      "module example.com/tools\n",
				"tools/cmd/root.go": rootGo,
				"tools/main.go":     "package main\n\nimport \"example.com/tools/cmd\"\n\nfunc main() {\n\tos.Exit(cmd.ExitCode(nil))\n}\n",
			},
			change: "tools/cmd/root.go",
			want:   []string{"tools/main.go:5-7 main calls ExitCode"},
		},
		{
			name: "the root package through an alias",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport l \"example.com/lib\"\n\nfunc X() int {\n\treturn l.Do()\n}\n",
			},
			change: "lib.go",
			want:   []string{"sub/x.go:5-7 X calls Do"},
		},
		{
			name: "the root package without an alias",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport \"example.com/lib\"\n\nfunc X() int {\n\treturn lib.Do()\n}\n",
			},
			change: "lib.go",
			want:   []string{"sub/x.go:5-7 X calls Do"},
		},
		{
			name: "the root package without a go.mod",
			repo: fakeRepo{
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport t \"example.com/other/tasks\"\n\nfunc X() int {\n\treturn t.Do()\n}\n",
			},
			change: "lib.go",
		},
		{
			name: "another package's function named like a root one",
			repo: fakeRepo{
				"go.mod":   "module example.com/lib\n\ngo 1.27\n",
				"lib.go":   libGo,
				"sub/x.go": "package sub\n\nimport \"example.com/other/tasks\"\n\nfunc X() int {\n\treturn tasks.Do()\n}\n",
			},
			change: "lib.go",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, tt.repo[tt.change], "return 1")
			got := findRelated(t, tt.repo, addDiff(tt.repo, tt.change, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A line of a long type that declares two names the change uses is shown
// once, labelled with both names, the same on every run.
func TestRelated_MembersOnOneLine(t *testing.T) {
	var b strings.Builder
	b.WriteString("package tui\n\ntype Model struct {\n\twidth, height int\n")
	for i := range 70 {
		fmt.Fprintf(&b, "\tfield%d string\n", i)
	}
	b.WriteString("}\n")
	repo := fakeRepo{
		"tui/model.go": b.String(),
		"tui/view.go":  "package tui\n\nfunc (m Model) View() int {\n\treturn m.width * m.height\n}\n",
	}

	// The members are a map, so one run may pass by chance.
	for range 20 {
		got := relatedTo(t, repo, "tui/view.go", "m.width * m.height")
		require.Equal(t, []string{"tui/model.go:4-4 height, width in Model, lines 3-75"}, got)
	}
}

// Members starting on one line and both cut to maxDefinitionLines end up
// with the same range; their order mustn't depend on the map.
func TestDefinitionPieces_SameCutRange(t *testing.T) {
	d := decl{path: "a.go", name: "T", start: 1, end: 400, members: map[string][]member{
		"a": {{span: span{10, 200}}},
		"b": {{span: span{10, 300}}},
	}}
	for range 20 {
		got := labels(definitionPieces(d, map[string]bool{"a": true, "b": true}))
		require.Equal(t, []string{"a.go:10-69 a in T, lines 1-400", "a.go:10-69 b in T, lines 1-400"}, got)
	}
}
