package diffs

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestChangedFiles(t *testing.T) {
	t.Parallel()

	diff := "" +
		"diff --git a/real.go b/real.go\n" +
		"--- a/real.go\n" +
		"+++ b/real.go\n" +
		"@@ -1 +1,3 @@\n" +
		" package p\n" +
		"+++ x.go\n" +
		"+++ b/fake.go\n" +
		"diff --git a/gone.go b/gone.go\n" +
		"deleted file mode 100644\n" +
		"--- a/gone.go\n" +
		"+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n" +
		"-package gone\n"

	assert.Equal(t, map[string]bool{"real.go": true}, ChangedFiles(diff))
}
