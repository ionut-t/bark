// Package gittest provides helpers for tests that run git commands.
package gittest

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

const isolatedGlobalConfig = "[core]\n\texcludesFile =\n\tattributesFile =\n"

type envPair struct {
	key   string
	value string
}

func writeIsolatedGlobalConfig(t testing.TB) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(path, []byte(isolatedGlobalConfig), 0o644); err != nil {
		t.Fatalf("write isolated gitconfig: %v", err)
	}

	return path
}

func isolatedPairs(globalCfg string) []envPair {
	return []envPair{
		{key: "GIT_CONFIG_GLOBAL", value: globalCfg},
		{key: "GIT_CONFIG_NOSYSTEM", value: "1"},
		{key: "GIT_ATTR_NOSYSTEM", value: "1"},
		{key: "GIT_CONFIG_COUNT", value: "0"},
		{key: "GIT_CONFIG_PARAMETERS", value: ""},
	}
}

func sameEnvKey(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}

	return a == b
}

func isIsolatedKey(key string, pairs []envPair) bool {
	if sameEnvKey(key, "GIT_CONFIG") {
		return true
	}

	return slices.ContainsFunc(pairs, func(p envPair) bool {
		return sameEnvKey(key, p.key)
	})
}

// IsolatedEnv returns a copy of env with inherited git configuration variables
// stripped and isolation entries appended so git ignores user, system,
// command-scope, and default XDG excludes/attributes configuration.
func IsolatedEnv(t testing.TB, env []string) []string {
	t.Helper()

	pairs := isolatedPairs(writeIsolatedGlobalConfig(t))
	out := make([]string, 0, len(env)+len(pairs))

	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok && isIsolatedKey(key, pairs) {
			continue
		}

		out = append(out, entry)
	}

	for _, p := range pairs {
		out = append(out, p.key+"="+p.value)
	}

	return out
}

// IsolateConfig configures the test environment so git ignores user,
// system, command-scope, and default XDG excludes/attributes configuration
// from the parent process.
//
// It mutates environment variables, so the test can't be parallel.
func IsolateConfig(t testing.TB) {
	t.Helper()

	// Enforce the non-parallel guard and restore any existing GIT_CONFIG on
	// cleanup; an empty GIT_CONFIG breaks `git config`, so it must be unset.
	t.Setenv("GIT_CONFIG", "")
	if err := os.Unsetenv("GIT_CONFIG"); err != nil {
		t.Fatalf("unset GIT_CONFIG: %v", err)
	}

	for _, p := range isolatedPairs(writeIsolatedGlobalConfig(t)) {
		t.Setenv(p.key, p.value)
	}
}
