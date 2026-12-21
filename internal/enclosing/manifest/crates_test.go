package manifest

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// fakeFiles is a repository in memory: path -> content.
type fakeFiles map[string]string

func (f fakeFiles) read(p string) ([]byte, error) {
	if c, ok := f[p]; ok {
		return []byte(c), nil
	}
	return nil, fmt.Errorf("%s: %w", p, fs.ErrNotExist)
}

func (f fakeFiles) Grep(word string, globs ...string) ([]string, error) {
	return f.grep("", word, globs)
}

func (f fakeFiles) grep(flags, word string, globs []string) ([]string, error) {
	// As git grep -w: no word character either side, so flag$ is a word.
	return f.search(regexp.MustCompile(flags+`(?:^|\W)`+regexp.QuoteMeta(word)+`(?:\W|$)`), globs)
}

func (f fakeFiles) search(re *regexp.Regexp, globs []string) ([]string, error) {
	var out []string
	for p, c := range f {
		match := false
		for _, g := range globs {
			// As a git pathspec too: * crosses / there.
			if ok, _ := path.Match(g, path.Base(p)); ok || pathspecMatch(g, p) {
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

// pathspecMatch reports whether glob, holding a /, matches p as git
// pathspecs do, * crossing /, and a character after \ matching itself.
func pathspecMatch(glob, p string) bool {
	if !strings.Contains(glob, "/") && !strings.Contains(p, "/") {
		return false
	}
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(glob); i++ {
		switch {
		case glob[i] == '\\' && i+1 < len(glob):
			i++
			re.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		case glob[i] == '*':
			re.WriteString(".*")
		default:
			re.WriteString(regexp.QuoteMeta(glob[i : i+1]))
		}
	}
	re.WriteString("$")
	return regexp.MustCompile(re.String()).MatchString(p)
}

func TestCargoCrates(t *testing.T) {
	tests := []struct {
		name string
		repo fakeFiles
		from string
		want map[string]string
	}{
		{
			name: "dependency sections and target deps exclude build deps from app code",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
serde-yaml = "0.9"

[dev-dependencies]
insta = "1.0"

[build-dependencies]
cc = "1.0"

[target.'cfg(unix)'.dependencies]
nix = "0.29"

[target.'cfg(unix)'.dev-dependencies]
temp-dir = "0.1"

[target.'cfg(unix)'.build-dependencies]
pkg-config = "0.3"
`,
			},
			from: "src/main.rs",
			want: map[string]string{
				"serde_yaml": "serde-yaml",
				"insta":      "insta",
				"nix":        "nix",
				"temp_dir":   "temp-dir",
			},
		},
		{
			name: "build script sees only build dependencies",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
version = "0.1.0"
edition = "2021"

[dependencies]
serde-yaml = "0.9"

[dev-dependencies]
insta = "1.0"

[build-dependencies]
cc = "1.0"

[target.'cfg(unix)'.dependencies]
nix = "0.29"

[target.'cfg(unix)'.build-dependencies]
pkg-config = "0.3"
`,
			},
			from: "build.rs",
			want: map[string]string{
				"cc":         "cc",
				"pkg_config": "pkg-config",
			},
		},
		{
			name: "build dependency alias does not shadow own lib name in app code",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"

[lib]
name = "helper"

[dev-dependencies]
helper = { package = "cc", version = "1.0" }

[build-dependencies]
helper = { package = "cc", version = "1.0" }
`,
			},
			from: "src/main.rs",
			want: map[string]string{},
		},
		{
			name: "build dependency alias is visible in build script",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"

[lib]
name = "helper"

[build-dependencies]
helper = { package = "cc", version = "1.0" }
`,
			},
			from: "build.rs",
			want: map[string]string{
				"helper": "cc",
			},
		},
		{
			name: "custom build script path",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"
build = "scripts/gen.rs"

[dependencies]
serde_json = "1.0"

[build-dependencies]
cc = "1.0"
`,
			},
			from: "scripts/gen.rs",
			want: map[string]string{
				"cc": "cc",
			},
		},
		{
			name: "custom build script path treats build.rs as app code",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"
build = "scripts/gen.rs"

[dependencies]
serde_json = "1.0"

[build-dependencies]
cc = "1.0"
`,
			},
			from: "build.rs",
			want: map[string]string{
				"serde_json": "serde_json",
			},
		},
		{
			name: "build false treats build.rs as app code",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"
build = false

[dependencies]
serde_json = "1.0"

[build-dependencies]
cc = "1.0"
`,
			},
			from: "build.rs",
			want: map[string]string{
				"serde_json": "serde_json",
			},
		},
		{
			name: "renamed dependencies require version or source",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
foo = { package = "bar", version = "1" }
my-foo = { package = "bar-baz", version = "1.0" }
no-version = { package = "missing-ver" }
empty = {}
`,
			},
			from: "src/lib.rs",
			want: map[string]string{
				"foo":    "bar",
				"my_foo": "bar-baz",
			},
		},
		{
			name: "omitted edition defaults to 2015 and is unknown",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"

[dependencies]
serde_json = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "explicit edition 2015 is unknown",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2015"

[dependencies]
serde_json = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "workspace inherited edition 2021 is supported",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]

[workspace.package]
edition = "2021"
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = { workspace = true }

[dependencies]
serde_json = "1.0"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"serde_json": "serde_json",
			},
		},
		{
			name: "workspace inherited edition 2015 or missing is unknown",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]

[workspace.package]
edition = "2015"
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = { workspace = true }

[dependencies]
serde_json = "1.0"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "workspace inheritance and root package",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/*"]
exclude = ["crates/excluded"]

[workspace.dependencies]
alpha = "1.0"
beta-alias = { package = "beta-real", version = "2.0" }
no-ver-ws = { package = "bad-ws" }
local-ws = { path = "crates/local" }
git-ws = { git = "https://example.com/repo.git" }
priv-ws = { version = "1.0", registry = "private" }
idx-ws = { version = "1.0", registry-index = "https://registry.example.com" }

[package]
name = "root-app"
edition = "2021"

[dependencies]
alpha = { workspace = true }
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
alpha = { workspace = true }
beta-alias = { workspace = true }
my-beta = { package = "beta-alias", workspace = true }
no-ver-ws = { workspace = true }
local-ws = { workspace = true }
git-ws = { workspace = true }
priv-ws = { workspace = true }
idx-ws = { workspace = true }
missing = { workspace = true }
local = "0.1"
root-app = "0.1"
`,
				"crates/local/Cargo.toml": `[package]
name = "local"
edition = "2021"
`,
				"crates/excluded/Cargo.toml": `[package]
name = "excluded-crate"
edition = "2021"

[dependencies]
alpha = { workspace = true }
direct = "1.0"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"alpha":      "alpha",
				"beta_alias": "beta-real",
				"my_beta":    "beta-real",
			},
		},
		{
			name: "explicit package workspace path",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["sub/app"]

[workspace.dependencies]
util = { package = "real-util", version = "1.0" }
`,
				"sub/app/Cargo.toml": `[package]
name = "app"
edition = "2021"
workspace = "../.."

[dependencies]
util = { workspace = true }
`,
			},
			from: "sub/app/src/main.rs",
			want: map[string]string{
				"util": "real-util",
			},
		},
		{
			name: "explicit package workspace path escaping repo",
			repo: fakeFiles{
				"sub/app/Cargo.toml": `[package]
name = "app"
edition = "2021"
workspace = "../../../outside"

[dependencies]
alpha = "1.0"
util = { workspace = true }
`,
			},
			from: "sub/app/src/main.rs",
			want: map[string]string{
				"alpha": "alpha",
			},
		},
		{
			name: "excluded path git registry self and std crates",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "my-app"
edition = "2021"

[lib]
name = "my_lib"

[dependencies]
ok-crate = "1.0"
local-dep = { path = "../local" }
git-dep = { git = "https://example.com/x.git" }
reg-dep = { version = "1.0", registry = "corp" }
idx-dep = { version = "1.0", registry-index = "https://corp.example/index" }
my-app = "1.0"
my-lib = "1.0"
std = "1.0"
core = "1.0"
alloc = "1.0"
proc_macro = "1.0"
test = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{
				"ok_crate": "ok-crate",
			},
		},
		{
			name: "patch crates-io overrides",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]

[patch.crates-io]
patched-path = { path = "vendor/patched-path" }
patched-git = { git = "https://example.com/patched.git" }
patched-reg = { version = "1.0", registry = "private" }
patched-idx = { version = "1.0", registry-index = "https://priv.example/index" }
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
ok = "1.0"
patched-path = "1.0"
patched-git = "1.0"
patched-reg = "1.0"
patched-idx = "1.0"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"ok": "ok",
			},
		},
		{
			name: "replace overrides with colon and at separators",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]

[replace]
"replaced-path:1.0.0" = { path = "vendor/replaced-path" }
"replaced-at@1.0.0" = { path = "vendor/replaced-at" }
"https://github.com/rust-lang/crates.io-index#replaced-git:1.0.0" = { git = "https://example.com/replaced.git" }
"https://github.com/rust-lang/crates.io-index#replaced-url-at@1.0.0" = { git = "https://example.com/replaced2.git" }
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
ok = "1.0"
replaced-path = "=1.0.0"
replaced-at = "=1.0.0"
replaced-git = "=1.0.0"
replaced-url-at = "=1.0.0"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"ok": "ok",
			},
		},
		{
			name: "member-level patch is ignored in workspace",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
ok = "1.0"
mem-patched = "1.0"

[patch.crates-io]
mem-patched = { path = "vendor/mem-patched" }
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"ok":          "ok",
				"mem_patched": "mem-patched",
			},
		},
		{
			name: "member-level replace is ignored in workspace",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/app"]
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
ok = "1.0"
mem-replaced = "=1.0.0"

[replace]
"mem-replaced:1.0.0" = { path = "vendor/mem-replaced" }
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"ok":           "ok",
				"mem_replaced": "mem-replaced",
			},
		},
		{
			name: "invalid numeric edition 2020 is unknown",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2020"

[dependencies]
ok = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "invalid signed edition +2021 is unknown",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "+2021"

[dependencies]
ok = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "nearest package wins and does not inherit parent deps",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "parent"
edition = "2021"

[dependencies]
parent-only = "1.0"
`,
				"sub/Cargo.toml": `[package]
name = "child"
edition = "2021"

[dependencies]
child-only = "1.0"
`,
			},
			from: "sub/src/lib.rs",
			want: map[string]string{
				"child_only": "child-only",
			},
		},
		{
			name: "virtual workspace root has no deps for root files",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/a"]

[workspace.dependencies]
alpha = "1.0"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "invalid Cargo.toml returns no deps without falling through",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "parent"
edition = "2021"

[dependencies]
parent-only = "1.0"
`,
				"sub/Cargo.toml": `[package
name = broken
`,
			},
			from: "sub/src/lib.rs",
			want: map[string]string{},
		},
		{
			name: "conflicting entries for same ident are excluded while consistent duplicates remain",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
same = "1.0"
conflict-pkg = "1.0"
conflict-path = "1.0"
conflict-norm = "1.0"

[dev-dependencies]
same = "1.0"
conflict-pkg = { package = "other", version = "1.0" }
conflict_norm = { package = "different", version = "1.0" }

[target.'cfg(unix)'.dependencies]
conflict-path = { path = "../local" }
`,
			},
			from: "src/lib.rs",
			want: map[string]string{
				"same": "same",
			},
		},
		{
			name: "excluded workspace member does not inherit workspace deps",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/*"]
exclude = ["crates/excluded"]

[workspace.dependencies]
alpha = "1.0"
`,
				"crates/excluded/Cargo.toml": `[package]
name = "excluded"
edition = "2021"

[dependencies]
alpha = { workspace = true }
direct = "1.0"
`,
			},
			from: "crates/excluded/src/lib.rs",
			want: map[string]string{
				"direct": "direct",
			},
		},
		{
			name: "character class exclude skips matching member",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/**"]
exclude = ["crates/vendor[0-9]"]

[workspace.dependencies]
alpha = "1.0"
`,
				"crates/vendor1/Cargo.toml": `[package]
name = "vendor1"
edition = "2021"

[dependencies]
alpha = { workspace = true }
direct = "1.0"
`,
			},
			from: "crates/vendor1/src/lib.rs",
			want: map[string]string{
				"direct": "direct",
			},
		},
		{
			name: "character class exclude skips nested package inside matched dir",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/**"]
exclude = ["crates/vendor[0-9]"]

[workspace.dependencies]
alpha = "1.0"
`,
				"crates/vendor1/sub/Cargo.toml": `[package]
name = "vendor1-sub"
edition = "2021"

[dependencies]
alpha = { workspace = true }
direct = "1.0"
`,
			},
			from: "crates/vendor1/sub/src/lib.rs",
			want: map[string]string{
				"direct": "direct",
			},
		},
		{
			name: "character class and double star members exclude local crates from deps",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/pkg[0-9]", "crates/**/app"]

[workspace.dependencies]
alpha = "1.0"

[package]
name = "root"
edition = "2021"

[dependencies]
alpha = { workspace = true }
pkg1 = "0.1"
nested-app = "0.1"
`,
				"crates/pkg1/Cargo.toml": `[package]
name = "pkg1"
edition = "2021"
`,
				"crates/app/Cargo.toml": `[package]
name = "nested-app"
edition = "2021"
`,
			},
			from: "src/lib.rs",
			want: map[string]string{
				"alpha": "alpha",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(tt.repo.read, tt.repo.Grep, map[string]bool{})

			got := c.crates(tt.from)

			assert.Equal(t, tt.want, got)
		})
	}
}

func TestCargoGlobMatch(t *testing.T) {
	tests := []struct {
		pattern, rel string
		want         bool
	}{
		{"crates/vendor[0-9]", "crates/vendor1", true},
		{"crates/vendor[0-9]", "crates/vendora", false},
		{"crates/vendor[!0-9]", "crates/vendora", true},
		{"crates/vendor[!0-9]", "crates/vendor1", false},
		{"crates/pkg[]a]", "crates/pkg]", true},
		{"crates/pkg[!]]", "crates/pkga", true},
		{"crates/pkg[!]]", "crates/pkg]", false},
		{"crates/vendor[^0-9]", "crates/vendor^", true},
		{"crates/vendor[^0-9]", "crates/vendor1", true},
		{"crates/vendor[^0-9]", "crates/vendorx", false},
		{"crates/vendor[!^0-9]", "crates/vendor^", false},
		{"crates/vendor[!^0-9]", "crates/vendor1", false},
		{"crates/vendor[!^0-9]", "crates/vendorx", true},
		{"crates/pkg[-a]", "crates/pkg-", true},
		{"crates/pkg[-a]", "crates/pkga", true},
		{"crates/pkg[-a]", "crates/pkgb", false},
		{"crates/pkg[a-]", "crates/pkg-", true},
		{"crates/pkg[a-]", "crates/pkga", true},
		{"crates/pkg[!-a]", "crates/pkg-", false},
		{"crates/pkg[!-a]", "crates/pkgb", true},
		{"crates/pkg[]-]", "crates/pkg]", true},
		{"crates/pkg[]-]", "crates/pkg-", true},
		{"crates/pkg[^-]", "crates/pkg^", true},
		{"crates/pkg[^-]", "crates/pkg-", true},
		{"crates/pkg[!-]", "crates/pkg-", false},
		{"crates/pkg[!-]", "crates/pkga", true},
		{"crates/pkg[-]", "crates/pkg-", true},
		{"crates/pkg[^-a]", "crates/pkg_", true},
		{"crates/pkg[^-a]", "crates/pkg-", false},
		{"crates/pkg[unclosed", "crates/pkg[unclosed", false},
		{"crates/**/app", "crates/app", true},
		{"crates/**/app", "crates/a/app", true},
		{"crates/**/app", "crates/a/b/app", true},
		{"crates/**/app", "other/app", false},
		{"**/app", "app", true},
		{"**/app", "a/b/app", true},
		{"crates/**", "crates/a", true},
		{"crates/**", "crates/a/b", true},
		{"crates/**", "crates", false},
	}
	for _, tt := range tests {
		t.Run(tt.pattern+"_"+tt.rel, func(t *testing.T) {
			assert.Equal(t, tt.want, cargoGlobMatch(tt.pattern, tt.rel))
		})
	}
}

func TestCargoExcluded_GlobAncestor(t *testing.T) {
	assert.True(t, cargoExcluded("crates/vendor1/sub", []string{"crates/vendor[0-9]"}))
	assert.False(t, cargoExcluded("crates/vendora/sub", []string{"crates/vendor[0-9]"}))
	assert.False(t, cargoExcluded("crates/app", []string{""}))
	assert.False(t, cargoExcluded("crates/app", []string{"./"}))
	assert.False(t, cargoExcluded("crates/app", []string{"."}))
	assert.False(t, cargoExcluded("crates/app", []string{"?"}))
	assert.True(t, cargoExcluded("a/app", []string{"?"}))
}

func TestCargoWorkspaceCrate(t *testing.T) {
	ws := fakeFiles{
		"Cargo.toml":               "[workspace]\nmembers = [\"crates/*\"]\n",
		"crates/common/Cargo.toml": "[package]\nname = \"my-common\"\n",
		"crates/app/Cargo.toml":    "[package]\nname = \"app\"\n\n[lib]\nname = \"app_lib\"\n",
		"crates/dup1/Cargo.toml":   "[package]\nname = \"dup\"\n",
		"crates/dup2/Cargo.toml":   "[package]\nname = \"dup\"\n",
	}
	single := fakeFiles{"Cargo.toml": "[package]\nname = \"solo-crate\"\n"}
	tests := []struct {
		name  string
		repo  fakeFiles
		from  string
		ident string
		want  string // "" when not a workspace crate
	}{
		{name: "a member, by its package name", repo: ws, from: "crates/app/src/lib.rs", ident: "my_common", want: "crates/common"},
		{name: "a member, by its lib name", repo: ws, from: "crates/common/src/lib.rs", ident: "app_lib", want: "crates/app"},
		{name: "its own package", repo: ws, from: "crates/common/tests/it.rs", ident: "my_common", want: "crates/common"},
		{name: "two members of one name", repo: ws, from: "crates/app/src/lib.rs", ident: "dup"},
		{name: "not a member", repo: ws, from: "crates/app/src/lib.rs", ident: "serde"},
		{name: "a package outside a workspace", repo: single, from: "tests/it.rs", ident: "solo_crate", want: "."},
		{name: "another crate outside a workspace", repo: single, from: "src/lib.rs", ident: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(tt.repo.read, tt.repo.Grep, map[string]bool{})

			dir, ok := c.WorkspaceCrate(tt.from, tt.ident)

			assert.Equal(t, tt.want != "", ok)
			if ok {
				assert.Equal(t, tt.want, dir)
			}
		})
	}
}
