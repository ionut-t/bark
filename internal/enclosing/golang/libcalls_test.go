package golang

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChecker_LibraryCalls(t *testing.T) {
	// A function an import binds, a method of a value of an outside type
	// and an outside type's literal are library calls; the repository's
	// own are not.
	app := "package app\n\n" +
		"import (\n\t\"example.com/m/store\"\n\t\"k8s.io/klog/v2\"\n)\n\n" +
		"func Run(l klog.Logger) {\n" +
		"\tklog.Info(\"x\")\n" +
		"\tl.Info(\"y\")\n" +
		"\t_ = klog.Options{}\n" +
		"\tstore.Open()\n" +
		"}\n"
	repo := memRepo{
		"go.mod":         "module example.com/m\n",
		"store/store.go": "package store\n\nfunc Open() {}\n",
		"app/app.go":     app,
	}
	c := newChecker(t, repo, "app")

	got := c.LibraryCalls("app/app.go", map[int]bool{9: true, 10: true, 11: true, 12: true})

	assert.Equal(t, []LibraryCall{
		{Line: 9, Call: "klog.Info", Package: "k8s.io/klog/v2"},
		{Line: 10, Call: "l.Info", Package: "k8s.io/klog/v2", Method: true, Type: "Logger"},
		{Line: 11, Call: "klog.Options", Package: "k8s.io/klog/v2"},
	}, got)
}

func TestChecker_LibraryCallsOfIndexedValues(t *testing.T) {
	// pkg.F[int]() instantiates a library function; pkg.Handlers["k"]()
	// calls a value of a map, which isn't one.
	app := "package app\n\n" +
		"import \"github.com/x/hooks\"\n\n" +
		"func Run() {\n" +
		"\thooks.Get[int]()\n" +
		"\thooks.Handlers[\"start\"]()\n" +
		"}\n"
	repo := memRepo{"go.mod": "module example.com/m\n", "app/app.go": app}
	c := newChecker(t, repo, "app")

	got := c.LibraryCalls("app/app.go", map[int]bool{6: true, 7: true})

	assert.Equal(t, []LibraryCall{{Line: 6, Call: "hooks.Get", Package: "github.com/x/hooks"}}, got)
}
