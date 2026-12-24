package gitpath

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUnquote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want string
		bad  bool
	}{
		{name: "empty", path: "", want: ""},
		{name: "unquoted", path: "b/my x.go", want: "b/my x.go"},
		{name: "unquoted, kept as is", path: "/dev/null\t", want: "/dev/null\t"},
		{name: "unquoted, a backslash isn't an escape", path: `a\tb`, want: `a\tb`},
		{name: "octal UTF-8", path: `"b/caf\303\251.go"`, want: "b/caf\u00e9.go"},
		{name: "octal bytes that aren't UTF-8", path: `"\377\001"`, want: "\xff\x01"},
		{name: "every short escape", path: `"\a\b\t\n\v\f\r\"\\"`, want: "\a\b\t\n\v\f\r\"\\"},
		{name: "quote not closed", path: `"b/x.go`, bad: true},
		{name: "a quote alone", path: `"`, bad: true},
		{name: "bad escape", path: `"\q"`, bad: true},
		{name: "text after the quote", path: "\"x\"\t", bad: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := Unquote(tt.path)
			assert.Equal(t, !tt.bad, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestFromHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		path   string
		prefix string
		want   string
	}{
		{name: "prefix", path: "b/x.go", prefix: "b/", want: "x.go"},
		{name: "another prefix is kept", path: "a/x.go", prefix: "b/", want: "a/x.go"},
		{name: "no prefix to remove", path: "b/x.go", want: "b/x.go"},
		{name: "a prefix is removed once", path: "b/b/x.go", prefix: "b/", want: "b/x.go"},
		{name: "a space, so a tab after it", path: "b/my x.go\t", prefix: "b/", want: "my x.go"},
		{name: "only one tab is dropped", path: "b/x.go\t\t", prefix: "b/", want: "x.go\t"},
		{name: "quoted, prefix inside the quotes", path: `"b/caf\303\251.go"`, prefix: "b/", want: "caf\u00e9.go"},
		{name: "quoted, then a tab", path: "\"b/x.go\"\t", prefix: "b/", want: "x.go"},
		{name: "no such file", path: "/dev/null", prefix: "b/", want: ""},
		{name: "no such file, then a tab", path: "/dev/null\t", prefix: "b/", want: ""},
		{name: "bad quote", path: `"b/x.go`, prefix: "b/", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, FromHeader(tt.path, tt.prefix))
		})
	}
}
