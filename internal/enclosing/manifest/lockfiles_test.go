package manifest

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPnpmKey(t *testing.T) {
	for key, want := range map[string]string{
		"zod@3.22.4":                     "zod 3.22.4",
		"/zod@3.22.4":                    "zod 3.22.4",
		"'@scope/a@1.0.0(react@18.2.0)'": "@scope/a 1.0.0",
		"/@scope/a/1.0.0_react@18.2.0":   "@scope/a 1.0.0",
		"/zod/3.22.4":                    "zod 3.22.4",
	} {
		name, version, ok := pnpmKey(key)
		assert.True(t, ok, key)
		assert.Equal(t, want, strings.Join([]string{name, version}, " "), key)
	}
}
