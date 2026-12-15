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
