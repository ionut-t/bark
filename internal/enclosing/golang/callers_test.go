package golang

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChecker_Callers(t *testing.T) {
	// Calls of the method itself, and through an interface its type
	// implements; not those of a same-named method of another type.
	size := "package tui\n\n" +
		"type Sizer interface {\n\tsetSize(n int)\n}\n\n" +
		"type list struct{}\n\nfunc (l *list) setSize(n int) {}\n\n" +
		"type other struct{}\n\nfunc (o *other) setSize(n int) {}\n"
	use := "package tui\n\n" +
		"func a(l *list) {\n\tl.setSize(1)\n}\n\n" +
		"func b(s Sizer) {\n\ts.setSize(1)\n}\n\n" +
		"func c(o *other) {\n\to.setSize(1)\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "tui/size.go": size, "tui/use.go": use}
	c := newChecker(t, repo, "tui")

	got := c.Callers("tui/size.go", "setSize", 9, 9, []string{"tui/use.go"})

	assert.Equal(t, []CallSite{
		{Path: "tui/use.go", Line: 4},
		{Path: "tui/use.go", Line: 8, Through: "Sizer"},
	}, got)
}

func TestChecker_CallersThroughTheSelectedInterface(t *testing.T) {
	// A call is through the interface it's made on, not the one declaring
	// the method: a type with Read alone isn't called through ReadCloser.
	rw := "package rw\n\n" +
		"type Reader interface {\n\tRead()\n}\n\n" +
		"type ReadCloser interface {\n\tReader\n\tClose()\n}\n\n" +
		"type file struct{}\n\nfunc (f *file) Read() {}\n"
	use := "package rw\n\n" +
		"func a(r Reader) {\n\tr.Read()\n}\n\n" +
		"func b(rc ReadCloser) {\n\trc.Read()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "rw/rw.go": rw, "rw/use.go": use}
	c := newChecker(t, repo, "rw")

	l := lineOf(t, rw, "func (f *file) Read")
	got := c.Callers("rw/rw.go", "Read", l, l, []string{"rw/use.go"})

	assert.Equal(t, []CallSite{{Path: "rw/use.go", Line: 4, Through: "Reader"}}, got)
}

func TestChecker_CallersOfGeneratedFiles(t *testing.T) {
	// A //line directive names another file's lines; the diff's are the
	// file's own.
	gen := "package store\n\n//line store.proto:100\nfunc Open() {}\n"
	use := "package app\n\nimport \"example.com/m/store\"\n\nfunc Run() {\n\tstore.Open()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "store/gen.go": gen, "app/app.go": use}
	c := newChecker(t, repo, "app", "store")

	got := c.Callers("store/gen.go", "Open", 4, 4, []string{"app/app.go"})

	assert.Equal(t, []CallSite{{Path: "app/app.go", Line: 6}}, got)
}

func TestChecker_CallersPastAnOutsideEmbedding(t *testing.T) {
	// An outside type's members are unknown: embedded no deeper than the
	// method promoted, it may hold the method Go selects instead.
	app := "package app\n\n" +
		"import \"github.com/x/ext\"\n\n" +
		"type Repo struct{}\n\nfunc (Repo) Run() {}\n\n" +
		"type Inner struct {\n\tRepo\n}\n\n" +
		"type Outer struct {\n\tInner\n\text.Base\n}\n\n" +
		"type Plain struct {\n\tInner\n}\n\n" +
		"func use(o Outer, p Plain) {\n\to.Run()\n\tp.Run()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "app/app.go": app}
	c := newChecker(t, repo, "app")

	l := lineOf(t, app, "func (Repo) Run")
	got := c.Callers("app/app.go", "Run", l, l, []string{"app/app.go"})

	assert.Equal(t, []CallSite{{Path: "app/app.go", Line: lineOf(t, app, "p.Run()")}}, got)
}

func TestChecker_CallersWithTestDeclarations(t *testing.T) {
	// A method a test file declares is in the test build only: through
	// it a type implements an interface for tests, not for production.
	size := "package tui\n\n" +
		"type Sizer interface {\n\tsetSize(n int)\n\treset()\n}\n\n" +
		"type list struct{}\n\nfunc (l *list) setSize(n int) {}\n"
	use := "package tui\n\nfunc b(s Sizer) {\n\ts.setSize(1)\n}\n"
	repo := memRepo{
		"go.mod":           "module example.com/m\n",
		"tui/size.go":      size,
		"tui/use.go":       use,
		"tui/list_test.go": "package tui\n\nfunc (l *list) reset() {}\n",
		"tui/use_test.go":  "package tui\n\nfunc c(s Sizer) {\n\ts.setSize(2)\n}\n",
	}
	c := newCheckerWithTests(t, repo, []string{"tui"})

	l := lineOf(t, size, "func (l *list) setSize")
	got := c.Callers("tui/size.go", "setSize", l, l, []string{"tui/use.go", "tui/use_test.go"})

	assert.Equal(t, []CallSite{{Path: "tui/use_test.go", Line: 4, Through: "Sizer"}}, got)
}

func TestChecker_CallersInFilesNoBuildTakes(t *testing.T) {
	// Go never builds a file named _x.go or .x.go, nor one under testdata:
	// a call there calls nothing. A Windows file is built, by Windows.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"store/store.go":        "package store\n\nfunc F() {}\n",
		"store/use.go":          "package store\n\nfunc a() {\n\tF()\n}\n",
		"store/use_windows.go":  "package store\n\nfunc b() {\n\tF()\n}\n",
		"store/_scratch.go":     "package store\n\nfunc c() {\n\tF()\n}\n",
		"store/.draft.go":       "package store\n\nfunc d() {\n\tF()\n}\n",
		"store/testdata/use.go": "package testdata\n\nimport \"example.com/m/store\"\n\nfunc e() {\n\tstore.F()\n}\n",
	}
	c := newChecker(t, repo, "store", "store/testdata")

	files := []string{"store/.draft.go", "store/_scratch.go", "store/testdata/use.go", "store/use.go", "store/use_windows.go"}
	got := c.Callers("store/store.go", "F", 3, 3, files)

	assert.Equal(t, []CallSite{
		{Path: "store/use.go", Line: 4},
		{Path: "store/use_windows.go", Line: 4},
	}, got)
}

func TestChecker_CallersOfOneBuildsMethod(t *testing.T) {
	// File declares Read for Linux and for Windows: a call in the Linux
	// build reaches the Linux one only.
	rw := "package rw\n\ntype Reader interface {\n\tRead()\n}\n"
	file := "package rw\n\ntype File struct{}\n\nfunc (f *File) Read() {}\n"
	repo := memRepo{
		"go.mod":             "module example.com/m\n",
		"rw/rw.go":           rw,
		"rw/file_linux.go":   file,
		"rw/file_windows.go": file,
		"rw/use.go":          "package rw\n\nfunc a(r Reader) {\n\tr.Read()\n}\n",
	}
	c := newChecker(t, repo, "rw")

	assert.Empty(t, c.Callers("rw/file_windows.go", "Read", 5, 5, []string{"rw/use.go"}))
	assert.Equal(t, []CallSite{{Path: "rw/use.go", Line: 4, Through: "Reader"}},
		c.Callers("rw/file_linux.go", "Read", 5, 5, []string{"rw/use.go"}))
}

func TestChecker_CallersInFilesOfOtherBuilds(t *testing.T) {
	// A file some build takes calls, though none of the builds tried
	// takes it; one no build takes doesn't.
	call := "package store\n\nfunc a() {\n\tF()\n}\n"
	repo := memRepo{
		"go.mod":                  "module example.com/m\n",
		"store/store.go":          "package store\n\nfunc F() {}\n",
		"store/use_linux_mips.go": call,
		"store/fast.go":           "//go:build amd64.v3\n\n" + call,
		"store/gen.go":            "//go:build ignore\n\n" + call,
	}
	c := newChecker(t, repo, "store")

	files := []string{"store/fast.go", "store/gen.go", "store/use_linux_mips.go"}
	got := c.Callers("store/store.go", "F", 3, 3, files)

	assert.Equal(t, []CallSite{
		{Path: "store/fast.go", Line: 6},
		{Path: "store/use_linux_mips.go", Line: 4},
	}, got)
}

func TestChecker_CallersPastAnOutsideEmbeddingReachedTwice(t *testing.T) {
	// S is embedded at depth 1 and, through Long, at depth 2: by the
	// shorter path the outside type it holds is as deep as Run.
	app := "package app\n\n" +
		"import \"github.com/x/ext\"\n\n" +
		"type Repo struct{}\n\nfunc (Repo) Run() {}\n\n" +
		"type Mid struct {\n\tRepo\n}\n\n" +
		"type Inner struct {\n\tMid\n}\n\n" +
		"type T struct {\n\text.Base\n}\n\n" +
		"type S struct {\n\tT\n}\n\n" +
		"type Long struct {\n\tS\n}\n\n" +
		"type Outer struct {\n\tLong\n\tS\n\tInner\n}\n\n" +
		"func use(o Outer) {\n\to.Run()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "app/app.go": app}
	c := newChecker(t, repo, "app")

	l := lineOf(t, app, "func (Repo) Run")
	assert.Empty(t, c.Callers("app/app.go", "Run", l, l, []string{"app/app.go"}))
}

func TestChecker_CallersThroughAnotherPackagesInterface(t *testing.T) {
	// The caller sees File only through its build's disk: a Linux call
	// through Reader reaches the Linux Read, not the Windows one.
	file := "package disk\n\ntype File struct{}\n\nfunc (f *File) Read() {}\n"
	repo := memRepo{
		"go.mod":                 "module example.com/m\n",
		"contracts/contracts.go": "package contracts\n\ntype Reader interface {\n\tRead()\n}\n",
		"disk/file_linux.go":     file,
		"disk/file_windows.go":   file,
		"app/app.go":             "package app\n\nimport \"example.com/m/contracts\"\n\nfunc a(r contracts.Reader) {\n\tr.Read()\n}\n",
	}
	c := newChecker(t, repo, "app", "disk")

	assert.Empty(t, c.Callers("disk/file_windows.go", "Read", 5, 5, []string{"app/app.go"}))
	assert.Equal(t, []CallSite{{Path: "app/app.go", Line: 6, Through: "Reader"}},
		c.Callers("disk/file_linux.go", "Read", 5, 5, []string{"app/app.go"}))
}

func TestChecker_CallersInLegacyIgnoredFiles(t *testing.T) {
	// A // +build ignore line, with no //go:build line, keeps the file out
	// of every build.
	repo := memRepo{
		"go.mod":         "module example.com/m\n",
		"store/store.go": "package store\n\nfunc F() {}\n",
		"store/gen.go":   "// +build ignore\n\npackage store\n\nfunc a() {\n\tF()\n}\n",
	}
	c := newChecker(t, repo, "store")

	assert.Empty(t, c.Callers("store/store.go", "F", 3, 3, []string{"store/gen.go"}))
}

func TestChecker_CallersOfATestFakeFromAnExternalTest(t *testing.T) {
	// An external test that doesn't import its package calls the fake
	// its package's test files declare, through an interface.
	fake := "package app\n\ntype Fake struct{}\n\nfunc (Fake) On() bool {\n\treturn true\n}\n"
	repo := memRepo{
		"go.mod":             "module example.com/m\n",
		"flags/flags.go":     "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"app/app.go":         "package app\n",
		"app/export_test.go": fake,
		"app/x_test.go":      "package app_test\n\nimport \"example.com/m/flags\"\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n",
	}
	c := newCheckerWithTests(t, repo, []string{"app"})

	got := c.Callers("app/export_test.go", "On", 5, 5, []string{"app/x_test.go"})

	assert.Equal(t, []CallSite{{Path: "app/x_test.go", Line: 6, Through: "Flags"}}, got)
}

func TestChecker_CallersOfATestFakeFromAnotherPackagesTest(t *testing.T) {
	// app's test files aren't in other's test build: other's test can't
	// call app's fake.
	repo := memRepo{
		"go.mod":             "module example.com/m\n",
		"flags/flags.go":     "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"app/app.go":         "package app\n",
		"app/export_test.go": "package app\n\ntype Fake struct{}\n\nfunc (Fake) On() bool {\n\treturn true\n}\n",
		"other/other.go":     "package other\n",
		"other/x_test.go":    "package other_test\n\nimport \"example.com/m/flags\"\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n",
	}
	c := newCheckerWithTests(t, repo, []string{"app", "other"})

	assert.Empty(t, c.Callers("app/export_test.go", "On", 5, 5, []string{"other/x_test.go"}))
}
