package enclosing

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A TypeScript constant, and a function in an object, are declarations
// when the variable is the module's: at its top, or a var in its blocks.
// A function is one anywhere, but top-level only there.
func TestParse_ModuleVariables(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{
			name: "var in a block",
			src:  "if (on) {\n  var schema = { value: 1 };\n}\n",
			want: []string{"top-level schema"},
		},
		{
			name: "const in a block",
			src:  "if (on) {\n  const schema = { value: 1 };\n}\n",
		},
		{
			name: "var in a function's block",
			src:  "(function () {\n  if (on) {\n    var schema = { value: 1 };\n  }\n})();\n",
		},
		{
			name: "an object's function, var in a block",
			src:  "if (on) {\n  var api = { get: () => 1 };\n}\n",
			want: []string{"top-level api", "api.get"},
		},
		{
			name: "an object's function, const in a block",
			src:  "if (on) {\n  const api = { get: () => 1 };\n}\n",
		},
		{
			name: "functions, var in a block",
			src:  "if (on) {\n  var a = () => 1, b = () => 2;\n}\n",
			want: []string{"top-level a", "top-level b"},
		},
		{
			name: "functions, const in a block",
			src:  "if (on) {\n  const a = () => 1, b = () => 2;\n}\n",
			want: []string{"a", "b"},
		},
		{
			name: "functions, var in a function's block",
			src:  "(function () {\n  if (on) {\n    var a = () => 1, b = () => 2;\n  }\n})();\n",
			want: []string{"a", "b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, d := range parse("src/lib.ts", []byte(tt.src)).decls {
				name := d.name
				if d.owner != "" {
					name = d.owner + "." + name
				}

				if d.topLevel {
					name = "top-level " + name
				}

				got = append(got, name)
			}

			assert.ElementsMatch(t, tt.want, got)
		})
	}
}
