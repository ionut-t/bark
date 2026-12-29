package manifest

import (
	"context"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/repotest"
	"github.com/stretchr/testify/assert"
)

// fakeFiles is a repotest.Repo with the read NewCargo takes.
type fakeFiles map[string]string

func (f fakeFiles) read(p string) ([]byte, error) {
	return repotest.Repo(f).RepoFile(context.Background(), p)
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
				"local":      "local",
				"root_app":   "root-app",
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
			name: "a crates.io crate named like a workspace member",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/*"]

[workspace.dependencies]
shared = "1.0"
local-shared = { package = "shared", path = "crates/shared", version = "1.0" }
`,
				"crates/util/Cargo.toml":   "[package]\nname = \"util\"\nedition = \"2021\"\n",
				"crates/shared/Cargo.toml": "[package]\nname = \"shared\"\nedition = \"2021\"\n",
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
util = "1"
local_util = { package = "util", path = "../util", version = "1" }
shared = { workspace = true }
local-shared = { workspace = true }
old_app = { package = "app", version = "0.9" }
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"util":    "util",
				"shared":  "shared",
				"old_app": "app",
			},
		},
		{
			name: "a renamed crates.io crate named like a workspace member",
			repo: fakeFiles{
				"Cargo.toml":             "[workspace]\nmembers = [\"crates/*\"]\n",
				"crates/util/Cargo.toml": "[package]\nname = \"util\"\nedition = \"2021\"\n",
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
registry_util = { package = "util", version = "1" }
local_util = { package = "util", path = "../util", version = "1" }
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"registry_util": "util",
			},
		},
		{
			name: "patches by source URL and package name",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
slash = "1"
git = "1"
sparse = "1"
adapter = "1"
mirror = "1"
label = "1"
renamed = "1"

[patch."https://github.com/Rust-Lang/crates.io-index/"]
slash = { path = "vendor/slash" }

[patch."https://github.com/rust-lang/crates.io-index.git"]
git = { path = "vendor/git" }

[patch."sparse+https://index.crates.io/"]
sparse = { path = "vendor/sparse" }

[patch."https://example.org/crates.io-adapter.git"]
adapter = { path = "vendor/adapter" }

[patch."sparse+https://index.crates.io.git/"]
mirror = { path = "vendor/mirror" }

[patch.crates-io]
label = { package = "renamed", path = "vendor/renamed" }
`,
			},
			from: "src/lib.rs",
			want: map[string]string{
				"adapter": "adapter",
				"mirror":  "mirror",
				"label":   "label",
			},
		},
		{
			name: "a build script that is also a binary",
			repo: fakeFiles{
				"Cargo.toml": `[package]
name = "app"
edition = "2021"
build = "shared.rs"

[dependencies]
serde = "1"

[build-dependencies]
cc = "1"

[[bin]]
name = "app"
path = "shared.rs"
`,
			},
			from: "shared.rs",
			want: map[string]string{},
		},
		{
			name: "an absolute build script path is not the package's file",
			repo: fakeFiles{
				"app/Cargo.toml": `[package]
name = "app"
edition = "2021"
build = "/tools/build.rs"

[dependencies]
serde = "1"

[build-dependencies]
cc = "1"
`,
			},
			from: "app/tools/build.rs",
			want: map[string]string{
				"serde": "serde",
			},
		},
		{
			name: "a member patched over crates.io, by name or index URL",
			repo: fakeFiles{
				"Cargo.toml": `[workspace]
members = ["crates/*"]

[patch.crates-io]
util = { path = "crates/util" }

[patch."https://github.com/rust-lang/crates.io-index"]
shared = { path = "crates/shared" }

[patch."https://example.com/fork.git"]
other = { path = "crates/other" }
`,
				"crates/app/Cargo.toml": `[package]
name = "app"
edition = "2021"

[dependencies]
util = "1"
shared = "1"
other = "1"
`,
			},
			from: "crates/app/src/lib.rs",
			want: map[string]string{
				"other": "other",
			},
		},
		{
			name: "package workspace in a directory starting with two dots",
			repo: fakeFiles{
				"..workspace/Cargo.toml": "[workspace]\nmembers = [\"../app\"]\n\n[workspace.dependencies]\nutil = \"1\"\n",
				"app/Cargo.toml":         "[package]\nname = \"app\"\nedition = \"2021\"\nworkspace = \"../..workspace\"\n\n[dependencies]\nutil = { workspace = true }\n",
			},
			from: "app/src/lib.rs",
			want: map[string]string{
				"util": "util",
			},
		},
		{
			name: "absolute package workspace is not read as relative",
			repo: fakeFiles{
				"app/ws/Cargo.toml": "[workspace]\n\n[workspace.dependencies]\nutil = \"1\"\n",
				"app/Cargo.toml":    "[package]\nname = \"app\"\nedition = \"2021\"\nworkspace = \"/ws\"\n\n[dependencies]\nutil = { workspace = true }\n",
			},
			from: "app/src/lib.rs",
			want: map[string]string{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(tt.repo.read, nil)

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
