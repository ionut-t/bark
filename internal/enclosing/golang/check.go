// Package golang finds what Go code uses, and what uses it, by type: the
// repository's own packages are type-checked from source, read through a
// Repo, and anything outside the repository (the standard library
// included) is a stub package. What the stubs hold can't be told, so a
// name typed through one is unknown and left out: a type checker answers
// receivers, promotion, aliases, interfaces and field reads exactly, and
// where it can't, nothing is answered rather than a guess. No go command,
// module cache or network is used, and no code is built.
//
// Packages that hold a target line or a possible caller are checked with
// their function bodies, and their test files apart; the others, which
// they import, without bodies.
//
// A Checker answers with positions (a file, a line, a name), not with
// declarations: the caller maps them onto its own.
package golang

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Repo is the repository a Checker reads.
type Repo interface {
	// Read returns the file p, at the version of the change.
	Read(ctx context.Context, p string) ([]byte, error)

	// Grep returns the files matching globs that hold word, a whole word.
	Grep(ctx context.Context, word string, globs ...string) ([]string, error)

	// ListFiles returns the text files matching the glob patterns, in
	// the version of the repository Grep searches.
	ListFiles(ctx context.Context, globs ...string) ([]string, error)
}

// Options says which packages a Checker checks with bodies, and its
// limits.
type Options struct {
	// Full are the directories whose packages are checked with bodies,
	// and Tests those whose test files are checked too, apart from the
	// package (see checkTests): a test file's declarations may change
	// what code means (type int struct{}), in tests alone.
	Full  map[string]bool
	Tests map[string]bool

	// Changed are the files of the change: one it adds may not be in the
	// version ListFiles lists yet (a working tree's untracked files are).
	Changed []string

	// MaxGrepFiles is how many files holding a method's name are searched
	// for its implementations: more, and they stay unknown.
	MaxGrepFiles int

	// MaxImplementations is how many implementations of an interface
	// method are shown: more, and none are.
	MaxImplementations int
}

// Checker type-checks a repository's Go packages, once each.
type Checker struct {
	ctx  context.Context
	repo Repo
	opts Options
	fset *token.FileSet
	bctx build.Context

	// mods are the repository's modules, the longest directory first;
	// dirs its Go files' names by directory.
	mods []module
	dirs map[string][]string

	// parsed caches the files read, nil for one that can't be.
	parsedMu sync.Mutex
	parsed   map[string]*source

	// pkgs are the checked packages by import path, one each, and busy
	// those being checked; stubs the packages outside the repository.
	pkgs  map[string]*types.Package
	busy  map[string]bool
	stubs map[*types.Package]bool

	// infos holds the typed syntax of the files of packages checked with
	// bodies, by path.
	infos map[string]*file

	// specs indexes a file's type declarations by their name's offset.
	specs map[string]map[int]*ast.TypeSpec

	// taken caches whether a build of a variant takes a file (see takes).
	taken map[buildFile]bool
}

type buildFile struct {
	build *build.Context
	path  string
}

type module struct {
	path string
	dir  string
}

type source struct {
	file *ast.File
	src  []byte
}

// file is a checked file with its package's typed syntax.
type file struct {
	file *ast.File
	pkg  *types.Package
	info *types.Info

	// build is the build the file was checked for, when not the default
	// (see variant), and unbuilt reports one no build takes.
	build   *build.Context
	unbuilt bool
}

// targetOS and targetArch are the build packages are checked for.
const (
	targetOS   = "linux"
	targetArch = "amd64"
)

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
// checked for: the first that takes it (see buildOf).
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
// the go command sets them: amd64.v1, arm64.v8.0.
var archTags = map[string][]string{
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

// New returns the Checker of repo, or an error when its files can't be
// listed.
func New(ctx context.Context, repo Repo, opts Options) (*Checker, error) {
	all, err := repo.ListFiles(ctx, "*.go", "go.mod", "*/go.mod")
	if err != nil {
		return nil, err
	}

	c := &Checker{
		ctx:    ctx,
		repo:   repo,
		opts:   opts,
		fset:   token.NewFileSet(),
		dirs:   map[string][]string{},
		parsed: map[string]*source{},
		pkgs:   map[string]*types.Package{},
		busy:   map[string]bool{},
		stubs:  map[*types.Package]bool{},
		infos:  map[string]*file{},
		specs:  map[string]map[int]*ast.TypeSpec{},
		taken:  map[buildFile]bool{},
	}
	c.bctx = c.buildContext()

	for _, p := range opts.Changed {
		if strings.HasSuffix(p, ".go") && !slices.Contains(all, p) {
			all = append(all, p)
		}
	}

	for _, p := range all {
		dir, name := path.Dir(p), path.Base(p)
		if name != "go.mod" {
			c.dirs[dir] = append(c.dirs[dir], name)
			continue
		}

		src, err := repo.Read(ctx, p)
		if err != nil {
			continue
		}

		if mp := modulePath(src); mp != "" {
			c.mods = append(c.mods, module{path: mp, dir: dir})
		}
	}

	sort.Slice(c.mods, func(i, j int) bool {
		return len(c.mods[i].dir) > len(c.mods[j].dir)
	})

	return c, nil
}

// buildContext returns the build files are matched against: one for every
// run, wherever it runs, taking the files a Linux server build takes,
// read through the repository.
func (c *Checker) buildContext() build.Context {
	bctx := build.Default
	bctx.BuildTags = nil
	bctx.CgoEnabled = true
	bctx.JoinPath = path.Join

	bctx.OpenFile = func(p string) (io.ReadCloser, error) {
		s := c.source(p)
		if s == nil {
			return nil, fmt.Errorf("can't read %s", p)
		}

		return io.NopCloser(bytes.NewReader(s.src)), nil
	}

	return withTarget(bctx, targetOS, targetArch)
}

// withTarget returns b for the system goos and the architecture goarch,
// with that architecture's feature tags: the host's describe the machine
// Bark runs on.
func withTarget(b build.Context, goos, goarch string) build.Context {
	b.GOOS, b.GOARCH = goos, goarch

	var tags []string
	for _, t := range build.Default.ToolTags {
		if strings.HasPrefix(t, "goexperiment.") {
			tags = append(tags, t)
		}
	}
	b.ToolTags = append(tags, archTags[goarch]...)

	return b
}

// modulePath returns the module path a go.mod declares, or "".
func modulePath(src []byte) string {
	s := bufio.NewScanner(bytes.NewReader(src))
	for s.Scan() {
		rest, ok := strings.CutPrefix(strings.TrimSpace(s.Text()), "module")
		if !ok {
			continue
		}

		// "module" alone, or followed by a space: not "modules".
		if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
			continue
		}

		rest, _, _ = strings.Cut(rest, "//")
		return strings.Trim(strings.TrimSpace(rest), "\"`")
	}

	return ""
}

// source reads and parses the Go file p once.
func (c *Checker) source(p string) *source {
	c.parsedMu.Lock()
	s, ok := c.parsed[p]
	c.parsedMu.Unlock()

	if ok {
		return s
	}

	if src, err := c.repo.Read(c.ctx, p); err == nil {
		f, _ := parser.ParseFile(c.fset, p, src, parser.SkipObjectResolution)
		if f != nil {
			s = &source{file: f, src: src}
		}
	}

	c.parsedMu.Lock()
	c.parsed[p] = s
	c.parsedMu.Unlock()

	return s
}

// moduleOf returns the module that holds dir.
func (c *Checker) moduleOf(dir string) (module, bool) {
	for _, m := range c.mods {
		if m.dir == "." || dir == m.dir || strings.HasPrefix(dir, m.dir+"/") {
			return m, true
		}
	}

	return module{}, false
}

// importPath returns the import path of the repository directory dir. A
// directory outside any module gets one of its own, which nothing
// imports.
func (c *Checker) importPath(dir string) string {
	m, ok := c.moduleOf(dir)
	if !ok {
		return "_/" + dir
	}

	if dir == m.dir {
		return m.path
	}

	rel := dir
	if m.dir != "." {
		rel = strings.TrimPrefix(dir, m.dir+"/")
	}

	return m.path + "/" + rel
}

// dirOf returns the repository directory of the import path ip, or "".
func (c *Checker) dirOf(ip string) string {
	if dir, ok := strings.CutPrefix(ip, "_/"); ok {
		if _, inModule := c.moduleOf(dir); !inModule && len(c.dirs[dir]) > 0 {
			return dir
		}

		return ""
	}

	for _, m := range c.mods {
		var dir string
		switch {
		case ip == m.path:
			dir = m.dir
		case strings.HasPrefix(ip, m.path+"/"):
			dir = path.Join(m.dir, strings.TrimPrefix(ip, m.path+"/"))
		default:
			continue
		}

		// A nested module owns its own tree.
		if own, ok := c.moduleOf(dir); !ok || own != m {
			continue
		}

		if len(c.dirs[dir]) > 0 {
			return dir
		}
	}

	return ""
}

// files returns the parsed Go files of dir the build takes: the
// package's, and with tests its test files and, apart, the external test
// package's.
func (c *Checker) files(dir string, tests bool) (pkg, xtest []*ast.File) {
	var names []string
	for _, n := range c.dirs[dir] {
		if tests || !IsTest(n) {
			names = append(names, n)
		}
	}
	slices.Sort(names)

	srcs := c.matching(dir, names)

	// One package clause wins: a directory may hold a file another build
	// ignores (package main with //go:build ignore is left out above).
	name := majorityPackage(names, srcs)

	for i, s := range srcs {
		if s == nil {
			continue
		}

		clause := s.file.Name.Name
		switch {
		case clause == name:
			pkg = append(pkg, s.file)
		case !IsTest(names[i]):
		case clause == name+"_test":
			xtest = append(xtest, s.file)
		case name == "" && strings.HasSuffix(clause, "_test"):
			xtest = append(xtest, s.file)
		}
	}

	return pkg, xtest
}

// matching parses, in parallel, the files names of dir the build takes;
// the others are nil.
func (c *Checker) matching(dir string, names []string) []*source {
	srcs := make([]*source, len(names))
	sem := make(chan struct{}, 8)

	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()

			if ok, err := c.bctx.MatchFile(dir, n); err == nil && ok {
				srcs[i] = c.source(path.Join(dir, n))
			}
		})
	}
	wg.Wait()

	return srcs
}

// majorityPackage returns the package clause most of srcs, the files
// names, declare: of those not test files, any clause (fixtures.go may
// declare package fixtures_test); with none, of the test files, leaving
// out external test packages. On a tie, the first by name.
func majorityPackage(names []string, srcs []*source) string {
	count := map[string]int{}
	for i, s := range srcs {
		if s != nil && !IsTest(names[i]) {
			count[s.file.Name.Name]++
		}
	}

	if len(count) == 0 {
		for _, s := range srcs {
			if s != nil && !strings.HasSuffix(s.file.Name.Name, "_test") {
				count[s.file.Name.Name]++
			}
		}
	}

	name := ""
	for n, k := range count {
		if k > count[name] || k == count[name] && n < name {
			name = n
		}
	}

	return name
}

// Import implements types.Importer.
func (c *Checker) Import(ip string) (*types.Package, error) {
	return c.ImportFrom(ip, "", 0)
}

// ImportFrom implements types.ImporterFrom: the repository's package of
// ip, checked, or a stub.
func (c *Checker) ImportFrom(ip, _ string, _ types.ImportMode) (*types.Package, error) {
	if ip == "unsafe" {
		return types.Unsafe, nil
	}

	if p := c.pkgs[ip]; p != nil {
		return p, nil
	}

	if c.busy[ip] {
		return nil, fmt.Errorf("import cycle through %s", ip)
	}

	dir := c.dirOf(ip)

	var files []*ast.File
	if dir != "" {
		files, _ = c.files(dir, false)
	}

	if len(files) == 0 {
		return c.stub(ip), nil
	}

	return c.check(ip, dir, files), nil
}

// stub returns the empty package standing for ip, outside the repository.
func (c *Checker) stub(ip string) *types.Package {
	if p := c.pkgs[ip]; p != nil {
		return p
	}

	p := types.NewPackage(ip, AssumedPackageName(ip))
	p.MarkComplete()

	c.pkgs[ip] = p
	c.stubs[p] = true

	return p
}

// config returns the type checker's configuration, checking function
// bodies when bodies is set.
func (c *Checker) config(bodies bool) types.Config {
	return c.configWith(c, bodies)
}

// configWith returns the type checker's configuration, importing with
// imp.
func (c *Checker) configWith(imp types.ImporterFrom, bodies bool) types.Config {
	return types.Config{
		Importer:                 imp,
		IgnoreFuncBodies:         !bodies,
		FakeImportC:              true,
		DisableUnusedImportCheck: true,

		// A package with errors is still checked: what can't be
		// resolved is invalid, and left out.
		Error: func(error) {},
	}
}

// fullInfo returns a types.Info recording all a Checker reads of a
// package checked with bodies.
func fullInfo() *types.Info {
	return &types.Info{
		Uses:       map[*ast.Ident]types.Object{},
		Defs:       map[*ast.Ident]types.Object{},
		Types:      map[ast.Expr]types.TypeAndValue{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
}

// check type-checks the package ip of files, in dir, and keeps it.
func (c *Checker) check(ip, dir string, files []*ast.File) *types.Package {
	c.busy[ip] = true
	defer delete(c.busy, ip)

	bodies := c.opts.Full[dir]
	c.placeholders(files)

	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	if bodies {
		info = fullInfo()
	}

	conf := c.config(bodies)
	pkg, _ := conf.Check(ip, c.fset, files, info)
	c.pkgs[ip] = pkg
	c.keep(files, pkg, info)

	if bodies && c.opts.Tests[dir] {
		c.checkTests(ip, dir, pkg)
	}

	return pkg
}

// checkTests type-checks the test files of dir, whose package is ip,
// checked as pkg: apart from the package, as the go tool builds tests, so
// that a test file's declarations (a method, type int struct{}) don't
// change what production code means. The package's own test files are
// checked with its files, again, and the external test package imports
// that check.
func (c *Checker) checkTests(ip, dir string, pkg *types.Package) {
	files, xtest := c.files(dir, true)

	var tests []*ast.File
	for _, f := range files {
		if IsTest(c.fset.File(f.Pos()).Name()) {
			tests = append(tests, f)
		}
	}

	if len(tests) > 0 {
		c.placeholders(tests)

		info := fullInfo()
		conf := c.config(true)
		pkg, _ = conf.Check(ip, c.fset, files, info)
		c.keep(tests, pkg, info)
	}

	if len(xtest) == 0 {
		return
	}

	c.placeholders(xtest)

	info := fullInfo()
	conf := c.configWith(withPackage{c, pkg}, true)
	xpkg, _ := conf.Check(ip+"_test", c.fset, xtest, info)
	c.keep(xtest, xpkg, info)
}

// withPackage imports pkg for its import path, and the rest as its
// Checker does: an external test package imports its package with the
// package's test files.
type withPackage struct {
	c   *Checker
	pkg *types.Package
}

func (w withPackage) Import(ip string) (*types.Package, error) {
	return w.ImportFrom(ip, "", 0)
}

func (w withPackage) ImportFrom(ip, dir string, mode types.ImportMode) (*types.Package, error) {
	if w.pkg != nil && ip == w.pkg.Path() {
		return w.pkg, nil
	}

	return w.c.ImportFrom(ip, dir, mode)
}

// keep records the typed syntax of files, checked as pkg.
func (c *Checker) keep(files []*ast.File, pkg *types.Package, info *types.Info) {
	for _, f := range files {
		name := c.fset.File(f.Pos()).Name()
		c.infos[name] = &file{file: f, pkg: pkg, info: info}
	}
}

// placeholders declares, in the stub of each package outside the
// repository that files import, the names they use as types: a value's
// type is then known to be the package's, though not what it holds. A
// placeholder is an empty struct: its fields and methods are unknown,
// and an interface that embeds one is incomplete (see complete).
func (c *Checker) placeholders(files []*ast.File) {
	for _, f := range files {
		stubs := c.importedStubs(f)
		if len(stubs) == 0 {
			continue
		}

		typeExprs(f, func(e ast.Expr) {
			sel, ok := e.(*ast.SelectorExpr)
			if !ok {
				return
			}

			x, ok := sel.X.(*ast.Ident)
			if !ok || stubs[x.Name] == nil {
				return
			}

			stub := stubs[x.Name]
			if stub.Scope().Lookup(sel.Sel.Name) != nil {
				return
			}

			tn := types.NewTypeName(token.NoPos, stub, sel.Sel.Name, nil)
			types.NewNamed(tn, types.NewStruct(nil, nil), nil)
			stub.Scope().Insert(tn)
		})
	}
}

// importedStubs returns the stubs of the packages outside the repository
// f imports, by the name f refers to each with.
func (c *Checker) importedStubs(f *ast.File) map[string]*types.Package {
	out := map[string]*types.Package{}
	for _, is := range f.Imports {
		ip := strings.Trim(is.Path.Value, "`\"")
		if ip == "C" || ip == "unsafe" || c.dirOf(ip) != "" {
			continue
		}

		stub := c.stub(ip)
		if !c.stubs[stub] {
			continue
		}

		name := stub.Name()
		if is.Name != nil {
			name = is.Name.Name
		}

		if name != "_" && name != "." {
			out[name] = stub
		}
	}

	return out
}

// typeExprs calls visit with every expression of f in a type's place,
// and each part of one.
func typeExprs(f *ast.File, visit func(ast.Expr)) {
	var walk func(e ast.Expr)

	fields := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}

		for _, fd := range fl.List {
			walk(fd.Type)
		}
	}

	walk = func(e ast.Expr) {
		if e == nil {
			return
		}

		visit(e)

		switch e := e.(type) {
		case *ast.StarExpr:
			walk(e.X)
		case *ast.ParenExpr:
			walk(e.X)
		case *ast.ArrayType:
			walk(e.Elt)
		case *ast.MapType:
			walk(e.Key)
			walk(e.Value)
		case *ast.ChanType:
			walk(e.Value)
		case *ast.Ellipsis:
			walk(e.Elt)
		case *ast.FuncType:
			fields(e.TypeParams)
			fields(e.Params)
			fields(e.Results)
		case *ast.StructType:
			fields(e.Fields)
		case *ast.InterfaceType:
			fields(e.Methods)
		case *ast.IndexExpr:
			walk(e.X)
			walk(e.Index)
		case *ast.IndexListExpr:
			walk(e.X)
			for _, i := range e.Indices {
				walk(i)
			}
		case *ast.UnaryExpr: // ~T in a constraint
			walk(e.X)
		case *ast.BinaryExpr: // A | B in a constraint
			walk(e.X)
			walk(e.Y)
		}
	}

	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			fields(n.Recv)
		case *ast.FuncType:
			walk(n)
		case *ast.ValueSpec:
			walk(n.Type)
		case *ast.TypeSpec:
			fields(n.TypeParams)
			walk(n.Type)
		case *ast.CompositeLit:
			walk(n.Type)
		case *ast.TypeAssertExpr:
			walk(n.Type)
		case *ast.CallExpr:
			// new(T), make(T, n)
			if id, ok := n.Fun.(*ast.Ident); ok && len(n.Args) > 0 {
				if id.Name == "new" || id.Name == "make" {
					walk(n.Args[0])
				}
			}
		}

		return true
	})
}

// load checks the packages of dirs, with bodies, and their imports.
func (c *Checker) load(dirs []string) {
	slices.Sort(dirs)

	for _, dir := range dirs {
		if c.ctx.Err() != nil {
			return
		}

		_, _ = c.ImportFrom(c.importPath(dir), "", 0)
	}
}

// fileOf returns the typed syntax of the Go file p, loading its package.
// A file the build leaves out (store_windows.go, one with a build line,
// _draft.go) is checked apart (see variant).
func (c *Checker) fileOf(p string) *file {
	if tf, ok := c.infos[p]; ok {
		return tf
	}

	c.load([]string{path.Dir(p)})
	if tf, ok := c.infos[p]; ok {
		return tf
	}

	tf := c.variant(p)
	c.infos[p] = tf

	return tf
}

// variant checks the Go file p, which the default build leaves out, with
// the files of its package a build that takes it takes too (see buildOf),
// or, when none does (_draft.go, //go:build ignore), those every build
// takes (see everyBuildTargets): what it uses from them is told, what it
// uses from its siblings of another build is unknown.
func (c *Checker) variant(p string) *file {
	s := c.source(p)
	if s == nil {
		return nil
	}

	dir := path.Dir(p)
	files := []*ast.File{s.file}
	b := c.buildOf(p)

	for _, n := range c.dirs[dir] {
		q := path.Join(dir, n)
		if q == p {
			continue
		}

		// A test file is seen only by test files.
		if IsTest(n) && !IsTest(p) {
			continue
		}

		other := c.source(q)
		if other == nil || other.file.Name.Name != s.file.Name.Name {
			continue
		}

		if b != nil && c.takes(b, q) || b == nil && c.everyBuild(dir, n) {
			files = append(files, other.file)
		}
	}

	c.placeholders(files)

	info := fullInfo()
	conf := c.config(true)
	pkg, _ := conf.Check(c.importPath(dir), c.fset, files, info)

	return &file{
		file:    s.file,
		pkg:     pkg,
		info:    info,
		build:   b,
		unbuilt: b == nil,
	}
}

// buildOf returns the first of variantTargets that takes the Go file p,
// with cgo or without, with no tags or the tags its build line names, or
// nil when none does.
func (c *Checker) buildOf(p string) *build.Context {
	if Ignored(p) {
		return nil
	}

	tagSets := [][]string{nil}
	if tags := c.buildTags(p); len(tags) > 0 {
		tagSets = append(tagSets, tags)
	}

	for _, t := range variantTargets {
		for _, cgo := range []bool{true, false} {
			for _, tags := range tagSets {
				b := withTarget(c.bctx, t[0], t[1])
				b.CgoEnabled = cgo
				b.BuildTags = tags

				if ok, err := b.MatchFile(path.Dir(p), path.Base(p)); err == nil && ok {
					return &b
				}
			}
		}
	}

	return nil
}

// buildTags returns the tags the build line of the Go file p names that
// a build may be asked for: not a system, an architecture, cgo, a
// toolchain's or ignore, which marks a file no build takes.
func (c *Checker) buildTags(p string) []string {
	s := c.source(p)
	if s == nil {
		return nil
	}

	var tags []string
	for _, cg := range s.file.Comments {
		if cg.Pos() > s.file.Package {
			break
		}

		for _, cm := range cg.List {
			if !constraint.IsGoBuild(cm.Text) {
				continue
			}

			expr, err := constraint.Parse(cm.Text)
			if err != nil {
				continue
			}

			expr.Eval(func(tag string) bool {
				if askable(tag) && !slices.Contains(tags, tag) {
					tags = append(tags, tag)
				}
				return false
			})
		}
	}

	return tags
}

// askable reports whether a build may be asked for tag with -tags: not a
// system, an architecture, cgo, a Go version, a feature tag (amd64.v2),
// a toolchain's (gc, unix) or ignore.
func askable(tag string) bool {
	switch {
	case knownOS[tag], knownArch[tag]:
		return false
	case strings.HasPrefix(tag, "go1."), strings.Contains(tag, "."):
		return false
	}

	switch tag {
	case "cgo", "gc", "gccgo", "unix", "ignore":
		return false
	}

	return true
}

// knownOS and knownArch are the systems and architectures a build line
// may name, as go/build knows them.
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

// IsTest reports whether p is a Go test file.
func IsTest(p string) bool {
	return strings.HasSuffix(p, "_test.go")
}
