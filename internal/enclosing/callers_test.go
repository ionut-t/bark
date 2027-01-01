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
		{name: "a re-export of another function under the name", caller: "fn caller() -> u8 {\n    crate::facade::render()\n}\n"},
		{name: "a bare call of the caller module's own function", caller: "fn render() -> u8 {\n    2\n}\n\nfn caller() -> u8 {\n    render()\n}\n"},
		{name: "a bare call nothing binds", caller: "fn caller() -> u8 {\n    render()\n}\n"},
		{
			name:   "a block's use before the module's item of the name",
			caller: "mod alpha {\n    pub fn render() -> u8 {\n        3\n    }\n}\n\nfn caller() -> u8 {\n    use crate::beta as alpha;\n    alpha::render()\n}\n",
		},
		{
			name:   "a block's use of the function's module",
			caller: "mod beta {\n    pub fn render() -> u8 {\n        3\n    }\n}\n\nfn caller() -> u8 {\n    use crate::alpha as beta;\n    beta::render()\n}\n",
			want:   true,
		},
		{name: "a use alias of the function", caller: "use crate::alpha::render as draw;\n\nfn caller() -> u8 {\n    draw()\n}\n", want: true},
		{name: "a use alias of another module's", caller: "use crate::beta::render as draw;\n\nfn caller() -> u8 {\n    draw()\n}\n"},
		{
			name:   "a macro's call beside a parsed one",
			caller: "fn caller() {\n    crate::beta::render(); assert_eq!(crate::alpha::render(), 1);\n}\n",
			want:   true,
		},
		{name: "a spaced path in a macro", caller: "fn caller() {\n    assert_eq!(crate :: beta :: render(), 1);\n}\n"},
		{name: "the function's spaced path in a macro", caller: "fn caller() {\n    assert_eq!(crate :: alpha :: render(), 1);\n}\n", want: true},
		{
			name:   "a comparison before a macro's call",
			caller: "use crate::alpha::render;\n\nfn caller(limit: u8) {\n    assert!(limit > render());\n}\n",
			want:   true,
		},
		{
			name:   "a macro's path continued on the next line",
			caller: "use crate::alpha::render;\n\nfn caller() {\n    assert_eq!(crate::beta::\n        render(), 1);\n}\n",
		},
		{
			name:   "a macro's qualified path continued on the next line",
			caller: "use crate::alpha;\n\nfn caller() {\n    assert_eq!(crate::beta::\n        alpha::render(), 1);\n}\n",
		},
		{
			name:   "a macro's qualified path continued after a form feed",
			caller: "use crate::alpha;\n\nfn caller() {\n    assert_eq!(crate::beta::\n        \falpha::render(), 1);\n}\n",
		},
		{
			name:   "a macro's qualified path continued after a left-to-right mark",
			caller: "use crate::alpha;\n\nfn caller() {\n    assert_eq!(crate::beta::\u200e\n        alpha::render(), 1);\n}\n",
		},
		{
			name:   "a macro's call after a range ending the line above",
			caller: "use crate::alpha::render;\n\nfn caller() {\n    dbg!(..\n        \frender());\n}\n",
			want:   true,
		},
		{
			name:   "a macro's path continued past a blank line",
			caller: "use crate::alpha::render;\n\nfn caller() {\n    assert_eq!(crate::beta::\n\n        // the call\n        render(), 1);\n}\n",
		},
		{name: "a module with a path attribute", caller: "fn caller() -> u8 {\n    crate::gamma::render()\n}\n"},
		{name: "a path through a missing module", caller: "fn caller() -> u8 {\n    crate::delta::render()\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/lib.rs":    "mod alpha;\nmod beta;\nmod app;\nmod facade;\n#[path = \"other.rs\"]\nmod gamma;\n\npub use alpha::render;\n",
				"src/alpha.rs":  render + "\npub fn preview() -> u8 {\n    2\n}\n",
				"src/facade.rs": "pub use crate::alpha::preview as render;\n",
				"src/beta.rs":   render,
				"src/other.rs":  render,
				"src/app.rs":    tt.caller,
			}

			got := labels(findRelated(t, repo, addDiff(repo, "src/alpha.rs", 2, 2), RelatedOptions{}))

			var want []string
			if tt.want {
				start, end := fnLines(t, tt.caller, "fn caller")
				want = []string{fmt.Sprintf("src/app.rs:%d-%d caller calls render", start, end)}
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
		cargo   string // Cargo.toml, when not cargo
		at      string // the caller's file, when not src/app.rs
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
			name:  "a binary Cargo doesn't discover",
			cargo: cargo + "autobins = false\n",
			repo: fakeRepo{
				"src/main.rs":     "mod ui;\nmod app;\n\nfn main() {}\n",
				"src/ui.rs":       "pub mod alpha;\n",
				"src/ui/alpha.rs": render,
			},
			changed: "src/ui/alpha.rs",
		},
		{
			name:  "a binary the manifest names without a path",
			cargo: cargo + "autobins = false\n\n[[bin]]\nname = \"tool\"\n",
			repo: fakeRepo{
				"src/bin/tool.rs":     "mod ui;\nmod app;\n\nfn main() {}\n",
				"src/bin/ui.rs":       "pub mod alpha;\n",
				"src/bin/ui/alpha.rs": render,
			},
			changed: "src/bin/ui/alpha.rs",
			at:      "src/bin/app.rs",
			want:    true,
		},
		{
			name:  "a library at a path the manifest gives",
			cargo: cargo + "\n[lib]\npath = \"lib/root.rs\"\n",
			repo: fakeRepo{
				"lib/root.rs":     "mod ui;\nmod app;\n",
				"lib/ui.rs":       "pub mod alpha;\n",
				"lib/ui/alpha.rs": render,
			},
			changed: "lib/ui/alpha.rs",
			at:      "lib/app.rs",
			want:    true,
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
			at := cmp.Or(tt.at, "src/app.rs")
			tt.repo["Cargo.toml"] = cmp.Or(tt.cargo, cargo)
			tt.repo[at] = caller
			match := cmp.Or(tt.line, "1")
			line := lineOf(t, tt.repo[tt.changed], match)

			got := labels(findRelated(t, tt.repo, addDiff(tt.repo, tt.changed, line, line), RelatedOptions{}))

			var want []string
			if tt.want {
				want = []string{at + ":1-3 caller calls render"}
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
		{name: "an absolute path", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    ::my_common::alpha::render()\n}\n", want: true},
		{name: "another module's absolute path", path: "crates/app/src/a.rs", caller: "fn caller() -> u8 {\n    ::my_common::beta::render()\n}\n"},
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
				"crates/app/Cargo.toml":      "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nmy-common = { path = \"../common\" }\n",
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
			"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\n",
			"src/lib.rs":    "mod parse;\nmod caller;\n",
			"src/parse.rs":  "pub fn parse<T>() -> u8 {\n    1\n}\n",
			"src/caller.rs": "fn caller() -> u8 {\n    crate::parse::parse::<u8>()\n}\n",
		}
		assertCallers(t, repo, "src/parse.rs", "    1", []string{"caller calls parse"}, nil)
	})

	t.Run("Rust call in a macro's arguments", func(t *testing.T) {
		repo := fakeRepo{
			"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\n",
			"src/lib.rs":    "mod parse;\nmod caller;\n",
			"src/parse.rs":  "pub fn parse() -> u8 {\n    1\n}\n",
			"src/caller.rs": "use crate::parse::parse;\n\nfn caller() {\n    print!(\"{}\", parse());\n}\n",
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

// Each function of a TypeScript declaration with several bindings is as
// top-level as the declaration: its callers under an import alias are
// found, and only its own.
func TestCallers_SeveralBindingsInOneDeclaration(t *testing.T) {
	const use = "import { second as run } from './lib';\n\nexport function aliased() {\n  return run();\n}\n"

	tests := []struct {
		name string
		lib  string
		use  string
		want []string
		not  []string
	}{
		{
			name: "exported const",
			lib:  "export const first = () => {\n  return 1;\n}, second = () => {\n  return 2;\n};\n",
			use:  use,
			want: []string{"aliased calls second"},
		},
		{
			name: "exported in a list",
			lib:  "const first = () => {\n  return 1;\n}, second = () => {\n  return 2;\n};\n\nexport { first, second };\n",
			use:  use,
			want: []string{"aliased calls second"},
		},
		{
			name: "var",
			lib:  "export var second = () => {\n  return 2;\n};\n",
			use:  use,
			want: []string{"aliased calls second"},
		},
		{
			name: "default import of the other binding on the line",
			lib:  "const first = () => 1, second = () => {\n  return 2;\n};\n\nexport { first as default, second };\n",
			use: "import one, { second as run } from './lib';\n\nexport function aliased() {\n  return run();\n}\n\n" +
				"export function other() {\n  return one();\n}\n",
			want: []string{"aliased calls second"},
			not:  []string{"other calls second"},
		},
		{
			name: "default import of the other binding under this one's name",
			lib:  "const first = () => 1, second = () => {\n  return 2;\n};\n\nexport { first as default, second };\n",
			use: "import second from './lib';\nimport { second as run } from './lib';\n\nexport function aliased() {\n  return run();\n}\n\n" +
				"export function other() {\n  return second();\n}\n",
			want: []string{"aliased calls second"},
			not:  []string{"other calls second"},
		},
		{
			name: "var in a block of the module",
			lib:  "if (globalThis.fast) {\n  try {\n    var first = () => 1, second = () => {\n      return 2;\n    };\n  } catch {}\n}\n\nexport { first, second };\n",
			use:  use,
			want: []string{"aliased calls second"},
		},
		{
			name: "const in a block of the module",
			lib:  "export const second = () => 1;\n\nif (globalThis.fast) {\n  const second = () => {\n    return 2;\n  };\n}\n",
			use:  use,
			not:  []string{"aliased calls second"},
		},
		{
			name: "var in a block of a function",
			lib:  "export const second = () => 1;\n\nexport function outer() {\n  if (globalThis.fast) {\n    var second = () => {\n      return 2;\n    };\n  }\n}\n",
			use:  use,
			not:  []string{"aliased calls second"},
		},
		{
			name: "var in a namespace",
			lib:  "export const second = () => 1;\n\nnamespace inner {\n  var second = () => {\n    return 2;\n  };\n}\n",
			use:  use,
			not:  []string{"aliased calls second"},
		},
		{
			name: "inside a function",
			lib: "export function outer() {\n  const first = () => 1, second = () => {\n    return 2;\n  };\n\n  return first() + second();\n}\n\n" +
				"export function apart(second: () => number) {\n  return second();\n}\n",
			use:  use + "\nimport { outer } from './lib';\n\nexport function around() {\n  return outer();\n}\n",
			want: []string{"around calls outer"}, // second is local: its change is outer's
			not:  []string{"aliased calls second", "apart calls second"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{"src/lib.ts": tt.lib, "src/use.ts": tt.use}

			assertCallers(t, repo, "src/lib.ts", "return 2", tt.want, tt.not)
		})
	}
}

// Two fields on one line: the one holding the call is the caller, on
// every run (members are a map). When both call it, the class is.
func TestCallers_FieldsSharingALine(t *testing.T) {
	const apiTS = "export class Api {\n  getAbsences(id: string) {\n    return id;\n  }\n}\n"
	const effectsTS = "import { inject } from '@angular/core';\nimport { Api } from './api';\n\n" +
		"export class Effects {\n  private readonly api = inject(Api);\n\n" +
		"  zero = 0; load$ = createEffect(() => this.api.getAbsences('a'));\n}\n"
	repo := fakeRepo{"src/api.ts": apiTS, "src/effects.ts": effectsTS}

	both := fakeRepo{"src/api.ts": apiTS, "src/effects.ts": strings.Replace(effectsTS, "zero = 0;", "first$ = createEffect(() => this.api.getAbsences('z'));", 1)}
	for range 20 {
		got := labels(findRelated(t, repo, addDiff(repo, "src/api.ts", 3, 3), RelatedOptions{}))
		require.Equal(t, []string{"src/effects.ts:7-7 load$ calls getAbsences"}, got)

		got = labels(findRelated(t, both, addDiff(both, "src/api.ts", 3, 3), RelatedOptions{}))
		require.Equal(t, []string{"src/effects.ts:4-8 Effects calls getAbsences"}, got)
	}
}

// A Rust bare call is the function of the module it is in, unless a
// block nearer binds the name; over maxCallSites, one in the changed
// function's module is a proven caller.
func TestCallers_RustBareCallsInTheModule(t *testing.T) {
	var alpha strings.Builder
	alpha.WriteString("pub fn render() -> u8 {\n    1\n}\n\nfn shadowed() -> u8 {\n    let render = || 2;\n    render()\n}\n")
	for i := range maxCallSites + 1 {
		fmt.Fprintf(&alpha, "\nfn c%02d() -> u8 {\n    render()\n}\n", i)
	}

	repo := fakeRepo{
		"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
		"src/lib.rs":   "mod alpha;\n",
		"src/alpha.rs": alpha.String(),
	}

	got := labels(findRelated(t, repo, addDiff(repo, "src/alpha.rs", 2, 2), RelatedOptions{}))

	require.Len(t, got, maxCallers)
	assert.Contains(t, got[0], " calls render; 4 of 13 callers")
	assert.NotContains(t, strings.Join(got, "\n"), "shadowed")
}

// A method of an impl whose type has no name to go by (a generic, a
// primitive) isn't the free function of its name beside it: that one's
// callers aren't the method's.
func TestCallers_RustUnnamedImplMethods(t *testing.T) {
	for _, impl := range []string{"impl<T> Bind for T", "impl Bind for u16"} {
		t.Run(impl, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/lib.rs":   "mod alpha;\nmod app;\n",
				"src/alpha.rs": "pub fn bind() -> u8 {\n    2\n}\n\n" + impl + " {\n    fn bind(&self) -> u8 {\n        1\n    }\n}\n",
				"src/app.rs":   "fn caller() -> u8 {\n    crate::alpha::bind()\n}\n",
			}

			assertCallers(t, repo, "src/alpha.rs", "    2", []string{"caller calls bind"}, nil)
			assertCallers(t, repo, "src/alpha.rs", "        1", nil, []string{"caller calls bind"})
		})
	}
}

// A path through a generic parameter isn't one through the module of its
// name.
func TestCallers_RustGenericParameterNamedLikeAModule(t *testing.T) {
	for edition, use := range map[string]string{"2015": "use source;", "2021": "use crate::source;"} {
		t.Run(edition, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":    "[package]\nname = \"app\"\nedition = \"" + edition + "\"\n",
				"src/lib.rs":    "mod app;\nmod source;\n",
				"src/source.rs": "pub fn load() -> u8 {\n    1\n}\n",
				"src/app.rs":    use + "\n\nfn generic<source: Other>() -> u8 {\n    source::load()\n}\n\nfn module() -> u8 {\n    source::load()\n}\n",
			}

			assertCallers(t, repo, "src/source.rs", "    1", []string{"module calls load"}, []string{"generic calls load"})
		})
	}
}

// A function nested in another is called only in the block that declares
// it, also when the outer one is a method.
func TestCallers_RustNestedFunction(t *testing.T) {
	// Far enough from the change for the call to be shown on its own.
	far := strings.Repeat("    let _ = 0;\n", 40)
	outer := "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    helper()\n}\n"

	tests := []struct {
		name    string
		alpha   string
		want    []string
		without []string
	}{
		{
			name:    "in a function",
			alpha:   outer,
			want:    []string{"outer calls helper"},
			without: []string{"elsewhere calls helper"},
		},
		{
			name:    "in a method",
			alpha:   "impl Keymap {\n" + outer + "}\n",
			want:    []string{"outer calls helper"},
			without: []string{"elsewhere calls helper"},
		},
		{
			name:    "in a sibling block",
			alpha:   "fn outer() -> u8 {\n    {\n        fn helper() -> u8 {\n        1\n        }\n    }\n\n" + far + "    helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "in a module nested in the function",
			alpha:   "fn outer() -> u8 {\n    mod inner {\n        fn helper() -> u8 {\n        1\n        }\n    }\n\n" + far + "    helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by an inner block's",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    {\n        fn helper() -> u8 {\n            2\n        }\n        helper()\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "by a crate path",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    crate::helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "by a self path",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    self::helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by a variable",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    let helper = || 2;\n    helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:  "called before the variable",
			alpha: "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    let helper = helper();\n    helper\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:    "hidden by a closure's parameter",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    run(|helper| helper())\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by a match arm's pattern in its guard",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    match pick() {\n        helper if helper() == 1 => 1,\n        _ => 0,\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by an if let guard",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    match pick() {\n        _ if let Some(helper) = pick() => helper(),\n        _ => 0,\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:  "in an if let guard's own value",
			alpha: "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    match pick() {\n        _ if let Some(helper) = wrap(helper()) => 1,\n        _ => 0,\n    }\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:  "in the arm after an if let guard of its name",
			alpha: "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    match pick() {\n        _ if let Some(helper) = pick() => 1,\n        Some(_) => helper(),\n        _ => 0,\n    }\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:  "beside a braced struct of its name",
			alpha: "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    {\n        struct helper {}\n        helper()\n    }\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:    "hidden by a tuple struct of an inner block",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    {\n        struct helper(u8);\n        helper(1);\n    }\n    0\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by a use in an inner block",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    {\n        use crate::app::helper;\n        helper()\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "hidden by a glob in an inner block",
			alpha:   "fn outer() -> u8 {\n    fn helper() -> u8 {\n        1\n    }\n\n" + far + "    {\n        use crate::app::*;\n        helper()\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:  "by its module's path",
			alpha: "fn outer() -> u8 {\n    mod inner {\n        pub fn helper() -> u8 {\n        1\n        }\n    }\n\n" + far + "    inner::helper()\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:    "by another module's path",
			alpha:   "fn outer() -> u8 {\n    mod inner {\n        pub fn helper() -> u8 {\n        1\n        }\n    }\n\n" + far + "    other::helper()\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:    "by a path to a module of an inner block",
			alpha:   "fn outer() -> u8 {\n    mod inner {\n        pub fn helper() -> u8 {\n        1\n        }\n    }\n\n" + far + "    {\n        mod inner {\n            pub fn helper() -> u8 {\n                2\n            }\n        }\n        inner::helper()\n    }\n}\n",
			without: []string{"outer calls helper"},
		},
		{
			name:  "by a path through two modules",
			alpha: "fn outer() -> u8 {\n    mod a {\n        pub mod inner {\n        pub fn helper() -> u8 {\n        1\n        }\n        }\n    }\n\n" + far + "    a::inner::helper()\n}\n",
			want:  []string{"outer calls helper"},
		},
		{
			name:  "by a self path in its module",
			alpha: "fn outer() -> u8 {\n    mod inner {\n        fn helper() -> u8 {\n        1\n        }\n" + far + "        fn call() -> u8 {\n            self::helper()\n        }\n    }\n    0\n}\n",
			want:  []string{"call calls helper"},
		},
		{
			name:  "by a super path",
			alpha: "fn outer() -> u8 {\n    mod inner {\n        fn helper() -> u8 {\n        1\n        }\n" + far + "        mod deep {\n            fn call() -> u8 {\n                super::helper()\n            }\n        }\n    }\n    0\n}\n",
			want:  []string{"call calls helper"},
		},
		{
			name:    "by a super path out of its module",
			alpha:   "fn outer() -> u8 {\n    mod inner {\n        fn helper() -> u8 {\n        1\n        }\n" + far + "        fn call() -> u8 {\n            super::helper()\n        }\n    }\n    0\n}\n",
			without: []string{"call calls helper"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/lib.rs":   "mod alpha;\nmod app;\n",
				"src/alpha.rs": tt.alpha,
				"src/app.rs":   "pub fn helper() -> u8 {\n    2\n}\n\nfn elsewhere() -> u8 {\n    helper()\n}\n",
			}

			assertCallers(t, repo, "src/alpha.rs", "        1", tt.want, tt.without)
		})
	}
}

// A struct literal of a free function's name isn't its call.
func TestCallers_RustStructLiteralIsNotACall(t *testing.T) {
	repo := fakeRepo{
		"Cargo.toml":   "[package]\nname = \"app\"\nedition = \"2021\"\n",
		"src/lib.rs":   "mod alpha;\nmod app;\n",
		"src/alpha.rs": "pub struct Render {\n    pub value: u8,\n}\n\n#[allow(non_snake_case)]\npub fn Render() -> u8 {\n    1\n}\n",
		"src/app.rs":   "fn literal() -> crate::alpha::Render {\n    crate::alpha::Render { value: 1 }\n}\n\nfn caller() -> u8 {\n    crate::alpha::Render()\n}\n",
	}

	assertCallers(t, repo, "src/alpha.rs", "    1", []string{"caller calls Render"}, []string{"literal calls Render"})
}

// A default export in an index file, imported as ./index.
func TestCallers_DefaultImportOfAnIndex(t *testing.T) {
	repo := fakeRepo{
		"src/widgets/index.ts": "export default function build() {\n  return 1;\n}\n",
		"src/widgets/use.ts":   "import make from './index';\n\nexport function caller() {\n  return make();\n}\n",
	}

	assertCallers(t, repo, "src/widgets/index.ts", "return 1", []string{"caller calls build"}, nil)
}

// Over maxCallSites, a method call on a value that may be of two types,
// each with its own method of the name, isn't proven to reach either.
func TestCallers_OverTheCapNeedsEveryReceiverType(t *testing.T) {
	repo := fakeRepo{
		"src/a.ts": "export class A {\n  refresh() {\n    return 1;\n  }\n}\n",
		"src/b.ts": "export class B {\n  refresh() {\n    return 2;\n  }\n}\n",
	}
	for i := range maxCallSites + 1 {
		repo[fmt.Sprintf("src/u%02d.ts", i)] = fmt.Sprintf("import { A } from './a';\nimport { B } from './b';\n\n"+
			"export function u%02d(x: A | B) {\n  return x.refresh();\n}\n", i)
	}

	got := labels(findRelated(t, repo, addDiff(repo, "src/a.ts", 3, 3), RelatedOptions{}))

	assert.Empty(t, got)
}

// fnLines returns the lines of the function starting at the line holding
// decl in content: to the first line after it that closes it, a } at its
// indentation.
func fnLines(t *testing.T, content, decl string) (int, int) {
	t.Helper()

	start := lineOf(t, content, decl)
	lines := strings.Split(content, "\n")
	indent := lines[start-1][:len(lines[start-1])-len(strings.TrimLeft(lines[start-1], " "))]
	for i := start; i < len(lines); i++ {
		if lines[i] == indent+"}" {
			return start, i + 1
		}
	}

	t.Fatalf("no end of %q", decl)
	return 0, 0
}

// A crate of edition 2015 resolves paths by other rules (a use path is
// the crate root's): its calls are left to their names, as without the
// resolver. Read by 2018's rules, alpha here would be app's own module.
func TestCallers_RustEdition2015IsUnknown(t *testing.T) {
	repo := fakeRepo{
		"Cargo.toml":   "[package]\nname = \"app\"\n",
		"src/lib.rs":   "mod alpha;\nmod app;\n",
		"src/alpha.rs": "pub fn render() -> u8 {\n    1\n}\n",
		"src/app.rs": "mod alpha {\n    pub fn other() -> u8 {\n        3\n    }\n}\n\n" +
			"use alpha::render;\n\nfn caller() -> u8 {\n    render()\n}\n",
	}

	assertCallers(t, repo, "src/alpha.rs", "    1", []string{"caller calls render"}, nil)
}

// A name a module both declares and brings with a use is unknown: a
// namespace (a module brought) or #[cfg] decides which one a call means.
func TestCallers_RustItemBesideAUseOfItsName(t *testing.T) {
	tests := []struct {
		name string
		both string
	}{
		{name: "a module brought", both: "pub use crate::beta as render;\n\npub fn render() -> u8 {\n    1\n}\n"},
		{name: "a use on another target", both: "#[cfg(windows)]\npub use crate::beta::render;\n\n#[cfg(unix)]\npub fn render() -> u8 {\n    1\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeRepo{
				"Cargo.toml":  "[package]\nname = \"app\"\nedition = \"2021\"\n",
				"src/lib.rs":  "mod beta;\nmod both;\nmod app;\n",
				"src/beta.rs": "pub fn render() -> u8 {\n    2\n}\n",
				"src/both.rs": tt.both,
				"src/app.rs":  "fn caller() -> u8 {\n    crate::both::render()\n}\n",
			}

			assertCallers(t, repo, "src/both.rs", "    1", nil, []string{"caller calls render"})
		})
	}
}

// A call from a crate of a later edition into an edition 2015 library's
// items is read: only paths written in that library follow its rules.
func TestCallers_RustCallIntoAnEdition2015Library(t *testing.T) {
	repo := fakeRepo{
		"Cargo.toml":        "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nlegacy = { path = \"legacy\" }\n",
		"src/lib.rs":        "mod app;\n",
		"src/app.rs":        "fn caller() -> u8 {\n    ::legacy::render()\n}\n",
		"legacy/Cargo.toml": "[package]\nname = \"legacy\"\n",
		"legacy/src/lib.rs": "pub fn render() -> u8 {\n    1\n}\n",
	}

	assertCallers(t, repo, "legacy/src/lib.rs", "    1", []string{"caller calls render"}, nil)
}
