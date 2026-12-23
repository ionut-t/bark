package git

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A git diff -U0 of a 12-line file: two lines inserted after line 1, line
// 6 changed, line 9 deleted, and a line inserted after the last one.
const zeroContextDiff = `diff --git a/f.go b/f.go
index 1111111..2222222 100644
--- a/f.go
+++ b/f.go
@@ -1,0 +2,2 @@ package f
+// one
+// two
@@ -6 +8 @@ func a() {
-	x := 1
+	x := 2
@@ -9 +10,0 @@ func b() {
-	gone()
@@ -12,0 +14 @@ func c() {
+// end
`

func TestLineMap(t *testing.T) {
	t.Parallel()

	m := parseLineMap(zeroContextDiff)
	tests := []struct {
		name       string
		start, end int
		want       [2]int
		ok         bool
	}{
		{"before every change", 1, 1, [2]int{1, 1}, true},
		{"shifted by the insertion", 2, 5, [2]int{4, 7}, true},
		{"a changed line", 6, 6, [2]int{}, false},
		{"a range around a changed line", 5, 7, [2]int{}, false},
		{"after a change of the same size", 7, 8, [2]int{9, 10}, true},
		{"a deleted line", 9, 9, [2]int{}, false},
		{"after the deletion", 10, 12, [2]int{11, 13}, true},
		{"an insertion inside the range", 12, 13, [2]int{}, false},
		{"an insertion right after the range doesn't touch it", 12, 12, [2]int{13, 13}, true},
		{"an insertion right before the range doesn't touch it", 2, 2, [2]int{4, 4}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			start, end, ok := m.Map(tt.start, tt.end)
			assert.Equal(t, tt.ok, ok)
			if tt.ok {
				assert.Equal(t, tt.want, [2]int{start, end})
			}
		})
	}

	start, end, ok := parseLineMap("").Map(3, 4)
	assert.True(t, ok, "an unchanged file maps every line to itself")
	assert.Equal(t, [2]int{3, 4}, [2]int{start, end})
}

func TestGetLineMap(t *testing.T) {
	dir := newDivergedRepo(t)
	lines := func(n int, change map[int]string, insertTop ...string) string {
		var out []string
		out = append(out, insertTop...)
		for i := 1; i <= n; i++ {
			l := "line " + strings.Repeat("x", i)
			if c, ok := change[i]; ok {
				l = c
			}
			out = append(out, l)
		}
		return strings.Join(out, "\n") + "\n"
	}
	commitFile(t, dir, "f.txt", lines(10, nil))
	from := revParse(t, dir, "HEAD")
	commitFile(t, dir, "f.txt", lines(10, map[int]string{8: "changed"}, "new 1", "new 2"))
	to := revParse(t, dir, "HEAD")

	m, err := GetLineMap(t.Context(), from, to, "f.txt")
	require.NoError(t, err)
	start, end, ok := m.Map(4, 5)
	assert.True(t, ok)
	assert.Equal(t, [2]int{6, 7}, [2]int{start, end})
	_, _, ok = m.Map(7, 8)
	assert.False(t, ok, "line 8 changed")

	_, err = GetLineMap(t.Context(), strings.Repeat("0", 40), to, "f.txt")
	require.ErrorIs(t, err, ErrCommitMissing)

	// The path is the repository's, wherever Bark runs: from a
	// subdirectory, git would read it from there and see no change.
	t.Run("from a subdirectory", func(t *testing.T) {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o755))
		t.Chdir(filepath.Join(dir, "sub"))
		m, err := GetLineMap(t.Context(), from, to, "f.txt")
		require.NoError(t, err)
		_, _, ok := m.Map(7, 8)
		assert.False(t, ok, "line 8 changed")
	})

	// A path is a name, not a pattern: [x].txt isn't x.txt.
	t.Run("literal path", func(t *testing.T) {
		t.Chdir(dir)
		commitFile(t, dir, "[x].txt", "a\nb\n")
		commitFile(t, dir, "x.txt", "a\n")
		before := revParse(t, dir, "HEAD")
		commitFile(t, dir, "x.txt", "changed\n")
		m, err := GetLineMap(t.Context(), before, revParse(t, dir, "HEAD"), "[x].txt")
		require.NoError(t, err)
		_, _, ok := m.Map(1, 1)
		assert.True(t, ok, "[x].txt didn't change")
	})
}

// Span says where lines are at the later commit even when they changed:
// a changed line becomes what replaced it, so the code that was there can
// be shown.
func TestLineMapSpan(t *testing.T) {
	t.Parallel()

	m := parseLineMap(zeroContextDiff)
	tests := []struct {
		name       string
		start, end int
		want       [2]int
	}{
		{"unchanged", 2, 5, [2]int{4, 7}},
		{"a changed line", 6, 6, [2]int{8, 8}},
		{"a range around a changed line", 5, 7, [2]int{7, 9}},
		{"a deleted line is where it was", 9, 9, [2]int{10, 10}},
		{"an insertion inside the range is taken in", 12, 13, [2]int{13, 15}},
		{"an insertion at the top", 1, 1, [2]int{1, 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			start, end := m.Span(tt.start, tt.end)
			assert.Equal(t, tt.want, [2]int{start, end})
		})
	}

	// A whole file deleted: there's nothing left, and its span is empty.
	start, end := parseLineMap("@@ -1,3 +0,0 @@\n-a\n-b\n-c\n").Span(2, 3)
	assert.Equal(t, [2]int{0, 0}, [2]int{start, end})
}

func TestParseLineMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		diff string
		want []hunk
	}{
		{"missing counts are 1", "@@ -6 +8 @@ func a() {\n", []hunk{{6, 1, 8, 1}}},
		{"zero counts", "@@ -1,0 +2,2 @@\n@@ -9 +10,0 @@\n", []hunk{{1, 0, 2, 2}, {9, 1, 10, 0}}},
		{"text right after the closing @@", "@@ -1,2 +3,4 @@junk\n", []hunk{{1, 2, 3, 4}}},
		{"lines that only look like headers", "@@ nonsense @@\n@@@ -1 -1 +1 @@@\n@@ -1 +1\n+@@ -1 +1 @@\n", nil},
		{"a count too large to read", "@@ -1 +1,99999999999999999999 @@\n", []hunk{{1, 1, 1, math.MaxInt}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, parseLineMap(tt.diff).hunks)
		})
	}
}
