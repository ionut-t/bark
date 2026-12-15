package golang

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

// defLabels returns defs as "path:line name", with their label if any.
func defLabels(defs []Def) []string {
	var out []string
	for _, d := range defs {
		s := d.Path + ":" + strconv.Itoa(d.Line) + " " + d.Name
		if d.Label != "" {
			s += " (" + d.Label + ")"
		}
		out = append(out, s)
	}

	return out
}

func TestChecker_Definitions(t *testing.T) {
	// A call through an interface is the interface, with the method read,
	// and its implementations one step further; a type from outside the
	// repository is unknown and left out.
	app := "package app\n\n" +
		"import (\n\t\"example.com/m/store\"\n\t\"github.com/x/log\"\n)\n\n" +
		"func Run(s store.Store, l log.Logger) {\n" +
		"\t_ = s.Load(\"k\")\n" +
		"}\n"
	repo := memRepo{
		"go.mod": "module example.com/m\n",
		"store/store.go": "package store\n\n" +
			"type Store interface {\n\tLoad(key string) Value\n}\n\n" +
			"type Value struct{}\n",
		"store/disk.go": "package store\n\n" +
			"type Disk struct{}\n\n" +
			"func (d *Disk) Load(key string) Value {\n\treturn Value{}\n}\n",
		"app/app.go": app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {8: true, 9: true}})

	assert.Equal(t, []string{"store/store.go:3 Store"}, defLabels(got.Types))
	assert.Equal(t, []string{"store/store.go:3 Store"}, defLabels(got.Calls))
	assert.Equal(t, map[string]bool{"Load": true}, got.Calls[0].Accessed)
	assert.Equal(t, []Span{{Start: 4, End: 4}}, got.Calls[0].Members["Load"])
	assert.Equal(t, []string{
		"store/disk.go:5 Load (Disk.Load implements Store.Load)",
		"store/store.go:7 Value",
	}, defLabels(got.Deeper))
}

func TestChecker_IncompleteInterfaceHasNoImplementations(t *testing.T) {
	// An interface that embeds one from outside the repository may declare
	// any method: what implements it can't be told.
	app := "package app\n\nimport \"example.com/m/store\"\n\nfunc Run(s store.Store) {\n\ts.Load()\n}\n"
	repo := memRepo{
		"go.mod": "module example.com/m\n",
		"store/store.go": "package store\n\nimport \"io\"\n\n" +
			"type Store interface {\n\tio.Closer\n\tLoad()\n}\n",
		"store/disk.go": "package store\n\ntype Disk struct{}\n\nfunc (d *Disk) Load() {}\n\nfunc (d *Disk) Close() error { return nil }\n",
		"app/app.go":    app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"store/store.go:5 Store"}, defLabels(got.Calls))
	assert.Empty(t, got.Deeper)
}

func TestChecker_TestHelpersImplementNothingForProductionCalls(t *testing.T) {
	// Fakes in a test helper file (test_helpers.go) aren't implementations
	// a production call reaches.
	app := "package app\n\nimport \"example.com/m/flags\"\n\nfunc Run(f flags.Flags) {\n\tf.On()\n}\n"
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"flags/flags.go":        "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"flags/manager.go":      "package flags\n\ntype Manager struct{}\n\nfunc (m *Manager) On() bool {\n\treturn true\n}\n",
		"store/test_helpers.go": "package store\n\ntype fakeFlags struct{}\n\nfunc (f *fakeFlags) On() bool {\n\treturn true\n}\n",
		"app/app.go":            app,
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"flags/manager.go:5 On (Manager.On implements Flags.On)"}, defLabels(got.Deeper))
}

func TestChecker_ImplementationsOfTheSelectedInterface(t *testing.T) {
	// A call on a ReadCloser of a method Reader declares shows Reader, and
	// what implements ReadCloser, not what implements only Reader.
	rw := "package rw\n\n" +
		"type Reader interface {\n\tRead()\n}\n\n" +
		"type ReadCloser interface {\n\tReader\n\tClose()\n}\n\n" +
		"type file struct{}\n\nfunc (f *file) Read() {}\n\n" +
		"type conn struct{}\n\nfunc (c *conn) Read() {}\n\nfunc (c *conn) Close() {}\n"
	app := "package app\n\nimport \"example.com/m/rw\"\n\nfunc Run(rc rw.ReadCloser) {\n\trc.Read()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "rw/rw.go": rw, "app/app.go": app}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"rw/rw.go:3 Reader"}, defLabels(got.Calls))
	assert.Equal(t, []string{
		"rw/rw.go:" + strconv.Itoa(lineOf(t, rw, "func (c *conn) Read")) + " Read (conn.Read implements Reader.Read)",
		"rw/rw.go:3 Reader",
	}, defLabels(got.Deeper))
}

func TestChecker_DefinitionsInGeneratedFiles(t *testing.T) {
	// A //line directive names another file's lines: definitions are
	// where the file itself has them.
	gen := "package store\n\n//line store.proto:100\nfunc Open() {}\n"
	app := "package app\n\nimport \"example.com/m/store\"\n\n//line app.tmpl:1\nfunc Run() {\n\tstore.Open()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "store/gen.go": gen, "app/app.go": app}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {7: true}})

	assert.Equal(t, []string{"store/gen.go:4 Open"}, defLabels(got.Calls))
}

func TestChecker_DefinitionsPastAnOutsideEmbedding(t *testing.T) {
	// A promoted method an outside type, embedded no deeper, may shadow is
	// unknown.
	app := "package app\n\n" +
		"import \"github.com/x/ext\"\n\n" +
		"type Repo struct{}\n\nfunc (Repo) Run() {}\n\n" +
		"type Inner struct {\n\tRepo\n}\n\n" +
		"type Outer struct {\n\tInner\n\text.Base\n}\n\n" +
		"func use(o Outer) {\n\to.Run()\n}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "app/app.go": app}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {lineOf(t, app, "o.Run()"): true}})

	assert.Empty(t, got.Calls)
}

// fakeFlagsRepo is a repository with an interface, a production
// implementation and test fakes: one in a test helper file of another
// package, one in a test file of the caller's.
func fakeFlagsRepo(app, appTest string) memRepo {
	return memRepo{
		"go.mod":                  "module example.com/m\n",
		"flags/flags.go":          "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"flags/manager.go":        "package flags\n\ntype Manager struct{}\n\nfunc (m *Manager) On() bool {\n\treturn true\n}\n",
		"support/test_helpers.go": "package support\n\ntype FakeFlags struct{}\n\nfunc (f *FakeFlags) On() bool {\n\treturn true\n}\n",
		"app/fake_test.go":        "package app\n\ntype fakeFlags struct{}\n\nfunc (f fakeFlags) On() bool {\n\treturn true\n}\n",
		"app/app.go":              app,
		"app/app_test.go":         appTest,
	}
}

func TestChecker_TestFakesImplementForTestCalls(t *testing.T) {
	// A test call reaches test fakes: those of test helper files, and of
	// its own package's test files.
	appTest := "package app\n\nimport \"example.com/m/flags\"\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n"
	repo := fakeFlagsRepo("package app\n", appTest)
	c := newCheckerWithTests(t, repo, []string{"app"})
	c.opts.MaxImplementations = 3

	got := c.Definitions(map[string]map[int]bool{"app/app_test.go": {6: true}})

	assert.ElementsMatch(t, []string{
		"flags/manager.go:5 On (Manager.On implements Flags.On)",
		"support/test_helpers.go:5 On (FakeFlags.On implements Flags.On)",
		"app/fake_test.go:5 On (fakeFlags.On implements Flags.On)",
	}, defLabels(got.Deeper))
}

func TestChecker_TestAndProductionCallsOfOneMethod(t *testing.T) {
	// The same interface method called from production and from a test:
	// the interface is shown once, and the test call reaches the fakes.
	call := "import \"example.com/m/flags\"\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n"
	repo := fakeFlagsRepo("package app\n\n"+call, "package app\n\n"+call)
	c := newCheckerWithTests(t, repo, []string{"app"})
	c.opts.MaxImplementations = 3

	got := c.Definitions(map[string]map[int]bool{
		"app/app.go":      {6: true},
		"app/app_test.go": {6: true},
	})

	assert.Equal(t, []string{"flags/flags.go:3 Flags"}, defLabels(got.Calls))
	assert.ElementsMatch(t, []string{
		"flags/manager.go:5 On (Manager.On implements Flags.On)",
		"support/test_helpers.go:5 On (FakeFlags.On implements Flags.On)",
		"app/fake_test.go:5 On (fakeFlags.On implements Flags.On)",
	}, defLabels(got.Deeper))
}

func TestChecker_DefinitionsOfAPlatformFile(t *testing.T) {
	// A Windows file is checked with its Windows siblings, and the
	// packages it imports as Windows takes them.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"sys/sys.go":            "package sys\n",
		"sys/use_windows.go":    "package sys\n\nimport \"example.com/m/disk\"\n\nfunc Use() {\n\thelper()\n\tdisk.Open()\n}\n",
		"sys/helper_windows.go": "package sys\n\nfunc helper() {}\n",
		"sys/helper_linux.go":   "package sys\n\nfunc helper() {}\n",
		"disk/open_linux.go":    "package disk\n\nfunc Open() {}\n",
		"disk/open_windows.go":  "package disk\n\nfunc Open() {}\n",
	}
	c := newChecker(t, repo, "sys")

	got := c.Definitions(map[string]map[int]bool{"sys/use_windows.go": {6: true, 7: true}})

	assert.Equal(t, []string{"sys/helper_windows.go:3 helper", "disk/open_windows.go:3 Open"}, defLabels(got.Calls))
}

func TestChecker_DefinitionsOfAPackageNamedLikeATest(t *testing.T) {
	// fixtures.go, no test file, may declare package fixtures_test.
	repo := memRepo{
		"go.mod":               "module example.com/m\n",
		"fixtures/fixtures.go": "package fixtures_test\n\nfunc Load() {}\n",
		"app/app.go":           "package app\n\nimport fixtures \"example.com/m/fixtures\"\n\nfunc Run() {\n\tfixtures.Load()\n}\n",
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.Equal(t, []string{"fixtures/fixtures.go:3 Load"}, defLabels(got.Calls))
}

func TestChecker_InterfacesEmbeddingKnownContracts(t *testing.T) {
	// error and an inline interface declare all their methods: an
	// interface embedding them is complete.
	tests := map[string]string{
		"error":            "error",
		"inline interface": "interface{ Error() string }",
	}

	for name, embed := range tests {
		t.Run(name, func(t *testing.T) {
			repo := memRepo{
				"go.mod": "module example.com/m\n",
				"store/store.go": "package store\n\n" +
					"type Store interface {\n\t" + embed + "\n\tClose()\n}\n\n" +
					"type Disk struct{}\n\nfunc (d *Disk) Error() string {\n\treturn \"\"\n}\n\nfunc (d *Disk) Close() {}\n",
				"app/app.go": "package app\n\nimport \"example.com/m/store\"\n\nfunc Run(s store.Store) {\n\ts.Close()\n}\n",
			}
			c := newChecker(t, repo, "app")

			got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

			assert.Equal(t, []string{"store/store.go:14 Close (Disk.Close implements Store.Close)"}, defLabels(got.Deeper))
		})
	}
}

func TestChecker_DefinitionsOfAPlatformFileThroughAnImport(t *testing.T) {
	// A Windows file's imports are checked for Windows: there Handle has
	// its own Close, not Common's.
	repo := memRepo{
		"go.mod":                 "module example.com/m\n",
		"disk/common.go":         "package disk\n\ntype Common struct{}\n\nfunc (Common) Close() {}\n",
		"disk/handle_linux.go":   "package disk\n\ntype Handle struct {\n\tCommon\n}\n",
		"disk/handle_windows.go": "package disk\n\ntype Handle struct{}\n\nfunc (Handle) Close() {}\n",
		"app/app.go":             "package app\n",
		"app/use_windows.go":     "package app\n\nimport \"example.com/m/disk\"\n\nfunc Use(h disk.Handle) {\n\th.Close()\n}\n",
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/use_windows.go": {6: true}})

	assert.Equal(t, []string{"disk/handle_windows.go:5 Close"}, defLabels(got.Calls))
}

func TestChecker_ImplementationsForAPlatformFile(t *testing.T) {
	// A Windows call reaches Windows implementations, of an interface
	// declared for Windows alone too.
	repo := memRepo{
		"go.mod":                "module example.com/m\n",
		"disk/store_windows.go": "package disk\n\ntype Store interface {\n\terror\n\tClose()\n}\n",
		"disk/file_linux.go":    "package disk\n\ntype File struct{}\n\nfunc (File) Error() string {\n\treturn \"\"\n}\n\nfunc (File) Close() {}\n",
		"disk/file_windows.go":  "package disk\n\ntype File struct{}\n\nfunc (File) Error() string {\n\treturn \"\"\n}\n\nfunc (File) Close() {}\n",
		"disk/disk.go":          "package disk\n",
		"app/app.go":            "package app\n",
		"app/use_windows.go":    "package app\n\nimport \"example.com/m/disk\"\n\nfunc Use(s disk.Store) {\n\ts.Close()\n}\n",
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/use_windows.go": {6: true}})

	assert.Equal(t, []string{"disk/store_windows.go:3 Store"}, defLabels(got.Calls))
	assert.Equal(t, []string{"disk/file_windows.go:9 Close (File.Close implements Store.Close)"}, defLabels(got.Deeper))
}

func TestChecker_ExternalTestsReachTheirPackagesFakes(t *testing.T) {
	// package app_test sees what app's test files export.
	repo := fakeFlagsRepo("package app\n", "package app\n")
	delete(repo, "app/fake_test.go")
	repo["app/export_test.go"] = "package app\n\ntype Fake struct{}\n\nfunc (Fake) On() bool {\n\treturn true\n}\n"
	repo["app/x_test.go"] = "package app_test\n\nimport (\n\t\"example.com/m/app\"\n\t\"example.com/m/flags\"\n)\n\nvar _ flags.Flags = app.Fake{}\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n"
	c := newCheckerWithTests(t, repo, []string{"app"})
	c.opts.MaxImplementations = 3

	got := c.Definitions(map[string]map[int]bool{"app/x_test.go": {11: true}})

	assert.ElementsMatch(t, []string{
		"flags/manager.go:5 On (Manager.On implements Flags.On)",
		"support/test_helpers.go:5 On (FakeFlags.On implements Flags.On)",
		"app/export_test.go:5 On (Fake.On implements Flags.On)",
	}, defLabels(got.Deeper))
}

func TestChecker_TestCallsOfTwoPackages(t *testing.T) {
	// Each test call reaches its own package's fakes.
	call := "import \"example.com/m/flags\"\n\nfunc check(f flags.Flags) {\n\tf.On()\n}\n"
	fake := "\n\ntype fake struct{}\n\nfunc (fake) On() bool {\n\treturn true\n}\n"
	repo := memRepo{
		"go.mod":         "module example.com/m\n",
		"flags/flags.go": "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"a/a.go":         "package a\n",
		"a/a_test.go":    "package a\n\n" + call,
		"a/fake_test.go": "package a" + fake,
		"b/b.go":         "package b\n",
		"b/b_test.go":    "package b\n\n" + call,
		"b/fake_test.go": "package b" + fake,
	}
	c := newCheckerWithTests(t, repo, []string{"a", "b"})

	got := c.Definitions(map[string]map[int]bool{
		"a/a_test.go": {6: true},
		"b/b_test.go": {6: true},
	})

	assert.ElementsMatch(t, []string{
		"a/fake_test.go:5 On (fake.On implements Flags.On)",
		"b/fake_test.go:5 On (fake.On implements Flags.On)",
	}, defLabels(got.Deeper))
}

func TestChecker_DefinitionsOfATaggedFile(t *testing.T) {
	// A file is checked for a build its build line asks for, with the
	// siblings of that build.
	tests := map[string]string{
		"a negated tag":      "integration && !legacy",
		"an alternative":     "e2e || (windows && never)",
		"a tag and a system": "linux && integration",
	}

	for name, expr := range tests {
		t.Run(name, func(t *testing.T) {
			repo := memRepo{
				"go.mod":                      "module example.com/m\n",
				"store/store.go":              "package store\n",
				"store/use.go":                "//go:build " + expr + "\n\npackage store\n\nfunc use() {\n\thelper()\n}\n",
				"store/helper_integration.go": "//go:build integration || e2e\n\npackage store\n\nfunc helper() {}\n",
			}
			c := newChecker(t, repo, "store")

			got := c.Definitions(map[string]map[int]bool{"store/use.go": {6: true}})

			assert.Equal(t, []string{"store/helper_integration.go:5 helper"}, defLabels(got.Calls))
		})
	}
}

func TestChecker_ImplementationsOnOneLine(t *testing.T) {
	// Two methods on one line are two implementations.
	repo := memRepo{
		"go.mod":         "module example.com/m\n",
		"flags/flags.go": "package flags\n\ntype Flags interface {\n\tOn() bool\n}\n",
		"flags/impl.go":  "package flags\n\ntype A struct{}\n\ntype B struct{}\n\nfunc (A) On() bool { return true }; func (B) On() bool { return true }\n",
		"app/app.go":     "package app\n\nimport \"example.com/m/flags\"\n\nfunc Run(f flags.Flags) {\n\tf.On()\n}\n",
	}
	c := newChecker(t, repo, "app")

	got := c.Definitions(map[string]map[int]bool{"app/app.go": {6: true}})

	assert.ElementsMatch(t, []string{
		"flags/impl.go:7 On (A.On implements Flags.On)",
		"flags/impl.go:7 On (B.On implements Flags.On)",
	}, defLabels(got.Deeper))
}
