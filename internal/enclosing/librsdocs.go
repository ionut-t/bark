package enclosing

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/enclosing/imports"
	"github.com/ionut-t/bark/v2/internal/enclosing/manifest"
	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"github.com/pelletier/go-toml/v2"
)

// Rust library code: the declarations and doc comments of crates.io items
// that a change calls, read from $CARGO_HOME/registry/src/index.crates.io-*
// at the versions Cargo.lock pins and its dependency edges name. Bark never
// runs cargo and never reads vendored sources or files outside the crate
// directory once symlinks are resolved.

const (
	// maxRsHops caps how deep a name is followed through pub use re-exports,
	// globs and cross-crate hops.
	maxRsHops = 8
	// maxRsFiles caps how many crate .rs file reads (including probe misses)
	// one review performs.
	maxRsFiles = 200
	// maxRsMods caps how many logical module mounts one review builds, so
	// repeated #[path] mounts of cached files cannot grow exponentially.
	maxRsMods = 400
	// maxRsMacroDepth caps nested pass-through macro expansion in one module.
	maxRsMacroDepth = 8
	// cratesIOGitIndexLegacyDir and cratesIOGitIndexModernDir are Cargo's
	// fixed registry/src directory names for the Git-based crates.io index.
	cratesIOGitIndexLegacyDir = "github.com-1ecc6299db9ec823"
	cratesIOGitIndexModernDir = "github.com-25cdd57fae9f0462"
)

type rsPassMacroKind uint8

const (
	rsPassMacroItems     rsPassMacroKind = iota + 1 // ($($i:item)*)
	rsPassMacroMetaItems                            // (#![$m:meta] $($i:item)*)
)

var rsLanguage = sync.OnceValue(func() *gotreesitter.Language {
	return grammars.DetectLanguage("x.rs").Language()
})

// cargoHomeDir returns $CARGO_HOME (or ~/.cargo when unset) if it is an
// absolute path, or "" otherwise.
func cargoHomeDir() string {
	dir := os.Getenv("CARGO_HOME")
	if dir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, ".cargo")
		}
	}
	if !filepath.IsAbs(dir) {
		return ""
	}
	return dir
}

// rsCrate is an installed crates.io crate verified by .cargo-ok.
type rsCrate struct {
	key       string
	name      string
	version   string
	dir       string
	root      string
	edition   string
	lock      *manifest.CargoLock
	lockPkg   *manifest.CargoLockPkg
	selfNames map[string]bool
	// deps maps rustCrateIdent(key) -> Cargo package name; "" marks a
	// conflicting or non-crates.io dependency.
	deps              map[string]string
	rootModLoaded     bool
	rootMod           *rsMod
	passMacrosLoaded  bool
	passMacrosUnknown bool
	passMacros        map[string]rsPassMacro
}

type rsPassMacro struct {
	kind   rsPassMacroKind
	defKey string
}

// rsParsedFile caches only the immutable parsed syntax of a crate .rs file;
// logical rsMod instances are created per mount so parent links never collide.
type rsParsedFile struct {
	rel  string
	src  []byte
	root *node
}

// rsMod holds the indexed items, use declarations, inherent impls and
// cached child modules of a Rust module block (file root or inline mod).
type rsMod struct {
	crate   *rsCrate
	rel     string
	fileSrc []byte
	modKey  string
	parent  *rsMod
	// dir is the crate-relative directory against which child mod files
	// resolve; pathBase is the directory against which #[path] attributes
	// resolve (file's directory for non-mod files, dir for inline mods).
	dir               string
	pathBase          string
	fileMountsUnknown bool
	block             *node
	src               []byte
	baseByte          uint32
	decls             map[string][]rsDecl
	mods              map[string][]rsDecl
	uses              map[string][]rsUseEntry
	globs             []rsUseEntry
	impls             []rsImpl
	loaded            map[string]rsSubmodResult

	macroDefs         []rsMacroDef
	macroInvocs       []rsMacroInvoc
	macrosExpanded    bool
	macrosUnknown     bool
	macroScopeLoaded  bool
	macroScopeUnknown bool
	macroScopeDefs    map[string]map[string]bool
}

type rsImpl struct {
	node     *node
	src      []byte
	baseByte uint32
	hasCfg   bool
}

type rsMacroDef struct {
	name      string
	node      *node
	src       []byte
	baseByte  uint32
	fromMacro bool
}

func rsMacroDefKey(m *rsMod, d rsMacroDef) string {
	return rsModKey(m) + "\x00" + strconv.FormatUint(uint64(d.baseByte+d.node.StartByte()), 10)
}

type rsMacroInvoc struct {
	name     string
	body     *node
	src      []byte
	baseByte uint32
}

type rsSubmodResult struct {
	mod     *rsMod
	unknown bool
}

// rsDecl is a top-level item declared directly in an rsMod.
type rsDecl struct {
	mod          *rsMod
	name         string
	kind         string
	node         *node
	implNode     *node // enclosing inherent impl_item for associated methods
	src          []byte
	baseByte     uint32
	isPub        bool
	hasPath      bool
	pathAttr     string
	condPath     bool
	hasMacroUse  bool
	hasCfg       bool
	docs         []*node // preceding outer doc comments and outer attributes
	skipComments []*node // plain comments between docs and the item
	// externCrate is set for extern_crate_declaration items.
	externCrate string
}

// rsUseEntry is one expanded binding (or glob when wildcard is true) from
// a use_declaration inside an rsMod.
type rsUseEntry struct {
	mod      *rsMod
	segments []string
	leading  bool
	wildcard bool
	isPub    bool
}

// rsNS is Rust's two-namespace bitmask: type namespace and value namespace.
type rsNS uint8

const (
	rsNSType  rsNS = 1 << iota // modules, all structs, enums, all enum variants, traits, type aliases, unions
	rsNSValue                  // fns, consts, statics, tuple/unit structs, tuple/unit enum variants
	rsNSBoth  = rsNSType | rsNSValue
)

// rsTarget is a resolved Rust item (declaration or direct module) in a crate.
type rsTarget struct {
	decl         rsDecl
	resolvedMod  *rsMod
	crossCrate   bool
	fromEnumGlob bool
	ns           rsNS
}

// rsDeclNS classifies a Rust declaration into Rust's type and value namespaces.
func rsDeclNS(d rsDecl) rsNS {
	switch d.kind {
	case "mod_item", "extern_crate_declaration", "enum_item", "trait_item", "type_item", "union_item":
		return rsNSType
	case "struct_item":
		body := d.node.ChildByFieldName("body", rsLanguage())
		if body != nil && body.Type(rsLanguage()) == "field_declaration_list" {
			return rsNSType
		}
		return rsNSBoth
	case "function_item", "const_item", "static_item":
		return rsNSValue
	default:
		return 0
	}
}

func rsModKey(m *rsMod) string {
	return m.modKey
}

func (t rsTarget) key() string {
	if t.resolvedMod != nil {
		return rsModKey(t.resolvedMod)
	}
	return rsModKey(t.decl.mod) + "\x00" + strconv.FormatUint(uint64(t.decl.baseByte+t.decl.node.StartByte()), 10)
}

// rsVisitKey guards recursive resolution against re-export cycles.
type rsVisitKey struct {
	modKey  string
	name    string
	pubOnly bool
	wantNS  rsNS

	// exclude is resolveInMod's exclude: a lookup that skips an import is
	// a different question from one that does not, so it is not a cycle.
	exclude *rsUseEntry
}

// rsPiece returns the declaration and doc comments for a Rust LibraryCall,
// and whether the shown item is a type or trait.
func (l *libraryLookup) rsPiece(c LibraryCall) (piece.Piece, bool, bool) {
	if l.cargoHome == "" || c.Package == "" || c.rustPath == "" {
		return piece.Piece{}, false, false
	}

	segs := strings.Split(c.rustPath, "::")
	for _, s := range segs {
		if !imports.IsIdent(s) {
			return piece.Piece{}, false, false
		}
	}

	_, lock, rootPkg := l.cargoLockFor(c.Path)
	if lock == nil || rootPkg == nil {
		return piece.Piece{}, false, false
	}

	lockPkg := resolveCargoLockDep(lock, rootPkg, c.Package)
	if lockPkg == nil {
		return piece.Piece{}, false, false
	}

	cr := l.loadRsCrate(lock, lockPkg)
	if cr == nil {
		return piece.Piece{}, false, false
	}

	rootMod, _ := l.loadCrateRootMod(cr)
	if rootMod == nil {
		return piece.Piece{}, false, false
	}

	visiting := map[rsVisitKey]bool{}
	wantNS := rsNSValue
	if c.rustStructLit {
		wantNS = rsNSType
	}
	targets, unknown := l.resolveRsPath(rootMod, segs, true, wantNS, 0, visiting)
	if unknown {
		return piece.Piece{}, false, false
	}
	if len(targets) > 1 {
		return piece.Piece{}, false, false
	}
	if len(targets) == 1 {
		t := targets[0]
		if c.rustStructLit {
			if !t.fromEnumGlob && (t.resolvedMod != nil || (t.decl.kind != "struct_item" && t.decl.kind != "union_item" && t.decl.kind != "type_item")) {
				return piece.Piece{}, false, false
			}
		} else if t.resolvedMod != nil || t.decl.kind == "mod_item" || t.decl.kind == "extern_crate_declaration" {
			return piece.Piece{}, false, false
		}
		display := segs[len(segs)-1]
		if t.fromEnumGlob {
			display = t.decl.name
		}
		return l.renderRsDecl(t.decl, display, c.Package, t.decl.kind != "function_item" && t.decl.kind != "const_item" && t.decl.kind != "static_item")
	}

	if len(segs) < 2 {
		return piece.Piece{}, false, false
	}

	typeSegs := segs[:len(segs)-1]
	memberName := segs[len(segs)-1]
	typeTargets, unknown := l.resolveRsPath(rootMod, typeSegs, true, rsNSType, 0, map[rsVisitKey]bool{})
	if unknown || len(typeTargets) != 1 {
		return piece.Piece{}, false, false
	}

	tt := typeTargets[0]
	if tt.resolvedMod != nil || tt.fromEnumGlob {
		return piece.Piece{}, false, false
	}
	switch tt.decl.kind {
	case "enum_item":
		if rsEnumVariantNS(tt.decl.node, tt.decl.src, memberName)&wantNS != 0 {
			return l.renderRsDecl(tt.decl, tt.decl.name, c.Package, true)
		}
	case "trait_item":
		if !c.rustStructLit && hasTraitMethod(tt.decl.node, tt.decl.src, memberName) {
			return l.renderRsDecl(tt.decl, tt.decl.name, c.Package, true)
		}
	}

	if c.rustStructLit {
		return piece.Piece{}, false, false
	}
	switch tt.decl.kind {
	case "struct_item", "enum_item", "union_item", "type_item":
		return l.rsInherentMethodPiece(tt.decl, memberName, typeSegs[len(typeSegs)-1], c.Package)
	default:
		return piece.Piece{}, false, false
	}
}

// rsInherentMethodPiece searches the crate owning typeDecl for a unique
// inherent `pub fn <method>` whose Self type resolves to typeDecl. For
// type aliases, it also follows the aliased type up to maxAliasHops when
// the alias itself has no direct inherent method.
func (l *libraryLookup) rsInherentMethodPiece(typeDecl rsDecl, method, displayType, callPkg string) (piece.Piece, bool, bool) {
	decl, _, ok := l.rsInherentMethod(typeDecl, method)
	if !ok {
		return piece.Piece{}, false, false
	}
	return l.renderRsDecl(decl, displayType+"::"+method, callPkg, false)
}

// rsInherentMethod resolves an inherent `pub fn <method>` on typeDecl,
// reporting whether the type-module shortcut answered instead of the full walk.
func (l *libraryLookup) rsInherentMethod(typeDecl rsDecl, method string) (decl rsDecl, usedShortcut, ok bool) {
	cur := typeDecl
	for range maxAliasHops + 1 {
		if cur.kind != "type_item" {
			d, hit, ambiguous, unk := l.tryInherentShortcut(cur, method)
			if unk || ambiguous {
				return rsDecl{}, false, false
			}
			if hit {
				return d, true, true
			}
		}

		methods, unknown := l.findInherentMethods(cur, method)
		if unknown || len(methods) > 1 {
			return rsDecl{}, false, false
		}
		if len(methods) == 1 {
			return methods[0], false, true
		}
		if cur.kind != "type_item" {
			return rsDecl{}, false, false
		}
		next, resolved, unk := l.resolveRsTypeAlias(cur)
		if unk || !resolved {
			return rsDecl{}, false, false
		}
		cur = next
	}
	return rsDecl{}, false, false
}

// resolveRsTypeAlias resolves the RHS of a `type Alias = Path;` item to
// its target type declaration.
func (l *libraryLookup) resolveRsTypeAlias(alias rsDecl) (rsDecl, bool, bool) {
	lang := rsLanguage()
	rhs := alias.node.ChildByFieldName("type", lang)
	if rhs == nil {
		return rsDecl{}, false, false
	}
	segs, leading, ok := imports.RustPathSegments(rhs, lang, alias.src)
	if !ok || len(segs) == 0 {
		return rsDecl{}, false, false
	}
	targets, unk := l.resolveUsePath(alias.mod, segs, leading, false, rsNSType, 0, map[rsVisitKey]bool{}, nil)
	if unk {
		return rsDecl{}, false, true
	}
	if len(targets) != 1 {
		return rsDecl{}, false, false
	}
	switch targets[0].decl.kind {
	case "struct_item", "enum_item", "union_item", "type_item":
		return targets[0].decl, true, false
	default:
		return rsDecl{}, false, false
	}
}

// matchingImplMethods returns all non-#[cfg(test)] `pub fn <method>` items
// directly declared inside inherent impl imp.
func matchingImplMethods(m *rsMod, imp rsImpl, method string, lang *gotreesitter.Language) []rsDecl {
	body := imp.node.ChildByFieldName("body", lang)
	if body == nil {
		return nil
	}

	var out []rsDecl
	var pending []*node
	for i := 0; i < body.NamedChildCount(); i++ {
		child := body.NamedChild(i)
		ct := child.Type(lang)
		if ct == "line_comment" || ct == "block_comment" || ct == "attribute_item" {
			pending = append(pending, child)
			continue
		}
		attrs := pending
		pending = nil
		if ct != "function_item" || hasCfgTest(attrs, lang, imp.src) {
			continue
		}
		nameNode := child.ChildByFieldName("name", lang)
		if nameNode == nil || nameNode.Text(imp.src) != method {
			continue
		}
		if !isRustPub(child, lang, imp.src) {
			continue
		}
		docs, skipped := collectRsDocs(attrs, child, lang, imp.src)
		out = append(out, rsDecl{
			mod:          m,
			name:         method,
			kind:         ct,
			node:         child,
			implNode:     imp.node,
			src:          imp.src,
			baseByte:     imp.baseByte,
			isPub:        true,
			hasCfg:       imp.hasCfg || hasAnyCfgAttr(attrs, lang, imp.src),
			docs:         docs,
			skipComments: skipped,
		})
	}
	return out
}

// tryInherentShortcut checks the module declaring target (not inline
// submodules) for a unique matching `pub fn` in an un-cfg'd inherent impl
// that covers every instance of target.
func (l *libraryLookup) tryInherentShortcut(target rsDecl, method string) (decl rsDecl, hit, ambiguous, unk bool) {
	switch target.kind {
	case "struct_item", "enum_item", "union_item":
	default:
		return rsDecl{}, false, false, false
	}

	if l.ensureModMacrosExpanded(target.mod) {
		return rsDecl{}, false, false, true
	}

	lang := rsLanguage()
	targetKey := (rsTarget{decl: target}).key()
	type candidate struct {
		decl     rsDecl
		eligible bool
	}
	seenDecls := map[string]bool{}
	var found []candidate

	for _, imp := range target.mod.impls {
		methods := matchingImplMethods(target.mod, imp, method, lang)
		if len(methods) == 0 {
			continue
		}

		typeNode := imp.node.ChildByFieldName("type", lang)
		segs, leading, ok := imports.RustPathSegments(typeNode, lang, imp.src)
		if !ok || len(segs) == 0 {
			continue
		}
		resolved, resUnk := l.resolveUsePath(target.mod, segs, leading, false, rsNSType, 0, map[rsVisitKey]bool{}, nil)
		if resUnk {
			return rsDecl{}, false, false, true
		}
		matchesTarget := false
		for _, rt := range resolved {
			if rt.key() == targetKey {
				matchesTarget = true
				break
			}
		}
		if !matchesTarget {
			continue
		}

		covers := !imp.hasCfg && implCoversAllInstances(target, imp, lang)
		for _, d := range methods {
			dk := (rsTarget{decl: d}).key()
			if seenDecls[dk] {
				continue
			}
			seenDecls[dk] = true
			found = append(found, candidate{
				decl:     d,
				eligible: covers && !d.hasCfg,
			})
		}
	}

	if len(found) > 1 {
		return rsDecl{}, false, true, false
	}
	if len(found) == 1 && found[0].eligible {
		return found[0].decl, true, false, false
	}
	return rsDecl{}, false, false, false
}

// findInherentMethods walks every non-#[cfg(test)] module in target's
// crate looking for inherent `impl` blocks whose type resolves to target
// and that declare a `pub fn` named method.
func (l *libraryLookup) findInherentMethods(target rsDecl, method string) ([]rsDecl, bool) {
	cr := target.mod.crate
	rootMod, capHit := l.loadCrateRootMod(cr)
	if capHit {
		return nil, true
	}
	if rootMod == nil {
		return nil, false
	}

	targetKey := (rsTarget{decl: target}).key()
	visitedMods := map[string]bool{}
	seenDecls := map[string]bool{}
	var found []rsDecl

	lang := rsLanguage()
	var walk func(m *rsMod) bool
	walk = func(m *rsMod) bool {
		modKey := rsModKey(m)
		if visitedMods[modKey] {
			return false
		}
		visitedMods[modKey] = true

		if l.ensureModMacrosExpanded(m) {
			return true
		}

		for _, imp := range m.impls {
			matchingMethods := matchingImplMethods(m, imp, method, lang)
			if len(matchingMethods) == 0 {
				continue
			}

			typeNode := imp.node.ChildByFieldName("type", lang)
			segs, leading, ok := imports.RustPathSegments(typeNode, lang, imp.src)
			if !ok || len(segs) == 0 {
				continue
			}
			resolved, unk := l.resolveUsePath(m, segs, leading, false, rsNSType, 0, map[rsVisitKey]bool{}, nil)
			if unk {
				return true
			}
			matchesTarget := false
			for _, rt := range resolved {
				if rt.key() == targetKey {
					matchesTarget = true
					break
				}
			}
			if !matchesTarget {
				continue
			}

			for _, d := range matchingMethods {
				dk := (rsTarget{decl: d}).key()
				if !seenDecls[dk] {
					seenDecls[dk] = true
					found = append(found, d)
				}
			}
		}

		for _, modDecls := range m.mods {
			for _, md := range modDecls {
				sub, unk := l.loadSubmod(m, md)
				if unk {
					return true
				}
				if sub != nil && walk(sub) {
					return true
				}
			}
		}

		return false
	}

	if walk(rootMod) {
		return nil, true
	}
	return found, false
}

// loadRsCrate locates lockPkg in $CARGO_HOME/registry/src/index.crates.io-*,
// verifies .cargo-ok and Cargo.toml, and caches the result.
func (l *libraryLookup) loadRsCrate(lock *manifest.CargoLock, lockPkg *manifest.CargoLockPkg) *rsCrate {
	key := fmt.Sprintf("%p\x00%s@%s", lock, lockPkg.Name, lockPkg.Version)
	if cached, ok := l.rsCrates[key]; ok {
		return cached
	}
	l.rsCrates[key] = nil

	if l.cargoHome == "" || !isCratesIOSource(lockPkg.Source) || !validCargoCrate(lockPkg.Name, lockPkg.Version) {
		return nil
	}

	regSrc := filepath.Join(l.cargoHome, "registry", "src")
	crateDirName := lockPkg.Name + "-" + lockPkg.Version
	var realDir string
	if entries, err := os.ReadDir(regSrc); err == nil {
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), "index.crates.io-") && e.Name() != cratesIOGitIndexLegacyDir && e.Name() != cratesIOGitIndexModernDir {
				continue
			}
			idxDir, ok := insideDir(regSrc, filepath.Join(regSrc, e.Name()))
			if !ok {
				continue
			}
			candDir, ok := insideDir(idxDir, filepath.Join(idxDir, crateDirName))
			if !ok {
				continue
			}
			if _, ok := readInside(candDir, filepath.Join(candDir, ".cargo-ok")); !ok {
				continue
			}
			realDir = candDir
			break
		}
	}
	if realDir == "" {
		l.wantCrate(lockPkg.Name, lockPkg.Version, lockPkg.Checksum)
		return nil
	}

	cr := &rsCrate{
		key:       key,
		name:      lockPkg.Name,
		version:   lockPkg.Version,
		dir:       realDir,
		root:      "src/lib.rs",
		edition:   "2015",
		lock:      lock,
		lockPkg:   lockPkg,
		selfNames: map[string]bool{manifest.RustCrateIdent(lockPkg.Name): true},
		deps:      map[string]string{},
	}

	tomlPath := filepath.Join(realDir, "Cargo.toml")
	if _, err := os.Lstat(tomlPath); err == nil {
		src, ok := readInside(realDir, tomlPath)
		if !ok {
			return nil
		}
		var m struct {
			Package *struct {
				Name    string `toml:"name"`
				Version string `toml:"version"`
				Edition string `toml:"edition"`
			} `toml:"package"`
			Lib *struct {
				Name string `toml:"name"`
				Path string `toml:"path"`
			} `toml:"lib"`
			Dependencies map[string]any `toml:"dependencies"`
			Target       map[string]struct {
				Dependencies map[string]any `toml:"dependencies"`
			} `toml:"target"`
		}
		if toml.Unmarshal(src, &m) != nil {
			return nil
		}
		if m.Package != nil {
			if m.Package.Name != "" && m.Package.Name != lockPkg.Name {
				return nil
			}
			if m.Package.Version != "" && m.Package.Version != lockPkg.Version {
				return nil
			}
			if m.Package.Edition != "" {
				cr.edition = strings.TrimSpace(m.Package.Edition)
			}
		}
		if m.Lib != nil {
			if m.Lib.Name != "" {
				cr.selfNames[manifest.RustCrateIdent(m.Lib.Name)] = true
			}
			if m.Lib.Path != "" {
				clean := cleanCrateRelPath(m.Lib.Path)
				if clean == "" {
					return nil
				}
				cr.root = clean
			}
		}

		addDeps := func(deps map[string]any) {
			for k, raw := range deps {
				ident := manifest.RustCrateIdent(k)
				d := manifest.ParseCargoDep(raw)
				pkgName := k
				if d.Pkg != "" {
					pkgName = d.Pkg
				}
				if !d.OK || d.NonCratesIO {
					cr.deps[ident] = ""
					continue
				}
				if prev, seen := cr.deps[ident]; seen && prev != pkgName {
					cr.deps[ident] = ""
					continue
				}
				cr.deps[ident] = pkgName
			}
		}
		addDeps(m.Dependencies)
		for _, t := range m.Target {
			addDeps(t.Dependencies)
		}
	}

	l.rsCrates[key] = cr
	return cr
}

// cleanCrateRelPath cleans a crate-relative .rs path, returning "" if it
// is absolute, escapes the crate, or is not a .rs file.
func cleanCrateRelPath(p string) string {
	p = filepath.ToSlash(strings.TrimSpace(p))
	if p == "" || strings.HasPrefix(p, "/") {
		return ""
	}
	clean := path.Clean(p)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || !strings.HasSuffix(clean, ".rs") {
		return ""
	}
	return clean
}

// readInsideRs reads p if its real path resolves inside dir, ends in .rs,
// is a regular file, and fits within maxLibraryFileBytes.
func readInsideRs(dir, p string) ([]byte, bool) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, false
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil || !strings.HasPrefix(real, realDir+string(filepath.Separator)) || !strings.HasSuffix(real, ".rs") {
		return nil, false
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxLibraryFileBytes {
		return nil, false
	}
	src, err := os.ReadFile(real)
	if err != nil || len(src) > maxLibraryFileBytes {
		return nil, false
	}
	return src, true
}

// loadRsParsedFile reads and caches the parsed syntax of crate-relative rel,
// counting both hits and misses toward maxRsFiles. exists reports whether
// the path existed on disk (so an unreadable or escaping symlink does not
// fall back to mod.rs).
func (l *libraryLookup) loadRsParsedFile(cr *rsCrate, rel string) (pf *rsParsedFile, exists, capHit bool) {
	clean := cleanCrateRelPath(rel)
	if clean == "" {
		return nil, false, false
	}

	key := cr.dir + "\x00" + clean
	if cached, ok := l.rsFiles[key]; ok {
		return cached, cached != nil, false
	}

	if l.rsFilesRead >= maxRsFiles {
		return nil, false, true
	}
	l.rsFilesRead++

	full := filepath.Join(cr.dir, filepath.FromSlash(clean))
	if _, err := os.Lstat(full); err != nil {
		l.rsFiles[key] = nil
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, false
		}
		return nil, true, false
	}

	src, ok := readInsideRs(cr.dir, full)
	if !ok {
		l.rsFiles[key] = nil
		return nil, true, false
	}

	lang := rsLanguage()
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	if err != nil || tree.RootNode() == nil {
		l.rsFiles[key] = nil
		return nil, true, false
	}

	pf = &rsParsedFile{
		rel:  clean,
		src:  src,
		root: tree.RootNode(),
	}
	l.rsFiles[key] = pf
	return pf, true, false
}

// loadCrateRootMod loads and caches the root rsMod for cr (unique per cr so
// two Cargo projects sharing a crate directory never share resolution state).
func (l *libraryLookup) loadCrateRootMod(cr *rsCrate) (*rsMod, bool) {
	if cr.rootModLoaded {
		return cr.rootMod, false
	}
	pf, _, capHit := l.loadRsParsedFile(cr, cr.root)
	if capHit {
		return nil, true
	}
	if pf == nil {
		cr.rootModLoaded = true
		return nil, false
	}
	pathBase := path.Dir(pf.rel)
	rootMod, capHit := l.buildRsMod(cr, pf.rel, pf.src, nil, "root", pathBase, pathBase, pf.root, pf.src, 0)
	if capHit {
		return nil, true
	}
	cr.rootModLoaded = true
	cr.rootMod = rootMod
	return cr.rootMod, false
}

// buildRsMod indexes the direct items, use declarations, macro definitions,
// item-level macro invocations, and inherent impls of a Rust source_file or
// inline mod declaration_list.
func (l *libraryLookup) buildRsMod(cr *rsCrate, rel string, fileSrc []byte, parent *rsMod, mountName, dir, pathBase string, block *node, src []byte, baseByte uint32) (*rsMod, bool) {
	if l.rsModsBuilt >= maxRsMods {
		return nil, true
	}
	l.rsModsBuilt++
	prefix := cr.key
	if parent != nil {
		prefix = parent.modKey
	}
	modKey := prefix + "\x00" + mountName + "\x00" + rel + "\x00" + strconv.FormatUint(uint64(baseByte+block.StartByte()), 10)
	m := &rsMod{
		crate:    cr,
		rel:      rel,
		fileSrc:  fileSrc,
		modKey:   modKey,
		parent:   parent,
		dir:      dir,
		pathBase: pathBase,
		block:    block,
		src:      src,
		baseByte: baseByte,
		decls:    map[string][]rsDecl{},
		mods:     map[string][]rsDecl{},
		uses:     map[string][]rsUseEntry{},
		loaded:   map[string]rsSubmodResult{},
	}
	m.macroInvocs = indexRsBlock(m, block, src, baseByte, false)
	return m, false
}

// indexRsBlock indexes direct items from block into m and returns any
// unqualified item-level macro invocations found inside block.
func indexRsBlock(m *rsMod, block *node, src []byte, baseByte uint32, fromMacro bool) []rsMacroInvoc {
	lang := rsLanguage()
	var invocs []rsMacroInvoc
	var pending []*node
	for i := 0; i < block.NamedChildCount(); i++ {
		child := block.NamedChild(i)
		ct := child.Type(lang)
		if ct == "line_comment" || ct == "block_comment" || ct == "attribute_item" {
			pending = append(pending, child)
			continue
		}
		attrs := pending
		pending = nil

		if hasCfgTest(attrs, lang, src) {
			continue
		}

		isPub := isRustPub(child, lang, src)
		hasCfg := fromMacro || hasAnyCfgAttr(attrs, lang, src)
		switch ct {
		case "use_declaration":
			if arg := child.ChildByFieldName("argument", lang); arg != nil {
				collectRsUse(m, arg, nil, false, isPub, lang, src)
			}

		case "impl_item":
			if child.ChildByFieldName("trait", lang) == nil {
				m.impls = append(m.impls, rsImpl{
					node:     child,
					src:      src,
					baseByte: baseByte,
					hasCfg:   hasCfg,
				})
			}

		case "mod_item":
			nameNode := child.ChildByFieldName("name", lang)
			if nameNode == nil {
				continue
			}
			name := nameNode.Text(src)
			pathAttr, hasPath, condPath := extractPathAttr(attrs, lang, src)
			docs, skipped := collectRsDocs(attrs, child, lang, src)
			d := rsDecl{
				mod:          m,
				name:         name,
				kind:         ct,
				node:         child,
				src:          src,
				baseByte:     baseByte,
				isPub:        isPub,
				hasPath:      hasPath,
				pathAttr:     pathAttr,
				condPath:     condPath,
				hasMacroUse:  hasMacroUseAttr(attrs, lang, src),
				hasCfg:       hasCfg,
				docs:         docs,
				skipComments: skipped,
			}
			m.mods[name] = append(m.mods[name], d)
			m.decls[name] = append(m.decls[name], d)

		case "macro_definition":
			nameNode := child.ChildByFieldName("name", lang)
			if nameNode == nil {
				continue
			}
			name := nameNode.Text(src)
			if imports.IsIdent(name) {
				m.macroDefs = append(m.macroDefs, rsMacroDef{
					name:      name,
					node:      child,
					src:       src,
					baseByte:  baseByte,
					fromMacro: fromMacro,
				})
			}

		case "macro_invocation":
			macroNode := child.ChildByFieldName("macro", lang)
			if macroNode == nil || macroNode.Type(lang) != "identifier" {
				continue
			}
			name := macroNode.Text(src)
			if !imports.IsIdent(name) {
				continue
			}
			var body *node
			for j := 0; j < child.NamedChildCount(); j++ {
				c := child.NamedChild(j)
				if c.Type(lang) == "token_tree" {
					body = c
					break
				}
			}
			if body != nil {
				invocs = append(invocs, rsMacroInvoc{
					name:     name,
					body:     body,
					src:      src,
					baseByte: baseByte,
				})
			}

		case "extern_crate_declaration":
			nameNode := child.ChildByFieldName("name", lang)
			if nameNode == nil {
				continue
			}
			crateName := nameNode.Text(src)
			local := crateName
			if aliasNode := child.ChildByFieldName("alias", lang); aliasNode != nil {
				local = aliasNode.Text(src)
			}
			if local == "" || local == "_" || crateName == "self" {
				continue
			}
			d := rsDecl{
				mod:         m,
				name:        local,
				kind:        ct,
				node:        child,
				src:         src,
				baseByte:    baseByte,
				isPub:       isPub,
				hasCfg:      hasCfg,
				externCrate: crateName,
			}
			m.decls[local] = append(m.decls[local], d)

		case "function_item", "struct_item", "enum_item", "union_item", "trait_item", "type_item", "const_item", "static_item":
			nameNode := child.ChildByFieldName("name", lang)
			if nameNode == nil {
				continue
			}
			name := nameNode.Text(src)
			docs, skipped := collectRsDocs(attrs, child, lang, src)
			d := rsDecl{
				mod:          m,
				name:         name,
				kind:         ct,
				node:         child,
				src:          src,
				baseByte:     baseByte,
				isPub:        isPub,
				hasCfg:       hasCfg,
				docs:         docs,
				skipComments: skipped,
			}
			m.decls[name] = append(m.decls[name], d)
		}
	}

	return invocs
}

// loadPassMacros collects pass-through macro definitions from cr's root file
// and any #[macro_use] mod chain from it. Names defined more than once are
// rejected.
func (l *libraryLookup) loadPassMacros(cr *rsCrate) (map[string]rsPassMacro, bool) {
	if cr.passMacrosLoaded {
		return cr.passMacros, cr.passMacrosUnknown
	}
	cr.passMacrosLoaded = true

	rootMod, capHit := l.loadCrateRootMod(cr)
	if capHit {
		cr.passMacrosUnknown = true
		return nil, true
	}
	if rootMod == nil {
		return nil, false
	}

	visited := map[string]bool{}
	counts := map[string]int{}
	defs := map[string]rsMacroDef{}
	defKeys := map[string]string{}

	var walk func(m *rsMod) bool
	walk = func(m *rsMod) bool {
		mk := rsModKey(m)
		if visited[mk] {
			return false
		}
		visited[mk] = true

		for _, d := range m.macroDefs {
			if d.fromMacro {
				continue
			}
			counts[d.name]++
			defs[d.name] = d
			defKeys[d.name] = rsMacroDefKey(m, d)
		}

		for _, modDecls := range m.mods {
			for _, md := range modDecls {
				if !md.hasMacroUse {
					continue
				}
				sub, unk := l.loadSubmod(m, md)
				if unk {
					return true
				}
				if sub != nil && walk(sub) {
					return true
				}
			}
		}

		return false
	}

	if walk(rootMod) {
		cr.passMacrosUnknown = true
		return nil, true
	}

	pass := map[string]rsPassMacro{}
	for name, count := range counts {
		if count != 1 {
			continue
		}
		if kind, ok := classifyPassMacro(defs[name]); ok {
			pass[name] = rsPassMacro{
				kind:   kind,
				defKey: defKeys[name],
			}
		}
	}
	cr.passMacros = pass
	return pass, false
}

// collectModMacroScope gathers all macro_rules! definitions declared in m or
// any #[macro_use] mod chain declared in m, keyed by macro name -> defKey.
func (l *libraryLookup) collectModMacroScope(m *rsMod) (map[string]map[string]bool, bool) {
	if m.macroScopeLoaded {
		return m.macroScopeDefs, m.macroScopeUnknown
	}
	m.macroScopeLoaded = true

	var defs map[string]map[string]bool
	visited := map[string]bool{}
	var walk func(cur *rsMod) bool
	walk = func(cur *rsMod) bool {
		mk := rsModKey(cur)
		if visited[mk] {
			return false
		}
		visited[mk] = true

		for _, d := range cur.macroDefs {
			if defs == nil {
				defs = map[string]map[string]bool{}
			}
			if defs[d.name] == nil {
				defs[d.name] = map[string]bool{}
			}
			defs[d.name][rsMacroDefKey(cur, d)] = true
		}

		for _, modDecls := range cur.mods {
			for _, md := range modDecls {
				if !md.hasMacroUse {
					continue
				}
				sub, unk := l.loadSubmod(cur, md)
				if unk {
					return true
				}
				if sub != nil && walk(sub) {
					return true
				}
			}
		}

		return false
	}

	if walk(m) {
		m.macroScopeUnknown = true
		return nil, true
	}
	m.macroScopeDefs = defs
	return defs, false
}

// isPassMacroShadowed reports whether another macro_rules! of name is in
// textual scope at m: in m, any ancestor module (inline or file), or any
// #[macro_use] mod chain declared in them.
func (l *libraryLookup) isPassMacroShadowed(m *rsMod, name, rootDefKey string) (shadowed, unk bool) {
	visited := map[string]bool{}
	for anc := m; anc != nil; anc = anc.parent {
		if anc.parent == nil {
			// Crate root and its #[macro_use] mod chain were checked in loadPassMacros.
			break
		}
		mk := rsModKey(anc)
		if visited[mk] {
			break
		}
		visited[mk] = true

		defs, scopeUnk := l.collectModMacroScope(anc)
		if scopeUnk {
			return false, true
		}
		for dk := range defs[name] {
			if dk != rootDefKey {
				return true, false
			}
		}
	}
	return false, false
}

// classifyPassMacro reports whether def is a single-rule macro_rules! whose
// matcher is ($($i:item)*) or (#![$m:meta] $($i:item)*) and whose transcriber
// emits only outer attributes followed by $i in a repetition.
func classifyPassMacro(def rsMacroDef) (rsPassMacroKind, bool) {
	if def.node.HasError() {
		return 0, false
	}

	lang := rsLanguage()
	var rules []*node
	for i := 0; i < def.node.NamedChildCount(); i++ {
		c := def.node.NamedChild(i)
		switch c.Type(lang) {
		case "identifier", "line_comment", "block_comment":
			continue
		case "macro_rule":
			rules = append(rules, c)
		default:
			return 0, false
		}
	}
	if len(rules) != 1 {
		return 0, false
	}

	rule := rules[0]
	left := rule.ChildByFieldName("left", lang)
	right := rule.ChildByFieldName("right", lang)
	if left == nil || right == nil || left.HasError() || right.HasError() {
		return 0, false
	}

	leftInner, ok := stripOuterDelim(left.Text(def.src))
	if !ok {
		return 0, false
	}
	rightInner, ok := stripOuterDelim(right.Text(def.src))
	if !ok {
		return 0, false
	}

	leftToks, ok := lexRsMacroTokens(leftInner)
	if !ok {
		return 0, false
	}
	rightToks, ok := lexRsMacroTokens(rightInner)
	if !ok {
		return 0, false
	}

	kind, itemVar, ok := matchPassMacroMatcher(leftToks)
	if !ok {
		return 0, false
	}
	if !matchPassMacroTranscriber(rightToks, itemVar) {
		return 0, false
	}
	return kind, true
}

func matchPassMacroMatcher(toks []rsMacroTok) (rsPassMacroKind, string, bool) {
	matchItemRep := func(ts []rsMacroTok) (string, bool) {
		if len(ts) != 3 {
			return "", false
		}
		if ts[0].kind != rsTokPunct || ts[0].text != "$" {
			return "", false
		}
		if ts[1].kind != rsTokGroup || ts[1].delim != '(' {
			return "", false
		}
		if ts[2].kind != rsTokPunct || ts[2].text != "*" {
			return "", false
		}
		in := ts[1].children
		if len(in) != 4 ||
			in[0].kind != rsTokPunct || in[0].text != "$" ||
			in[1].kind != rsTokIdent ||
			in[2].kind != rsTokPunct || in[2].text != ":" ||
			in[3].kind != rsTokIdent || in[3].text != "item" {
			return "", false
		}
		return in[1].text, true
	}

	if itemVar, ok := matchItemRep(toks); ok {
		return rsPassMacroItems, itemVar, true
	}

	if len(toks) == 6 &&
		toks[0].kind == rsTokPunct && toks[0].text == "#" &&
		toks[1].kind == rsTokPunct && toks[1].text == "!" &&
		toks[2].kind == rsTokGroup && toks[2].delim == '[' {
		meta := toks[2].children
		if len(meta) == 4 &&
			meta[0].kind == rsTokPunct && meta[0].text == "$" &&
			meta[1].kind == rsTokIdent &&
			meta[2].kind == rsTokPunct && meta[2].text == ":" &&
			meta[3].kind == rsTokIdent && meta[3].text == "meta" {
			if itemVar, ok := matchItemRep(toks[3:]); ok && itemVar != meta[1].text {
				return rsPassMacroMetaItems, itemVar, true
			}
		}
	}

	return 0, "", false
}

func matchPassMacroTranscriber(toks []rsMacroTok, itemVar string) bool {
	if len(toks) != 3 {
		return false
	}
	if toks[0].kind != rsTokPunct || toks[0].text != "$" {
		return false
	}
	if toks[1].kind != rsTokGroup || toks[1].delim != '(' {
		return false
	}
	if toks[2].kind != rsTokPunct || toks[2].text != "*" {
		return false
	}

	body := toks[1].children
	i := 0
	for i+1 < len(body) && body[i].kind == rsTokPunct && body[i].text == "#" && body[i+1].kind == rsTokGroup && body[i+1].delim == '[' {
		if !isPassMacroAllowedAttrTokens(body[i+1].children) {
			return false
		}
		i += 2
	}
	if len(body)-i != 2 {
		return false
	}
	return body[i].kind == rsTokPunct && body[i].text == "$" &&
		body[i+1].kind == rsTokIdent && body[i+1].text == itemVar
}

// isPassMacroAllowedAttrTokens reports whether the tokens inside a `#[...]`
// attribute emitted by a pass-through macro are only `cfg(...)`, doc
// attributes (`doc = ...`, `doc(...)`), or doc-only `cfg_attr(...)`.
func isPassMacroAllowedAttrTokens(toks []rsMacroTok) bool {
	if isRustDocAttrTokens(toks) {
		return true
	}
	if len(toks) >= 2 && toks[0].kind == rsTokPunct && toks[0].text == ":" && toks[1].kind == rsTokPunct && toks[1].text == ":" {
		toks = toks[2:]
	}
	if len(toks) >= 3 &&
		toks[0].kind == rsTokIdent && (toks[0].text == "core" || toks[0].text == "std") &&
		toks[1].kind == rsTokPunct && toks[1].text == ":" &&
		toks[2].kind == rsTokPunct && toks[2].text == ":" {
		toks = toks[3:]
	}
	return len(toks) == 2 &&
		toks[0].kind == rsTokIdent && toks[0].text == "cfg" &&
		toks[1].kind == rsTokGroup && toks[1].delim == '('
}

func stripOuterDelim(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 2 {
		return "", false
	}
	open := s[0]
	var want byte
	switch open {
	case '(':
		want = ')'
	case '[':
		want = ']'
	case '{':
		want = '}'
	default:
		return "", false
	}
	if s[len(s)-1] != want {
		return "", false
	}
	return s[1 : len(s)-1], true
}

type rsTokKind uint8

const (
	rsTokIdent rsTokKind = iota + 1
	rsTokPunct
	rsTokLiteral
	rsTokGroup
)

type rsMacroTok struct {
	kind     rsTokKind
	text     string
	delim    byte
	children []rsMacroTok
}

// lexRsMacroTokens lexes the inside of a Rust macro matcher or transcriber
// into nested token trees, rejecting unterminated constructs.
func lexRsMacroTokens(s string) ([]rsMacroTok, bool) {
	i := 0
	var parse func(closeDelim byte) ([]rsMacroTok, bool)
	parse = func(closeDelim byte) ([]rsMacroTok, bool) {
		var toks []rsMacroTok
		for i < len(s) {
			next, ok := skipRsWSAndComments(s, i)
			if !ok {
				return nil, false
			}
			i = next
			if i >= len(s) {
				break
			}
			ch := s[i]
			if closeDelim != 0 && ch == closeDelim {
				i++
				return toks, true
			}
			switch ch {
			case '(', '[', '{':
				var end byte
				switch ch {
				case '(':
					end = ')'
				case '[':
					end = ']'
				case '{':
					end = '}'
				}
				i++
				children, ok := parse(end)
				if !ok {
					return nil, false
				}
				toks = append(toks, rsMacroTok{
					kind:     rsTokGroup,
					delim:    ch,
					children: children,
				})
			case ')', ']', '}':
				return nil, false
			case '"':
				end, ok := scanRsString(s, i)
				if !ok {
					return nil, false
				}
				toks = append(toks, rsMacroTok{kind: rsTokLiteral, text: s[i:end]})
				i = end
			case '\'':
				end, isIdentOrChar, ok := scanRsQuoteOrLifetime(s, i)
				if !ok {
					return nil, false
				}
				toks = append(toks, rsMacroTok{kind: isIdentOrChar, text: s[i:end]})
				i = end
			default:
				if isRsIdentStart(ch) {
					if end, ok := scanRsPrefixedString(s, i); ok {
						toks = append(toks, rsMacroTok{kind: rsTokLiteral, text: s[i:end]})
						i = end
						continue
					}
					start := i
					i++
					for i < len(s) && isRsIdentCont(s[i]) {
						i++
					}
					toks = append(toks, rsMacroTok{kind: rsTokIdent, text: s[start:i]})
					continue
				}
				if ch >= '0' && ch <= '9' {
					start := i
					i++
					for i < len(s) && isRsIdentCont(s[i]) {
						i++
					}
					toks = append(toks, rsMacroTok{kind: rsTokLiteral, text: s[start:i]})
					continue
				}
				toks = append(toks, rsMacroTok{kind: rsTokPunct, text: s[i : i+1]})
				i++
			}
		}
		if closeDelim != 0 {
			return nil, false
		}
		return toks, true
	}
	return parse(0)
}

func skipRsWSAndComments(s string, i int) (int, bool) {
	for i < len(s) {
		ch := s[i]
		if ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' {
			i++
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '/' {
			i += 2
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if ch == '/' && i+1 < len(s) && s[i+1] == '*' {
			i += 2
			depth := 1
			for i < len(s) && depth > 0 {
				if s[i] == '/' && i+1 < len(s) && s[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if s[i] == '*' && i+1 < len(s) && s[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			if depth != 0 {
				return 0, false
			}
			continue
		}
		break
	}
	return i, true
}

func scanRsString(s string, start int) (int, bool) {
	i := start + 1
	for i < len(s) {
		if s[i] == '\\' {
			i += 2
			continue
		}
		if s[i] == '"' {
			return i + 1, true
		}
		i++
	}
	return 0, false
}

func scanRsPrefixedString(s string, start int) (int, bool) {
	i := start
	raw := false
	switch s[i] {
	case 'r':
		raw = true
		i++
	case 'b':
		i++
		if i < len(s) && s[i] == 'r' {
			raw = true
			i++
		}
	case 'c':
		i++
		if i < len(s) && s[i] == 'r' {
			raw = true
			i++
		}
	default:
		return 0, false
	}
	if !raw {
		if i < len(s) && s[i] == '"' {
			return scanRsString(s, i)
		}
		return 0, false
	}
	hashes := 0
	for i < len(s) && s[i] == '#' {
		hashes++
		i++
	}
	if i >= len(s) || s[i] != '"' {
		return 0, false
	}
	closing := `"` + strings.Repeat("#", hashes)
	idx := strings.Index(s[i+1:], closing)
	if idx < 0 {
		return 0, false
	}
	return i + 1 + idx + len(closing), true
}

func scanRsQuoteOrLifetime(s string, start int) (int, rsTokKind, bool) {
	i := start + 1
	if i >= len(s) {
		return 0, 0, false
	}
	if s[i] == '\\' {
		j := i + 1
		if j >= len(s) {
			return 0, 0, false
		}
		j++
		for j < len(s) && s[j] != '\'' {
			j++
		}
		if j >= len(s) {
			return 0, 0, false
		}
		return j + 1, rsTokLiteral, true
	}
	if isRsIdentStart(s[i]) {
		j := i + 1
		for j < len(s) && isRsIdentCont(s[j]) {
			j++
		}
		if j < len(s) && s[j] == '\'' {
			return j + 1, rsTokLiteral, true
		}
		return j, rsTokIdent, true
	}
	if i+1 < len(s) && s[i+1] == '\'' {
		return i + 2, rsTokLiteral, true
	}
	return 0, 0, false
}

func isRsIdentStart(ch byte) bool {
	return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
}

func isRsIdentCont(ch byte) bool {
	return isRsIdentStart(ch) || (ch >= '0' && ch <= '9')
}

// stripLeadingInnerAttr skips leading whitespace/comments and a single
// balanced `#![...]` inner attribute at the start of src, verifying it
// parses as a valid inner_attribute_item.
func stripLeadingInnerAttr(src []byte, lang *gotreesitter.Language) (int, bool) {
	s := string(src)
	i, ok := skipRsWSAndComments(s, 0)
	if !ok || i+3 >= len(s) || s[i] != '#' || s[i+1] != '!' || s[i+2] != '[' {
		return 0, false
	}
	start := i
	i += 3
	depth := 1
	for i < len(s) && depth > 0 {
		next, ok := skipRsWSAndComments(s, i)
		if !ok {
			return 0, false
		}
		i = next
		if i >= len(s) {
			return 0, false
		}
		ch := s[i]
		switch ch {
		case '[':
			depth++
			i++
		case ']':
			depth--
			i++
		case '"':
			end, ok := scanRsString(s, i)
			if !ok {
				return 0, false
			}
			i = end
		default:
			if isRsIdentStart(ch) {
				if end, ok := scanRsPrefixedString(s, i); ok {
					i = end
					continue
				}
			}
			i++
		}
	}
	if depth != 0 {
		return 0, false
	}
	attrSrc := src[start:i]
	tree, err := gotreesitter.NewParser(lang).Parse(attrSrc)
	if err != nil || tree.RootNode() == nil || tree.RootNode().HasError() {
		return 0, false
	}
	root := tree.RootNode()
	if root.NamedChildCount() != 1 || root.NamedChild(0).Type(lang) != "inner_attribute_item" {
		return 0, false
	}
	return i, true
}

func isValidRsMacroItemNode(t string) bool {
	switch t {
	case "line_comment", "block_comment", "attribute_item",
		"mod_item", "use_declaration", "extern_crate_declaration",
		"function_item", "function_signature_item",
		"struct_item", "enum_item", "union_item", "trait_item", "type_item",
		"const_item", "static_item", "impl_item", "foreign_mod_item",
		"macro_definition", "macro_invocation", "empty_statement":
		return true
	default:
		return false
	}
}

// ensureModMacrosExpanded lazily expands pass-through item-level macro
// invocations inside m up to maxRsMacroDepth rounds.
func (l *libraryLookup) ensureModMacrosExpanded(m *rsMod) bool {
	if m.macrosExpanded {
		return m.macrosUnknown
	}
	m.macrosExpanded = true

	if len(m.macroInvocs) == 0 {
		return false
	}

	pass, unk := l.loadPassMacros(m.crate)
	if unk {
		m.macrosUnknown = true
		return true
	}
	if len(pass) == 0 {
		return false
	}

	lang := rsLanguage()
	queue := m.macroInvocs
	for range maxRsMacroDepth {
		if len(queue) == 0 {
			return false
		}
		var nextQueue []rsMacroInvoc
		for _, inv := range queue {
			pm, ok := pass[inv.name]
			if !ok {
				continue
			}
			shadowed, sUnk := l.isPassMacroShadowed(m, inv.name, pm.defKey)
			if sUnk {
				m.macrosUnknown = true
				return true
			}
			if shadowed {
				continue
			}
			bodyStart := inv.body.StartByte()
			bodyEnd := inv.body.EndByte()
			if bodyEnd-bodyStart < 2 {
				continue
			}
			if _, ok := stripOuterDelim(string(inv.src[bodyStart:bodyEnd])); !ok {
				continue
			}
			innerSrc := inv.src[bodyStart+1 : bodyEnd-1]
			innerBase := inv.baseByte + bodyStart + 1

			if pm.kind == rsPassMacroMetaItems {
				skip, ok := stripLeadingInnerAttr(innerSrc, lang)
				if !ok {
					continue
				}
				innerSrc = innerSrc[skip:]
				innerBase += uint32(skip)
			}

			tree, err := gotreesitter.NewParser(lang).Parse(innerSrc)
			if err != nil || tree.RootNode() == nil || tree.RootNode().HasError() {
				continue
			}
			root := tree.RootNode()
			valid := true
			for i := 0; i < root.NamedChildCount(); i++ {
				if !isValidRsMacroItemNode(root.NamedChild(i).Type(lang)) {
					valid = false
					break
				}
			}
			if !valid {
				continue
			}

			nested := indexRsBlock(m, root, innerSrc, innerBase, true)
			nextQueue = append(nextQueue, nested...)
		}
		queue = nextQueue
	}

	if len(queue) > 0 {
		m.macrosUnknown = true
		return true
	}
	return false
}

// loadSubmod resolves and caches the child module declared by decl in m,
// creating a fresh rsMod instance over the cached parsed syntax so each
// mount keeps its own parent chain.
func (l *libraryLookup) loadSubmod(m *rsMod, decl rsDecl) (*rsMod, bool) {
	key := strconv.FormatUint(uint64(decl.baseByte+decl.node.StartByte()), 10)
	if cached, ok := m.loaded[key]; ok {
		return cached.mod, cached.unknown
	}

	lang := rsLanguage()
	if decl.condPath {
		m.loaded[key] = rsSubmodResult{unknown: true}
		return nil, true
	}

	if body := decl.node.ChildByFieldName("body", lang); body != nil {
		dir := path.Join(m.dir, decl.name)
		sub, capHit := l.buildRsMod(m.crate, m.rel, m.fileSrc, m, decl.name, dir, dir, body, decl.src, decl.baseByte)
		if capHit {
			return nil, true
		}
		sub.fileMountsUnknown = m.fileMountsUnknown || decl.hasPath
		m.loaded[key] = rsSubmodResult{mod: sub}
		return sub, false
	}

	if m.fileMountsUnknown {
		m.loaded[key] = rsSubmodResult{unknown: true}
		return nil, true
	}

	mountFile := func(pf *rsParsedFile, explicitPath bool) (*rsMod, bool) {
		for anc := m; anc != nil; anc = anc.parent {
			if anc.rel == pf.rel {
				m.loaded[key] = rsSubmodResult{unknown: true}
				return nil, true
			}
		}
		pathBase := path.Dir(pf.rel)
		dir := pathBase
		if !explicitPath && pf.rel != m.crate.root && path.Base(pf.rel) != "mod.rs" {
			dir = strings.TrimSuffix(pf.rel, ".rs")
		}
		sub, capHit := l.buildRsMod(m.crate, pf.rel, pf.src, m, decl.name, dir, pathBase, pf.root, pf.src, 0)
		if capHit {
			return nil, true
		}
		m.loaded[key] = rsSubmodResult{mod: sub}
		return sub, false
	}

	if decl.hasPath {
		rel := cleanCrateRelPath(path.Join(m.pathBase, decl.pathAttr))
		if rel == "" {
			m.loaded[key] = rsSubmodResult{unknown: true}
			return nil, true
		}
		pf, exists, capHit := l.loadRsParsedFile(m.crate, rel)
		if capHit {
			return nil, true
		}
		if pf == nil {
			m.loaded[key] = rsSubmodResult{unknown: exists}
			return nil, exists
		}
		return mountFile(pf, true)
	}

	for _, cand := range []string{
		path.Join(m.dir, decl.name+".rs"),
		path.Join(m.dir, decl.name, "mod.rs"),
	} {
		pf, exists, capHit := l.loadRsParsedFile(m.crate, cand)
		if capHit {
			return nil, true
		}
		if pf != nil {
			return mountFile(pf, false)
		}
		if exists {
			m.loaded[key] = rsSubmodResult{unknown: true}
			return nil, true
		}
	}

	m.loaded[key] = rsSubmodResult{}
	return nil, false
}

// resolveRsPath resolves segs starting from module m (without use-relative
// self/super/crate handling on the first segment unless routed through
// resolveUsePath).
func (l *libraryLookup) resolveRsPath(m *rsMod, segs []string, pubOnly bool, wantNS rsNS, depth int, visiting map[rsVisitKey]bool) ([]rsTarget, bool) {
	if len(segs) == 0 || depth > maxRsHops {
		return nil, depth > maxRsHops
	}

	if len(segs) == 1 {
		return l.resolveInMod(m, segs[0], pubOnly, wantNS, depth, visiting, nil)
	}

	firstTargets, unknown := l.resolveInMod(m, segs[0], pubOnly, rsNSType, depth, visiting, nil)
	if unknown {
		return nil, true
	}

	type modStep struct {
		mod     *rsMod
		pubOnly bool
	}
	var nextMods []modStep
	seenMod := map[string]bool{}
	seenBinding := map[string]bool{}
	var out []rsTarget
	outIdx := map[string]int{}
	addOut := func(rt rsTarget) {
		k := rt.key()
		if i, ok := outIdx[k]; ok {
			out[i].ns |= rt.ns
			return
		}
		outIdx[k] = len(out)
		out = append(out, rt)
	}
	for _, ft := range firstTargets {
		sub, nextPubOnly, unk := l.targetSubmod(ft, pubOnly)
		if unk {
			return nil, true
		}
		if sub != nil {
			mk := rsModKey(sub)
			seenBinding["mod:"+mk] = true
			if !seenMod[mk] {
				seenMod[mk] = true
				nextMods = append(nextMods, modStep{mod: sub, pubOnly: nextPubOnly})
			}
			continue
		}
		seenBinding["item:"+ft.key()] = true
		if len(segs) == 2 && ft.resolvedMod == nil && ft.decl.kind == "enum_item" {
			if pubOnly && !ft.decl.isPub {
				continue
			}
			vns := rsEnumVariantNS(ft.decl.node, ft.decl.src, segs[1])
			if ns := vns & wantNS; ns != 0 {
				addOut(rsTarget{
					decl:         ft.decl,
					fromEnumGlob: true,
					ns:           ns,
				})
			}
		}
	}
	if len(seenBinding) > 1 || len(nextMods) > 1 {
		return nil, true
	}

	for _, nm := range nextMods {
		res, unk := l.resolveRsPath(nm.mod, segs[1:], nm.pubOnly, wantNS, depth+1, visiting)
		if unk {
			return nil, true
		}
		for _, rt := range res {
			addOut(rt)
		}
	}

	return out, false
}

// targetSubmod converts a resolved module or extern crate target into its
// *rsMod, returning pubOnly=true when crossing crate boundaries.
func (l *libraryLookup) targetSubmod(t rsTarget, pubOnly bool) (*rsMod, bool, bool) {
	if t.resolvedMod != nil {
		return t.resolvedMod, pubOnly || t.crossCrate, false
	}
	switch t.decl.kind {
	case "mod_item":
		sub, unk := l.loadSubmod(t.decl.mod, t.decl)
		return sub, pubOnly, unk
	case "extern_crate_declaration":
		cr, unk := l.resolveCrossCrate(t.decl.mod.crate, t.decl.externCrate)
		if unk {
			return nil, true, true
		}
		if cr == nil {
			return nil, true, false
		}
		rootMod, capHit := l.loadCrateRootMod(cr)
		if capHit {
			return nil, true, true
		}
		if rootMod == nil {
			return nil, true, false
		}
		return rootMod, true, false
	default:
		return nil, pubOnly, false
	}
}

// resolveInMod resolves a single name inside module m using Rust's two
// namespaces: direct declarations, explicit use declarations (classified in
// both namespaces, shadowing globs only in the namespaces they bind, with an
// unclassifiable explicit use returning unknown), and pub use * globs for any
// requested namespace not yet explicitly bound.
//
// exclude is the use declaration whose own path is being resolved, or nil.
// It is skipped, in every lookup made for that path (each segment, the
// globs followed and the globs' own paths): an import never resolves its
// path through itself. In
// `mod layer; pub use layer::layer;` the segment `layer` is looked up in
// the type namespace, where the import binds either nothing (its target is
// a fn) or a clash with the module that the compiler rejects (E0255), so
// the module is the only binding left. That holds against declarations and
// other explicit imports, which would clash with the import, but not against
// globs: the import shadows them only in the namespaces it binds, which is
// what resolving it would tell. So when the import was skipped and a glob
// answers, the name is unknown. The exclusion ends where another
// explicit import's path is resolved, which gets its own exclusion instead,
// so a longer cycle (the path goes through a second explicit import that
// leads back to the first) still ends as unknown.
func (l *libraryLookup) resolveInMod(m *rsMod, name string, pubOnly bool, wantNS rsNS, depth int, visiting map[rsVisitKey]bool, exclude *rsUseEntry) ([]rsTarget, bool) {
	if depth > maxRsHops {
		return nil, true
	}
	if l.ensureModMacrosExpanded(m) {
		return nil, true
	}
	vk := rsVisitKey{
		modKey:  rsModKey(m),
		name:    name,
		pubOnly: pubOnly,
		wantNS:  wantNS,
		exclude: exclude,
	}
	if visiting[vk] {
		return nil, false
	}
	visiting[vk] = true
	defer delete(visiting, vk)

	var out []rsTarget
	outIdx := map[string]int{}
	var explicitNS rsNS
	add := func(t rsTarget) {
		k := t.key()
		if i, ok := outIdx[k]; ok {
			out[i].ns |= t.ns
			return
		}
		outIdx[k] = len(out)
		out = append(out, t)
	}

	for _, d := range m.decls[name] {
		if pubOnly && !d.isPub {
			continue
		}
		dns := rsDeclNS(d)
		explicitNS |= dns
		if dns&wantNS != 0 {
			add(rsTarget{decl: d, ns: dns})
		}
	}

	skippedExclude := false
	for i := range m.uses[name] {
		u := &m.uses[name][i]
		if u == exclude {
			skippedExclude = true

			continue
		}
		if pubOnly && !u.isPub {
			continue
		}

		res, unk := l.resolveUsePath(u.mod, u.segments, u.leading, u.isPub, rsNSBoth, depth+1, visiting, u)
		if unk {
			return nil, true
		}
		if len(res) == 0 {
			return nil, true
		}
		for _, rt := range res {
			explicitNS |= rt.ns
			if rt.ns&wantNS != 0 {
				add(rt)
			}
		}
	}

	needNS := wantNS &^ explicitNS
	if needNS == 0 {
		return out, false
	}

	fromGlob := false
	for _, g := range m.globs {
		if pubOnly && !g.isPub {
			continue
		}
		globTargets, unk := l.resolveUsePath(g.mod, g.segments, g.leading, false, rsNSType, depth+1, visiting, exclude)
		if unk {
			return nil, true
		}
		var mods []*rsMod
		seenMod := map[string]bool{}
		var enums []rsTarget
		seenEnum := map[string]bool{}
		for _, t := range globTargets {
			if t.resolvedMod == nil && t.decl.kind == "enum_item" {
				if g.isPub && !t.decl.isPub {
					continue
				}
				ek := t.key()
				if !seenEnum[ek] {
					seenEnum[ek] = true
					enums = append(enums, t)
				}
				continue
			}
			sub, _, unk := l.targetSubmod(t, g.isPub)
			if unk {
				return nil, true
			}
			if sub == nil {
				continue
			}
			mk := rsModKey(sub)
			if !seenMod[mk] {
				seenMod[mk] = true
				mods = append(mods, sub)
			}
		}
		if len(mods)+len(enums) > 1 {
			return nil, true
		}
		if len(mods) == 1 {
			res, unk := l.resolveInMod(mods[0], name, true, needNS, depth+1, visiting, exclude)
			if unk {
				return nil, true
			}
			for _, rt := range res {
				if ns := rt.ns & needNS; ns != 0 {
					rt.ns = ns
					add(rt)
					fromGlob = true
				}
			}
		} else if len(enums) == 1 {
			vns := rsEnumVariantNS(enums[0].decl.node, enums[0].decl.src, name)
			if ns := vns & needNS; ns != 0 {
				add(rsTarget{
					decl:         enums[0].decl,
					fromEnumGlob: true,
					ns:           ns,
				})
				fromGlob = true
			}
		}
	}

	// The skipped import shadows globs in the namespaces it binds, which
	// resolving it is what would tell. A glob answering here may be the very
	// binding the import hides, so the name is unknown.
	if skippedExclude && fromGlob {
		return nil, true
	}

	return out, false
}

// resolveUsePath resolves a path appearing inside a use declaration or
// inherent impl type in module m.
func (l *libraryLookup) resolveUsePath(m *rsMod, segs []string, leading, fromPubUse bool, wantNS rsNS, depth int, visiting map[rsVisitKey]bool, excludeUse *rsUseEntry) ([]rsTarget, bool) {
	if len(segs) == 0 || depth > maxRsHops {
		return nil, depth > maxRsHops
	}
	if l.ensureModMacrosExpanded(m) {
		return nil, true
	}
	root := m
	for root.parent != nil {
		root = root.parent
	}
	if root != m && l.ensureModMacrosExpanded(root) {
		return nil, true
	}

	rootMod, rest, startCross, ok := l.useStart(m, segs, leading, excludeUse)
	if !ok {
		return nil, false
	}
	if startCross {
		cr, unk := l.resolveCrossCrate(m.crate, segs[0])
		if unk {
			return nil, true
		}
		if cr == nil {
			return nil, false
		}
		crRootMod, capHit := l.loadCrateRootMod(cr)
		if capHit {
			return nil, true
		}
		if crRootMod == nil {
			return nil, false
		}
		if len(rest) == 0 {
			if wantNS&rsNSType == 0 {
				return nil, false
			}
			return []rsTarget{{resolvedMod: crRootMod, crossCrate: true, ns: rsNSType}}, false
		}
		return l.resolveRsPath(crRootMod, rest, true, wantNS, depth+1, visiting)
	}

	if len(rest) == 0 {
		if wantNS&rsNSType != 0 {
			return []rsTarget{{resolvedMod: rootMod, ns: rsNSType}}, false
		}
		return nil, false
	}

	// Same-crate use paths may traverse private modules (e.g. `mod a; pub use a::b::item;`),
	// while the final item of a `pub use` must be `pub` (and anything past a cross-crate
	// hop must be `pub`).
	type modStep struct {
		mod     *rsMod
		pubOnly bool
	}
	cur := []modStep{{mod: rootMod, pubOnly: false}}
	var out []rsTarget
	outIdx := map[string]int{}
	addOut := func(rt rsTarget) {
		k := rt.key()
		if i, ok := outIdx[k]; ok {
			out[i].ns |= rt.ns
			return
		}
		outIdx[k] = len(out)
		out = append(out, rt)
	}
	last := rest[len(rest)-1]
	for i := range len(rest) - 1 {
		var next []modStep
		seenMod := map[string]bool{}
		isBeforeLast := i == len(rest)-2
		for _, step := range cur {
			targets, unk := l.resolveInMod(step.mod, rest[i], step.pubOnly, rsNSType, depth+1+i, visiting, excludeUse)
			if unk {
				return nil, true
			}
			seenBinding := map[string]bool{}
			for _, t := range targets {
				sub, nextPub, unk := l.targetSubmod(t, step.pubOnly)
				if unk {
					return nil, true
				}
				if sub != nil {
					mk := rsModKey(sub)
					seenBinding["mod:"+mk] = true
					if !seenMod[mk] {
						seenMod[mk] = true
						next = append(next, modStep{mod: sub, pubOnly: nextPub})
					}
					continue
				}
				seenBinding["item:"+t.key()] = true
				if isBeforeLast && t.resolvedMod == nil && t.decl.kind == "enum_item" {
					if (fromPubUse || step.pubOnly) && !t.decl.isPub {
						continue
					}
					vns := rsEnumVariantNS(t.decl.node, t.decl.src, last)
					if ns := vns & wantNS; ns != 0 {
						addOut(rsTarget{
							decl:         t.decl,
							fromEnumGlob: true,
							ns:           ns,
						})
					}
				}
			}
			if len(seenBinding) > 1 {
				return nil, true
			}
		}
		if len(next) > 1 {
			return nil, true
		}
		cur = next
		if len(cur) == 0 {
			return out, false
		}
	}

	for _, step := range cur {
		res, unk := l.resolveInMod(step.mod, last, fromPubUse || step.pubOnly, wantNS, depth+len(rest), visiting, excludeUse)
		if unk {
			return nil, true
		}
		for _, rt := range res {
			addOut(rt)
		}
	}

	return out, false
}

func hasOtherUse(m *rsMod, name string, exclude *rsUseEntry) bool {
	entries := m.uses[name]
	for i := range entries {
		if &entries[i] != exclude {
			return true
		}
	}
	return false
}

// useStart determines the starting module or cross-crate root for a use path.
func (l *libraryLookup) useStart(m *rsMod, segs []string, leading bool, excludeUse *rsUseEntry) (rootMod *rsMod, rest []string, crossCrate, ok bool) {
	first := segs[0]
	switch {
	case first == "self" && !leading:
		return m, segs[1:], false, true

	case first == "super" && !leading:
		cur := m
		i := 0
		for i < len(segs) && segs[i] == "super" {
			if cur.parent == nil {
				return nil, nil, false, false
			}
			cur = cur.parent
			i++
		}
		return cur, segs[i:], false, true

	case first == "crate" && !leading:
		root := m
		for root.parent != nil {
			root = root.parent
		}
		return root, segs[1:], false, true

	case leading:
		if m.crate.selfNames[first] {
			root := m
			for root.parent != nil {
				root = root.parent
			}
			return root, segs[1:], false, true
		}
		return nil, segs[1:], true, true

	default:
		if m.parent == nil || m.crate.edition == "2015" {
			// In crate root (or edition 2015), unprefixed use paths may name a local item or crate.
			if len(m.decls[first]) > 0 || hasOtherUse(m, first, excludeUse) {
				return m, segs, false, true
			}
			root := m
			for root.parent != nil {
				root = root.parent
			}
			if root != m && len(root.decls[first]) > 0 {
				return root, segs, false, true
			}
		}
		if len(m.decls[first]) > 0 || hasOtherUse(m, first, excludeUse) {
			return m, segs, false, true
		}
		if manifest.IsModernRustEdition(m.crate.edition) && l.hasCrossCrate(m.crate, first) {
			return nil, segs[1:], true, true
		}
		return m, segs, false, true
	}
}

func (l *libraryLookup) hasCrossCrate(cr *rsCrate, ident string) bool {
	if manifest.RustStdCrates[ident] {
		return false
	}
	if _, ok := cr.deps[ident]; ok {
		return true
	}
	if cr.lockPkg == nil {
		return false
	}
	for _, entry := range cr.lockPkg.Dependencies {
		name, _, _ := manifest.ParseCargoLockDep(entry)
		if manifest.RustCrateIdent(name) == ident {
			return true
		}
	}
	return false
}

// resolveCrossCrate resolves ident referenced inside cr through cr's
// Cargo.toml deps and Cargo.lock dependency edges. It distinguishes an
// inactive dependency absent from Cargo.lock (nil, false) from an active
// dependency that cannot be loaded from $CARGO_HOME or is non-crates.io
// (nil, true).
func (l *libraryLookup) resolveCrossCrate(cr *rsCrate, ident string) (*rsCrate, bool) {
	if manifest.RustStdCrates[ident] {
		return nil, false
	}

	pkgName, inToml := cr.deps[ident]
	if inToml {
		if pkgName == "" {
			return nil, true
		}
	} else if cr.lockPkg != nil {
		var matches []string
		for _, entry := range cr.lockPkg.Dependencies {
			name, _, _ := manifest.ParseCargoLockDep(entry)
			if manifest.RustCrateIdent(name) == ident && !slices.Contains(matches, name) {
				matches = append(matches, name)
			}
		}
		if len(matches) == 0 {
			return nil, false
		}
		if len(matches) > 1 {
			return nil, true
		}
		pkgName = matches[0]
	} else {
		return nil, false
	}

	if cr.lockPkg == nil {
		return nil, false
	}
	hasEdge := false
	for _, entry := range cr.lockPkg.Dependencies {
		name, _, _ := manifest.ParseCargoLockDep(entry)
		if name == pkgName {
			hasEdge = true
			break
		}
	}
	if !hasEdge {
		// Inactive optional or target-specific dependency not in Cargo.lock.
		return nil, false
	}

	lockPkg := resolveCargoLockDep(cr.lock, cr.lockPkg, pkgName)
	if lockPkg == nil {
		return nil, true
	}
	loaded := l.loadRsCrate(cr.lock, lockPkg)
	if loaded == nil {
		return nil, true
	}
	return loaded, false
}

// collectRsUse expands a Rust use tree into m.uses and m.globs.
func collectRsUse(m *rsMod, n *node, prefix []string, leading, isPub bool, lang *gotreesitter.Language, src []byte) {
	if n == nil {
		return
	}
	switch n.Type(lang) {
	case "identifier", "type_identifier":
		name := n.Text(src)
		segs := append(slices.Clone(prefix), name)
		m.uses[name] = append(m.uses[name], rsUseEntry{
			mod:      m,
			segments: segs,
			leading:  leading,
			isPub:    isPub,
		})

	case "self":
		if len(prefix) > 0 {
			name := prefix[len(prefix)-1]
			m.uses[name] = append(m.uses[name], rsUseEntry{
				mod:      m,
				segments: slices.Clone(prefix),
				leading:  leading,
				isPub:    isPub,
			})
		}

	case "scoped_identifier", "scoped_type_identifier":
		ps, lead, ok := imports.RustPathSegments(n, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		if len(segs) > 1 && segs[len(segs)-1] == "self" {
			segs = segs[:len(segs)-1]
		}
		name := segs[len(segs)-1]
		m.uses[name] = append(m.uses[name], rsUseEntry{
			mod:      m,
			segments: segs,
			leading:  leading || lead,
			isPub:    isPub,
		})

	case "use_as_clause":
		aliasNode := n.ChildByFieldName("alias", lang)
		pathNode := n.ChildByFieldName("path", lang)
		if aliasNode == nil || pathNode == nil {
			return
		}
		alias := aliasNode.Text(src)
		if alias == "_" {
			return
		}
		if pathNode.Type(lang) == "self" {
			if len(prefix) > 0 {
				m.uses[alias] = append(m.uses[alias], rsUseEntry{
					mod:      m,
					segments: slices.Clone(prefix),
					leading:  leading,
					isPub:    isPub,
				})
			}
			return
		}
		ps, lead, ok := imports.RustPathSegments(pathNode, lang, src)
		if !ok || len(ps) == 0 {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		m.uses[alias] = append(m.uses[alias], rsUseEntry{
			mod:      m,
			segments: segs,
			leading:  leading || lead,
			isPub:    isPub,
		})

	case "use_list":
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if !c.IsExtra() {
				collectRsUse(m, c, prefix, leading, isPub, lang, src)
			}
		}

	case "scoped_use_list":
		list := n.ChildByFieldName("list", lang)
		if list == nil {
			return
		}
		p := n.ChildByFieldName("path", lang)
		if p == nil {
			collectRsUse(m, list, prefix, true, isPub, lang, src)
			return
		}
		ps, lead, ok := imports.RustPathSegments(p, lang, src)
		if !ok {
			return
		}
		segs := append(slices.Clone(prefix), ps...)
		collectRsUse(m, list, segs, leading || lead, isPub, lang, src)

	case "use_wildcard":
		segs := slices.Clone(prefix)
		lead := leading
		for i := 0; i < n.NamedChildCount(); i++ {
			c := n.NamedChild(i)
			if c.IsExtra() {
				continue
			}
			ps, pLead, ok := imports.RustPathSegments(c, lang, src)
			if ok {
				segs = append(segs, ps...)
				lead = lead || pLead
			}
			break
		}
		if len(segs) > 0 {
			m.globs = append(m.globs, rsUseEntry{
				mod:      m,
				segments: segs,
				leading:  lead,
				wildcard: true,
				isPub:    isPub,
			})
		}
	}
}

// isRustPub reports whether item n has an unrestricted `pub` visibility
// modifier (rejecting `pub(crate)`, `pub(super)`, `pub(in ...)`).
func isRustPub(n *node, lang *gotreesitter.Language, src []byte) bool {
	for i := 0; i < n.ChildCount(); i++ {
		c := n.Child(i)
		if c.Type(lang) == "visibility_modifier" {
			return strings.TrimSpace(c.Text(src)) == "pub"
		}
	}
	return false
}

// isOuterDocComment reports whether a comment node is an outer doc comment:
// `///` (not `////`) or `/**` (not `/***` and not `/**/`).
func isOuterDocComment(n *node, lang *gotreesitter.Language, src []byte) bool {
	t := n.Type(lang)
	text := n.Text(src)
	switch t {
	case "line_comment":
		return strings.HasPrefix(text, "///") && !strings.HasPrefix(text, "////")
	case "block_comment":
		return strings.HasPrefix(text, "/**") && !strings.HasPrefix(text, "/***") && text != "/**/"
	default:
		return false
	}
}

// isInnerDocComment reports whether a comment node is an inner doc comment
// (`//!` or `/*!`).
func isInnerDocComment(n *node, lang *gotreesitter.Language, src []byte) bool {
	t := n.Type(lang)
	text := n.Text(src)
	switch t {
	case "line_comment":
		return strings.HasPrefix(text, "//!")
	case "block_comment":
		return strings.HasPrefix(text, "/*!")
	default:
		return false
	}
}

// collectRsDocs returns the outer doc comments and outer attribute_items
// preceding item, skipping past plain `//` and `/* */` comments (which are
// returned separately in skipped so renderRsDecl can omit them).
func collectRsDocs(pending []*node, _ *node, lang *gotreesitter.Language, src []byte) (docs, skipped []*node) {
	firstKept := -1
	for i, c := range slices.Backward(pending) {
		ct := c.Type(lang)
		if ct == "attribute_item" || isOuterDocComment(c, lang, src) {
			firstKept = i
			continue
		}
		if (ct == "line_comment" || ct == "block_comment") && !isInnerDocComment(c, lang, src) {
			continue
		}
		break
	}
	if firstKept < 0 {
		return nil, nil
	}
	for _, c := range pending[firstKept:] {
		ct := c.Type(lang)
		if ct == "attribute_item" || isOuterDocComment(c, lang, src) {
			docs = append(docs, c)
		} else {
			skipped = append(skipped, c)
		}
	}
	return docs, skipped
}

// hasCfgTest reports whether any attribute in attrs is `#[cfg(test)]`.
func hasCfgTest(attrs []*node, lang *gotreesitter.Language, src []byte) bool {
	for _, a := range attrs {
		if a.Type(lang) != "attribute_item" {
			continue
		}
		text := strings.Join(strings.Fields(a.Text(src)), "")
		if text == "#[cfg(test)]" {
			return true
		}
	}
	return false
}

// hasMacroUseAttr reports whether attrs contains `#[macro_use]`.
func hasMacroUseAttr(attrs []*node, lang *gotreesitter.Language, src []byte) bool {
	for _, a := range attrs {
		if a.Type(lang) != "attribute_item" {
			continue
		}
		text := strings.Join(strings.Fields(a.Text(src)), "")
		if text == "#[macro_use]" {
			return true
		}
	}
	return false
}

// hasAnyCfgAttr reports whether attrs contains a `cfg` or `cfg_attr` attribute.
func hasAnyCfgAttr(attrs []*node, lang *gotreesitter.Language, src []byte) bool {
	for _, a := range attrs {
		if a.Type(lang) != "attribute_item" {
			continue
		}
		inner := strings.TrimSpace(a.Text(src))
		inner = strings.TrimPrefix(inner, "#[")
		inner = strings.TrimSuffix(inner, "]")
		inner = strings.TrimSpace(inner)
		inner = strings.TrimPrefix(inner, "::")
		for _, pfx := range []string{"core::", "std::"} {
			if rest, ok := strings.CutPrefix(inner, pfx); ok {
				inner = rest
				break
			}
		}
		end := 0
		for end < len(inner) && isRsIdentCont(inner[end]) {
			end++
		}
		name := inner[:end]
		if name == "cfg" || name == "cfg_attr" {
			return true
		}
	}
	return false
}

type rsParamKind uint8

const (
	rsParamLifetime rsParamKind = iota + 1
	rsParamType
	rsParamConst
)

type rsGenericParam struct {
	kind      rsParamKind
	name      string
	hasBounds bool
	unsized   bool
}

// parseRsTypeParams extracts the ordered list of generic parameters from a
// type_parameters node, returning ok=false for unrecognized parameter kinds.
// hasBounds is true when a parameter has any bound other than `?Sized`.
func parseRsTypeParams(tp *node, lang *gotreesitter.Language, src []byte) ([]rsGenericParam, bool) {
	if tp == nil {
		return nil, true
	}
	var out []rsGenericParam
	for i := 0; i < tp.NamedChildCount(); i++ {
		c := tp.NamedChild(i)
		switch c.Type(lang) {
		case "line_comment", "block_comment":
			continue
		case "lifetime_parameter":
			nameNode := c.ChildByFieldName("name", lang)
			if nameNode == nil {
				return nil, false
			}
			out = append(out, rsGenericParam{
				kind:      rsParamLifetime,
				name:      nameNode.Text(src),
				hasBounds: c.ChildByFieldName("bounds", lang) != nil,
			})
		case "type_parameter":
			nameNode := c.ChildByFieldName("name", lang)
			if nameNode == nil {
				return nil, false
			}
			hasBounds := false
			unsized := false
			if bounds := c.ChildByFieldName("bounds", lang); bounds != nil {
				for j := 0; j < bounds.NamedChildCount(); j++ {
					bc := bounds.NamedChild(j)
					bt := bc.Type(lang)
					if bt == "line_comment" || bt == "block_comment" {
						continue
					}
					if bt == "removed_trait_bound" && strings.Join(strings.Fields(bc.Text(src)), "") == "?Sized" {
						unsized = true
						continue
					}
					hasBounds = true
					break
				}
			}
			out = append(out, rsGenericParam{
				kind:      rsParamType,
				name:      nameNode.Text(src),
				hasBounds: hasBounds,
				unsized:   unsized,
			})
		case "const_parameter":
			nameNode := c.ChildByFieldName("name", lang)
			if nameNode == nil {
				return nil, false
			}
			out = append(out, rsGenericParam{
				kind: rsParamConst,
				name: nameNode.Text(src),
			})
		default:
			return nil, false
		}
	}
	return out, true
}

// implCoversAllInstances reports whether imp applies to every instance of
// target: no generics, or `impl<A, B> Type<A, B>` using the impl's own
// distinct parameters in order with no bounds (only `?Sized`) and no where clause.
func implCoversAllInstances(target rsDecl, imp rsImpl, lang *gotreesitter.Language) bool {
	for i := 0; i < target.node.NamedChildCount(); i++ {
		if target.node.NamedChild(i).Type(lang) == "where_clause" {
			return false
		}
	}
	for i := 0; i < imp.node.NamedChildCount(); i++ {
		if imp.node.NamedChild(i).Type(lang) == "where_clause" {
			return false
		}
	}
	targetParams, ok := parseRsTypeParams(target.node.ChildByFieldName("type_parameters", lang), lang, target.src)
	if !ok {
		return false
	}
	implParams, ok := parseRsTypeParams(imp.node.ChildByFieldName("type_parameters", lang), lang, imp.src)
	if !ok {
		return false
	}
	typeNode := imp.node.ChildByFieldName("type", lang)
	if typeNode == nil {
		return false
	}

	if len(targetParams) == 0 {
		return len(implParams) == 0 && typeNode.Type(lang) != "generic_type"
	}

	if typeNode.Type(lang) != "generic_type" || len(implParams) != len(targetParams) {
		return false
	}

	seenParams := map[string]bool{}
	for _, p := range implParams {
		if p.hasBounds || p.name == "'static" || p.name == "'_" || seenParams[p.name] {
			return false
		}
		seenParams[p.name] = true
	}

	typeArgs := typeNode.ChildByFieldName("type_arguments", lang)
	if typeArgs == nil {
		return false
	}
	var args []*node
	for i := 0; i < typeArgs.NamedChildCount(); i++ {
		c := typeArgs.NamedChild(i)
		if c.Type(lang) == "line_comment" || c.Type(lang) == "block_comment" {
			continue
		}
		args = append(args, c)
	}
	if len(args) != len(targetParams) {
		return false
	}

	used := map[string]bool{}
	for i, arg := range args {
		want := targetParams[i]
		ip := implParams[i]
		if ip.kind != want.kind {
			return false
		}
		if want.kind == rsParamType && want.unsized && !ip.unsized {
			return false
		}
		var gotName string
		switch want.kind {
		case rsParamLifetime:
			if arg.Type(lang) != "lifetime" {
				return false
			}
			gotName = arg.Text(imp.src)
		case rsParamType:
			if arg.Type(lang) != "type_identifier" {
				return false
			}
			gotName = arg.Text(imp.src)
		case rsParamConst:
			if arg.Type(lang) != "identifier" && arg.Type(lang) != "type_identifier" {
				return false
			}
			gotName = arg.Text(imp.src)
		default:
			return false
		}
		if gotName != ip.name || used[gotName] {
			return false
		}
		used[gotName] = true
	}
	return true
}

// extractPathAttr inspects outer attributes for `#[path = "..."]` or
// conditional `#[cfg_attr(..., path = "...")]`.
func extractPathAttr(attrs []*node, lang *gotreesitter.Language, src []byte) (val string, hasPath, condPath bool) {
	for _, a := range attrs {
		if a.Type(lang) != "attribute_item" {
			continue
		}
		inner := strings.TrimSpace(a.Text(src))
		inner = strings.TrimPrefix(inner, "#[")
		inner = strings.TrimSuffix(inner, "]")
		inner = strings.TrimSpace(inner)
		if strings.HasPrefix(inner, "cfg_attr") && strings.Contains(inner, "path") {
			condPath = true
			continue
		}
		if rest, ok := strings.CutPrefix(inner, "path"); ok {
			rest = strings.TrimSpace(rest)
			if rest, ok = strings.CutPrefix(rest, "="); ok {
				rest = strings.TrimSpace(rest)
				if s, ok := unquoteRustString(rest); ok {
					return s, true, condPath
				}
			}
		}
	}
	return "", false, condPath
}

// unquoteRustString decodes a plain or raw Rust string literal.
func unquoteRustString(s string) (string, bool) {
	if strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) && len(s) >= 2 {
		if u, err := strconv.Unquote(s); err == nil {
			return u, true
		}
		return "", false
	}
	if strings.HasPrefix(s, "r") {
		rest := s[1:]
		hashes := 0
		for strings.HasPrefix(rest, "#") {
			hashes++
			rest = rest[1:]
		}
		suffix := `"` + strings.Repeat("#", hashes)
		if strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, suffix) && len(rest) >= 1+len(suffix) {
			return rest[1 : len(rest)-len(suffix)], true
		}
	}
	return "", false
}

// rsEnumVariantNS classifies an enum variant name into Rust's namespaces.
// Every variant has a type-namespace binding (supporting brace expressions);
// unit and tuple variants also have a value-namespace binding.
func rsEnumVariantNS(enumNode *node, src []byte, name string) rsNS {
	lang := rsLanguage()
	body := enumNode.ChildByFieldName("body", lang)
	if body == nil {
		return 0
	}
	var ns rsNS
	for i := 0; i < body.NamedChildCount(); i++ {
		c := body.NamedChild(i)
		if c.Type(lang) != "enum_variant" {
			continue
		}
		if n := c.ChildByFieldName("name", lang); n == nil || n.Text(src) != name {
			continue
		}
		ns |= rsNSType
		if vb := c.ChildByFieldName("body", lang); vb == nil || vb.Type(lang) != "field_declaration_list" {
			ns |= rsNSValue
		}
	}
	return ns
}

// hasTraitMethod reports whether traitNode declares a method named name.
func hasTraitMethod(traitNode *node, src []byte, name string) bool {
	lang := rsLanguage()
	body := traitNode.ChildByFieldName("body", lang)
	if body == nil {
		return false
	}
	for i := 0; i < body.NamedChildCount(); i++ {
		c := body.NamedChild(i)
		switch c.Type(lang) {
		case "function_signature_item", "function_item":
			if n := c.ChildByFieldName("name", lang); n != nil && n.Text(src) == name {
				return true
			}
		}
	}
	return false
}

// renderRsDecl renders decl as a piece.Piece, stripping doc comments,
// attributes and inline comments when the calling crate or defining crate
// was added or re-pinned by the change.
func (l *libraryLookup) renderRsDecl(decl rsDecl, displayName, callPkg string, isType bool) (piece.Piece, bool, bool) {
	lang := rsLanguage()
	src := decl.src
	cr := decl.mod.crate
	withDoc := !l.cargoPkgChanged(callPkg) && !l.cargoPkgChanged(cr.name)

	var implLines []string
	if decl.implNode != nil {
		implFrom := lineIndent(src, decl.implNode.StartByte())
		implTo := decl.implNode.EndByte()
		implRawTo := implTo
		if ib := decl.implNode.ChildByFieldName("body", lang); ib != nil {
			implRawTo = ib.StartByte()
			implTo = implRawTo
			for implTo > implFrom && (src[implTo-1] == ' ' || src[implTo-1] == '\t' || src[implTo-1] == '\n' || src[implTo-1] == '\r') {
				implTo--
			}
		}
		if longRsIdent(decl.implNode, src, implTo, nil) {
			return piece.Piece{}, false, false
		}
		var implRepls []rsByteEdit
		implEnd := implTo
		if !withDoc {
			implEnd = implRawTo
			implRepls = rsCommentCutEdits(src, implFrom, implEnd, imports.Descendants(decl.implNode, lang, "line_comment", "block_comment", "attribute_item"))
		}
		implRendered := applyRsEdits(src, implFrom, implEnd, implRepls)
		for line := range strings.SplitSeq(implRendered, "\n") {
			trimmed := strings.TrimRight(line, " \t\r")
			if !withDoc && strings.TrimSpace(trimmed) == "" {
				continue
			}
			implLines = append(implLines, trimmed)
		}
		for len(implLines) > 0 && strings.TrimSpace(implLines[0]) == "" {
			implLines = implLines[1:]
		}
		for len(implLines) > 0 && strings.TrimSpace(implLines[len(implLines)-1]) == "" {
			implLines = implLines[:len(implLines)-1]
		}
	}

	from := decl.node.StartByte()
	if withDoc && len(decl.docs) > 0 {
		from = decl.docs[0].StartByte()
	}
	from = lineIndent(src, from)

	to := decl.node.EndByte()
	rawTo := to
	var repls []rsByteEdit

	switch decl.kind {
	case "function_item":
		if body := decl.node.ChildByFieldName("body", lang); body != nil {
			rawTo = body.StartByte()
			to = rawTo
			for to > from && (src[to-1] == ' ' || src[to-1] == '\t' || src[to-1] == '\n' || src[to-1] == '\r') {
				to--
			}
		}
	case "trait_item":
		if body := decl.node.ChildByFieldName("body", lang); body != nil {
			for i := 0; i < body.NamedChildCount(); i++ {
				m := body.NamedChild(i)
				if m.Type(lang) == "function_item" {
					if mb := m.ChildByFieldName("body", lang); mb != nil {
						start := mb.StartByte()
						for start > m.StartByte() && (src[start-1] == ' ' || src[start-1] == '\t') {
							start--
						}
						repls = append(repls, rsByteEdit{start: start, end: mb.EndByte(), text: ";"})
					}
				}
			}
		}
	}

	if longRsIdent(decl.node, src, to, repls) {
		return piece.Piece{}, false, false
	}

	renderTo := to
	if !withDoc {
		renderTo = rawTo
		repls = append(repls, rsCommentCutEdits(src, from, renderTo, imports.Descendants(decl.node, lang, "line_comment", "block_comment", "attribute_item"))...)
	} else if len(decl.skipComments) > 0 {
		for _, c := range decl.skipComments {
			if c.StartByte() >= from && c.EndByte() <= decl.node.StartByte() {
				cs, ce := rsCommentCutRange(src, c.StartByte(), c.EndByte(), from, decl.node.StartByte())
				repls = append(repls, rsByteEdit{start: cs, end: ce, text: ""})
			}
		}
	}
	slices.SortFunc(repls, func(a, b rsByteEdit) int {
		if a.start != b.start {
			return int(a.start - b.start)
		}
		return int(b.end - a.end)
	})

	budget := maxLibraryPieceLines
	if isType {
		budget = maxLibraryTypeLines
	}

	var (
		prefixLines []string
		isAttr      []bool
		attrGroup   []int
		docGroup    []int
		declLines   []string
	)
	if withDoc && from < decl.node.StartByte() {
		var mergedTail string
		prefixLines, isAttr, attrGroup, docGroup, mergedTail = renderRsPrefixWithAttrMask(src, from, decl.node.StartByte(), repls, decl.docs, lang)
		declRaw := mergedTail + applyRsEdits(src, decl.node.StartByte(), to, repls)
		for line := range strings.SplitSeq(declRaw, "\n") {
			declLines = append(declLines, strings.TrimRight(line, " \t\r"))
		}
		if len(prefixLines) == 0 {
			for len(declLines) > 0 && strings.TrimSpace(declLines[0]) == "" {
				declLines = declLines[1:]
			}
		}
	} else {
		rendered := applyRsEdits(src, from, renderTo, repls)
		for line := range strings.SplitSeq(rendered, "\n") {
			trimmed := strings.TrimRight(line, " \t\r")
			if !withDoc && strings.TrimSpace(trimmed) == "" {
				continue
			}
			declLines = append(declLines, trimmed)
		}
		for len(declLines) > 0 && strings.TrimSpace(declLines[0]) == "" {
			declLines = declLines[1:]
		}
	}
	for len(declLines) > 0 && strings.TrimSpace(declLines[len(declLines)-1]) == "" {
		declLines = declLines[:len(declLines)-1]
	}
	if len(declLines) == 0 {
		return piece.Piece{}, false, false
	}

	attrCount := 0
	for _, a := range isAttr {
		if a {
			attrCount++
		}
	}
	docCount := len(prefixLines) - attrCount

	// Piece budget priority: signature, outer attributes, impl header, then docs.
	declKept := min(len(declLines), budget)
	rem := budget - declKept
	attrKept := min(attrCount, rem)
	rem -= attrKept
	implKept := min(len(implLines), rem)
	rem -= implKept
	docBudget := min(docCount, rem)

	lines := make([]string, 0, implKept+attrKept+docBudget+declKept)
	if implKept > 0 {
		lines = append(lines, implLines[:implKept]...)
	}
	attrsAdded := 0
	docsAdded := 0
	docStopped := false
	for i := 0; i < len(prefixLines); {
		if isAttr[i] {
			end := i + 1
			if attrGroup[i] > 0 {
				for end < len(prefixLines) && isAttr[end] && attrGroup[end] == attrGroup[i] {
					end++
				}
			}
			spanLen := end - i
			if attrsAdded+spanLen <= attrKept {
				lines = append(lines, prefixLines[i:end]...)
				attrsAdded += spanLen
			}
			i = end
			continue
		}
		end := i + 1
		if docGroup[i] > 0 {
			for end < len(prefixLines) && !isAttr[end] && docGroup[end] == docGroup[i] {
				end++
			}
		}
		spanLen := end - i
		if !docStopped && docsAdded+spanLen <= docBudget {
			lines = append(lines, prefixLines[i:end]...)
			docsAdded += spanLen
		} else {
			docStopped = true
		}
		i = end
	}
	lines = append(lines, declLines[:declKept]...)
	if len(lines) == 0 || tooLong(lines) {
		return piece.Piece{}, false, false
	}

	absFrom := decl.baseByte + from
	startLine := strings.Count(string(decl.mod.fileSrc[:absFrom]), "\n") + 1
	endLine := startLine + strings.Count(string(src[from:to]), "\n")

	label := "declaration of " + displayName + " in " + cr.name + " " + cr.version
	if !withDoc {
		label += "; doc comment left out: this change adds or re-pins the crate"
	}

	return piece.Piece{
		Path:  cr.name + "@" + cr.version + "/" + decl.mod.rel,
		Start: startLine,
		End:   max(endLine, startLine),
		Label: label,
		Lines: lines,
	}, isType, true
}

// rsCommentCutEdits builds merged replacement edits for comment/attribute nodes
// within src[from:to], emitting a single space when removing a span would
// otherwise merge two adjacent tokens.
func rsCommentCutEdits(src []byte, from, to uint32, nodes []*node) []rsByteEdit {
	type byteRange struct{ start, end uint32 }
	var spans []byteRange
	for _, c := range nodes {
		if c.EndByte() <= from || c.StartByte() >= to {
			continue
		}
		spans = append(spans, byteRange{start: max(c.StartByte(), from), end: min(c.EndByte(), to)})
	}
	if len(spans) == 0 {
		return nil
	}
	slices.SortFunc(spans, func(a, b byteRange) int {
		if a.start != b.start {
			return int(a.start - b.start)
		}
		return int(a.end - b.end)
	})

	merged := spans[:1]
	for _, sp := range spans[1:] {
		last := &merged[len(merged)-1]
		if sp.start <= last.end {
			if sp.end > last.end {
				last.end = sp.end
			}
			continue
		}
		merged = append(merged, sp)
	}

	edits := make([]rsByteEdit, 0, len(merged))
	for _, sp := range merged {
		text := ""
		if needsRsTokenSpace(src, sp.start, sp.end, from, to) {
			text = " "
		}
		edits = append(edits, rsByteEdit{start: sp.start, end: sp.end, text: text})
	}
	return edits
}

func needsRsTokenSpace(src []byte, start, end, from, to uint32) bool {
	if start <= from || end >= to {
		return false
	}
	prev := src[start-1]
	next := src[end]
	isWS := func(b byte) bool {
		return b == ' ' || b == '\t' || b == '\n' || b == '\r'
	}
	if isWS(prev) || isWS(next) {
		return false
	}
	if prev == '(' || prev == '[' || prev == '{' || next == ')' || next == ']' || next == '}' || next == ',' || next == ';' {
		return false
	}
	return true
}

type rsByteEdit struct {
	start, end uint32
	text       string
}

func applyRsEdits(src []byte, from, to uint32, repls []rsByteEdit) string {
	var b strings.Builder
	at := from
	for _, r := range repls {
		if r.start < at || r.start > to {
			continue
		}
		b.Write(src[at:r.start])
		b.WriteString(r.text)
		end := min(r.end, to)
		at = end
	}
	b.Write(src[at:to])
	return b.String()
}

// isRustDocAttr reports whether attribute_item n is a doc attribute
// (`#[doc = ...]`, `#[doc(...)]`) or a `#[cfg_attr(<pred>, ...)]` whose
// conditional items are all doc attributes.
func isRustDocAttr(n *node, lang *gotreesitter.Language, src []byte) bool {
	if n.Type(lang) != "attribute_item" {
		return false
	}
	inner := strings.TrimSpace(n.Text(src))
	inner, ok := strings.CutPrefix(inner, "#[")
	if !ok {
		return false
	}
	inner, ok = strings.CutSuffix(inner, "]")
	if !ok {
		return false
	}
	toks, ok := lexRsMacroTokens(inner)
	if !ok {
		return false
	}
	return isRustDocAttrTokens(toks)
}

func isRustDocAttrTokens(toks []rsMacroTok) bool {
	// Skip optional leading `::`.
	if len(toks) >= 2 && toks[0].kind == rsTokPunct && toks[0].text == ":" && toks[1].kind == rsTokPunct && toks[1].text == ":" {
		toks = toks[2:]
	}
	// Skip optional `core::` or `std::`.
	if len(toks) >= 3 &&
		toks[0].kind == rsTokIdent && (toks[0].text == "core" || toks[0].text == "std") &&
		toks[1].kind == rsTokPunct && toks[1].text == ":" &&
		toks[2].kind == rsTokPunct && toks[2].text == ":" {
		toks = toks[3:]
	}
	if len(toks) < 2 || toks[0].kind != rsTokIdent {
		return false
	}
	switch toks[0].text {
	case "doc":
		if len(toks) >= 3 && toks[1].kind == rsTokPunct && toks[1].text == "=" {
			return true
		}
		return len(toks) == 2 && toks[1].kind == rsTokGroup && toks[1].delim == '('
	case "cfg_attr":
		if len(toks) != 2 || toks[1].kind != rsTokGroup || toks[1].delim != '(' {
			return false
		}
		segs := splitRsMacroToksComma(toks[1].children)
		if len(segs) < 2 || len(segs[0]) == 0 {
			return false
		}
		for _, seg := range segs[1:] {
			if !isRustDocAttrTokens(seg) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func splitRsMacroToksComma(toks []rsMacroTok) [][]rsMacroTok {
	var segs [][]rsMacroTok
	start := 0
	for i, t := range toks {
		if t.kind == rsTokPunct && t.text == "," {
			segs = append(segs, toks[start:i])
			start = i + 1
		}
	}
	if start < len(toks) {
		segs = append(segs, toks[start:])
	}
	return segs
}

// renderRsPrefixWithAttrMask renders src[from:split] with repls applied,
// splitting completed lines and flagging non-doc outer attributes in isAttr
// (with a positive group ID in attrGroup so multi-line attributes are kept or
// dropped atomically) and doc-attribute spans with a positive group ID in
// docGroup (so multi-line doc attributes are kept or dropped atomically). Any
// trailing partial line (no ending '\n') is returned in mergedTail so the
// caller can prepend it to the declaration line.
func renderRsPrefixWithAttrMask(src []byte, from, split uint32, repls []rsByteEdit, docs []*node, lang *gotreesitter.Language) (lines []string, isAttr []bool, attrGroup, docGroup []int, mergedTail string) {
	type byteRange struct{ start, end uint32 }
	sortRanges := func(rs []byteRange) {
		slices.SortFunc(rs, func(a, b byteRange) int {
			if a.start != b.start {
				return int(a.start - b.start)
			}
			return int(a.end - b.end)
		})
	}
	var keepAttrs []byteRange
	var docAttrs []byteRange
	for _, d := range docs {
		if d.EndByte() <= from || d.StartByte() >= split {
			continue
		}
		br := byteRange{start: d.StartByte(), end: d.EndByte()}
		switch d.Type(lang) {
		case "attribute_item":
			if isRustDocAttr(d, lang, src) {
				docAttrs = append(docAttrs, br)
			} else {
				keepAttrs = append(keepAttrs, br)
			}
		case "block_comment":
			if isOuterDocComment(d, lang, src) {
				docAttrs = append(docAttrs, br)
			}
		}
	}
	sortRanges(keepAttrs)
	sortRanges(docAttrs)

	var cur strings.Builder
	curAttr := false
	curAttrGroup := 0
	curDocGroup := 0
	ai := 0
	di := 0
	flushLine := func() {
		lines = append(lines, strings.TrimRight(cur.String(), " \t\r"))
		isAttr = append(isAttr, curAttr)
		if curAttr {
			attrGroup = append(attrGroup, curAttrGroup)
			docGroup = append(docGroup, 0)
		} else {
			attrGroup = append(attrGroup, 0)
			docGroup = append(docGroup, curDocGroup)
		}
		cur.Reset()
		curAttr = false
		curAttrGroup = 0
		curDocGroup = 0
	}
	emitSpan := func(lo, hi uint32) {
		for pos := lo; pos < hi; pos++ {
			for ai < len(keepAttrs) && keepAttrs[ai].end <= pos {
				ai++
			}
			if ai < len(keepAttrs) && pos >= keepAttrs[ai].start {
				curAttr = true
				curAttrGroup = ai + 1
			}
			for di < len(docAttrs) && docAttrs[di].end <= pos {
				di++
			}
			if di < len(docAttrs) && pos >= docAttrs[di].start {
				curDocGroup = di + 1
			}
			ch := src[pos]
			if ch == '\n' {
				flushLine()
				continue
			}
			cur.WriteByte(ch)
		}
	}

	at := from
	for _, r := range repls {
		if r.start < at || r.start > split {
			continue
		}
		emitSpan(at, r.start)
		if r.text != "" {
			for i := 0; i < len(r.text); i++ {
				if r.text[i] == '\n' {
					flushLine()
					continue
				}
				cur.WriteByte(r.text[i])
			}
		}
		at = min(r.end, split)
	}
	emitSpan(at, split)
	mergedTail = cur.String()

	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
		isAttr = isAttr[1:]
		attrGroup = attrGroup[1:]
		docGroup = docGroup[1:]
	}
	return lines, isAttr, attrGroup, docGroup, mergedTail
}

// rsCommentCutRange returns the byte span to remove for a plain comment inside
// src[from:limit]. When the comment occupies its own line(s), the trailing
// newline is removed too so no blank line is left behind.
func rsCommentCutRange(src []byte, cs, ce, from, limit uint32) (uint32, uint32) {
	lineStart := cs
	for lineStart > from && src[lineStart-1] != '\n' {
		lineStart--
	}
	onlyLeadWS := true
	for i := lineStart; i < cs; i++ {
		if src[i] != ' ' && src[i] != '\t' {
			onlyLeadWS = false
			break
		}
	}

	lineEnd := ce
	for lineEnd < limit && src[lineEnd] != '\n' {
		lineEnd++
	}
	onlyTrailWS := true
	for i := ce; i < lineEnd; i++ {
		if src[i] != ' ' && src[i] != '\t' && src[i] != '\r' {
			onlyTrailWS = false
			break
		}
	}

	if onlyLeadWS && onlyTrailWS {
		end := lineEnd
		if end < limit && src[end] == '\n' {
			end++
		}
		return lineStart, end
	}
	if onlyLeadWS {
		end := ce
		for end < limit && (src[end] == ' ' || src[end] == '\t') {
			end++
		}
		return cs, end
	}
	return cs, ce
}

// longRsIdent reports whether the shown slice of n holds an identifier
// longer than maxLibraryIdent, skipping stripped bodies.
func longRsIdent(n *node, src []byte, to uint32, repls []rsByteEdit) bool {
	lang := rsLanguage()
	inStripped := func(start uint32) bool {
		if start >= to {
			return true
		}
		for _, r := range repls {
			if r.text == ";" && start >= r.start && start < r.end {
				return true
			}
		}
		return false
	}
	for _, id := range imports.Descendants(n, lang, "identifier", "type_identifier") {
		if inStripped(id.StartByte()) {
			continue
		}
		if len(id.Text(src)) > maxLibraryIdent {
			return true
		}
	}
	return false
}
