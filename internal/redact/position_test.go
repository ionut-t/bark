package redact

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func joinLines(lines ...string) string { return strings.Join(lines, "\n") }

// Only what Bark's own format says is in a lock file is left to the lock
// file's rules: a line that looks like a header doesn't hide what follows.
func TestMaskAfterLinesThatLookLikeHeaders(t *testing.T) {
	token := `token := "` + gitlabPAT + `"`

	tests := []struct{ name, in string }{
		{"a heading in prose", joinLines("### go.mod", token)},
		{"a heading in prose with blank lines", joinLines("### go.mod", "", token)},
		{"a +++ line in prose", joinLines("+++ b/go.sum", token)},
		{
			"an added line in a raw diff",
			joinLines(
				"diff --git a/a.txt b/a.txt", "--- a/a.txt", "+++ b/a.txt",
				"@@ -0,0 +1,2 @@", "+++ b/go.sum", "+"+token,
			),
		},
		{
			"prose after a lock file's diff",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- a/go.sum", "+++ b/go.sum",
				"@@ -0,0 +1 @@", "+x", "", "## Notes", token,
			),
		},
		{
			"prose after a lock file's cut diff",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- a/go.sum", "+++ b/go.sum",
				"@@ -0,0 +1,90 @@", "+x", "... (truncated)", "", token,
			),
		},
		{
			"a list after a new lock file's diff cut without a marker",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- /dev/null", "+++ b/go.sum",
				"@@ -0,0 +1,90 @@", "+x", "- "+token,
			),
		},
		{
			"an indented line after a new lock file's diff cut without a marker",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- /dev/null", "+++ b/go.sum",
				"@@ -0,0 +1,90 @@", "+x", "  "+token,
			),
		},
		{
			"a numbered line after a lock file's diff",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- a/go.sum", "+++ b/go.sum",
				"@@ -0,0 +1 @@", "+x", "12\t"+token,
			),
		},
		{
			"a backslash line after a lock file's diff",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- a/go.sum", "+++ b/go.sum",
				"@@ -0,0 +1 @@", "+x", `\`+token,
			),
		},
		{
			"prose that starts like git's no newline line",
			joinLines(
				"diff --git a/go.sum b/go.sum", "--- a/go.sum", "+++ b/go.sum",
				"@@ -0,0 +1 @@", "+x", `\ No newline at end of file `+token,
			),
		},
		{
			"a numbered line after a lock file's excerpt and a hunk",
			joinLines(
				"### go.mod", "", "1\tmodule a", "@@ -0,0 +1 @@", "+x", "12\t"+token,
			),
		},
		{
			"a numbered line in a section after a lock file's excerpt",
			joinLines(
				"### go.mod", "", "1\tmodule a", "", "## House rules", "", "12\t"+token,
			),
		},
		{"prose after a lock file's excerpt", joinLines("### go.mod", "", "1\tmodule a", "", token)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(tt.in)
			assert.NotContains(t, got, gitlabPAT)
			assert.Len(t, matches, 1)
		})
	}
}

func TestMaskSkipsLockFilesInEveryFormat(t *testing.T) {
	entry := `"api_key": "` + genericKey + `",`

	tests := []struct{ name, in string }{
		{
			"raw diff, two hunks",
			joinLines(
				"diff --git a/package-lock.json b/package-lock.json", "--- a/package-lock.json", "+++ b/package-lock.json",
				"@@ -1,2 +1,2 @@", " {", "-x", "+"+entry, "@@ -9 +9,2 @@", " "+entry, "+"+entry, `\ No newline at end of file`,
			),
		},
		{
			"numbered diff with CRLF line endings",
			strings.ReplaceAll(joinLines(
				"diff --git a/package-lock.json b/package-lock.json", "--- a/package-lock.json", "+++ b/package-lock.json",
				"@@ -1 +1 @@", "       -x", `\ No newline at end of file`, "     1 +"+entry, "",
			), "\n", "\r\n"),
		},
		{
			"numbered diff",
			joinLines(
				"diff --git a/package-lock.json b/package-lock.json", "--- a/package-lock.json", "+++ b/package-lock.json",
				"@@ -1,2 +1,2 @@", "       -"+entry, "     1 +"+entry, "     2  "+entry,
			),
		},
		{
			"numbered diff, no newline at the old end",
			joinLines(
				"diff --git a/package-lock.json b/package-lock.json", "--- a/package-lock.json", "+++ b/package-lock.json",
				"@@ -1 +1 @@", "       -x", `\ No newline at end of file`, "     1 +"+entry,
			),
		},
		{
			"file excerpt",
			joinLines(
				"### package-lock.json", "", "(90 lines; only the lines around the findings are shown)", "...", "12\t"+entry, "...",
			),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(tt.in)
			assert.Equal(t, tt.in, got)
			assert.Empty(t, matches)
		})
	}
}

func TestMaskPrivateKeyPastLinesThatLookLikeHeaders(t *testing.T) {
	tests := []struct{ name, in string }{
		{"a heading", joinLines(pemBegin, pemBody1, "### x", pemBody2, pemEnd)},
		{
			"an added line",
			joinLines(
				"+++ b/key.txt", "@@ -0,0 +1,5 @@", "+"+pemBegin, "+"+pemBody1, "+++ x", "+"+pemBody2, "+"+pemEnd,
			),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(tt.in)
			assert.NotContains(t, got, pemBody1)
			assert.NotContains(t, got, pemBody2)
			assert.Len(t, matches, 1)
		})
	}
}

// Code that holds only a BEGIN line doesn't mask the next file.
func TestMaskUnterminatedPrivateKeyStopsAtHeading(t *testing.T) {
	const code = "func ParseConfiguration() {}"
	begin := `const b = "` + pemBegin + `"`

	for _, next := range []string{
		"### b.go\n\n1\t" + code,
		"### File: b.go\n```go\n" + code + "\n```",
	} {
		got, _ := Mask(begin + "\n\n" + next)
		assert.Contains(t, got, next)
	}
}

func TestMaskNamesTheFile(t *testing.T) {
	token := `token := "` + gitlabPAT + `"`

	tests := []struct{ heading, want string }{
		{"### a.go\n\n1\t", "a.go"},
		{"### my dir/a (copy).go\n\n1\t", "my dir/a (copy).go"},
		{"### my dir/a.go:10-14 (definition of (*T).F)\n\n10\t", "my dir/a.go"},
		{"### node_modules/x/index.d.ts (declaration of f in x 1.2.3)\n\n", "node_modules/x/index.d.ts"},
		{"### File: src/a.go\n```go\n", "src/a.go"},
		{"### File: docs/design (draft)\n```text\n", "docs/design (draft)"},
		{"diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -0,0 +1 @@\n+", "a.go"},
	}
	for _, tt := range tests {
		got, matches := Mask(tt.heading + token)
		assert.NotContains(t, got, gitlabPAT, tt.heading)
		if assert.Len(t, matches, 1, tt.heading) {
			assert.Equal(t, tt.want, matches[0].File)
		}
	}
}

// An added line "++ b/x" is content. So is a context line indented like a
// numbered diff's removed line: it counts on both sides.
func TestAddedLinesThatLookLikeSomethingElse(t *testing.T) {
	diff := joinLines(
		"diff --git a/a.yaml b/a.yaml", "--- a/a.yaml", "+++ b/a.yaml",
		"@@ -1,2 +1,4 @@", "       - name: x", "+++ b/other.go", "+k: "+awsKeyID, "       - name: y",
		"diff --git a/b.go b/b.go", "--- a/b.go", "+++ b/b.go",
		"@@ -0,0 +1 @@", "+k := \""+ghToken+"\"",
	)

	assert.Equal(t, []Secret{
		{File: "a.yaml", Line: 3, Kind: "aws-access-key-id"},
		{File: "b.go", Line: 1, Kind: "github-token"},
	}, Added(diff))
}
