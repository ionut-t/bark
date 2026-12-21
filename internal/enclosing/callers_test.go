package enclosing

import (
	"cmp"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Over maxCallSites, a caller whose call is proven to reach the changed
// function is still counted and shown: a method called through this,
// whose receiver's type is the method's class, and a component's
// template.
func TestCallers_OverTheCapKeepsProvenCallers(t *testing.T) {
	var store strings.Builder
	store.WriteString("export class Store {\n  refresh() {\n    return 1;\n  }\n")
	for i := range maxCallSites + 1 {
		fmt.Fprintf(&store, "\n  m%02d() {\n    return this.refresh();\n  }\n", i)
	}
	store.WriteString("}\n")

	t.Run("a method called through this", func(t *testing.T) {
		repo := fakeRepo{"src/store.ts": store.String()}
		got := labels(findRelated(t, repo, addDiff(repo, "src/store.ts", 3, 3), RelatedOptions{}))

		require.Len(t, got, maxCallers)
		assert.Contains(t, got[0], " m00 calls refresh; 4 of 13 callers")
	})

	t.Run("a component's template", func(t *testing.T) {
		const head = "import { Component } from '@angular/core';\n\n" +
			"@Component({\n  selector: 'app-x',\n  templateUrl: './x.component.html',\n})\n"
		repo := fakeRepo{
			"src/x.component.ts":   head + strings.Replace(store.String(), "class Store", "class XComponent", 1),
			"src/x.component.html": "<button (click)=\"refresh()\">Refresh</button>\n",
		}
		line := lineOf(t, repo["src/x.component.ts"], "return 1")
		got := labels(findRelated(t, repo, addDiff(repo, "src/x.component.ts", line, line), RelatedOptions{}))

		// The template is the 14th; same-file callers come first.
		require.Len(t, got, maxCallers)
		assert.Equal(t, "src/x.component.ts:12-14 m00 calls refresh; 4 of 14 callers", got[0])
	})
}

// A Rust call written with a repository path (crate::, self::, super::,
// a module the caller declares, or a use of one) is the changed
// function's caller only if the path resolves to its module, through
// pub use re-exports. A path that can't be resolved (a mod with a #[path]
// attribute) is left out, and so is a method call: method syntax never
// calls a free function.
func TestCallers_RustRepositoryPaths(t *testing.T) {
	const render = "pub fn render() -> u8 {\n    1\n}\n"
	tests := []struct {
		name   string
		caller string // src/app.rs
		want   bool
	}{
		{name: "crate path", caller: "fn caller() -> u8 {\n    crate::alpha::render()\n}\n", want: true},
		{name: "another module's function", caller: "fn caller() -> u8 {\n    crate::beta::render()\n}\n"},
		{name: "super path", caller: "fn caller() -> u8 {\n    super::alpha::render()\n}\n", want: true},
		{name: "self path in the parent", caller: "fn caller() -> u8 {\n    self::render()\n}\n"},
		{
			name:   "super from an inline module",
			caller: "mod nested {\n    fn caller() -> u8 {\n        super::super::alpha::render()\n    }\n}\n",
			want:   true,
		},
		{name: "a pub use re-export", caller: "fn caller() -> u8 {\n    crate::render()\n}\n", want: true},
		{name: "a use of the function", caller: "use crate::alpha::render;\n\nfn caller() -> u8 {\n    render()\n}\n", want: true},
		{name: "a use of another module's", caller: "use crate::beta::render;\n\nfn caller() -> u8 {\n    render()\n}\n"},
		{name: "a use of the module", caller: "use crate::alpha;\n\nfn caller() -> u8 {\n    alpha::render()\n}\n", want: true},
		{name: "a use of another module", caller: "use crate::beta as alpha;\n\nfn caller() -> u8 {\n    alpha::render()\n}\n"},
		{name: "a method of the name", caller: "fn caller(x: &X) -> u8 {\n    x.render()\n}\n"},
		{name: "a method of the name on self's field", caller: "fn caller(&self) -> u8 {\n    self.machine.render()\n}\n"},
		{name: "a method of the name in a macro", caller: "fn caller(x: &X) {\n    assert_eq!(x.render(), 1);\n}\n"},
		{name: "another module's in a macro", caller: "fn caller() {\n    assert_eq!(crate::beta::render(), 1);\n}\n"},
		{name: "the function's path in a macro", caller: "fn caller() {\n    assert_eq!(crate::alpha::render(), 1);\n}\n", want: true},
		{name: "a module with a path attribute", caller: "fn caller() -> u8 {\n    crate::gamma::render()\n}\n"},
		{name: "a path through a missing module", caller: "fn caller() -> u8 {\n    crate::delta::render()\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/lib.rs":   "mod alpha;\nmod beta;\nmod app;\n#[path = \"other.rs\"]\nmod gamma;\n\npub use alpha::render;\n",
				"src/alpha.rs": render,
				"src/beta.rs":  render,
				"src/other.rs": render,
				"src/app.rs":   tt.caller,
			}

			got := labels(findRelated(t, repo, addDiff(repo, "src/alpha.rs", 2, 2), RelatedOptions{}))

			var want []string
			if tt.want {
				want = []string{fmt.Sprintf("src/app.rs:%d-%d caller calls render", lineOf(t, tt.caller, "fn caller"), lineOf(t, tt.caller, "fn caller")+2)}
			}
			assert.Equal(t, want, got)
		})
	}
}

// A Rust file's module is found by Cargo's layouts; one that can't be
// told leaves a repository path's call out.
func TestCallers_RustModuleLayouts(t *testing.T) {
	const (
		cargo  = "[package]\nname = \"app\"\nedition = \"2021\"\n"
		render = "pub fn render() -> u8 {\n    1\n}\n"
		caller = "fn caller() -> u8 {\n    crate::ui::alpha::render()\n}\n"
	)
	tests := []struct {
		name    string
		repo    fakeRepo
		changed string
		line    string // the changed line; "1" when empty
		want    bool
	}{
		{
			name: "mod.rs",
			repo: fakeRepo{
				"src/lib.rs":      "mod ui;\nmod app;\n",
				"src/ui/mod.rs":   "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
			want:    true,
		},
		{
			name: "a parent module's file beside its directory",
			repo: fakeRepo{
				"src/lib.rs":      "mod ui;\nmod app;\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
			want:    true,
		},
		{
			name: "an inline module",
			repo: fakeRepo{
				"src/lib.rs": "mod ui {\n    pub mod alpha {\n        pub fn render() -> u8 {\n            1\n        }\n    }\n}\nmod app;\n",
			},
			changed: "src/lib.rs",
			want:    true,
		},
		{
			name: "another inline module's function",
			repo: fakeRepo{
				"src/lib.rs": "mod ui {\n    pub mod alpha {\n        pub fn render() -> u8 {\n            1\n        }\n    }\n" +
					"    pub mod beta {\n        pub fn render() -> u8 {\n            2\n        }\n    }\n}\nmod app;\n",
			},
			changed: "src/lib.rs",
			line:    "2",
		},
		{
			name: "a binary crate",
			repo: fakeRepo{
				"src/main.rs":     "mod ui;\nmod app;\n\nfn main() {}\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
			want:    true,
		},
		{
			name: "both ui.rs and ui/mod.rs",
			repo: fakeRepo{
				"src/lib.rs":      "mod ui;\nmod app;\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/mod.rs":   "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
		},
		{
			name: "a module declared twice",
			repo: fakeRepo{
				"src/lib.rs":      "#[cfg(unix)]\nmod ui;\n#[cfg(not(unix))]\nmod ui;\nmod app;\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
		},
		{
			name: "a file no crate root reaches",
			repo: fakeRepo{
				"src/lib.rs":      "mod app;\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.repo["Cargo.toml"] = cargo
			tt.repo["src/app.rs"] = caller
			match := cmp.Or(tt.line, "1")
			line := lineOf(t, tt.repo[tt.changed], match)

			got := labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.changed, line, line), RelatedOptions{}))

			var want []string
			if tt.want {
				want = []string{"src/app.rs:1-3 caller calls render"}
			}
			assert.Equal(t, want, got)
		})
	}
}

// A path through a workspace crate's name (other_crate::a::f, a use of
// one, or its own package's from its tests) resolves from that crate's
// library, through its pub use re-exports.
func TestCallers_RustWorkspaceCratePaths(t *testing.T) {
	const render = "pub fn render() -> u8 {\n    1\n}\n"
	tests := []struct {
		name   string
		path   string // the caller's file
		caller string
		want   bool
	}{
		{name: "the crate's path", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    my_common::alpha::render()\n}\n", want: true},
		{name: "another module's", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    my_common::beta::render()\n}\n"},
		{name: "a use of another module", path: "crates/app/src/a.rs", caller: "use my_common::beta;\n\nfn caller() -> u8 {\n    beta::render()\n}\n"},
		{name: "a use of the function", path: "crates/app/src/a.rs", caller: "use my_common::alpha::render;\n\nfn caller() -> u8 {\n    render()\n}\n", want: true},
		{name: "a re-export", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    my_common::render()\n}\n", want: true},
		{name: "a re-export of another crate's", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    my_common::gamma::render()\n}\n"},
		{name: "its own package's test", path: "crates/common/tests/it.rs", caller: "fn caller() -> u8 {\n    my_common::alpha::render()\n}\n", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":                 "[workspace]\nmembers = [\"crates/*\"]\n",
				"crates/common/Cargo.toml":   "[package]\nname = \"my-common\"\nedition = \"2021\"\n",
				"crates/common/src/lib.rs":   "pub mod alpha;\npub mod beta;\npub mod gamma;\n\npub use alpha::render;\n",
				"crates/common/src/alpha.rs": render,
				"crates/common/src/beta.rs":  render,
				"crates/common/src/gamma.rs": "pub use other_lib::render;\n",
				"crates/app/Cargo.toml":      "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"crates/app/src/lib.rs":      "mod a;\n",
				tt.path:                      tt.caller,
			}

			got := labels(findRelated(t, repo, addDiff(repo, "crates/common/src/alpha.rs", 2, 2), RelatedOptions{}))

			var want []string
			if tt.want {
				want = []string{fmt.Sprintf("%s:%d-%d caller calls render", tt.path, lineOf(t, tt.caller, "fn caller"), lineOf(t, tt.caller, "fn caller")+2)}
			}
			assert.Equal(t, want, got)
		})
	}
}

// Over maxCallSites, Rust calls whose repository path resolves to the
// changed function are proven callers.
func TestCallers_RustPathsOverTheCap(t *testing.T) {
	repo := fakeRepo{
		"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
		"src/alpha.rs": "pub fn render() -> u8 {\n    1\n}\n",
	}

	var lib strings.Builder
	lib.WriteString("mod alpha;\n")
	for i := range maxCallSites + 1 {
		fmt.Fprintf(&lib, "mod c%02d;\n", i)
		repo[fmt.Sprintf("src/c%02d.rs", i)] = fmt.Sprintf("fn c%02d() -> u8 {\n    crate::alpha::render()\n}\n", i)
	}
	repo["src/lib.rs"] = lib.String()

	got := labels(findRelated(t, repo, addDiff(repo, "src/alpha.rs", 2, 2), RelatedOptions{}))

	require.Len(t, got, maxCallers)
	assert.Equal(t, "src/c00.rs:1-3 c00 calls render; 4 of 13 callers", got[0])
}

// Calls the line pattern misses are found by the parse: a Rust turbofish
// call and a TypeScript call whose ( is on the next line. One in a Rust
// macro's arguments, which the parse doesn't read, still is by the
// pattern.
func TestCallers_CallFormsTheLinePatternMisses(t *testing.T) {
	t.Run("Rust turbofish", func(t *testing.T) {
		repo := fakeRepo{
			"src/parse.rs": "pub fn parse<T>() -> u8 {\n    1\n}\n",
			"src/use.rs":   "fn caller() -> u8 {\n    parse::<u8>()\n}\n",
		}
		assertCallers(t, repo, "src/parse.rs", "    1", []string{"caller calls parse"}, nil)
	})

	t.Run("Rust call in a macro's arguments", func(t *testing.T) {
		repo := fakeRepo{
			"src/parse.rs": "pub fn parse() -> u8 {\n    1\n}\n",
			"src/use.rs":   "fn caller() {\n    print!(\"{}\", parse());\n}\n",
		}
		assertCallers(t, repo, "src/parse.rs", "    1", []string{"caller calls parse"}, nil)
	})

	t.Run("TypeScript call on the next line", func(t *testing.T) {
		repo := fakeRepo{
			"src/format.ts": "export function format(x: number) {\n  return x;\n}\n",
			"src/use.ts":    "import { format } from './format';\n\nexport function caller() {\n  return format\n    (1);\n}\n",
		}
		assertCallers(t, repo, "src/format.ts", "return x", []string{"caller calls format"}, nil)
	})
}

// A default export imported under another name is found in files that
// never write its declared name.
func TestCallers_DefaultImportUnderAnotherName(t *testing.T) {
	repo := fakeRepo{
		"src/badge.tsx":  "export default function Badge() {\n  return 1;\n}\n",
		"src/panel.tsx":  "import Status from './badge';\n\nexport function Panel() {\n  return <Status />;\n}\n",
		"src/caller.tsx": "import Status from './badge';\n\nexport function call() {\n  return Status();\n}\n",
		"src/other.tsx":  "import Status from './other-badge';\n\nexport function Other() {\n  return <Status />;\n}\n",
	}

	assertCallers(t, repo, "src/badge.tsx", "return 1",
		[]string{"Panel calls Badge", "call calls Badge"},
		[]string{"Other calls Badge"},
	)
}

// Two fields on one line: the one holding the call is the caller, on
// every run (members are a map).
func TestCallers_FieldsSharingALine(t *testing.T) {
	const apiTS = "export class Api {\n  getAbsences(id: string) {\n    return id;\n  }\n}\n"
	const effectsTS = "import { inject } from '@angular/core';\nimport { Api } from './api';\n\n" +
		"export class Effects {\n  private readonly api = inject(Api);\n\n" +
		"  zero = 0; load$ = createEffect(() => this.api.getAbsences('a'));\n}\n"
	repo := fakeRepo{"src/api.ts": apiTS, "src/effects.ts": effectsTS}

	for range 20 {
		got := labels(findRelated(t, repo, addDiff(repo, "src/api.ts", 3, 3), RelatedOptions{}))
		require.Equal(t, []string{"src/effects.ts:7-7 load$ calls getAbsences"}, got)
	}
}
