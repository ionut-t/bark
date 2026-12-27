package imports

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExportsEntry(t *testing.T) {
	exports, err := DecodeOrdered([]byte(`{
  ".": { "types": "./index.d.ts", "default": "./index.js" },
  "./a*": "./src/a/*.js",
  "./ab*-very-long-suffix": "./long/*.js",
  "./feature/*": "./src/*.ts",
  "./feature/*.js": "./compat/*.ts",
  "./lib/*": [{ "import": "./lib/*.mjs" }, "./lib/*.js"],
  "./internal/*": null
}`))
	require.NoError(t, err)

	for sub, want := range map[string][]string{
		".":                      {"./index.d.ts", "./index.js"},
		"./abc":                  {"./src/a/bc.js"},
		"./abx-very-long-suffix": {"./long/x.js"},
		"./feature/x.js":         {"./compat/x.ts"}, // a tie: the longer key
		"./lib/x":                {"./lib/x.mjs", "./lib/x.js"},
		"./internal/x":           nil,
		"./unlisted":             nil,
	} {
		for range 20 { // map order must not matter
			target, star, ok := ExportsEntry(exports, sub)
			require.True(t, ok, sub)
			assert.Equal(t, want, ConditionTargets(target, star, ImportConditions), sub)
		}
	}

	conds, err := DecodeOrdered([]byte(`{ "require": "./a.cjs", "default": "./a.js", "types": "./a.d.ts" }`))
	require.NoError(t, err)
	target, star, ok := ExportsEntry(conds, ".")
	require.True(t, ok)
	assert.Equal(t, []string{"./a.js", "./a.d.ts"}, ConditionTargets(target, star, ImportConditions), "in the manifest's order")
	assert.Equal(t, []string{"./a.cjs", "./a.js", "./a.d.ts"}, ConditionTargets(target, star, RequireConditions))

	_, _, ok = ExportsEntry(nil, ".")
	assert.False(t, ok)
}

func TestDecodeOrdered_TrailingInput(t *testing.T) {
	for _, src := range []string{
		`{"a": 1} {}`,
		`{"a": 1} x`,
		`{"a": 1}}`,
		`{"a": 1},`,
		`"./a.js" "./b.js"`,
		"{\"a\": 1}\u00a0", // not JSON whitespace
	} {
		v, err := DecodeOrdered([]byte(src))
		require.Error(t, err, src)
		assert.Nil(t, v, src)
	}

	for src, want := range map[string]any{
		" \n":                  nil,
		"\"./a.js\"\n":         "./a.js",
		"[\"a\"] \t\r\n":       []any{"a"},
		" {\"a\": \"b\"}\r\n ": JSONObject{{"a", "b"}},
	} {
		v, err := DecodeOrdered([]byte(src))
		require.NoError(t, err, src)
		assert.Equal(t, want, v, src)
	}
}
