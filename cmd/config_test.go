package cmd

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type savedConfig struct {
	Editor             string `toml:"editor"`
	LLMProvider        string `toml:"provider"`
	LLMModel           string `toml:"model"`
	MaxDiffTokens      uint32 `toml:"max_diff_tokens"`
	MaxPromptTokens    uint32 `toml:"max_prompt_tokens"`
	MaxDiffLines       uint32 `toml:"max_diff_lines"`
	ContextEnrichment  bool   `toml:"context_enrichment"`
	StructuredFindings bool   `toml:"structured_findings"`
	CheckFindings      bool   `toml:"check_findings"`
	MinSeverity        string `toml:"min_severity"`
	FailOn             string `toml:"fail_on"`
	Effort             string `toml:"effort"`
	LLMTimeout         string `toml:"timeout"`
}

func readSavedConfig(t *testing.T, path string) savedConfig {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var saved savedConfig
	require.NoError(t, toml.Unmarshal(data, &saved))
	return saved
}

// runConfigCmd runs `bark config <args>` against a config file in a temp dir
// that starts with the given contents, and returns what was saved, without
// the editor. Each call loads its own Config, so tests can run in parallel.
func runConfigCmd(t *testing.T, existing string, args ...string) savedConfig {
	t.Helper()

	// If no flag counts as set, the command opens the editor instead; make
	// that a no-op so the test fails on the saved values rather than hanging.
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'true'\n"+existing), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	cmd := configCmd(staticConfig(cfg))
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	require.NoError(t, cmd.Execute())

	saved := readSavedConfig(t, path)
	saved.Editor = ""
	return saved
}

func TestConfigCmd_SetsValues(t *testing.T) {
	t.Parallel()

	base := savedConfig{
		LLMProvider:        "anthropic",
		LLMModel:           "claude-sonnet-5-5",
		ContextEnrichment:  true,
		StructuredFindings: true,
		CheckFindings:      true,
	}
	withTokens, withLines := base, base
	withTokens.MaxDiffTokens = 8000
	withLines.MaxDiffLines = 500

	tests := []struct {
		name string
		args []string
		want savedConfig
	}{
		{
			name: "long flags",
			args: []string{"--provider", "anthropic", "--model", "claude-sonnet-5-5", "--max-diff-tokens", "8000", "--context-enrichment", "--structured-findings", "--check-findings"},
			want: withTokens,
		},
		{
			name: "short flags",
			args: []string{"-p", "anthropic", "-m", "claude-sonnet-5-5", "--max-diff-tokens", "8000", "--context-enrichment", "--structured-findings", "--check-findings"},
			want: withTokens,
		},
		{
			name: "deprecated flags still work",
			args: []string{"--llm_provider", "anthropic", "--llm_model", "claude-sonnet-5-5", "--max_diff_lines", "500", "--context_enrichment", "--structured-findings", "--check-findings"},
			want: withLines,
		},
		{
			name: "deprecated --max-diff-lines still works",
			args: []string{"-p", "anthropic", "-m", "claude-sonnet-5-5", "--max-diff-lines", "500", "--context-enrichment", "--structured-findings", "--check-findings"},
			want: withLines,
		},
		{
			name: "deprecated -d still works",
			args: []string{"-p", "anthropic", "-m", "claude-sonnet-5-5", "-d", "500", "--context-enrichment", "--structured-findings", "--check-findings"},
			want: withLines,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, runConfigCmd(t, "", tt.args...))
		})
	}
}

// Zero and false are real settings (0 disables the diff limit), so passing
// them must save them rather than be treated as "flag not given".
func TestConfigCmd_SetsZeroValues(t *testing.T) {
	t.Parallel()

	const existing = "max_diff_tokens = 9000\nmax_prompt_tokens = 40000\nmax_diff_lines = 300\ncontext_enrichment = true\nstructured_findings = true\ncheck_findings = true\n"
	base := savedConfig{LLMModel: config.DefaultData().LLMModel, MaxDiffTokens: 9000, MaxPromptTokens: 40000, MaxDiffLines: 300, ContextEnrichment: true, StructuredFindings: true, CheckFindings: true}
	with := func(change func(*savedConfig)) savedConfig {
		c := base
		change(&c)
		return c
	}

	tests := []struct {
		name string
		args []string
		want savedConfig
	}{
		{name: "--max-diff-tokens 0", args: []string{"--max-diff-tokens", "0"}, want: with(func(c *savedConfig) { c.MaxDiffTokens = 0 })},
		{name: "--max-prompt-tokens 0", args: []string{"--max-prompt-tokens", "0"}, want: with(func(c *savedConfig) { c.MaxPromptTokens = 0 })},
		{name: "--max-prompt-tokens 5000", args: []string{"--max-prompt-tokens", "5000"}, want: with(func(c *savedConfig) { c.MaxPromptTokens = 5000 })},
		{name: "-d 0", args: []string{"-d", "0"}, want: with(func(c *savedConfig) { c.MaxDiffLines = 0 })},
		{name: "--max-diff-lines 0", args: []string{"--max-diff-lines", "0"}, want: with(func(c *savedConfig) { c.MaxDiffLines = 0 })},
		{name: "--max_diff_lines 0", args: []string{"--max_diff_lines", "0"}, want: with(func(c *savedConfig) { c.MaxDiffLines = 0 })},
		{name: "--context-enrichment=false", args: []string{"--context-enrichment=false"}, want: with(func(c *savedConfig) { c.ContextEnrichment = false })},
		{name: "--context_enrichment=false", args: []string{"--context_enrichment=false"}, want: with(func(c *savedConfig) { c.ContextEnrichment = false })},
		{name: "--structured-findings=false", args: []string{"--structured-findings=false"}, want: with(func(c *savedConfig) { c.StructuredFindings = false })},
		{name: "--check-findings=false", args: []string{"--check-findings=false"}, want: with(func(c *savedConfig) { c.CheckFindings = false })},
		{name: "--min-severity high", args: []string{"--min-severity", "high"}, want: with(func(c *savedConfig) { c.MinSeverity = "high" })},
		{name: "--fail-on critical", args: []string{"--fail-on", "critical"}, want: with(func(c *savedConfig) { c.FailOn = "critical" })},
		{name: "--effort low", args: []string{"--effort", "Low"}, want: with(func(c *savedConfig) { c.Effort = "low" })},
		{name: "--timeout 10m", args: []string{"--timeout", "10m"}, want: with(func(c *savedConfig) { c.LLMTimeout = "10m" })},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, runConfigCmd(t, existing, tt.args...))
		})
	}
}

// Setting one value must keep the others already in the file.
func TestConfigCmd_KeepsOtherValues(t *testing.T) {
	t.Parallel()

	const existing = "provider = 'openai'\nmodel = 'gpt-x'\nmax_diff_lines = 300\ncontext_enrichment = true\n"

	got := runConfigCmd(t, existing, "-e", "nano")
	assert.Equal(t, savedConfig{LLMProvider: "openai", LLMModel: "gpt-x", MaxDiffLines: 300, ContextEnrichment: true, CheckFindings: true}, got)
}

func TestConfigCmd_OldFlagNamesAreHiddenAndDeprecated(t *testing.T) {
	t.Parallel()

	renamed := map[string]string{
		config.OldLLMProviderKey:    "provider",
		config.OldLLMModelKey:       "model",
		config.MaxDiffLinesKey:      "max-prompt-tokens",
		config.ContextEnrichmentKey: "context-enrichment",
	}

	flags := configCmd(staticConfig(config.New("", config.Data{}))).Flags()
	for oldName, newName := range renamed {
		old := flags.Lookup(oldName)
		require.NotNil(t, old, oldName)
		assert.True(t, old.Hidden, "%s should be hidden", oldName)
		assert.Contains(t, old.Deprecated, "--"+newName)
		assert.Empty(t, old.Shorthand, "%s should not keep a shorthand", oldName)

		require.NotNil(t, flags.Lookup(newName), newName)
	}
}

// --max-diff-tokens and --max-diff-lines are deprecated in favour of
// --max-prompt-tokens: hidden from help, with a notice that points at the new
// flag and says the old number is too low for it.
func TestDiffLimitFlagsAreDeprecated(t *testing.T) {
	t.Parallel()

	getCfg := staticConfig(config.New("", config.Data{}))
	for name, cmd := range map[string]*cobra.Command{
		"config": configCmd(getCfg),
		"review": reviewCmd(getCfg),
		"pr":     prCmd(getCfg),
	} {
		for _, oldName := range []string{"max-diff-tokens", "max-diff-lines"} {
			old := cmd.Flags().Lookup(oldName)
			require.NotNil(t, old, "%s: --%s", name, oldName)
			assert.True(t, old.Hidden, "%s: --%s should be hidden", name, oldName)
			assert.Contains(t, old.Deprecated, "use --max-prompt-tokens", "%s: --%s", name, oldName)
			assert.Contains(t, old.Deprecated, "higher number", "%s: --%s", name, oldName)
		}

		current := cmd.Flags().Lookup("max-prompt-tokens")
		require.NotNil(t, current, name)
		assert.False(t, current.Hidden, name)
	}
}

// A new config file doesn't mention the deprecated max_diff_tokens and
// max_diff_lines.
func TestLoadConfig_NewFileLeavesOutDiffLimits(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	_, err := loadConfig(path)
	require.NoError(t, err)

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(content), config.MaxPromptTokensKey)
	assert.NotContains(t, string(content), config.MaxDiffTokensKey)
	assert.NotContains(t, string(content), config.MaxDiffLinesKey)
}

// Setting the editor saves it alongside the other values.
func TestConfigCmd_SetsEditor(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'vi'\nmodel = 'gpt-x'\n"), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	cmd := configCmd(staticConfig(cfg))
	cmd.SetArgs([]string{"-e", "nano"})
	require.NoError(t, cmd.Execute())

	assert.Equal(t, savedConfig{Editor: "nano", LLMModel: "gpt-x", ContextEnrichment: true, CheckFindings: true}, readSavedConfig(t, path))
}

// Every field saved to the config file must be read back. Catches a field
// added to config.Data that loading doesn't pick up.
func TestReadConfigData_ReadsEveryField(t *testing.T) {
	t.Parallel()

	want := config.Data{
		Editor:             "nano",
		LLMProvider:        "anthropic",
		LLMModel:           "claude-sonnet-5-5",
		MaxDiffTokens:      9000,
		MaxPromptTokens:    40000,
		MaxDiffLines:       300,
		RelativeNumber:     true,
		ContextEnrichment:  false,
		StructuredFindings: true,
		CheckFindings:      false,
		MinSeverity:        "high",
		FailOn:             "critical",
		HouseRules:         false,
		HouseRulesFiles:    []string{"docs/STYLE.md"},
		Effort:             "low",
		LLMTimeout:         "10m",
		PreferredReviewers: []string{"Yoda", "Linus"},
	}

	// Loading starts from the defaults, so a field left at its default here
	// would pass even if it isn't read.
	fields := reflect.ValueOf(want)
	defaults := reflect.ValueOf(config.DefaultData())
	for i := range fields.NumField() {
		if fields.Type().Field(i).Tag.Get("toml") == "-" {
			continue // never in the file
		}

		require.NotEqual(t, defaults.Field(i).Interface(), fields.Field(i).Interface(),
			"set %s to a value other than its default in this test", fields.Type().Field(i).Name)
	}

	out, err := toml.Marshal(want)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, out, 0o644))

	got, err := readConfigData(path)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}

// Keys missing from the file load as defaults, not Go zero values; keys
// present in the file win, even when they hold the zero value.
func TestReadConfigData_MissingKeysUseDefaults(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		contents string
		want     config.Data
	}{
		{
			name:     "only editor",
			contents: "editor = 'nano'\n",
			want:     withDefaults(func(d *config.Data) { d.Editor = "nano" }),
		},
		{
			name:     "only provider and model",
			contents: "provider = 'anthropic'\nmodel = 'custom-model'\n",
			want: withDefaults(func(d *config.Data) {
				d.LLMProvider = "anthropic"
				d.LLMModel = "custom-model"
			}),
		},
		{
			name:     "empty file",
			contents: "",
			want:     withDefaults(func(*config.Data) {}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, os.WriteFile(path, []byte(tt.contents), 0o644))

			got, err := readConfigData(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Saving one setting to a partial file must write defaults for the missing
// keys, not zeros.
func TestConfigCmd_PartialFileSavesDefaults(t *testing.T) {
	t.Parallel()

	want := withDefaults(func(d *config.Data) { d.LLMProvider = "anthropic" })

	got := runConfigCmd(t, "", "-p", "anthropic")
	assert.Equal(t, savedConfig{
		LLMProvider:       want.LLMProvider,
		LLMModel:          want.LLMModel,
		MaxDiffTokens:     want.MaxDiffTokens,
		MaxDiffLines:      want.MaxDiffLines,
		ContextEnrichment: want.ContextEnrichment,
		CheckFindings:     want.CheckFindings,
	}, got)
}

// withDefaults returns the default config data with change applied, so a
// test lists only the fields that differ from the defaults.
func withDefaults(change func(*config.Data)) config.Data {
	d := config.DefaultData()
	change(&d)
	return d
}

func TestLoadConfig_ReadsFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	const contents = `editor = 'nano'
provider = 'anthropic'
model = 'claude-sonnet-5-5'
max_diff_tokens = 9000
max_diff_lines = 300
relative_number = true
context_enrichment = true
structured_findings = true
`
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	assert.Equal(t, path, cfg.Path())
	assert.Equal(t, "nano", cfg.GetEditor())
	provider, err := cfg.GetLLMProvider()
	require.NoError(t, err)
	assert.Equal(t, "anthropic", provider)
	model, err := cfg.GetLLMModel()
	require.NoError(t, err)
	assert.Equal(t, "claude-sonnet-5-5", model)
	assert.Equal(t, uint32(9000), cfg.GetMaxDiffTokens())
	assert.Equal(t, uint32(300), cfg.GetMaxDiffLines())
	assert.True(t, cfg.GetRelativeNumber())
	assert.True(t, cfg.GetStructuredFindings())
	assert.True(t, cfg.GetContextEnrichment())
}

func TestLoadConfig_CreatesMissingFileWithDefaults(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	_, err = cfg.GetLLMModel()
	require.ErrorIs(t, err, config.ErrLLMModelNotSet, "no model works for every provider")
	assert.Contains(t, err.Error(), "bark config --model")
	_, err = cfg.GetLLMProvider()
	assert.Error(t, err, "provider should be unset so it is auto-detected")

	saved := readSavedConfig(t, path)
	assert.Empty(t, saved.LLMModel)
	assert.NotEmpty(t, saved.Editor)
}

func TestLoadConfig_FileWithoutModelHasNoModel(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'true'\n"), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	_, err = cfg.GetLLMModel()
	assert.ErrorIs(t, err, config.ErrLLMModelNotSet)
}

func TestLoadConfig_InvalidFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("not = = toml"), 0o644))

	_, err := loadConfig(path)
	assert.Error(t, err)
}

func TestLoadConfigFrom_MissingFileIsAnError(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "missing.toml")

	_, err := loadConfigFrom(path)

	require.ErrorIs(t, err, os.ErrNotExist)
	assert.NoFileExists(t, path, "a mistyped --config path must not be created")
}

func TestLoadConfigFrom_ReadsGivenFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "custom.toml")
	require.NoError(t, os.WriteFile(path, []byte("provider = 'anthropic'\nmodel = 'custom-model'\n"), 0o644))

	cfg, err := loadConfigFrom(path)
	require.NoError(t, err)

	assert.Equal(t, path, cfg.Path())
	provider, err := cfg.GetLLMProvider()
	require.NoError(t, err)
	assert.Equal(t, "anthropic", provider)

	model, err := cfg.GetLLMModel()
	require.NoError(t, err)
	assert.Equal(t, "custom-model", model)
}

// The config file is TOML whatever its name, so --config works with any
// extension.
func TestReadConfigData_AnyFileName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"config.toml", "bark.conf", "barkrc"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), name)
			require.NoError(t, os.WriteFile(path, []byte("model = 'custom-model'\n"), 0o644))

			got, err := readConfigData(path)
			require.NoError(t, err)
			assert.Equal(t, withDefaults(func(d *config.Data) { d.LLMModel = "custom-model" }), got)
		})
	}
}

// A value of the wrong type is an error, not silently converted.
func TestReadConfigData_InvalidValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		contents string
	}{
		{name: "negative max_diff_lines", contents: "max_diff_lines = -1\n"},
		{name: "quoted number", contents: "max_diff_lines = '300'\n"},
		{name: "quoted bool", contents: "relative_number = 'true'\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, os.WriteFile(path, []byte(tt.contents), 0o644))

			got, err := readConfigData(path)
			require.Error(t, err, "loaded %+v", got)
			assert.Contains(t, err.Error(), path+":1:")
		})
	}
}

// The names provider, model and timeout had with an llm_ prefix still load,
// and the new name wins when a file sets both, even to nothing.
func TestReadConfigData_OldKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		contents string
		want     config.Data
	}{
		{
			name:     "old names",
			contents: "llm_provider = 'openai'\nllm_model = 'gpt-x'\nllm_timeout = ' 10m '\n",
			want: withDefaults(func(d *config.Data) {
				d.LLMProvider = "openai"
				d.LLMModel = "gpt-x"
				d.LLMTimeout = "10m"
				d.OldKeys = []string{"llm_provider", "llm_model", "llm_timeout"}
			}),
		},
		{
			name:     "old and new names of different settings",
			contents: "provider = 'openai'\nllm_model = 'gpt-x'\n",
			want: withDefaults(func(d *config.Data) {
				d.LLMProvider = "openai"
				d.LLMModel = "gpt-x"
				d.OldKeys = []string{"llm_model"}
			}),
		},
		{
			name:     "the new name wins in either order",
			contents: "model = 'new'\nllm_model = 'old'\nllm_timeout = 'invalid but unused'\ntimeout = '5m'\n",
			want: withDefaults(func(d *config.Data) {
				d.LLMModel = "new"
				d.LLMTimeout = "5m"
				d.OldKeys = []string{"llm_model", "llm_timeout"}
			}),
		},
		{
			name:     "an empty new name wins",
			contents: "provider = ''\nllm_provider = 'openai'\n",
			want: withDefaults(func(d *config.Data) {
				d.OldKeys = []string{"llm_provider"}
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, os.WriteFile(path, []byte(tt.contents), 0o644))

			got, err := readConfigData(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Saving any setting rewrites the old names as the new ones and keeps their
// values.
func TestConfigCmd_SavingRenamesOldKeys(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'vi'\nllm_provider = 'openai'\nllm_model = 'gpt-x'\nllm_timeout = '10m'\n"), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	cmd := configCmd(staticConfig(cfg))
	cmd.SetArgs([]string{"--effort", "low"})
	require.NoError(t, cmd.Execute())

	want := savedConfig{
		Editor:            "vi",
		LLMProvider:       "openai",
		LLMModel:          "gpt-x",
		ContextEnrichment: true,
		CheckFindings:     true,
		Effort:            "low",
		LLMTimeout:        "10m",
	}
	assert.Equal(t, want, readSavedConfig(t, path))

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(content), "llm_")
	assert.NotContains(t, string(content), "OldKeys")
}

func TestReadConfigData_InvalidLLMTimeout(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("timeout = '300'\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "invalid timeout")
}

// An invalid --timeout is rejected without saving anything.
func TestConfigCmd_InvalidTimeout(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("timeout = '10m'\n"), 0o644))
	cfg, err := loadConfig(path)
	require.NoError(t, err)

	cmd := configCmd(staticConfig(cfg))
	cmd.SetArgs([]string{"--timeout", "0s"})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	require.ErrorContains(t, cmd.Execute(), "must be more than 0")
	assert.Equal(t, "10m", readSavedConfig(t, path).LLMTimeout)
}

// runConfigCmdWithEditor runs `bark config <args>` against a config file with
// the given contents and a fake editor. It returns what the file holds after,
// whether the editor was opened, and the command's error.
func runConfigCmdWithEditor(t *testing.T, existing string, args ...string) (config.Data, bool, error) {
	t.Helper()

	dir := t.TempDir()
	script := filepath.Join(dir, "editor.sh")
	require.NoError(t, os.WriteFile(script, []byte(`: > "$1.opened"`+"\n"), 0o644))

	path := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'bash "+script+"'\n"+existing), 0o644))

	cfg, err := loadConfig(path)
	require.NoError(t, err)

	cmd := configCmd(staticConfig(cfg))
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	runErr := cmd.Execute()

	saved, err := readConfigData(path)
	require.NoError(t, err)

	// Saving writes an unset list as [], which no flag here changes.
	if len(saved.HouseRulesFiles) == 0 {
		saved.HouseRulesFiles = nil
	}
	if len(saved.PreferredReviewers) == 0 {
		saved.PreferredReviewers = nil
	}

	_, statErr := os.Stat(path + ".opened")
	return saved, statErr == nil, runErr
}

// Without a setting to save, the command opens the config in the editor. An
// empty editor, provider or model counts as not passed; for the other flags
// any value counts, even an empty one or the one already saved.
func TestConfigCmd_OpensEditorOnlyWithoutSettings(t *testing.T) {
	t.Parallel()

	const existing = "provider = 'openai'\nmodel = 'gpt-x'\nmin_severity = 'high'\nfail_on = 'critical'\neffort = 'low'\ntimeout = '10m'\n"

	tests := []struct {
		name       string
		args       []string
		wantOpened bool
		change     func(*config.Data)
	}{
		{name: "no flags", args: []string{}, wantOpened: true}, // nil would make cobra read os.Args
		{name: "empty editor", args: []string{"--editor", ""}, wantOpened: true},
		{name: "empty provider", args: []string{"--provider", ""}, wantOpened: true},
		{name: "empty model", args: []string{"--model", ""}, wantOpened: true},
		{name: "empty min-severity", args: []string{"--min-severity", ""}, change: func(d *config.Data) { d.MinSeverity = "" }},
		{name: "empty fail-on", args: []string{"--fail-on", ""}, change: func(d *config.Data) { d.FailOn = "" }},
		{name: "empty effort", args: []string{"--effort", ""}, change: func(d *config.Data) { d.Effort = "" }},
		{name: "empty timeout", args: []string{"--timeout", ""}, change: func(d *config.Data) { d.LLMTimeout = "" }},
		{name: "house-rules off", args: []string{"--house-rules=false"}, change: func(d *config.Data) { d.HouseRules = false }},
		{name: "value already saved", args: []string{"--effort", "low"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, opened, err := runConfigCmdWithEditor(t, existing, tt.args...)
			require.NoError(t, err)
			assert.Equal(t, tt.wantOpened, opened)

			want := withDefaults(func(d *config.Data) {
				d.Editor = got.Editor // the fake editor's path
				d.LLMProvider = "openai"
				d.LLMModel = "gpt-x"
				d.MinSeverity = "high"
				d.FailOn = "critical"
				d.Effort = "low"
				d.LLMTimeout = "10m"
			})
			if tt.change != nil {
				tt.change(&want)
			}
			assert.Equal(t, want, got)
		})
	}
}

// Settings are saved one at a time in a fixed order, so an invalid value
// keeps the ones before it and drops the ones after it.
func TestConfigCmd_InvalidValueKeepsEarlierSettings(t *testing.T) {
	t.Parallel()

	// In reverse order, to show that the order of the flags doesn't matter.
	valid := []string{
		"--timeout", "10m",
		"--effort", "low",
		"--fail-on", "critical",
		"--min-severity", "high",
		"--house-rules=false",
		"--check-findings=false",
		"--structured-findings",
		"--context-enrichment=false",
		"--max-diff-lines", "300",
		"--max-prompt-tokens", "5000",
		"--max-diff-tokens", "8000",
		"--model", "gpt-x",
		"--provider", "openai",
		"--editor", "nano",
	}
	beforeSeverity := withDefaults(func(d *config.Data) {
		d.Editor = "nano"
		d.LLMProvider = "openai"
		d.LLMModel = "gpt-x"
		d.MaxDiffTokens = 8000
		d.MaxPromptTokens = 5000
		d.MaxDiffLines = 300
		d.ContextEnrichment = false
		d.StructuredFindings = true
		d.CheckFindings = false
		d.HouseRules = false
	})
	beforeFailOn := beforeSeverity
	beforeFailOn.MinSeverity = "high"
	beforeEffort := beforeFailOn
	beforeEffort.FailOn = "critical"
	beforeTimeout := beforeEffort
	beforeTimeout.Effort = "low"

	tests := []struct {
		flag    string
		wantErr string
		want    config.Data
	}{
		{flag: "--min-severity", wantErr: "min_severity", want: beforeSeverity},
		{flag: "--fail-on", wantErr: "fail_on", want: beforeFailOn},
		{flag: "--effort", wantErr: "effort", want: beforeEffort},
		{flag: "--timeout", wantErr: "invalid timeout", want: beforeTimeout},
	}

	for _, tt := range tests {
		t.Run(tt.flag, func(t *testing.T) {
			t.Parallel()

			args := append(slices.Clone(valid), tt.flag, "nuclear")
			got, _, err := runConfigCmdWithEditor(t, "", args...)
			require.ErrorContains(t, err, tt.wantErr)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReadConfigData_InvalidEffort(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("effort = 'ludicrous'\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "ludicrous")
}

func TestReadConfigData_InvalidMinSeverity(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("min_severity = 'nuclear'\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "nuclear")
}

func TestReadConfigData_InvalidFailOn(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("fail_on = 'nuclear'\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "fail_on")
	assert.Contains(t, err.Error(), "nuclear")
}

func TestReadConfigData_InvalidHouseRulesFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("house_rules_files = ['AGENTS.md', '../secrets.md']\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "house_rules_files")
	assert.Contains(t, err.Error(), "../secrets.md")
}

func TestReadConfigData_BlankPreferredReviewer(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("preferred_reviewers = ['Yoda', '']\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "preferred_reviewers entry 2")
}

// A syntax error says which file and line to fix.
func TestReadConfigData_ErrorNamesFileAndLine(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("editor = 'nano'\nnot = = toml\n"), 0o644))

	_, err := readConfigData(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), path+":2:7:")
	assert.Contains(t, err.Error(), "unexpected character")
}
