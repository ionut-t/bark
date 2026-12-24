package findings

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPartialReviewNote(t *testing.T) {
	assert.Equal(t, "> **Partial review:** 3 of 5 files reviewed.\n", PartialReviewNote("3 of 5 files reviewed."))
}

func TestWarningNote(t *testing.T) {
	assert.Equal(t, "> **Warning:** could not read PR metadata\n", WarningNote("could not read PR metadata"))
}

func TestOneLine(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "a b c", OneLine("\n a\t\tb \r\n c\u00a0"))
	assert.Empty(t, OneLine(" \n"))
}
