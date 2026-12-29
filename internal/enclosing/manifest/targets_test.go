package manifest

import (
	"errors"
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
			"serde = \"1\"\n" +
			"bin-only = { path = \"../bin-only\" }\n\n" +
			"[target.'cfg(unix)'.dependencies]\nlocal-codec = { path = \"../codec\" }\n\n" +
			"[target.'cfg(windows)'.dependencies]\ncodec = \"1\"\n\n" +
			"[build-dependencies]\nbuilder = { path = \"../common\", package = \"my-common\" }\n",
		"vendor/other-common/Cargo.toml":      "[package]\nname = \"other-common\"\n",
		"vendor/other-common/src/lib.rs":      "",
		"crates/common/src/lib.rs":            "",
		"crates/named/src/lib.rs":             "",
		"crates/app/src/lib.rs":               "",
		"crates/codec/src/lib.rs":             "",
		"..vendor/dotted/src/lib.rs":          "",
		"crates/binary/Cargo.toml":            "[package]\nname = \"binary\"\n\n[dependencies]\nbinary = { path = \"../common\", package = \"my-common\" }\n",
		"crates/binary/src/main.rs":           "",
		"crates/abs/crates/common/Cargo.toml": "[package]\nname = \"abs-common\"\n\n[lib]\nname = \"other\"\n",
		"crates/abs/crates/common/src/lib.rs": "",
		"crates/ext/Cargo.toml": "[package]\nname = \"ext\"\n\n[dependencies]\nlocal-codec = { path = \"../codec\" }\n\n" +
			"[target.'cfg(windows)'.dependencies]\nvendor-codec = { path = \"../../../outside/codec\" }\n",
		"crates/codec/Cargo.toml":    "[package]\nname = \"local-codec\"\n\n[lib]\nname = \"codec\"\n",
		"crates/bin-only/Cargo.toml": "[package]\nname = \"bin-only\"\nautolib = false\n",
		"crates/nolib/Cargo.toml":    "[package]\nname = \"nolib\"\nautolib = false\n\n[dependencies]\nnolib = { path = \"../common\", package = \"my-common\" }\n",
		"crates/abs/Cargo.toml":      "[package]\nname = \"abs\"\n\n[dependencies]\nother = { path = \"/crates/common\", package = \"abs-common\" }\n",
		"crates/dots/Cargo.toml":     "[package]\nname = \"dots\"\n\n[dependencies]\ndotted = { path = \"../../..vendor/dotted\" }\n",
		"..vendor/dotted/Cargo.toml": "[package]\nname = \"dotted\"\n",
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
		{name: "a path dependency another target binds from a registry", from: "crates/app/src/lib.rs", ident: "codec"},
		{name: "a dependency with no library", from: "crates/app/src/lib.rs", ident: "bin_only"},
		{name: "not its own package without a library", from: "crates/nolib/src/main.rs", ident: "nolib", want: "crates/common/src/lib.rs"},
		{name: "a package with no src/lib.rs", from: "crates/binary/src/main.rs", ident: "binary", want: "crates/common/src/lib.rs"},
		{name: "a path dependency outside the repository may have any library name", from: "crates/ext/src/lib.rs", ident: "codec"},
		{name: "an absolute path", from: "crates/abs/src/lib.rs", ident: "other"},
		{name: "a directory starting with two dots", from: "crates/dots/src/lib.rs", ident: "dotted", want: "..vendor/dotted/src/lib.rs"},
		{name: "a build script's build-dependency", from: "crates/app/build.rs", ident: "builder", want: "crates/common/src/lib.rs"},
		{name: "not a build script's normal dependency", from: "crates/app/build.rs", ident: "my_common"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(ws.read, nil)

			root, ok := c.LibraryRoot(tt.from, tt.ident)

			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, root)
		})
	}
}

// A build script's module binds a name through the build-dependencies, and
// a file that may be the script's or another target's binds none.
func TestCargoLibraryRootOwner(t *testing.T) {
	repo := fakeFiles{
		"Cargo.toml": "[package]\nname = \"app\"\n\n[dependencies]\ntool = { path = \"runtime\", package = \"runtime\" }\n\n" +
			"[build-dependencies]\ntool = { path = \"codegen\", package = \"codegen\" }\n",
		"runtime/Cargo.toml": "[package]\nname = \"runtime\"\n",
		"runtime/src/lib.rs": "",
		"codegen/Cargo.toml": "[package]\nname = \"codegen\"\n",
		"codegen/src/lib.rs": "",
	}
	tests := []struct {
		name  string
		owner CargoOwner
		want  string
	}{
		{name: "another target's", owner: OwnerTarget, want: "runtime/src/lib.rs"},
		{name: "the build script's", owner: OwnerBuildScript, want: "codegen/src/lib.rs"},
		{name: "unknown", owner: OwnerUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := NewCargo(repo.read, func(p, buildScript string) CargoOwner {
				assert.Equal(t, "helper.rs", p)
				assert.Equal(t, "build.rs", buildScript)
				return tt.owner
			})

			root, ok := c.LibraryRoot("helper.rs", "tool")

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
			name:  "targets the manifest names without a path",
			cargo: "[package]\nname = \"app\"\nautobins = false\nautotests = false\n\n[[bin]]\nname = \"tool\"\n\n[[bin]]\nname = \"app\"\n\n[[test]]\nname = \"smoke\"\n",
			p:     "src/bin/tool.rs",
			want: []string{
				"build.rs",
				"src/bin/app.rs",
				"src/bin/app/main.rs",
				"src/bin/tool.rs",
				"src/bin/tool/main.rs",
				"src/lib.rs",
				"src/main.rs",
				"tests/smoke.rs",
				"tests/smoke/main.rs",
			},
		},
		{
			name:  "edition 2015: no discovery of a kind the manifest lists",
			cargo: "[package]\nname = \"app\"\n\n[[bin]]\nname = \"cli\"\npath = \"tools/cli.rs\"\n",
			p:     "src/lib.rs",
			want:  []string{"build.rs", "src/lib.rs", "tools/cli.rs"},
		},
		{
			name:  "no library",
			cargo: "[package]\nname = \"app\"\nautolib = false\n",
			p:     "src/main.rs",
			want:  []string{"build.rs", "src/main.rs"},
		},
		{
			name:  "paths the manifest gives",
			cargo: "[package]\nname = \"app\"\nedition = \"2021\"\nbuild = \"tools/build.rs\"\n\n[lib]\npath = \"lib/root.rs\"\n\n[[bin]]\nname = \"cli\"\npath = \"cmd/cli.rs\"\n",
			p:     "lib/a.rs",
			want:  []string{"cmd/cli.rs", "lib/root.rs", "src/main.rs", "tools/build.rs"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := fakeFiles{"Cargo.toml": tt.cargo, "src/lib.rs": ""}
			c := NewCargo(repo.read, nil)

			pkg, roots := c.CrateRoots(tt.p)

			assert.Equal(t, ".", pkg)
			assert.Equal(t, tt.want, roots)
		})
	}
}

// A library Bark can't establish leaves a name it may bind unknown: a
// src/lib.rs it fails to read (not a missing one), or an entry inherited
// from a workspace it can't read. Each package's src/lib.rs is read once.
func TestCargoLibraryRootUnreadable(t *testing.T) {
	codec := "[package]\nname = \"local-codec\"\n\n[lib]\nname = \"codec\"\n"
	tests := []struct {
		name  string
		files fakeFiles
		want  string
	}{
		{
			name: "the only library of the name",
			files: fakeFiles{
				"Cargo.toml":       "[package]\nname = \"solo\"\n\n[dependencies]\nlocal-codec = { path = \"codec\" }\n",
				"codec/Cargo.toml": codec,
			},
			want: "codec/src/lib.rs",
		},
		{
			name: "another whose src/lib.rs can't be read",
			files: fakeFiles{
				"Cargo.toml": "[package]\nname = \"solo\"\n\n[dependencies]\nlocal-codec = { path = \"codec\" }\n\n" +
					"[target.'cfg(windows)'.dependencies]\nbroken-codec = { path = \"broken\" }\n",
				"codec/Cargo.toml":  codec,
				"broken/Cargo.toml": "[package]\nname = \"broken-codec\"\n\n[lib]\nname = \"codec\"\n",
			},
		},
		{
			name: "another inherited from a workspace Bark can't read",
			files: fakeFiles{
				"Cargo.toml": "[package]\nname = \"solo\"\n\n[dependencies]\nlocal-codec = { path = \"codec\" }\n\n" +
					"[target.'cfg(windows)'.dependencies]\nvendor-codec = { workspace = true }\n",
				"codec/Cargo.toml": codec,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.files["src/lib.rs"] = ""
			tt.files["codec/src/lib.rs"] = ""
			reads := map[string]int{}
			read := func(p string) ([]byte, error) {
				reads[p]++
				if p == "broken/src/lib.rs" {
					return nil, errors.New("permission denied")
				}
				return tt.files.read(p)
			}
			c := NewCargo(read, nil)

			_, roots := c.CrateRoots("broken/src/a.rs")
			assert.NotContains(t, roots, "", "an unread library isn't a crate root")

			root, ok := c.LibraryRoot("src/lib.rs", "codec")
			again, _ := c.LibraryRoot("src/lib.rs", "codec")

			assert.Equal(t, tt.want != "", ok)
			assert.Equal(t, tt.want, root)
			assert.Equal(t, root, again)
			assert.LessOrEqual(t, reads["codec/src/lib.rs"], 1)
		})
	}
}
