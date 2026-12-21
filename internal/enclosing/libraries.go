package enclosing

import (
	"context"

	"github.com/ionut-t/bark/v2/internal/enclosing/library"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
)

// LibraryPieces returns the declarations, with their doc comments, of the
// functions, methods and types from outside the repository that the
// diff's changed lines use (see LibraryCalls): Go's from the module
// cache, TypeScript's from node_modules and Python's from the Python
// environment (when repo is a working tree, see installRooter). The
// standard libraries are left out, as is a method of a receiver whose
// type can't be told, a name declared more than once, and a package not
// installed at the version the head requires.
func LibraryPieces(ctx context.Context, diff string, repo piece.Repo) []piece.Piece {
	return library.Pieces(ctx, diff, repo, newLibraryCore)
}

// LibraryPackages returns the npm, Python and Rust packages LibraryPieces
// looked for, for the diff, and didn't find installed: "npm name@version
// [dir=<dir>] hash…", "pypi name==version hash…" and "crate name@version
// sha256:<checksum>". An npm package is at the version, and with the
// hashes, of the entry the nearest lockfile's install path or dependency
// edge resolves it to (see npmInstallDir; without either, the one version
// it pins, none when several); a Python distribution at the one version
// the nearest lockfile pins, with the hashes it records for it; a
// crates.io crate at the version the nearest Cargo.lock pins with its
// dependency edges, always with its sha256 checksum (none without). The
// package fetched should match one of the hashes, or a public package by
// a private one's name could be fetched: npm's sha512 integrity,
// yarn:<checksum> from yarn 2 on (of yarn's zip of it), a Python file's
// sha256, or a crate's sha256 checksum. Without one (requirements without
// --hash, or only a weak sha1) the npm or Python line ends at the
// version. A Python module is matched to the distributions whose names it
// may be installed by (see pyDistributions). A package reached through
// another (a re-export, a stub) is only known once that one is installed,
// so a caller installing them asks again until nothing new comes back.
// Names and versions are checked to be plain ones: safe to hand to npm
// pack, pip and curl.
func LibraryPackages(ctx context.Context, diff string, repo piece.Repo) []string {
	return library.Packages(ctx, diff, repo, newLibraryCore)
}

// LibraryModules returns, as module@version, the modules LibraryPieces
// would read for the diff: those of the third-party calls it would look
// up, after replace directives, private ones left out. A module reached
// through a type alias (klog.Logger = logr.Logger) is only known once the
// aliasing module is in the cache, so a caller filling the cache asks
// again until nothing new comes back. Every entry passes the same checks
// as the paths LibraryPieces reads, so it is safe to hand to go mod
// download.
func LibraryModules(ctx context.Context, diff string, repo piece.Repo) []string {
	return library.Modules(ctx, diff, repo, newLibraryCore)
}

// libraryCore is the library.Core of a related: its lookups, whose caches
// the call detection shares.
type libraryCore struct{ *related }

func newLibraryCore(ctx context.Context, diff string, repo piece.Repo) library.Core {
	return libraryCore{newLibraryLookup(ctx, diff, repo)}
}

func (c libraryCore) Calls(diff string) []library.Call { return c.libraryCalls(diff) }

func (c libraryCore) Read(p string) ([]byte, error) { return c.read(p) }

func (c libraryCore) GrepFold(word string, globs []string) []string {
	return c.grepFold(word, globs)
}

func (c libraryCore) Cargo() *manifest.Cargo { return c.cargoLookup() }
