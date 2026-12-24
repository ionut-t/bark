package config

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// repoFileName is a repository's own config, in its .bark directory
const repoFileName = "config.toml"

// RepoFile is where a repository's config lives, relative to its top
// level, as git names it.
const RepoFile = rootDir + "/" + repoFileName

// RepoFilePath returns where the config of the repository at root lives.
func RepoFilePath(root string) string {
	return filepath.Join(root, rootDir, repoFileName)
}

// RepoData is what a repository's config can set: the review settings a
// team shares. The editor and relative line numbers stay personal (the
// editor is run as a command, so a cloned repository must not choose it).
// A nil field isn't set, and the user's value applies.
type RepoData struct {
	LLMProvider     *string `toml:"provider"`
	LLMModel        *string `toml:"model"`
	MaxPromptTokens *uint32 `toml:"max_prompt_tokens"`
	// MaxDiffTokens and MaxDiffLines are the deprecated max_diff_tokens and
	// max_diff_lines settings.
	MaxDiffTokens      *uint32 `toml:"max_diff_tokens"`
	MaxDiffLines       *uint32 `toml:"max_diff_lines"`
	ContextEnrichment  *bool   `toml:"context_enrichment"`
	StructuredFindings *bool   `toml:"structured_findings"`
	CheckFindings      *bool   `toml:"check_findings"`
	MinSeverity        *string `toml:"min_severity"`
	FailOn             *string `toml:"fail_on"`
	HouseRules         *bool   `toml:"house_rules"`
	Effort             *string `toml:"effort"`
	LLMTimeout         *string `toml:"timeout"`
	// HouseRulesFiles is a pointer so an empty list, which means the
	// defaults, still beats a user's own list.
	HouseRulesFiles    *[]string `toml:"house_rules_files"`
	PreferredReviewers *[]string `toml:"preferred_reviewers"`
	// OldKeys lists the old key names the file uses, for Deprecations.
	OldKeys []string `toml:"-"`
}

// repoKeys are the keys RepoData accepts, for error messages.
var repoKeys = []string{
	LLMProviderKey, LLMModelKey, MaxDiffTokensKey, MaxPromptTokensKey, ContextEnrichmentKey,
	StructuredFindingsKey, CheckFindingsKey, MinSeverityKey, FailOnKey,
	HouseRulesKey, HouseRulesFilesKey, EffortKey, LLMTimeoutKey,
	PreferredReviewersKey,
}

// repoFile is what a repository's config file may hold: the settings, and
// the old names of renamed ones. It's a named type because decoding errors
// print the type.
type repoFile struct {
	RepoData
	oldKeys
}

// ParseRepo reads a repository's config from content, the contents of the
// file at path (used in errors). Unknown keys are an error, so a misspelt
// or personal setting doesn't silently do nothing. The old names of renamed
// keys still work.
func ParseRepo(path string, content []byte) (RepoData, error) {
	var file repoFile
	dec := toml.NewDecoder(bytes.NewReader(content)).DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		if strictErr, ok := errors.AsType[*toml.StrictMissingError](err); ok {
			var keys []string
			for _, e := range strictErr.Errors {
				keys = append(keys, strings.Join(e.Key(), "."))
			}
			return RepoData{}, fmt.Errorf("%s: unknown key(s) %s; a repository's config can set %s",
				path, strings.Join(keys, ", "), strings.Join(repoKeys, ", "))
		}
		if decodeErr, ok := errors.AsType[*toml.DecodeError](err); ok {
			row, col := decodeErr.Position()
			return RepoData{}, fmt.Errorf("%s:%d:%d: %w", path, row, col, err)
		}
		return RepoData{}, fmt.Errorf("%s: %w", path, err)
	}

	repo := file.RepoData
	repo.OldKeys = file.fill(&repo.LLMProvider, &repo.LLMModel, &repo.LLMTimeout)

	if repo.LLMProvider != nil && !isValidProvider(*repo.LLMProvider) {
		return RepoData{}, fmt.Errorf("%s: invalid %s %q (supported: %s)",
			path, LLMProviderKey, *repo.LLMProvider, strings.Join(supportedProviders, ", "))
	}
	if repo.MinSeverity != nil {
		severity, err := NormaliseMinSeverity(*repo.MinSeverity)
		if err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
		repo.MinSeverity = &severity
	}
	if repo.FailOn != nil {
		severity, err := NormaliseFailOn(*repo.FailOn)
		if err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
		repo.FailOn = &severity
	}
	if repo.Effort != nil {
		effort, err := NormaliseEffort(*repo.Effort)
		if err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
		repo.Effort = &effort
	}
	if repo.LLMTimeout != nil {
		timeout, err := NormaliseLLMTimeout(*repo.LLMTimeout)
		if err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
		repo.LLMTimeout = &timeout
	}
	if repo.HouseRulesFiles != nil {
		if err := ValidateHouseRulesFiles(*repo.HouseRulesFiles); err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
	}
	if repo.PreferredReviewers != nil {
		if err := ValidatePreferredReviewers(*repo.PreferredReviewers); err != nil {
			return RepoData{}, fmt.Errorf("%s: %w", path, err)
		}
	}

	return repo, nil
}

// severities are the values min_severity and fail_on accept, most severe
// first.
var severities = []string{"critical", "high", "medium", "low"}

// Severities returns the values min_severity and fail_on accept, most
// severe first.
func Severities() []string {
	return slices.Clone(severities)
}

// NormaliseMinSeverity lowercases s and checks it's a known severity or "".
// Use it on a min_severity value from a file.
func NormaliseMinSeverity(s string) (string, error) {
	return normaliseSeverity(MinSeverityKey, s)
}

// NormaliseFailOn is NormaliseMinSeverity for a fail_on value.
func NormaliseFailOn(s string) (string, error) {
	return normaliseSeverity(FailOnKey, s)
}

// NormaliseApproveBelow is NormaliseMinSeverity for an approve_below value.
func NormaliseApproveBelow(s string) (string, error) {
	return normaliseSeverity("approve_below", s)
}

// normaliseSeverity lowercases s and checks it's a known severity or "";
// errors name key.
func normaliseSeverity(key, s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s != "" && !slices.Contains(severities, s) {
		return "", fmt.Errorf("invalid %s %q (supported: %s)", key, s, strings.Join(severities, ", "))
	}
	return s, nil
}

// efforts are the values effort accepts, least thinking first.
var efforts = []string{"low", "medium", "high"}

// Efforts returns the values effort accepts, least thinking first.
func Efforts() []string {
	return slices.Clone(efforts)
}

// NormaliseEffort lowercases s and checks it's a known effort or "".
func NormaliseEffort(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s != "" && !slices.Contains(efforts, s) {
		return "", fmt.Errorf("invalid %s %q (supported: %s)", EffortKey, s, strings.Join(efforts, ", "))
	}
	return s, nil
}

// NormaliseLLMTimeout trims s and checks it's "" or a positive Go duration
// ("10m", "90s", "1h30m"). A bare number is an error, since its unit would
// be a guess.
func NormaliseLLMTimeout(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return "", fmt.Errorf("invalid %s %q: want a duration such as 10m or 90s", LLMTimeoutKey, s)
	}
	if d <= 0 {
		return "", fmt.Errorf("invalid %s %q: must be more than 0", LLMTimeoutKey, s)
	}
	return s, nil
}

func (c *config) RepoLLMWarning() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	var theirs, yours []string
	describe := func(key string, repo, override *string, saved string) {
		if repo == nil || override != nil || *repo == saved {
			return
		}
		theirs = append(theirs, fmt.Sprintf("%s = %q", key, *repo))
		if saved == "" {
			yours = append(yours, key+" auto-detected")
		} else {
			yours = append(yours, fmt.Sprintf("%s = %q", key, saved))
		}
	}
	describe(LLMProviderKey, c.repo.LLMProvider, c.overrides.llmProvider, c.data.LLMProvider)
	describe(LLMModelKey, c.repo.LLMModel, c.overrides.llmModel, c.data.LLMModel)

	if len(theirs) == 0 {
		return ""
	}
	return fmt.Sprintf("%s sets %s, so this run uses it instead of your config (%s) and your credentials for it; pass --provider/--model to choose",
		c.repoPath, strings.Join(theirs, " and "), strings.Join(yours, ", "))
}
