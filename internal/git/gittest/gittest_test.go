package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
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
				t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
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

func assertConfigWriteStaysInRepo(t *testing.T, extCfg string, env []string) {
	t.Helper()

	dir := t.TempDir()
	runGit(t, dir, env, "init", "-q")
	runGit(t, dir, env, "config", "user.name", "Test")
	runGit(t, dir, env, "config", "user.email", "t@example.com")
	runGit(t, dir, env, "commit", "-q", "--allow-empty", "-m", "init")

	_, err := os.Stat(extCfg)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func setupXDGConfig(t *testing.T) {
	t.Helper()

	xdgDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(xdgDir, "git"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(xdgDir, "git", "ignore"), []byte("*.txt\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(xdgDir, "git", "attributes"), []byte("*.txt binary\n"), 0o644))

	t.Setenv("XDG_CONFIG_HOME", xdgDir)
}

func assertDefaultExcludesAndAttributesIgnored(t *testing.T, env []string) {
	t.Helper()

	dir := t.TempDir()
	runGit(t, dir, env, "init", "-q")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "base.txt"), []byte("hello\n"), 0o644))
	runGit(t, dir, env, "add", "base.txt")

	cmd := exec.Command("git", "diff", "--cached")
	cmd.Dir = dir
	cmd.Env = env

	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "+hello")
	assert.NotContains(t, string(out), "Binary files")
}

func TestIsolateConfig_UnsetsGitConfig(t *testing.T) {
	extCfg := filepath.Join(t.TempDir(), "external-gitconfig")
	t.Setenv("GIT_CONFIG", extCfg)
	IsolateConfig(t)

	assertConfigWriteStaysInRepo(t, extCfg, os.Environ())
}

func TestIsolateConfig_IgnoresDefaultExcludesAndAttributes(t *testing.T) {
	setupXDGConfig(t)
	IsolateConfig(t)

	assertDefaultExcludesAndAttributesIgnored(t, os.Environ())
}

func assertRepoExcludesAndAttributesRespected(t *testing.T, env []string) {
	t.Helper()

	dir := t.TempDir()
	runGit(t, dir, env, "init", "-q")

	exclPath := filepath.Join(dir, "local.ignore")
	attrPath := filepath.Join(dir, "local.attributes")
	require.NoError(t, os.WriteFile(exclPath, []byte("*.ignored\n"), 0o644))
	require.NoError(t, os.WriteFile(attrPath, []byte("*.bin binary\n"), 0o644))

	runGit(t, dir, env, "config", "core.excludesFile", exclPath)
	runGit(t, dir, env, "config", "core.attributesFile", attrPath)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.ignored"), []byte("x\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.bin"), []byte("hello\n"), 0o644))
	runGit(t, dir, env, "add", "a.bin")

	runGit(t, dir, env, "check-ignore", "a.ignored")

	diff := exec.Command("git", "diff", "--cached")
	diff.Dir = dir
	diff.Env = env

	out, err := diff.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Contains(t, string(out), "Binary files")
}

func TestIsolateConfig_RespectsRepoExcludesAndAttributes(t *testing.T) {
	setupXDGConfig(t)
	IsolateConfig(t)

	assertRepoExcludesAndAttributesRespected(t, os.Environ())
}

func TestIsolatedEnv(t *testing.T) {
	for _, tt := range signingCases(t) {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup(t)

			dir := t.TempDir()
			env := IsolatedEnv(t, os.Environ())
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

func TestIsolatedEnv_RemovesGitConfig(t *testing.T) {
	extCfg := filepath.Join(t.TempDir(), "external-gitconfig")
	t.Setenv("GIT_CONFIG", extCfg)

	assertConfigWriteStaysInRepo(t, extCfg, IsolatedEnv(t, os.Environ()))
}

func TestIsolatedEnv_IgnoresDefaultExcludesAndAttributes(t *testing.T) {
	setupXDGConfig(t)

	assertDefaultExcludesAndAttributesIgnored(t, IsolatedEnv(t, os.Environ()))
}

func TestIsolatedEnv_RespectsRepoExcludesAndAttributes(t *testing.T) {
	setupXDGConfig(t)

	assertRepoExcludesAndAttributesRespected(t, IsolatedEnv(t, os.Environ()))
}
