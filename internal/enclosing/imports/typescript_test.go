package imports

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestJSUnescape(t *testing.T) {
	for in, want := range map[string]string{
		`default`:       "default",
		`def\u0061ult`:  "default",
		`\u{64}efault`:  "default",
		`\x64efault`:    "default",
		`d\efault`:      "default", // a needless escape is the character
		`\'a\"`:         `'a"`,
		"de\\\nfault":   "default", // a line continuation
		"de\\\r\nfault": "default",
		`\uD83D\uDE00`:  "\U0001F600",
		`a\0`:           "a\x00",
		`\t\n`:          "\t\n",
	} {
		got, ok := JSUnescape(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{`\uD800`, `\uDE00a`, `\u{110000}`, `\u12`, `\x6`, `\1`, `\01`, `\08`, `a\`} {
		_, ok := JSUnescape(in)
		assert.False(t, ok, in)
	}
}

func TestIsNodeBuiltin(t *testing.T) {
	for source, want := range map[string]bool{
		"assert":              true,
		"assert/strict":       true,
		"fs/promises":         true,
		"node:events":         true,
		"node:test/reporters": true,
		"assert/build/assert": false,
		"events/foo":          false,
		"events/":             false, // the installed package, by Node's rules
		"test":                false, // a builtin only as node:test
	} {
		assert.Equal(t, want, IsNodeBuiltin(source), source)
	}
}

func TestSplitPackage(t *testing.T) {
	for source, want := range map[string][2]string{
		"@org/devkit":         {"@org/devkit", "."},
		"@org/devkit/testing": {"@org/devkit", "./testing"},
		"@org/devkit/a/b":     {"@org/devkit", "./a/b"},
		"lodash":              {"lodash", "."},
		"lodash/fp":           {"lodash", "./fp"},
		"@org":                {"", ""},
	} {
		name, sub := SplitPackage(source)
		assert.Equal(t, want, [2]string{name, sub}, source)
	}
}
