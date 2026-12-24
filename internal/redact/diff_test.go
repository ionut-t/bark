package redact

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAdded(t *testing.T) {
	diff := "diff --git a/config.go b/config.go\n" +
		"--- a/config.go\n" +
		"+++ b/config.go\n" +
		"@@ -10,3 +10,4 @@ func load() {\n" +
		" \told := \"" + googleKey + "\"\n" + // context: already in the code
		"-\tkey := \"" + ghToken + "\"\n" + // removed
		"+\tkey := \"" + awsKeyID + "\"\n" +
		"+\tkey2 := \"" + awsKeyID + "\" // " + awsKeyID + "\n" + // one finding a line
		" \treturn key\n" +
		"diff --git a/deploy/id_rsa b/deploy/id_rsa\n" +
		"new file mode 100600\n" +
		"--- /dev/null\n" +
		"+++ b/deploy/id_rsa\n" +
		"@@ -0,0 +1,3 @@\n" +
		"+" + pemBegin + "\n" +
		"+" + pemBody1 + "\n" +
		"+" + pemEnd + "\n"

	assert.Equal(t, []Secret{
		{File: "config.go", Line: 11, Kind: "aws-access-key-id"},
		{File: "config.go", Line: 12, Kind: "aws-access-key-id"},
		{File: "deploy/id_rsa", Line: 1, Kind: "private-key"},
	}, Added(diff))
}

// A diff piped to Bark may have had its line endings changed, git's own
// lines included.
func TestAddedCRLF(t *testing.T) {
	diff := joinLines(
		"diff --git a/a.go b/a.go", "--- a/a.go", "+++ b/a.go",
		"@@ -1 +1 @@", "-old", `\ No newline at end of file`, "+k := \""+awsKeyID+"\"", "",
	)

	assert.Equal(t, []Secret{{File: "a.go", Line: 1, Kind: "aws-access-key-id"}},
		Added(strings.ReplaceAll(diff, "\n", "\r\n")))
}

func TestAddedNone(t *testing.T) {
	assert.Empty(t, Added("+++ b/a.go\n@@ -1 +1 @@\n-x := 1\n+x := 2\n"))
	assert.Empty(t, Added(""))
}

func TestLeftOutWarning(t *testing.T) {
	first := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n package a\n+const a = \"" + awsKeyID + "\"\n"
	section := func(path string) string {
		return "diff --git a/" + path + " b/" + path + "\n--- a/" + path + "\n+++ b/" + path +
			"\n@@ -1 +1,2 @@\n package z\n+const z = \"" + ghToken + "\"\n"
	}

	assert.Empty(t, LeftOutWarning(first, first), "nothing was left out")
	assert.Empty(t, LeftOutWarning(first+"diff --git a/b.go b/b.go\n", first), "the secret was kept")
	assert.Equal(t, "the part of the diff left out adds 1 secret(s): github-token (z.go)",
		LeftOutWarning(first+section("z.go"), first))
	assert.NotContains(t, LeftOutWarning(first+section(awsKeyID+".go"), first), awsKeyID, "a path can hold a secret")
}

func TestAddedHunkHeaders(t *testing.T) {
	added := "+k := \"" + awsKeyID + "\"\n"
	tests := []struct {
		name string
		hunk string
		want []int // the secrets' lines
	}{
		{"a missing count is 1", "@@ -5,0 +7 @@\n" + added + added, []int{7}},
		{"no new lines", "@@ -5 +4,0 @@\n-x\n" + added, nil},
		{"text right after the closing @@", "@@ -5,0 +7 @@junk\n" + added, []int{7}},
		{"a line that only looks like a header", "@@ nonsense @@\n" + added, nil},
		{"a count too large to read still reports the secret", "@@ -5,0 +7,99999999999999999999 @@\n" + added, []int{7}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []int
			for _, s := range Added("--- a/a.go\n+++ b/a.go\n" + tt.hunk) {
				got = append(got, s.Line)
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// A private key cut short ends at a hunk header, so the next hunk's lines
// aren't masked as its body; a line that only looks like one doesn't end it.
func TestMaskKeyEndsAtHunkHeader(t *testing.T) {
	key := "+" + pemBegin + "\n"
	body := "+" + pemBody1 + "\n"

	for _, header := range []string{"@@ -1 +1 @@", "@@ -1,2 +3,0 @@ f()", "@@ -1 +1 @@junk", "@@ -1 +1,99999999999999999999 @@"} {
		got, _ := Mask(key + header + "\n" + body)
		assert.Contains(t, got, pemBody1, header)
	}

	for _, line := range []string{"@@ nonsense @@", "@@@ -1 -1 +1 @@@", "@@ -1 +1"} {
		got, _ := Mask(key + line + "\n" + body)
		assert.NotContains(t, got, pemBody1, line)
	}
}
