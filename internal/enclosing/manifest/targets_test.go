package manifest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCargoLibraryRoot(t *testing.T) {
	ws := fakeFiles{
		"Cargo.toml": "[workspace]\nmembers = [\"crates/*\"]\n\n[workspace.dependencies]\n" +
			"shared = { path = \"crates/shared\" }\nnamed = { path = \"crates/named\", package = \"named-crate\" }\n",
		"crates/common/Cargo.toml": "[package]\nname = \"my-common\"\n",
		"crates/shared/Cargo.toml": "[package]\nname = \"shared\"\n\n[lib]\nname = \"shared_lib\"\npath = \"lib.rs\"\n",
		"crates/named/Cargo.toml":  "[package]\nname = \"named-crate\"\n",
		"crates/app/Cargo.toml": "[package]\nname = \"app\"\n\n[dependencies]\n" +
			"my-common = { path = \"../common\" }\n" +
			"common = { package = \"other-common\", path = \"../../vendor/other-common\" }\n" +
			"renamed = { package = \"my-common\", path = \"../common\" }\n" +
			"shared = { workspace = true }\n" +
			"named = { workspace = true }\n" +
			"serde = \"1\"\n\n" +
			"[build-dependencies]\nbuilder = { path = \"../common\", package = \"my-common\" }\n",
		"vendor/other-common/Cargo.toml": "[package]\nname = \"other-common\"\n",
	}
	tests := []struct {
		name  string
		from  string
		ident string
		want  string // "" when not a repository library
	}{
		{name: "a path dependency", from: "crates/app/src/lib.rs", ident: "my_common", want: "crates/common/src/lib.rs"},
		{name: "a renamed path dependency", from: "crates/app/src/lib.rs", ident: "renamed", want: "crates/common/src/lib.rs"},
		{name: "a renamed one outside the workspace", from: "crates/app/src/lib.rs", ident: "common", want: "vendor/other-common/src/lib.rs"},
		{name: "a workspace dependency, by its library's name and path", from: "crates/app/src/lib.rs", ident: "shared_lib", want: "crates/shared/lib.rs"},
		{name: "a workspace dependency renamed there", from: "crates/app/src/lib.rs", ident: "named", want: "crates/named/src/lib.rs"},
		{name: "not by the package's name when the library has another", from: "crates/app/src/lib.rs", ident: "shared"},
		{name: "a registry dependency", from: "crates/app/src/lib.rs", ident: "serde"},
		{name: "a member the package doesn't depend on", from: "crates/common/src/lib.rs", ident: "app"},
		{name: "its own package, from a test", from: "crates/app/tests/it.rs", ident: "app", want: "crates/app/src/lib.rs"},
		{name: "a build script's build-dependency", from: "crates/app/build.rs", ident: "builder", want: "crates/common/src/lib.rs"},
		{name: "not a build script's normal dependency", from: "crates/app/build.rs", ident: "my_common"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(ws.read, ws.Grep, map[string]bool{})

			root, ok := c.LibraryRoot(tt.from, tt.ident)

			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, root)
		})
	}
}

func TestCargoCrateRoots(t *testing.T) {
	tests := []struct {
		name  string
		cargo string
		p     string
		want  []string
	}{
		{
			name:  "the conventional roots",
			cargo: "[package]\nname = \"app\"\n",
			p:     "src/bin/tool/args.rs",
			want:  []string{"build.rs", "src/bin/tool/main.rs", "src/lib.rs", "src/main.rs"},
		},
		{
			name:  "a test file",
			cargo: "[package]\nname = \"app\"\n",
			p:     "tests/it.rs",
			want:  []string{"build.rs", "src/lib.rs", "src/main.rs", "tests/it.rs"},
		},
		{
			name:  "discovery off",
			cargo: "[package]\nname = \"app\"\nautobins = false\nautotests = false\nbuild = false\n",
			p:     "tests/it.rs",
			want:  []string{"src/lib.rs"},
		},
		{
			name:  "paths the manifest gives",
			cargo: "[package]\nname = \"app\"\nbuild = \"tools/build.rs\"\n\n[lib]\npath = \"lib/root.rs\"\n\n[[bin]]\nname = \"cli\"\npath = \"cmd/cli.rs\"\n",
			p:     "lib/a.rs",
			want:  []string{"cmd/cli.rs", "lib/root.rs", "src/main.rs", "tools/build.rs"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeFiles{"Cargo.toml": tt.cargo}
			c := NewCargo(repo.read, repo.Grep, map[string]bool{})

			pkg, roots := c.CrateRoots(tt.p)

			assert.Equal(t, ".", pkg)
			assert.Equal(t, tt.want, roots)
		})
	}
}
