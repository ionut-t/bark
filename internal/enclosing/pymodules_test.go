package enclosing

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pyRepo is a src-layout Python package with three classes named Project:
// a model, a schema and a report row, too many for a lookup by name to
// pick from. Packages re-export their modules' names from __init__.py.
func pyRepo(p, content string) fakeRepo {
	repo := fakeRepo{
		"pyproject.toml":                    "[project]\nname = \"taskhub\"\n",
		"src/taskhub/__init__.py":           "",
		"src/taskhub/models/__init__.py":    "from .base import Base\nfrom .project import Project\n",
		"src/taskhub/models/base.py":        "class Base:\n    id: int\n",
		"src/taskhub/models/project.py":     "from datetime import datetime\n\nfrom .base import Base\n\n\nclass Project(Base):\n    name: str\n    archived_at: datetime | None = None\n",
		"src/taskhub/schemas/__init__.py":   "from .project import *\n",
		"src/taskhub/schemas/project.py":    "from pydantic import BaseModel\n\n\nclass Project(BaseModel):\n    team_members: list[str] = []\n",
		"src/taskhub/reporting/__init__.py": "",
		"src/taskhub/reporting/summary.py":  "from dataclasses import dataclass\n\n\n@dataclass\nclass Project:\n    name: str\n    team_size: int\n",
		"src/taskhub/services/__init__.py":  "",
		"src/taskhub/services/projects.py":  "from taskhub.models import Project\n\n\ndef to_out(project: Project) -> dict:\n    return {\"name\": project.name}\n",
	}
	repo[p] = content
	return repo
}

func TestRelated_PythonImports(t *testing.T) {
	model := []string{"src/taskhub/models/project.py:6-8 definition of Project", "src/taskhub/models/base.py:1-2 definition of Base"}
	schema := []string{"src/taskhub/schemas/project.py:4-5 definition of Project"}
	tests := []struct {
		name, path, content string
		want                []string
	}{
		{
			name:    "an absolute import through a package's __init__",
			path:    "src/taskhub/services/feed.py",
			content: "from taskhub.models import Project\n\n\ndef label(project: Project) -> str:\n    return project.archived_at.date().isoformat()\n",
			want:    model,
		},
		{
			name:    "a relative import under an alias, through a star import",
			path:    "src/taskhub/api/routes.py",
			content: "from ..schemas import Project as ProjectOut\n\n\ndef size(out: ProjectOut) -> int:\n    return len(out.team_members)\n",
			want:    schema,
		},
		{
			name:    "a module imported under an alias",
			path:    "src/taskhub/services/feed.py",
			content: "import taskhub.models as m\n\n\ndef label(project: m.Project) -> str:\n    return project.name\n",
			want:    model,
		},
		{
			name:    "a package imported from its parent, beside a same-named class",
			path:    "src/taskhub/reporting/feed.py",
			content: "from .. import models\nfrom .summary import Project\n\n\ndef label(project: models.Project) -> str:\n    return project.name\n",
			want:    model,
		},
		{
			name:    "a class passed as a value",
			path:    "src/taskhub/services/feed.py",
			content: "from taskhub.models import Project\n\n\ndef load(db, project_id):\n    return db.get(Project, project_id)\n",
			want:    model,
		},
		{
			// Project after models. is an attribute, not the Project
			// imported from summary.
			name:    "an attribute named like an imported class",
			path:    "src/taskhub/reporting/feed.py",
			content: "from .. import models\nfrom .summary import Project\n\n\ndef build(n):\n    return models.Project(name=n, Project=n)\n",
			want:    []string{"src/taskhub/models/project.py:6-8 definition of Project", "src/taskhub/models/base.py:1-2 definition of Base"},
		},
		{
			// Two imports bind Project: neither is trusted, and three
			// classes of that name are too many to show.
			name:    "a function-local import of another class of the same name",
			path:    "src/taskhub/services/feed.py",
			content: "from taskhub.models import Project\n\n\ndef label(project: Project) -> str:\n    return project.name\n\n\ndef other():\n    from taskhub.schemas import Project\n\n    return Project\n",
		},
		{
			name:    "an import with a fallback",
			path:    "src/taskhub/services/feed.py",
			content: "try:\n    from taskhub.models import Project\nexcept ImportError:\n    from taskhub.schemas import Project\n\n\ndef label(project: Project) -> str:\n    return project.name\n",
		},
		{
			name:    "the same import twice",
			path:    "src/taskhub/services/feed.py",
			content: "from taskhub.models import Project\n\n\ndef label(project: Project) -> str:\n    return project.name\n\n\ndef other():\n    from taskhub.models import Project\n\n    return Project\n",
			want:    model,
		},
		{
			name:    "a decorated class",
			path:    "src/taskhub/services/feed.py",
			content: "from taskhub.reporting.summary import Project\n\n\ndef label(row: Project) -> str:\n    return row.name\n",
			want:    []string{"src/taskhub/reporting/summary.py:5-7 definition of Project"},
		},
		{
			name:    "a function called through a module alias",
			path:    "src/taskhub/api/routes.py",
			content: "from ..services import projects as project_service\n\n\ndef show(p):\n    return project_service.to_out(p)\n",
			want:    []string{"src/taskhub/services/projects.py:4-5 definition of to_out"},
		},
		{
			name:    "an import only for type checking",
			path:    "src/taskhub/services/feed.py",
			content: "from typing import TYPE_CHECKING\n\nif TYPE_CHECKING:\n    from taskhub.models import Project\n\n\ndef label(project: \"Project\") -> str:\n    return project.name\n",
			want:    model,
		},
		{
			name:    "a test outside the src directory",
			path:    "tests/test_feed.py",
			content: "from taskhub.schemas import Project\n\n\ndef test_size():\n    assert Project().team_members == []\n",
			want:    schema,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := pyRepo(tt.path, tt.content)
			marker := "    return"
			if tt.path == "tests/test_feed.py" {
				marker = "    assert"
			}
			line := lineOf(t, tt.content, marker)
			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// A name imported from a module outside the repository is that module's,
// not a same-named declaration of the repository.
func TestRelated_PythonThirdPartyImport(t *testing.T) {
	repo := fakeRepo{
		"app/thing.py": "class Thing:\n    size: int\n",
		"app/api.py":   "from somepkg import Thing\n\n\ndef size(t: Thing) -> int:\n    return t.size\n",
	}
	got := findRelated(t, repo, addDiff(repo, "app/api.py", 5, 5), RelatedOptions{})
	assert.Empty(t, labels(got), "somepkg's Thing isn't app's")
}

// A method called on what a package's value holds or returns is the
// package's, not any method of the name in the repository, unless a
// package's function may be returning a repository value it was given.
func TestRelated_PythonPackageReceivers(t *testing.T) {
	addGuest := []string{"app/guests.py:2-3 definition of add_guest"}
	tests := []struct {
		name, imports, receiver string
		want                    []string
	}{
		{name: "a function's result", imports: "import ics", receiver: `ics("a")`},
		{name: "an element", imports: "import ics", receiver: `ics["a"]`},
		{name: "an element by a variable", imports: "from ics import events", receiver: `events[x]`},
		{name: "literal arguments of each kind", imports: "from ics import load", receiver: `load("a" "b", 1, 2.5, -1, None, strict=True, lazy=False)`},
		{name: "no arguments", imports: "from ics import load", receiver: `load()`},
		{name: "a comment in the arguments", imports: "from ics import load", receiver: "load(  # first\n        \"a\")"},
		{name: "a field of a result", imports: "from ics import load", receiver: `load("a").calendar`},
		{name: "a result of an element", imports: "from ics import events", receiver: `events["a"](x)`},
		{name: "in parentheses", imports: "from ics import events", receiver: `(events["a"])`},
		{name: "literal arguments in parentheses", imports: "from ics import load", receiver: `load(("a"), (-(1)), strict=(True))`},
		{name: "an awaited result", imports: "import ics", receiver: `(await ics.connect("a"))`},
		{name: "an instance of a class", imports: "from ics import Calendar", receiver: `Calendar(x)`},
		{name: "an instance of a class under an alias", imports: "from ics import Calendar as cal", receiver: `cal(x)`},
		{name: "a value given to a function", imports: "from ics import inject", receiver: `inject(x)`, want: addGuest},
		{name: "a value given by keyword", imports: "from ics import inject", receiver: `inject("a", cls=x)`, want: addGuest},
		{name: "values given unpacked", imports: "from ics import inject", receiver: `inject(*x)`, want: addGuest},
		{name: "values given by a generator", imports: "from ics import inject", receiver: `inject(y for y in x)`, want: addGuest},
		{name: "a field of a value given", imports: "from ics import inject", receiver: `inject(x).guests`, want: addGuest},
		{name: "a value given, and called again", imports: "from ics import inject", receiver: `inject(x)("a")`, want: addGuest},
		{name: "a value given to an awaited function", imports: "import asyncio", receiver: `(await asyncio.wait_for(x, 5))`, want: addGuest},
		{name: "a value given to an awaited method of a class", imports: "from ics import Pool", receiver: `(await Pool(1).run(x))`, want: addGuest},
		{name: "a function under a capitalized alias", imports: "from ics import inject as Inject", receiver: `Inject(x)`, want: addGuest},
		{name: "a parameter named like the package", imports: "import x", receiver: `x["a"]`, want: addGuest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := tt.imports + "\n\n\nasync def run(x):\n    return " + tt.receiver + ".add_guest(1)\n"
			repo := fakeRepo{
				"app/guests.py": "class Guests:\n    def add_guest(self, guest):\n        return guest\n",
				"app/run.py":    src,
			}
			first := lineOf(t, src, "    return")
			last := lineOf(t, src, ".add_guest")

			got := findRelated(t, repo, addDiff(repo, "app/run.py", first, last), RelatedOptions{})

			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestPyModuleBases(t *testing.T) {
	tests := []struct {
		from, module string
		want         []string
	}{
		{"src/pkg/a/b.py", ".c", []string{"src/pkg/a/c"}},
		{"src/pkg/a/b.py", "..c.d", []string{"src/pkg/c/d"}},
		{"src/pkg/a/b.py", "..", []string{"src/pkg"}},
		{"pkg/b.py", "...c", nil}, // above the repository
		{"src/pkg/a/b.py", "pkg.c", []string{"src/pkg/a/pkg/c", "src/pkg/a/src/pkg/c", "src/pkg/pkg/c", "src/pkg/src/pkg/c", "src/pkg/c", "src/src/pkg/c", "pkg/c"}},
	}
	for _, tt := range tests {
		t.Run(tt.from+" "+tt.module, func(t *testing.T) {
			assert.Equal(t, tt.want, pyModuleBases(tt.from, tt.module))
		})
	}
}

// pyRunners is a package with two functions named run, each imported
// inside the one CLI command that uses it, and each module imported under
// one alias inside the one operation that uses it: one name, two
// bindings, each in its own function's scope.
func pyRunners() fakeRepo {
	return fakeRepo{
		"pkg/__init__.py": "",
		"pkg/server.py":   "def run(purge=False):\n    return purge\n",
		"pkg/webapp.py":   "def run(host, port):\n    return host, port\n",
		"pkg/ops.py":      "def stop():\n    from pkg import server as backend\n\n    backend.run()\n\n\ndef serve():\n    from pkg import webapp as backend\n\n    backend.run(1, 2)\n",
		"pkg/cli.py":      "def daemon_start(purge):\n    from pkg.server import run\n\n    run(purge=purge)\n\n\ndef web(host, port):\n    from pkg.webapp import DEFAULT, run\n\n    run(host=host, port=port)\n",
	}
}

func TestRelated_PythonFunctionScopedImports(t *testing.T) {
	// An import inside a function binds the name there: a call in that
	// function is the import's, whatever another function imports.
	tests := []struct {
		name, path, changed string
		want                []string
	}{
		{
			name:    "callers of the function one command imports",
			path:    "pkg/webapp.py",
			changed: "return host, port",
			want:    []string{"pkg/cli.py:7-10 web calls run", "pkg/ops.py:7-10 serve calls run"},
		},
		{
			name:    "callers of the function the other command imports",
			path:    "pkg/server.py",
			changed: "return purge",
			want:    []string{"pkg/cli.py:1-4 daemon_start calls run", "pkg/ops.py:1-4 stop calls run"},
		},
		{
			name:    "the definition a command's call resolves to",
			path:    "pkg/cli.py",
			changed: "run(host=host, port=port)",
			want:    []string{"pkg/webapp.py:1-2 definition of run"},
		},
		{
			name:    "the definition a call through a module alias resolves to",
			path:    "pkg/ops.py",
			changed: "backend.run()",
			want:    []string{"pkg/server.py:1-2 definition of run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := pyRunners()
			line := lineOf(t, repo[tt.path], tt.changed)
			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_PythonShadowedImports(t *testing.T) {
	// A parameter or local of an imported name, or of the module it is
	// called through, is another value: no import tells what it is. Two
	// imports of one package bind the same package, not two values.
	tests := []struct {
		name, content string
		want          []string
	}{
		{
			name:    "a parameter named like a module another function imports",
			content: "def stop():\n    from pkg import server as backend\n\n    backend.run()\n\n\ndef other(backend):\n    backend.run()\n",
			want:    []string{"pkg/x.py:1-4 stop calls run"},
		},
		{
			name:    "a parameter named like a module the file imports",
			content: "from pkg import server as backend\n\n\ndef other(backend):\n    backend.run()\n",
		},
		{
			name:    "a parameter named like a function the file imports",
			content: "from pkg.server import run\n\n\ndef other(run):\n    run()\n",
		},
		{
			name:    "two imports of one package's modules",
			content: "def other():\n    import pkg.server\n    import pkg.webapp\n\n    pkg.server.run()\n\n\ndef web():\n    import pkg.server\n    import pkg.webapp\n\n    pkg.webapp.run(1, 2)\n",
			want:    []string{"pkg/x.py:1-5 other calls run"},
		},
		{
			name:    "a package and one of its modules imported",
			content: "def other():\n    import pkg\n    import pkg.server\n\n    pkg.server.run()\n",
			want:    []string{"pkg/x.py:1-5 other calls run"},
		},
		{
			name:    "a function's import bound again",
			content: "def other():\n    from pkg.server import run\n    run = wrap(run)\n    run()\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := pyRunners()
			repo["pkg/x.py"] = tt.content
			delete(repo, "pkg/cli.py")
			delete(repo, "pkg/ops.py")
			line := lineOf(t, repo["pkg/server.py"], "return purge")
			got := findRelated(t, repo, addDiff(repo, "pkg/server.py", line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

func TestRelated_PythonFunctionScopedDottedCalls(t *testing.T) {
	// A call through a function's import and on into a submodule
	// (sub.server.run() after from pkg import sub) is that submodule's,
	// not that of what the file imports as sub.server.
	repo := fakeRepo{
		"pkg/__init__.py":     "",
		"pkg/sub/__init__.py": "",
		"pkg/sub/server.py":   "def run():\n    return 1\n",
		"sub/__init__.py":     "",
		"sub/server.py":       "def run():\n    return 2\n",
		"app/__init__.py":     "",
		"app/cli.py":          "import sub.server\n\n\ndef other():\n    from pkg import sub\n\n    sub.server.run()\n\n\ndef top():\n    sub.server.run()\n",
	}
	tests := []struct {
		name, path, changed string
		want                []string
	}{
		{
			name:    "the submodule of the function's import",
			path:    "pkg/sub/server.py",
			changed: "return 1",
			want:    []string{"app/cli.py:4-7 other calls run"},
		},
		{
			name:    "the module the file imports",
			path:    "sub/server.py",
			changed: "return 2",
			want:    []string{"app/cli.py:10-11 top calls run"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := lineOf(t, repo[tt.path], tt.changed)
			got := findRelated(t, repo, addDiff(repo, tt.path, line, line), RelatedOptions{})
			assert.Equal(t, tt.want, labels(got))
		})
	}
}

// Python names are read NFKC normalized, each on its own: one that would
// read as a keyword stays as written without holding back the others, and
// Go's stream-safe U+034F, which Python doesn't insert, isn't taken. Past
// 30 combining marks, a name is normalized when all are of one class, so
// Python's reordering leaves them as they are, and stays as written when
// not, even when composition takes one of them into the letter before.
func TestParse_PythonSpellings(t *testing.T) {
	marks := "x" + strings.Repeat("\u0301", 31)
	acutes := strings.Repeat("\u0301", 31)
	mixed := strings.Repeat("\u0301", 30) + "\u0327"
	tests := []struct {
		name, src, want string
	}{
		{
			name: "compatibility forms",
			src:  "def ﬁnal():\n    return ﬁnal\n",
			want: "def final():\n    return final\n",
		},
		{
			name: "a keyword stays, a soft keyword is a name",
			src:  "def ｍatch():\n    pass\n\n\nｍatch()\nｃｌａｓｓ = 1\n",
			want: "def match():\n    pass\n\n\nmatch()\nｃｌａｓｓ = 1\n",
		},
		{
			name: "no stream-safe insertion",
			src:  marks + " = 1\nﬁnal = " + marks + "\n",
			want: marks + " = 1\nfinal = " + marks + "\n",
		},
		{
			name: "past 30 marks of one class",
			src:  "ﬁnalx" + acutes + " = 1\n",
			want: "finalx" + acutes + " = 1\n",
		},
		{
			name: "a short run of mixed marks",
			src:  "ﬁnax\u0301\u0327x" + acutes + " = 1\n",
			want: "finax\u0327\u0301x" + acutes + " = 1\n",
		},
		{
			name: "past 30 marks Python reorders",
			src:  "ﬁnalx" + mixed + " = 1\n",
			want: "ﬁnalx" + mixed + " = 1\n",
		},
		{
			name: "past 30 marks, one composed, Python reorders",
			src:  "ﬁnala" + mixed + " = 1\n",
			want: "ﬁnala" + mixed + " = 1\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := parse("app/a.py", []byte(tt.src))
			require.NotNil(t, f)
			assert.Equal(t, strings.Split(strings.TrimSuffix(tt.want, "\n"), "\n"), f.lines)
		})
	}
}
