package sets

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestOf(t *testing.T) {
	t.Parallel()

	assert.Equal(t, map[string]bool{"a": true, "b": true}, Of("a", "b", "a"))
	assert.Equal(t, map[string]bool{}, Of())
}
