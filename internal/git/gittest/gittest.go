// Package gittest provides helpers for tests that run git commands.
package gittest

import (
	"os"
	"testing"
)

// IsolatedEnv returns environment entries that prevent git from reading
// user, system, or command-scope configuration from the parent process.
func IsolatedEnv() []string {
	return []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_COUNT=0",
		"GIT_CONFIG_PARAMETERS=",
	}
}

// IsolateConfig configures the test environment so git ignores user,
// system, and command-scope configuration from the parent process.
//
// It sets environment variables, so the test can't be parallel.
func IsolateConfig(t *testing.T) {
	t.Helper()

	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
}
