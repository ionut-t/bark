// Package redact masks secrets in text before it's sent to a model
// provider: API keys of the common providers and private keys, found by
// their shape with Bark's own rules and Betterleaks'. It makes no model call.
// A masked secret becomes a placeholder that names its kind, such as
// [REDACTED:github-token].
//
// Masking never adds or removes a line, so line numbers in a masked diff or
// file still hold, and masked text masks to itself.
package redact

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

// Match is one secret Mask found.
type Match struct {
	// Kind names the secret's shape, such as "aws-access-key-id".
	Kind string
	// File is the file the secret is in, when the text says (a diff's
	// "+++ b/" line or a "### path" heading before it); empty otherwise.
	File string
	// ID tells secrets apart without holding them: a short hash of the
	// secret, the same wherever it appears.
	ID string
	// Line is the index of the line of the text the secret starts on,
	// counting from 0.
	Line int
	// Generic is set for a secret found by its name and how random it
	// looks rather than its format, or a part of a private key without its
	// BEGIN line: masked, but not certain enough to report as a finding.
	Generic bool
}

const placeholderPrefix = "[REDACTED:"

func placeholder(kind string) string { return placeholderPrefix + kind + "]" }

// Masked reports whether s holds a placeholder Mask wrote.
func Masked(s string) bool { return strings.Contains(s, placeholderPrefix) }

// pattern finds one kind of secret. The secret is the regexp's first
// group; the rest of the match is context that stays (the name it's
// assigned to, or the character after it, which RE2 can't look ahead at).
type pattern struct {
	kind string
	re   *regexp.Regexp
	// skip, if not nil, leaves a match alone: a placeholder, not a secret.
	skip func(secret string) bool
}

// patterns are tried in order on each line. Anthropic's keys start with
// "sk-" too, so they come before OpenAI's.
var patterns = []pattern{
	{"aws-access-key-id", regexp.MustCompile(`\b((?:AKIA|ASIA|ABIA|ACCA)[A-Z0-9]{16})\b`), nil},
	// Forty base64 characters are too common to mask on their own (a SHA-1
	// in hex is forty characters), so only next to the name of the key.
	{"aws-secret-access-key", regexp.MustCompile(`(?i)(?:aws.{0,20}?secret|secret_?access_?key).{0,20}?[:=>]\s*['"]?([A-Za-z0-9/+]{40})(?:[^A-Za-z0-9/+=]|$)`), nil},
	{"github-token", regexp.MustCompile(`\b((?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{36,255})\b`), nil},
	{"github-token", regexp.MustCompile(`\b(github_pat_[A-Za-z0-9_]{50,255})\b`), nil},
	{"anthropic-api-key", regexp.MustCompile(`\b(sk-ant-[a-z0-9]+-[A-Za-z0-9_-]{32,})`), nil},
	{"openai-api-key", regexp.MustCompile(`\b(sk-(?:proj|svcacct|admin)-[A-Za-z0-9_-]{32,})`), nil},
	{"openai-api-key", regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]*T3BlbkFJ[A-Za-z0-9_-]+)`), nil},
	{"google-api-key", regexp.MustCompile(`\b(AIza[0-9A-Za-z_-]{35})(?:[^0-9A-Za-z_-]|$)`), nil},
	{"google-oauth-client-secret", regexp.MustCompile(`\b(GOCSPX-[A-Za-z0-9_-]{28})(?:[^A-Za-z0-9_-]|$)`), nil},
	// Secret and restricted keys; publishable keys (pk_) are public.
	{"stripe-secret-key", regexp.MustCompile(`\b((?:sk|rk)_(?:live|test)_[A-Za-z0-9]{20,})`), nil},
	{"stripe-webhook-secret", regexp.MustCompile(`\b(whsec_[A-Za-z0-9]{24,})`), nil},
	{"slack-webhook-url", regexp.MustCompile(`(https://hooks\.slack\.com/(?:services|workflows|triggers)/[A-Za-z0-9_/-]{20,})`), nil},
	{"slack-token", regexp.MustCompile(`\b(xox[abposr]-[A-Za-z0-9-]{20,})`), nil},
	// The password in a database or broker URL. One that's filled in at
	// runtime (${DB_PASSWORD}, $PASS), or the docs' "password", isn't a
	// secret.
	{
		"database-password", regexp.MustCompile(`\b(?:postgres(?:ql)?|mysql|mariadb|mongodb(?:\+srv)?|rediss?|amqps?|sqlserver|mssql|cockroachdb)://[^:/@\s'"]*:([^@\s'"/]+)@`),
		isPlaceholderPassword,
	},
}

// placeholderRE matches a value that is, as a whole, filled in at runtime or
// by the reader. A real password can look the same: "$hunter2" is also a
// variable, and "<hunter2>" a placeholder. What it doesn't cover counts as a
// password: placeholders joined together ("${A}${B}"), a member of a variable
// ("$db->password"), and braces nested more than one deep.
var placeholderRE = regexp.MustCompile(`^(?:` + strings.Join([]string{
	`(?:\$\$?|%)?\{(?:[^{}]|\{[^{}]*\})*\}`,    // ${VAR}, $${VAR}, ${{ x }}, {x}, {{ x }}, %{x}
	`\$\$?(?:env:)?[A-Za-z_][A-Za-z0-9_]*`,     // $VAR, $$VAR, PowerShell's $env:VAR
	`\$[0-9]`,                                  // $1
	`\$\([^()]+\)`,                             // $(VAR), $(command)
	`<[^<>]+>`,                                 // <x>
	`%[A-Za-z_][A-Za-z0-9_]*%`,                 // %VAR%
	`%(?:\([^()]+\)|\[\d+\])?[-+# 0]?[a-zA-Z]`, // %s, %+v, %[1]s, %(name)s
}, "|") + `)$`)

// maskedRE matches a placeholder Mask wrote, or text that looks like one.
var maskedRE = regexp.MustCompile(regexp.QuoteMeta(placeholderPrefix) + `[A-Za-z0-9_.-]+\]`)

// isPlaceholderPassword reports whether a password, in a URL or found by
// Betterleaks' generic rules, stands for one rather than being one. One of
// Mask's own placeholders does, but not with the rest of a password around it.
func isPlaceholderPassword(p string) bool {
	if placeholderRE.MatchString(p) || strings.Trim(p, "*x") == "" || maskedRE.ReplaceAllString(p, "") == "" {
		return true
	}

	switch strings.ToLower(p) {
	case "password", "pass", "passwd", "pwd", "secret", "changeme":
		return true
	}
	return false
}

const privateKey = "private-key"

var (
	pemBeginRE = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)
	pemEndRE   = regexp.MustCompile(`-----END (?:[A-Z0-9]+ )*PRIVATE KEY(?: BLOCK)?-----`)
	// pemBodyRE is a run of base64 in a key's body, after its linePrefix:
	// four characters at least, the shortest a line of base64 can be (a
	// key's last line is often short), so the "n" of an escaped "\n" stays.
	pemBodyRE = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9+/=]{3,}`)
	// linePrefix is what a prompt puts before a line of code: a line
	// number (NumberDiffLines, or a file excerpt's "12\t"), a diff marker,
	// indentation. It isn't part of a key.
	linePrefix = regexp.MustCompile(`^(?:\s*\d+(?:\t| [+\- ]))?\s*[+-]?`)
)

// maxPEMLines bounds how far a private key without an END line is masked.
// A 4096-bit RSA key is about 50 lines.
const maxPEMLines = 120

// Mask returns s with every secret it finds replaced by a placeholder, and
// the secrets it found (a private key once for each hunk it's in, however
// many lines it spans).
func Mask(s string) (string, []Match) {
	if s == "" {
		return s, nil
	}
	lines := strings.Split(s, "\n")
	at := positions(lines)
	var matches []Match
	// pem is set inside a private key whose BEGIN line was masked: the
	// match being built, the key's text so far (for its ID), and the
	// lines left before giving up on its END line.
	var pem *Match
	var pemText strings.Builder
	pemLeft := 0
	endPEM := func() {
		pem.ID = id(pemText.String())
		matches = append(matches, *pem)
		pem = nil
		pemText.Reset()
	}

	for i, l := range lines {
		file := at[i].file
		if pem != nil && at[i].boundary {
			// At a new file or hunk, the key ended without an END line (a
			// diff cut short, say). maskKeyParts looks for more of it in
			// the next hunk.
			endPEM()
		}

		if pem != nil {
			if loc := pemEndRE.FindStringIndex(l); loc != nil {
				writeKey(&pemText, l[:loc[0]])
				l = maskBody(l[:loc[0]]) + placeholder(privateKey) + l[loc[1]:]
				endPEM()
			} else {
				writeKey(&pemText, l)
				l = maskBody(l)
				if pemLeft--; pemLeft == 0 {
					endPEM()
				}
			}
		} else if loc := pemBeginRE.FindStringIndex(l); loc != nil {
			m := Match{Kind: privateKey, File: file, Line: i}
			if end := pemEndRE.FindStringIndex(l[loc[1]:]); end != nil {
				// The whole key on one line, its newlines escaped (as in
				// a JSON credentials file).
				stop := loc[1] + end[1]
				m.ID = id(l[loc[0]:stop])
				matches = append(matches, m)
				l = l[:loc[0]] + placeholder(privateKey) + l[stop:]
			} else {
				pem, pemLeft = &m, maxPEMLines
				pemText.WriteString(l[loc[0]:loc[1]])
				writeKey(&pemText, l[loc[1]:])
				// Anything after the header (an escaped key cut by a
				// line break, say) is part of the key.
				l = l[:loc[0]] + placeholder(privateKey)
			}
		}
		lines[i] = l
	}
	if pem != nil {
		endPEM()
	}

	// Before the patterns, which could mask a piece of a line of a key.
	matches = append(matches, maskKeyParts(lines, at)...)

	for i, l := range lines {
		for _, p := range patterns {
			l = maskPattern(l, p, Match{Kind: p.kind, File: at[i].file, Line: i}, &matches)
		}
		lines[i] = l
	}
	// In the order they're in the text, not the order they were looked for.
	slices.SortStableFunc(matches, func(a, b Match) int { return cmp.Compare(a.Line, b.Line) })

	// After Bark's own rules, so a secret both find keeps Bark's name.
	maskBetterleaks(lines, at, &matches)
	return strings.Join(lines, "\n"), matches
}

// maskPattern masks p's secrets in l, adding a copy of m for each to
// matches.
func maskPattern(l string, p pattern, m Match, matches *[]Match) string {
	locs := p.re.FindAllStringSubmatchIndex(l, -1)
	if locs == nil {
		return l
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[2], loc[3]
		if p.skip != nil && p.skip(l[start:end]) {
			continue
		}
		b.WriteString(l[last:start])
		b.WriteString(placeholder(p.kind))
		m.ID = id(l[start:end])
		*matches = append(*matches, m)
		last = end
	}
	b.WriteString(l[last:])
	return b.String()
}

// writeKey adds the base64 in l, a line of a private key's body, to b. Only
// the key goes into its ID, not the diff markers or line numbers around it,
// so the key has the same ID in a diff and in a file.
func writeKey(b *strings.Builder, l string) {
	l = l[len(linePrefix.FindString(l)):]
	for _, run := range pemBodyRE.FindAllString(l, -1) {
		b.WriteString(run)
	}
}

// maskBody masks the base64 in a line of a private key's body.
func maskBody(l string) string {
	p := len(linePrefix.FindString(l))
	return l[:p] + pemBodyRE.ReplaceAllLiteralString(l[p:], placeholder(privateKey))
}

func id(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:6])
}
