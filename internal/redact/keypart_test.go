package redact

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Full lines of a key's body, 64 characters as PEM wraps them, and a short
// last one.
var (
	keyLine1 = strings.Repeat("Ab3+", 16)
	keyLine2 = strings.Repeat("Zy9/", 16)
	keyLine3 = strings.Repeat("Qw7e", 16)
	keyTail  = "Zx4Kq9="
)

const maskedKey = "[REDACTED:private-key]"

func TestMaskPartOfPrivateKey(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{
			"split across hunks",
			joinLines(
				"+++ b/a.pem",
				"@@ -1,2 +1,2 @@", " "+pemBegin, "-"+keyLine1, "+"+keyLine2,
				"@@ -20,3 +20,3 @@", "-"+keyLine2, "+"+keyLine3, " "+keyTail, " "+pemEnd,
			),
			joinLines(
				"+++ b/a.pem",
				"@@ -1,2 +1,2 @@", " "+maskedKey, "-"+maskedKey, "+"+maskedKey,
				"@@ -20,3 +20,3 @@", "-"+maskedKey, "+"+maskedKey, " "+maskedKey, " "+pemEnd,
			),
		},
		{
			"only the middle",
			joinLines("+++ b/a.pem", "@@ -9,2 +9,2 @@", " "+keyLine1, "-"+keyLine2, "+"+keyLine3),
			joinLines("+++ b/a.pem", "@@ -9,2 +9,2 @@", " "+maskedKey, "-"+maskedKey, "+"+maskedKey),
		},
		{
			"only the end, then code",
			joinLines("+++ b/a.go", "@@ -9,3 +9,3 @@ main", "-"+keyTail, "+Zx4=", " "+pemEnd+"`", " return"),
			joinLines("+++ b/a.go", "@@ -9,3 +9,3 @@ main", "-"+maskedKey, "+"+maskedKey, " "+pemEnd+"`", " return"),
		},
		{
			"numbered diff",
			joinLines("+++ b/a.pem", "@@ -9,2 +9,2 @@", "       -"+keyLine1, "     9 +"+keyLine2, "    10  "+keyLine3),
			joinLines("+++ b/a.pem", "@@ -9,2 +9,2 @@", "       -"+maskedKey, "     9 +"+maskedKey, "    10  "+maskedKey),
		},
		{
			"file excerpt",
			joinLines("### a.pem", "", "9\t"+keyLine1, "10\t"+keyLine2),
			joinLines("### a.pem", "", "9\t"+maskedKey, "10\t"+maskedKey),
		},
		{
			"indented, quoted and CRLF lines",
			joinLines("+    "+keyLine1+"\r", "+\t\""+keyLine2+"\\n\" +", "+  '"+keyLine3+"',"),
			joinLines("+    "+maskedKey+"\r", "+\t\""+maskedKey+"\\n\" +", "+  '"+maskedKey+"',"),
		},
		{
			"the last string of an array",
			joinLines(`+  "`+keyLine1+`",`, `+  "`+keyLine2+`"],`, `+  "`+keyLine3+`"}`),
			joinLines(`+  "`+maskedKey+`",`, `+  "`+maskedKey+`"],`, `+  "`+maskedKey+`"}`),
		},
		{
			"the last line in one string with the END line",
			joinLines(`+  "`+keyLine1+`\n" +`, `+  "`+keyTail+`\n`+pemEnd+`\n"`, "@@ -40 +40 @@", `+"`+keyTail+`\n`+pemEnd+`"`),
			joinLines(`+  "`+maskedKey+`\n" +`, `+  "`+maskedKey+`\n`+pemEnd+`\n"`, "@@ -40 +40 @@", `+"`+maskedKey+`\n`+pemEnd+`"`),
		},
		{
			"commented out",
			joinLines("+// "+keyLine1, "-# "+keyLine2, "     7  -- "+keyLine3, "8\t * "+keyTail),
			joinLines("+// "+maskedKey, "-# "+maskedKey, "     7  -- "+maskedKey, "8\t * "+maskedKey),
		},
		{
			"several lines in one string",
			joinLines(`+  "`+keyLine1+`\n`+keyLine2+`\n" +`, `+  "`+keyLine3+`\r\n`+keyTail+`\n`+pemEnd+`"`),
			joinLines(`+  "`+maskedKey+`\n`+maskedKey+`\n" +`, `+  "`+maskedKey+`\r\n`+maskedKey+`\n`+pemEnd+`"`),
		},
		{
			"the last line and the END line in the hunk header",
			joinLines("@@ -9 +9 @@ "+keyTail+`\n`+pemEnd+`"`, "+return"),
			joinLines("@@ -9 +9 @@ "+maskedKey+`\n`+pemEnd+`"`, "+return"),
		},
		{
			"a hunk header from above other code",
			joinLines("@@ -9,2 +9,2 @@ "+keyLine1, " continue", "+done"),
			joinLines("@@ -9,2 +9,2 @@ "+maskedKey, " continue", "+done"),
		},
		{
			"a blank line before the END line",
			joinLines("@@ -9,3 +9,3 @@", "     9  "+keyTail, "    10  ", "    11  "+pemEnd),
			joinLines("@@ -9,3 +9,3 @@", "     9  "+maskedKey, "    10  ", "    11  "+pemEnd),
		},
		{
			"a word after the END line in one string",
			joinLines(`+"`+keyTail+`\n`+pemEnd+`"`, "+done"),
			joinLines(`+"`+maskedKey+`\n`+pemEnd+`"`, "+done"),
		},
		{
			"a certificate's end after the END line in one string",
			joinLines(`+"`+keyTail+`\n`+pemEnd+`"`, "+-----END CERTIFICATE-----"),
			joinLines(`+"`+maskedKey+`\n`+pemEnd+`"`, "+-----END CERTIFICATE-----"),
		},
		{
			"a certificate's start in the hunk header",
			joinLines("@@ -9 +9,2 @@ const c = `-----BEGIN CERTIFICATE-----", "+", "+"+keyLine1),
			joinLines("@@ -9 +9,2 @@ const c = `-----BEGIN CERTIFICATE-----", "+", "+"+maskedKey),
		},
		{
			"escaped blank lines in one string",
			joinLines(`+"` + keyLine1 + `\n\n` + keyTail + `\n\n` + pemEnd + `"`),
			joinLines(`+"` + maskedKey + `\n\n` + maskedKey + `\n\n` + pemEnd + `"`),
		},
		{
			"an escaped blank line at the start of a string",
			joinLines(`+"\n`+keyLine1+`\n" +`, " )", `+"\r\n\n`+keyTail+`\n`+pemEnd+`"`),
			joinLines(`+"\n`+maskedKey+`\n" +`, " )", `+"\r\n\n`+maskedKey+`\n`+pemEnd+`"`),
		},
		{
			"spaces around escaped newlines",
			joinLines(`+"  \n    `+keyLine1+` \r\n    `+keyLine2+`\n  " +`, " )", `+" \n  `+keyTail+`\n`+pemEnd+`"`),
			joinLines(`+"  \n    `+maskedKey+` \r\n    `+maskedKey+`\n  " +`, " )", `+" \n  `+maskedKey+`\n`+pemEnd+`"`),
		},
		{
			"an indented END line in one string",
			joinLines(`+"`+keyTail+`\n    `+pemEnd+`"`, " )", `+"`+keyLine1+`\n  `+pemEnd+`"`),
			joinLines(`+"`+maskedKey+`\n    `+pemEnd+`"`, " )", `+"`+maskedKey+`\n  `+pemEnd+`"`),
		},
		{
			"a last line without a newline",
			joinLines("@@ -9 +9 @@", "-"+keyTail, `\ No newline at end of file`, "+"+keyLine1),
			joinLines("@@ -9 +9 @@", "-"+maskedKey, `\ No newline at end of file`, "+"+maskedKey),
		},
		{
			"a PGP key's end, with its checksum",
			joinLines(" "+keyTail, " =aB3d", " -----END "+"PGP PRIVATE KEY BLOCK-----"),
			joinLines(" "+maskedKey, " ="+maskedKey, " -----END "+"PGP PRIVATE KEY BLOCK-----"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(tt.in)
			assert.Equal(t, tt.want, got)
			assert.NotEmpty(t, matches)

			again, matches := Mask(got)
			assert.Equal(t, got, again)
			assert.Empty(t, matches)
		})
	}
}

func TestMaskLeavesWhatIsNotPartOfPrivateKey(t *testing.T) {
	// Only the BEGIN line of these is masked.
	begin := joinLines("+++ b/a.go", "@@ -1 +1 @@", `+const b = "`+pemBegin+`"`)

	tests := []struct{ name, after string }{
		{"code", joinLines("@@ -9,3 +9,4 @@ main", " func ParseConfiguration() {", " else", "+configuration", " done")},
		{"a returned END line", joinLines("@@ -9 +9 @@", `+	return "`+pemEnd+`\n"`)},
		{"a long name", joinLines("@@ -9 +9 @@", "+"+strings.Repeat("Configuration", 5))},
		{"SHA-256 hashes", joinLines("@@ -9 +9 @@", "-"+strings.Repeat("0a1b2c3d", 8), "+"+strings.Repeat("4e5f6a7b", 8))},
		{"one long line of base64", joinLines("@@ -9 +9 @@", "+"+strings.Repeat(keyLine1, 4))},
		{"a certificate's start", joinLines("@@ -9,0 +9,2 @@", "+-----BEGIN CERTIFICATE-----", "+"+keyLine1)},
		{"a certificate's end after a blank line", joinLines("@@ -9,2 +9,3 @@", "+"+keyLine2, " ", " -----END CERTIFICATE-----")},
		{"a PGP public key's start", joinLines("@@ -9,0 +9,4 @@", "+-----BEGIN PGP PUBLIC KEY BLOCK-----", "+Version: GnuPG v2", "+", "+"+keyLine1)},
		{"a commented PGP public key's start", joinLines("@@ -9,0 +9,4 @@", "+# -----BEGIN PGP PUBLIC KEY BLOCK-----", "+# Version: GnuPG v2", "+#", "+# "+keyLine1)},
		{"a word above an END line in code", joinLines("@@ -9,2 +9,2 @@", " else", `+	end = "`+pemEnd+`"`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(begin + "\n" + tt.after)
			assert.True(t, strings.HasSuffix(got, "\n"+tt.after), got)
			assert.Len(t, matches, 1)
		})
	}
}

// Without its BEGIN line, base64 may be something else: it's masked, but not
// reported as a secret the diff adds.
func TestPartOfPrivateKeyIsNotAFinding(t *testing.T) {
	diff := joinLines("+++ b/a.pem", "@@ -9,0 +9 @@", "+"+keyLine1)

	_, matches := Mask(diff)
	if assert.Len(t, matches, 1) {
		assert.Equal(t, Match{Kind: "private-key", File: "a.pem", ID: matches[0].ID, Line: 2, Generic: true}, matches[0])
	}
	assert.Empty(t, Added(diff))
}
