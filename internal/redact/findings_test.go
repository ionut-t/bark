package redact

import (
	"testing"

	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindings(t *testing.T) {
	diff := "diff --git a/config.go b/config.go\n" +
		"--- a/config.go\n" +
		"+++ b/config.go\n" +
		"@@ -10,2 +10,3 @@\n" +
		" \tx := 1\n" +
		"+\tkey := \"" + awsKeyID + "\"\n" +
		" \treturn key\n"

	events := Findings(diff)
	require.Len(t, events, 1)
	f := events[0].Finding
	require.NotNil(t, f)
	assert.Equal(t, "config.go", f.File)
	assert.Equal(t, 11, f.Line)
	assert.Equal(t, findings.Critical, f.Severity)
	assert.Equal(t, "security", f.Category)
	assert.Equal(t, "Hard-coded secret (aws-access-key-id)", f.Title)
	assert.Contains(t, f.Body, "(aws-access-key-id)")
	assert.Contains(t, f.Body, "revoke or rotate it")
	assert.NotContains(t, f.Body, awsKeyID, "the finding never repeats the secret")
}

// A secret has the same IDs in a diff and in the whole file, and another of
// its kind has others.
func TestFindingsInFile(t *testing.T) {
	const otherKeyID = "AKIA" + "Z7VRSQTN5WYMP3KD"
	pem := func(prefix string) string {
		return prefix + pemBegin + "\n" + prefix + pemBody1 + "\n" + prefix + pemEnd + "\n"
	}

	diff := Findings("+++ b/config.go\n@@ -10,1 +10,5 @@\n \tx := 1\n+\tkey := \"" + awsKeyID + "\"\n" + pem("+"))
	file := FindingsInFile("config.go", "package config\n\nvar a = \""+awsKeyID+"\"\nvar b = \""+otherKeyID+"\"\n"+pem(""))

	require.Len(t, diff, 2)
	require.Len(t, file, 3)
	assert.Equal(t, 3, file[0].Finding.Line)
	assert.Equal(t, diff[0].Finding.SecretIDs, file[0].Finding.SecretIDs)
	assert.Equal(t, 4, file[1].Finding.Line)
	assert.NotEqual(t, file[0].Finding.SecretIDs, file[1].Finding.SecretIDs)
	assert.Equal(t, 5, file[2].Finding.Line)
	assert.Equal(t, diff[1].Finding.SecretIDs, file[2].Finding.SecretIDs)

	both := FindingsInFile("a.go", "k := \""+awsKeyID+" "+otherKeyID+"\"")
	require.Len(t, both, 1)
	assert.Subset(t, both[0].Finding.SecretIDs, append(file[0].Finding.SecretIDs, file[1].Finding.SecretIDs...))
}

func TestFindingsNone(t *testing.T) {
	assert.Empty(t, Findings(""))
	assert.Empty(t, Findings("+++ b/a.go\n@@ -1 +1 @@\n-x := 1\n+x := 2\n"))
}

func TestFindingsOnlyCertainSecrets(t *testing.T) {
	// A format Betterleaks knows is a finding; a generic match (a name and
	// some entropy) is masked but isn't.
	diff := "+++ b/src/config.ts\n" +
		"@@ -1 +1,2 @@\n" +
		"+const gitlab = \"" + gitlabPAT + "\";\n" +
		"+const api_key = \"" + genericKey + "\";\n"

	events := Findings(diff)
	require.Len(t, events, 1)
	assert.Equal(t, "src/config.ts", events[0].Finding.File)
	assert.Equal(t, 1, events[0].Finding.Line)
	assert.Equal(t, "Hard-coded secret (gitlab-pat)", events[0].Finding.Title)
}
