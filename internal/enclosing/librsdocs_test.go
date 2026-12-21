package enclosing

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testCratesIO = "registry+https://github.com/rust-lang/crates.io-index"
	testSparseIO = "sparse+https://index.crates.io/"
	testIndexDir = "index.crates.io-fake0123456789ab"
)

// fakeCargoHome creates a fake CARGO_HOME in t.TempDir() and sets CARGO_HOME.
func fakeCargoHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CARGO_HOME", home)
	return home
}

// writeCrate writes files into $CARGO_HOME/registry/src/<indexDir>/<name>-<version>/
// along with .cargo-ok (unless callers remove it).
func writeCrate(t *testing.T, home, indexDir, name, version string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(home, "registry", "src", indexDir, name+"-"+version)
	for rel, content := range files {
		writeCacheFile(t, filepath.Join(dir, filepath.FromSlash(rel)), content)
	}
	writeCacheFile(t, filepath.Join(dir, ".cargo-ok"), `{"v":1}`)
	return dir
}

// rsLibraryPieces runs LibraryPieces for a diff adding the line matching match in path.
func rsLibraryPieces(t *testing.T, repo fakeRepo, p, code, match, extraDiff string) []piece.Piece {
	t.Helper()
	repo[p] = code
	n := lineOf(t, code, match)
	return LibraryPieces(t.Context(), addDiff(repo, p, n, n)+extraDiff, repo)
}

func pieceDump(pc piece.Piece) []string {
	return append([]string{pc.Path + " (" + pc.Label + ")"}, pc.Lines...)
}

func TestLibraryPieces_RustFunctionsAndDocs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": `//! Inner crate doc must not appear.

// Non-doc comment above must not appear.
/// Parses an input string.
/// Returns an error on malformed input.
#[must_use]
#[inline]
pub fn parse<T>(input: &str) -> Result<T, ()>
where
    T: Sized,
{
    let secret_body_var = 42;
    let _ = secret_body_var;
    Err(())
}

/**
 * Block doc comment.
 */
#[doc = "Extra doc attribute."]
pub fn block_doc(x: i32) -> i32 { x + 1 }

pub fn one_liner() -> bool { true }
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("slash docs, attributes, where clause, no body, no inner or non-doc comment", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::parse::<i32>(\"x\");\n}\n", "alpha::parse", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of parse in alpha 1.2.3)",
			"/// Parses an input string.",
			"/// Returns an error on malformed input.",
			"#[must_use]",
			"#[inline]",
			"pub fn parse<T>(input: &str) -> Result<T, ()>",
			"where",
			"    T: Sized,",
		}, pieceDump(got[0]))
	})

	t.Run("block doc and #[doc] attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::block_doc(1);\n}\n", "alpha::block_doc", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of block_doc in alpha 1.2.3)",
			"/**",
			" * Block doc comment.",
			" */",
			`#[doc = "Extra doc attribute."]`,
			"pub fn block_doc(x: i32) -> i32",
		}, pieceDump(got[0]))
	})

	t.Run("one-line body cut at brace", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::one_liner();\n}\n", "alpha::one_liner", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.2.3/src/lib.rs (declaration of one_liner in alpha 1.2.3)",
			"pub fn one_liner() -> bool",
		}, pieceDump(got[0]))
	})
}

func TestLibraryPieces_RustTypesAndTraits(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// A configuration struct.
#[derive(Debug)]
pub struct Config {
    pub timeout_ms: u64,
    pub retries: u8,
}

/// A tuple wrapper.
pub struct Pair(pub u32, pub u32);

/// An error enum.
pub enum Error {
    /// Timed out.
    Timeout(u64),
    Closed { code: i32 },
}

/// A runner trait.
pub trait Runner {
    /// Starts execution.
    fn start(&self);

    /// Stops execution with a default body.
    fn stop(&self) {
        let hidden = 1;
        let _ = hidden;
    }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("struct literal", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Config { timeout_ms: 1, retries: 2 };\n}\n", "alpha::Config", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Config in alpha 1.0.0)",
			"/// A configuration struct.",
			"#[derive(Debug)]",
			"pub struct Config {",
			"    pub timeout_ms: u64,",
			"    pub retries: u8,",
			"}",
		}, pieceDump(got[0]))
	})

	t.Run("tuple struct call", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Pair(1, 2);\n}\n", "alpha::Pair", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Pair in alpha 1.0.0)",
			"/// A tuple wrapper.",
			"pub struct Pair(pub u32, pub u32);",
		}, pieceDump(got[0]))
	})

	t.Run("enum tuple variant call", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Error::Timeout(5);\n}\n", "alpha::Error::Timeout", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Error in alpha 1.0.0", got[0].Label)
		assert.Contains(t, got[0].Lines, "pub enum Error {")
		assert.Contains(t, got[0].Lines, "    Timeout(u64),")
	})

	t.Run("enum struct variant literal", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Error::Closed { code: 1 };\n}\n", "alpha::Error::Closed", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Error in alpha 1.0.0", got[0].Label)
	})

	t.Run("trait method call strips default body", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::stop(r);\n}\n", "alpha::Runner::stop", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of Runner in alpha 1.0.0)",
			"/// A runner trait.",
			"pub trait Runner {",
			"    /// Starts execution.",
			"    fn start(&self);",
			"",
			"    /// Stops execution with a default body.",
			"    fn stop(&self);",
			"}",
		}, pieceDump(got[0]))
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "hidden")
	})
}

func TestLibraryPieces_RustInherentImplsAndTypeAliases(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod a;
pub mod b;

pub struct Client<T> {
    inner: T,
}

pub type DefaultClient = Client<u8>;

pub trait Extra {
    fn trait_only() {}
}

impl Extra for Client<u8> {
    fn trait_only() {}
}

impl<T> Client<T> {
    /// Private helper must not be shown.
    fn secret_ctor(inner: T) -> Self { Self { inner } }
}

pub struct Dup;

#[cfg(unix)]
impl Dup {
    pub fn open() -> Self { Self }
}

#[cfg(windows)]
impl Dup {
    pub fn open() -> Self { Self }
}
`,
		"src/client_impl.rs": "",
		"src/a.rs": `use crate::Client;

pub struct Widget;

impl Widget {
    /// Widget A constructor.
    pub fn make() -> Self { Self }
}

impl<T> Client<T> {
    /// Creates a new client.
    pub fn new(inner: T) -> Self {
        Self { inner }
    }
}
`,
		"src/b.rs": `pub struct Widget;

impl Widget {
    /// Widget B constructor.
    pub fn make() -> Self { Self }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("inherent impl in another module", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Client::<i32>::new(1);\n}\n", "new(1)", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/a.rs (declaration of Client::new in alpha 1.0.0)",
			"impl<T> Client<T>",
			"    /// Creates a new client.",
			"    pub fn new(inner: T) -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("type alias resolves to underlying inherent impl", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::DefaultClient::new(1);\n}\n", "DefaultClient::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/a.rs", got[0].Path)
	})

	t.Run("same-named types in different modules do not collide", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::a::Widget::make();\n}\n", "a::Widget::make", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/a.rs (declaration of Widget::make in alpha 1.0.0)",
			"impl Widget",
			"    /// Widget A constructor.",
			"    pub fn make() -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("trait impl left out", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Client::trait_only();\n}\n", "trait_only", "")
		assert.Empty(t, got)
	})

	t.Run("private associated fn left out", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Client::secret_ctor(1);\n}\n", "secret_ctor", "")
		assert.Empty(t, got)
	})

	t.Run("cfg twin inherent impls give nothing", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Dup::open();\n}\n", "Dup::open", "")
		assert.Empty(t, got)
	})
}

func TestLibraryPieces_RustModulesAndPaths(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[lib]\npath = \"custom/entry.rs\"\n",
		"custom/entry.rs": `pub mod dirmod;
pub mod leaf;

pub mod inline {
    pub fn in_inline() {}
}

#[path = "rel/placed.rs"]
pub mod placed;

#[path = "../../../etc/passwd"]
pub mod escaped;

#[path = "/tmp/abs.rs"]
pub mod abs_escaped;

#[path = "not_rs.txt"]
pub mod bad_ext;

#[cfg_attr(unix, path = "rel/placed.rs")]
pub mod cond_path;
`,
		"custom/dirmod/mod.rs": `/// From dir mod.
pub fn dir_fn() {}
`,
		"custom/leaf.rs": `pub mod child;
`,
		"custom/leaf/child.rs": `/// From non-mod child file.
pub fn child_fn() {}
`,
		"custom/rel/placed.rs": `/// From #[path].
pub fn placed_fn() {}
`,
		"custom/not_rs.txt": "pub fn bad_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	for _, tt := range []struct {
		name, call, wantPath string
	}{
		{"custom lib path and dir mod", "alpha::dirmod::dir_fn()", "alpha@1.0.0/custom/dirmod/mod.rs"},
		{"non-mod file child", "alpha::leaf::child::child_fn()", "alpha@1.0.0/custom/leaf/child.rs"},
		{"inline pub mod", "alpha::inline::in_inline()", "alpha@1.0.0/custom/entry.rs"},
		{"#[path] inside crate", "alpha::placed::placed_fn()", "alpha@1.0.0/custom/rel/placed.rs"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantPath, got[0].Path)
		})
	}

	t.Run("#[path] in non-mod file resolves relative to file dir", func(t *testing.T) {
		home2 := fakeCargoHome(t)
		writeCrate(t, home2, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod leaf;\n",
			"src/leaf.rs": `#[path = "sibling.rs"]
pub mod sib;
`,
			"src/sibling.rs": "/// Sibling module.\npub fn sib_fn() {}\n",
		})
		repo2 := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo2, "src/main.rs", "fn run() {\n    alpha::leaf::sib::sib_fn();\n}\n", "sib_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/sibling.rs", got[0].Path)
	})

	for _, call := range []string{
		"alpha::escaped::x()",
		"alpha::abs_escaped::x()",
		"alpha::bad_ext::bad_fn()",
		"alpha::cond_path::placed_fn()",
	} {
		t.Run("rejected "+call, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, "")
			assert.Empty(t, got)
		})
	}
}

func TestLibraryPieces_RustReexportsAndCrossCrate(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nb = { package = \"beta\", version = \"2.0.0\" }\nlocal-ws = { version = \"0.1.0\" }\n",
		"src/lib.rs": `mod hidden;
pub mod sub;
pub mod sub2;

pub use self::hidden::secret_pub as renamed;
pub use sub::{alpha_fn, nested::deep_fn as deep};
pub use sub::glob_src::*;
pub use b::beta_fn;
pub use b::BetaType;
pub use b::glob_beta::*;
pub use local_ws::ws_fn;
pub(crate) use hidden::crate_only;
`,
		"src/hidden.rs": `/// Re-exported from private mod.
pub fn secret_pub() {}
pub fn crate_only() {}
pub(crate) fn internal_fn() {}
fn private_fn() {}
`,
		"src/sub.rs": `pub mod nested;
pub mod glob_src;

pub fn alpha_fn() {}
`,
		"src/sub/nested.rs": `use crate::hidden::secret_pub;
pub use super::alpha_fn as super_fn;
pub fn deep_fn() { let _ = secret_pub; }
`,
		"src/sub/glob_src.rs": `/// From glob re-export.
pub fn from_glob() {}
pub fn clash() {}
`,
		"src/sub2.rs": `pub use crate::sub::glob_src::clash;
`,
	})
	writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod glob_beta;

/// From beta crate.
pub fn beta_fn() {}

pub struct BetaType;

impl BetaType {
    /// Beta inherent constructor.
    pub fn build() -> Self { Self }
}
`,
		"src/glob_beta.rs": `/// From beta glob.
pub fn beta_glob_fn() {}
`,
	})
	writeCrate(t, home, testIndexDir, "local-ws", "0.1.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"local-ws\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn ws_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["beta 2.0.0", "local-ws"]

[[package]]
name = "beta"
version = "2.0.0"
source = "` + testSparseIO + `"

[[package]]
name = "local-ws"
version = "0.1.0"
`,
	}

	tests := []struct {
		name, call, wantPath, wantLabel string
	}{
		{"private mod re-exported as renamed", "alpha::renamed()", "alpha@1.0.0/src/hidden.rs", "declaration of renamed in alpha 1.0.0"},
		{"nested group re-export", "alpha::deep()", "alpha@1.0.0/src/sub/nested.rs", "declaration of deep in alpha 1.0.0"},
		{"glob re-export", "alpha::from_glob()", "alpha@1.0.0/src/sub/glob_src.rs", "declaration of from_glob in alpha 1.0.0"},
		{"cross-crate renamed pub use", "alpha::beta_fn()", "beta@2.0.0/src/lib.rs", "declaration of beta_fn in beta 2.0.0"},
		{"cross-crate pub use glob", "alpha::beta_glob_fn()", "beta@2.0.0/src/glob_beta.rs", "declaration of beta_glob_fn in beta 2.0.0"},
		{"cross-crate Type::f searches defining crate", "alpha::BetaType::build()", "beta@2.0.0/src/lib.rs", "declaration of BetaType::build in beta 2.0.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantPath, got[0].Path)
			assert.Equal(t, tt.wantLabel, got[0].Label)
		})
	}

	t.Run("cross-crate non-crates.io dep refused", func(t *testing.T) {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::ws_fn();\n}\n", "alpha::ws_fn", ""))
	})

	t.Run("visibility checks", func(t *testing.T) {
		for _, call := range []string{
			"alpha::hidden::secret_pub()",
			"alpha::hidden::internal_fn()",
			"alpha::hidden::private_fn()",
			"alpha::crate_only()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
		}
	})
}

func TestLibraryPieces_RustAmbiguityAndCfgTest(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod g1;
pub mod g2;

pub use g1::*;
pub use g2::*;

#[cfg(unix)]
pub fn platform() -> i32 { 1 }

#[cfg(windows)]
pub fn platform() -> i32 { 2 }

#[cfg(test)]
pub fn only_one() {}

pub fn only_one() {}

macro_rules! gen_fn { () => { pub fn generated() {} }; }
gen_fn!();
`,
		"src/g1.rs": "pub fn dup_glob() {}\n",
		"src/g2.rs": "pub fn dup_glob() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::platform();\n}\n", "alpha::platform", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::dup_glob();\n}\n", "alpha::dup_glob", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::generated();\n}\n", "alpha::generated", ""))

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::only_one();\n}\n", "alpha::only_one", "")
	require.Len(t, got, 1)
	assert.Equal(t, "declaration of only_one in alpha 1.0.0", got[0].Label)
}

func TestLibraryPieces_RustSecurityAndIndexDirs(t *testing.T) {
	home := fakeCargoHome(t)
	outside := t.TempDir()
	outsideRS := filepath.Join(outside, "escape.rs")
	require.NoError(t, os.WriteFile(outsideRS, []byte("pub fn evil() {}\n"), 0o644))
	outsideOK := filepath.Join(outside, "ok")
	require.NoError(t, os.WriteFile(outsideOK, []byte("ok"), 0o644))

	writeCrate(t, home, "index.crates.io-second0000000000", "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// Found in second index dir.\npub fn found() {}\n",
	})

	noOkDir := writeCrate(t, home, testIndexDir, "nook", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"nook\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn run() {}\n",
	})
	require.NoError(t, os.Remove(filepath.Join(noOkDir, ".cargo-ok")))

	linkOkDir := writeCrate(t, home, testIndexDir, "linkok", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"linkok\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn run() {}\n",
	})
	require.NoError(t, os.Remove(filepath.Join(linkOkDir, ".cargo-ok")))
	require.NoError(t, os.Symlink(outsideOK, filepath.Join(linkOkDir, ".cargo-ok")))

	linkRSDir := writeCrate(t, home, testIndexDir, "linkrs", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"linkrs\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub mod esc;\n",
	})
	require.NoError(t, os.Symlink(outsideRS, filepath.Join(linkRSDir, "src", "esc.rs")))

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\nnook = \"1.0.0\"\nlinkok = \"1.0.0\"\nlinkrs = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha", "nook", "linkok", "linkrs"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "nook"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "linkok"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "linkrs"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::found();\n}\n", "alpha::found", "")
	require.Len(t, got, 1)
	assert.Equal(t, "alpha@1.0.0/src/lib.rs", got[0].Path)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    nook::run();\n}\n", "nook::run", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    linkok::run();\n}\n", "linkok::run", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    linkrs::esc::evil();\n}\n", "linkrs::esc::evil", ""))
}

func TestLibraryPieces_RustFileCap(t *testing.T) {
	home := fakeCargoHome(t)
	var lib strings.Builder
	lib.WriteString("pub struct Thing;\n#[cfg(feature = \"a\")]\nimpl Thing {\n    pub fn make() -> Self { Self }\n}\n")
	files := map[string]string{
		"Cargo.toml": "[package]\nname = \"big\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
	}
	for i := range maxRsFiles + 5 {
		name := fmt.Sprintf("m%03d", i)
		fmt.Fprintf(&lib, "pub mod %s;\n", name)
		files["src/"+name+".rs"] = ""
	}
	files["src/lib.rs"] = lib.String()
	writeCrate(t, home, testIndexDir, "big", "1.0.0", files)

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nbig = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"big\"]\n\n[[package]]\nname = \"big\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = big::Thing::make();\n}\n", "big::Thing::make", "")
	assert.Empty(t, got, "hitting maxRsFiles during inherent impl walk must return unknown, not the first match")

	t.Run("probe misses count toward maxRsFiles", func(t *testing.T) {
		home2 := fakeCargoHome(t)
		var lib2 strings.Builder
		lib2.WriteString("pub struct Thing;\n#[cfg(feature = \"a\")]\nimpl Thing {\n    pub fn make() -> Self { Self }\n}\n")
		files2 := map[string]string{
			"Cargo.toml": "[package]\nname = \"dirs\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		// Each dir module misses src/<name>.rs before hitting src/<name>/mod.rs.
		for i := range maxRsFiles/2 + 2 {
			name := fmt.Sprintf("d%03d", i)
			fmt.Fprintf(&lib2, "pub mod %s;\n", name)
			files2["src/"+name+"/mod.rs"] = ""
		}
		files2["src/lib.rs"] = lib2.String()
		writeCrate(t, home2, testIndexDir, "dirs", "1.0.0", files2)

		repo2 := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\ndirs = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"dirs\"]\n\n[[package]]\nname = \"dirs\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}

		assert.Empty(t, rsLibraryPieces(t, repo2, "src/main.rs", "fn run() {\n    let _ = dirs::Thing::make();\n}\n", "dirs::Thing::make", ""))
	})
}

type rsPathsDiffRepo struct {
	fakeRepo
	depsDiff string
}

func (r rsPathsDiffRepo) PathsDiff(context.Context, []string, func(string) bool) (string, bool) {
	return r.depsDiff, true
}

func TestLibraryPieces_RustChangedCrateStripsDocs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// Untrusted doc comment.
#[doc = "Untrusted doc attr."]
#[must_use = "Untrusted note"]
pub fn run(x: i32 /* inline */) -> i32 // trailing
{
    x + 1
}
`,
	})
	writeCrate(t, home, testIndexDir, "wrap", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"wrap\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"src/lib.rs": "pub use alpha::run;\n",
	})
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\nwrap = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\", \"wrap\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"alpha\"]\n",
	}
	verLine := lineOf(t, baseRepo["Cargo.lock"], `version = "1.2.3"`)
	lockDiff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", verLine, verLine)

	t.Run("Cargo.lock change via PathsDiff strips docs and attributes", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, lockDiff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "Untrusted")
		assert.NotContains(t, joined, "inline")
		assert.NotContains(t, joined, "trailing")
		assert.Contains(t, joined, "pub fn run(x: i32")
		assert.Contains(t, joined, "-> i32")
	})

	t.Run("re-exported crate changed strips docs", func(t *testing.T) {
		got := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = wrap::run(1);\n}\n", "wrap::run", "\n"+lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, header := range []string{"[[package]] # note", "[[ package ]]", "[[package]]# note", `[["package"]]`, `[['package']]`} {
		t.Run("Cargo.lock "+header+" re-pin strips docs", func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], "[[package]]\nname = \"alpha\"", header+"\nname = \"alpha\"", 1)
			code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
			repo["src/main.rs"] = code
			n := lineOf(t, code, "alpha::run")
			vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
			diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			joined := strings.Join(got[0].Lines, "\n")
			assert.NotContains(t, joined, "Untrusted")
			assert.NotContains(t, joined, "inline")
			assert.NotContains(t, joined, "trailing")
			assert.Contains(t, joined, "pub fn run(x: i32")
		})
	}

	t.Run("Cargo.lock name value with comment without space re-pin strips docs", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], `name = "alpha"`, `name = "alpha"# note`, 1)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, tc := range []struct {
		name, toml string
	}{
		{
			name: "Cargo.toml table header comment without space re-pin strips docs",
			toml: "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.alpha]# note\nversion = \"1.2.3\"\n",
		},
		{
			name: "Cargo.toml package value comment without space re-pin strips docs",
			toml: "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.a]\npackage = \"alpha\"# note\nversion = \"1.2.3\"\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.toml"] = tc.toml
			code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
			if strings.Contains(tc.toml, "[dependencies.a]") {
				code = "fn f() {\n    let _ = a::run(1);\n}\n"
			}
			repo["src/main.rs"] = code
			n := lineOf(t, code, "::run")
			vl := lineOf(t, tc.toml, `version = "1.2.3"`)
			diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
		})
	}

	t.Run("Cargo.lock escaped name value withholds docs end to end", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		repo["Cargo.lock"] = strings.Replace(baseRepo["Cargo.lock"], `name = "alpha"`, `name = "\u0061lpha"`, 1)
		code := "fn f() {\n    let _ = alpha::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "alpha::run")
		vl := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	t.Run("Cargo.toml escaped package value withholds docs end to end", func(t *testing.T) {
		repo := fakeRepo{}
		maps.Copy(repo, baseRepo)
		toml := "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies.a]\npackage = \"\\u0061lpha\"\nversion = \"1.2.3\"\n"
		repo["Cargo.toml"] = toml
		code := "fn f() {\n    let _ = a::run(1);\n}\n"
		repo["src/main.rs"] = code
		n := lineOf(t, code, "a::run")
		vl := lineOf(t, toml, `version = "1.2.3"`)
		diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", vl, vl)
		got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
	})

	for _, tc := range []struct {
		name, toml, call, verLine string
	}{
		{
			name:    "Cargo.toml dotted version key withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha.version = \"1.2.3\"\n",
			call:    "alpha::run",
			verLine: `alpha.version = "1.2.3"`,
		},
		{
			name:    "Cargo.toml dotted rename withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na.package = \"alpha\"\na.version = \"1.2.3\"\n",
			call:    "a::run",
			verLine: `a.version = "1.2.3"`,
		},
		{
			name:    "Cargo.toml dotted escaped rename withholds docs end to end",
			toml:    "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\na.package = \"\\u0061lpha\"\na.version = \"1.2.3\"\n",
			call:    "a::run",
			verLine: `a.version = "1.2.3"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["Cargo.toml"] = tc.toml
			code := "fn f() {\n    let _ = " + tc.call + "(1);\n}\n"
			repo["src/main.rs"] = code
			n := lineOf(t, code, tc.call)
			vl := lineOf(t, tc.toml, tc.verLine)
			old := strings.Replace(tc.verLine, "1.2.3", "1.2.2", 1)
			diff := fmt.Sprintf("diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -%d,1 +%d,1 @@\n-%s\n+%s\n", vl, vl, old, tc.verLine)
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", n, n), rsPathsDiffRepo{repo, diff})
			require.Len(t, got, 1)
			assert.Equal(t, "declaration of run in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
			assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Untrusted")
		})
	}
}

func TestLibraryPieces_RustLongIdentAndLongDoc(t *testing.T) {
	home := fakeCargoHome(t)
	longName := strings.Repeat("a", maxLibraryIdent+1)
	var longDoc strings.Builder
	for i := range maxLibraryPieceLines + 10 {
		fmt.Fprintf(&longDoc, "/// Line %d of documentation.\n", i+1)
	}
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn bad_sig(" + longName + ": i32) {}\n\n" +
			"pub fn long_body() {\n    let " + longName + " = 1;\n    let _ = " + longName + ";\n}\n\n" +
			longDoc.String() + "pub fn many_docs(x: i32) -> i32 {\n    x\n}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::bad_sig(1);\n}\n", "alpha::bad_sig", ""))

	bodyGot := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::long_body();\n}\n", "alpha::long_body", "")
	require.Len(t, bodyGot, 1)

	docGot := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::many_docs(1);\n}\n", "alpha::many_docs", "")
	require.Len(t, docGot, 1)
	assert.LessOrEqual(t, len(docGot[0].Lines), maxLibraryPieceLines)
	assert.Equal(t, "/// Line 1 of documentation.", docGot[0].Lines[0])
	assert.Equal(t, "pub fn many_docs(x: i32) -> i32", docGot[0].Lines[len(docGot[0].Lines)-1])
}

func TestLibraryPieces_RustReviewEdgeCases(t *testing.T) {
	t.Run("3-segment pub use enforces pub on final item", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `mod a;
pub use a::b::pub_fn;
pub use a::b::priv_fn;
pub use a::b::crate_fn;
`,
			"src/a.rs": "pub(crate) mod b;\n",
			"src/a/b.rs": `pub fn pub_fn() {}
fn priv_fn() {}
pub(crate) fn crate_fn() {}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::pub_fn();\n}\n", "alpha::pub_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/a/b.rs", got[0].Path)
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::priv_fn();\n}\n", "alpha::priv_fn", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::crate_fn();\n}\n", "alpha::crate_fn", ""))
	})

	t.Run("bare cross-crate pub use glob and alias", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"2.0.0\"\n",
			"src/lib.rs": `pub use beta::*;
pub use beta as b_alias;
`,
		})
		writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "/// From beta.\npub fn beta_fn() {}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"2.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		gotGlob := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::beta_fn();\n}\n", "alpha::beta_fn", "")
		require.Len(t, gotGlob, 1)
		assert.Equal(t, "beta@2.0.0/src/lib.rs", gotGlob[0].Path)

		gotAlias := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::b_alias::beta_fn();\n}\n", "b_alias::beta_fn", "")
		require.Len(t, gotAlias, 1)
		assert.Equal(t, "beta@2.0.0/src/lib.rs", gotAlias[0].Path)
	})

	t.Run("unrelated impl with opaque glob does not abort inherent impl search", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"1.0.0\"\n",
			"src/lib.rs": `pub mod other;
pub struct Target;
impl Target {
    /// Creates Target.
    pub fn new() -> Self { Self }
}
`,
			"src/other.rs": `use beta::*;
impl Unrelated {
    pub fn unrelated_fn() {}
}
`,
		})
		writeCrate(t, home, testIndexDir, "beta", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub struct Unrelated;\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Target::new();\n}\n", "Target::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Target::new in alpha 1.0.0", got[0].Label)
	})

	t.Run("inactive optional cross-crate glob does not block active glob", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nopt-dep = { version = \"1.0.0\", optional = true }\n",
			"src/lib.rs": `pub mod active_sub;
pub use active_sub::*;
#[cfg(feature = "opt")]
pub use opt_dep::*;
`,
			"src/active_sub.rs": "/// Active item.\npub fn active_fn() {}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::active_fn();\n}\n", "active_fn", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/active_sub.rs", got[0].Path)
	})

	t.Run("pub use private_mod::* exports pub items only", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `mod hidden_glob;
pub use hidden_glob::*;
`,
			"src/hidden_glob.rs": `/// Public item via private glob.
pub fn visible() {}
pub(crate) fn crate_hidden() {}
fn private_hidden() {}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::visible();\n}\n", "alpha::visible", "")
		require.Len(t, got, 1)
		assert.Equal(t, "alpha@1.0.0/src/hidden_glob.rs", got[0].Path)
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::crate_hidden();\n}\n", "alpha::crate_hidden", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::private_hidden();\n}\n", "alpha::private_hidden", ""))
	})

	t.Run("cross-crate type alias through private mod glob resolves inherent method", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml":     "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"1.0.0\"\n",
			"src/lib.rs":     "mod wrapper;\npub use wrapper::Alias;\n",
			"src/wrapper.rs": "pub type Alias<T> = beta::Inner<T>;\n",
		})
		writeCrate(t, home, testIndexDir, "beta", "1.0.0", map[string]string{
			"Cargo.toml":   "[package]\nname = \"beta\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs":   "mod inner;\npub use crate::inner::*;\n",
			"src/inner.rs": "pub struct Inner<T>(T);\nimpl<T> Inner<T> {\n    /// Constructs Inner.\n    pub const fn new(val: T) -> Self { Self(val) }\n}\n",
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"beta\"]\n\n[[package]]\nname = \"beta\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Alias::new(1);\n}\n", "Alias::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, "beta@1.0.0/src/inner.rs", got[0].Path)
		assert.Equal(t, "declaration of Alias::new in beta 1.0.0", got[0].Label)
	})
}

func TestLibraryPieces_RustPassThroughMacros(t *testing.T) {
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	t.Run("macro_use chain pass-through cfg_x! with pub mod reached by path and Type::f", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `#[macro_use]
mod macros;

cfg_x! {
    pub mod m;

    /// Direct item in macro body.
    pub fn top_fn(x: i32) -> i32 {
        x + 1
    }
}
`,
			"src/macros/mod.rs": `#[macro_use]
mod cfg;
`,
			"src/macros/cfg.rs": `macro_rules! cfg_x {
    ($($item:item)*) => {
        $(
            #[cfg(feature = "x")]
            #[cfg_attr(docsrs, doc(cfg(feature = "x")))]
            $item
        )*
    }
}
`,
			"src/m.rs": `/// Runs inside gated module.
pub fn run() {}

pub struct Builder;

impl Builder {
    /// Creates a new builder.
    pub fn new() -> Self {
        Self
    }
}
`,
		})

		gotPath := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::run();\n}\n", "alpha::m::run", "")
		require.Len(t, gotPath, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/m.rs (declaration of run in alpha 1.0.0)",
			"/// Runs inside gated module.",
			"pub fn run()",
		}, pieceDump(gotPath[0]))
		assert.Equal(t, 1, gotPath[0].Start)
		assert.Equal(t, 2, gotPath[0].End)

		gotType := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::m::Builder::new();\n}\n", "Builder::new", "")
		require.Len(t, gotType, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/m.rs (declaration of Builder::new in alpha 1.0.0)",
			"impl Builder",
			"    /// Creates a new builder.",
			"    pub fn new() -> Self",
		}, pieceDump(gotType[0]))
		assert.Equal(t, 7, gotType[0].Start)
		assert.Equal(t, 8, gotType[0].End)

		gotTop := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::top_fn(1);\n}\n", "alpha::top_fn", "")
		require.Len(t, gotTop, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of top_fn in alpha 1.0.0)",
			"    /// Direct item in macro body.",
			"    pub fn top_fn(x: i32) -> i32",
		}, pieceDump(gotTop[0]))
		assert.Equal(t, 7, gotTop[0].Start)
		assert.Equal(t, 8, gotTop[0].End)
	})

	t.Run("meta inner attribute form", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! feature {
    (
        #![$meta:meta]
        $($item:item)*
    ) => {
        $(
            #[cfg($meta)]
            #[cfg_attr(docsrs, doc(cfg($meta)))]
            $item
        )*
    }
}

feature! {
    #![all(feature = "a", feature = "b")]
    pub mod m;

    /// Gated helper.
    pub fn gated() {}
}

feature! {
    /// Missing inner meta must not match.
    pub fn missing_meta() {}
}
`,
			"src/m.rs": "/// Inside meta-gated module.\npub fn inside() {}\n",
		})

		gotMod := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::inside();\n}\n", "alpha::m::inside", "")
		require.Len(t, gotMod, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotMod[0].Path)

		gotFn := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::gated();\n}\n", "alpha::gated", "")
		require.Len(t, gotFn, 1)
		assert.Equal(t, "declaration of gated in alpha 1.0.0", gotFn[0].Label)
		assert.Equal(t, 18, gotFn[0].Start)
		assert.Equal(t, 19, gotFn[0].End)

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::missing_meta();\n}\n", "alpha::missing_meta", ""))
	})

	t.Run("cfg_x and cfg_not_x declaring same module file yield one target", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}

macro_rules! cfg_not_x {
    ($($i:item)*) => {
        $(
            #[cfg(not(feature = "x"))]
            $i
        )*
    }
}

cfg_x! {
    pub mod m;
}

cfg_not_x! {
    pub(crate) mod m;
}

pub use m::run as reexp_run;
pub use m::*;
`,
			"src/m.rs": "/// Shared module item.\npub fn run() {}\n\n/// Globbed item.\npub fn via_glob() {}\n",
		})

		gotDirect := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::m::run();\n}\n", "alpha::m::run", "")
		require.Len(t, gotDirect, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotDirect[0].Path)

		gotUse := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::reexp_run();\n}\n", "alpha::reexp_run", "")
		require.Len(t, gotUse, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotUse[0].Path)

		gotGlob := rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::via_glob();\n}\n", "alpha::via_glob", "")
		require.Len(t, gotGlob, 1)
		assert.Equal(t, "alpha@1.0.0/src/m.rs", gotGlob[0].Path)
	})

	t.Run("cfg_x and cfg_not_x giving two different items give nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}

macro_rules! cfg_not_x {
    ($($i:item)*) => {
        $(
            #[cfg(not(feature = "x"))]
            $i
        )*
    }
}

cfg_x! {
    pub fn dup() -> i32 { 1 }
    #[path = "m1.rs"]
    pub mod split;
}

cfg_not_x! {
    pub fn dup() -> i32 { 2 }
    #[path = "m2.rs"]
    pub mod split;
}
`,
			"src/m1.rs": "pub fn split_fn() {}\n",
			"src/m2.rs": "pub fn split_fn() {}\n",
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    let _ = alpha::dup();\n}\n", "alpha::dup", ""))
		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn f() {\n    alpha::split::split_fn();\n}\n", "alpha::split::split_fn", ""))
	})

	t.Run("rejected macro forms stay nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\ndep = \"1.0.0\"\n",
			"src/lib.rs": `#[macro_use]
extern crate dep;

#[macro_use]
mod defs;

macro_rules! two_rules {
    ($($i:item)*) => { $( $i )* };
    (alt $($i:item)*) => { $( $i )* };
}

macro_rules! adds_pub {
    ($($i:item)*) => { $( #[cfg(unix)] pub $i )* };
}

macro_rules! extra_item {
    ($($i:item)*) => { $( fn helper() {} $i )* };
}

macro_rules! wraps_mod {
    ($($i:item)*) => { pub mod wrapped { $( $i )* } };
}

macro_rules! single_item_matcher {
    ($i:item) => { $i };
}

macro_rules! tt_matcher {
    ($($i:tt)*) => { $( $i )* };
}

macro_rules! plus_matcher {
    ($($i:item)+) => { $( $i )+ };
}

macro_rules! dup_macro {
    ($($i:item)*) => { $( $i )* };
}

macro_rules! ok_macro {
    ($($i:item)*) => { $( #[cfg(unix)] $i )* };
}

two_rules! { pub fn from_two_rules() {} }
adds_pub! { fn from_adds_pub() {} }
extra_item! { pub fn from_extra_item() {} }
wraps_mod! { pub fn from_wrapped() {} }
single_item_matcher! { pub fn from_single_matcher() {} }
tt_matcher! { pub fn from_tt_matcher() {} }
plus_matcher! { pub fn from_plus_matcher() {} }
dup_macro! { pub fn from_dup_macro() {} }
from_dep! { pub fn from_other_crate() {} }
dep::from_dep! { pub fn from_qualified_crate() {} }
ok_macro! { pub fn bad_stmt() {} let x = 1; }
ok_macro! { pub fn bad_syntax() {} pub fn broken(123) }
`,
			"src/defs.rs": `macro_rules! dup_macro {
    ($($i:item)*) => { $( $i )* };
}
`,
		})
		writeCrate(t, home, testIndexDir, "dep", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"dep\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `#[macro_export]
macro_rules! from_dep {
    ($($i:item)*) => { $( $i )* };
}
`,
		})
		repo := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
			"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["dep"]

[[package]]
name = "dep"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
		}

		for _, call := range []string{
			"alpha::from_two_rules()",
			"alpha::from_adds_pub()",
			"alpha::from_extra_item()",
			"alpha::wrapped::from_wrapped()",
			"alpha::from_single_matcher()",
			"alpha::from_tt_matcher()",
			"alpha::from_plus_matcher()",
			"alpha::from_dup_macro()",
			"alpha::from_other_crate()",
			"alpha::from_qualified_crate()",
			"alpha::bad_stmt()",
			"alpha::bad_syntax()",
			"alpha::broken()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    "+call+";\n}\n", call, ""), call)
		}
	})
}

func TestLibraryPieces_RustTypeShortcut(t *testing.T) {
	manyMods := func(prefix, body string) map[string]string {
		var lib strings.Builder
		lib.WriteString(body)
		files := map[string]string{
			"Cargo.toml": "[package]\nname = \"" + prefix + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		for i := range maxRsFiles + 5 {
			name := fmt.Sprintf("m%03d", i)
			fmt.Fprintf(&lib, "pub mod %s;\n", name)
			files["src/"+name+".rs"] = ""
		}
		files["src/lib.rs"] = lib.String()
		return files
	}

	makeRepo := func(name string) fakeRepo {
		return fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\n" + name + " = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"" + name + "\"]\n\n[[package]]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
	}

	t.Run("shortcut succeeds over maxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "big", "1.0.0", manyMods("big", `pub struct Thing;

impl Thing {
    /// Constructs Thing.
    pub fn make() -> Self { Self }
}

pub struct Boxed<T: ?Sized>(T);

impl<T: ?Sized> Boxed<T> {
    /// Constructs Boxed.
    #[track_caller]
    pub fn new(v: T) -> Self
    where
        T: Sized,
    {
        Self(v)
    }
}

pub struct Pair<'a, T, U>(&'a T, U);

impl<'a, T, U> Pair<'a, T, U> {
    /// Constructs Pair.
    pub fn new(a: &'a T, b: U) -> Self { Self(a, b) }
}
`))
		repo := makeRepo("big")

		for _, tt := range []struct {
			call, wantLabel string
		}{
			{"big::Thing::make()", "declaration of Thing::make in big 1.0.0"},
			{"big::Boxed::new(1)", "declaration of Boxed::new in big 1.0.0"},
			{"big::Pair::new(&1, 2)", "declaration of Pair::new in big 1.0.0"},
		} {
			got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = "+tt.call+";\n}\n", tt.call, "")
			require.Len(t, got, 1, tt.call)
			assert.Equal(t, tt.wantLabel, got[0].Label)
		}
	})

	negativeCases := []struct {
		name, body, call string
	}{
		{
			name: "cfg on impl",
			body: `pub struct Foo;
#[cfg(feature = "a")]
impl Foo {
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg_attr on impl",
			body: `pub struct Foo;
#[cfg_attr(docsrs, doc(cfg(feature = "a")))]
impl Foo {
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg on fn",
			body: `pub struct Foo;
impl Foo {
    #[cfg(feature = "a")]
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "cfg_attr on fn",
			body: `pub struct Foo;
impl Foo {
    #[cfg_attr(docsrs, doc(cfg(feature = "a")))]
    pub fn f() -> Self { Self }
}
`,
			call: "Foo::f()",
		},
		{
			name: "impl inside pass-through macro",
			body: `macro_rules! cfg_x {
    ($($i:item)*) => { $( #[cfg(feature = "x")] $i )* };
}
pub struct Foo;
cfg_x! {
    impl Foo {
        pub fn f() -> Self { Self }
    }
}
`,
			call: "Foo::f()",
		},
		{
			name: "concrete generic specialization",
			body: `pub struct Foo<T>(T);
impl Foo<u8> {
    pub fn f() -> Self { Self(0) }
}
`,
			call: "Foo::f()",
		},
		{
			name: "partial generic specialization",
			body: `pub struct Foo<T, U>(T, U);
impl<T> Foo<T, u8> {
    pub fn f(t: T) -> Self { Self(t, 0) }
}
`,
			call: "Foo::f(1)",
		},
		{
			name: "repeated generic parameter",
			body: `pub struct Foo<T, U>(T, U);
impl<T> Foo<T, T> {
    pub fn f(a: T, b: T) -> Self { Self(a, b) }
}
`,
			call: "Foo::f(1, 2)",
		},
		{
			name: "omitted default type parameter",
			body: `pub struct Foo<T = u8>(T);
impl Foo {
    pub fn f() -> Self { Self(0) }
}
`,
			call: "Foo::f()",
		},
		{
			name: "impl in inline submodule",
			body: `pub struct Foo;
mod sub {
    use super::Foo;
    impl Foo {
        pub fn f() -> Self { Self }
    }
}
`,
			call: "Foo::f()",
		},
	}

	for i, tc := range negativeCases {
		t.Run(tc.name, func(t *testing.T) {
			home := fakeCargoHome(t)
			bigName := fmt.Sprintf("negbig%d", i)
			writeCrate(t, home, testIndexDir, bigName, "1.0.0", manyMods(bigName, tc.body))
			assert.Empty(t, rsLibraryPieces(t, makeRepo(bigName), "src/main.rs", "fn f() {\n    let _ = "+bigName+"::"+tc.call+";\n}\n", tc.call, ""), "shortcut must not fire over maxRsFiles")

			smallName := fmt.Sprintf("negsmall%d", i)
			writeCrate(t, home, testIndexDir, smallName, "1.0.0", map[string]string{
				"Cargo.toml": "[package]\nname = \"" + smallName + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
				"src/lib.rs": tc.body,
			})
			got := rsLibraryPieces(t, makeRepo(smallName), "src/main.rs", "fn f() {\n    let _ = "+smallName+"::"+tc.call+";\n}\n", tc.call, "")
			require.Len(t, got, 1, "fallback walk must still find the unique impl in a small crate")
		})
	}
}

func TestLibraryPieces_RustPassThroughMacroShadowing(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[macro_use]
mod macros;

pub mod other;
pub mod inner;
pub mod mod_shadow;
pub mod parent;
pub mod anc_mu;
pub mod clean;

pub mod inl {
    macro_rules! cfg_x {
        ($($i:item)*) => {};
    }

    cfg_x! {
        pub fn g() {}
    }

    pub mod nested {
        cfg_x! {
            pub fn h() {}
        }
    }
}

pub mod inl_mu {
    #[macro_use]
    mod lm {
        macro_rules! cfg_x {
            ($($i:item)*) => {};
        }
    }

    cfg_x! {
        pub fn g() {}
    }
}

cfg_x! {
    /// Root-level pass-through item.
    pub fn root_ok() {}
}
`,
		"src/macros/mod.rs": `#[macro_use]
mod cfg;
`,
		"src/macros/cfg.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            $i
        )*
    }
}
`,
		"src/other.rs": `/// Real glob-exported function.
pub fn f() -> u16 { 2 }
`,
		"src/inner.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}

pub use crate::other::*;

cfg_x! {
    pub fn f() -> u8 { 1 }
    pub fn only_in_macro() {}
}
`,
		"src/mod_shadow.rs": `#[macro_use]
mod local_a;

cfg_x! {
    pub fn g() {}
}
`,
		"src/mod_shadow/local_a.rs": `#[macro_use]
mod local_b;
`,
		"src/mod_shadow/local_a/local_b.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}
`,
		"src/parent.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}

pub mod child;
`,
		"src/parent/child.rs": `cfg_x! {
    pub fn g() {}
}
`,
		"src/anc_mu.rs": `#[macro_use]
mod local_m;

pub mod child;
`,
		"src/anc_mu/local_m.rs": `macro_rules! cfg_x {
    ($($i:item)*) => {};
}
`,
		"src/anc_mu/child.rs": `cfg_x! {
    pub fn g() {}
}
`,
		"src/clean.rs": `cfg_x! {
    /// Clean module pass-through item.
    pub fn ok() -> i32 { 42 }
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("local macro shadows root so glob target wins", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::inner::f();\n}\n", "alpha::inner::f", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/other.rs (declaration of f in alpha 1.0.0)",
			"/// Real glob-exported function.",
			"pub fn f() -> u16",
		}, pieceDump(got[0]))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::inner::only_in_macro();\n}\n", "only_in_macro", ""))
	})

	for _, call := range []string{
		"alpha::mod_shadow::g()",
		"alpha::parent::child::g()",
		"alpha::anc_mu::child::g()",
		"alpha::inl::g()",
		"alpha::inl::nested::h()",
		"alpha::inl_mu::g()",
	} {
		t.Run("shadowed "+call, func(t *testing.T) {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""))
		})
	}

	t.Run("root-only and unshadowed module still expand", func(t *testing.T) {
		gotRoot := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::root_ok();\n}\n", "alpha::root_ok", "")
		require.Len(t, gotRoot, 1)
		assert.Equal(t, "alpha@1.0.0/src/lib.rs", gotRoot[0].Path)

		gotClean := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::clean::ok();\n}\n", "alpha::clean::ok", "")
		require.Len(t, gotClean, 1)
		assert.Equal(t, "alpha@1.0.0/src/clean.rs", gotClean[0].Path)
	})
}

func TestLibraryPieces_RustDocsPastComments(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `//! Crate inner doc must not attach.

// Plain comment above docs must not appear.
/// Real docs.
// Alias for old name.
#[inline]
pub fn documented() {}

/// Block-separated docs.
/*
 * Internal note.
 */
#[inline]
pub fn block_sep() {}

/// Blank-separated docs.

pub fn blank_sep() {}

/// Struct docs.
// Plain note on struct.
pub struct S;

impl S {
    /// Method docs.
    // Plain note on method.
    #[inline]
    pub fn make() -> Self { Self }
}

/// Trait docs.
// Plain note on trait.
pub trait Runner {
    fn go(&self);
}

/// Enum docs.
// Plain note on enum.
pub enum Kind {
    A(i32),
}

//! Inner comment between items.
pub fn after_inner() {}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("line comment between docs and attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::documented();\n}\n", "alpha::documented", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of documented in alpha 1.0.0)",
			"/// Real docs.",
			"#[inline]",
			"pub fn documented()",
		}, pieceDump(got[0]))
	})

	t.Run("block comment between docs and attribute", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_sep();\n}\n", "alpha::block_sep", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of block_sep in alpha 1.0.0)",
			"/// Block-separated docs.",
			"#[inline]",
			"pub fn block_sep()",
		}, pieceDump(got[0]))
	})

	t.Run("blank line between docs and item", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::blank_sep();\n}\n", "alpha::blank_sep", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of blank_sep in alpha 1.0.0)",
			"/// Blank-separated docs.",
			"",
			"pub fn blank_sep()",
		}, pieceDump(got[0]))
	})

	t.Run("inherent method keeps docs past plain comment", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::S::make();\n}\n", "alpha::S::make", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of S::make in alpha 1.0.0)",
			"impl S",
			"    /// Method docs.",
			"    #[inline]",
			"    pub fn make() -> Self",
		}, pieceDump(got[0]))
	})

	t.Run("trait method and enum variant keep outer docs past plain comment", func(t *testing.T) {
		gotTrait := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::go(r);\n}\n", "alpha::Runner::go", "")
		require.Len(t, gotTrait, 1)
		assert.Equal(t, "/// Trait docs.", gotTrait[0].Lines[0])
		assert.NotContains(t, strings.Join(gotTrait[0].Lines, "\n"), "Plain note on trait")

		gotEnum := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Kind::A(1);\n}\n", "alpha::Kind::A", "")
		require.Len(t, gotEnum, 1)
		assert.Equal(t, "/// Enum docs.", gotEnum[0].Lines[0])
		assert.NotContains(t, strings.Join(gotEnum[0].Lines, "\n"), "Plain note on enum")
	})

	t.Run("inner doc comment does not attach", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::after_inner();\n}\n", "alpha::after_inner", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"alpha@1.0.0/src/lib.rs (declaration of after_inner in alpha 1.0.0)",
			"pub fn after_inner()",
		}, pieceDump(got[0]))
	})
}

func TestLibraryPieces_RustDocTruncationKeepsAttrs(t *testing.T) {
	docLines := func(indent string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "%s/// Line %d of documentation.\n", indent, i+1)
		}
		return b.String()
	}

	var manyCleanAttrs strings.Builder
	for i := range maxLibraryPieceLines + 2 {
		fmt.Fprintf(&manyCleanAttrs, "#[cfg_attr(feature = \"f%d\", allow(dead_code))]\n", i+1)
	}

	docAttrLines := func(prefix string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "#[doc = \"%s %d.\"]\n", prefix, i+1)
		}
		return b.String()
	}

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.2.3", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.2.3\"\nedition = \"2021\"\n",
		"src/lib.rs": docLines("", 60) +
			"#[deprecated(note = \"use other\")]\n" +
			"#[track_caller]\n" +
			"pub fn old<T>(x: T) -> T\nwhere\n    T: Clone,\n{\n    x\n}\n\n" +
			docLines("", 10) +
			manyCleanAttrs.String() +
			"#[track_caller]\n" +
			"pub fn over_budget() {}\n\n" +
			docLines("", 5) +
			"#[doc = \"Important note.\"]\n" +
			docLines("", 60) +
			"#[track_caller]\n" +
			"pub fn mixed_early() {}\n\n" +
			docLines("", 50) +
			"#[must_use]\n" +
			docLines("", 10) +
			"pub fn mixed_late() {}\n\n" +
			docAttrLines("Doc attr line", 60) +
			"#[inline]\n" +
			"pub fn viadoc() {}\n\n" +
			docLines("", 5) +
			docAttrLines("Mid attr", 5) +
			docLines("", 40) +
			docAttrLines("Tail attr", 10) +
			"#[inline]\n" +
			"pub fn mixed_doc_attrs() {}\n\n" +
			docLines("", maxLibraryPieceLines-4) +
			"#[doc = \"multi 1\nmulti 2\nmulti 3\nmulti 4\nmulti 5\"]\n" +
			docLines("", 2) +
			"#[inline]\n" +
			"pub fn multiline_doc() {}\n\n" +
			docLines("", 3) +
			"#[doc = \"fit 1\nfit 2\nfit 3\nfit 4\"]\n" +
			docLines("", 50) +
			"#[inline]\n" +
			"pub fn multiline_fits() {}\n\n" +
			docLines("", 60) +
			"#[cfg_attr(docsrs, doc(alias = \"x\"))]\n" +
			"#[cfg_attr(docsrs, doc = \"extra\")]\n" +
			"#[track_caller]\n" +
			"pub fn cfg_doc_only() {}\n\n" +
			docLines("", 60) +
			"#[cfg_attr(feature = \"f\", doc = \"x\", inline)]\n" +
			"pub fn cfg_mixed() {}\n\n" +
			docLines("", 30) +
			"#[cfg_attr(feature = \"f\", derive(Debug))]\n" +
			"pub struct CfgDerive {\n" +
			"    pub x: i32,\n" +
			"}\n\n" +
			"pub struct S;\n\n" +
			"impl S {\n" +
			docLines("    ", 60) +
			"    #[deprecated(note = \"use new_method\")]\n" +
			"    #[track_caller]\n" +
			"    pub fn old_method(&self) {}\n" +
			"}\n\n" +
			docLines("", 30) +
			"#[deprecated(note = \"use FastRunner\")]\n" +
			"#[must_use]\n" +
			"pub trait Runner {\n" +
			"    fn go(&self);\n" +
			"}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.2.3\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.2.3\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("long docs keep outer attributes and full where-clause signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::old(1);\n}\n", "alpha::old", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		tail := got[0].Lines[len(got[0].Lines)-5:]
		assert.Equal(t, []string{
			`#[deprecated(note = "use other")]`,
			"#[track_caller]",
			"pub fn old<T>(x: T) -> T",
			"where",
			"    T: Clone,",
		}, tail)
	})

	t.Run("attributes over budget are cut to maxLibraryPieceLines after signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::over_budget();\n}\n", "alpha::over_budget", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "/// Line")
		assert.Equal(t, `#[cfg_attr(feature = "f1", allow(dead_code))]`, got[0].Lines[0])
		assert.Equal(t, "pub fn over_budget()", got[0].Lines[len(got[0].Lines)-1])
	})

	t.Run("attributes mixed early between doc lines are preserved", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_early();\n}\n", "alpha::mixed_early", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, `#[doc = "Important note."]`, got[0].Lines[5])
		assert.Equal(t, []string{
			"#[track_caller]",
			"pub fn mixed_early()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("attributes mixed late past budget are preserved", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_late();\n}\n", "alpha::mixed_late", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, []string{
			"#[must_use]",
			"pub fn mixed_late()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("60 doc attr lines are cut to budget keeping #[inline] and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::viadoc();\n}\n", "alpha::viadoc", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, `#[doc = "Doc attr line 1."]`, got[0].Lines[0])
		assert.Equal(t, []string{
			fmt.Sprintf(`#[doc = "Doc attr line %d."]`, maxLibraryPieceLines-2),
			"#[inline]",
			"pub fn viadoc()",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("mixed /// and #[doc] cut from the end of the doc block", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::mixed_doc_attrs();\n}\n", "alpha::mixed_doc_attrs", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, `#[doc = "Mid attr 1."]`, got[0].Lines[5])
		assert.Equal(t, `#[doc = "Mid attr 5."]`, got[0].Lines[9])
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "Tail attr")
		assert.Equal(t, []string{
			fmt.Sprintf("/// Line %d of documentation.", maxLibraryPieceLines-12),
			"#[inline]",
			"pub fn mixed_doc_attrs()",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("multi-line #[doc] is never cut mid-attribute", func(t *testing.T) {
		gotStraddle := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::multiline_doc();\n}\n", "alpha::multiline_doc", "")
		require.Len(t, gotStraddle, 1)
		joinedStraddle := strings.Join(gotStraddle[0].Lines, "\n")
		assert.NotContains(t, joinedStraddle, "multi ")
		assert.Len(t, gotStraddle[0].Lines, maxLibraryPieceLines-2)
		assert.Equal(t, []string{
			fmt.Sprintf("/// Line %d of documentation.", maxLibraryPieceLines-4),
			"#[inline]",
			"pub fn multiline_doc()",
		}, gotStraddle[0].Lines[len(gotStraddle[0].Lines)-3:])

		gotFits := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::multiline_fits();\n}\n", "alpha::multiline_fits", "")
		require.Len(t, gotFits, 1)
		assert.Len(t, gotFits[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, []string{
			`#[doc = "fit 1`,
			"fit 2",
			"fit 3",
			`fit 4"]`,
		}, gotFits[0].Lines[3:7])
		assert.Equal(t, []string{
			"#[inline]",
			"pub fn multiline_fits()",
		}, gotFits[0].Lines[len(gotFits[0].Lines)-2:])
	})

	t.Run("doc-only cfg_attr counts as a doc line", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::cfg_doc_only();\n}\n", "alpha::cfg_doc_only", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		joined := strings.Join(got[0].Lines, "\n")
		assert.NotContains(t, joined, "alias = \"x\"")
		assert.NotContains(t, joined, "extra")
		assert.Equal(t, []string{
			"#[track_caller]",
			"pub fn cfg_doc_only()",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("non-doc and mixed cfg_attr are kept as attributes", func(t *testing.T) {
		gotStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::CfgDerive { x: 1 };\n}\n", "alpha::CfgDerive", "")
		require.Len(t, gotStruct, 1)
		assert.Len(t, gotStruct[0].Lines, maxLibraryTypeLines)
		assert.Contains(t, gotStruct[0].Lines, `#[cfg_attr(feature = "f", derive(Debug))]`)

		gotMixed := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::cfg_mixed();\n}\n", "alpha::cfg_mixed", "")
		require.Len(t, gotMixed, 1)
		assert.Len(t, gotMixed[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, []string{
			`#[cfg_attr(feature = "f", doc = "x", inline)]`,
			"pub fn cfg_mixed()",
		}, gotMixed[0].Lines[len(gotMixed[0].Lines)-2:])
	})

	t.Run("inherent method keeps attributes and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(s: &alpha::S) {\n    alpha::S::old_method(s);\n}\n", "old_method", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "impl S", got[0].Lines[0])
		assert.Equal(t, "    /// Line 1 of documentation.", got[0].Lines[1])
		assert.Equal(t, []string{
			`    #[deprecated(note = "use new_method")]`,
			"    #[track_caller]",
			"    pub fn old_method(&self)",
		}, got[0].Lines[len(got[0].Lines)-3:])
	})

	t.Run("trait method keeps outer attributes", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(r: &dyn alpha::Runner) {\n    alpha::Runner::go(r);\n}\n", "alpha::Runner::go", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryTypeLines)
		assert.Equal(t, "/// Line 1 of documentation.", got[0].Lines[0])
		assert.Equal(t, []string{
			`#[deprecated(note = "use FastRunner")]`,
			"#[must_use]",
			"pub trait Runner {",
			"    fn go(&self);",
			"}",
		}, got[0].Lines[len(got[0].Lines)-5:])
	})

	t.Run("re-pinned crate still strips docs and attributes", func(t *testing.T) {
		verLine := lineOf(t, repo["Cargo.lock"], `version = "1.2.3"`)
		lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"1.2.2\"\n+version = \"1.2.3\"\n", verLine, verLine)
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::old(1);\n}\n", "alpha::old", lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of old in alpha 1.2.3; doc comment left out: this change adds or re-pins the crate", got[0].Label)
		assert.Equal(t, []string{
			"pub fn old<T>(x: T) -> T",
			"where",
			"    T: Clone,",
		}, got[0].Lines)
	})
}

func TestLibraryPieces_RustPathMountParentAndCycles(t *testing.T) {
	baseRepo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("path mount of lib.rs from submodule returns promptly with nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod a;
pub struct Thing;
`,
			"src/a.rs": `#[path = "lib.rs"]
pub mod loop_root;
pub fn ok() {}
`,
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    alpha::a::loop_root::a::ok();\n}\n", "loop_root", ""))
		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    let _ = alpha::Thing::missing();\n}\n", "Thing::missing", ""))
	})

	t.Run("path mount of parent file returns promptly with nothing", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod a;\n",
			"src/a.rs": `pub mod b;
pub fn top() {}
`,
			"src/a/b.rs": `#[path = "../a.rs"]
pub mod back;
`,
		})

		assert.Empty(t, rsLibraryPieces(t, baseRepo, "src/main.rs", "fn run() {\n    alpha::a::b::back::top();\n}\n", "back::top", ""))
	})

	t.Run("same file mounted at two paths resolves super to its own parent", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": "pub mod a;\npub mod b;\n",
			"src/a.rs": `pub fn helper() -> u8 { 1 }
#[path = "shared.rs"]
pub mod s;
`,
			"src/b.rs": `pub fn helper() -> u16 { 2 }
#[path = "shared.rs"]
pub mod s;
`,
			"src/shared.rs": "pub use super::helper;\n",
		})

		for _, code := range []string{
			"fn run() {\n    let _ = alpha::a::s::helper();\n    let _ = alpha::b::s::helper();\n}\n",
			"fn run() {\n    let _ = alpha::b::s::helper();\n    let _ = alpha::a::s::helper();\n}\n",
		} {
			repo := fakeRepo{}
			maps.Copy(repo, baseRepo)
			repo["src/main.rs"] = code
			got := LibraryPieces(t.Context(), addDiff(repo, "src/main.rs", 2, 3), repo)
			require.Len(t, got, 2, code)
			byPath := map[string]string{}
			for _, p := range got {
				byPath[p.Path] = strings.Join(p.Lines, "\n")
			}
			assert.Contains(t, byPath["alpha@1.0.0/src/a.rs"], "-> u8")
			assert.Contains(t, byPath["alpha@1.0.0/src/b.rs"], "-> u16")
		}
	})
}

func TestLibraryPieces_RustTwoProjectsSharedCrate(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "wrap", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"wrap\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nleaf = \">=1, <3\"\n",
		"src/lib.rs": "pub use leaf::val;\n",
	})
	writeCrate(t, home, testIndexDir, "leaf", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"leaf\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn val() -> u8 { 1 }\n",
	})
	writeCrate(t, home, testIndexDir, "leaf", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"leaf\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub fn val() -> u16 { 2 }\n",
	})

	repo := fakeRepo{
		"proj_a/Cargo.toml":  "[package]\nname = \"app-a\"\nedition = \"2021\"\n\n[dependencies]\nwrap = \"1.0.0\"\n",
		"proj_a/Cargo.lock":  "version = 3\n\n[[package]]\nname = \"app-a\"\nversion = \"0.1.0\"\ndependencies = [\"wrap\"]\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"leaf 1.0.0\"]\n\n[[package]]\nname = \"leaf\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		"proj_a/src/main.rs": "fn run() {\n    let _ = wrap::val();\n}\n",
		"proj_b/Cargo.toml":  "[package]\nname = \"app-b\"\nedition = \"2021\"\n\n[dependencies]\nwrap = \"1.0.0\"\n",
		"proj_b/Cargo.lock":  "version = 3\n\n[[package]]\nname = \"app-b\"\nversion = \"0.1.0\"\ndependencies = [\"wrap\"]\n\n[[package]]\nname = \"wrap\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\ndependencies = [\"leaf 2.0.0\"]\n\n[[package]]\nname = \"leaf\"\nversion = \"2.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		"proj_b/src/main.rs": "fn run() {\n    let _ = wrap::val();\n}\n",
	}

	diffAB := addDiff(repo, "proj_a/src/main.rs", 2, 2) + "\n" + addDiff(repo, "proj_b/src/main.rs", 2, 2)
	diffBA := addDiff(repo, "proj_b/src/main.rs", 2, 2) + "\n" + addDiff(repo, "proj_a/src/main.rs", 2, 2)

	for _, tc := range []struct {
		name, diff string
	}{
		{"proj_a then proj_b", diffAB},
		{"proj_b then proj_a", diffBA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := LibraryPieces(t.Context(), tc.diff, repo)
			require.Len(t, got, 2)
			byPath := map[string]string{}
			for _, p := range got {
				byPath[p.Path] = strings.Join(p.Lines, "\n")
			}
			assert.Contains(t, byPath["leaf@1.0.0/src/lib.rs"], "-> u8")
			assert.Contains(t, byPath["leaf@2.0.0/src/lib.rs"], "-> u16")
		})
	}
}

func TestLibraryPieces_RustRegistryDirLayouts(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, "github.com-1ecc6299db9ec823", "gitcrate", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"gitcrate\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From git index cache.\npub fn git_fn() {}\n",
	})
	writeCrate(t, home, "github.com-25cdd57fae9f0462", "gitcrate2", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"gitcrate2\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From newer git index cache.\npub fn git2_fn() {}\n",
	})
	writeCrate(t, home, testIndexDir, "sparsecrate", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"sparsecrate\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From sparse index cache.\npub fn sparse_fn() {}\n",
	})
	writeCrate(t, home, "github.com-deadbeefcafebabe", "othergh", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"othergh\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From unrelated github registry.\npub fn gh_fn() {}\n",
	})

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\ngitcrate = \"1.0.0\"\ngitcrate2 = \"1.0.0\"\nsparsecrate = \"1.0.0\"\nothergh = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["gitcrate", "gitcrate2", "sparsecrate", "othergh"]

[[package]]
name = "gitcrate"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "gitcrate2"
version = "1.0.0"
source = "` + testCratesIO + `"

[[package]]
name = "sparsecrate"
version = "1.0.0"
source = "` + testSparseIO + `"

[[package]]
name = "othergh"
version = "1.0.0"
source = "` + testCratesIO + `"
`,
	}

	gotGit := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    gitcrate::git_fn();\n}\n", "gitcrate::git_fn", "")
	require.Len(t, gotGit, 1)
	assert.Equal(t, "gitcrate@1.0.0/src/lib.rs", gotGit[0].Path)

	gotGit2 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    gitcrate2::git2_fn();\n}\n", "gitcrate2::git2_fn", "")
	require.Len(t, gotGit2, 1)
	assert.Equal(t, "gitcrate2@1.0.0/src/lib.rs", gotGit2[0].Path)

	gotSparse := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    sparsecrate::sparse_fn();\n}\n", "sparsecrate::sparse_fn", "")
	require.Len(t, gotSparse, 1)
	assert.Equal(t, "sparsecrate@1.0.0/src/lib.rs", gotSparse[0].Path)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    othergh::gh_fn();\n}\n", "othergh::gh_fn", ""))
}

func TestLibraryPieces_RustUnaliasedCrateReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nbeta = \"2.0.0\"\n",
		"src/lib.rs": "pub use beta;\npub use beta as b;\n",
	})
	writeCrate(t, home, testIndexDir, "beta", "2.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"beta\"\nversion = \"2.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "/// From beta.\npub fn beta_fn() {}\n",
	})

	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": `version = 3

[[package]]
name = "app"
version = "0.1.0"
dependencies = ["alpha"]

[[package]]
name = "alpha"
version = "1.0.0"
source = "` + testCratesIO + `"
dependencies = ["beta"]

[[package]]
name = "beta"
version = "2.0.0"
source = "` + testCratesIO + `"
`,
	}

	gotUnaliased := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::beta::beta_fn();\n}\n", "alpha::beta::beta_fn", "")
	require.Len(t, gotUnaliased, 1)
	assert.Equal(t, "beta@2.0.0/src/lib.rs", gotUnaliased[0].Path)

	gotAliased := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::b::beta_fn();\n}\n", "alpha::b::beta_fn", "")
	require.Len(t, gotAliased, 1)
	assert.Equal(t, "beta@2.0.0/src/lib.rs", gotAliased[0].Path)
}

func TestLibraryPieces_RustInlineModPathUnknown(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "platform"]
pub mod inl_dir {
    pub mod child;
    #[path = "child.rs"]
    pub mod explicit_child;
    pub fn direct() {}
    pub mod nested {
        pub fn nested_direct() {}
        pub mod deep_child;
    }
}

#[path = "rel/placed.rs"]
pub mod inl_file {
    pub fn f() {}
}
`,
		"src/platform/child.rs":             "pub fn child_fn() {}\n",
		"src/platform/nested/deep_child.rs": "pub fn deep_fn() {}\n",
		"src/rel/child.rs":                  "pub fn child_fn() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	for _, call := range []string{
		"alpha::inl_dir::direct()",
		"alpha::inl_file::f()",
		"alpha::inl_dir::nested::nested_direct()",
	} {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, "")
		require.Len(t, got, 1, call)
	}

	for _, call := range []string{
		"alpha::inl_dir::child::child_fn()",
		"alpha::inl_dir::explicit_child::child_fn()",
		"alpha::inl_dir::nested::deep_child::deep_fn()",
	} {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
	}
}

func TestLibraryPieces_RustPassThroughMacroAllowedAttrs(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `macro_rules! ok_attrs {
    ($($i:item)*) => {
        $(
            #[cfg(feature = "x")]
            #[doc = "added doc"]
            #[doc(alias = "ok")]
            #[cfg_attr(docsrs, doc(cfg(feature = "x")))]
            $i
        )*
    }
}

macro_rules! adds_path {
    ($($i:item)*) => {
        $(
            #[path = "actual.rs"]
            $i
        )*
    }
}

macro_rules! adds_macro_use {
    ($($i:item)*) => {
        $(
            #[macro_use]
            $i
        )*
    }
}

macro_rules! adds_cfg_path {
    ($($i:item)*) => {
        $(
            #[cfg_attr(unix, path = "actual.rs")]
            $i
        )*
    }
}

macro_rules! adds_inline {
    ($($i:item)*) => {
        $(
            #[inline]
            $i
        )*
    }
}

ok_attrs! {
    /// Allowed macro item.
    pub fn allowed_fn() {}
}

adds_path! { pub mod api; }
adds_macro_use! { pub mod mu; }
adds_cfg_path! { pub mod cfg_api; }
adds_inline! { pub fn inlined_fn() {} }
`,
		"src/api.rs":    "pub fn f() {}\n",
		"src/actual.rs": "pub fn f() {}\n",
		"src/mu.rs":     "pub fn f() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::allowed_fn();\n}\n", "alpha::allowed_fn", "")
	require.Len(t, got, 1)
	assert.Equal(t, "declaration of allowed_fn in alpha 1.0.0", got[0].Label)

	for _, call := range []string{
		"alpha::api::f()",
		"alpha::mu::f()",
		"alpha::cfg_api::f()",
		"alpha::inlined_fn()",
	} {
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
	}
}

func TestLibraryPieces_RustTypeShortcutRejectsBounds(t *testing.T) {
	manyMods := func(prefix, body string) map[string]string {
		var lib strings.Builder
		lib.WriteString(body)
		files := map[string]string{
			"Cargo.toml": "[package]\nname = \"" + prefix + "\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		}
		for i := range maxRsFiles + 5 {
			name := fmt.Sprintf("m%03d", i)
			fmt.Fprintf(&lib, "pub mod %s;\n", name)
			files["src/"+name+".rs"] = ""
		}
		files["src/lib.rs"] = lib.String()
		return files
	}
	makeRepo := func(name string) fakeRepo {
		return fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\n" + name + " = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"" + name + "\"]\n\n[[package]]\nname = \"" + name + "\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
	}

	t.Run("bounded impl plus specialized impl in another module is ambiguous", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod other;
pub trait Marker {}
pub struct Special;
pub struct W<T>(T);

impl<T: Marker> W<T> {
    pub fn m() -> u8 { 1 }
}
`,
			"src/other.rs": `impl crate::W<crate::Special> {
    pub fn m() -> u16 { 2 }
}
`,
		})
		assert.Empty(t, rsLibraryPieces(t, makeRepo("alpha"), "src/main.rs", "fn run() {\n    let _ = alpha::W::<alpha::Special>::m();\n}\n", "::m()", ""))
	})

	t.Run("inline bound, where clause, and lifetime bound skip shortcut over maxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "bigb", "1.0.0", manyMods("bigb", `pub trait Marker {}
pub struct W<T>(T);
impl<T: Marker> W<T> {
    pub fn m1() {}
}
impl<T> W<T> where T: Marker {
    pub fn m2() {}
}
pub struct Ref<'a, 'b>(&'a (), &'b ());
impl<'a, 'b: 'a> Ref<'a, 'b> {
    pub fn m3() {}
}
pub struct Boxed<T: ?Sized>(T);
impl<T: ?Sized> Boxed<T> {
    pub fn ok() {}
}
`))
		repo := makeRepo("bigb")
		for _, call := range []string{
			"bigb::W::m1()",
			"bigb::W::m2()",
			"bigb::Ref::m3()",
		} {
			assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    "+call+";\n}\n", call, ""), call)
		}
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigb::Boxed::ok();\n}\n", "Boxed::ok", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Boxed::ok in bigb 1.0.0", got[0].Label)
	})

	t.Run("small crate with only bounded impl still resolves via walk", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "smallb", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"smallb\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub trait Marker {}
pub struct W<T>(T);
impl<T: Marker> W<T> {
    pub fn m() {}
}
`,
		})
		got := rsLibraryPieces(t, makeRepo("smallb"), "src/main.rs", "fn run() {\n    smallb::W::m();\n}\n", "W::m", "")
		require.Len(t, got, 1)
	})

	t.Run("implicit Sized impl on ?Sized type plus impl W<str> is ambiguous", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": `pub mod other;
pub struct W<T: ?Sized>(T);

impl<T> W<T> {
    pub fn m() -> u8 { 1 }
}
`,
			"src/other.rs": `impl crate::W<str> {
    pub fn m() -> u16 { 2 }
}
`,
		})
		assert.Empty(t, rsLibraryPieces(t, makeRepo("alpha"), "src/main.rs", "fn run() {\n    let _ = alpha::W::<str>::m();\n}\n", "::m()", ""))
	})

	t.Run("implicit Sized mismatch and target where clause skip shortcut over maxRsFiles", func(t *testing.T) {
		home := fakeCargoHome(t)
		writeCrate(t, home, testIndexDir, "bigs", "1.0.0", manyMods("bigs", `pub struct W<T: ?Sized>(T);
impl<T> W<T> {
    pub fn m1() {}
}
pub struct W2<T>(T) where T: ?Sized;
impl<T: ?Sized> W2<T> {
    pub fn m2() {}
}
pub struct Boxed<T: ?Sized>(T);
impl<T: ?Sized> Boxed<T> {
    pub fn ok() {}
}
`))
		repo := makeRepo("bigs")
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::W::m1();\n}\n", "W::m1", ""))
		assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::W2::m2();\n}\n", "W2::m2", ""))
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    bigs::Boxed::ok();\n}\n", "Boxed::ok", "")
		require.Len(t, got, 1)
		assert.Equal(t, "declaration of Boxed::ok in bigs 1.0.0", got[0].Label)
	})
}

func TestLibraryPieces_RustMethodShowsImplHeader(t *testing.T) {
	var longDocs strings.Builder
	for i := range 60 {
		fmt.Fprintf(&longDocs, "    /// Doc line %d.\n", i+1)
	}
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub struct Wrapper<T>(T);\n\n" +
			"impl<T: /* note */ Clone> Wrapper<T>\nwhere\n    T: Send,\n{\n" +
			"    /// Creates a wrapper.\n" +
			"    pub fn new(v: T) -> Self { Self(v) }\n\n" +
			"    /// Second method in same impl.\n" +
			"    pub fn other() {}\n\n" +
			longDocs.String() +
			"    #[inline]\n" +
			"    pub fn long_method(&self) {}\n" +
			"}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("method shows impl header and where clause", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Wrapper::new(1);\n}\n", "Wrapper::new", "")
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"impl<T: /* note */ Clone> Wrapper<T>",
			"where",
			"    T: Send,",
			"    /// Creates a wrapper.",
			"    pub fn new(v: T) -> Self",
		}, got[0].Lines)
	})

	t.Run("re-pinned crate strips inline comment in impl header", func(t *testing.T) {
		verLine := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
		lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", verLine, verLine)
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Wrapper::new(1);\n}\n", "Wrapper::new", lockDiff)
		require.Len(t, got, 1)
		assert.Equal(t, []string{
			"impl<T:  Clone> Wrapper<T>",
			"where",
			"    T: Send,",
			"    pub fn new(v: T) -> Self",
		}, got[0].Lines)
	})

	t.Run("impl header counts toward line budget when truncating docs", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run(w: &alpha::Wrapper<i32>) {\n    alpha::Wrapper::long_method(w);\n}\n", "long_method", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "impl<T: /* note */ Clone> Wrapper<T>", got[0].Lines[0])
		assert.Equal(t, "    T: Send,", got[0].Lines[2])
		assert.Equal(t, []string{
			"    #[inline]",
			"    pub fn long_method(&self)",
		}, got[0].Lines[len(got[0].Lines)-2:])
	})

	t.Run("two methods in the same impl block both appear", func(t *testing.T) {
		r := fakeRepo{}
		maps.Copy(r, repo)
		r["src/main.rs"] = "fn run() {\n    let _ = alpha::Wrapper::new(1);\n    alpha::Wrapper::other();\n}\n"
		got := LibraryPieces(t.Context(), addDiff(r, "src/main.rs", 2, 3), r)
		require.Len(t, got, 2)
	})

	t.Run("re-pinned method with long impl header keeps method signature", func(t *testing.T) {
		var hdr strings.Builder
		hdr.WriteString("pub struct LongW<T>(T);\n")
		hdr.WriteString("impl<T> LongW<T>\nwhere\n")
		for i := range maxLibraryPieceLines {
			fmt.Fprintf(&hdr, "    T: Clone /* bound %d */,\n", i)
		}
		hdr.WriteString("{\n    pub fn long_header_method(x: i32) -> i32 { x }\n}\n")
		h := fakeCargoHome(t)
		writeCrate(t, h, testIndexDir, "longhdr", "1.0.0", map[string]string{
			"Cargo.toml": "[package]\nname = \"longhdr\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			"src/lib.rs": hdr.String(),
		})
		r := fakeRepo{
			"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nlonghdr = \"1.0.0\"\n",
			"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"longhdr\"]\n\n[[package]]\nname = \"longhdr\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
		}
		vl := lineOf(t, r["Cargo.lock"], `version = "1.0.0"`)
		diff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)
		got := rsLibraryPieces(t, r, "src/main.rs", "fn run() {\n    let _ = longhdr::LongW::long_header_method(1);\n}\n", "long_header_method", diff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub fn long_header_method(x: i32) -> i32")
	})
}

func TestLibraryPieces_RustStrippedCommentTokenBoundary(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub/* note */fn joined() {}
pub/* a *//* b */const fn twice() -> i32 { 1 }
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	verLine := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", verLine, verLine)

	gotJoined := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::joined();\n}\n", "alpha::joined", lockDiff)
	require.Len(t, gotJoined, 1)
	assert.Equal(t, []string{"pub fn joined()"}, gotJoined[0].Lines)

	gotTwice := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::twice();\n}\n", "alpha::twice", lockDiff)
	require.Len(t, gotTwice, 1)
	assert.Equal(t, []string{"pub const fn twice() -> i32"}, gotTwice[0].Lines)
}

func TestLibraryPieces_RustEnumGlobReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `mod inner;

/// Re-exported event enum.
pub enum Event {
    Started(u32),
    Stopped { code: i32 },
}

pub use Event::*;
pub use inner::Hidden::*;

pub enum E1 { Clash(u8) }
pub enum E2 { Clash(u8) }
pub use E1::*;
pub use E2::*;
`,
		"src/inner.rs": `/// Hidden enum re-exported by glob.
pub enum Hidden {
    Go(u8),
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotStarted := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Started(1);\n}\n", "alpha::Started", "")
	require.Len(t, gotStarted, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStarted[0].Label)
	assert.Contains(t, gotStarted[0].Lines, "pub enum Event {")

	gotStopped := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Stopped { code: 0 };\n}\n", "alpha::Stopped", "")
	require.Len(t, gotStopped, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStopped[0].Label)

	gotHidden := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Go(1);\n}\n", "alpha::Go", "")
	require.Len(t, gotHidden, 1)
	assert.Equal(t, "declaration of Hidden in alpha 1.0.0", gotHidden[0].Label)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Clash(1);\n}\n", "alpha::Clash", ""))
}

func TestLibraryPieces_RustBlockDocTruncationAtomic(t *testing.T) {
	docLines := func(n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "/// Line %d.\n", i+1)
		}
		return b.String()
	}

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": docLines(maxLibraryPieceLines-4) +
			"/**\n * block 1\n * block 2\n * block 3\n */\n" +
			"#[inline]\n" +
			"pub fn block_cut() {}\n\n" +
			"/// Lead.\n" +
			"/**\n * fit 1\n * fit 2\n */\n" +
			docLines(50) +
			"#[inline]\n" +
			"pub fn block_fits() {}\n\n" +
			docLines(maxLibraryPieceLines-4) +
			"/**\n * para 1\n\n * para 2\n */\n" +
			"#[inline]\n" +
			"pub fn block_blank() {}\n\n" +
			docLines(maxLibraryPieceLines-4) +
			"#[doc = \"para 1\n\npara 2\"]\n" +
			"#[inline]\n" +
			"pub fn attr_blank() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotCut := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_cut();\n}\n", "alpha::block_cut", "")
	require.Len(t, gotCut, 1)
	assert.Len(t, gotCut[0].Lines, maxLibraryPieceLines-2)
	assert.NotContains(t, strings.Join(gotCut[0].Lines, "\n"), "/**")
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", maxLibraryPieceLines-4),
		"#[inline]",
		"pub fn block_cut()",
	}, gotCut[0].Lines[len(gotCut[0].Lines)-3:])

	gotFits := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_fits();\n}\n", "alpha::block_fits", "")
	require.Len(t, gotFits, 1)
	assert.Len(t, gotFits[0].Lines, maxLibraryPieceLines)
	assert.Equal(t, []string{
		"/// Lead.",
		"/**",
		" * fit 1",
		" * fit 2",
		" */",
	}, gotFits[0].Lines[:5])

	gotBlank := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::block_blank();\n}\n", "alpha::block_blank", "")
	require.Len(t, gotBlank, 1)
	assert.NotContains(t, strings.Join(gotBlank[0].Lines, "\n"), "/**")
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", maxLibraryPieceLines-4),
		"#[inline]",
		"pub fn block_blank()",
	}, gotBlank[0].Lines[len(gotBlank[0].Lines)-3:])

	gotAttrBlank := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::attr_blank();\n}\n", "alpha::attr_blank", "")
	require.Len(t, gotAttrBlank, 1)
	assert.NotContains(t, strings.Join(gotAttrBlank[0].Lines, "\n"), `#[doc = "`)
	assert.Equal(t, []string{
		fmt.Sprintf("/// Line %d.", maxLibraryPieceLines-4),
		"#[inline]",
		"pub fn attr_blank()",
	}, gotAttrBlank[0].Lines[len(gotAttrBlank[0].Lines)-3:])
}

func TestLibraryPieces_RustRepinnedTrailingWhitespaceComment(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": "pub struct Foo;\n\n" +
			"impl Foo // untrusted impl   \n{\n    pub fn m() {}\n}\n\n" +
			"pub fn f() // untrusted fn   \n{\n}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	vl := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	diff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)

	gotMethod := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Foo::m();\n}\n", "Foo::m", diff)
	require.Len(t, gotMethod, 1)
	joinedMethod := strings.Join(gotMethod[0].Lines, "\n")
	assert.NotContains(t, joinedMethod, "untrusted")
	assert.NotContains(t, joinedMethod, "//")
	assert.Contains(t, joinedMethod, "impl Foo")
	assert.Contains(t, joinedMethod, "pub fn m()")

	gotFn := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::f();\n}\n", "alpha::f", diff)
	require.Len(t, gotFn, 1)
	joinedFn := strings.Join(gotFn[0].Lines, "\n")
	assert.NotContains(t, joinedFn, "untrusted")
	assert.NotContains(t, joinedFn, "//")
	assert.Contains(t, joinedFn, "pub fn f()")
}

func TestLibraryPieces_RustSiblingPathMountsDistinct(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "shared.rs"]
pub mod a;
#[path = "shared.rs"]
pub mod b;

pub use a::*;
pub use b::*;
`,
		"src/shared.rs": "pub struct Shared;\npub fn f() {}\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::f();\n}\n", "alpha::f", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Shared {};\n}\n", "alpha::Shared", ""))

	gotDirect := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::a::f();\n}\n", "alpha::a::f", "")
	require.Len(t, gotDirect, 1)
	assert.Equal(t, "alpha@1.0.0/src/shared.rs", gotDirect[0].Path)
}

func TestLibraryPieces_RustExplicitPathChildDir(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `#[path = "alternate.rs"]
pub mod api;
#[path = "sub/alt2.rs"]
pub mod api2;
`,
		"src/alternate.rs":       "pub mod child;\n",
		"src/child.rs":           "pub fn from_dir() -> u8 { 1 }\n",
		"src/alternate/child.rs": "pub fn from_dir() -> u16 { 2 }\n",
		"src/sub/alt2.rs":        "pub mod child;\n",
		"src/sub/child.rs":       "pub fn from_sub() -> u32 { 3 }\n",
		"src/sub/alt2/child.rs":  "pub fn from_sub() -> u64 { 4 }\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got1 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::api::child::from_dir();\n}\n", "from_dir", "")
	require.Len(t, got1, 1)
	assert.Equal(t, "alpha@1.0.0/src/child.rs", got1[0].Path)
	assert.Contains(t, strings.Join(got1[0].Lines, "\n"), "-> u8")

	got2 := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::api2::child::from_sub();\n}\n", "from_sub", "")
	require.Len(t, got2, 1)
	assert.Equal(t, "alpha@1.0.0/src/sub/child.rs", got2[0].Path)
	assert.Contains(t, strings.Join(got2[0].Lines, "\n"), "-> u32")
}

func TestLibraryPieces_RustMountDAGBudget(t *testing.T) {
	home := fakeCargoHome(t)
	files := map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub struct Target;
#[cfg(unix)]
impl Target {
    pub fn m() {}
}
#[path = "f0.rs"]
mod a;
#[path = "f0.rs"]
mod b;
`,
		"src/f11.rs": "",
	}
	for i := range 11 {
		next := fmt.Sprintf("f%d.rs", i+1)
		files[fmt.Sprintf("src/f%d.rs", i)] = fmt.Sprintf("#[path = \"%s\"]\nmod a;\n#[path = \"%s\"]\nmod b;\n", next, next)
	}
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", files)
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Target::m();\n}\n", "Target::m", ""))
}

func TestLibraryPieces_RustNamespaceShadowing(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod other;

pub enum Event {
    Stopped { code: i32 },
    Data(u8),
    Done,
}
pub use Event::*;
pub fn Stopped() {}

pub fn OnlyFn() {}

pub use other::*;
pub fn Item() {}

pub enum E1 {
    Dup { a: i32 },
}
pub enum E2 {
    Dup { b: i32 },
}
pub use E1::*;
pub use E2::*;
pub fn Dup() {}

pub mod fns {
    pub fn Reexp() {}
}
pub use fns::Reexp;
pub enum Event2 {
    Reexp { v: i32 },
}
pub use Event2::*;

pub mod funcs {
    pub fn api() {}
    pub fn Unk() {}
}
pub mod modules {
    pub mod api {
        pub fn run() {}
    }
}
pub use funcs::api;
pub use modules::*;

pub mod gval {
    pub fn Clash() {}
}
pub mod gboth {
    pub struct Clash(pub u8);
}
pub use gval::*;
pub use gboth::*;

pub mod gtype {
    pub struct TClash { pub x: u8 }
}
pub mod gboth2 {
    pub struct TClash(pub u8);
}
pub use gtype::*;
pub use gboth2::*;

pub use missing::Unk;
pub use funcs::*;
`,
		"src/other.rs": "pub struct Item { pub x: i32 }\n",
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	gotStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Stopped { code: 0 };\n}\n", "alpha::Stopped", "")
	require.Len(t, gotStruct, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotStruct[0].Label)

	gotCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Stopped();\n}\n", "alpha::Stopped", "")
	require.Len(t, gotCall, 1)
	assert.Equal(t, "declaration of Stopped in alpha 1.0.0", gotCall[0].Label)
	assert.Contains(t, strings.Join(gotCall[0].Lines, "\n"), "pub fn Stopped()")

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::OnlyFn { x: 1 };\n}\n", "alpha::OnlyFn", ""))

	gotItem := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Item { x: 1 };\n}\n", "alpha::Item", "")
	require.Len(t, gotItem, 1)
	assert.Equal(t, "declaration of Item in alpha 1.0.0", gotItem[0].Label)
	assert.Contains(t, strings.Join(gotItem[0].Lines, "\n"), "pub struct Item")

	gotItemCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Item();\n}\n", "alpha::Item", "")
	require.Len(t, gotItemCall, 1)
	assert.Equal(t, "declaration of Item in alpha 1.0.0", gotItemCall[0].Label)
	assert.Contains(t, strings.Join(gotItemCall[0].Lines, "\n"), "pub fn Item()")

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Dup { a: 1 };\n}\n", "alpha::Dup", ""))

	gotReexpStruct := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Reexp { v: 1 };\n}\n", "alpha::Reexp", "")
	require.Len(t, gotReexpStruct, 1)
	assert.Equal(t, "declaration of Event2 in alpha 1.0.0", gotReexpStruct[0].Label)

	gotReexpCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Reexp();\n}\n", "alpha::Reexp", "")
	require.Len(t, gotReexpCall, 1)
	assert.Equal(t, "declaration of Reexp in alpha 1.0.0", gotReexpCall[0].Label)
	assert.Contains(t, strings.Join(gotReexpCall[0].Lines, "\n"), "pub fn Reexp()")

	gotApiMod := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::api::run();\n}\n", "alpha::api::run", "")
	require.Len(t, gotApiMod, 1)
	assert.Equal(t, "declaration of run in alpha 1.0.0", gotApiMod[0].Label)

	gotApiFn := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::api();\n}\n", "alpha::api", "")
	require.Len(t, gotApiFn, 1)
	assert.Equal(t, "declaration of api in alpha 1.0.0", gotApiFn[0].Label)

	gotDataBrace := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Data { 0: 1 };\n}\n", "alpha::Data", "")
	require.Len(t, gotDataBrace, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDataBrace[0].Label)

	gotDataCall := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Data(1);\n}\n", "alpha::Data", "")
	require.Len(t, gotDataCall, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDataCall[0].Label)

	gotDoneBrace := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Done {};\n}\n", "alpha::Done", "")
	require.Len(t, gotDoneBrace, 1)
	assert.Equal(t, "declaration of Event in alpha 1.0.0", gotDoneBrace[0].Label)

	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Clash(1);\n}\n", "alpha::Clash", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::TClash { x: 1 };\n}\n", "alpha::TClash", ""))
	assert.Empty(t, rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::Unk();\n}\n", "alpha::Unk", ""))
}

func TestLibraryPieces_RustPieceBudget(t *testing.T) {
	var hugeSig strings.Builder
	hugeSig.WriteString("pub fn huge_sig(\n")
	for i := range maxLibraryLines + 20 {
		fmt.Fprintf(&hugeSig, "    p%d: i32,\n", i)
	}
	hugeSig.WriteString(") {}\n\n")

	var longImpl strings.Builder
	longImpl.WriteString("pub struct W<T>(T);\nimpl<T> W<T>\nwhere\n")
	for i := range maxLibraryPieceLines + 5 {
		fmt.Fprintf(&longImpl, "    T: Clone /* bound %d */,\n", i)
	}
	longImpl.WriteString("{\n    /// Method doc.\n    #[inline]\n    #[track_caller]\n    pub fn sig3(\n        a: i32,\n        b: i32,\n    ) {}\n}\n\n")

	var manyAttrs strings.Builder
	for i := range 20 {
		fmt.Fprintf(&manyAttrs, "/// Doc line %d.\n", i+1)
	}
	for i := range maxLibraryPieceLines + 5 {
		fmt.Fprintf(&manyAttrs, "#[cfg_attr(feature = \"f%d\", allow(dead_code))]\n", i+1)
	}
	manyAttrs.WriteString("pub fn attr_heavy(\n    x: i32,\n    y: i32,\n) {}\n")

	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": hugeSig.String() + longImpl.String() + manyAttrs.String(),
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}
	vl := lineOf(t, repo["Cargo.lock"], `version = "1.0.0"`)
	lockDiff := fmt.Sprintf("\ndiff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -%d,1 +%d,1 @@\n-version = \"0.9.0\"\n+version = \"1.0.0\"\n", vl, vl)

	t.Run("re-pinned signature over maxLibraryLines is capped not dropped", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::huge_sig();\n}\n", "alpha::huge_sig", lockDiff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "pub fn huge_sig(", got[0].Lines[0])
	})

	t.Run("long impl header is cut before attributes and signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::W::sig3(1, 2);\n}\n", "W::sig3", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "/// Method doc.")
		assert.Equal(t, "impl<T> W<T>", got[0].Lines[0])
		assert.Equal(t, []string{
			"    #[inline]",
			"    #[track_caller]",
			"    pub fn sig3(",
			"        a: i32,",
			"        b: i32,",
			"    )",
		}, got[0].Lines[len(got[0].Lines)-6:])
	})

	t.Run("re-pinned long impl header is cut before signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::W::sig3(1, 2);\n}\n", "W::sig3", lockDiff)
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.Equal(t, "impl<T> W<T>", got[0].Lines[0])
		assert.Equal(t, []string{
			"    pub fn sig3(",
			"        a: i32,",
			"        b: i32,",
			"    )",
		}, got[0].Lines[len(got[0].Lines)-4:])
	})

	t.Run("attributes over budget are cut after multi-line signature", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    alpha::attr_heavy(1, 2);\n}\n", "alpha::attr_heavy", "")
		require.Len(t, got, 1)
		assert.Len(t, got[0].Lines, maxLibraryPieceLines)
		assert.NotContains(t, strings.Join(got[0].Lines, "\n"), "/// Doc line")
		assert.Equal(t, []string{
			"pub fn attr_heavy(",
			"    x: i32,",
			"    y: i32,",
			")",
		}, got[0].Lines[len(got[0].Lines)-4:])
	})
}

func TestLibraryPieces_RustGlobShadowedNamespaceMask(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `mod types {
    pub struct Item(pub u8);
}

pub mod inner {
    pub use crate::types::*;
    pub fn Item() -> u8 { 1 }
}

pub use inner::Item;
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn run() {\n    let _ = alpha::Item();\n}\n", "alpha::Item", "")
	require.Len(t, got, 1)
	assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub fn Item() -> u8")
}

func TestLibraryPieces_RustAmbiguousModuleAndStruct(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `pub mod a {
    pub mod api {
        pub fn run() {}
    }
}

pub mod b {
    #[allow(non_camel_case_types)]
    pub struct api;
}

pub use a::*;
pub use b::*;

pub mod reexp {
    pub use crate::a::*;
    pub use crate::b::*;
    pub use api::run;
}
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("qualified path through ambiguous glob mod and struct", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::api::run();\n}\n", "alpha::api::run", "")
		assert.Empty(t, got)
	})

	t.Run("use path through ambiguous glob mod and struct", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::reexp::run();\n}\n", "alpha::reexp::run", "")
		assert.Empty(t, got)
	})
}

func TestLibraryPieces_RustExplicitEnumVariantReexport(t *testing.T) {
	home := fakeCargoHome(t)
	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": `/// Event enum docs.
pub enum Event {
    Data(i32),
    Named { x: i32 },
}

pub use Event::Data;
pub use Event::Data as EvData;
pub use Event::Named;
`,
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	t.Run("call tuple variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::Data(1);\n}\n", "alpha::Data", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})

	t.Run("brace expression struct variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::Named { x: 1 };\n}\n", "alpha::Named", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})

	t.Run("aliased variant", func(t *testing.T) {
		got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    let _ = alpha::EvData(1);\n}\n", "alpha::EvData", "")
		require.Len(t, got, 1)
		assert.Contains(t, strings.Join(got[0].Lines, "\n"), "pub enum Event")
	})
}

func TestLibraryPieces_RustMultilineAttributeWholeBudget(t *testing.T) {
	home := fakeCargoHome(t)
	var sig strings.Builder
	sig.WriteString("#[cfg_attr(\n")
	sig.WriteString("    feature = \"std\",\n")
	sig.WriteString("    must_use\n")
	sig.WriteString(")]\n")
	sig.WriteString("pub fn multi_attr(\n")
	// Leave exactly 1 line of budget before maxLibraryPieceLines for attributes.
	for i := range maxLibraryPieceLines - 3 {
		fmt.Fprintf(&sig, "    p%d: i32,\n", i)
	}
	sig.WriteString(") {}\n")

	writeCrate(t, home, testIndexDir, "alpha", "1.0.0", map[string]string{
		"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
		"src/lib.rs": sig.String(),
	})
	repo := fakeRepo{
		"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
		"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
	}

	got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    alpha::multi_attr();\n}\n", "alpha::multi_attr", "")
	require.Len(t, got, 1)
	assert.LessOrEqual(t, len(got[0].Lines), maxLibraryPieceLines)
	joined := strings.Join(got[0].Lines, "\n")
	assert.NotContains(t, joined, "#[cfg_attr(")
	assert.NotContains(t, joined, "must_use")
	assert.Equal(t, "pub fn multi_attr(", got[0].Lines[0])
}

func TestLibraryPieces_RustReexportFromSameNamedModule(t *testing.T) {
	layerRs := "/// Doc.\npub fn layer() -> u8 { 1 }\n\npub struct Other;\n"

	tests := []struct {
		name  string
		files map[string]string
		call  string
		path  string
	}{
		{
			name: "brace group",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use layer::{layer, Other};\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "crate-rooted",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use crate::layer::{layer, Other};\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "single use",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use layer::layer;\n",
				"src/layer.rs": layerRs,
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "module and fn of the same name both re-exported",
			files: map[string]string{
				"src/lib.rs": "pub use inner::m;\npub use inner::m::m;\n\nmod inner {\n    pub mod m {\n        /// Doc.\n        pub fn m() -> u8 { 1 }\n    }\n}\n",
			},
			call: "alpha::m",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "sibling of the same-named fn in a group",
			files: map[string]string{
				"src/lib.rs":   "mod layer;\npub use crate::layer::{layer, other};\n",
				"src/layer.rs": "pub fn layer() -> u8 { 1 }\n\n/// Doc.\npub fn other() -> u8 { 2 }\n",
			},
			call: "alpha::other",
			path: "alpha@1.0.0/src/layer.rs",
		},
		{
			name: "glob leads back to the importing module",
			files: map[string]string{
				"src/lib.rs": "mod bridge {\n    pub use crate::*;\n}\n\npub mod layer {\n    /// Doc.\n    pub fn layer() -> u8 { 1 }\n}\n\npub use crate::bridge::layer::layer;\n",
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "single-segment self re-export shadowing a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use self::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": "/// Doc.\npub fn run() -> u8 { 1 }\n",
			},
			call: "alpha::layer::run",
		},
		{
			name: "single-segment crate re-export shadowing a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use crate::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": "/// Doc.\npub fn run() -> u8 { 1 }\n",
			},
			call: "alpha::layer::run",
		},
		{
			name: "last segment's glob leads back to the importing module",
			files: map[string]string{
				"src/lib.rs": "mod bridge {\n    pub use crate::*;\n\n    /// Doc.\n    pub fn item() -> u8 { 1 }\n}\n\npub use crate::bridge::item;\n",
			},
			call: "alpha::item",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "glob path names the alias being resolved",
			files: map[string]string{
				"src/lib.rs": "pub mod layer {\n    /// Doc.\n    pub fn item() -> u8 { 1 }\n}\n\nmod bridge {\n    pub use crate::layer::*;\n}\n\npub use crate::bridge::item as layer;\n",
			},
			call: "alpha::layer",
			path: "alpha@1.0.0/src/lib.rs",
		},
		{
			name: "skipped alias would let a glob fallback answer",
			files: map[string]string{
				"src/lib.rs":            "pub use fallback::*;\npub use crate::bridge::item as layer;\n\nmod fallback;\nmod bridge;\n",
				"src/fallback.rs":       "pub mod layer;\n",
				"src/fallback/layer.rs": "/// Fallback.\npub fn item() -> u8 { 1 }\n",
				"src/bridge.rs":         "pub mod item;\npub use crate::layer::*;\n",
				"src/bridge/item.rs":    "/// Bridge.\npub fn item() -> u8 { 2 }\n",
			},
			call: "alpha::layer",
		},
		{
			name: "skipped import would let an enum glob fallback answer",
			files: map[string]string{
				"src/lib.rs": "pub enum Fallback {\n    /// Fallback.\n    Item(),\n}\n\npub use self::Fallback::*;\npub use crate::bridge::Item;\n\nmod bridge {\n    #[allow(non_snake_case)]\n    pub mod Item {}\n\n    pub use crate::*;\n}\n",
			},
			call: "alpha::Item",
		},
		{
			name: "module bound only by a glob is unknown",
			files: map[string]string{
				"src/lib.rs":         "mod inner;\npub use inner::*;\npub use layer::layer;\n",
				"src/inner.rs":       "pub mod layer;\n",
				"src/inner/layer.rs": layerRs,
			},
			call: "alpha::layer",
		},
		{
			name: "nested module re-exports its same-named fn",
			files: map[string]string{
				"src/lib.rs":         "pub mod outer;\n",
				"src/outer.rs":       "mod layer;\npub use layer::{layer, Other};\n",
				"src/outer/layer.rs": layerRs,
			},
			call: "alpha::outer::layer",
			path: "alpha@1.0.0/src/outer/layer.rs",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := fakeCargoHome(t)
			files := map[string]string{
				"Cargo.toml": "[package]\nname = \"alpha\"\nversion = \"1.0.0\"\nedition = \"2021\"\n",
			}
			maps.Copy(files, tt.files)
			writeCrate(t, home, testIndexDir, "alpha", "1.0.0", files)

			repo := fakeRepo{
				"Cargo.toml": "[package]\nname = \"app\"\nedition = \"2021\"\n\n[dependencies]\nalpha = \"1.0.0\"\n",
				"Cargo.lock": "version = 3\n\n[[package]]\nname = \"app\"\nversion = \"0.1.0\"\ndependencies = [\"alpha\"]\n\n[[package]]\nname = \"alpha\"\nversion = \"1.0.0\"\nsource = \"" + testCratesIO + "\"\n",
			}

			got := rsLibraryPieces(t, repo, "src/main.rs", "fn f() {\n    "+tt.call+"();\n}\n", tt.call, "")
			if tt.path == "" {
				assert.Empty(t, got, "Bark can't tell which binding wins, so it leaves the call out")

				return
			}

			require.Len(t, got, 1)
			assert.Equal(t, tt.path, got[0].Path)
			assert.Contains(t, strings.Join(got[0].Lines, "\n"), "/// Doc.")
		})
	}
}
