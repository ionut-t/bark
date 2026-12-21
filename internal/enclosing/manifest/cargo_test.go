package manifest

import (
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCargoLockDep(t *testing.T) {
	name, ver, src := ParseCargoLockDep("alpha")
	assert.Equal(t, []string{"alpha", "", ""}, []string{name, ver, src})
	name, ver, src = ParseCargoLockDep("gamma 0.3.4")
	assert.Equal(t, []string{"gamma", "0.3.4", ""}, []string{name, ver, src})
	name, ver, src = ParseCargoLockDep("alpha 1.0.0 (registry+https://github.com/rust-lang/crates.io-index)")
	assert.Equal(t, []string{"alpha", "1.0.0", "registry+https://github.com/rust-lang/crates.io-index"}, []string{name, ver, src})
}

func TestCargoLock_ByNameNotDecoded(t *testing.T) {
	var lock CargoLock

	err := toml.Unmarshal([]byte("version = 3\nbyname = 1\n"), &lock)

	require.NoError(t, err)
	assert.Nil(t, lock.ByName)
}
