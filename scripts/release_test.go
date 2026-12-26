package scripts

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// output runs a command in the repository root and returns what it prints.
func output(t *testing.T, name string, args ...string) string {
	t.Helper()

	var stderr strings.Builder
	cmd := exec.Command(name, args...)
	cmd.Dir = ".."
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())

	return strings.TrimSpace(string(out))
}

// TestReleaseTags checks which grammars a release leaves out. If an update of
// gotreesitter changes the list, check the new grammar's license.
func TestReleaseTags(t *testing.T) {
	const module = "github.com/odvcencio/gotreesitter/grammars"

	tags := output(t, "scripts/release-tags.sh")

	embedded := func(tags string) []string {
		return strings.Fields(output(t, "go", "list", "-tags", tags, "-f", `{{join .EmbedFiles "\n"}}`, module))
	}
	release := embedded(tags)

	var left []string
	for _, file := range embedded("") {
		if !slices.Contains(release, file) {
			left = append(left, file)
		}
	}

	assert.Equal(t, []string{
		"grammar_blobs/caddy.bin",
		"grammar_blobs/disassembly.bin",
		"grammar_blobs/jq.bin",
		"grammar_blobs/nim.bin",
	}, left)

	// The scanners ported from the same grammars.
	sources := strings.Fields(output(t, "go", "list", "-tags", tags, "-f", `{{join .GoFiles "\n"}}`, module+"/runtime"))
	assert.Contains(t, sources, "python_scanner.go")
	for _, name := range []string{"caddy", "disassembly", "nim"} {
		assert.NotContains(t, sources, name+"_scanner.go")
	}
}

func TestThirdPartyNotices(t *testing.T) {
	notices := output(t, "scripts/third-party-notices.sh")

	for _, want := range []string{
		"\nThe Go standard library and runtime\n",
		"\ngithub.com/spf13/cobra v",
		"\ngithub.com/odvcencio/gotreesitter v",
		"\n--- THIRD_PARTY_NOTICES ---\n",
		// Linked into the Windows binaries only.
		"\ngithub.com/inconshreveable/mousetrap v",
	} {
		assert.Contains(t, notices, want)
	}
}
