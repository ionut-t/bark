package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ionut-t/bark/v2/internal/houserules"
	"github.com/ionut-t/bark/v2/internal/paths"
	"github.com/ionut-t/bark/v2/internal/templates"
	"github.com/pelletier/go-toml/v2"
)

const (
	EditorKey             = "editor"
	LLMProviderKey        = "provider"
	LLMModelKey           = "model"
	MaxDiffTokensKey      = "max_diff_tokens"
	MaxPromptTokensKey    = "max_prompt_tokens"
	MaxDiffLinesKey       = "max_diff_lines"
	RelativeNumberKey     = "relative_number"
	ContextEnrichmentKey  = "context_enrichment"
	StructuredFindingsKey = "structured_findings"
	CheckFindingsKey      = "check_findings"
	MinSeverityKey        = "min_severity"
	FailOnKey             = "fail_on"
	HouseRulesKey         = "house_rules"
	HouseRulesFilesKey    = "house_rules_files"
	EffortKey             = "effort"
	LLMTimeoutKey         = "timeout"
	PreferredReviewersKey = "preferred_reviewers"

	// The names provider, model and timeout had before they matched their
	// flags. Config files may still use them; Bark never writes them.
	OldLLMProviderKey = "llm_provider"
	OldLLMModelKey    = "llm_model"
	OldLLMTimeoutKey  = "llm_timeout"

	// rootDir is a repository's Bark directory.
	rootDir                    = ".bark"
	configFileName             = "config.toml"
	commitInstructionsFileName = "commit.md"
	prInstructionsFileName     = "pull_request_description.md"

	DEFAULT_MAX_DIFF_TOKENS = 0
	DEFAULT_MAX_DIFF_LINES  = 0
	// DEFAULT_MAX_PROMPT_TOKENS sets no limit.
	DEFAULT_MAX_PROMPT_TOKENS = 0

	// LLMModelHint says how to set a model. Bark has no default model: none
	// works with every provider, and a pinned name goes stale as providers
	// retire models.
	LLMModelHint = "choose one with `bark config --model <name>`, the --model flag, or model in .bark/config.toml"
)

// ErrLLMModelNotSet means no model is set at any level.
var ErrLLMModelNotSet = errors.New("no model set")

type Config interface {
	// Path is the config file the setters write to.
	Path() string
	SetEditor(editor string) error
	GetEditor() string
	SetLLMProvider(provider string) error
	GetLLMProvider() (string, error)
	SetLLMModel(model string) error
	GetLLMModel() (string, error)
	OverrideModel(model string)
	OverrideProvider(provider string) error
	// LLMProviderChoice returns the provider this run is configured with
	// ("" if none) and whether it is pinned: set at the same layer as the
	// model or a higher one (run override > repository > user config). An
	// unpinned provider was chosen for a different model, so the factory may
	// infer the provider from the model instead.
	LLMProviderChoice() (provider string, pinned bool)
	// The max prompt tokens methods serve max_prompt_tokens, the limit on
	// all a review or PR description sends: the system prompt, the context
	// and the diff.
	OverrideMaxPromptTokens(tokens uint32)
	SetMaxPromptTokens(tokens uint32) error
	GetMaxPromptTokens() uint32
	// The max diff tokens and max diff lines methods serve the deprecated
	// max_diff_tokens and max_diff_lines settings, kept working until
	// they're removed; use max prompt tokens.
	OverrideMaxDiffTokens(tokens uint32)
	SetMaxDiffTokens(tokens uint32) error
	GetMaxDiffTokens() uint32
	OverrideMaxDiffLines(lines uint32)
	SetMaxDiffLines(lines uint32) error
	GetMaxDiffLines() uint32
	// Deprecations lists the deprecated settings this run's config files
	// use, as warnings to show the user.
	Deprecations() []string
	GetCommitInstructions() string
	GetPRInstructions() string
	SetRelativeNumber(relative bool) error
	GetRelativeNumber() bool
	SetContextEnrichment(enrich bool) error
	GetContextEnrichment() bool
	OverrideContextEnrichment(enrich bool)
	SetStructuredFindings(structured bool) error
	GetStructuredFindings() bool
	OverrideStructuredFindings(structured bool)
	SetCheckFindings(check bool) error
	GetCheckFindings() bool
	OverrideCheckFindings(check bool)
	// SetMinSeverity saves the lowest severity a structured review shows;
	// "" shows every finding.
	SetMinSeverity(severity string) error
	GetMinSeverity() string
	OverrideMinSeverity(severity string) error
	// SetFailOn saves the severity at or above which a plain structured
	// review fails (exits non-zero) when the check keeps such a finding;
	// "" never fails.
	SetFailOn(severity string) error
	GetFailOn() string
	// FailOnOverride is the fail_on this run's flag set, empty included,
	// and whether it set one.
	FailOnOverride() (string, bool)
	// GetFailOnWithRepo is GetFailOn with repo in place of the
	// repository's config this run applied.
	GetFailOnWithRepo(repo RepoData) string
	OverrideFailOn(severity string) error
	// SetHouseRules saves whether reviews read the repository's house
	// rules (AGENTS.md, CLAUDE.md or the files GetHouseRulesFiles lists).
	SetHouseRules(enabled bool) error
	GetHouseRules() bool
	OverrideHouseRules(enabled bool)
	// SetEffort saves how hard the model thinks: low, medium or high;
	// "" leaves it to the provider's default.
	SetEffort(effort string) error
	GetEffort() string
	OverrideEffort(effort string) error
	// SetLLMTimeout saves how long one model call may take, as a Go
	// duration such as "10m" or "90s"; "" keeps each command's default.
	SetLLMTimeout(timeout string) error
	// GetLLMTimeout returns how long one model call may take: the
	// configured timeout, or def when none is set.
	GetLLMTimeout(def time.Duration) time.Duration
	OverrideLLMTimeout(timeout string) error
	// GetHouseRulesFiles returns the house rules files to read, highest
	// priority first; empty means the defaults.
	GetHouseRulesFiles() []string
	// ApplyRepo layers a repository's config (read from path) over the
	// saved values for this run. Run overrides still win, and setters
	// never save the repository's values.
	ApplyRepo(path string, repo RepoData)
	// RepoLLMWarning says which provider and model this run takes from the
	// repository's config instead of the user's own; "" if none.
	RepoLLMWarning() string
	// GetPreferredReviewers returns the reviewers a review picks one from
	// at random when neither --as nor .bark/reviewer.md names one; empty
	// if none.
	GetPreferredReviewers() []string
}

// Data is the contents of the config file. The toml tags name the keys both
// when saving and when loading.
type Data struct {
	Editor          string `toml:"editor" comment:"The editor will be used to edit the config file and LLM instructions"`
	LLMProvider     string `toml:"provider" comment:"It can be set to Gemini, VertexAI, OpenAI, Anthropic, OpenRouter or Ollama. If not set, Bark infers it from the model name (claude-*, gpt-*, gemini-*, vendor/model, ...), then from the credentials it finds. A --model or repository model naming another provider's model switches to that provider unless the provider is set at the same level."`
	LLMModel        string `toml:"model" comment:"The LLM model to call (required)"`
	MaxPromptTokens uint32 `toml:"max_prompt_tokens" comment:"Maximum number of tokens a review (its first call) or a PR description sends: system prompt, related code and diff, estimated at 2.5 characters a token. The diff and the related code are cut to fit; the check of the findings isn't covered (0 disables the limit)"`
	// MaxDiffTokens and MaxDiffLines are the deprecated max_diff_tokens and
	// max_diff_lines settings, superseded by MaxPromptTokens. omitempty
	// keeps them out of new files.
	MaxDiffTokens      uint32   `toml:"max_diff_tokens,omitempty" comment:"Deprecated: use max_prompt_tokens, with a higher number. Maximum number of diff tokens to include in the prompt, estimated at 2.5 characters a token (0 disables the limit)"`
	MaxDiffLines       uint32   `toml:"max_diff_lines,omitempty" comment:"Deprecated: use max_prompt_tokens, with a higher number. Maximum number of diff lines to include in the prompt (0 disables the limit)"`
	RelativeNumber     bool     `toml:"relative_number" comment:"Whether to use relative line numbers in the editor (default: false)"`
	ContextEnrichment  bool     `toml:"context_enrichment" comment:"Whether to include enclosing declarations (functions, structs, classes) and related code (definitions the change uses, callers of changed functions) as context for review (default: true)"`
	StructuredFindings bool     `toml:"structured_findings" comment:"Whether reviews ask the model for structured findings (file, line, severity, ...) instead of free text (default: false)"`
	CheckFindings      bool     `toml:"check_findings" comment:"Whether structured reviews make a second model call that checks each finding against the code and sets aside the ones that don't hold up (default: true)"`
	MinSeverity        string   `toml:"min_severity" comment:"The lowest severity a structured review shows: critical, high, medium or low (default: empty, every finding)"`
	FailOn             string   `toml:"fail_on" comment:"Make a plain review exit with status 3 when it keeps a finding of this severity or higher: critical, high, medium or low. Turns on structured findings in plain mode; the TUI ignores it (default: empty, never fails)"`
	HouseRules         bool     `toml:"house_rules" comment:"Whether reviews check the change against the repository's house rules (default: true)"`
	HouseRulesFiles    []string `toml:"house_rules_files" comment:"The house rules files, most important first. A name (AGENTS.md) is also looked for in the folders above changed files; a path (docs/STYLE.md) is read from that place only. Empty means AGENTS.md and CLAUDE.md"`
	Effort             string   `toml:"effort" comment:"How hard the model thinks before answering: low, medium or high. Mapped to Gemini's thinking level (or budget on Gemini 2.5), OpenAI's and OpenRouter's reasoning effort and Anthropic's effort with adaptive thinking; Ollama ignores it. Lower is faster and cheaper (default: empty, the model's own default)"`
	LLMTimeout         string   `toml:"timeout" comment:"How long one model call (a review, the check of its findings, a commit message or a PR description) may take before Bark gives up, as a duration such as 10m or 90s. Raise it for slow models or large diffs (default: empty, 10m for reviews and checks and 3m for commit messages and PR descriptions)"`
	PreferredReviewers []string `toml:"preferred_reviewers" comment:"Reviewer names a review picks one from at random when neither --as nor .bark/reviewer.md names one (default: empty)"`
	// OldKeys lists the old key names the file had when it was loaded, for
	// Deprecations.
	OldKeys []string `toml:"-"`
}

// DecodeData reads a user's config file from content. Settings missing from
// it keep their default values.
func DecodeData(content []byte) (Data, error) {
	data := DefaultData()
	if err := toml.Unmarshal(content, &data); err != nil {
		return Data{}, err
	}

	var names renamedKeys
	if err := toml.Unmarshal(content, &names); err != nil {
		return Data{}, err
	}

	data.OldKeys = names.fill(&names.Provider, &names.Model, &names.Timeout)
	data.LLMProvider = valueOr(names.Provider, data.LLMProvider)
	data.LLMModel = valueOr(names.Model, data.LLMModel)
	data.LLMTimeout = valueOr(names.Timeout, data.LLMTimeout)

	return data, nil
}

// renamedKeys reads the renamed settings under both names. Pointers tell a
// new name set to "" from one that isn't there. It's a named type because
// decoding errors print the type.
type renamedKeys struct {
	Provider *string `toml:"provider"`
	Model    *string `toml:"model"`
	Timeout  *string `toml:"timeout"`
	oldKeys
}

// oldKeys reads the settings a config file sets under their old names. It's
// embedded in the struct a file is decoded into.
type oldKeys struct {
	OldProvider *string `toml:"llm_provider"`
	OldModel    *string `toml:"llm_model"`
	OldTimeout  *string `toml:"llm_timeout"`
}

// fill sets each value that is nil, so not set under its new name, to the
// one under its old name. It returns the old names the file uses, including
// those a new name beats.
func (o oldKeys) fill(provider, model, timeout **string) []string {
	var used []string

	for _, key := range []struct {
		name  string
		old   *string
		value **string
	}{
		{OldLLMProviderKey, o.OldProvider, provider},
		{OldLLMModelKey, o.OldModel, model},
		{OldLLMTimeoutKey, o.OldTimeout, timeout},
	} {
		if key.old == nil {
			continue
		}

		used = append(used, key.name)
		if *key.value == nil {
			*key.value = key.old
		}
	}

	return used
}

// config is safe for concurrent use: the TUI saves relative_number from a tea.Cmd
// goroutine while Update reads it.
type config struct {
	path string

	// mu guards data and overrides. Setters hold it while writing the file,
	// so saves can't interleave and the file matches data.
	mu sync.Mutex
	// data is what the setters save; the overrides below are never saved.
	data      Data
	overrides overrides
	// repo holds the values a repository's config sets, read from
	// repoPath. They beat data and lose to overrides.
	repo     RepoData
	repoPath string
}

// overrides hold the values set for the current run only. A nil field means
// the saved value is used.
type overrides struct {
	llmProvider       *string
	llmModel          *string
	maxDiffTokens     *uint32
	maxPromptTokens   *uint32
	maxDiffLines      *uint32
	contextEnrichment *bool
	structured        *bool
	checkFindings     *bool
	minSeverity       *string
	failOn            *string
	houseRules        *bool
	effort            *string
	llmTimeout        *string
}

// valueOr returns the override if set, otherwise the saved value.
func valueOr[T any](override *T, saved T) T {
	if override != nil {
		return *override
	}

	return saved
}

// New returns a Config holding data. The setters save every value to path;
// the Override methods change values for the current run only and are never
// saved. Setting an overridden value replaces the override. An empty
// editor falls back to $EDITOR, then the platform default.
func New(path string, data Data) Config {
	if data.Editor == "" {
		data.Editor = DefaultEditor()
	}

	return &config{path: path, data: data}
}

// DefaultData is what a new config file contains.
func DefaultData() Data {
	return Data{
		Editor:            DefaultEditor(),
		MaxDiffTokens:     DEFAULT_MAX_DIFF_TOKENS,
		MaxPromptTokens:   DEFAULT_MAX_PROMPT_TOKENS,
		MaxDiffLines:      DEFAULT_MAX_DIFF_LINES,
		ContextEnrichment: true,
		CheckFindings:     true,
		HouseRules:        true,
	}
}

func (c *config) Path() string {
	return c.path
}

func (c *config) SetEditor(editor string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if editor == c.data.Editor {
		return nil
	}

	c.data.Editor = editor

	return writeConfig(c.path, c.data)
}

func (c *config) GetEditor() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.data.Editor
}

func (c *config) SetLLMProvider(provider string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.llmProvider = nil

	if provider == c.data.LLMProvider {
		return nil
	}

	c.data.LLMProvider = provider

	return writeConfig(c.path, c.data)
}

func (c *config) GetLLMProvider() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	provider := valueOr(c.overrides.llmProvider, valueOr(c.repo.LLMProvider, c.data.LLMProvider))

	if provider == "" {
		return "", fmt.Errorf("%s not set in config", LLMProviderKey)
	}

	return provider, nil
}

func (c *config) LLMProviderChoice() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	provider := valueOr(c.overrides.llmProvider, valueOr(c.repo.LLMProvider, c.data.LLMProvider))
	if provider == "" {
		return "", false
	}

	providerLayer := layerOf(c.overrides.llmProvider, c.repo.LLMProvider)
	modelLayer := layerOf(c.overrides.llmModel, c.repo.LLMModel)

	return provider, providerLayer >= modelLayer
}

// layerOf ranks where a value comes from: 2 for a run override, 1 for the
// repository's config, 0 for the user's config.
func layerOf(override, repo *string) int {
	switch {
	case override != nil:
		return 2
	case repo != nil:
		return 1
	default:
		return 0
	}
}

func (c *config) OverrideModel(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if model != "" {
		c.overrides.llmModel = &model
	}
}

func (c *config) OverrideProvider(provider string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if provider == "" {
		return nil
	}

	if !isValidProvider(provider) {
		return fmt.Errorf("invalid provider: %s (supported: %s)", provider, strings.Join(supportedProviders, ", "))
	}

	c.overrides.llmProvider = &provider
	return nil
}

func (c *config) OverrideMaxDiffTokens(tokens uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxDiffTokens = &tokens
}

func (c *config) SetMaxDiffTokens(tokens uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxDiffTokens = nil

	if tokens == c.data.MaxDiffTokens {
		return nil
	}

	c.data.MaxDiffTokens = tokens

	return writeConfig(c.path, c.data)
}

func (c *config) GetMaxDiffTokens() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.maxDiffTokens, valueOr(c.repo.MaxDiffTokens, c.data.MaxDiffTokens))
}

func (c *config) OverrideMaxPromptTokens(tokens uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxPromptTokens = &tokens
}

func (c *config) SetMaxPromptTokens(tokens uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxPromptTokens = nil

	if tokens == c.data.MaxPromptTokens {
		return nil
	}

	c.data.MaxPromptTokens = tokens

	return writeConfig(c.path, c.data)
}

func (c *config) GetMaxPromptTokens() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.maxPromptTokens, valueOr(c.repo.MaxPromptTokens, c.data.MaxPromptTokens))
}

func (c *config) Deprecations() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	const (
		advice  = "it's deprecated: use " + MaxPromptTokensKey + ", with a higher number, since it also counts the system prompt and context (a token is about 2.5 characters)"
		command = ", e.g. bark config --%s 0 --max-prompt-tokens <n>"
	)

	var warnings []string

	newNames := map[string]string{
		OldLLMProviderKey: LLMProviderKey,
		OldLLMModelKey:    LLMModelKey,
		OldLLMTimeoutKey:  LLMTimeoutKey,
	}
	const renamed = "%s sets %s, which is now called %s: rename it (%[3]s wins if the file sets both)"

	for _, key := range c.data.OldKeys {
		warnings = append(warnings, fmt.Sprintf(renamed+"; changing any setting with bark config does it for you",
			c.path, key, newNames[key]))
	}
	for _, key := range c.repo.OldKeys {
		warnings = append(warnings, fmt.Sprintf(renamed, c.repoPath, key, newNames[key]))
	}

	// In the user's file, 0 is the old default, saved without being chosen.
	if c.data.MaxDiffTokens != 0 {
		warnings = append(warnings, fmt.Sprintf("%s sets %s = %d; %s"+command,
			c.path, MaxDiffTokensKey, c.data.MaxDiffTokens, advice, "max-diff-tokens"))
	}
	if c.data.MaxDiffLines != 0 {
		warnings = append(warnings, fmt.Sprintf("%s sets %s = %d; %s"+command,
			c.path, MaxDiffLinesKey, c.data.MaxDiffLines, advice, "max-diff-lines"))
	}

	// A repo sets 0 to lift the limit in a user's own config. Nothing
	// replaces that: max_prompt_tokens = 0 would lift the user's
	// max_prompt_tokens and leave the old limit on.
	repoAdvice := func(key string, value uint32) string {
		if value == 0 {
			return "it's deprecated and only lifts the " + key + " in a user's own config: remove it once no user sets one"
		}
		return advice
	}

	if c.repo.MaxDiffTokens != nil {
		warnings = append(warnings, fmt.Sprintf("%s sets %s = %d; %s",
			c.repoPath, MaxDiffTokensKey, *c.repo.MaxDiffTokens, repoAdvice(MaxDiffTokensKey, *c.repo.MaxDiffTokens)))
	}
	if c.repo.MaxDiffLines != nil {
		warnings = append(warnings, fmt.Sprintf("%s sets %s = %d; %s",
			c.repoPath, MaxDiffLinesKey, *c.repo.MaxDiffLines, repoAdvice(MaxDiffLinesKey, *c.repo.MaxDiffLines)))
	}

	return warnings
}

func (c *config) OverrideMaxDiffLines(lines uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxDiffLines = &lines
}

func (c *config) SetLLMModel(model string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.llmModel = nil

	if model == c.data.LLMModel {
		return nil
	}

	c.data.LLMModel = model

	return writeConfig(c.path, c.data)
}

func (c *config) GetLLMModel() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	model := valueOr(c.overrides.llmModel, valueOr(c.repo.LLMModel, c.data.LLMModel))

	if model == "" {
		return "", fmt.Errorf("%w: %s", ErrLLMModelNotSet, LLMModelHint)
	}

	return model, nil
}

func (c *config) SetMaxDiffLines(lines uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.maxDiffLines = nil

	if lines == c.data.MaxDiffLines {
		return nil
	}

	c.data.MaxDiffLines = lines

	return writeConfig(c.path, c.data)
}

func (c *config) GetMaxDiffLines() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.maxDiffLines, valueOr(c.repo.MaxDiffLines, c.data.MaxDiffLines))
}

func (c *config) GetCommitInstructions() string {
	return getInstructions(commitInstructionsFileName, templates.GetDefaultCommitInstructions())
}

func (c *config) GetPRInstructions() string {
	return getInstructions(prInstructionsFileName, templates.GetDefaultPRInstructions())
}

func (c *config) SetRelativeNumber(relative bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if relative == c.data.RelativeNumber {
		return nil
	}

	c.data.RelativeNumber = relative

	return writeConfig(c.path, c.data)
}

func (c *config) GetRelativeNumber() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.data.RelativeNumber
}

func (c *config) SetContextEnrichment(enrich bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.contextEnrichment = nil

	if enrich == c.data.ContextEnrichment {
		return nil
	}

	c.data.ContextEnrichment = enrich

	return writeConfig(c.path, c.data)
}

func (c *config) GetContextEnrichment() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.contextEnrichment, valueOr(c.repo.ContextEnrichment, c.data.ContextEnrichment))
}

func (c *config) OverrideContextEnrichment(enrich bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.contextEnrichment = &enrich
}

func (c *config) SetStructuredFindings(structured bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.structured = nil

	if structured == c.data.StructuredFindings {
		return nil
	}

	c.data.StructuredFindings = structured

	return writeConfig(c.path, c.data)
}

func (c *config) GetStructuredFindings() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.structured, valueOr(c.repo.StructuredFindings, c.data.StructuredFindings))
}

func (c *config) OverrideStructuredFindings(structured bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.structured = &structured
}

func (c *config) SetCheckFindings(check bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.checkFindings = nil

	if check == c.data.CheckFindings {
		return nil
	}

	c.data.CheckFindings = check

	return writeConfig(c.path, c.data)
}

func (c *config) GetCheckFindings() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.checkFindings, valueOr(c.repo.CheckFindings, c.data.CheckFindings))
}

func (c *config) SetMinSeverity(severity string) error {
	severity, err := NormaliseMinSeverity(severity)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.minSeverity = nil

	if severity == c.data.MinSeverity {
		return nil
	}

	c.data.MinSeverity = severity

	return writeConfig(c.path, c.data)
}

func (c *config) GetMinSeverity() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.minSeverity, valueOr(c.repo.MinSeverity, c.data.MinSeverity))
}

func (c *config) OverrideMinSeverity(severity string) error {
	severity, err := NormaliseMinSeverity(severity)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.minSeverity = &severity
	return nil
}

func (c *config) SetEffort(effort string) error {
	effort, err := NormaliseEffort(effort)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.effort = nil

	if effort == c.data.Effort {
		return nil
	}

	c.data.Effort = effort

	return writeConfig(c.path, c.data)
}

func (c *config) GetEffort() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.effort, valueOr(c.repo.Effort, c.data.Effort))
}

func (c *config) OverrideEffort(effort string) error {
	effort, err := NormaliseEffort(effort)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.effort = &effort
	return nil
}

func (c *config) SetLLMTimeout(timeout string) error {
	timeout, err := NormaliseLLMTimeout(timeout)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.llmTimeout = nil

	if timeout == c.data.LLMTimeout {
		return nil
	}

	c.data.LLMTimeout = timeout

	return writeConfig(c.path, c.data)
}

// How long one model call may take when timeout isn't set.
const (
	// DefaultLLMTimeout is for a review and its check. A claude-sonnet-5-5
	// review of a large PR took over 5 minutes.
	DefaultLLMTimeout = 10 * time.Minute
	// DefaultTextTimeout is for a commit message or PR description.
	DefaultTextTimeout = 3 * time.Minute
)

func (c *config) GetLLMTimeout(def time.Duration) time.Duration {
	c.mu.Lock()
	timeout := valueOr(c.overrides.llmTimeout, valueOr(c.repo.LLMTimeout, c.data.LLMTimeout))
	c.mu.Unlock()

	// Every value was checked by NormaliseLLMTimeout on the way in.
	d, err := time.ParseDuration(timeout)
	if timeout == "" || err != nil {
		return def
	}
	return d
}

func (c *config) OverrideLLMTimeout(timeout string) error {
	timeout, err := NormaliseLLMTimeout(timeout)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.llmTimeout = &timeout
	return nil
}

func (c *config) SetFailOn(severity string) error {
	severity, err := NormaliseFailOn(severity)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.failOn = nil

	if severity == c.data.FailOn {
		return nil
	}

	c.data.FailOn = severity

	return writeConfig(c.path, c.data)
}

func (c *config) GetFailOn() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.failOn, valueOr(c.repo.FailOn, c.data.FailOn))
}

func (c *config) FailOnOverride() (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.overrides.failOn == nil {
		return "", false
	}
	return *c.overrides.failOn, true
}

func (c *config) GetFailOnWithRepo(repo RepoData) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.failOn, valueOr(repo.FailOn, c.data.FailOn))
}

func (c *config) OverrideFailOn(severity string) error {
	severity, err := NormaliseFailOn(severity)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.failOn = &severity
	return nil
}

func (c *config) SetHouseRules(enabled bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.houseRules = nil

	if enabled == c.data.HouseRules {
		return nil
	}

	c.data.HouseRules = enabled

	return writeConfig(c.path, c.data)
}

func (c *config) GetHouseRules() bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return valueOr(c.overrides.houseRules, valueOr(c.repo.HouseRules, c.data.HouseRules))
}

func (c *config) OverrideHouseRules(enabled bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.houseRules = &enabled
}

func (c *config) GetHouseRulesFiles() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(valueOr(c.repo.HouseRulesFiles, c.data.HouseRulesFiles))
}

// ValidateHouseRulesFiles checks each house_rules_files entry is a file
// path inside the repository.
func ValidateHouseRulesFiles(files []string) error {
	for _, f := range files {
		if err := houserules.ValidateFile(f); err != nil {
			return fmt.Errorf("invalid %s entry: %w", HouseRulesFilesKey, err)
		}
	}
	return nil
}

func (c *config) GetPreferredReviewers() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(valueOr(c.repo.PreferredReviewers, c.data.PreferredReviewers))
}

// ValidatePreferredReviewers checks no preferred_reviewers entry is blank.
// Whether a name matches a reviewer is only known once reviewers load.
func ValidatePreferredReviewers(names []string) error {
	for i, name := range names {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("invalid %s entry %d: empty reviewer name", PreferredReviewersKey, i+1)
		}
	}

	return nil
}

func (c *config) ApplyRepo(path string, repo RepoData) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.repo = repo
	c.repoPath = path
}

func (c *config) OverrideCheckFindings(check bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.overrides.checkFindings = &check
}

func writeConfig(path string, data Data) error {
	out, err := toml.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	return os.WriteFile(path, out, 0o644)
}

// DefaultEditor is the editor used when the config doesn't set one: $EDITOR,
// then notepad on Windows or vim elsewhere.
func DefaultEditor() string {
	if editor := os.Getenv("EDITOR"); editor != "" {
		return editor
	}

	if os.Getenv("WINDIR") != "" {
		return "notepad"
	}

	return "vim"
}

// DefaultFilePath returns the config file path (see paths.Paths.ConfigFile),
// creating its directory if needed.
func DefaultFilePath() (string, error) {
	p, err := Paths()
	if err != nil {
		return "", err
	}

	return p.ConfigFile(), nil
}

// EnsureFile writes DefaultData to path if no file exists there, and reports
// whether it did. An existing file is left untouched.
func EnsureFile(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, err
	}

	if err := writeConfig(path, DefaultData()); err != nil {
		return false, err
	}

	return true, nil
}

func InitialiseCommitInstructions() error {
	commitPath := GetCommitFilePath()
	prPath := GetPRFilePath()
	if commitPath == "" || prPath == "" {
		return nil
	}

	if _, err := os.Stat(commitPath); os.IsNotExist(err) {
		if err := os.WriteFile(commitPath, []byte(templates.GetDefaultCommitInstructions()), 0o644); err != nil {
			return fmt.Errorf("failed to write commit instructions: %w", err)
		}
	}

	if _, err := os.Stat(prPath); os.IsNotExist(err) {
		if err := os.WriteFile(prPath, []byte(templates.GetDefaultPRInstructions()), 0o644); err != nil {
			return fmt.Errorf("failed to write PR instructions: %w", err)
		}
	}

	return nil
}

// Paths returns Bark's user directories (see package paths), creating the
// config directory if needed. The cache and state directories are created
// when something is written to them.
func Paths() (paths.Paths, error) {
	p, err := paths.Resolve()
	if err != nil {
		return paths.Paths{}, fmt.Errorf("error getting Bark's directories: %w", err)
	}

	if err := os.MkdirAll(p.Config, 0o755); err != nil {
		return paths.Paths{}, fmt.Errorf("error creating Bark's config directory: %w", err)
	}

	return p, nil
}

func GetCommitFilePath() string {
	return configDirFile(commitInstructionsFileName)
}

func GetPRFilePath() string {
	return configDirFile(prInstructionsFileName)
}

// configDirFile returns the path of name in the config directory, or ""
// if it can't be found.
func configDirFile(name string) string {
	p, err := paths.Resolve()
	if err != nil {
		return ""
	}

	return filepath.Join(p.Config, name)
}

func getInstructions(fileName, defaultContent string) string {
	path := configDirFile(fileName)
	if path == "" {
		return defaultContent
	}

	content, err := os.ReadFile(path)
	if err != nil || len(content) == 0 {
		return defaultContent
	}

	return string(content)
}

func isValidProvider(provider string) bool {
	return slices.Contains(supportedProviders, provider)
}

// supportedProviders lists every LLM provider Bark accepts, in the order
// shown to users.
var supportedProviders = []string{"gemini", "vertexai", "openai", "anthropic", "openrouter", "ollama"}

// SupportedProviders returns the LLM providers Bark accepts.
func SupportedProviders() []string {
	return slices.Clone(supportedProviders)
}
