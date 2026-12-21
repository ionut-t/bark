package library

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDtsCandidates(t *testing.T) {
	for in, want := range map[string][]string{
		"./lib/index.d.ts": {"lib/index.d.ts"},
		"./lib/index.js":   {"lib/index.d.ts"},
		"./lib/index.mjs":  {"lib/index.d.mts"},
		"lib":              {"lib.d.ts", "lib/index.d.ts"},
		".":                {"index.d.ts"},
		"./src/index.ts":   nil,
		"../escape.d.ts":   nil,
		"/abs/index.d.ts":  nil,
	} {
		assert.Equal(t, want, dtsCandidates(in), in)
	}
}
