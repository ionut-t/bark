// Package gittest provides helpers for tests that run git commands.
package gittest

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

type envPair struct {
	key   string
	value string
}

func isolatedPairs() []envPair {
	return []envPair{
		{key: "GIT_CONFIG_GLOBAL", value: os.DevNull},
		{key: "GIT_CONFIG_NOSYSTEM", value: "1"},
		{key: "GIT_CONFIG_COUNT", value: "2"},
		{key: "GIT_CONFIG_KEY_0", value: "core.excludesFile"},
		{key: "GIT_CONFIG_VALUE_0", value: os.DevNull},
		{key: "GIT_CONFIG_KEY_1", value: "core.attributesFile"},
		{key: "GIT_CONFIG_VALUE_1", value: os.DevNull},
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
func IsolatedEnv(env []string) []string {
	pairs := isolatedPairs()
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
func IsolateConfig(t *testing.T) {
	t.Helper()

	// Enforce the non-parallel guard and restore any existing GIT_CONFIG on
	// cleanup; an empty GIT_CONFIG breaks `git config`, so it must be unset.
	t.Setenv("GIT_CONFIG", "")
	if err := os.Unsetenv("GIT_CONFIG"); err != nil {
		t.Fatalf("unset GIT_CONFIG: %v", err)
	}

	for _, p := range isolatedPairs() {
		t.Setenv(p.key, p.value)
	}
}
