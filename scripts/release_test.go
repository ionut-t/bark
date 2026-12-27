package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setup skips a test when a tool the scripts need is missing. It also reads
// the files the scripts depend on: Go reuses a cached test result unless a
// file the test itself opened has changed, and it doesn't see what the
// scripts open.
func setup(t *testing.T) {
	t.Helper()

	for _, file := range []string{"release-tags.sh", "third-party-notices.sh", "../go.mod", "../go.sum", "../LICENSE"} {
		_, err := os.ReadFile(file)
		require.NoError(t, err)
	}

	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			// A skip in CI would pass, and be cached, without checking anything.
			require.Empty(t, os.Getenv("CI"), "%s is not installed", tool)
			t.Skipf("%s is not installed", tool)
		}
	}
}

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
	setup(t)
	t.Setenv("GOWORK", "off")

	const module = "github.com/odvcencio/gotreesitter/grammars"

	tags := output(t, "bash", "scripts/release-tags.sh")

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
	setup(t)

	// A workspace must not change what a release ships.
	t.Setenv("GOWORK", filepath.Join(t.TempDir(), "missing", "go.work"))

	notices := output(t, "bash", "scripts/third-party-notices.sh")
	sections := strings.Split(notices, "\n"+strings.Repeat("=", 80)+"\n")

	// Each section must hold the license text, not only its heading.
	for _, want := range []struct {
		heading string
		text    string
	}{
		{"Bark\n", "Permission is hereby granted, free of charge"},
		{"The Go standard library and runtime\n", "Copyright 2009 The Go Authors."},
		{"github.com/spf13/cobra v", "Apache License"},
		{"github.com/odvcencio/gotreesitter v", "https://github.com/tree-sitter/tree-sitter-python"},
		// Linked into the Windows binaries only.
		{"github.com/inconshreveable/mousetrap v", "Apache License"},
	} {
		i := slices.IndexFunc(sections, func(s string) bool { return strings.HasPrefix(s, want.heading) })
		if assert.NotEqual(t, -1, i, "no section for %q", want.heading) {
			assert.Contains(t, sections[i], want.text)
		}
	}
}
