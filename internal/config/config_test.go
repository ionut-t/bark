package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/templates"
	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOverrideProvider(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		configured  string
		override    string
		want        string
		wantErr     bool
		wantNoValue bool
	}{
		{
			name:       "empty override keeps configured provider",
			configured: "anthropic",
			override:   "",
			want:       "anthropic",
		},
		{
			name:       "valid override replaces configured provider",
			configured: "anthropic",
			override:   "openai",
			want:       "openai",
		},
		{
			name:       "override applies when nothing is configured",
			configured: "",
			override:   "ollama",
			want:       "ollama",
		},
		{
			name:       "invalid override returns error and keeps configured provider",
			configured: "anthropic",
			override:   "not-a-provider",
			want:       "anthropic",
			wantErr:    true,
		},
		{
			name:        "empty override with nothing configured leaves provider unset for auto-detection",
			configured:  "",
			override:    "",
			wantNoValue: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &config{data: Data{LLMProvider: tt.configured}}

			err := cfg.OverrideProvider(tt.override)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			got, err := cfg.GetLLMProvider()
			if tt.wantNoValue {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestOverrideProvider_AcceptsEverySupportedProvider(t *testing.T) {
	t.Parallel()

	for _, provider := range SupportedProviders() {
		t.Run(provider, func(t *testing.T) {
			t.Parallel()

			cfg := &config{}
			require.NoError(t, cfg.OverrideProvider(provider))

			got, err := cfg.GetLLMProvider()
			require.NoError(t, err)
			assert.Equal(t, provider, got)
		})
	}
}

func TestOverrideProvider_InvalidErrorListsSupportedProviders(t *testing.T) {
	t.Parallel()

	cfg := &config{}
	err := cfg.OverrideProvider("not-a-provider")
	require.Error(t, err)

	for _, provider := range SupportedProviders() {
		assert.Contains(t, err.Error(), provider)
	}
}

// The config file comment is a struct tag, so it can't be built from the
// list; this catches it going stale when a provider is added.
func TestConfigFileCommentListsSupportedProviders(t *testing.T) {
	t.Parallel()

	field, ok := reflect.TypeFor[Data]().FieldByName("LLMProvider")
	require.True(t, ok)
	comment := strings.ToLower(field.Tag.Get("comment"))

	for _, provider := range SupportedProviders() {
		assert.Contains(t, comment, provider)
	}
}

func TestSupportedProvidersReturnsCopy(t *testing.T) {
	t.Parallel()

	providers := SupportedProviders()
	providers[0] = "changed"

	assert.NotEqual(t, "changed", SupportedProviders()[0])
}

func readSaved(t *testing.T, path string) Data {
	t.Helper()

	content, err := os.ReadFile(path)
	require.NoError(t, err)

	var saved Data
	require.NoError(t, toml.Unmarshal(content, &saved))
	// An unset list is saved as [], which reads back empty; both mean the
	// default (the default house rules files, no preferred reviewers).
	if len(saved.HouseRulesFiles) == 0 {
		saved.HouseRulesFiles = nil
	}
	if len(saved.PreferredReviewers) == 0 {
		saved.PreferredReviewers = nil
	}
	return saved
}

// Each Config writes to its own path, so configs don't share state.
func TestNew_SettersWriteEveryValueToItsOwnPath(t *testing.T) {
	t.Parallel()

	data := Data{
		Editor:             "nano",
		LLMProvider:        "openai",
		LLMModel:           "gpt-x",
		MaxDiffTokens:      9000,
		MaxPromptTokens:    40000,
		MaxDiffLines:       300,
		RelativeNumber:     true,
		ContextEnrichment:  true,
		StructuredFindings: true,
		CheckFindings:      true,
	}

	tests := []struct {
		name string
		set  func(Config) error
		want func(Data) Data
	}{
		{
			name: "editor",
			set:  func(c Config) error { return c.SetEditor("vi") },
			want: func(d Data) Data { d.Editor = "vi"; return d },
		},
		{
			name: "provider",
			set:  func(c Config) error { return c.SetLLMProvider("anthropic") },
			want: func(d Data) Data { d.LLMProvider = "anthropic"; return d },
		},
		{
			name: "model",
			set:  func(c Config) error { return c.SetLLMModel("claude-sonnet-5-5") },
			want: func(d Data) Data { d.LLMModel = "claude-sonnet-5-5"; return d },
		},
		{
			name: "max diff tokens",
			set:  func(c Config) error { return c.SetMaxDiffTokens(0) },
			want: func(d Data) Data { d.MaxDiffTokens = 0; return d },
		},
		{
			name: "max prompt tokens",
			set:  func(c Config) error { return c.SetMaxPromptTokens(0) },
			want: func(d Data) Data { d.MaxPromptTokens = 0; return d },
		},
		{
			name: "max diff lines",
			set:  func(c Config) error { return c.SetMaxDiffLines(0) },
			want: func(d Data) Data { d.MaxDiffLines = 0; return d },
		},
		{
			name: "relative number",
			set:  func(c Config) error { return c.SetRelativeNumber(false) },
			want: func(d Data) Data { d.RelativeNumber = false; return d },
		},
		{
			name: "context enrichment",
			set:  func(c Config) error { return c.SetContextEnrichment(false) },
			want: func(d Data) Data { d.ContextEnrichment = false; return d },
		},
		{
			name: "structured findings",
			set:  func(c Config) error { return c.SetStructuredFindings(false) },
			want: func(d Data) Data { d.StructuredFindings = false; return d },
		},
		{
			name: "check findings",
			set:  func(c Config) error { return c.SetCheckFindings(false) },
			want: func(d Data) Data { d.CheckFindings = false; return d },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), configFileName)
			cfg := New(path, data)
			assert.Equal(t, path, cfg.Path())

			require.NoError(t, tt.set(cfg))
			assert.Equal(t, tt.want(data), readSaved(t, path))
		})
	}
}

func TestNew_EmptyEditorFallsBackToEnv(t *testing.T) {
	t.Setenv("EDITOR", "nano")

	assert.Equal(t, "nano", New("", Data{}).GetEditor())
	assert.Equal(t, "vi", New("", Data{Editor: "vi"}).GetEditor())
}

func TestEnsureFile_CreatesDefaultsOnce(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), configFileName)

	created, err := EnsureFile(path)
	require.NoError(t, err)
	assert.True(t, created)

	saved := readSaved(t, path)
	assert.Empty(t, saved.LLMModel, "no model works for every provider")
	assert.Empty(t, saved.LLMProvider)
	assert.NotEmpty(t, saved.Editor)
	assert.Equal(t, uint32(DEFAULT_MAX_DIFF_TOKENS), saved.MaxDiffTokens)
	assert.Equal(t, uint32(DEFAULT_MAX_DIFF_LINES), saved.MaxDiffLines)
	assert.True(t, saved.ContextEnrichment, "context enrichment is on by default")

	const existing = "model = 'kept'\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o644))

	created, err = EnsureFile(path)
	require.NoError(t, err)
	assert.False(t, created)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, existing, string(content))
}

// Overrides apply to one run only and are never saved.
func TestNew_OverridesAreNotSaved(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), configFileName)
	data := Data{Editor: "nano", LLMProvider: "openai", LLMModel: "gpt-x", MaxDiffLines: 300}
	cfg := New(path, data)

	cfg.OverrideModel("other-model")
	require.NoError(t, cfg.OverrideProvider("anthropic"))
	cfg.OverrideMaxDiffLines(10)
	cfg.OverrideContextEnrichment(true)
	cfg.OverrideStructuredFindings(true)
	cfg.OverrideCheckFindings(true)
	require.NoError(t, cfg.SetRelativeNumber(true))

	data.RelativeNumber = true
	assert.Equal(t, data, readSaved(t, path))
}

// Saving an unrelated setting keeps the overrides for the current run.
func TestNew_OverridesSurviveSetters(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), configFileName)
	cfg := New(path, Data{Editor: "nano", LLMProvider: "openai", LLMModel: "gpt-x", MaxDiffLines: 300})

	cfg.OverrideModel("other-model")
	require.NoError(t, cfg.OverrideProvider("anthropic"))
	cfg.OverrideMaxDiffLines(10)
	cfg.OverrideContextEnrichment(true)
	cfg.OverrideStructuredFindings(true)
	cfg.OverrideCheckFindings(true)
	require.NoError(t, cfg.SetRelativeNumber(true))

	model, err := cfg.GetLLMModel()
	require.NoError(t, err)
	assert.Equal(t, "other-model", model)

	provider, err := cfg.GetLLMProvider()
	require.NoError(t, err)
	assert.Equal(t, "anthropic", provider)

	assert.Equal(t, uint32(10), cfg.GetMaxDiffLines())
	assert.True(t, cfg.GetContextEnrichment())
	assert.True(t, cfg.GetStructuredFindings())
	assert.True(t, cfg.GetCheckFindings())
	assert.True(t, cfg.GetRelativeNumber())
}

// Setting an overridden field saves the new value and uses it from then on:
// the most recent change wins.
func TestNew_SetterReplacesOverride(t *testing.T) {
	t.Parallel()

	data := Data{Editor: "nano", LLMProvider: "openai", LLMModel: "gpt-x", MaxDiffLines: 300}

	tests := []struct {
		name     string
		override func(Config) error
		set      func(Config) error
		get      func(Config) any
		want     any
		saved    func(Data) Data
	}{
		{
			name:     "model",
			override: func(c Config) error { c.OverrideModel("other-model"); return nil },
			set:      func(c Config) error { return c.SetLLMModel("claude-sonnet-5-5") },
			get:      func(c Config) any { m, _ := c.GetLLMModel(); return m },
			want:     "claude-sonnet-5-5",
			saved:    func(d Data) Data { d.LLMModel = "claude-sonnet-5-5"; return d },
		},
		{
			name:     "model set back to the saved value",
			override: func(c Config) error { c.OverrideModel("other-model"); return nil },
			set:      func(c Config) error { return c.SetLLMModel("gpt-x") },
			get:      func(c Config) any { m, _ := c.GetLLMModel(); return m },
			want:     "gpt-x",
			saved:    func(d Data) Data { return d },
		},
		{
			name:     "provider",
			override: func(c Config) error { return c.OverrideProvider("anthropic") },
			set:      func(c Config) error { return c.SetLLMProvider("ollama") },
			get:      func(c Config) any { p, _ := c.GetLLMProvider(); return p },
			want:     "ollama",
			saved:    func(d Data) Data { d.LLMProvider = "ollama"; return d },
		},
		{
			name:     "max diff tokens",
			override: func(c Config) error { c.OverrideMaxDiffTokens(10); return nil },
			set:      func(c Config) error { return c.SetMaxDiffTokens(0) },
			get:      func(c Config) any { return c.GetMaxDiffTokens() },
			want:     uint32(0),
			saved:    func(d Data) Data { d.MaxDiffTokens = 0; return d },
		},
		{
			name:     "max prompt tokens",
			override: func(c Config) error { c.OverrideMaxPromptTokens(10); return nil },
			set:      func(c Config) error { return c.SetMaxPromptTokens(0) },
			get:      func(c Config) any { return c.GetMaxPromptTokens() },
			want:     uint32(0),
			saved:    func(d Data) Data { d.MaxPromptTokens = 0; return d },
		},
		{
			name:     "max diff lines",
			override: func(c Config) error { c.OverrideMaxDiffLines(10); return nil },
			set:      func(c Config) error { return c.SetMaxDiffLines(0) },
			get:      func(c Config) any { return c.GetMaxDiffLines() },
			want:     uint32(0),
			saved:    func(d Data) Data { d.MaxDiffLines = 0; return d },
		},
		{
			name:     "context enrichment",
			override: func(c Config) error { c.OverrideContextEnrichment(true); return nil },
			set:      func(c Config) error { return c.SetContextEnrichment(false) },
			get:      func(c Config) any { return c.GetContextEnrichment() },
			want:     false,
			saved:    func(d Data) Data { return d },
		},
		{
			name:     "structured findings",
			override: func(c Config) error { c.OverrideStructuredFindings(true); return nil },
			set:      func(c Config) error { return c.SetStructuredFindings(false) },
			get:      func(c Config) any { return c.GetStructuredFindings() },
			want:     false,
			saved:    func(d Data) Data { return d },
		},
		{
			name:     "check findings",
			override: func(c Config) error { c.OverrideCheckFindings(true); return nil },
			set:      func(c Config) error { return c.SetCheckFindings(false) },
			get:      func(c Config) any { return c.GetCheckFindings() },
			want:     false,
			saved:    func(d Data) Data { return d },
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), configFileName)
			require.NoError(t, writeConfig(path, data))
			cfg := New(path, data)

			require.NoError(t, tt.override(cfg))
			require.NoError(t, tt.set(cfg))

			assert.Equal(t, tt.want, tt.get(cfg))
			assert.Equal(t, tt.saved(data), readSaved(t, path))
		})
	}
}

// The TUI saves relative_number from a tea.Cmd goroutine while Update reads it, so a
// Config must be safe for concurrent use. Run with -race.
func TestConfig_ConcurrentUse(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), configFileName)
	cfg := New(path, Data{Editor: "nano", LLMProvider: "openai", LLMModel: "gpt-x", MaxDiffLines: 300})

	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { assert.NoError(t, cfg.SetRelativeNumber(i%2 == 0)) })
		wg.Go(func() { _ = cfg.GetRelativeNumber() })
		wg.Go(func() { assert.NoError(t, cfg.SetLLMModel(fmt.Sprintf("model-%d", i))) })
		wg.Go(func() { _, _ = cfg.GetLLMModel() })
		wg.Go(func() { assert.NoError(t, cfg.SetMaxDiffLines(uint32(i))) })
		wg.Go(func() { cfg.OverrideMaxDiffLines(uint32(i)) })
		wg.Go(func() { _ = cfg.GetMaxDiffLines() })
	}
	wg.Wait()

	// The file holds the last save, which is the current saved state.
	saved := readSaved(t, path)
	model, err := cfg.GetLLMModel()
	require.NoError(t, err)
	assert.Equal(t, cfg.GetRelativeNumber(), saved.RelativeNumber)
	assert.Equal(t, model, saved.LLMModel)
}

// A wrong-typed value under an old name is an error that doesn't print the
// whole struct Bark decodes into.
func TestDecodeData_WrongTypeOldKey(t *testing.T) {
	t.Parallel()

	_, err := DecodeData([]byte("llm_model = 42\n"))
	require.ErrorContains(t, err, "cannot decode TOML integer")
	assert.NotContains(t, err.Error(), "struct {", "the decoder prints an unnamed type in full")
}

// Each old key name in either file gets a warning that gives the new name.
func TestDeprecations_OldKeys(t *testing.T) {
	t.Parallel()

	cfg := New("/home/config.toml", Data{OldKeys: []string{OldLLMModelKey, OldLLMTimeoutKey}})
	cfg.ApplyRepo("/repo/.bark/config.toml", RepoData{OldKeys: []string{OldLLMProviderKey}})

	got := cfg.Deprecations()
	require.Len(t, got, 3)
	assert.Contains(t, got[0], "/home/config.toml sets llm_model, which is now called model")
	assert.Contains(t, got[1], "/home/config.toml sets llm_timeout, which is now called timeout")
	assert.Contains(t, got[2], "/repo/.bark/config.toml sets llm_provider, which is now called provider")

	assert.Contains(t, got[0], "bark config")
	assert.NotContains(t, got[2], "bark config", "it never writes a repository's file")
}

func TestDeprecations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data Data
		repo RepoData
		want []string
	}{
		{name: "none", data: Data{MaxPromptTokens: 9000}, repo: RepoData{MaxPromptTokens: new(uint32(9000))}},
		{name: "user file sets 0 (old default)", data: Data{MaxDiffTokens: 0, MaxDiffLines: 0}},
		{name: "user file sets tokens", data: Data{MaxDiffTokens: 9000}, want: []string{"/home/.bark/.config.toml sets max_diff_tokens = 9000"}},
		{name: "repo sets tokens, even 0", repo: RepoData{MaxDiffTokens: new(uint32(0))}, want: []string{"/repo/.bark/config.toml sets max_diff_tokens = 0"}},
		{name: "user file sets lines", data: Data{MaxDiffLines: 300}, want: []string{"/home/.bark/.config.toml sets max_diff_lines = 300"}},
		{name: "repo sets lines, even 0", repo: RepoData{MaxDiffLines: new(uint32(0))}, want: []string{"/repo/.bark/config.toml sets max_diff_lines = 0"}},
		{
			name: "both settings in both files",
			data: Data{MaxDiffTokens: 9000, MaxDiffLines: 300},
			repo: RepoData{MaxDiffTokens: new(uint32(8000)), MaxDiffLines: new(uint32(400))},
			want: []string{
				"/home/.bark/.config.toml sets max_diff_tokens = 9000",
				"/home/.bark/.config.toml sets max_diff_lines = 300",
				"/repo/.bark/config.toml sets max_diff_tokens = 8000",
				"/repo/.bark/config.toml sets max_diff_lines = 400",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := New("/home/.bark/.config.toml", tt.data)
			cfg.ApplyRepo("/repo/.bark/config.toml", tt.repo)

			got := cfg.Deprecations()
			require.Len(t, got, len(tt.want))
			for i, want := range tt.want {
				assert.Contains(t, got[i], want)
				if strings.HasSuffix(want, " = 0") {
					assert.Contains(t, got[i], "remove it once")
					assert.NotContains(t, got[i], "max_prompt_tokens", "0 there would lift another limit")
					continue
				}

				assert.Contains(t, got[i], "use max_prompt_tokens")
				assert.Contains(t, got[i], "higher number")
			}
		})
	}
}

// isolate points Bark's directories at a fresh temporary tree and returns
// the config directory.
func isolate(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("XDG defaults differ on Windows")
	}
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	return filepath.Join(root, "config", "bark")
}

func TestPathsCreatesConfigDir(t *testing.T) {
	dir := isolate(t)

	p, err := Paths()
	require.NoError(t, err)
	assert.Equal(t, dir, p.Config)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	path, err := DefaultFilePath()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "config.toml"), path)
}

func TestInstructionFilePaths(t *testing.T) {
	dir := isolate(t)
	assert.Equal(t, filepath.Join(dir, commitInstructionsFileName), GetCommitFilePath())
	assert.Equal(t, filepath.Join(dir, prInstructionsFileName), GetPRFilePath())
}

func TestInitialiseCommitInstructions(t *testing.T) {
	dir := isolate(t)
	_, err := Paths()
	require.NoError(t, err)

	require.NoError(t, InitialiseCommitInstructions())
	commit, err := os.ReadFile(GetCommitFilePath())
	require.NoError(t, err)
	assert.Equal(t, templates.GetDefaultCommitInstructions(), string(commit))
	pr, err := os.ReadFile(GetPRFilePath())
	require.NoError(t, err)
	assert.Equal(t, templates.GetDefaultPRInstructions(), string(pr))

	// Existing files are kept.
	require.NoError(t, os.WriteFile(filepath.Join(dir, commitInstructionsFileName), []byte("mine"), 0o644))
	require.NoError(t, InitialiseCommitInstructions())
	commit, err = os.ReadFile(GetCommitFilePath())
	require.NoError(t, err)
	assert.Equal(t, "mine", string(commit))
}

func TestInitialiseCommitInstructionsWithoutConfigDir(t *testing.T) {
	isolate(t)
	assert.ErrorContains(t, InitialiseCommitInstructions(), "failed to write commit instructions")
}

func TestGetCommitInstructions(t *testing.T) {
	dir := isolate(t)
	cfg := New("", Data{})

	assert.Equal(t, templates.GetDefaultCommitInstructions(), cfg.GetCommitInstructions(), "missing file")

	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, commitInstructionsFileName)
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	assert.Equal(t, templates.GetDefaultCommitInstructions(), cfg.GetCommitInstructions(), "empty file")

	require.NoError(t, os.WriteFile(path, []byte("Use emoji."), 0o644))
	assert.Equal(t, "Use emoji.", cfg.GetCommitInstructions())
}

func TestGetPRInstructions(t *testing.T) {
	dir := isolate(t)
	cfg := New("", Data{})

	assert.Equal(t, templates.GetDefaultPRInstructions(), cfg.GetPRInstructions(), "missing file")

	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, prInstructionsFileName)
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	assert.Equal(t, templates.GetDefaultPRInstructions(), cfg.GetPRInstructions(), "empty file")

	require.NoError(t, os.WriteFile(path, []byte("User PR rules."), 0o644))
	assert.Equal(t, "User PR rules.", cfg.GetPRInstructions())
}

func TestGetPRInstructions_IgnoresWorkingDir(t *testing.T) {
	dir := isolate(t)
	t.Chdir(t.TempDir())
	cfg := New("", Data{})

	require.NoError(t, os.WriteFile(prInstructionsFileName, []byte("Stray file."), 0o644))
	assert.Equal(t, templates.GetDefaultPRInstructions(), cfg.GetPRInstructions(), "nothing configured")

	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, prInstructionsFileName), []byte("User PR rules."), 0o644))
	assert.Equal(t, "User PR rules.", cfg.GetPRInstructions(), "config dir file")
}

func TestLLMTimeout(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), configFileName)
	cfg := New(path, Data{Editor: "vi"})
	assert.Equal(t, 3*time.Minute, cfg.GetLLMTimeout(3*time.Minute), "the caller's default unless set")

	require.NoError(t, cfg.SetLLMTimeout(" 10m "))
	assert.Equal(t, 10*time.Minute, cfg.GetLLMTimeout(3*time.Minute))
	assert.Equal(t, "10m", readSaved(t, path).LLMTimeout)

	assert.Error(t, cfg.SetLLMTimeout("forever"))
	assert.Error(t, cfg.OverrideLLMTimeout("0s"))
	assert.Equal(t, 10*time.Minute, cfg.GetLLMTimeout(3*time.Minute))

	cfg.ApplyRepo("/repo/.bark/config.toml", RepoData{LLMTimeout: new("15m")})
	assert.Equal(t, 15*time.Minute, cfg.GetLLMTimeout(3*time.Minute), "the repository's value beats the user's")

	require.NoError(t, cfg.OverrideLLMTimeout("90s"))
	assert.Equal(t, 90*time.Second, cfg.GetLLMTimeout(3*time.Minute), "the flag beats the repository's value")
	assert.Equal(t, "10m", readSaved(t, path).LLMTimeout, "overrides are never saved")

	require.NoError(t, cfg.OverrideLLMTimeout(""))
	assert.Equal(t, 3*time.Minute, cfg.GetLLMTimeout(3*time.Minute), "an empty flag means the default")

	require.NoError(t, cfg.SetLLMTimeout(""))
	assert.Equal(t, 15*time.Minute, cfg.GetLLMTimeout(3*time.Minute), "setting replaces the override")
	assert.Empty(t, readSaved(t, path).LLMTimeout)
}

// FailOnOverride says whether this run's flag set fail_on, empty included.
func TestFailOnOverride(t *testing.T) {
	t.Parallel()

	cfg := New("", Data{FailOn: "low"})
	cfg.ApplyRepo("/repo/.bark/config.toml", RepoData{FailOn: new("high")})
	_, ok := cfg.FailOnOverride()
	assert.False(t, ok, "the user's and repository's values aren't a flag")

	require.NoError(t, cfg.OverrideFailOn(""))
	got, ok := cfg.FailOnOverride()
	assert.True(t, ok)
	assert.Empty(t, got)

	require.NoError(t, cfg.OverrideFailOn("HIGH"))
	got, ok = cfg.FailOnOverride()
	assert.True(t, ok)
	assert.Equal(t, "high", got)
}
