package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/ionut-t/bark/v2/internal/execx"
	"github.com/ionut-t/bark/v2/internal/github"
	"github.com/ionut-t/bark/v2/internal/gitpath"
)

var (
	ErrNotAGitRepository     = errors.New("not a git repository")
	ErrNoCommitsInRepository = errors.New("no commits in repository")
)

var shortStatRegex = regexp.MustCompile(`(?P<files>\d+) files? changed(?:, (?P<additions>\d+) insertions?\(\+\))?(?:, (?P<deletions>\d+) deletions?\(-\))?`)

// Commit represents a single git commit.
type Commit struct {
	Hash    string
	Author  string
	Date    string
	Message string
	Body    string
}

// BranchInfo contains information about a branch for PR description
type BranchInfo struct {
	Name              string
	BaseBranch        string
	Commits           []Commit
	TotalFilesChanged int
	TotalAdditions    int
	TotalDeletions    int
	// Diff is the branch's diff, with what FormatBranchInfo writes as its
	// ContextHeader.
	Diff ReviewDiff
}

// IsGitRepo checks if the current directory is a git repository.
func IsGitRepo() bool {
	cmd := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	output, err := cmd.Output()
	return err == nil && strings.TrimSpace(string(output)) == "true"
}

// commitFormat prints a commit's hash, author, relative date, subject and body
// separated by NUL bytes. Use it with -z so commits are separated by NUL too:
// every commit is then exactly commitFieldCount fields. Unlike "|", a NUL can't
// appear in an author name or commit message.
const (
	commitFormat     = "--pretty=format:%H%x00%an%x00%ar%x00%s%x00%b"
	commitFieldCount = 5
)

// parseCommits parses git output produced with -z and commitFormat.
func parseCommits(output []byte) []Commit {
	if len(output) == 0 {
		return nil
	}

	fields := strings.Split(string(output), "\x00")
	commits := make([]Commit, 0, len(fields)/commitFieldCount)
	for f := range slices.Chunk(fields, commitFieldCount) {
		if len(f) < commitFieldCount {
			break
		}
		commits = append(commits, Commit{
			Hash:    f[0],
			Author:  f[1],
			Date:    f[2],
			Message: f[3],
			Body:    strings.TrimSpace(f[4]),
		})
	}

	return commits
}

// GetCommits returns a list of the most recent commits.
func GetCommits(ctx context.Context, limit int) ([]Commit, error) {
	cmd := execx.CommandContext(ctx, "git", "log", "-z", commitFormat, "-n", strconv.Itoa(limit))

	output, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			// Check if the error is due to no commits in the repository
			if exitErr.ExitCode() == 128 {
				return nil, ErrNoCommitsInRepository
			}
		}

		return nil, fmt.Errorf("failed to get commits: %w", err)
	}

	return parseCommits(output), nil
}

// GetCommit returns the commit rev names, and fails with "<rev> is not a
// commit" when it names none: a range, a tree or a file isn't one, and a
// tag gives the commit it points at. Any other failure, such as a
// repository git can't read, keeps git's own message.
func GetCommit(ctx context.Context, rev string) (*Commit, error) {
	object, err := resolveCommit(ctx, rev)
	if err != nil {
		return nil, err
	}

	cmd := execx.CommandContext(ctx, "git", "show", "-s", "-z", commitFormat, object)
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get commit %s: %w", rev, gitError(err))
	}

	commits := parseCommits(output)
	if len(commits) == 0 {
		return nil, fmt.Errorf("%s is not a commit", rev)
	}

	return &commits[0], nil
}

// resolveCommit resolves rev to the full ID of the commit it names, failing
// with "<rev> is not a commit" when it names none.
func resolveCommit(ctx context.Context, rev string) (string, error) {
	// rev is resolved as is first: a suffix would change a message search
	// (:/text), which takes the rest of its argument.
	object, err := verifyRev(ctx, "--end-of-options", rev)
	// git rev-parse --verify accepts negated revisions such as ^HEAD,
	// printing ^<oid>, and multi-line output such as HEAD^!; only a single
	// object ID can name a commit.
	if err == nil && !IsCommitSHA(object) {
		err = errNoSuchRev
	}
	if err == nil {
		object, err = verifyRev(ctx, object+"^{commit}")
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 && ctx.Err() == nil {
			// The object is there but isn't a commit as git reads it: a
			// tree, say, or one whose content doesn't match its ID. Git's
			// message says which.
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				return "", fmt.Errorf("%s is not a commit: %s", rev, msg)
			}
			err = errNoSuchRev
		}
	}
	if errors.Is(err, errNoSuchRev) {
		return "", fmt.Errorf("%s is not a commit", rev)
	}
	if err != nil {
		return "", fmt.Errorf("failed to get commit %s: %w", rev, err)
	}
	return object, nil
}

// resolveBranchEndpoints resolves baseRev and HEAD consistently so a
// concurrent move of HEAD (when baseRev is HEAD-relative, e.g. HEAD~1) cannot
// pair a base from one HEAD with a different HEAD.
func resolveBranchEndpoints(ctx context.Context, baseRev string) (base, head string, err error) {
	return resolveBranchEndpointsWith(ctx, baseRev, resolveCommit)
}

func resolveBranchEndpointsWith(
	ctx context.Context,
	baseRev string,
	resolve func(context.Context, string) (string, error),
) (string, string, error) {
	const attempts = 3

	for range attempts {
		head, err := resolve(ctx, "HEAD")
		if err != nil {
			return "", "", err
		}

		base, err := resolve(ctx, baseRev)
		if err != nil {
			return "", "", err
		}

		after, err := resolve(ctx, "HEAD")
		if err != nil {
			return "", "", err
		}

		if after == head {
			return base, head, nil
		}
	}

	return "", "", errors.New("HEAD moved while resolving branch diff")
}

// errNoSuchRev is verifyRev's error when its revision names no one object.
var errNoSuchRev = errors.New("no such revision")

// verifyRev resolves the revision args end with to one object's ID, with
// git rev-parse --verify, which takes no ranges.
func verifyRev(ctx context.Context, args ...string) (string, error) {
	args = append([]string{"rev-parse", "--verify", "--quiet"}, args...)
	cmd := execx.CommandContext(ctx, "git", args...)
	output, err := cmd.Output()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 && ctx.Err() == nil &&
		len(bytes.TrimSpace(exitErr.Stderr)) == 0 {
		// --quiet exits 1, silently, when the revision names no object.
		// It exits 1 too when it can't read a ref or an object, but then
		// says why, which gitError keeps.
		return "", errNoSuchRev
	}
	if err != nil {
		return "", gitError(err)
	}
	return strings.TrimSpace(string(output)), nil
}

// gitError is err from a git command run with Output, with what git said
// on stderr when it exited with an error.
func gitError(err error) error {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			return fmt.Errorf("%w: %s", err, msg)
		}
	}
	return err
}

// attrSourceOK reports whether git has --attr-source (2.40 and later).
var attrSourceOK = sync.OnceValue(func() bool {
	return execx.CommandContext(context.Background(), "git", "--attr-source=HEAD", "version").Run() == nil
})

// attrArgs prepends --attr-source=<rev> when rev is non-empty so git reads
// .gitattributes from that commit instead of the current working tree. Git
// before 2.40 has no --attr-source: it reads the working tree's, as before.
func attrArgs(rev string, args ...string) []string {
	return withAttrSource(attrSourceOK(), rev, args...)
}

// withAttrSource is attrArgs with git's support for --attr-source given.
func withAttrSource(supported bool, rev string, args ...string) []string {
	if rev == "" || !supported {
		return args
	}

	return append([]string{"--attr-source=" + rev}, args...)
}

// commitDiff returns the diff for commit hash, reading attributes from it.
func commitDiff(ctx context.Context, hash string) (string, error) {
	args := attrArgs(hash, append([]string{"show", hash, "--"}, excludes(ctx)...)...)
	cmd := execx.CommandContext(ctx, "git", args...)
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get diff for commit %s: %w", hash, err)
	}

	return string(output), nil
}

// GetWorkingTreeDiff returns the current uncommitted changes in the working directory.
func GetWorkingTreeDiff(ctx context.Context, all bool) (string, error) {
	if !IsGitRepo() {
		return "", ErrNotAGitRepository
	}

	var baseArgs []string
	if all {
		baseArgs = []string{"diff", workingTreeBase(ctx), "--"}
	} else {
		baseArgs = []string{"diff", "--staged", "--"}
	}
	cmd := execx.CommandContext(ctx, "git", append(baseArgs, excludes(ctx)...)...)

	if all {
		cleanup, err := withUntrackedIndex(ctx, cmd)
		if err != nil {
			return "", fmt.Errorf("failed to get working tree diff: %w", err)
		}
		defer cleanup()
	}

	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get working tree diff: %w", err)
	}

	return string(output), nil
}

// workingTreeBase returns what uncommitted changes are diffed against: HEAD,
// or the empty tree in a repository with no commits yet, so every file there
// is new.
func workingTreeBase(ctx context.Context) string {
	if execx.CommandContext(ctx, "git", "rev-parse", "--verify", "--quiet", "HEAD^{commit}").Run() == nil {
		return "HEAD"
	}
	// Hashing an empty tree gives its ID in the repository's object format
	// (SHA-1 or SHA-256); the object needn't exist for git diff.
	out, err := execx.CommandContext(ctx, "git", "hash-object", "-t", "tree", "--stdin").Output()
	if err != nil {
		// Let git diff report the problem.
		return "HEAD"
	}
	return strings.TrimSpace(string(out))
}

// WorkingTreePaths lists every file with uncommitted changes, ignored or
// not: staged ones only unless all, with untracked ones if all, as
// GetWorkingTreeDiff diffs them. When that diff is empty, these are the
// files .barkignore (or the defaults) left out of it.
func WorkingTreePaths(ctx context.Context, all bool) []string {
	if !all {
		return changedPaths(execx.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", "-z", "--staged"))
	}
	cmd := execx.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", "-z", workingTreeBase(ctx))
	cleanup, err := withUntrackedIndex(ctx, cmd)
	if err != nil {
		return nil
	}
	defer cleanup()
	return changedPaths(cmd)
}

// GetWorkingTreeStat returns the --stat summary for uncommitted working tree changes.
// Errors are treated as best-effort: a non-nil error returns an empty string.
func GetWorkingTreeStat(ctx context.Context, all bool) string {
	var args []string
	if all {
		args = append([]string{"diff", "--stat", workingTreeBase(ctx), "--"}, excludes(ctx)...)
	} else {
		args = append([]string{"diff", "--stat", "--staged", "--"}, excludes(ctx)...)
	}
	cmd := execx.CommandContext(ctx, "git", args...)
	if all {
		cleanup, err := withUntrackedIndex(ctx, cmd)
		if err != nil {
			return ""
		}
		defer cleanup()
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// withUntrackedIndex points cmd at a temporary copy of the index in which every untracked,
// non-ignored file is marked intent-to-add, so "git diff HEAD" (or the empty tree) includes new files as
// additions. The user's real index is never modified. The returned cleanup removes the
// temporary index and must be called after cmd has run.
func withUntrackedIndex(ctx context.Context, cmd *exec.Cmd) (cleanup func(), err error) {
	out, err := execx.CommandContext(ctx, "git", "rev-parse", "--git-path", "index").Output()
	if err != nil {
		return nil, fmt.Errorf("could not locate git index: %w", err)
	}
	indexPath := strings.TrimSpace(string(out))

	tmpDir, err := os.MkdirTemp("", "bark-index-*")
	if err != nil {
		return nil, fmt.Errorf("could not create temporary index: %w", err)
	}

	cleanup = func() { _ = os.RemoveAll(tmpDir) }

	tmpIndex := filepath.Join(tmpDir, "index")

	if err := copyIndex(indexPath, tmpIndex); err != nil {
		cleanup()
		return nil, err
	}

	// Build on cmd's own environment so anything the caller set on it is kept.
	env := append(cmd.Environ(), "GIT_INDEX_FILE="+tmpIndex)
	// ":/" is the repository root, so new files outside the current directory are included.
	add := execx.CommandContext(ctx, "git", "add", "--intent-to-add", "--", ":/")
	add.Env = env
	if out, err := add.CombinedOutput(); err != nil {
		cleanup()
		return nil, fmt.Errorf("could not mark untracked files: %w: %s", err, strings.TrimSpace(string(out)))
	}

	cmd.Env = env
	return cleanup, nil
}

// copyIndex copies the index at src to dst. When there is no index yet (nothing has been
// staged), dst is not created and git starts from an empty index; a zero-byte file would
// be rejected as corrupt.
//
// dst keeps src's modification time. Git compares it with each file's to spot an edit made
// too soon after the file was staged to change its timestamp; a newer copy would hide one
// that also keeps the file's size.
func copyIndex(src, dst string) error {
	in, err := os.Open(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not read git index: %w", err)
	}
	defer func() { _ = in.Close() }()

	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("could not read git index: %w", err)
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("could not write temporary index: %w", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return fmt.Errorf("could not write temporary index: %w", err)
	}
	// Close can report a failed write, so its error must not be dropped.
	if err := out.Close(); err != nil {
		return fmt.Errorf("could not write temporary index: %w", err)
	}

	if err := os.Chtimes(dst, info.ModTime(), info.ModTime()); err != nil {
		return fmt.Errorf("could not keep the index's modification time: %w", err)
	}
	return nil
}

// branchRange returns the "<branch>...HEAD" range, which diffs HEAD against its merge base
// with branch so commits added to branch after the fork are not shown as reversed changes.
func branchRange(branch string) string {
	return branch + "...HEAD"
}

// rangeStat returns the --stat summary for the diff of rng, a range such
// as "<base>...<head>", or "" if git can't make it.
func rangeStat(ctx context.Context, attrSource, rng string) string {
	args := attrArgs(attrSource, append([]string{"diff", "--stat", rng, "--"}, excludes(ctx)...)...)
	out, err := execx.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// commitStat returns the --stat summary for commit hash, reading
// attributes from it, or "" if git can't make it.
func commitStat(ctx context.Context, hash string) string {
	args := attrArgs(hash, append([]string{"show", "--stat", hash, "--"}, excludes(ctx)...)...)
	out, err := execx.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func GetCurrentBranch(ctx context.Context) (string, error) {
	cmd := execx.CommandContext(ctx, "git", "rev-parse", "--abbrev-ref", "HEAD")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w", err)
	}

	return strings.TrimSpace(string(output)), nil
}

// rangeCommits returns the commits in rng (e.g. "<base>..<head>"), or nil if
// git can't list them or there are none.
func rangeCommits(ctx context.Context, rng string) []Commit {
	out, err := execx.CommandContext(ctx, "git", "log", "-z", commitFormat, rng).Output()
	if err != nil {
		return nil
	}
	return parseCommits(out)
}

// GetBranchDiff returns the changes on the current branch since it forked
// from branch, cut to limit.
func GetBranchDiff(ctx context.Context, branch string, limit DiffLimit) (string, error) {
	diff, err := rangeDiff(ctx, "", branchRange(branch))
	if err != nil {
		return "", err
	}
	diff, _ = truncateDiff(diff, limit)
	return diff, nil
}

// rangeDiff returns the whole diff for any range, such as
// "<base>...<head>".
func rangeDiff(ctx context.Context, attrSource, rng string) (string, error) {
	args := attrArgs(attrSource, append([]string{"diff", rng, "--"}, excludes(ctx)...)...)
	output, err := execx.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("failed to get branch diff: %w", err)
	}
	return string(output), nil
}

func CommitChanges(ctx context.Context, message string, all bool) (<-chan string, <-chan error) {
	outChan := make(chan string)
	errChan := make(chan error, 1)

	go func() {
		defer close(outChan)
		defer close(errChan)

		if all {
			cmd := execx.CommandContext(ctx, "git", "add", "-A")

			if out, err := cmd.CombinedOutput(); err != nil {
				errChan <- fmt.Errorf("failed to stage changes: %w\n\n %s", err, string(out))
				return
			}
		}

		reader, writer, err := os.Pipe()
		if err != nil {
			errChan <- err
			return
		}

		cmd := execx.CommandContext(ctx, "git", "commit", "-m", message)
		cmd.Stdout = writer
		cmd.Stderr = writer

		if err := cmd.Start(); err != nil {
			_ = writer.Close()
			_ = reader.Close()
			errChan <- err
			return
		}

		if err := writer.Close(); err != nil {
			_ = reader.Close()
			errChan <- err
			return
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- cmd.Wait()
		}()

		var lines []string
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			line := scanner.Text()
			lines = append(lines, line)
			outChan <- line
		}

		_ = reader.Close()

		err = <-waitDone
		if err != nil {
			errChan <- fmt.Errorf("failed to commit changes: %w\n\n%s", err, strings.Join(lines, "\n"))
		}
		if scanErr := scanner.Err(); scanErr != nil {
			errChan <- fmt.Errorf("failed to read commit output: %w", scanErr)
		}
	}()

	return outChan, errChan
}

// GetBaseBranch attempts to determine the base branch (main, master, develop)
func GetBaseBranch(ctx context.Context) (string, error) {
	// Try to find the default branch from remote
	// Trim the full "refs/remotes/origin/" prefix so a default branch with a
	// slash (e.g. release/2.x) keeps its full name. --short isn't used: it
	// prints "remotes/origin/..." when a local branch shadows the short name.
	cmd := execx.CommandContext(ctx, "git", "symbolic-ref", "refs/remotes/origin/HEAD")
	output, err := cmd.Output()
	if err == nil {
		if branch, ok := strings.CutPrefix(strings.TrimSpace(string(output)), "refs/remotes/origin/"); ok && branch != "" {
			return branch, nil
		}
	}

	// origin/HEAD is only set by git clone; repos created with git init +
	// remote add don't have it, so fall back to the common base branch names.
	// Names are tried in order; for each name the local branch wins over the
	// remote-tracking one, so a local develop doesn't beat origin/main.
	for _, name := range []string{"main", "master", "develop"} {
		for _, candidate := range []struct{ ref, base string }{
			{"refs/heads/" + name, name},
			{"refs/remotes/origin/" + name, "origin/" + name},
		} {
			if execx.CommandContext(ctx, "git", "rev-parse", "--verify", "--quiet", candidate.ref).Run() == nil {
				return candidate.base, nil
			}
		}
	}

	return "", fmt.Errorf("could not determine base branch: origin/HEAD is not set and no main, master or develop branch exists; pass it with --branch")
}

// GetBranchCommits gets all commits on current branch that aren't in base branch
func GetBranchCommits(ctx context.Context, baseBranch string) ([]Commit, error) {
	currentBranch, err := GetCurrentBranch(ctx)
	if err != nil {
		return nil, err
	}

	// Get commits that are in current branch but not in base
	cmd := execx.CommandContext(ctx, "git", "log", "-z", commitFormat,
		fmt.Sprintf("%s..%s", baseBranch, currentBranch))

	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get branch commits: %w", err)
	}

	commits := parseCommits(output)
	if len(commits) == 0 {
		return nil, fmt.Errorf("no commits found on branch %s", currentBranch)
	}

	return commits, nil
}

// GetBranchStats gets addition/deletion stats for the branch compared to
// base, leaving out ignored files as GetBranchDiff does.
func GetBranchStats(ctx context.Context, baseBranch string) (filesChanged, additions, deletions int, err error) {
	currentBranch, err := GetCurrentBranch(ctx)
	if err != nil {
		return 0, 0, 0, err
	}

	// The same files as GetBranchDiff, so the totals describe what the
	// model sees.
	args := append([]string{"diff", "--shortstat", fmt.Sprintf("%s...%s", baseBranch, currentBranch), "--"}, excludes(ctx)...)
	cmd := execx.CommandContext(ctx, "git", args...)
	output, err := cmd.Output()
	if err != nil {
		return 0, 0, 0, fmt.Errorf("failed to get branch stats: %w", err)
	}

	// Parse output like: "5 files changed, 123 insertions(+), 45 deletions(-)"
	statsLine := strings.TrimSpace(string(output))
	if statsLine == "" {
		return 0, 0, 0, nil // No changes
	}

	matches := shortStatRegex.FindStringSubmatch(statsLine)
	if len(matches) == 0 {
		return 0, 0, 0, fmt.Errorf("failed to parse git diff --shortstat output: %q", statsLine)
	}

	filesIdx := shortStatRegex.SubexpIndex("files")
	additionsIdx := shortStatRegex.SubexpIndex("additions")
	deletionsIdx := shortStatRegex.SubexpIndex("deletions")

	if filesIdx != -1 && matches[filesIdx] != "" {
		filesChanged, err = strconv.Atoi(matches[filesIdx])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("failed to parse files changed count '%s': %w", matches[filesIdx], err)
		}
	}

	if additionsIdx != -1 && matches[additionsIdx] != "" {
		additions, err = strconv.Atoi(matches[additionsIdx])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("failed to parse additions count '%s': %w", matches[additionsIdx], err)
		}
	}

	if deletionsIdx != -1 && matches[deletionsIdx] != "" {
		deletions, err = strconv.Atoi(matches[deletionsIdx])
		if err != nil {
			return 0, 0, 0, fmt.Errorf("failed to parse deletions count '%s': %w", matches[deletionsIdx], err)
		}
	}

	return filesChanged, additions, deletions, nil
}

// GetBranchInfo gets comprehensive info about the current branch for PR description
func GetBranchInfo(ctx context.Context, baseBranch string, limit DiffLimit) (*BranchInfo, error) {
	currentBranch, err := GetCurrentBranch(ctx)
	if err != nil {
		return nil, err
	}

	if baseBranch == "" {
		baseBranch, err = GetBaseBranch(ctx)
		if err != nil {
			return nil, err
		}
	}

	commits, err := GetBranchCommits(ctx, baseBranch)
	if err != nil {
		return nil, err
	}

	if len(commits) == 0 {
		return nil, fmt.Errorf("no commits found on branch %s", currentBranch)
	}

	// Whole: setDiff cuts it, and keeps the rest for FitPrompt.
	diff, err := GetBranchDiff(ctx, baseBranch, DiffLimit{})
	if err != nil {
		return nil, err
	}

	filesChanged, additions, deletions, err := GetBranchStats(ctx, baseBranch)
	if err != nil {
		return nil, err
	}

	info := &BranchInfo{
		Name:              currentBranch,
		BaseBranch:        baseBranch,
		Commits:           commits,
		TotalFilesChanged: filesChanged,
		TotalAdditions:    additions,
		TotalDeletions:    deletions,
	}
	info.Diff.setDiff(diff, limit)
	info.Diff.ContextHeader = FormatBranchInfo(info)
	return info, nil
}

// GetPRDiff returns the diff for a GitHub pull request.
func GetPRDiff(ctx context.Context, prNumber string) (string, error) {
	diff, _, _, err := prDiff(ctx, prNumber, loadIgnore(ctx))
	return diff, err
}

// prDiff is GetPRDiff with the files rules ignore left out, that also
// returns the paths it left out and their sections of the diff.
func prDiff(ctx context.Context, prNumber string, rules ignoreRules) (diff string, ignored []string, removed string, err error) {
	raw, err := github.New().PullRequestDiff(ctx, prNumber)
	if err != nil {
		return "", nil, "", err
	}
	diff, ignored, removed = filterDiff(raw, rules)
	return diff, ignored, removed, nil
}

// filterDiff removes the file sections of a unified git diff whose new path
// the rules ignore, and returns what's left, the paths it removed and their
// whole sections.
//
// A section starts at every line that starts with "diff --git ", quoted
// path or not. Its new path is the one "rename to" or "copy to" says, or
// else the one both halves of the header repeat (a/<p> b/<p>, or the two
// quoted strings of a header with a quoted path). A section with no path
// found that way is kept whole: showing an ignored file costs tokens,
// hiding a reviewed one is the bug.
//
// A section is not removed whole when it renames a path the rules don't
// ignore to one they do (api.go to api.pb.go): git's ignore pathspecs
// would show that old file as deleted, so the review has to see it moved
// out of view. Its header is kept (the diff --git line and the extended
// lines up to ---, +++, Binary files or the first hunk) and its content is
// dropped. The old path is the one "rename from" says; if a quoted one
// can't be decoded it counts as not ignored. A copy leaves the old file in
// place, so it is removed whole. A rename from an ignored path to a
// reviewed one is not removed at all.
//
// This doesn't cover a header git itself wouldn't write: a "diff --git"
// line of a combined diff (diff --cc), a rename line a path can't be read
// from, or two different paths with no rename or copy line. Those sections
// are kept whole.
func filterDiff(diff string, rules ignoreRules) (string, []string, string) {
	lines := strings.Split(diff, "\n")
	out := make([]string, 0, len(lines))
	var ignored, removed []string

	start := 0
	flush := func(end int) {
		section := lines[start:end]
		path, ok := sectionNewPath(section)
		if !ok || !rules.matches(path) {
			out = append(out, section...)
			return
		}

		ignored = append(ignored, path)
		removed = append(removed, section...)
		if renamedFromReviewed(section, rules) {
			out = append(out, renameHeader(section)...)
		}
	}

	for i, line := range lines {
		if strings.HasPrefix(line, fileHeader) {
			flush(i)
			start = i
		}
	}
	flush(len(lines))

	return strings.Join(out, "\n"), ignored, strings.Join(removed, "\n")
}

// sectionNewPath returns the new path of a file section of a diff, and false
// if it can't tell, or the section has no "diff --git " line (what comes
// before the first file).
func sectionNewPath(section []string) (string, bool) {
	if len(section) == 0 || !strings.HasPrefix(section[0], fileHeader) {
		return "", false
	}

	for _, line := range renameHeader(section) {
		for _, prefix := range []string{"rename to ", "copy to "} {
			if to, ok := strings.CutPrefix(line, prefix); ok {
				return gitpath.Unquote(to)
			}
		}
	}

	return headerNewPath(strings.TrimPrefix(section[0], fileHeader))
}

// headerNewPath reads the path of a file git didn't rename or copy from
// what follows "diff --git ": the same path twice, either both unquoted
// with a/ and b/, or both quoted. It doesn't reuse headerPath (rank.go):
// that guesses where the new path starts with LastIndex, which is fine for
// ranking files but not for deciding which to ignore or pick. This
// returns a path only when the header says it exactly.
func headerNewPath(rest string) (string, bool) {
	if strings.HasPrefix(rest, `"`) {
		first, err := strconv.QuotedPrefix(rest)
		if err != nil || !strings.HasPrefix(rest[len(first):], " ") {
			return "", false
		}
		second, err := strconv.QuotedPrefix(rest[len(first)+1:])
		if err != nil || len(first)+1+len(second) != len(rest) {
			return "", false
		}
		a, errA := strconv.Unquote(first)
		b, errB := strconv.Unquote(second)
		a, okA := strings.CutPrefix(a, "a/")
		b, okB := strings.CutPrefix(b, "b/")
		if errA != nil || errB != nil || !okA || !okB || a != b {
			return "", false
		}
		return b, true
	}

	// "a/" + p + " b/" + p: 5 bytes of syntax and p twice.
	if n := len(rest) - 5; n > 0 && n%2 == 0 {
		p := rest[2 : 2+n/2]
		if rest == "a/"+p+" b/"+p {
			return p, true
		}
	}
	return "", false
}

// renameHeader returns the lines of a section's header: its diff --git line
// and the extended lines that follow, up to the first line of content.
func renameHeader(section []string) []string {
	for i, line := range section[1:] {
		if strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") ||
			strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "Binary files ") ||
			strings.HasPrefix(line, "GIT binary patch") {
			return section[:i+1]
		}
	}
	return section
}

// renamedFromReviewed reports whether a section renames a path rules don't
// ignore. It is false for any other section, a copy too.
func renamedFromReviewed(section []string, rules ignoreRules) bool {
	for _, line := range renameHeader(section) {
		from, ok := strings.CutPrefix(line, "rename from ")
		if !ok {
			continue
		}
		from, ok = gitpath.Unquote(from)
		if !ok {
			return true
		}
		return !rules.matches(from)
	}
	return false
}

// changedPaths runs cmd, a git command that lists paths with --name-only
// -z, and returns them, or nil if it fails. It reads every path the change
// touches, ignored or not.
func changedPaths(cmd *exec.Cmd) []string {
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var paths []string
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// PRMeta holds lightweight metadata about a GitHub pull request.
type PRMeta struct {
	// Repo is the repository the pull request is in; the zero Repo if
	// GitHub's URL for it couldn't be parsed.
	Repo    github.Repo
	Number  int
	Title   string
	Body    string
	Commits []Commit
	// HeadSHA is the commit the pull request's branch points to.
	HeadSHA string
	// BaseSHA is the commit the branch the pull request merges into
	// points to.
	BaseSHA string
	// Files are the files the pull request changes, as GitHub lists
	// them: it may list fewer than ChangedFiles.
	Files        []PRFile
	ChangedFiles int
}

// PRFile is a file a pull request changes.
type PRFile = github.File

// GetPRMeta fetches the title and commit messages for a GitHub pull request.
func GetPRMeta(ctx context.Context, prNumber string) (*PRMeta, error) {
	raw, err := github.New().PullRequest(ctx, prNumber)
	if err != nil {
		return nil, err
	}

	commits := make([]Commit, len(raw.Commits))
	for i, c := range raw.Commits {
		commits[i] = Commit{Message: c.Headline, Body: c.Body}
	}

	return &PRMeta{
		Repo:         raw.Repo,
		Number:       raw.Number,
		Title:        raw.Title,
		Body:         raw.Body,
		Commits:      commits,
		HeadSHA:      raw.HeadSHA,
		BaseSHA:      raw.BaseSHA,
		Files:        raw.Files,
		ChangedFiles: raw.ChangedFiles,
	}, nil
}

// formatPRFileStat formats the files GitHub lists for a pull request like
// git diff --stat, leaving out the files rules ignore. It returns "" if
// GitHub listed none.
func formatPRFileStat(meta *PRMeta, rules ignoreRules) string {
	var files []PRFile
	width, most := 0, 0
	for _, f := range meta.Files {
		if rules.matches(f.Path) {
			continue
		}
		files = append(files, f)
		width = max(width, len(f.Path))
		most = max(most, f.Additions+f.Deletions)
	}
	if len(files) == 0 {
		return ""
	}

	countWidth := len(strconv.Itoa(most))
	var sb strings.Builder
	added, deleted := 0, 0
	for _, f := range files {
		added += f.Additions
		deleted += f.Deletions
		plus, minus := statBar(f.Additions, f.Deletions, most)
		fmt.Fprintf(&sb, " %-*s | %*d %s%s\n", width, f.Path, countWidth, f.Additions+f.Deletions,
			strings.Repeat("+", plus), strings.Repeat("-", minus))
	}

	fmt.Fprintf(&sb, " %d %s changed", len(files), plural(len(files), "file", "files"))
	if added > 0 {
		fmt.Fprintf(&sb, ", %d %s(+)", added, plural(added, "insertion", "insertions"))
	}
	if deleted > 0 {
		fmt.Fprintf(&sb, ", %d %s(-)", deleted, plural(deleted, "deletion", "deletions"))
	}
	if len(meta.Files) < meta.ChangedFiles {
		fmt.Fprintf(&sb, "\n (GitHub listed only %d of the %d changed files)", len(meta.Files), meta.ChangedFiles)
	}
	return sb.String()
}

// statGraphWidth is the width of git diff --stat's graph on a wide terminal.
const statGraphWidth = 50

// statBar returns how many + and - git diff --stat draws for a file with
// add additions and del deletions when the file with the most changes has
// most. Like git (diff.c), it scales the file's total first and then
// splits it, and draws at least one of each sign the file has, so a small
// mixed file can get a longer bar than a slightly bigger one-sided file.
func statBar(add, del, most int) (plus, minus int) {
	if most <= statGraphWidth {
		return add, del
	}
	scale := func(n int) int {
		if n == 0 {
			return 0
		}
		return 1 + n*(statGraphWidth-1)/most
	}
	total := scale(add + del)
	if total < 2 && add > 0 && del > 0 {
		total = 2
	}
	if add < del {
		plus = scale(add)
		return plus, total - plus
	}
	minus = scale(del)
	return total - minus, minus
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// HasCommit reports whether the local repository has the commit sha.
func HasCommit(ctx context.Context, sha string) bool {
	return sha != "" && execx.CommandContext(ctx, "git", "cat-file", "-e", sha+"^{commit}").Run() == nil
}

// ErrNoOrigin is returned by FetchCommit when no remote named origin is
// configured in the local repository.
var ErrNoOrigin = errors.New("remote origin is not configured")

// urlCredentialsRe matches userinfo in a URL so credentials embedded in a
// remote or proxy URL are never echoed in error messages. When a URL is
// ambiguous, the pattern masks too much rather than too little.
var urlCredentialsRe = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s]+@`)

// FetchCommit fetches sha from origin into the local repository without tags
// or updating FETCH_HEAD, so commits no branch points to anymore (for example,
// after a rebase or force-push) can still be diffed and read locally.
func FetchCommit(ctx context.Context, sha string) error {
	if !IsCommitSHA(sha) {
		return fmt.Errorf("invalid commit SHA %q", sha)
	}

	short := sha[:min(7, len(sha))]

	if _, err := execx.CommandContext(ctx, "git", "remote", "get-url", "origin").Output(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("failed to fetch commit %s: %w", short, ctx.Err())
		}

		// Exit code 2 is git remote get-url's "no such remote" status.
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 2 {
			return fmt.Errorf("failed to fetch commit %s: %w", short, ErrNoOrigin)
		}

		return fmt.Errorf("failed to fetch commit %s: %w", short, sanitizedGitError(err))
	}

	cmd := execx.CommandContext(
		ctx,
		"git",
		"fetch",
		"--no-tags",
		"--no-write-fetch-head",
		"--no-recurse-submodules",
		"--no-prune",
		"--no-prune-tags",
		"origin",
		sha,
	)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")

	if _, err := cmd.Output(); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("failed to fetch commit %s: %w", short, ctx.Err())
		}

		return fmt.Errorf("failed to fetch commit %s: %w", short, sanitizedGitError(err))
	}

	return nil
}

// sanitizedGitError is gitError with any credentials in URLs masked.
func sanitizedGitError(err error) error {
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
		if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
			msg = urlCredentialsRe.ReplaceAllString(msg, "${1}[REDACTED]@")
			return fmt.Errorf("%w: %s", err, msg)
		}
	}

	return err
}

// IsCommitSHA reports whether s is a full hex object ID (SHA-1 or SHA-256).
func IsCommitSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}

	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}

	return true
}

// PRElsewhere reports whether pull request pr, named as gh takes it, is in
// another repository than the local one, and which: the review then reads
// it from GitHub (see ReviewDiff) and the local repository's .bark files
// don't apply. Only a URL names another repository; gh is asked only when
// no remote is that repository, for whether its head is local all the same
// (a fork's clone). Outside a git repository, a URL is always elsewhere.
func PRElsewhere(ctx context.Context, pr string) (github.Repo, bool) {
	pull, err := github.ParsePullURL(pr)
	if err != nil || hasRemote(ctx, pull.Repo) {
		return github.Repo{}, false
	}
	if ref, err := github.New().PullRef(ctx, pr); err == nil && HasCommit(ctx, ref.HeadSHA) {
		return github.Repo{}, false
	}
	return pull.Repo, true
}

// isElsewhere reports whether the pull request in repo with head commit
// head isn't the local repository's (see ReviewDiff.elsewhere).
func isElsewhere(ctx context.Context, repo github.Repo, head string) bool {
	return repo != (github.Repo{}) && !HasCommit(ctx, head) && !hasRemote(ctx, repo)
}

// hasRemote reports whether a remote of the local repository is repo on
// GitHub, matched by owner and name.
func hasRemote(ctx context.Context, repo github.Repo) bool {
	out, err := execx.CommandContext(ctx, "git", "remote", "-v").Output()
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if got, ok := parseRemoteURL(fields[1]); ok &&
			strings.EqualFold(got.Owner, repo.Owner) && strings.EqualFold(got.Name, repo.Name) {
			return true
		}
	}
	return false
}

// parseRemoteURL returns the owner and name of a remote's URL, such as
// https://github.com/owner/repo.git or git@github.com:owner/repo.git, on
// any host. A local path isn't one.
func parseRemoteURL(remote string) (github.Repo, bool) {
	var p string
	if strings.Contains(remote, "://") {
		u, err := url.Parse(remote)
		if err != nil {
			return github.Repo{}, false
		}
		p = u.Path
	} else if host, rest, ok := strings.Cut(remote, ":"); ok && len(host) > 1 && !strings.Contains(host, "/") {
		// scp-like: [user@]host:owner/repo. One letter is a Windows drive
		// (C:/owner/repo.git), a local path, as git also takes it.
		p = rest
	} else {
		return github.Repo{}, false
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	owner, name, ok := strings.Cut(p, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return github.Repo{}, false
	}
	return github.Repo{Owner: owner, Name: name}, true
}

// ReviewDiffParams controls which diff GetReviewDiff fetches.
type ReviewDiffParams struct {
	pr         string
	branch     string
	limit      DiffLimit
	commitHash string
	stagedOnly bool
	withBody   bool
	since      string
	sinceBase  string
}

func PRDiff(prNumber string) ReviewDiffParams {
	return ReviewDiffParams{pr: prNumber}
}

func BranchDiff(branch string) ReviewDiffParams {
	return ReviewDiffParams{branch: branch}
}

// WithLimit returns a copy of the params with limit applied to the diff.
// Every source is cut the same way, after the whole diff is fetched.
func (p ReviewDiffParams) WithLimit(limit DiffLimit) ReviewDiffParams {
	p.limit = limit
	return p
}

// WithPRDescription includes the PR body in the review context.
// Only has effect when used with PRDiff.
func (p ReviewDiffParams) WithPRDescription() ReviewDiffParams {
	p.withBody = true
	return p
}

// Since returns a copy of the params that, for a pull request, diff only
// from sha, the commit an earlier review was made at, to the pull
// request's head. base is the pull request's merge base then, if known.
// When that can't be done from the local repository (sha or the head
// isn't there, sha is no longer in the pull request's history, the branch
// merged other commits since, the merge base changed, or git fails), the
// whole pull request is diffed and ReviewDiff.FullReason says why. Only has effect
// with PRDiff.
func (p ReviewDiffParams) Since(sha, base string) ReviewDiffParams {
	p.since, p.sinceBase = sha, base
	return p
}

func CommitDiff(hash string) ReviewDiffParams {
	return ReviewDiffParams{commitHash: hash}
}

func WorkingTreeDiff(stagedOnly bool) ReviewDiffParams {
	return ReviewDiffParams{stagedOnly: stagedOnly}
}

// BranchDiffError is returned by GetReviewDiff when a branch diff fails.
type BranchDiffError struct {
	Branch string
	Err    error
}

func (e *BranchDiffError) Error() string {
	return fmt.Sprintf("could not get diff for branch %q: %v", e.Branch, e.Err)
}

func (e *BranchDiffError) Unwrap() error { return e.Err }

// ReviewDiff holds the result of GetReviewDiff.
type ReviewDiff struct {
	Diff    string
	Stat    string
	Commits []Commit
	// ContextHeader is the branch, or the pull request's title and
	// description: the author's text, which the review reads as part of
	// the change.
	ContextHeader string
	// LeftOut are the files the change touches that .barkignore (or the
	// defaults) left out of a diff that isn't empty. The change names
	// them, so they are listed with ContextHeader (FormatLeftOut) and only
	// counted in Notes.
	LeftOut []string
	// Notes are Bark's own notes on the review, such as the Go version and
	// the scope of a diff since an earlier review. They aren't the
	// author's, so they're kept out of ContextHeader (see
	// FormatReviewNotes).
	Notes string
	// Cut says how much of the diff was kept if it was cut to fit its
	// limit; nil if the whole diff is there.
	Cut *DiffCut
	// Warnings say what the review is missing or where its diff came
	// from when that isn't the usual place, e.g. a pull request whose
	// metadata couldn't be read.
	Warnings []string
	// Since is the commit the diff starts at when it holds only what
	// changed in a pull request since an earlier review
	// (ReviewDiffParams.Since), and "" when it's the whole pull request.
	Since string
	// FullReason says why the whole pull request was diffed although an
	// earlier review recorded where to start.
	FullReason string
	// Ignored are the files the change touches, all of which .barkignore
	// (or the defaults) leaves out, when that is why Diff is empty. It is
	// nil when Diff isn't empty, when nothing changed, and for a diff
	// since an earlier review (Since).
	Ignored []string

	// uncut is the diff before the limit cut it, "" if Cut is nil (see
	// WholeDiff).
	uncut string
	// limit is the limit Diff was loaded with (see FitPrompt).
	limit DiffLimit
	// source is where NewSideFile reads files from: a revision, or a pull
	// request's head (prHead). A ReviewDiff not made by GetReviewDiff has
	// no source.
	source string
	prHead string
	// prBase is the commit the branch the pull request merges into points
	// to, if known.
	prBase string
	// prRepo is the repository the pull request is in, if known.
	prRepo github.Repo
	// elsewhere says that prRepo isn't the local repository: its head
	// commit isn't local and no remote names it (gh was given another
	// repository's URL). Its files are read from GitHub and the working
	// tree, unrelated code, isn't searched.
	elsewhere bool
	// ignore are the rules of prRepo's .barkignore when elsewhere; nil
	// means the local repository's.
	ignore *ignoreRules
	// prMergeBase is where the pull request's head branched off its base,
	// if both commits are local.
	prMergeBase string
	// prDiff is the whole pull request's diff when Diff holds only what
	// changed since an earlier review, if prMergeBase is known.
	prDiff string
	// prCommits are the whole pull request's commits then.
	prCommits []Commit
	// pathsArgs is the git command, pathspecs left out, that diffs the
	// change as Diff does, for PathsDiff; pathsUntracked says it needs new
	// files in the index (the working tree's diff). prPathsDiff is, when
	// a pull request's commits aren't local, its diff's sections the
	// ignore rules left out, and the whole diff when the limit cut it;
	// prPathsRead says GitHub's diff was read for it (a review since an
	// earlier one reads none).
	pathsArgs      []string
	pathsUntracked bool
	prPathsDiff    string
	prPathsRead    bool
	// files reads the repository's files; shared by r's copies. nil for a
	// ReviewDiff not made by GetReviewDiff, which reads with GetFileContent.
	files *fileSource
}

// fileSource is what a ReviewDiff and its copies share to read files.
type fileSource struct {
	blobs blobReader
	// headLocal caches whether the pull request's head commit is in the
	// local repository (headKnown): searchSource asks on every read and
	// search.
	headMu               sync.Mutex
	headKnown, headLocal bool
}

// readFile reads path at ref like GetFileContent: revisions and the index
// through r's git process, the working tree without a repository check
// per file.
func (r ReviewDiff) readFile(ctx context.Context, ref, path string) ([]byte, error) {
	switch {
	case r.files == nil:
		return GetFileContent(ctx, ref, path)
	case ref == "":
		root, err := RepoRoot(ctx)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(filepath.Join(root, path))
	}
	return r.files.blobs.read(ctx, ref, path)
}

// headIsLocal reports whether the pull request's head commit is in the
// local repository, asking git once per review. An answer cut short by
// ctx isn't kept: the next caller asks again.
func (r ReviewDiff) headIsLocal(ctx context.Context) bool {
	if r.files == nil {
		return HasCommit(ctx, r.prHead)
	}

	f := r.files
	f.headMu.Lock()
	defer f.headMu.Unlock()
	if f.headKnown {
		return f.headLocal
	}

	local := HasCommit(ctx, r.prHead)
	if ctx.Err() == nil {
		f.headKnown, f.headLocal = true, local
	}

	return local
}

// setDiff sets Diff to diff cut to limit, and keeps the whole of it for
// WholeDiff.
func (r *ReviewDiff) setDiff(diff string, limit DiffLimit) {
	r.limit = limit
	kept, cut := truncateDiff(diff, limit)
	r.setCut(kept, diff, cut)
}

// setCut sets Diff to diff, what cut left of whole.
func (r *ReviewDiff) setCut(diff, whole string, cut *DiffCut) {
	r.Diff, r.Cut, r.uncut = diff, cut, ""
	if cut != nil {
		r.uncut = whole
	}
}

// keepPathsDiff adds diff, the whole of Diff, to prPathsDiff: once Diff is
// cut, the files left out are in neither it nor the ignored sections.
func (r *ReviewDiff) keepPathsDiff(diff string) {
	r.prPathsDiff = diff + "\n" + r.prPathsDiff
}

// WholeDiff returns Diff as it was before the limit cut it, for what Bark
// checks itself: the limit is for what the model reads.
func (r ReviewDiff) WholeDiff() string {
	if r.uncut != "" {
		return r.uncut
	}
	return r.Diff
}

// setIgnored records the files the change touches, paths. If Diff is empty,
// all of them are ignored (Ignored). Otherwise noteLeftOut records the
// ignored ones in LeftOut and adds their count to Notes.
func (r *ReviewDiff) setIgnored(ctx context.Context, paths []string) {
	if r.Diff == "" {
		r.Ignored = paths
		return
	}
	r.noteLeftOut(ctx, paths)
}

// noteLeftOut records the ignored ones of paths, the files the change
// touches, in LeftOut and counts them in Notes, so the model knows they
// changed: it can't see a lock file in the diff and may report that a
// manifest's change isn't reflected in it. The names are the change's, not
// Bark's: GetReviewDiff lists them with ContextHeader (FormatLeftOut).
func (r *ReviewDiff) noteLeftOut(ctx context.Context, paths []string) {
	rules := r.ignoreRules(ctx)
	var left []string
	for _, p := range paths {
		if rules.matches(p) {
			left = append(left, p)
		}
	}
	if len(left) == 0 {
		return
	}

	r.LeftOut = left
	r.Notes += "## Changed but left out of the diff\n\n" +
		"Bark leaves some files out of the diff: lock files, checksums, generated files and .barkignore patterns. " +
		fmt.Sprintf("This change also touches %d of them, listed under \"Files changed but not shown\" with the change. ", len(left)) +
		"Their changes aren't shown, so the diff can't tell whether they're right or still exist; don't report one as not updated only because its changes aren't shown.\n\n"
}

// IgnoredOnly says that r's diff is empty because every file the change
// touches is one Bark ignores (Ignored), naming the first few safe names. change
// names the change with its verb, e.g. "commit abc1234 changes".
func (r ReviewDiff) IgnoredOnly(change string) string {
	return IgnoredOnly(change, r.Ignored, "review")
}

// IgnoredOnly says that a change's diff is empty because every file it
// touches (ignored) is one Bark ignores, so there's nothing to do the task
// for. It names the first three files whose names are safe to show
// (safeToName) and counts the rest: a name with a control character, an
// escape sequence or invalid UTF-8 would break the line or run in the
// user's terminal, so it is never printed. change names the change with
// its verb, e.g. "the staged changes touch"; task is e.g. "review".
func IgnoredOnly(change string, ignored []string, task string) string {
	const shown = 3

	var named []string
	for _, p := range ignored {
		if len(named) == shown {
			break
		}
		if safeToName(p) {
			named = append(named, p)
		}
	}

	files := strings.Join(named, ", ")
	switch more := len(ignored) - len(named); {
	case len(named) > 0 && more > 0:
		files += fmt.Sprintf(" and %d more", more)
	case more == 1:
		files = "1 file whose name Bark doesn't show"
	case more > 1:
		files = fmt.Sprintf("%d files whose names Bark doesn't show", more)
	}

	return fmt.Sprintf("%s only files Bark ignores (%s), so there's nothing to %s", change, files, task)
}

// CommitIgnoredOnly says that the diff a commit message is written from,
// the uncommitted changes if all or else the staged ones, is empty because
// every file it touches (ignored) is one Bark ignores.
func CommitIgnoredOnly(all bool, ignored []string) string {
	change := "the staged changes touch"
	if all {
		change = "the uncommitted changes touch"
	}
	return IgnoredOnly(change, ignored, "write a commit message for")
}

// PRHead returns the pull request's head commit the diff was made at, or ""
// if it isn't a pull request's diff or its metadata couldn't be read.
func (r ReviewDiff) PRHead() string {
	return r.prHead
}

// PRMergeBase returns the commit the pull request's head branched off its
// base at, or "" if it isn't a pull request's diff or the commits aren't
// in the local repository. It changes when the pull request is retargeted
// or rebased, not when its base branch moves on.
func (r ReviewDiff) PRMergeBase() string {
	return r.prMergeBase
}

// PRChangedPaths returns every path the pull request changes from where it
// branched off its base to its head, both sides of a rename, including the
// ones .barkignore leaves out of the diff. It needs the pull request's
// commits in the local repository: GitHub's list of a pull request's files
// can be cut short and names only the new side of a rename.
func (r ReviewDiff) PRChangedPaths(ctx context.Context) ([]string, error) {
	if r.prHead == "" || r.prMergeBase == "" {
		return nil, ErrPRCommitsMissing
	}
	out, err := execx.CommandContext(ctx, "git", "diff", "--name-only", "-z", "--no-renames", "--no-ext-diff",
		r.prMergeBase, r.prHead, "--").Output()
	if err != nil {
		return nil, fmt.Errorf("could not list the pull request's files: %w", err)
	}
	var paths []string
	for p := range strings.SplitSeq(string(out), "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// ErrPRCommitsMissing is why Bark can't list a pull request's files or
// read its base: its commits aren't in the local repository.
var ErrPRCommitsMissing = errors.New("the pull request's commits aren't in the local repository (check out with fetch-depth: 0)")

// PRBaseFile reads path (from the repository's top level) as the branch
// the pull request merges into has it now, which a pull request can't
// change; found is false if it has no such file. It reads the local commit,
// or asks GitHub when it isn't local.
func (r ReviewDiff) PRBaseFile(ctx context.Context, path string) (content []byte, found bool, err error) {
	if r.prBase == "" {
		return nil, false, errors.New("couldn't tell which commit the pull request's base branch is at")
	}
	if !HasCommit(ctx, r.prBase) {
		gh := github.New()
		content, err := gh.FileContent(ctx, r.prRepo, r.prBase, path)
		switch {
		case err != nil && strings.Contains(err.Error(), "HTTP 404"):
			// GitHub says 404 for a repository it won't show too.
			if commitErr := gh.ReadCommit(ctx, r.prRepo, r.prBase); commitErr != nil {
				return nil, false, fmt.Errorf("GitHub didn't find %s at the pull request's base, and couldn't read the base either: %w", path, commitErr)
			}
			return nil, false, nil
		case err != nil:
			return nil, false, fmt.Errorf("could not read %s at the pull request's base from GitHub: %w", path, err)
		}
		return content, true, nil
	}
	// ls-tree first, so a missing file isn't taken for one git couldn't
	// read. --full-tree: path is from the top level, wherever Bark runs.
	out, err := execx.CommandContext(ctx, "git", "ls-tree", "--full-tree", "--name-only", "-z", r.prBase, "--", path).Output()
	if err != nil {
		return nil, false, fmt.Errorf("could not look for %s at the pull request's base: %w", path, err)
	}
	if len(out) == 0 {
		return nil, false, nil
	}
	content, err = execx.CommandContext(ctx, "git", "show", r.prBase+":"+path).Output()
	if err != nil {
		return nil, false, fmt.Errorf("could not read %s at the pull request's base: %w", path, err)
	}
	return content, true, nil
}

// CommentDiff returns the diff whose lines GitHub accepts review comments
// on: the whole pull request's, which is more than Diff when Diff was cut
// to fit its limit or holds only what changed since an earlier review. It's
// empty if the whole pull request's diff is.
func (r ReviewDiff) CommentDiff() string {
	if r.Since != "" && r.prMergeBase != "" {
		return r.prDiff
	}
	return r.WholeDiff()
}

// PRCommits returns the commits of the whole pull request, which is more
// than Commits when the diff holds only what changed since an earlier
// review. Most are listed twice then, from git and from GitHub.
func (r ReviewDiff) PRCommits() []Commit {
	if r.prCommits != nil {
		return r.prCommits
	}
	return r.Commits
}

// sourceWorkingTree is the source of a working-tree diff; "" means none.
const sourceWorkingTree = "worktree"

// NewSideFile returns path as it is on the new side of the diff, so its line
// numbers match the diff's. For a pull request it reads the head commit,
// from the local repository if it has it, otherwise from GitHub.
func (r ReviewDiff) NewSideFile(ctx context.Context, path string) ([]byte, error) {
	switch {
	case r.prHead != "":
		if r.headIsLocal(ctx) {
			out, err := r.readFile(ctx, r.prHead, path)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				return out, err
			}
		}
		return ghFileContent(ctx, r.prRepo, r.prHead, path)
	case r.source == sourceWorkingTree:
		return r.readFile(ctx, "", path)
	case r.source != "":
		return r.readFile(ctx, r.source, path)
	}
	return nil, errors.New("no source for the new side of the diff")
}

// PRFileAt returns path as it was at commit, one of the pull request's, from
// the local repository if it has the commit, otherwise from GitHub.
func (r ReviewDiff) PRFileAt(ctx context.Context, commit, path string) ([]byte, error) {
	if r.prHead == "" {
		return nil, errors.New("the review isn't of a pull request")
	}
	if !IsCommitSHA(commit) {
		return nil, fmt.Errorf("invalid commit SHA %q", commit)
	}

	if HasCommit(ctx, commit) {
		return r.readFile(ctx, commit, path)
	}
	return ghFileContent(ctx, r.prRepo, commit, path)
}

// NewSideIsRemote reports whether NewSideFile reads from GitHub rather than
// the local repository: a pull request in another repository, or one whose
// head commit isn't local.
func (r ReviewDiff) NewSideIsRemote(ctx context.Context) bool {
	return r.elsewhere || (r.prHead != "" && !r.headIsLocal(ctx))
}

// InstallRoot returns the working tree's directory, where the
// repository's packages are installed (node_modules, a .venv), for
// library code: "" for a diff without a source, a pull request of another
// repository, or no repository. What is installed may be another
// commit's: library code checks versions against the head's lockfiles.
func (r ReviewDiff) InstallRoot(ctx context.Context) string {
	if r.source == "" && r.prHead == "" || r.elsewhere {
		return ""
	}
	root, err := RepoRoot(ctx)
	if err != nil {
		return ""
	}
	return root
}

// maxPathsDiff caps what PathsDiff reads: a lockfile's diff can be large.
var maxPathsDiff = 32 << 20

// PathsDiff returns the change's diff of the files pathspecs name (git
// pathspecs, such as ":(top,glob)**/yarn.lock"), ignore rules aside: the
// part of the change Diff may leave out, such as lockfiles, for code that
// reads which dependencies it changes. keep picks those files from a pull
// request diff GitHub gave, when its commits aren't local. It is the
// whole pull request's when Diff holds only what changed since an
// earlier review. ok is false when the diff couldn't be read whole: git
// failed, it is over maxPathsDiff, or there is neither a local diff nor
// GitHub's to take it from.
func (r ReviewDiff) PathsDiff(ctx context.Context, pathspecs []string, keep func(path string) bool) (diff string, ok bool) {
	if len(r.pathsArgs) == 0 {
		return pickSections(r.prPathsDiff, keep), r.prPathsRead
	}

	root, err := RepoRoot(ctx)
	if err != nil {
		return "", false
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := execx.CommandContext(ctx, "git", append(append(slices.Clone(r.pathsArgs), "--"), pathspecs...)...)
	cmd.Dir = root
	if r.pathsUntracked {
		cleanup, err := withUntrackedIndex(ctx, cmd)
		if err != nil {
			return "", false
		}
		defer cleanup()
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", false
	}
	if err := cmd.Start(); err != nil {
		return "", false
	}
	// Read no more than the cap: a diff over it is stopped, not held.
	out, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxPathsDiff)+1))
	over := len(out) > maxPathsDiff
	if over {
		cancel()
	}
	if err := cmd.Wait(); err != nil || readErr != nil || over {
		return "", false
	}
	return string(out), true
}

// pickSections returns the file sections of diff whose new path keep
// picks, or, for a rename or copy, whose old path it picks: moving a
// file away changes what it governed. Sections are split and their paths
// read as filterDiff does; one with no known new path isn't picked, nor by
// an old path that can't be decoded.
func pickSections(diff string, keep func(path string) bool) string {
	lines := strings.Split(diff, "\n")
	var out []string

	start := 0
	flush := func(end int) {
		section := lines[start:end]
		if pickedSection(section, keep) {
			out = append(out, section...)
		}
	}

	for i, line := range lines {
		if strings.HasPrefix(line, fileHeader) {
			flush(i)
			start = i
		}
	}
	flush(len(lines))

	return strings.Join(out, "\n")
}

// pickedSection reports whether keep picks a file section of a diff by its
// new path or, for a rename or copy, its old one.
func pickedSection(section []string, keep func(path string) bool) bool {
	path, ok := sectionNewPath(section)
	if !ok {
		return false
	}
	if keep(path) {
		return true
	}

	for _, line := range renameHeader(section) {
		from, ok := strings.CutPrefix(line, "rename from ")
		if !ok {
			from, ok = strings.CutPrefix(line, "copy from ")
		}
		if !ok {
			continue
		}
		from, ok = gitpath.Unquote(from)
		return ok && keep(from)
	}
	return false
}

// searchSource returns where Grep and RepoFile look: a revision, ":" for the
// index, or "" for the working tree. A pull request whose head isn't in
// the local repository is searched in the working tree, which in CI is
// the checked-out pull request, unless it's in another repository.
func (r ReviewDiff) searchSource(ctx context.Context) (string, error) {
	switch {
	case r.prHead != "":
		if r.headIsLocal(ctx) {
			return r.prHead, nil
		}
		if r.elsewhere {
			return "", r.elsewhereError()
		}
		return "", nil
	case r.source == sourceWorkingTree:
		return "", nil
	case r.source != "":
		return r.source, nil
	}
	return "", errors.New("no source for the new side of the diff")
}

// GrepEscapedWords returns, sorted, the files among those Grep would
// search that hold a run of word characters, $, \\, { and } holding \\u that
// keep accepts: the words a JavaScript file may write with escapes
// (re\\u0066resh), and the escapes in its strings. It searches every file
// as text: a NUL in a string doesn't make JavaScript binary.
func (r ReviewDiff) GrepEscapedWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error) {
	return r.grepMatches(ctx, "-a", wordBytes+`$\\{}]*\\u`+wordBytes+`$\\{}]*`, keep, globs)
}

// GrepNonASCIIWords returns, sorted, the text files among those Grep
// would search that hold a run of word characters holding one outside
// ASCII that keep accepts.
func (r ReviewDiff) GrepNonASCIIWords(ctx context.Context, keep func(word string) bool, globs ...string) ([]string, error) {
	return r.grepMatches(ctx, "-I", wordBytes+"]*[\x80-\xff]"+wordBytes+"]*", keep, globs)
}

// wordBytes opens a bracket expression of the bytes of ASCII word
// characters and of any character outside ASCII, in the C locale.
const wordBytes = "[0-9A-Za-z_\x80-\xff"

// grepMatches returns, sorted, the files where keep accepts a match of
// pattern, an extended regular expression over bytes; binary is -a or -I.
// It holds one match at a time, however many there are.
func (r ReviewDiff) grepMatches(ctx context.Context, binary, pattern string, keep func(string) bool, globs []string) ([]string, error) {
	found := map[string]bool{}
	err := r.grepEach(ctx, []string{"-o", binary, "-E", "-e", pattern}, globs, []string{"LC_ALL=C"}, nil,
		func(path, word string) {
			if !found[path] && keep(word) {
				found[path] = true
			}
		})
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// Grep returns the repository-relative paths of the files that contain word
// as a whole word, at the version of the repository the diff's new side
// belongs to, among the files matching the glob patterns (e.g. "*.go").
func (r ReviewDiff) Grep(ctx context.Context, word string, globs ...string) ([]string, error) {
	return r.grepFiles(ctx, []string{"-w", "-F"}, word, globs)
}

// ListFiles returns the text files matching the glob patterns in the
// version of the repository Grep searches: an empty file, holding no
// line, isn't one.
func (r ReviewDiff) ListFiles(ctx context.Context, globs ...string) ([]string, error) {
	return r.grepFiles(ctx, []string{"-I"}, "", globs)
}

// GrepFold is Grep ignoring case.
func (r ReviewDiff) GrepFold(ctx context.Context, word string, globs ...string) ([]string, error) {
	return r.grepFiles(ctx, []string{"-w", "-F", "-i"}, word, globs)
}

func (r ReviewDiff) grepFiles(ctx context.Context, flags []string, word string, globs []string) ([]string, error) {
	out, src, err := r.grep(ctx, append(append([]string{"-l"}, flags...), "-e", word), globs, nil, nil)
	if out == nil {
		return nil, err
	}
	var paths []string
	for path := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		paths = append(paths, trimRevision(path, src))
	}
	return paths, nil
}

// trimRevision drops the revision git grep puts before a path it found in
// src, a commit.
func trimRevision(path, src string) string {
	if src != "" && src != ":" {
		return strings.TrimPrefix(path, src+":")
	}
	return path
}

// grep runs git grep with flags (see grepCmd) and returns its output, nil
// for no match, and the source it searched (see searchSource).
func (r ReviewDiff) grep(ctx context.Context, flags, globs, env []string, stdin io.Reader) ([]byte, string, error) {
	cmd, src, err := r.grepCmd(ctx, flags, globs, env, stdin)
	if err != nil {
		return nil, "", err
	}
	out, err := cmd.Output()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return nil, src, nil // no matches
	}
	if err != nil {
		return nil, src, fmt.Errorf("git grep %q: %w", flags, err)
	}
	if len(out) == 0 {
		return nil, src, nil
	}
	return out, src, nil
}

// grepEach runs git grep -o with flags and calls each with the file and
// text of every match, reading them as git writes them. Flags must hold
// -a or -I: otherwise git notes a match in a binary file in a line of its
// own, with no NUL, which would run into the next match's path.
func (r ReviewDiff) grepEach(ctx context.Context, flags, globs, env []string, stdin io.Reader, each func(path, text string)) error {
	cmd, src, err := r.grepCmd(ctx, flags, globs, env, stdin)
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("git grep %q: %w", flags, err)
	}
	// Each match is its path, which may hold a newline but no NUL, a NUL,
	// and its text, which holds no newline, then a newline.
	out := bufio.NewReader(stdout)
	var readErr error
	for {
		path, err := out.ReadString(0)
		if err != nil {
			readErr = err
			break
		}
		text, err := out.ReadString('\n')
		if err != nil {
			readErr = err
			break
		}
		each(trimRevision(strings.TrimSuffix(path, "\x00"), src), strings.TrimSuffix(text, "\n"))
	}
	_, _ = io.Copy(io.Discard, out)
	err = cmd.Wait()
	if exitErr, ok := errors.AsType[*exec.ExitError](err); ok && exitErr.ExitCode() == 1 {
		return nil // no matches
	}
	if err != nil {
		return fmt.Errorf("git grep %q: %w", flags, err)
	}
	if readErr != io.EOF {
		return fmt.Errorf("git grep %q: reading its output: %w", flags, readErr)
	}
	return nil
}

// grepCmd returns git grep with flags, file names ended by NUL (so none
// is quoted) and output the user's configuration can't change, and the
// source it searches (see searchSource).
func (r ReviewDiff) grepCmd(ctx context.Context, flags, globs, env []string, stdin io.Reader) (*exec.Cmd, string, error) {
	src, err := r.searchSource(ctx)
	if err != nil {
		return nil, "", err
	}
	root, err := RepoRoot(ctx)
	if err != nil {
		return nil, "", err
	}

	args := append([]string{"grep", "-z", "--full-name", "--no-line-number", "--no-column", "--no-color"}, flags...)
	switch src {
	case "":
		args = append(args, "--untracked")
	case ":":
		args = append(args, "--cached")
	default:
		args = append(attrArgs(src, args...), src)
	}
	args = append(args, "--")
	args = append(args, globs...)

	cmd := execx.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	cmd.Stdin = stdin
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	return cmd, src, nil
}

// IgnoredFiles returns a check for the repository-relative paths
// .barkignore (with the defaults) leaves out of the diff. Related-code
// lookup uses it to prefer definitions outside them when a name is
// ambiguous.
func (r ReviewDiff) IgnoredFiles(ctx context.Context) func(path string) bool {
	return r.ignoreRules(ctx).matches
}

// ignoreRules returns the rules that leave files out of r's diff.
func (r ReviewDiff) ignoreRules(ctx context.Context) ignoreRules {
	if r.ignore != nil {
		return *r.ignore
	}
	return loadIgnore(ctx)
}

// elsewhereError says that a pull request in another repository has no
// local files to search.
func (r ReviewDiff) elsewhereError() error {
	return fmt.Errorf("the pull request is in %s, which isn't checked out here", r.prRepo)
}

// GrepWords is Grep for many words in one git process: it maps each word to
// the files that contain it. Words found nowhere are left out.
func (r ReviewDiff) GrepWords(ctx context.Context, words []string, globs ...string) (map[string][]string, error) {
	if len(words) == 0 {
		if _, err := r.searchSource(ctx); err != nil {
			return nil, err
		}
		return map[string][]string{}, nil
	}

	// -o prints each match after its path, -a even in a file git takes for
	// binary, as Grep finds it; patterns come from stdin.
	stdin := strings.NewReader(strings.Join(words, "\n") + "\n")
	found := map[string][]string{}
	seen := map[string]bool{}
	err := r.grepEach(ctx, []string{"-o", "-a", "-w", "-F", "-f", "-"}, globs, nil, stdin, func(path, word string) {
		if key := word + "\x00" + path; !seen[key] {
			seen[key] = true
			found[word] = append(found[word], path)
		}
	})
	if err != nil {
		return nil, err
	}
	return found, nil
}

// RepoFile reads path from the version of the repository Grep searches.
// Unlike NewSideFile it never asks GitHub, so for a pull request whose
// head isn't local, a file the pull request changes may not match the
// diff's line numbers; use NewSideFile for those. The exception is a pull
// request in another repository, which is read from GitHub at its head.
func (r ReviewDiff) RepoFile(ctx context.Context, path string) ([]byte, error) {
	if r.elsewhere {
		return r.NewSideFile(ctx, path)
	}
	src, err := r.searchSource(ctx)
	if err != nil {
		return nil, err
	}
	return r.readFile(ctx, src, path)
}

// ghFileContent reads path at commit sha from repository repo on GitHub,
// or from the current repository if repo is the zero Repo.
func ghFileContent(ctx context.Context, repo github.Repo, sha, path string) ([]byte, error) {
	out, err := github.New().FileContent(ctx, repo, sha, path)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return nil, fmt.Errorf("failed to read %s at %s from GitHub: %w: %w", path, sha, fs.ErrNotExist, err)
		}
		return nil, fmt.Errorf("failed to read %s at %s from GitHub: %w", path, sha, err)
	}
	return out, nil
}

// GetReviewDiff fetches the diff, stat, commits and context header for a review.
func GetReviewDiff(ctx context.Context, params ReviewDiffParams) (ReviewDiff, error) {
	r := ReviewDiff{files: &fileSource{}}

	switch {
	case params.pr != "":
		if err := r.loadPR(ctx, params); err != nil {
			return r, err
		}

	case params.branch != "":
		base, head, err := resolveBranchEndpoints(ctx, params.branch)
		if err != nil {
			return r, &BranchDiffError{Branch: params.branch, Err: err}
		}

		rng := base + "..." + head
		diff, err := rangeDiff(ctx, head, rng)
		if err != nil {
			return r, &BranchDiffError{Branch: params.branch, Err: err}
		}

		r.setDiff(diff, params.limit)
		r.Stat = rangeStat(ctx, head, rng)
		// Pinned to the resolved HEAD commit SHA so a later checkout or
		// branch move does not change what file reads and searches see.
		r.source = head
		r.pathsArgs = attrArgs(head, "diff", "--no-ext-diff", rng)
		r.Commits = rangeCommits(ctx, base+".."+head)
		r.setIgnored(ctx, changedPaths(execx.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", "-z", rng)))

	case params.commitHash != "":
		if !IsGitRepo() {
			return r, ErrNotAGitRepository
		}

		commit, err := resolveCommit(ctx, params.commitHash)
		if err != nil {
			return r, err
		}

		r.source = commit
		r.pathsArgs = attrArgs(commit, "show", "--format=", "--no-ext-diff", commit)
		diff, err := commitDiff(ctx, commit)
		if err != nil {
			return r, err
		}

		r.setDiff(diff, params.limit)
		r.Stat = commitStat(ctx, commit)
		r.setIgnored(ctx, changedPaths(execx.CommandContext(ctx, "git", "show", "--name-only", "--no-renames", "-z", "--format=", commit)))

	default:
		all := !params.stagedOnly
		r.source = sourceWorkingTree
		r.pathsArgs, r.pathsUntracked = []string{"diff", "--no-ext-diff", workingTreeBase(ctx)}, true
		if params.stagedOnly {
			r.source = ":"
			r.pathsArgs, r.pathsUntracked = []string{"diff", "--no-ext-diff", "--staged"}, false
		}
		diff, err := GetWorkingTreeDiff(ctx, all)
		if err != nil {
			return r, err
		}
		r.setDiff(diff, params.limit)
		r.Stat = GetWorkingTreeStat(ctx, all)
		r.setIgnored(ctx, WorkingTreePaths(ctx, all))
		branch, _ := GetCurrentBranch(ctx)
		r.ContextHeader = FormatBranchHeader(branch)
	}

	r.ContextHeader += FormatLeftOut(r.LeftOut)
	return r, nil
}

// loadPR fills r with the diff, stat, commits and context header of the
// pull request params.pr.
func (r *ReviewDiff) loadPR(ctx context.Context, params ReviewDiffParams) error {
	meta, err := GetPRMeta(ctx, params.pr)
	if err != nil {
		meta = nil
		r.Warnings = append(r.Warnings, fmt.Sprintf(
			"could not read pull request #%s's title, commits and head commit, so the review goes without them: %s",
			params.pr, oneLine(err)))
	} else {
		r.Commits = meta.Commits
		r.prHead = meta.HeadSHA
		r.prBase = meta.BaseSHA
		r.prRepo = meta.Repo
		if isElsewhere(ctx, meta.Repo, meta.HeadSHA) {
			r.elsewhere = true
			rules := r.remoteIgnore(ctx)
			r.ignore = &rules
			r.Warnings = append(r.Warnings, fmt.Sprintf(
				"the pull request is in %s, which isn't checked out here, so Bark reads its files from GitHub and goes without related code from the rest of the repository",
				meta.Repo))
		}
		withBody := *meta
		if !params.withBody {
			withBody.Body = ""
		}
		r.ContextHeader = FormatPRHeader(&withBody)
	}

	// The pull request's commits, if the local repository has them (CI
	// checks out with fetch-depth: 0). Three dots diff from the merge
	// base, as GitHub does.
	var local string
	if meta != nil && HasCommit(ctx, meta.BaseSHA) && HasCommit(ctx, meta.HeadSHA) {
		local = meta.BaseSHA + "..." + meta.HeadSHA
		r.prMergeBase = mergeBase(ctx, meta.BaseSHA, meta.HeadSHA)
		// The whole pull request's, a diff since an earlier review too.
		r.pathsArgs = attrArgs(meta.HeadSHA, "diff", "--no-ext-diff", local)
	}

	if params.since != "" {
		r.FullReason = r.loadSince(ctx, params.since, params.sinceBase, meta, params.limit)
		if r.FullReason == "" {
			return nil
		}
	}

	diff, ignored, removed, err := prDiff(ctx, params.pr, r.ignoreRules(ctx))
	if local == "" {
		r.prPathsDiff, r.prPathsRead = removed, err == nil
	}
	switch {
	case err == nil:
		r.setDiff(diff, params.limit)
		r.setIgnored(ctx, ignored)
		if local == "" && r.Cut != nil {
			r.keepPathsDiff(diff)
		}
	case local != "":
		// GitHub refuses the diff of a very large pull request.
		localDiff, localErr := rangeDiff(ctx, meta.HeadSHA, local)
		if localErr != nil {
			return fmt.Errorf("%w (the local diff of its commits failed too: %w)", err, localErr)
		}
		r.setDiff(localDiff, params.limit)
		r.setIgnored(ctx, changedPaths(execx.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", "-z", local)))
		r.Warnings = append(r.Warnings, fmt.Sprintf(
			"GitHub didn't give pull request #%s's diff (%s), so Bark reviews the local diff of its commits instead",
			params.pr, oneLine(err)))
	default:
		return err
	}

	if local != "" {
		r.Stat = rangeStat(ctx, meta.HeadSHA, local)
	}
	if r.Stat == "" && meta != nil {
		r.Stat = formatPRFileStat(meta, r.ignoreRules(ctx))
	}
	return nil
}

// loadSince fills r with what changed in the pull request of meta since
// commit since, and returns "", or returns why it can't and leaves r as it
// was.
func (r *ReviewDiff) loadSince(ctx context.Context, since, base string, meta *PRMeta, limit DiffLimit) string {
	short := since[:min(7, len(since))]
	if meta == nil {
		return "could not read the pull request's head commit"
	}
	head := meta.HeadSHA
	if r.elsewhere {
		return r.elsewhereError().Error()
	}
	if !HasCommit(ctx, head) {
		return fmt.Sprintf("the pull request's head commit %s isn't in the local repository (check out with fetch-depth: 0)", head[:min(7, len(head))])
	}
	if !HasCommit(ctx, since) {
		return fmt.Sprintf("%s, the commit the last review was made at, isn't in the local repository: it was rebased or force-pushed away, or the checkout is shallow", short)
	}
	if !IsAncestor(ctx, since, head) {
		return fmt.Sprintf("%s is no longer in the pull request's history (rebase or force-push)", short)
	}
	// A retargeted pull request (say, a stacked one whose base was merged)
	// changes more than its commits show.
	if base != "" && r.prMergeBase == "" {
		return fmt.Sprintf("could not tell whether the pull request's base changed since %s: its base commit isn't in the local repository", short)
	}
	if base != "" && r.prMergeBase != base {
		return fmt.Sprintf("the pull request's base changed since %s (retargeted at another branch)", short)
	}
	rng := since + ".." + head
	// A merge brings in the changes of another branch, usually the base,
	// which aren't the pull request's.
	merges, err := execx.CommandContext(ctx, "git", "rev-list", "--merges", "-n", "1", rng).Output()
	if err != nil {
		return fmt.Sprintf("could not list the commits since %s: %s", short, oneLine(err))
	}
	if strings.TrimSpace(string(merges)) != "" {
		return fmt.Sprintf("the branch merged other commits since %s", short)
	}
	out, err := execx.CommandContext(ctx, "git", "log", "--reverse", "-z", commitFormat, rng).Output()
	if err != nil {
		return fmt.Sprintf("could not list the commits since %s: %s", short, oneLine(err))
	}
	diff, err := rangeDiff(ctx, head, rng)
	if err != nil {
		return fmt.Sprintf("could not diff the changes since %s: %s", short, oneLine(err))
	}

	commits := parseCommits(out)

	// The whole pull request, for what looks past the new changes: which
	// lines can take comments (so its diff isn't cut), and whether any of
	// it speaks to the reviewer. A failure isn't passed over: the new
	// changes would be taken for all of it. Without a merge base there's
	// no whole diff: approval is held back anyway, as PRChangedPaths fails
	// too.
	var whole string
	all := commits
	if r.prMergeBase != "" {
		whole, err = rangeDiff(ctx, head, r.prMergeBase+".."+head)
		if err != nil {
			return fmt.Sprintf("could not diff the whole pull request: %s", oneLine(err))
		}

		out, err := execx.CommandContext(ctx, "git", "log", "--reverse", "-z", commitFormat, meta.BaseSHA+".."+head).Output()
		if err != nil {
			return fmt.Sprintf("could not list the pull request's commits: %s", oneLine(err))
		}
		all = parseCommits(out)
	}

	// GitHub may list only the first commits, and git leaves out those a
	// shallow clone lacks, so take both, even if that repeats most.
	all = slices.Concat(all, meta.Commits)

	r.setDiff(diff, limit)
	r.Since = since
	r.Commits = commits
	r.prDiff, r.prCommits = whole, all
	r.Stat = rangeStat(ctx, head, rng)
	r.Notes += fmt.Sprintf("## Scope\n\nThis diff holds only the changes since Bark's last review of this pull request, at %s; the rest of the pull request was reviewed then.\n\n", short)
	if r.Diff != "" {
		r.noteLeftOut(ctx, changedPaths(execx.CommandContext(ctx, "git", "diff", "--name-only", "--no-renames", "-z", rng)))
	}
	return ""
}

// mergeBase returns the best common ancestor of commits a and b, or "" if
// git can't find one.
func mergeBase(ctx context.Context, a, b string) string {
	out, err := execx.CommandContext(ctx, "git", "merge-base", a, b).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsAncestor reports whether commit a is an ancestor of commit b, or b
// itself.
func IsAncestor(ctx context.Context, a, b string) bool {
	return execx.CommandContext(ctx, "git", "merge-base", "--is-ancestor", a, b).Run() == nil
}

// oneLine is err's message on one line.
func oneLine(err error) string {
	return strings.Join(strings.Fields(err.Error()), " ")
}

// GetPRInfo returns the diff of a GitHub PR for its description, with its
// title and commit messages as the ContextHeader (see FormatChange). The diff
// isn't cut: the deprecated max_diff_tokens doesn't apply to it, and
// max_prompt_tokens is applied later (see prompt.FitPR).
func GetPRInfo(ctx context.Context, prNumber string) (ReviewDiff, error) {
	var r ReviewDiff
	meta, err := GetPRMeta(ctx, prNumber)
	if err != nil {
		return r, err
	}

	diff, err := GetPRDiff(ctx, prNumber)
	if err != nil {
		return r, err
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "PR #%d: %s\n", meta.Number, meta.Title)
	fmt.Fprintf(&sb, "Total Commits: %d\n", len(meta.Commits))
	sb.WriteString("Commits:\n")
	for _, c := range meta.Commits {
		fmt.Fprintf(&sb, " - %s\n", c.Message)
		if c.Body != "" {
			fmt.Fprintf(&sb, "   %s\n", c.Body)
		}
	}

	r.setDiff(diff, DiffLimit{})
	r.ContextHeader = sb.String()
	return r, nil
}

var (
	repoRootMu sync.Mutex
	// repoRoots maps a working directory to its repository's root.
	repoRoots = map[string]string{}
)

// RepoRoot returns the absolute path of the repository's top-level directory.
// Only a successful result is memoized, per working directory, so a
// transient failure (e.g. a cancelled ctx on the first call) doesn't poison
// later calls and a change of directory finds the right repository.
func RepoRoot(ctx context.Context) (string, error) {
	cwd, _ := os.Getwd()
	repoRootMu.Lock()
	defer repoRootMu.Unlock()
	if root, ok := repoRoots[cwd]; ok && cwd != "" {
		return root, nil
	}
	cmd := execx.CommandContext(ctx, "git", "rev-parse", "--show-toplevel")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("could not resolve repository root: %w", err)
	}
	root := strings.TrimSuffix(string(output), "\n")
	repoRoots[cwd] = root
	return root, nil
}

// RootPath returns where path, relative to the repository's top level, is on
// disk. Outside a repository the working directory counts as the top level,
// so path is returned as it is.
func RootPath(ctx context.Context, path string) string {
	root, err := RepoRoot(ctx)
	if err != nil {
		return path
	}

	return filepath.Join(root, path)
}

// GetFileContent returns the content of a file at a specific git ref or index.
func GetFileContent(ctx context.Context, ref string, filePath string) ([]byte, error) {
	if !IsGitRepo() {
		return nil, ErrNotAGitRepository
	}

	// If ref is empty, we read the working-tree file. Diff paths are always
	// repo-root-relative, so anchor them there rather than at the process cwd.
	if ref == "" {
		root, err := RepoRoot(ctx)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(filepath.Join(root, filePath))
	}

	// Build the git revision spec. A bare ":" means the staged/index version (":path"),
	// otherwise it's "ref:path".
	var arg string
	if ref == ":" {
		arg = ":" + filePath
	} else {
		arg = fmt.Sprintf("%s:%s", ref, filePath)
	}
	cmd := execx.CommandContext(ctx, "git", "show", arg)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](err); ok {
			msg := string(exitErr.Stderr)
			if strings.Contains(msg, "does not exist") || strings.Contains(msg, "exists on disk, but not in") {
				return nil, fmt.Errorf("%s: %w: %w", arg, fs.ErrNotExist, err)
			}
		}
		return nil, err
	}
	return out, nil
}
