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
// their function bodies and test files; the others, which they import,
// without bodies.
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
	// and Tests those checked with their test files too: a test file's
	// declarations may change what production code means (type int
	// struct{}), so they're read only where a test file is targeted.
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
	bctx.GOOS = targetOS
	bctx.GOARCH = targetArch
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

	return bctx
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
	name := majorityPackage(srcs)

	for _, s := range srcs {
		if s == nil {
			continue
		}

		clause := s.file.Name.Name
		switch {
		case clause == name:
			pkg = append(pkg, s.file)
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

// majorityPackage returns the package clause most of srcs declare,
// leaving out external test packages; on a tie, the first by name.
func majorityPackage(srcs []*source) string {
	count := map[string]int{}
	for _, s := range srcs {
		if s != nil && !strings.HasSuffix(s.file.Name.Name, "_test") {
			count[s.file.Name.Name]++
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
		files, _ = c.files(dir, c.opts.Full[dir] && c.opts.Tests[dir])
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
	return types.Config{
		Importer:                 c,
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
		c.checkExternalTests(ip, dir)
	}

	return pkg
}

// checkExternalTests type-checks the external test package of dir, whose
// package is ip, if it has one.
func (c *Checker) checkExternalTests(ip, dir string) {
	_, xtest := c.files(dir, true)
	if len(xtest) == 0 {
		return
	}

	c.placeholders(xtest)

	info := fullInfo()
	conf := c.config(true)
	pkg, _ := conf.Check(ip+"_test", c.fset, xtest, info)
	c.keep(xtest, pkg, info)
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
// A file the build leaves out (store_windows.go, _draft.go, one with a
// build line) is checked with the files of its package every build takes:
// what it uses from them is told, what it uses from its siblings of the
// same build is unknown.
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

// variant checks the Go file p, which the build leaves out, with the
// files of its package every build takes (see everyBuildTargets).
func (c *Checker) variant(p string) *file {
	s := c.source(p)
	if s == nil {
		return nil
	}

	dir := path.Dir(p)
	files := []*ast.File{s.file}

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

		if c.everyBuild(dir, n) {
			files = append(files, other.file)
		}
	}

	c.placeholders(files)

	info := fullInfo()
	conf := c.config(true)
	pkg, _ := conf.Check(c.importPath(dir), c.fset, files, info)

	return &file{file: s.file, pkg: pkg, info: info}
}

// everyBuild reports whether every build takes the file name of dir.
func (c *Checker) everyBuild(dir, name string) bool {
	for _, b := range everyBuildTargets {
		bctx := c.bctx
		bctx.GOOS, bctx.GOARCH = b[0], b[1]

		if ok, err := bctx.MatchFile(dir, name); err != nil || !ok {
			return false
		}
	}

	return true
}

// IsTest reports whether p is a Go test file.
func IsTest(p string) bool {
	return strings.HasSuffix(p, "_test.go")
}
