package enclosing

import (
	"context"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/enclosing/piece"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Context gives way in whole pieces: library code first, then related code,
// then the enclosing declarations with the fewest changed lines.
func TestContextFit(t *testing.T) {
	t.Parallel()

	files := map[string]string{
		"a.go": "package a\n\nfunc dense() {\n\tx := 1\n\ty := 2\n}\n\nfunc sparse() {\n\ta := 1\n" + strings.Repeat("\tb()\n", 20) + "}\n",
	}
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -4,2 +4,2 @@\n-\tx := 0\n-\ty := 0\n+\tx := 1\n+\ty := 2\n@@ -9 +9 @@\n-\ta := 0\n+\ta := 1\n"
	c, err := DeclarationsForDiff(t.Context(), diff, func(_ context.Context, path string) ([]byte, error) {
		return []byte(files[path]), nil
	})
	require.NoError(t, err)
	c = c.with(
		[]piece.Piece{
			{Path: "types.go", Start: 1, End: 1, Label: "definition of T", Lines: []string{"type T int"}},
			{Path: "calls.go", Start: 5, End: 5, Label: "a calls dense", Lines: []string{"func a() { dense() }"}},
		},
		[]piece.Piece{{Path: "lib.Do", Label: "lib v1", Lines: []string{"func Do()"}}},
	)
	for _, want := range []string{"func dense", "func sparse", "types.go", "calls.go", "lib.Do"} {
		require.Contains(t, c.Text, want)
	}

	assert.Equal(t, c, c.Fit(len(c.Text)), "what fits is left as it was")
	assert.Empty(t, c.LeftOutSummary())

	// Each step is one byte short of what the last one kept.
	steps := []struct {
		gone, left string
	}{
		{gone: "lib.Do", left: "calls.go"},
		{gone: "calls.go", left: "types.go"},
		{gone: "types.go", left: "func sparse"},
		{gone: "func sparse", left: "func dense"},
	}
	fitted := c
	for _, s := range steps {
		size := len(fitted.Text) - 1
		fitted = c.Fit(size)
		assert.LessOrEqual(t, len(fitted.Text), size)
		assert.NotContains(t, fitted.Text, s.gone)
		assert.Contains(t, fitted.Text, s.left)
	}

	assert.Equal(t, "1 of 2 enclosing declarations, 2 of 2 pieces of related code and 1 of 1 pieces of library code", fitted.LeftOutSummary())
	assert.Contains(t, fitted.DroppedSummary(), "a.go sparse")
	assert.Contains(t, fitted.DroppedSummary(), "types.go:1-1 (definition of T)")
	assert.Empty(t, fitted.Related, "the check mustn't take a piece for shown")
	assert.NotContains(t, strings.Join(fitted.Code, "\n"), "type T int")
	assert.Contains(t, strings.Join(fitted.Code, "\n"), "x := 1")

	none := c.Fit(0)
	assert.Empty(t, none.Text)
	assert.Empty(t, none.Code)
	assert.Equal(t, none, c.Fit(-5))
}
