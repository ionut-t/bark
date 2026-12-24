package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/instructions"
	"github.com/ionut-t/bark/v2/internal/paths"
	"github.com/ionut-t/bark/v2/internal/reviewers"
	"github.com/ionut-t/bark/v2/internal/utils"
	"github.com/pelletier/go-toml/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func configCmd(getCfg configFunc) *cobra.Command {
	var opts configOpts

	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage configuration",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.migrate {
				if err := migrateAlone(cmd.Flags()); err != nil {
					return err
				}

				return migrateDirs(paths.System(), time.Now(), cmd.OutOrStdout())
			}

			cfg := getCfg()
			applied, err := opts.apply(cfg, cmd.Flags())
			if err != nil {
				return err
			}

			if !applied {
				return utils.OpenEditor(cfg.GetEditor(), cfg.Path())
			}

			return nil
		},
	}

	opts.bindFlags(cmd.Flags())

	return cmd
}

type configOpts struct {
	editor            string
	provider          string
	model             string
	maxDiffTokens     uint32
	maxPromptTokens   uint32
	maxDiffLines      uint32
	contextEnrichment bool
	structured        bool
	checkFindings     bool
	houseRules        bool
	minSeverity       string
	failOn            string
	effort            string
	timeout           string
	migrate           bool
}

type flagApplier struct {
	flags   *pflag.FlagSet
	applied bool
	err     error
}

func applyIf[T any](a *flagApplier, cond bool, val T, set func(T) error) {
	if a.err != nil || !cond {
		return
	}

	if a.err = set(val); a.err != nil {
		return
	}

	a.applied = true
}

func applyFlag[T any](a *flagApplier, val T, set func(T) error, names ...string) {
	applyIf(a, anyChanged(a.flags, names...), val, set)
}

func (o *configOpts) apply(cfg config.Config, flags *pflag.FlagSet) (bool, error) {
	applier := flagApplier{flags: flags}

	// An empty editor, provider or model counts as not passed.
	applyIf(&applier, o.editor != "", o.editor, cfg.SetEditor)
	applyIf(&applier, o.provider != "", o.provider, cfg.SetLLMProvider)
	applyIf(&applier, o.model != "", o.model, cfg.SetLLMModel)

	applyFlag(&applier, o.maxDiffTokens, cfg.SetMaxDiffTokens, "max-diff-tokens")
	applyFlag(&applier, o.maxPromptTokens, cfg.SetMaxPromptTokens, "max-prompt-tokens")
	applyFlag(&applier, o.maxDiffLines, cfg.SetMaxDiffLines, "max-diff-lines", config.MaxDiffLinesKey)
	applyFlag(&applier, o.contextEnrichment, cfg.SetContextEnrichment, "context-enrichment", config.ContextEnrichmentKey)
	applyFlag(&applier, o.structured, cfg.SetStructuredFindings, "structured-findings")
	applyFlag(&applier, o.checkFindings, cfg.SetCheckFindings, "check-findings")
	applyFlag(&applier, o.houseRules, cfg.SetHouseRules, "house-rules")
	applyFlag(&applier, o.minSeverity, cfg.SetMinSeverity, "min-severity")
	applyFlag(&applier, o.failOn, cfg.SetFailOn, "fail-on")
	applyFlag(&applier, o.effort, cfg.SetEffort, "effort")
	applyFlag(&applier, o.timeout, cfg.SetLLMTimeout, "timeout")

	return applier.applied, applier.err
}

func (o *configOpts) bindFlags(flags *pflag.FlagSet) {
	flags.StringVarP(&o.editor, "editor", "e", "", "Set the editor to use for editing config")
	flags.StringVarP(&o.provider, "provider", "p", "", "Set the LLM provider: "+strings.Join(config.SupportedProviders(), ", "))
	flags.StringVarP(&o.model, "model", "m", "", "Set the LLM model")

	flags.Uint32Var(&o.maxPromptTokens, "max-prompt-tokens", 0, fmt.Sprintf("Set the maximum number of tokens a review (its first call) or a PR description sends: system prompt, related code and diff, estimated at 2.5 characters a token; 0 disables the limit (default: %d)", config.DEFAULT_MAX_PROMPT_TOKENS))
	flags.Uint32Var(&o.maxDiffTokens, "max-diff-tokens", 0, fmt.Sprintf("Set the maximum number of diff tokens to include in the prompt, estimated at 2.5 characters a token; 0 disables the limit (default: %d)", config.DEFAULT_MAX_DIFF_TOKENS))
	flags.Uint32VarP(&o.maxDiffLines, "max-diff-lines", "d", 0, fmt.Sprintf("Set the maximum number of diff lines to include in the prompt (default: %d)", config.DEFAULT_MAX_DIFF_LINES))
	deprecateDiffLimits(flags)

	flags.BoolVar(&o.contextEnrichment, "context-enrichment", false, "Enable or disable enclosing-declaration context for reviews (default: false)")
	flags.BoolVar(&o.structured, "structured-findings", false, "Enable or disable structured findings for reviews (default: false)")
	flags.BoolVar(&o.houseRules, "house-rules", true, "Enable or disable reading the repository's house rules (house_rules_files) into reviews (default: true)")
	flags.BoolVar(&o.checkFindings, "check-findings", true, "Enable or disable the second model call that checks structured findings against the code (default: true)")
	flags.BoolVar(&o.migrate, migrateFlag, false, "Move Bark's files from ~/.bark to the XDG directories (~/.config/bark, ~/.cache/bark and ~/.local/state/bark by default)")

	flags.StringVar(&o.minSeverity, "min-severity", "", "Set the lowest severity structured reviews show: "+strings.Join(config.Severities(), ", ")+` ("" shows every finding)`)
	flags.StringVar(&o.failOn, "fail-on", "", "Set the severity at or above which a plain review exits with status 3: "+strings.Join(config.Severities(), ", ")+` ("" never fails)`)
	flags.StringVar(&o.timeout, "timeout", "", `Set how long one model call may take before Bark gives up, such as 10m or 90s ("" uses each command's default)`)
	flags.StringVar(&o.effort, "effort", "", "Set how hard the model thinks before answering: "+strings.Join(config.Efforts(), ", ")+` ("" uses the model's default)`)

	o.bindDeprecatedFlags(flags)
}

func (o *configOpts) bindDeprecatedFlags(flags *pflag.FlagSet) {
	// Old names, matching the config file keys. Kept so existing scripts keep
	// working; hidden from help, and pflag prints a deprecation notice.
	flags.StringVar(&o.provider, config.LLMProviderKey, "", "")
	flags.StringVar(&o.model, config.LLMModelKey, "", "")
	flags.Uint32Var(&o.maxDiffLines, config.MaxDiffLinesKey, 0, "")
	flags.BoolVar(&o.contextEnrichment, config.ContextEnrichmentKey, false, "")

	for oldName, newName := range map[string]string{
		config.LLMProviderKey:       "provider",
		config.LLMModelKey:          "model",
		config.ContextEnrichmentKey: "context-enrichment",
	} {
		_ = flags.MarkDeprecated(oldName, "use --"+newName+" instead")
	}

	_ = flags.MarkDeprecated(config.MaxDiffLinesKey, diffLimitAdvice)
}

// diffLimitAdvice is the notice for the flags that limit the diff alone. Their
// old number isn't converted: how much the rest of the prompt takes varies by
// change.
const diffLimitAdvice = "use --max-prompt-tokens instead, with a higher number: it also counts the system prompt and context"

// deprecateDiffLimits marks --max-diff-tokens and --max-diff-lines as
// deprecated: they keep working, hidden from help, with a notice when used.
func deprecateDiffLimits(flags *pflag.FlagSet) {
	for _, name := range []string{"max-diff-tokens", "max-diff-lines"} {
		_ = flags.MarkDeprecated(name, diffLimitAdvice)
	}
}

// anyChanged reports whether any of the named flags was passed. Used where
// the zero value is a real setting, so it can't mean "not passed".
func anyChanged(flags *pflag.FlagSet, names ...string) bool {
	return slices.ContainsFunc(names, flags.Changed)
}

const migrateFlag = "migrate"

// migrateAlone returns an error if any flag other than --migrate is set:
// migrating doesn't load the config, so it can't apply settings, and a
// --config file has nothing to do with Bark's own directories.
func migrateAlone(flags *pflag.FlagSet) error {
	var others []string
	flags.Visit(func(f *pflag.Flag) {
		if f.Name != migrateFlag {
			others = append(others, "--"+f.Name)
		}
	})
	if len(others) > 0 {
		return fmt.Errorf("--%s can't be combined with %s", migrateFlag, strings.Join(others, ", "))
	}
	return nil
}

// migratingDirs reports whether cmd is `bark config --migrate`, which must
// run before (and instead of) loading the config: loading creates files.
func migratingDirs(cmd *cobra.Command) bool {
	if cmd.Name() != "config" {
		return false
	}
	migrate, err := cmd.Flags().GetBool(migrateFlag)
	return err == nil && migrate
}

// migrateDirs moves ~/.bark to the XDG directories and reports what it did
// to w.
func migrateDirs(env paths.Env, now time.Time, w io.Writer) error {
	result, err := env.Migrate(now)
	if errors.Is(err, paths.ErrNothingToMigrate) {
		_, _ = fmt.Fprintln(w, "Nothing to migrate: there is no ~/.bark directory.")
		return nil
	}
	if err != nil {
		return fmt.Errorf("migration failed, nothing was changed: %w", err)
	}

	for _, m := range result.Moved {
		_, _ = fmt.Fprintf(w, "Moved %s -> %s\n", m.From, m.To)
	}
	for _, name := range result.Skipped {
		_, _ = fmt.Fprintf(w, "Skipped %s: Bark doesn't use it\n", name)
	}
	_, _ = fmt.Fprintf(w, "Renamed %s to %s. Delete it once you've checked Bark works.\n", result.From, result.Backup)
	return nil
}

// initConfig sets up Bark's files in its config directory and loads the
// config file at path (the --config flag), or the default one when path is
// empty.
func initConfig(path string) (config.Config, error) {
	dirs, err := config.Paths()
	if err != nil {
		return nil, err
	}
	storage := dirs.Config

	cfg, err := loadConfigFrom(path)
	if err != nil {
		return nil, fmt.Errorf("error initializing config: %w", err)
	}

	if err := reviewers.Config(storage, false); err != nil {
		return nil, fmt.Errorf("error initializing reviewers: %w", err)
	}

	if err := instructions.Config(storage, false); err != nil {
		return nil, fmt.Errorf("error initializing instructions: %w", err)
	}

	if err := config.InitialiseCommitInstructions(); err != nil {
		return nil, fmt.Errorf("error initializing commit instructions: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if root, err := git.RepoRoot(ctx); err == nil {
		if err := applyRepoConfig(cfg, root); err != nil {
			return nil, err
		}
		if err := git.CheckIgnoreFile(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "bark: warning: %v\n(the other lines still apply)\n", err)
		}
	}

	for _, warning := range cfg.Deprecations() {
		fmt.Fprintf(os.Stderr, "bark: warning: %s\n", warning)
	}

	if dirs.Legacy {
		fmt.Fprintln(os.Stderr, legacyWarning(paths.System()))
	}

	return cfg, nil
}

// legacyWarning tells a user still on ~/.bark how to move to the XDG
// directories.
func legacyWarning(env paths.Env) string {
	target := "the XDG directories"
	if xdg, err := env.XDG(); err == nil {
		target = xdg.Config
	}
	return fmt.Sprintf("bark: warning: using ~/.bark; run 'bark config --migrate' to move Bark's files to %s", target)
}

// applyRepoConfig layers the config of the repository at root over cfg for
// this run, if the repository has one.
func applyRepoConfig(cfg config.Config, root string) error {
	path := config.RepoFilePath(root)
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}

	repo, err := config.ParseRepo(path, content)
	if err != nil {
		return err
	}
	cfg.ApplyRepo(path, repo)
	return nil
}

// loadConfigFrom loads the config file at path, or the default file (created
// if missing) when path is empty. A file passed with --config is read
// directly and never created, so a mistyped path fails instead of silently
// running with defaults.
func loadConfigFrom(path string) (config.Config, error) {
	if path == "" {
		defaultPath, err := config.DefaultFilePath()
		if err != nil {
			return nil, fmt.Errorf("error getting config path: %w", err)
		}
		return loadConfig(defaultPath)
	}

	data, err := readConfigData(path)
	if err != nil {
		return nil, err
	}

	return config.New(path, data), nil
}

// loadConfig reads the config file at path, first creating it with default
// values if it doesn't exist.
func loadConfig(path string) (config.Config, error) {
	created, err := config.EnsureFile(path)
	if err != nil {
		return nil, err
	}
	if created {
		fmt.Fprintln(os.Stderr, "Created config at", path)
	}

	data, err := readConfigData(path)
	if err != nil {
		return nil, err
	}

	return config.New(path, data), nil
}

// readConfigData reads the TOML config file at path. Keys missing from the
// file keep their default values.
func readConfigData(path string) (config.Data, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return config.Data{}, err
	}

	// Unmarshal only sets the keys present in the file.
	data := config.DefaultData()
	if err := toml.Unmarshal(contents, &data); err != nil {
		if decodeErr, ok := errors.AsType[*toml.DecodeError](err); ok {
			row, col := decodeErr.Position()
			return config.Data{}, fmt.Errorf("%s:%d:%d: %w", path, row, col, err)
		}
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}

	if data.MinSeverity, err = config.NormaliseMinSeverity(data.MinSeverity); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}
	if data.FailOn, err = config.NormaliseFailOn(data.FailOn); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}
	if data.Effort, err = config.NormaliseEffort(data.Effort); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}
	if data.LLMTimeout, err = config.NormaliseLLMTimeout(data.LLMTimeout); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := config.ValidateHouseRulesFiles(data.HouseRulesFiles); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}
	if err := config.ValidatePreferredReviewers(data.PreferredReviewers); err != nil {
		return config.Data{}, fmt.Errorf("%s: %w", path, err)
	}

	return data, nil
}
