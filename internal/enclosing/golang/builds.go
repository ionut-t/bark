package golang

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"
)

// Builds: packages are checked as a linux/amd64 build takes their files.
// A file that build leaves out (store_windows.go, one with a build line)
// is checked for a build that takes it (see variant), with the packages
// it imports as that build takes them.
//
// The builds tried are those a file's name and build line name, and
// variantTargets, at default feature levels or the highest, with the
// tags its build line names. A file that needs a finer build (a system
// from its name with an architecture from its build line, a middle
// feature level, softfloat), or a platform's external test that needs
// its package's test files of that platform, is checked with the files
// every build takes: what else it uses is unknown, never another build's.

// everyBuildTargets are builds that between them leave out any file
// whose name or build line asks for a system or architecture: a file all
// of them take is in every build.
var everyBuildTargets = [][2]string{
	{"linux", "amd64"},
	{"windows", "arm64"},
	{"darwin", "386"},
	{"js", "wasm"},
	{"plan9", "arm"},
}

// variantTargets are the builds a file the default build leaves out is
// checked for, after those its name and build line name (see
// candidateTargets): the first that takes it (see buildOf).
var variantTargets = [][2]string{
	{"linux", "amd64"},
	{"windows", "amd64"},
	{"darwin", "arm64"},
	{"linux", "arm64"},
	{"freebsd", "amd64"},
	{"openbsd", "amd64"},
	{"netbsd", "amd64"},
	{"dragonfly", "amd64"},
	{"solaris", "amd64"},
	{"illumos", "amd64"},
	{"aix", "ppc64"},
	{"android", "arm64"},
	{"ios", "arm64"},
	{"js", "wasm"},
	{"wasip1", "wasm"},
	{"plan9", "amd64"},
	{"hurd", "386"},
	{"zos", "s390x"},
	{"linux", "386"},
	{"linux", "arm"},
	{"linux", "riscv64"},
	{"linux", "ppc64le"},
	{"linux", "s390x"},
	{"linux", "mips64le"},
	{"linux", "loong64"},
	{"windows", "386"},
	{"windows", "arm64"},
}

// archTags are the feature tags of each architecture's default level, as
// the go command sets them (amd64.v1, arm64.v8.0), and allArchTags those
// of its highest level, which takes a file for any level (amd64.v3).
var (
	archTags = map[string][]string{
		"386":      {"386.sse2"},
		"amd64":    {"amd64.v1"},
		"arm":      {"arm.5", "arm.6", "arm.7"},
		"arm64":    {"arm64.v8.0"},
		"mips":     {"mips.hardfloat"},
		"mipsle":   {"mipsle.hardfloat"},
		"mips64":   {"mips64.hardfloat"},
		"mips64le": {"mips64le.hardfloat"},
		"ppc64":    {"ppc64.power8"},
		"ppc64le":  {"ppc64le.power8"},
		"riscv64":  {"riscv64.rva20u64"},
		"wasm":     {"wasm.satconv", "wasm.signext"},
	}
	allArchTags = map[string][]string{
		"amd64":   {"amd64.v1", "amd64.v2", "amd64.v3", "amd64.v4"},
		"arm64":   levels("arm64.v8.", 9, "arm64.v9.", 5),
		"ppc64":   {"ppc64.power8", "ppc64.power9", "ppc64.power10"},
		"ppc64le": {"ppc64le.power8", "ppc64le.power9", "ppc64le.power10"},
		"riscv64": {"riscv64.rva20u64", "riscv64.rva22u64", "riscv64.rva23u64"},
	}
)

// levels returns the tags a0 to a<na> and b0 to b<nb>: arm64.v8.0 ...
func levels(a string, na int, b string, nb int) []string {
	var out []string
	for i := 0; i <= na; i++ {
		out = append(out, fmt.Sprintf("%s%d", a, i))
	}
	for i := 0; i <= nb; i++ {
		out = append(out, fmt.Sprintf("%s%d", b, i))
	}

	return out
}

// knownOS and knownArch are the systems and architectures a file name or
// a build line may name, as go/build knows them.
var (
	knownOS = map[string]bool{
		"aix": true, "android": true, "darwin": true, "dragonfly": true,
		"freebsd": true, "hurd": true, "illumos": true, "ios": true,
		"js": true, "linux": true, "nacl": true, "netbsd": true,
		"openbsd": true, "plan9": true, "solaris": true, "wasip1": true,
		"windows": true, "zos": true,
	}
	knownArch = map[string]bool{
		"386": true, "amd64": true, "amd64p32": true, "arm": true,
		"armbe": true, "arm64": true, "arm64be": true, "loong64": true,
		"mips": true, "mipsle": true, "mips64": true, "mips64le": true,
		"mips64p32": true, "mips64p32le": true, "ppc": true, "ppc64": true,
		"ppc64le": true, "riscv": true, "riscv64": true, "s390": true,
		"s390x": true, "sparc": true, "sparc64": true, "wasm": true,
	}
)

// withTarget returns b for the system goos and the architecture goarch,
// with that architecture's feature tags: the host's describe the machine
// Bark runs on.
func withTarget(b build.Context, goos, goarch string) build.Context {
	b.GOOS, b.GOARCH = goos, goarch
	b.ToolTags = append(experimentTags(), archTags[goarch]...)

	return b
}

// experimentTags returns the toolchain's goexperiment tags.
func experimentTags() []string {
	var tags []string
	for _, t := range build.Default.ToolTags {
		if strings.HasPrefix(t, "goexperiment.") {
			tags = append(tags, t)
		}
	}

	return tags
}

// buildKey names the build b: two contexts of one key take the same
// files.
func buildKey(b *build.Context) string {
	return fmt.Sprintf("%s/%s cgo=%v tags=%v tool=%v", b.GOOS, b.GOARCH, b.CgoEnabled, b.BuildTags, b.ToolTags)
}

// buildOf returns a build that takes the Go file p: one its name or build
// line names, else the first of variantTargets; with its architecture's
// default level, else its highest; with cgo or without; with as few of
// the tags its build line names as it needs. Nil when none does: Go
// ignores the file, or it asks for a build not tried.
func (c *Checker) buildOf(p string) *build.Context {
	if Ignored(p) {
		return nil
	}

	s := c.source(p)
	if s == nil {
		return nil
	}

	expr := buildExpr(s.src)
	tagSets := tagSubsets(askableTags(expr))
	targets := candidateTargets(p, expr)

	for _, highest := range []bool{false, true} {
		for _, t := range targets {
			if highest && allArchTags[t[1]] == nil {
				continue
			}

			for _, cgo := range []bool{true, false} {
				for _, tags := range tagSets {
					b := withTarget(c.bctx, t[0], t[1])
					if highest {
						b.ToolTags = append(experimentTags(), allArchTags[t[1]]...)
					}
					b.CgoEnabled = cgo
					b.BuildTags = tags

					if c.matchFile(&b, p) {
						return &b
					}
				}
			}
		}
	}

	return nil
}

// unbuilt reports whether the go tool builds the Go file p nowhere: it
// ignores it (see Ignored), or its build line asks for ignore. A file of
// a build Bark doesn't try is built, somewhere.
func (c *Checker) unbuilt(p string) bool {
	if Ignored(p) {
		return true
	}

	s := c.source(p)
	if s == nil {
		return true
	}

	return slices.Contains(exprTags(buildExpr(s.src)), "ignore")
}

// candidateTargets returns the builds to try for the Go file p, whose
// build line is expr: the system and architecture its name names
// (x_linux_mips.go), those its build line names, then variantTargets.
func candidateTargets(p string, expr constraint.Expr) [][2]string {
	var out [][2]string
	add := func(t [2]string) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}

	name := strings.TrimSuffix(strings.TrimSuffix(path.Base(p), ".go"), "_test")
	parts := strings.Split(name, "_")
	n := len(parts)

	switch {
	case n >= 3 && knownOS[parts[n-2]] && knownArch[parts[n-1]]:
		add([2]string{parts[n-2], parts[n-1]})
	case n >= 2 && knownOS[parts[n-1]]:
		add([2]string{parts[n-1], archOf(parts[n-1])})
	case n >= 2 && knownArch[parts[n-1]]:
		add([2]string{"linux", parts[n-1]})
	}

	for _, tag := range exprTags(expr) {
		switch {
		case knownOS[tag]:
			add([2]string{tag, archOf(tag)})
		case knownArch[tag]:
			add([2]string{"linux", tag})
		}
	}

	for _, t := range variantTargets {
		add(t)
	}

	return out
}

// archOf returns an architecture the system goos runs on.
func archOf(goos string) string {
	for _, t := range variantTargets {
		if t[0] == goos {
			return t[1]
		}
	}

	return "amd64"
}

// buildExpr returns the build constraint of the Go source src, or nil,
// read as go/build reads it: from the line comments before the package
// clause, not in a block comment; the //go:build line, else the // +build
// lines of a group a blank line ends, all of them.
func buildExpr(src []byte) constraint.Expr {
	var plus, group []constraint.Expr
	inBlock := false

	// go/build reads past a byte order mark.
	src = bytes.TrimPrefix(src, []byte("\ufeff"))

	for line := range bytes.Lines(src) {
		l := strings.TrimSpace(string(line))

		switch {
		case inBlock:
			inBlock = !strings.Contains(l, "*/")
			continue

		case strings.HasPrefix(l, "/*"):
			inBlock = !strings.Contains(l[2:], "*/")
			continue

		case l == "":
			plus = append(plus, group...)
			group = nil
			continue

		case !strings.HasPrefix(l, "//"):
			// The package clause, or code: the header is over.
			return andAll(plus)
		}

		if !constraint.IsGoBuild(l) && !constraint.IsPlusBuild(l) {
			continue
		}

		expr, err := constraint.Parse(l)
		if err != nil {
			continue
		}

		if constraint.IsGoBuild(l) {
			return expr
		}
		group = append(group, expr)
	}

	return andAll(plus)
}

// andAll returns the conjunction of exprs, or nil.
func andAll(exprs []constraint.Expr) constraint.Expr {
	var out constraint.Expr
	for _, e := range exprs {
		if out == nil {
			out = e
		} else {
			out = &constraint.AndExpr{X: out, Y: e}
		}
	}

	return out
}

// matchFile reports whether the build b takes the Go file p: as go/build
// does, leaving out a file that imports C when cgo is off, which
// MatchFile doesn't.
func (c *Checker) matchFile(b *build.Context, p string) bool {
	ok, err := b.MatchFile(path.Dir(p), path.Base(p))
	if err != nil || !ok {
		return false
	}

	if b.CgoEnabled {
		return true
	}

	s := c.source(p)
	if s == nil {
		return false
	}

	for _, is := range s.file.Imports {
		if importPathOf(is) == "C" {
			return false
		}
	}

	return true
}

// exprTags returns the tags expr names, once each.
func exprTags(expr constraint.Expr) []string {
	if expr == nil {
		return nil
	}

	var tags []string
	expr.Eval(func(tag string) bool {
		if !slices.Contains(tags, tag) {
			tags = append(tags, tag)
		}
		return false
	})

	return tags
}

// askableTags returns the tags of expr a build may be asked for with
// -tags: not a system, an architecture, cgo, a Go version, a feature tag
// (amd64.v2), an experiment's, a toolchain's (gc, unix) or ignore. A
// user's tag may hold a dot (integration.db).
func askableTags(expr constraint.Expr) []string {
	var out []string
	for _, tag := range exprTags(expr) {
		prefix, _, dotted := strings.Cut(tag, ".")

		switch {
		case knownOS[tag], knownArch[tag]:
		case dotted && (knownArch[prefix] || prefix == "goexperiment"):
		case strings.HasPrefix(tag, "go1."):
		case tag == "cgo", tag == "gc", tag == "gccgo", tag == "unix", tag == "ignore":
		default:
			out = append(out, tag)
		}
	}

	return out
}

// maxSubsetTags is how many tags a build line may name for each subset of
// them to be tried; past it, none and all are.
const maxSubsetTags = 6

// tagSubsets returns the subsets of tags, the smallest first: integration
// && !legacy asks for one and not the other.
func tagSubsets(tags []string) [][]string {
	if len(tags) > maxSubsetTags {
		return [][]string{nil, tags}
	}

	var out [][]string
	for mask := range 1 << len(tags) {
		var set []string
		for i, t := range tags {
			if mask&(1<<i) != 0 {
				set = append(set, t)
			}
		}
		out = append(out, set)
	}

	slices.SortStableFunc(out, func(a, b []string) int {
		return len(a) - len(b)
	})

	return out
}

// everyBuild reports whether every build takes the file name of dir.
func (c *Checker) everyBuild(dir, name string) bool {
	for _, t := range everyBuildTargets {
		b := withTarget(c.bctx, t[0], t[1])

		if ok, err := b.MatchFile(dir, name); err != nil || !ok {
			return false
		}
	}

	return true
}

// Ignored reports whether the go tool ignores the Go file p wherever it
// builds: in a directory, or named, starting with _ or ., or under a
// testdata directory.
func Ignored(p string) bool {
	for el := range strings.SplitSeq(p, "/") {
		if el == "testdata" || strings.HasPrefix(el, "_") || strings.HasPrefix(el, ".") && el != "." && el != ".." {
			return true
		}
	}

	return false
}

// buildImporter imports the repository's packages as a build other than
// the default takes their files, checked without bodies, with the sizes
// of its architecture: a package whose files and imports are the default
// build's, of the default's sizes, is the default's. A package the build
// takes no file of is a stub of its own: the default's may not be one.
type buildImporter struct {
	c    *Checker
	b    *build.Context
	pkgs map[string]*types.Package
	busy map[string]bool
}

// importerFor returns the importer of the build b: the Checker itself for
// nil or the default build.
func (c *Checker) importerFor(b *build.Context) types.ImporterFrom {
	if b == nil {
		return c
	}

	k := buildKey(b)
	if k == buildKey(&c.bctx) {
		return c
	}

	if bi := c.builds[k]; bi != nil {
		return bi
	}

	bi := &buildImporter{
		c:    c,
		b:    b,
		pkgs: map[string]*types.Package{},
		busy: map[string]bool{},
	}
	c.builds[k] = bi

	return bi
}

func (bi *buildImporter) Import(ip string) (*types.Package, error) {
	return bi.ImportFrom(ip, "", 0)
}

func (bi *buildImporter) ImportFrom(ip, _ string, _ types.ImportMode) (*types.Package, error) {
	c := bi.c
	if ip == "unsafe" {
		return types.Unsafe, nil
	}

	if p := bi.pkgs[ip]; p != nil {
		return p, nil
	}

	if bi.busy[ip] {
		return nil, fmt.Errorf("import cycle through %s", ip)
	}

	dir := c.dirOf(ip)
	if dir == "" {
		return c.stub(ip), nil
	}

	bi.busy[ip] = true
	defer delete(bi.busy, ip)

	files, _ := c.filesFor(bi.b, dir, false)
	if len(files) == 0 {
		p := types.NewPackage(ip, AssumedPackageName(ip))
		p.MarkComplete()
		c.stubs[p] = true

		bi.pkgs[ip] = p
		return p, nil
	}

	if pkg := bi.asDefault(ip, dir, files); pkg != nil {
		bi.pkgs[ip] = pkg
		return pkg, nil
	}

	c.placeholders(files)

	conf := c.configFor(bi.b, false)
	pkg, _ := conf.Check(ip, c.fset, files, nil)
	bi.pkgs[ip] = pkg

	return pkg, nil
}

// asDefault returns the default build's package ip, of dir, when the
// build takes the same files of it, files, of the same sizes, and its
// imports are the default's packages; else nil. The file lists are
// compared first: they are cheap, checking the default package isn't.
func (bi *buildImporter) asDefault(ip, dir string, files []*ast.File) *types.Package {
	c := bi.c

	if sizesOf(bi.b) != nil {
		return nil
	}

	own, _ := c.files(dir, false)
	if !slices.Equal(own, files) {
		return nil
	}

	dflt, _ := c.ImportFrom(ip, "", 0)
	if dflt == nil || c.stubs[dflt] {
		return nil
	}

	for _, imp := range dflt.Imports() {
		// An outside package is a stub in every build; a repository
		// package the default build has no files of may have some here.
		if c.stubs[imp] && c.dirOf(imp.Path()) == "" {
			continue
		}

		if p, _ := bi.ImportFrom(imp.Path(), "", 0); p != imp {
			return nil
		}
	}

	return dflt
}

// sizesOf returns the sizes of types in the build b when not the default
// build's, amd64's: nil for an architecture of the same.
func sizesOf(b *build.Context) types.Sizes {
	if b == nil {
		return nil
	}

	sz := types.SizesFor("gc", b.GOARCH)
	if sz == nil {
		return nil
	}

	dflt := types.SizesFor("gc", targetArch)
	word := types.Typ[types.Uintptr]
	if sz.Sizeof(word) == dflt.Sizeof(word) && sz.Alignof(types.Typ[types.Int64]) == dflt.Alignof(types.Typ[types.Int64]) {
		return nil
	}

	return sz
}

// importPathOf returns the path is imports, its literal unquoted: "\x43"
// is C.
func importPathOf(is *ast.ImportSpec) string {
	ip, err := strconv.Unquote(is.Path.Value)
	if err != nil {
		return strings.Trim(is.Path.Value, "`\"")
	}

	return ip
}
