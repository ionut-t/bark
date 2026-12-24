package repotest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAddDiff_MissingFile(t *testing.T) {
	repo := Repo{"a.go": "package a\n"}

	assert.PanicsWithValue(t, `repotest.AddDiff: no file "b.go" in the repo`, func() {
		AddDiff(repo, "b.go", 1, 1)
	})
}
