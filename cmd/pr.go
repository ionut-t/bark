package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/plain"
	"github.com/ionut-t/bark/v2/tui"
	"github.com/spf13/cobra"
)

func prCmd(getCfg configFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "pr",
		Short: "Generate a pull request description",
		Args:  noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPRCmd(cmd, getCfg())
		},
	}

	cmd.Flags().StringP("branch", "b", "", "The base branch to compare against (optional)")
	cmd.Flags().StringP("pr", "p", "", "Generate a description for a GitHub pull request by number (requires gh CLI)")
	cmd.Flags().StringP("model", "m", "", "Model to use (overrides config)")
	cmd.Flags().StringP("provider", "P", "", "Model provider to use (overrides config; by default inferred from the model name): "+strings.Join(config.SupportedProviders(), ", "))
	addEffortFlag(cmd)
	addTimeoutFlag(cmd)
	cmd.Flags().StringArrayP("instructions", "i", nil, "Custom instructions: a file path or raw text, overriding the default PR instructions (repeat to combine several)")
	cmd.Flags().Uint32("max-diff-tokens", 0, "Maximum number of diff tokens to include in the prompt, estimated at 2.5 characters a token (0 disables the limit)")
	cmd.Flags().Uint32("max-prompt-tokens", 0, "Maximum number of tokens to send, system prompt and commits included, estimated at 2.5 characters a token; the diff is cut to fit (0 disables the limit)")
	cmd.Flags().Uint32("max-diff-lines", 0, "Maximum number of diff lines to include in the prompt (0 disables the limit)")
	_ = cmd.Flags().MarkDeprecated("max-diff-lines", "use --max-diff-tokens instead")
	addPlainFlag(cmd)

	cmd.MarkFlagsMutuallyExclusive("branch", "pr")

	return cmd
}

func runPRCmd(cmd *cobra.Command, cfg config.Config) error {
	branch, _ := cmd.Flags().GetString("branch")
	pr, _ := cmd.Flags().GetString("pr")
	model, _ := cmd.Flags().GetString("model")
	provider, _ := cmd.Flags().GetString("provider")
	instructions, _ := cmd.Flags().GetStringArray("instructions")

	stdinDiff, err := readStdinIfPiped(branch != "" || pr != "")
	if err != nil {
		return err
	}

	cfg.OverrideModel(model)

	if err := cfg.OverrideProvider(provider); err != nil {
		return fmt.Errorf("error overriding provider: %w", err)
	}
	if err := overrideEffort(cmd, cfg); err != nil {
		return err
	}
	if err := overrideTimeout(cmd, cfg); err != nil {
		return err
	}

	if cmd.Flags().Changed("max-diff-tokens") {
		maxDiffTokens, _ := cmd.Flags().GetUint32("max-diff-tokens")
		cfg.OverrideMaxDiffTokens(maxDiffTokens)
	}

	if cmd.Flags().Changed("max-prompt-tokens") {
		maxPromptTokens, _ := cmd.Flags().GetUint32("max-prompt-tokens")
		cfg.OverrideMaxPromptTokens(maxPromptTokens)
	}

	if cmd.Flags().Changed("max-diff-lines") {
		maxDiffLines, _ := cmd.Flags().GetUint32("max-diff-lines")
		cfg.OverrideMaxDiffLines(maxDiffLines)
	}
	warnRepoLLM(os.Stderr, cfg)

	if stdinDiff != nil || isPlainMode(cmd) {
		return plain.RunPR(plain.PROptions{
			Diff:         stdinDiff,
			Branch:       branch,
			PR:           pr,
			Instructions: instructions,
			Config:       cfg,
		})
	}

	// TUI mode
	dirs, err := config.Paths()
	if err != nil {
		return err
	}

	return runTUI(tui.Options{
		Task:         tui.TaskPRDescription,
		Paths:        dirs,
		Config:       cfg,
		Branch:       branch,
		PR:           pr,
		Instructions: instructions,
	})
}
