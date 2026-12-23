package hunkheader

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want Header
	}{
		{"all four numbers", "@@ -1,2 +3,4 @@", Header{OldStart: 1, OldCount: 2, NewStart: 3, NewCount: 4}},
		{"missing counts are 1", "@@ -5 +7 @@", Header{OldStart: 5, OldCount: 1, NewStart: 7, NewCount: 1}},
		{"zero counts", "@@ -5,0 +0,0 @@", Header{OldStart: 5}},
		{"a function after it", "@@ -5 +7 @@ func f() {", Header{OldStart: 5, OldCount: 1, NewStart: 7, NewCount: 1, After: " func f() {"}},
		{"text right after it", "@@ -5 +7 @@junk", Header{OldStart: 5, OldCount: 1, NewStart: 7, NewCount: 1, After: "junk"}},
		{"a line ending", "@@ -5 +7 @@\r\n", Header{OldStart: 5, OldCount: 1, NewStart: 7, NewCount: 1, After: "\r\n"}},
		{"a count out of range", "@@ -5 +7,99999999999999999999 @@", Header{OldStart: 5, OldCount: 1, NewStart: 7, NewCount: math.MaxInt, Overflow: true}},
		{"a start out of range", "@@ -99999999999999999999 +7 @@", Header{OldStart: math.MaxInt, OldCount: 1, NewStart: 7, NewCount: 1, Overflow: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := Parse(tt.line)
			assert.True(t, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseNotAHeader(t *testing.T) {
	t.Parallel()

	for _, line := range []string{
		"",
		"@@",
		"@@ nonsense @@",
		"@@ -1 +1",
		"@@ -1, +1 @@",
		"@@ -x +1 @@",
		"@@ -+1 +1 @@",
		"@@ -1 -1 @@",
		"@@-1 +1@@",
		"@@@ -1 -1 +1 @@@",
		" @@ -1 +1 @@",
		"+@@ -1 +1 @@",
		"    12 +@@ -1 +1 @@",
	} {
		_, ok := Parse(line)
		assert.False(t, ok, line)
	}
}
