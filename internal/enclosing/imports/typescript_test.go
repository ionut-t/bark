package imports

import (
	"testing"

	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
		"sys":                 true,
		"node:events":         true,
		"assert/build/assert": false,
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

// A module path that doesn't decode is unknown: what it binds is still an
// import or a re-export, never a name of the file's own.
func TestReadTSModule_UnreadablePath(t *testing.T) {
	src := []byte(`import { a } from './\1';
export { b } from './\1';
export * as c from './\1';
export * from './\1';
export { d };
`)
	lang := grammars.TypescriptLanguage()
	tree, err := gotreesitter.NewParser(lang).Parse(src)
	require.NoError(t, err)

	m := &TSModule{Imports: map[string]TSImport{}, LocalExports: map[string]string{}}
	root := tree.RootNode()
	for i := range root.NamedChildCount() {
		ReadTSModule(m, root.NamedChild(i), lang, src)
	}

	assert.Equal(t, map[string]TSImport{"a": {Name: "a"}}, m.Imports)
	assert.Equal(t, []TSReexport{{Name: "b", As: "b"}, {As: "c", Namespace: true}}, m.Reexports)
	assert.Equal(t, []string{""}, m.ExportAll)
	assert.Equal(t, map[string]string{"d": "d"}, m.LocalExports)
}
