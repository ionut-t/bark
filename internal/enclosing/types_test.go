package enclosing

import (
	"fmt"
	"strings"
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// relatedTo returns the labels of the related code for a change of the
// line of file containing change.
func relatedTo(t *testing.T, repo fakeRepo, file, change string) []string {
	t.Helper()
	line := lineOf(t, repo[file], change)
	return labels(findRelated(t, repo, addDiff(repo, file, line, line), RelatedOptions{}))
}

const projectTS = `export interface Project {
  id: string;
  teamMembers?: string[];
}
`

const componentTS = `import { Project } from '../models/project';

export class ProjectComponent {
  project!: Project;

  count(p: Project, label: Label): number {
    return p.teamMembers.length;
  }

  names(): string[] {
    return this.project.teamMembers.map((m) => m.trim());
  }
}
`

func TestRelated_TypeScriptTypes(t *testing.T) {
	repo := fakeRepo{
		"src/models/project.ts":   projectTS,
		"src/models/label.ts":     "export type Label = string;\n",
		"src/app/component.ts":    componentTS,
		"src/app/unrelated.ts":    "export function project() {}\n",
		"src/models/project2.ts":  "export const Project = 1;\n",
		"src/app/members.spec.ts": "describe('Project', () => {});\n",
	}

	tests := []struct {
		name, change string
		want         []string
	}{
		{"a field read through this", "this.project.teamMembers", []string{"src/models/project.ts:1-4 definition of Project"}},
		// label isn't used on the line, so Label isn't shown.
		{"a parameter the line uses", "p.teamMembers.length", []string{"src/models/project.ts:1-4 definition of Project"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, relatedTo(t, repo, "src/app/component.ts", tt.change))
		})
	}
}

func TestRelated_AngularFields(t *testing.T) {
	repo := fakeRepo{
		"src/models/project.ts": projectTS,
		"src/app/store.ts":      "export class ProjectStore {\n  load(): void {}\n}\n",
		"src/app/component.ts": `import { Project } from '../models/project';
import { ProjectStore } from './store';

export class ProjectComponent {
  project = input.required<Project>();
  private store = inject(ProjectStore);

  names(): string[] {
    return this.project().teamMembers.map((m) => m.trim());
  }

  reload(): void {
    this.store.refresh();
  }
}
`,
	}

	assert.Equal(t, []string{"src/models/project.ts:1-4 definition of Project"}, relatedTo(t, repo, "src/app/component.ts", "teamMembers.map"))
	assert.Equal(t, []string{"src/app/store.ts:1-3 definition of ProjectStore"}, relatedTo(t, repo, "src/app/component.ts", "this.store.refresh"))
}

// A variable's type inferred from what a function returns is in the
// function's signature, followed one step further.
func TestRelated_InferredType(t *testing.T) {
	repo := fakeRepo{
		"src/models/project.ts": projectTS,
		"src/app/store.ts":      "import { Project } from '../models/project';\n\nexport function selected(): Project {\n  return load();\n}\n",
		"src/app/component.ts":  "import { selected } from './store';\n\nexport function names() {\n  const p = selected();\n  return p.teamMembers.map((m) => m.trim());\n}\n",
	}

	got := findRelated(t, repo, addDiff(repo, "src/app/component.ts", 4, 5), RelatedOptions{})

	assert.Equal(t, []string{"src/app/store.ts:3-5 definition of selected", "src/models/project.ts:1-4 definition of Project"}, labels(got))
}

// A class's bases are in its signature, followed one step further,
// however the base is written: in JavaScript the class_heritage's own
// expression (its grammar has no extends_clause), past a comment, a
// namespace or parentheses. Where the base is ns's, the bare name is
// another class's, so only the qualified lookup finds Base.
func TestRelated_ClassBase(t *testing.T) {
	for _, ext := range []string{".ts", ".js"} {
		for _, base := range []string{"Base", "ns.Base", "(ns).Base", "/* shared */ Base", "(Base)"} {
			t.Run(ext+" "+base, func(t *testing.T) {
				bare := "Base"
				if strings.Contains(base, "ns") {
					bare = "Other as Base"
				}
				repo := fakeRepo{
					"src/base" + ext: "export class Base {\n  load() {\n    return 1;\n  }\n}\nexport class Other {}\n",
					"src/sub" + ext:  "import { " + bare + " } from './base';\nimport * as ns from './base';\n\nexport class Sub extends " + base + " {}\n",
					"src/use" + ext:  "import { Sub } from './sub';\n\nexport function viaSub() {\n  const s = new Sub();\n  return s;\n}\n",
				}

				got := findRelated(t, repo, addDiff(repo, "src/use"+ext, 4, 5), RelatedOptions{})

				assert.Equal(t, []string{"src/sub" + ext + ":4-4 definition of Sub", "src/base" + ext + ":1-5 definition of Base"}, labels(got))
			})
		}
	}
}

// Of a long type, the members the change uses are shown.
func TestRelated_MembersOfLongTypes(t *testing.T) {
	var b strings.Builder
	b.WriteString("export interface Project {\n")
	for i := range 70 {
		fmt.Fprintf(&b, "  field%d: string;\n", i)
	}
	b.WriteString("  teamMembers?: string[];\n}\n")
	repo := fakeRepo{
		"src/models/project.ts": b.String(),
		"src/app/component.ts":  "import { Project } from '../models/project';\n\nexport function names(p: Project) {\n  return p.teamMembers.map((m) => m.trim());\n}\n",
	}
	members := lineOf(t, b.String(), "teamMembers")

	got := relatedTo(t, repo, "src/app/component.ts", "teamMembers")

	assert.Equal(t, []string{fmt.Sprintf("src/models/project.ts:%d-%d teamMembers in Project, lines 1-73", members, members)}, got)
}

const projectPy = `from pydantic import BaseModel, Field, field_validator

from app.base import BaseProject


class Project(BaseProject):
    team_members: list[str] | None = Field(default=None)
`

func TestRelated_Pydantic(t *testing.T) {
	base := "from pydantic import BaseModel\n\n\nclass BaseProject(BaseModel):\n    id: str\n"
	tests := []struct {
		name string
		repo fakeRepo
		file string
		// change is the text of the changed line.
		change string
		want   []string
	}{
		{
			name: "a parameter's annotation, and the model's base",
			repo: fakeRepo{
				"app/models.py": projectPy, "app/base.py": base,
				"app/api.py": "from app.models import Project\n\n\ndef names(project: Project) -> list[str]:\n    return [m.strip() for m in project.team_members]\n",
			},
			file: "app/api.py", change: "project.team_members",
			want: []string{"app/models.py:6-7 definition of Project", "app/base.py:4-5 definition of BaseProject"},
		},
		{
			name: "a model built with model_validate",
			repo: fakeRepo{
				"app/models.py": projectPy, "app/base.py": base,
				"app/api.py": "from app.models import Project\n\n\ndef names(data):\n    p = Project.model_validate(data)\n    return p.team_members\n",
			},
			file: "app/api.py", change: "model_validate",
			want: []string{"app/models.py:6-7 definition of Project", "app/base.py:4-5 definition of BaseProject"},
		},
		{
			name: "a model imported under an alias",
			repo: fakeRepo{
				"app/models.py": projectPy, "app/base.py": base,
				"app/api.py": "from app.models import Project as P\n\n\ndef names(p: P):\n    return p.team_members\n",
			},
			file: "app/api.py", change: "return p.team_members",
			want: []string{"app/models.py:6-7 definition of Project", "app/base.py:4-5 definition of BaseProject"},
		},
		{
			name: "a field set from an annotated parameter",
			repo: fakeRepo{
				"app/repo.py": "class Repo:\n    def load(self):\n        return 1\n",
				"app/svc.py":  "from app.repo import Repo\n\n\nclass Service:\n    def __init__(self, repo: Repo):\n        self.repo = repo\n\n    def run(self):\n        return self.repo.items\n",
			},
			file: "app/svc.py", change: "self.repo.items",
			want: []string{"app/repo.py:1-3 definition of Repo"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, relatedTo(t, tt.repo, tt.file, tt.change))
		})
	}
}

// A validator can change a field as much as its type: in a long model, the
// field and its validator are both shown.
func TestRelated_PydanticValidator(t *testing.T) {
	var b strings.Builder
	b.WriteString("class Project(BaseModel):\n")
	for i := range 70 {
		fmt.Fprintf(&b, "    field%d: str\n", i)
	}
	b.WriteString("    team_members: list[str] | None = None\n\n    @field_validator('team_members')\n    @classmethod\n    def default_members(cls, v):\n        return v or []\n")
	src := b.String()
	repo := fakeRepo{
		"app/models.py": src,
		"app/api.py":    "from app.models import Project\n\n\ndef names(p: Project):\n    return p.team_members\n",
	}
	field, validator := lineOf(t, src, "team_members: list"), lineOf(t, src, "@field_validator")

	got := relatedTo(t, repo, "app/api.py", "return p.team_members")

	assert.Equal(t, []string{
		fmt.Sprintf("app/models.py:%d-%d team_members in Project, lines 1-77", field, field),
		fmt.Sprintf("app/models.py:%d-%d team_members in Project, lines 1-77", validator, validator+3),
	}, got)
}

func TestRelated_GoTypes(t *testing.T) {
	project := func(pkg string) string {
		return "package " + pkg + "\n\ntype Project struct {\n\tMembers []string\n}\n"
	}
	tests := []struct {
		name string
		repo fakeRepo
		file string
		// change is the text of the changed line.
		change string
		want   []string
	}{
		{
			name: "a field read through the receiver",
			repo: fakeRepo{
				"go.mod":            "module example.com/x\n",
				"models/project.go": project("models"),
				"app/store.go":      "package app\n\nimport \"example.com/x/models\"\n\ntype Store struct {\n\tp models.Project\n}\n",
				"app/run.go":        "package app\n\nfunc (s *Store) Names() []string {\n\treturn s.p.Members\n}\n",
			},
			file: "app/run.go", change: "s.p.Members",
			want: []string{"app/store.go:5-7 definition of Store", "models/project.go:3-5 definition of Project"},
		},
		{
			name: "a type through an import alias",
			repo: fakeRepo{
				"go.mod":            "module example.com/x\n",
				"models/project.go": project("models"),
				"other/project.go":  project("other"),
				"third/project.go":  project("third"),
				"app/run.go":        "package app\n\nimport m \"example.com/x/models\"\n\nfunc Names(p *m.Project) []string {\n\treturn p.Members\n}\n",
			},
			file: "app/run.go", change: "p.Members",
			want: []string{"models/project.go:3-5 definition of Project"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, relatedTo(t, tt.repo, tt.file, tt.change))
		})
	}
}

func TestRelated_RustTypes(t *testing.T) {
	repo := fakeRepo{
		"src/models.rs": "pub struct Project {\n    pub members: Vec<String>,\n}\n\npub struct Team {\n    pub name: String,\n}\n",
		"src/app.rs":    "use crate::models::Project as P;\n\npub struct App {\n    team: Team,\n}\n\nimpl App {\n    pub fn names(&self, p: &P) -> usize {\n        p.members.len() + self.team.name.len()\n    }\n}\n",
	}

	assert.Equal(t, []string{
		"src/app.rs:3-5 definition of App",
		"src/models.rs:1-3 definition of Project",
		"src/models.rs:5-7 definition of Team",
	}, relatedTo(t, repo, "src/app.rs", "p.members.len()"))
}

// A bare type name never names an associated type, and a path through a
// type names nothing else (#364).
func TestRelated_RustAssociatedTypes(t *testing.T) {
	const keyDef = "src/key.rs:1-3 definition of Key"
	const schema = "pub trait Schema {\n    type Key;\n}\n\nimpl Schema for u8 {\n    type Key = u32;\n}\n"

	tests := []struct {
		name string
		code string
		line string
		want []string
	}{
		{
			name: "an imported name",
			code: "use crate::key::Key;\n\npub fn run(k: &Key) {}\n",
			line: "pub fn run",
			want: []string{keyDef},
		},
		{
			name: "a module path",
			code: "pub fn run(k: &crate::key::Key) {}\n",
			line: "pub fn run",
			want: []string{keyDef},
		},
		{
			name: "a struct literal",
			code: "use crate::key::Key;\n\npub fn run() {\n    let _ = Key { id: 1 };\n}\n",
			line: "let _",
			want: []string{keyDef},
		},
		{
			name: "a call on the type",
			code: "use crate::key::Key;\n\npub fn run() {\n    Key::build();\n}\n",
			line: "Key::build",
			want: []string{keyDef},
		},
		{
			name: "a module-level alias",
			code: "pub fn run(a: crate::key::Alias) {}\n",
			line: "pub fn run",
			want: []string{"src/key.rs:5-5 definition of Alias"},
		},
		{
			name: "through a qualified trait",
			code: "pub fn run(k: <u8 as crate::other::Other>::Key) {}\n",
			line: "pub fn run",
		},
		{
			name: "a struct literal through Self",
			code: "impl Other for u8 {\n    fn run() {\n        let _ = Self::Key { id: 1 };\n    }\n}\n",
			line: "let _",
		},
		{
			name: "a tuple struct call through a generic parameter",
			code: "pub fn run<T: Other>() {\n    T::Key(1);\n}\n",
			line: "T::Key",
		},
		{
			name: "a call through Self",
			code: "impl Other for u8 {\n    fn run() {\n        Self::Key::build();\n    }\n}\n",
			line: "Self::Key",
		},
		{
			name: "a call through a qualified trait",
			code: "pub fn run() {\n    <u8 as Other>::Key::build();\n}\n",
			line: "::build",
		},
		{
			name: "through a lowercase generic parameter",
			code: "pub fn run<source: Other>(k: source::Key) {}\n",
			line: "pub fn run",
		},
		{
			name: "through a lowercase generic parameter of the impl",
			code: "impl<source: Other> Other for Vec<source> {\n    fn run(k: source::Key) {}\n}\n",
			line: "fn run",
		},
		{
			name: "through a lowercase generic parameter of a struct",
			code: "pub struct Run<source: Other> {\n    k: source::Key,\n}\n",
			line: "k: source",
		},
		{
			name: "a struct literal through a lowercase generic parameter",
			code: "pub fn run<source: Other>() {\n    let _ = source::Key { id: 1 };\n}\n",
			line: "let _",
		},
		{
			name: "a call through a lowercase generic parameter",
			code: "pub fn run<source: Other>() {\n    source::Key::build();\n}\n",
			line: "::build",
		},
		{
			name: "a function of a lowercase generic parameter",
			code: "pub fn run<source: Other>() {\n    source::load();\n}\n",
			line: "::load",
		},
		{
			name: "a call on a generic parameter of the name",
			code: "pub fn run<Key: Other>() {\n    Key::build();\n}\n",
			line: "::build",
		},
		{
			name: "an import in a module inside a generic function",
			code: "fn outer<Key>() {\n    mod inner {\n        use crate::key::Key;\n\n        fn run(k: Key) {}\n    }\n}\n",
			line: "fn run",
			want: []string{keyDef},
		},
		{
			name: "an import in a function inside a generic function",
			code: "fn outer<Key>() {\n    fn inner() {\n        use crate::key::Key;\n\n        let _: Option<Key> = None;\n    }\n}\n",
			line: "let _",
			want: []string{keyDef},
		},
		{
			name: "a generic parameter of the trait around the function",
			code: "pub trait Run<Key> {\n    fn run(k: Key);\n}\n",
			line: "fn run",
		},
		{
			name: "a module path beside a generic parameter of the name",
			code: "pub fn run<Key: Other>(k: crate::key::Key) {}\n",
			line: "pub fn run",
			want: []string{keyDef},
		},
		{
			name: "a binding in a bound",
			code: "pub fn run(k: impl Other<Key = u32>) {}\n",
			line: "pub fn run",
		},
		{
			name: "its declaration in a trait",
			code: "pub trait Local {\n    type Key;\n}\n",
			line: "type Key",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"src/key.rs":    "pub struct Key {\n    pub id: u32,\n}\n\npub type Alias = u32;\n\npub fn load() {}\n",
				"src/schema.rs": schema,
				"src/run.rs":    tt.code,
			}

			assert.ElementsMatch(t, tt.want, relatedTo(t, repo, "src/run.rs", tt.line))
		})
	}
}

// A name is capitalised by its first letter, whatever its script: Éclair
// is, école isn't.
func TestCapitalisedNames(t *testing.T) {
	_, ok := typeQualifier(call{qualifier: "école", name: "load", kind: refCall})
	assert.False(t, ok)
	q, ok := typeQualifier(call{qualifier: "Éclair", name: "load", kind: refCall})
	assert.True(t, ok)
	assert.Equal(t, "Éclair", q.name)

	src := []byte("const a = inject(école);\nconst b = inject(Éclair);\nconst c = new équipe();\n")
	lang := grammars.DetectLanguage("a.ts").Language()
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	require.NoError(t, err)
	assert.Equal(t, []call{{name: "Éclair", kind: refType}}, injected(tree.RootNode(), lang, src))
}
