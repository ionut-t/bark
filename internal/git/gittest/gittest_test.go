package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func signingCases(t *testing.T) []struct {
	name  string
	setup func(t *testing.T)
} {
	t.Helper()

	signingConfig := "[commit]\n\tgpgsign = true\n[gpg]\n\tformat = openpgp\n\tprogram = /no/such/gpg\n"

	writeConfig := func(t *testing.T) string {
		t.Helper()

		cfgPath := filepath.Join(t.TempDir(), "gitconfig")
		require.NoError(t, os.WriteFile(cfgPath, []byte(signingConfig), 0o644))

		return cfgPath
	}

	return []struct {
		name  string
		setup func(t *testing.T)
	}{
		{
			name: "global config",
			setup: func(t *testing.T) {
				t.Setenv("GIT_CONFIG_GLOBAL", writeConfig(t))
			},
		},
		{
			name: "system config",
			setup: func(t *testing.T) {
				t.Setenv("GIT_CONFIG_SYSTEM", writeConfig(t))
			},
		},
		{
			name: "GIT_CONFIG_COUNT",
			setup: func(t *testing.T) {
				t.Setenv("GIT_CONFIG_COUNT", "3")
				t.Setenv("GIT_CONFIG_KEY_0", "commit.gpgsign")
				t.Setenv("GIT_CONFIG_VALUE_0", "true")
				t.Setenv("GIT_CONFIG_KEY_1", "gpg.format")
				t.Setenv("GIT_CONFIG_VALUE_1", "openpgp")
				t.Setenv("GIT_CONFIG_KEY_2", "gpg.program")
				t.Setenv("GIT_CONFIG_VALUE_2", "/no/such/gpg")
			},
		},
		{
			name: "GIT_CONFIG_PARAMETERS",
			setup: func(t *testing.T) {
				t.Setenv("GIT_CONFIG_PARAMETERS", "'commit.gpgsign=true' 'gpg.format=openpgp' 'gpg.program=/no/such/gpg'")
			},
		},
	}
}

func runGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}

func TestIsolateConfig(t *testing.T) {
	for _, tt := range signingCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup(t)
			IsolateConfig(t)

			dir := t.TempDir()
			env := append(os.Environ(),
				"GIT_AUTHOR_NAME=t",
				"GIT_AUTHOR_EMAIL=t@t",
				"GIT_COMMITTER_NAME=t",
				"GIT_COMMITTER_EMAIL=t@t",
			)

			runGit(t, dir, env, "init", "-q")
			runGit(t, dir, env, "commit", "-q", "--allow-empty", "-m", "init")
		})
	}
}

func TestIsolatedEnv(t *testing.T) {
	for _, tt := range signingCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup(t)

			dir := t.TempDir()
			env := append(os.Environ(), IsolatedEnv()...)
			env = append(env,
				"GIT_AUTHOR_NAME=t",
				"GIT_AUTHOR_EMAIL=t@t",
				"GIT_COMMITTER_NAME=t",
				"GIT_COMMITTER_EMAIL=t@t",
			)

			runGit(t, dir, env, "init", "-q")
			runGit(t, dir, env, "commit", "-q", "--allow-empty", "-m", "init")
		})
	}
}
