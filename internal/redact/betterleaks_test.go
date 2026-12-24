package redact

import (
	"strings"
	"testing"

	"github.com/betterleaks/betterleaks/v2/report"
)

// Fake secrets only Betterleaks' rules know, built from parts like the ones
// in redact_test.go. They're random-looking, since its filters drop
// word-like dummies.
var (
	gitlabPAT   = "glp" + "at-" + "PtYgjmUhBel31iEl2hpC"
	npmToken    = "np" + "m_" + "OOL8dKLzdocJ2isAjIhKtJ0RlgLKOmxgJTeK"
	pypiToken   = "py" + "pi-AgEIcHlwaS5vcmc" + "hA-2O76UMFxFkM-R5Kjp1vRt_1fjORS-6ilI8ihN5KXSc7Tvo-hBKqFYY-kv"
	sendgridKey = "S" + "G." + "5ZJr3J1TWDtkwtDDb_xHKa" + "." + "s1VOqg6YYZYn9ZhyiA4uoRgnatmUdjAWtGSU8po_799"
	twilioKey   = "S" + "K" + "3ced429fa05ea3c25f51410161095aa2"
	hfToken     = "h" + "f_" + "EqmSMwCZUwxfogoEmvnENNaEPwZPfQhyYT"
	genericKey  = "0B26R08qzjI6" + "GKFSufrdZSlB5er8bOfZ"
)

func TestMaskBetterleaksKinds(t *testing.T) {
	tests := []struct {
		name, in, kind, secret string
	}{
		{"gitlab token", `const gitlab = "` + gitlabPAT + `";`, "gitlab-pat", gitlabPAT},
		{"npm token", `const npmToken = "` + npmToken + `";`, "npm-access-token", npmToken},
		{"pypi token", `const pypi = "` + pypiToken + `";`, "pypi-upload-token", pypiToken},
		{"sendgrid key", `const sendgrid = "` + sendgridKey + `";`, "sendgrid-api-token", sendgridKey},
		{"twilio key", `const twilio = "` + twilioKey + `";`, "twilio-api-key", twilioKey},
		{"hugging face token", `const hf = "` + hfToken + `";`, "huggingface-access-token", hfToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, matches := Mask(tt.in)
			want := strings.Replace(tt.in, tt.secret, placeholder(tt.kind), 1)
			if got != want {
				t.Errorf("Mask(%q) = %q, want %q", tt.in, got, want)
			}
			if len(matches) != 1 || matches[0].Kind != tt.kind || matches[0].Generic || matches[0].ID != id(tt.secret) {
				t.Errorf("matches = %+v, want one %s, not generic, with the secret's ID", matches, tt.kind)
			}
		})
	}
}

func TestMaskBetterleaksFileAndLine(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/README.md b/README.md",
		"--- a/README.md",
		"+++ b/README.md",
		"@@ -1 +1,2 @@",
		" # App",
		"+Run it.",
		"diff --git a/src/config.ts b/src/config.ts",
		"--- a/src/config.ts",
		"+++ b/src/config.ts",
		"@@ -1 +1,3 @@",
		" export const config = {",
		`+  gitlab: "` + gitlabPAT + `",`,
		`+  npm: "` + npmToken + `",`,
	}, "\n")
	got, matches := Mask(diff)
	if strings.Count(got, "\n") != strings.Count(diff, "\n") {
		t.Fatalf("Mask changed the line count:\n%s", got)
	}
	if strings.Contains(got, gitlabPAT) || strings.Contains(got, npmToken) {
		t.Fatalf("Mask left a secret:\n%s", got)
	}
	want := map[string]int{"gitlab-pat": 11, "npm-access-token": 12}
	if len(matches) != len(want) {
		t.Fatalf("matches = %+v, want %d", matches, len(want))
	}
	for _, m := range matches {
		if m.File != "src/config.ts" || m.Line != want[m.Kind] {
			t.Errorf("match %+v, want src/config.ts at line %d", m, want[m.Kind])
		}
	}
}

func TestMaskBetterleaksIsIdempotent(t *testing.T) {
	in := strings.Join([]string{
		`gitlab = "` + gitlabPAT + `"`,
		`api_key = "` + genericKey + `"`,
	}, "\n")
	once, _ := Mask(in)
	twice, matches := Mask(once)
	if twice != once || len(matches) != 0 {
		t.Errorf("Mask(Mask(s)) = %q, %+v; want %q, no matches", twice, matches, once)
	}
}

func TestMaskBetterleaksGenericSecret(t *testing.T) {
	in := `api_key = "` + genericKey + `"`
	got, matches := Mask(in)
	if strings.Contains(got, genericKey) {
		t.Errorf("Mask(%q) = %q, want the key masked", in, got)
	}
	if len(matches) != 1 || !matches[0].Generic {
		t.Errorf("matches = %+v, want one generic", matches)
	}
}

// Generic secrets go through isPlaceholderPassword: one that only starts like
// a placeholder is masked, a whole placeholder isn't.
func TestMaskBetterleaksGenericPlaceholders(t *testing.T) {
	const secret = "$Zx9Kq3LmT7vRw2Yp!"

	in := `password = "` + secret + `"`
	got, matches := Mask(in)
	if strings.Contains(got, secret) {
		t.Errorf("Mask(%q) = %q, want the password masked", in, got)
	}
	if len(matches) != 1 || !matches[0].Generic {
		t.Errorf("Mask(%q): matches = %+v, want one generic", in, matches)
	}

	// Betterleaks leaves out most placeholders itself, but reports these.
	for _, in := range []string{
		`password = "changeme"`,
		"https://app:%(api_password)s@api.acme.io/v1",
	} {
		if got, matches := Mask(in); got != in || len(matches) != 0 {
			t.Errorf("Mask(%q) = %q, %+v; want it unchanged", in, got, matches)
		}
	}
}

// A URL whose password Bark's rule masked keeps its host, even as the value of
// a name that Betterleaks takes for a secret's.
func TestMaskBetterleaksKeepsTextAroundAMaskedSecret(t *testing.T) {
	in := `password = "postgres://app:` + dbPassword + `@db/app"`
	want := `password = "postgres://app:[REDACTED:database-password]@db/app"`

	got, matches := Mask(in)
	if got != want || len(matches) != 1 {
		t.Errorf("Mask(%q) = %q, %+v; want %q and one match", in, got, matches, want)
	}
}

func TestMaskBetterleaksLeavesUsernames(t *testing.T) {
	in := `username = "deploy-bot-7Qx2"`
	if got, matches := Mask(in); got != in || len(matches) != 0 {
		t.Errorf("Mask(%q) = %q, %+v; want it unchanged", in, got, matches)
	}
}

func TestMaskBetterleaksSkipsLockFiles(t *testing.T) {
	// Lock files hold integrity hashes that look like secrets; the rules'
	// path filters skip them, which needs the file's path.
	diff := strings.Join([]string{
		"+++ b/package-lock.json",
		"@@ -1 +1 @@",
		`+  "api_key": "` + genericKey + `",`,
	}, "\n")
	if got, matches := Mask(diff); got != diff || len(matches) != 0 {
		t.Errorf("Mask = %q, %+v; want the lock file unchanged", got, matches)
	}
}

func TestMaskFindingOutsideItsLines(t *testing.T) {
	// A finding whose lines are wrong still masks its secret: masking
	// fails closed.
	tests := []struct {
		name        string
		start, end  int
		wantMatchAt int
	}{
		{"end past the text", 2, 9, 1},
		{"start past the text", 7, 9, 1},
		{"wrong line", 1, 1, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := []string{"x := 1", `gitlab := "` + gitlabPAT + `"`}
			f := report.Finding{
				RuleID:     "gitlab-pat",
				Confidence: highConfidence,
				Match:      report.Match{Value: gitlabPAT},
				Location:   report.Location{StartLine: tt.start, EndLine: tt.end},
			}
			var matches []Match
			maskFinding(lines, positions(lines), f, &matches)
			if strings.Contains(lines[1], gitlabPAT) {
				t.Errorf("lines = %q, want the token masked", lines)
			}
			if len(matches) != 1 || matches[0].Line != tt.wantMatchAt {
				t.Errorf("matches = %+v, want one at line %d", matches, tt.wantMatchAt)
			}
		})
	}
}
