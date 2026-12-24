package imports

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestIsASCII(t *testing.T) {
	t.Parallel()

	for _, s := range []string{"", "name_1", "\x00\x7f"} {
		assert.True(t, IsASCII(s), "%q", s)
	}
	for _, s := range []string{"\u0080", "caf\u00e9", "\ufb01le", "x\xff"} {
		assert.False(t, IsASCII(s), "%q", s)
	}
}
