package cmd

import (
	"errors"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/ionut-t/bark/v2/internal/plain"
	"github.com/spf13/cobra"
)

func promptCmd(getCfg configFunc) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "prompt",
		Short: "Print a review prompt to paste into a coding agent",
		Long: "Print a prompt that has a coding agent, such as Claude Code, review a change: " +
			"the diff, related code, your instructions and house rules, with secrets masked. " +
			"Bark calls no model for it, so it needs no model or API key.",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPromptCmd(cmd, getCfg())
		},
	}

	cmd.Flags().String("as", "", "Have the agent write as this reviewer (default: no persona)")
	cmd.Flags().BoolP("skip-instruction", "k", false, "Leave out the repository's .bark/review.md")
	addReviewInputFlags(cmd)
	cmd.MarkFlagsMutuallyExclusive("changes", "branch", "staged", "hash", "pr")

	return cmd
}

func runPromptCmd(cmd *cobra.Command, cfg config.Config) error {
	reviewerName, _ := cmd.Flags().GetString("as")
	skipInstruction, _ := cmd.Flags().GetBool("skip-instruction")
	instructions, _ := cmd.Flags().GetStringArray("instructions")
	changes, _ := cmd.Flags().GetBool("changes")
	staged, _ := cmd.Flags().GetBool("staged")
	branch, _ := cmd.Flags().GetString("branch")
	hash, _ := cmd.Flags().GetString("hash")
	pr, _ := cmd.Flags().GetString("pr")
	withDescription, _ := cmd.Flags().GetBool("with-description")

	if withDescription && pr == "" {
		return errors.New("--with-description requires --pr")
	}

	dirs, err := config.Paths()
	if err != nil {
		return err
	}

	source := changes || staged || branch != "" || hash != "" || pr != ""
	stdinDiff, err := readStdinIfPiped(source)
	if err != nil {
		return err
	}

	if err := plainSourceError(false, source, stdinDiff); err != nil {
		return err
	}

	overrideReviewInput(cmd, cfg)
	otherRepository := pr != "" && useOwnConfigForOtherRepository(cmd.Context(), cfg, pr)

	commit, err := hashCommit(cmd.Context(), hash)
	if err != nil {
		return err
	}

	if commit != nil {
		hash = commit.Hash
	}

	return plain.RunPrompt(cmd.OutOrStdout(), cmd.ErrOrStderr(), plain.PromptOptions{
		Diff:              stdinDiff,
		ReviewerName:      reviewerName,
		Instructions:      instructions,
		SkipInstruction:   skipInstruction,
		Paths:             dirs,
		Config:            cfg,
		WithPRDescription: withDescription,
		OtherRepository:   otherRepository,
		Staged:            staged,
		Branch:            branch,
		Hash:              hash,
		PR:                pr,
	})
}
