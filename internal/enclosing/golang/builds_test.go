package golang

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestBuildExpr_AfterAByteOrderMark(t *testing.T) {
	// go/build reads a file past a leading byte order mark.
	expr := buildExpr([]byte("\ufeff//go:build integration\n\npackage store\n"))

	assert.Equal(t, []string{"integration"}, exprTags(expr))
}

func TestChecker_NonCgoBuildLeavesOutEscapedImportsOfC(t *testing.T) {
	// import "\x43" imports C.
	repo := memRepo{
		"go.mod":        "module example.com/m\n",
		"store/fast.go": "package store\n\nimport \"\\x43\"\n",
	}
	c := newChecker(t, repo)

	b := c.bctx
	b.CgoEnabled = false

	assert.False(t, c.matchFile(&b, "store/fast.go"))
}
