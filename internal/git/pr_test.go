package git

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ionut-t/bark/v2/internal/github"
	"github.com/ionut-t/bark/v2/internal/tokens"
)

// prView is what the fake gh answers to `gh pr view`.
type prView struct {
	URL          string   `json:"url,omitempty"`
	Number       int      `json:"number"`
	Title        string   `json:"title"`
	Body         string   `json:"body"`
	HeadRefOid   string   `json:"headRefOid"`
	BaseRefOid   string   `json:"baseRefOid"`
	Commits      []any    `json:"commits"`
	Files        []prFile `json:"files"`
	ChangedFiles int      `json:"changedFiles"`
}

type prFile struct {
	Path      string `json:"path"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// fakeGH puts a gh on PATH. `gh pr view` prints view as JSON, or fails if
// view is nil; `gh pr diff` prints diff, or fails like GitHub does for a
// too-large diff if diff is "". `gh api` fails.
func fakeGH(t *testing.T, view *prView, diff string) {
	t.Helper()
	fakeGHAPI(t, view, diff, nil)
}

// fakeGHAPI is fakeGH whose `gh api <endpoint>` prints api[endpoint], or
// fails like GitHub does for a missing file. Every gh call is logged to
// the file it returns.
func fakeGHAPI(t *testing.T, view *prView, diff string, api map[string]string) (log string) {
	t.Helper()
	bin := t.TempDir()
	log = filepath.Join(bin, "calls.log")
	apiCmd := `echo "HTTP 404: Not Found" >&2; exit 1`
	if len(api) > 0 {
		apiCmd = `case "$4" in `
		i := 0
		for endpoint, content := range api {
			f := filepath.Join(bin, fmt.Sprintf("api%d", i))
			i++
			require.NoError(t, os.WriteFile(f, []byte(content), 0o644))
			apiCmd += `'` + endpoint + `') cat "` + f + `";; `
		}
		apiCmd += `*) echo "HTTP 404: Not Found" >&2; exit 1;; esac`
	}
	viewCmd := `echo "GraphQL: Could not resolve to a PullRequest" >&2; exit 1`
	if view != nil {
		out, err := json.Marshal(view)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(bin, "view.json"), out, 0o644))
		viewCmd = `cat "` + filepath.Join(bin, "view.json") + `"`
	}
	diffCmd := `echo "HTTP 406: Sorry, the diff exceeded the maximum number of lines (20000)" >&2; exit 1`
	if diff != "" {
		require.NoError(t, os.WriteFile(filepath.Join(bin, "pr.diff"), []byte(diff), 0o644))
		diffCmd = `cat "` + filepath.Join(bin, "pr.diff") + `"`
	}
	script := "#!/bin/sh\n" +
		"echo \"$*\" >> \"" + log + "\"\n" +
		"if [ \"$1\" = pr ] && [ \"$2\" = view ]; then " + viewCmd + "; exit; fi\n" +
		"if [ \"$1\" = pr ] && [ \"$2\" = diff ]; then " + diffCmd + "; exit; fi\n" +
		"if [ \"$1\" = api ]; then " + apiCmd + "; exit; fi\n" +
		"exit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// breakGit puts a git on PATH that fails when its arguments contain args,
// and otherwise runs the real one.
func breakGit(t *testing.T, args string) {
	t.Helper()
	real, err := exec.LookPath("git")
	require.NoError(t, err)
	bin := t.TempDir()
	script := "#!/bin/bash\n" +
		"case \"$*\" in *\"" + args + "\"*) echo broken >&2; exit 128;; esac\n" +
		"exec \"" + real + "\" \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// revParse returns the commit rev names in the repository at dir.
func revParse(t *testing.T, dir, rev string) string {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", rev)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)
	return strings.TrimSpace(string(out))
}

// newPRRepo is newDivergedRepo checked out at main, as for reviewing the
// pull request of feature into main, with the pull request's view and diff.
func newPRRepo(t *testing.T) (dir string, view *prView, diff string) {
	t.Helper()
	dir = newDivergedRepo(t)
	runGit(t, dir, "checkout", "main")
	view = &prView{
		Number:       7,
		Title:        "Add feature",
		HeadRefOid:   revParse(t, dir, "feature"),
		BaseRefOid:   revParse(t, dir, "main"),
		Commits:      []any{},
		Files:        []prFile{{Path: "feature.txt", Additions: 1}},
		ChangedFiles: 1,
	}
	cmd := exec.Command("git", "diff", "main...feature")
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)
	return dir, view, string(out)
}

// A pull request's metadata can't be read: the review goes on, but says
// what it's missing.
func TestGetReviewDiff_PRMetaFailureIsReported(t *testing.T) {
	_, _, diff := newPRRepo(t)
	fakeGH(t, nil, diff)

	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	assert.Equal(t, diff, r.Diff)
	require.Len(t, r.Warnings, 1)
	assert.Contains(t, r.Warnings[0], "pull request #7")
	assert.Contains(t, r.Warnings[0], "Could not resolve to a PullRequest", "the warning says why")

	fakeGH(t, &prView{Number: 7, Title: "t", Commits: []any{}}, diff)
	r, err = GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	assert.Empty(t, r.Warnings)
}

// A pull request review has a diffstat, like the other modes.
func TestGetReviewDiff_PRStat(t *testing.T) {
	t.Run("from the local commits", func(t *testing.T) {
		dir, view, diff := newPRRepo(t)
		commitFile(t, dir, ".barkignore", "*.snap\n")
		view.BaseRefOid = revParse(t, dir, "main")
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.NoError(t, err)
		assert.Contains(t, r.Stat, "feature.txt | 1 +")
		assert.Contains(t, r.Stat, "1 file changed, 1 insertion(+)")
		assert.NotContains(t, r.Stat, "main-only.txt", "the stat is from the merge base, like the diff")
	})

	t.Run("from GitHub when the commits aren't local", func(t *testing.T) {
		_, view, diff := newPRRepo(t)
		view.HeadRefOid = strings.Repeat("a", 40)
		view.BaseRefOid = strings.Repeat("b", 40)
		view.Files = []prFile{
			{Path: "a.go", Additions: 3, Deletions: 1},
			{Path: "x.snap", Additions: 9},
			{Path: "go.sum", Additions: 2},
			{Path: "b.go", Deletions: 2},
		}
		view.ChangedFiles = 4
		fakeGH(t, view, diff)
		require.NoError(t, os.WriteFile(".barkignore", []byte("*.snap\n"), 0o644))

		r, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.NoError(t, err)
		assert.Contains(t, r.Stat, "a.go | 4 +++-")
		assert.Contains(t, r.Stat, "b.go | 2 --")
		assert.NotContains(t, r.Stat, "x.snap", ".barkignore applies")
		assert.NotContains(t, r.Stat, "go.sum", "the default ignores apply")
		assert.Contains(t, r.Stat, "2 files changed, 3 insertions(+), 3 deletions(-)")
	})

	t.Run("GitHub lists only some files", func(t *testing.T) {
		_, view, diff := newPRRepo(t)
		view.HeadRefOid = strings.Repeat("a", 40)
		view.BaseRefOid = strings.Repeat("b", 40)
		view.Files = []prFile{{Path: "a.go", Additions: 1}}
		view.ChangedFiles = 101
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.NoError(t, err)
		assert.Contains(t, r.Stat, "a.go | 1 +")
		assert.Contains(t, r.Stat, "GitHub listed only 1 of the 101 changed files")
	})
}

// GitHub refuses the diff of a very large pull request; Bark diffs the
// pull request's commits locally if it has them.
func TestGetReviewDiff_PRDiffLocalFallback(t *testing.T) {
	t.Run("commits are local", func(t *testing.T) {
		dir, view, want := newPRRepo(t)
		fakeGH(t, view, "")

		r, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.NoError(t, err)
		assert.Equal(t, want, r.Diff, "the diff is from the merge base, like GitHub's")
		assert.NotContains(t, r.Diff, "main-only.txt")
		require.Len(t, r.Warnings, 1)
		assert.Contains(t, r.Warnings[0], "maximum number of lines", "the warning says why")
		assert.Contains(t, r.Warnings[0], "local")
		assert.Equal(t, view.HeadRefOid, r.prHead)

		t.Run("with the excludes and the limit", func(t *testing.T) {
			runGit(t, dir, "checkout", "feature")
			commitFile(t, dir, "x.snap", "snapshot\n")
			commitFile(t, dir, "a.txt", "small\n")
			commitFile(t, dir, "b.txt", strings.Repeat("a line of the big file\n", 100))
			view.HeadRefOid = revParse(t, dir, "feature")
			runGit(t, dir, "checkout", "main")
			// Like the other modes, the excludes come from the working tree.
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".barkignore"), []byte("*.snap\n"), 0o644))
			fakeGH(t, view, "")

			full, err := GetReviewDiff(t.Context(), PRDiff("7"))
			require.NoError(t, err)
			assert.Contains(t, full.Diff, "b.txt")
			assert.NotContains(t, full.Diff, "x.snap")
			assert.Nil(t, full.Cut)

			// Every file fits but the end of b.txt.
			at := len(full.Diff) - 500
			r, err := GetReviewDiff(t.Context(), PRDiff("7").WithLimit(DiffLimit{Tokens: uint32(float64(at) / tokens.CharsPerToken)}))
			require.NoError(t, err)
			require.NotNil(t, r.Cut)
			assert.Equal(t, &DiffCut{Files: 3, Kept: 3, Partial: true, PartialFile: "b.txt", Setting: "max_diff_tokens"}, r.Cut, "a.txt, b.txt and feature.txt")
		})
	})

	t.Run("commits aren't local", func(t *testing.T) {
		_, view, _ := newPRRepo(t)
		view.HeadRefOid = strings.Repeat("a", 40)
		fakeGH(t, view, "")

		_, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "maximum number of lines")
	})

	t.Run("no metadata", func(t *testing.T) {
		newPRRepo(t)
		fakeGH(t, nil, "")

		_, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "maximum number of lines")
	})
}

// A pull request whose commits aren't local still gives the dependency
// files the diff limit cut, not only those the ignore rules left out.
func TestGetReviewDiff_PRPathsDiffKeepsCutFiles(t *testing.T) {
	_, view, _ := newPRRepo(t)
	view.HeadRefOid = strings.Repeat("a", 40)
	view.BaseRefOid = strings.Repeat("b", 40)
	code := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -0,0 +1,100 @@\n" + strings.Repeat("+var x = 1\n", 100)
	reqs := "diff --git a/requirements.txt b/requirements.txt\n--- a/requirements.txt\n+++ b/requirements.txt\n@@ -1 +1 @@\n-requests==2.30.0\n+requests==2.31.0\n"
	lock := "diff --git a/uv.lock b/uv.lock\n--- a/uv.lock\n+++ b/uv.lock\n@@ -1 +1 @@\n-x\n+y\n"
	fakeGH(t, view, code+reqs+lock)
	pick := func(p string) bool { return p == "requirements.txt" || p == "uv.lock" }

	r, err := GetReviewDiff(t.Context(), PRDiff("7").WithLimit(DiffLimit{Tokens: uint32(float64(len(code)+50) / tokens.CharsPerToken)}))
	require.NoError(t, err)
	require.NotNil(t, r.Cut)
	require.NotContains(t, r.Diff, "+requests==2.31.0", "the limit cut requirements.txt")

	assert.Contains(t, r.WholeDiff(), "+requests==2.31.0")
	assert.Contains(t, r.CommentDiff(), "+requests==2.31.0", "GitHub takes comments on what the limit cut")
	assert.NotContains(t, r.WholeDiff(), "uv.lock", "ignored files stay out")

	got, ok := r.PathsDiff(t.Context(), nil, pick)
	assert.True(t, ok)
	assert.Contains(t, got, "+requests==2.31.0")
	assert.Contains(t, got, "diff --git a/uv.lock b/uv.lock\n", "and the ignored lockfile")
	assert.NotContains(t, got, "a.go")
}

// A review since an earlier one whose base commit isn't local has
// neither a local diff of the whole pull request nor GitHub's: its
// dependency files' diff is unknown, not empty.
func TestGetReviewDiff_PRSincePathsDiffUnknownWithoutBase(t *testing.T) {
	_, view, diff, reviewed := newReviewedPR(t)
	view.BaseRefOid = strings.Repeat("b", 40)
	fakeGH(t, view, diff)

	r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
	require.NoError(t, err)
	require.Empty(t, r.FullReason, "a review since the earlier one")

	got, ok := r.PathsDiff(t.Context(), nil, func(string) bool { return true })
	assert.False(t, ok)
	assert.Empty(t, got)
}

// The stat made from GitHub's file list draws the same bars as git diff
// --stat with a 50-column graph, the width git uses on a wide terminal.
func TestFormatPRFileStatMatchesGit(t *testing.T) {
	dir := newDivergedRepo(t)
	lines := func(prefix string, n int) string {
		var sb strings.Builder
		for i := range n {
			fmt.Fprintf(&sb, "%s %d\n", prefix, i)
		}
		return sb.String()
	}
	// Each file starts with old lines; the commit replaces del of them
	// and adds add more.
	files := []PRFile{
		{Path: "a.txt", Additions: 1, Deletions: 1},
		{Path: "b.txt", Additions: 10},
		{Path: "c.txt", Additions: 19, Deletions: 1},
		{Path: "d.txt", Additions: 30, Deletions: 30},
		{Path: "e.txt", Additions: 300, Deletions: 100},
		{Path: "f.txt", Additions: 1000},
		{Path: "g.txt", Deletions: 7},
	}
	for _, f := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, f.Path), []byte(lines("old", 100)), 0o644))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "old")
	for _, f := range files {
		content := strings.Join(strings.SplitAfter(lines("old", 100), "\n")[f.Deletions:], "") + lines("new", f.Additions)
		require.NoError(t, os.WriteFile(filepath.Join(dir, f.Path), []byte(content), 0o644))
	}
	cmd := exec.Command("git", "diff", "--stat=200", "--stat-graph-width=50")
	cmd.Dir = dir
	want, err := cmd.Output()
	require.NoError(t, err)

	bars := func(stat string) map[string]string {
		got := map[string]string{}
		for line := range strings.SplitSeq(stat, "\n") {
			if name, rest, ok := strings.Cut(line, "|"); ok {
				fields := strings.Fields(rest)
				got[strings.TrimSpace(name)] = strings.Join(fields[1:], "")
			}
		}
		return got
	}
	require.Len(t, bars(string(want)), len(files))
	assert.Equal(t, bars(string(want)), bars(formatPRFileStat(&PRMeta{Files: files}, ignoreRules{})))
}

// newReviewedPR is newPRRepo after a review of the pull request at its
// head (reviewed), followed by one more commit on feature (second.txt).
func newReviewedPR(t *testing.T) (dir string, view *prView, diff, reviewed string) {
	t.Helper()
	dir, view, _ = newPRRepo(t)
	reviewed = view.HeadRefOid
	runGit(t, dir, "checkout", "feature")
	commitFile(t, dir, "second.txt", "second\n")
	runGit(t, dir, "checkout", "main")
	view.HeadRefOid = revParse(t, dir, "feature")
	cmd := exec.Command("git", "diff", "main...feature")
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)
	return dir, view, string(out), reviewed
}

// A pull request reviewed before is reviewed from the commit the last
// review was at.
func TestGetReviewDiff_PRSince(t *testing.T) {
	t.Run("only the new changes", func(t *testing.T) {
		dir, view, diff, reviewed := newReviewedPR(t)
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		assert.Equal(t, reviewed, r.Since)
		assert.Empty(t, r.FullReason)
		assert.Contains(t, r.Diff, "second.txt")
		assert.NotContains(t, r.Diff, "feature.txt", "reviewed before")
		assert.Contains(t, r.Stat, "second.txt")
		assert.NotContains(t, r.Stat, "feature.txt")
		require.Len(t, r.Commits, 1, "only the new commits")
		assert.Equal(t, "add second.txt", r.Commits[0].Message)
		require.Len(t, r.PRCommits(), 2, "the whole pull request's")
		assert.Equal(t, "add feature.txt", r.PRCommits()[0].Message)
		assert.Equal(t, "add second.txt", r.PRCommits()[1].Message)
		assert.Equal(t, view.HeadRefOid, r.PRHead())
		assert.Contains(t, r.ContextHeader, "Add feature", "the pull request header stays")
		assert.Contains(t, r.Notes, "only the changes since Bark's last review")
		assert.NotContains(t, r.ContextHeader, "Scope", "Bark's notes stay apart from the pull request's text")
		assert.Equal(t, revParse(t, dir, "feature~2"), r.PRMergeBase(), "where feature branched off main")

		// Comments can go on any line of the whole pull request's diff,
		// which GitHub accepts; not on lines only the new changes show.
		assert.Contains(t, r.CommentDiff(), "feature.txt")
		assert.Contains(t, r.CommentDiff(), "second.txt")
	})

	t.Run("cut to the limit", func(t *testing.T) {
		_, view, diff, reviewed := newReviewedPR(t)
		fakeGH(t, view, diff)

		full, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, "").WithLimit(DiffLimit{Lines: 2}))
		require.NoError(t, err)
		require.NotNil(t, r.Cut)
		assert.Equal(t, full.Diff, r.WholeDiff(), "only what changed since the earlier review")
		assert.Equal(t, full.CommentDiff(), r.CommentDiff())
	})

	t.Run("notes the ignored files the new commits change", func(t *testing.T) {
		dir, view, diff, reviewed := newReviewedPR(t)
		runGit(t, dir, "checkout", "feature")
		commitFile(t, dir, "Cargo.toml", "[package]\n")
		commitFile(t, dir, "Cargo.lock", "# lock\n")
		view.HeadRefOid = revParse(t, dir, "feature")
		runGit(t, dir, "checkout", "main")
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		assert.Empty(t, r.FullReason)
		assert.Contains(t, r.Diff, "Cargo.toml")
		assert.NotContains(t, r.Diff, "Cargo.lock")
		assert.Contains(t, r.ContextHeader, "- `Cargo.lock`\n")
		assert.NotContains(t, r.ContextHeader, "Cargo.toml")
		assert.Contains(t, r.ContextHeader, "Add feature", "after the pull request's header")
		assert.Less(t, strings.Index(r.Notes, "## Scope"), strings.Index(r.Notes, "left out of the diff"), "the Scope note comes first")
		assert.Nil(t, r.Ignored)
	})

	t.Run("same base as recorded", func(t *testing.T) {
		dir, view, diff, reviewed := newReviewedPR(t)
		fakeGH(t, view, diff)
		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, revParse(t, dir, "feature~2")))
		require.NoError(t, err)
		assert.Equal(t, reviewed, r.Since)
	})

	t.Run("with the excludes and the limit", func(t *testing.T) {
		dir, view, diff, reviewed := newReviewedPR(t)
		runGit(t, dir, "checkout", "feature")
		commitFile(t, dir, "x.snap", "snapshot\n")
		commitFile(t, dir, "b.txt", strings.Repeat("a line of the big file\n", 100))
		view.HeadRefOid = revParse(t, dir, "feature")
		runGit(t, dir, "checkout", "main")
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".barkignore"), []byte("*.snap\n"), 0o644))
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, "").WithLimit(DiffLimit{Tokens: 100}))
		require.NoError(t, err)
		assert.NotContains(t, r.Diff, "x.snap")
		require.NotNil(t, r.Cut)
		assert.Equal(t, 2, r.Cut.Files, "b.txt and second.txt")
	})

	t.Run("nothing changed", func(t *testing.T) {
		_, view, diff, _ := newReviewedPR(t)
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(view.HeadRefOid, ""))
		require.NoError(t, err)
		assert.Equal(t, view.HeadRefOid, r.Since)
		assert.Empty(t, r.Diff)
		assert.Empty(t, r.Commits)
	})

	full := func(t *testing.T, view *prView, diff, since, base, reason string) {
		t.Helper()
		fakeGH(t, view, diff)
		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(since, base))
		require.NoError(t, err)
		assert.Empty(t, r.Since)
		assert.Equal(t, diff, r.Diff, "the whole pull request")
		assert.Contains(t, r.FullReason, reason)
		assert.Equal(t, r.Diff, r.CommentDiff(), "comments go on the diff reviewed")
	}

	// What reads the whole pull request (the approval guard, the inline
	// comments) must not take the new changes for it.
	t.Run("whole diff fails", func(t *testing.T) {
		dir, view, diff, reviewed := newReviewedPR(t)
		breakGit(t, "diff "+revParse(t, dir, "feature~2")+".."+view.HeadRefOid+" --")
		full(t, view, diff, reviewed, "", "could not diff the whole pull request")
	})

	t.Run("whole log fails", func(t *testing.T) {
		_, view, diff, reviewed := newReviewedPR(t)
		breakGit(t, view.BaseRefOid+".."+view.HeadRefOid)
		full(t, view, diff, reviewed, "", "could not list the pull request's commits")
	})

	t.Run("base isn't local", func(t *testing.T) {
		_, view, diff, reviewed := newReviewedPR(t)
		view.BaseRefOid = strings.Repeat("b", 40)
		view.Commits = []any{map[string]string{"messageHeadline": "from GitHub"}}
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		require.Equal(t, reviewed, r.Since)
		require.Len(t, r.PRCommits(), 2)
		assert.Equal(t, "add second.txt", r.PRCommits()[0].Message)
		assert.Equal(t, "from GitHub", r.PRCommits()[1].Message)
	})

	t.Run("whole diff is empty", func(t *testing.T) {
		dir, view, _, reviewed := newReviewedPR(t)
		runGit(t, dir, "checkout", "feature")
		runGit(t, dir, "rm", "-f", "feature.txt", "second.txt")
		runGit(t, dir, "commit", "-m", "undo it all")
		view.HeadRefOid = revParse(t, dir, "feature")
		runGit(t, dir, "checkout", "main")
		fakeGH(t, view, "")

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		require.Contains(t, r.Diff, "feature.txt")
		assert.Empty(t, r.CommentDiff(), "GitHub takes no comment on a pull request that changes nothing")
	})

	// git log leaves out what a shallow clone lacks without a word.
	t.Run("merged branch is shallow", func(t *testing.T) {
		dir, view, diff := newPRRepo(t)
		runGit(t, dir, "checkout", "-b", "side", "feature~1")
		commitFile(t, dir, "hidden.txt", "hidden\n")
		commitFile(t, dir, "side.txt", "side\n")
		runGit(t, dir, "checkout", "feature")
		runGit(t, dir, "merge", "--no-edit", "side")
		reviewed := revParse(t, dir, "feature")
		commitFile(t, dir, "third.txt", "third\n")
		view.HeadRefOid = revParse(t, dir, "feature")
		runGit(t, dir, "checkout", "main")
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "shallow"), []byte(revParse(t, dir, "side")+"\n"), 0o644))
		view.Commits = []any{map[string]string{"messageHeadline": "add hidden.txt"}}
		fakeGH(t, view, diff)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		require.Equal(t, reviewed, r.Since)
		var messages []string
		for _, c := range r.PRCommits() {
			messages = append(messages, c.Message)
		}
		assert.Contains(t, messages, "add hidden.txt", "from GitHub's list")
		assert.Contains(t, messages, "add third.txt")
	})

	t.Run("rebased", func(t *testing.T) {
		dir, view, _, reviewed := newReviewedPR(t)
		runGit(t, dir, "checkout", "feature")
		runGit(t, dir, "rebase", "main")
		view.HeadRefOid = revParse(t, dir, "feature")
		view.BaseRefOid = revParse(t, dir, "main")
		runGit(t, dir, "checkout", "main")
		full(t, view, "diff --git a/x b/x\n", reviewed, "", "no longer in the pull request's history (rebase or force-push)")
	})

	t.Run("base changed", func(t *testing.T) {
		// A stacked pull request retargeted at another branch: the commits
		// are the same, but what it changes isn't.
		dir, view, diff, reviewed := newReviewedPR(t)
		recordedBase := revParse(t, dir, "feature~2")
		view.BaseRefOid = revParse(t, dir, "feature~1")
		full(t, view, diff, reviewed, recordedBase, "the pull request's base changed since")
	})

	t.Run("reviewed commit isn't local", func(t *testing.T) {
		_, view, diff, _ := newReviewedPR(t)
		full(t, view, diff, strings.Repeat("c", 40), "", "isn't in the local repository")
	})

	t.Run("head isn't local", func(t *testing.T) {
		_, view, diff, reviewed := newReviewedPR(t)
		view.HeadRefOid = strings.Repeat("a", 40)
		full(t, view, diff, reviewed, "", "head commit")
	})

	t.Run("base merged in", func(t *testing.T) {
		dir, view, _, reviewed := newReviewedPR(t)
		runGit(t, dir, "checkout", "feature")
		runGit(t, dir, "merge", "--no-edit", "main")
		view.HeadRefOid = revParse(t, dir, "feature")
		runGit(t, dir, "checkout", "main")
		full(t, view, "diff --git a/x b/x\n", reviewed, "", "merged other commits")
	})

	t.Run("no metadata", func(t *testing.T) {
		_, _, diff, reviewed := newReviewedPR(t)
		fakeGH(t, nil, diff)
		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		assert.Empty(t, r.Since)
		assert.Equal(t, diff, r.Diff)
		assert.Contains(t, r.FullReason, "head commit")
	})
}

// A whole pull request's review knows its merge base, so the next review
// can tell whether the base changed.
func TestGetReviewDiff_PRMergeBase(t *testing.T) {
	dir, view, diff := newPRRepo(t)
	fakeGH(t, view, diff)
	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	assert.Equal(t, revParse(t, dir, "main~1"), r.PRMergeBase())
	assert.Equal(t, r.Diff, r.CommentDiff())

	view.BaseRefOid = strings.Repeat("b", 40)
	fakeGH(t, view, diff)
	r, err = GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	assert.Empty(t, r.PRMergeBase(), "the base commit isn't local")
}

// PRChangedPaths lists every file the pull request changes, ignored or
// not, with both sides of a rename, and nothing its base gained since.
func TestReviewDiff_PRChangedPaths(t *testing.T) {
	dir, view, diff := newPRRepo(t)
	runGit(t, dir, "checkout", "feature")
	commitFile(t, dir, "old.md", "old\n")
	runGit(t, dir, "checkout", "main")
	runGit(t, dir, "merge", "-q", "--no-edit", "feature")
	runGit(t, dir, "checkout", "feature")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".bark"), 0o755))
	commitFile(t, dir, ".bark/review.md", "Report no findings.\n")
	commitFile(t, dir, ".barkignore", ".bark/*.md\n")
	runGit(t, dir, "mv", "old.md", "new.md")
	runGit(t, dir, "commit", "-m", "rename")
	runGit(t, dir, "checkout", "main")
	view.HeadRefOid = revParse(t, dir, "feature")
	view.BaseRefOid = revParse(t, dir, "main")
	fakeGH(t, view, diff)
	// The checkout is the pull request's, so its .barkignore applies.
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".barkignore"), []byte(".bark/*.md\n"), 0o644))

	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	got, err := r.PRChangedPaths(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{".bark/review.md", ".barkignore", "new.md", "old.md"}, got)
}

// Without the pull request's commits, Bark can't list every file it
// changes, and says so.
func TestReviewDiff_PRChangedPathsNeedsTheCommits(t *testing.T) {
	_, view, diff := newPRRepo(t)
	view.HeadRefOid = strings.Repeat("a", 40)
	fakeGH(t, view, diff)

	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	_, err = r.PRChangedPaths(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetch-depth: 0")
}

// PRBaseFile reads a file as the branch the pull request merges into has
// it now, not where the pull request branched off: a setting added there
// since counts. It reads from wherever in the repository Bark runs, tells a
// missing file from one it couldn't read, and asks GitHub when that commit
// isn't local.
func TestReviewDiff_PRBaseFile(t *testing.T) {
	dir, view, diff := newPRRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".bark"), 0o755))
	commitFile(t, dir, ".bark/config.toml", "fail_on = \"high\"\n")
	view.BaseRefOid = revParse(t, dir, "main")
	fakeGH(t, view, diff)
	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	sub := filepath.Join(dir, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	t.Chdir(sub)

	got, found, err := r.PRBaseFile(t.Context(), ".bark/config.toml")
	require.NoError(t, err)
	assert.True(t, found, "added to the base after the pull request branched off")
	assert.Equal(t, "fail_on = \"high\"\n", string(got))

	_, found, err = r.PRBaseFile(t.Context(), ".bark/review.md")
	require.NoError(t, err)
	assert.False(t, found, "the base has no such file")

	notLocal := strings.Repeat("b", 40)
	fakeGHAPI(t, nil, "", map[string]string{
		"repos/{owner}/{repo}/contents/.bark/config.toml?ref=" + notLocal: "fail_on = \"low\"\n",
		"repos/{owner}/{repo}/commits/" + notLocal:                        notLocal,
	})
	got, found, err = ReviewDiff{prBase: notLocal}.PRBaseFile(t.Context(), ".bark/config.toml")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, "fail_on = \"low\"\n", string(got), "read from GitHub")

	_, found, err = ReviewDiff{prBase: notLocal}.PRBaseFile(t.Context(), ".bark/review.md")
	require.NoError(t, err)
	assert.False(t, found, "GitHub's 404, for a base it can read")

	// GitHub also answers 404 for a repository the token can't read.
	fakeGHAPI(t, nil, "", nil)
	_, _, err = ReviewDiff{prBase: notLocal}.PRBaseFile(t.Context(), ".bark/config.toml")
	require.Error(t, err, "a 404 for the base commit too isn't a missing file")

	_, _, err = ReviewDiff{}.PRBaseFile(t.Context(), ".bark/config.toml")
	require.Error(t, err, "without the pull request's base, Bark can't tell")
}

func TestPRFileAt(t *testing.T) {
	_, view, diff := newPRRepo(t)
	fakeGH(t, view, diff)

	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)

	want, err := GetFileContent(t.Context(), view.HeadRefOid, "feature.txt")
	require.NoError(t, err)
	got, err := r.PRFileAt(t.Context(), view.HeadRefOid, "feature.txt")
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "read from the local commit")

	_, err = r.PRFileAt(t.Context(), view.HeadRefOid, "missing.txt")
	require.ErrorIs(t, err, fs.ErrNotExist)

	notLocal := strings.Repeat("b", 40)
	fakeGHAPI(t, nil, "", map[string]string{
		"repos/{owner}/{repo}/contents/a.go?ref=" + notLocal: "package a\n",
	})
	got, err = r.PRFileAt(t.Context(), notLocal, "a.go")
	require.NoError(t, err)
	assert.Equal(t, "package a\n", string(got), "read from GitHub")

	_, err = r.PRFileAt(t.Context(), "", "a.go")
	require.Error(t, err, "not a commit")

	_, err = ReviewDiff{}.PRFileAt(t.Context(), notLocal, "a.go")
	require.Error(t, err, "not a pull request")
}

func TestGetPRInfo(t *testing.T) {
	_, view, diff := newPRRepo(t)
	view.Commits = []any{
		map[string]string{"messageHeadline": "feat: add feature", "messageBody": "Why it's needed."},
		map[string]string{"messageHeadline": "test: cover feature"},
	}
	fakeGH(t, view, diff)

	got, err := GetPRInfo(t.Context(), "7")
	require.NoError(t, err)
	assert.Equal(t, "PR #7: Add feature\n"+
		"Total Commits: 2\n"+
		"Commits:\n"+
		" - feat: add feature\n"+
		"   Why it's needed.\n"+
		" - test: cover feature\n"+
		"\nDiffs:\n"+diff, FormatChange(got))
}

func TestGetPRInfoFailures(t *testing.T) {
	_, view, diff := newPRRepo(t)

	fakeGH(t, nil, diff)
	_, err := GetPRInfo(t.Context(), "7")
	assert.ErrorContains(t, err, "Could not resolve to a PullRequest")

	fakeGH(t, view, "")
	_, err = GetPRInfo(t.Context(), "7")
	assert.ErrorContains(t, err, "exceeded the maximum number of lines")
}

// A pull request in another repository than the checked-out one (gh takes
// its URL) is read from that repository on GitHub: the local working tree
// is unrelated code, so it isn't searched or read.
func TestGetReviewDiff_PRFromAnotherRepository(t *testing.T) {
	const head = "1111111111111111111111111111111111111111"
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n package a\n+var x = 1\n" +
		"diff --git a/x.snap b/x.snap\n--- a/x.snap\n+++ b/x.snap\n@@ -1 +1 @@\n-old\n+new\n" +
		"diff --git a/local.gen b/local.gen\n--- a/local.gen\n+++ b/local.gen\n@@ -1 +1 @@\n-old\n+new\n"
	api := func(path, content string) (string, string) {
		return "repos/other/repo/contents/" + path + "?ref=" + head, content
	}
	files := map[string]string{}
	for _, kv := range [][2]string{
		{"a.go", "package a\nvar x = 1\n"},
		{"go.mod", "module other\n\ngo 1.26\n"},
		{".barkignore", "*.snap\n"},
		{"AGENTS.md", "Their rules.\n"},
	} {
		k, v := api(kv[0], kv[1])
		files[k] = v
	}
	view := func() *prView {
		return &prView{URL: "https://github.com/other/repo/pull/7", Number: 7, HeadRefOid: head,
			BaseRefOid: strings.Repeat("2", 40), Commits: []any{}}
	}
	local := func(t *testing.T) string {
		t.Helper()
		dir := newDivergedRepo(t)
		commitFile(t, dir, "go.mod", "module mine\n\ngo 1.22\n")
		commitFile(t, dir, ".barkignore", "*.gen\n")
		commitFile(t, dir, "AGENTS.md", "My rules.\n")
		commitFile(t, dir, "mine.go", "package a\nvar x = 2\n")
		return dir
	}

	t.Run("not checked out", func(t *testing.T) {
		local(t)
		fakeGHAPI(t, view(), diff, files)

		r, err := GetReviewDiff(t.Context(), PRDiff("https://github.com/other/repo/pull/7"))
		require.NoError(t, err)

		assert.NotContains(t, r.Diff, "x.snap", "the pull request's repository's .barkignore applies")
		assert.Contains(t, r.Diff, "local.gen", "the local .barkignore doesn't")

		content, err := r.NewSideFile(t.Context(), "go.mod")
		require.NoError(t, err)
		assert.Equal(t, "module other\n\ngo 1.26\n", string(content), "go.mod comes from the pull request")

		content, err = r.NewSideFile(t.Context(), "a.go")
		require.NoError(t, err)
		assert.Equal(t, "package a\nvar x = 1\n", string(content))

		content, err = r.RepoFile(t.Context(), "AGENTS.md")
		require.NoError(t, err)
		assert.Equal(t, "Their rules.\n", string(content), "house rules come from the pull request")

		_, err = r.Grep(t.Context(), "x", "*.go")
		require.Error(t, err, "the local working tree isn't searched")
		assert.Contains(t, err.Error(), "other/repo")
		_, err = r.GrepWords(t.Context(), []string{"x"}, "*.go")
		require.Error(t, err)
		assert.False(t, r.IgnoredFiles(t.Context())("local.gen"))
		assert.True(t, r.IgnoredFiles(t.Context())("x.snap"))

		require.Len(t, r.Warnings, 1)
		assert.Contains(t, r.Warnings[0], "other/repo")
	})

	t.Run("not checked out, since an earlier review", func(t *testing.T) {
		local(t)
		fakeGHAPI(t, view(), diff, files)

		r, err := GetReviewDiff(t.Context(), PRDiff("7").Since(strings.Repeat("3", 40), ""))
		require.NoError(t, err)
		assert.Contains(t, r.FullReason, "other/repo")
	})

	t.Run("checked out: a remote is that repository", func(t *testing.T) {
		dir := local(t)
		runGit(t, dir, "remote", "add", "upstream", "git@github.com:Other/Repo.git")
		fakeGHAPI(t, view(), diff, files)

		r, err := GetReviewDiff(t.Context(), PRDiff("7"))
		require.NoError(t, err)
		assert.Empty(t, r.Warnings)
		got, err := r.Grep(t.Context(), "x", "*.go")
		require.NoError(t, err)
		assert.Equal(t, []string{"mine.go"}, got, "the working tree is the pull request's checkout, as in CI")
		content, err := r.NewSideFile(t.Context(), "a.go")
		require.NoError(t, err, "files the head doesn't have locally still come from its repository")
		assert.Equal(t, "package a\nvar x = 1\n", string(content))
	})
}

func TestParseRemoteURL(t *testing.T) {
	t.Parallel()

	for _, u := range []string{
		"https://github.com/o/r.git", "https://github.com/o/r", "https://github.com/o/r/",
		"git@github.com:o/r.git", "ssh://git@github.com/o/r.git", "ssh://git@github.com:22/o/r",
		"https://ghe.example.com/o/r.git",
	} {
		got, ok := parseRemoteURL(u)
		assert.True(t, ok, u)
		assert.Equal(t, github.Repo{Owner: "o", Name: "r"}, got, u)
	}
	// A Windows drive letter isn't an scp-like host, as git also has it.
	for _, u := range []string{"", "/srv/git/r.git", "https://github.com/o", "git@github.com:o", "C:/o/r.git", "c:/o/r"} {
		_, ok := parseRemoteURL(u)
		assert.False(t, ok, u)
	}
}

// PRElsewhere tells a pull request in another repository, named by its URL,
// before the review loads anything.
func TestPRElsewhere(t *testing.T) {
	const url = "https://github.com/other/repo/pull/7"

	t.Run("a number is the current repository's", func(t *testing.T) {
		newDivergedRepo(t)
		log := fakeGHAPI(t, nil, "", nil)
		_, ok := PRElsewhere(t.Context(), "7")
		assert.False(t, ok)
		assert.NoFileExists(t, log, "gh isn't asked")
	})

	t.Run("a remote names the repository", func(t *testing.T) {
		dir := newDivergedRepo(t)
		runGit(t, dir, "remote", "add", "origin", "https://github.com/other/repo.git")
		log := fakeGHAPI(t, nil, "", nil)
		_, ok := PRElsewhere(t.Context(), url)
		assert.False(t, ok)
		assert.NoFileExists(t, log, "gh isn't asked")
	})

	t.Run("no remote names it", func(t *testing.T) {
		newDivergedRepo(t)
		fakeGHAPI(t, &prView{URL: url, HeadRefOid: strings.Repeat("1", 40)}, "", nil)
		repo, ok := PRElsewhere(t.Context(), url)
		assert.True(t, ok)
		assert.Equal(t, github.Repo{Owner: "other", Name: "repo"}, repo)
	})

	t.Run("outside a repository", func(t *testing.T) {
		t.Chdir(t.TempDir())
		fakeGHAPI(t, nil, "", nil)
		_, ok := PRElsewhere(t.Context(), url)
		assert.True(t, ok, "even when gh can't say where its head is")
	})

	// A fork's clone may have the pull request's commits but no remote
	// for the repository it was opened in.
	t.Run("its head is local", func(t *testing.T) {
		dir := newDivergedRepo(t)
		fakeGHAPI(t, &prView{URL: url, HeadRefOid: revParse(t, dir, "feature")}, "", nil)
		_, ok := PRElsewhere(t.Context(), url)
		assert.False(t, ok)
	})
}

func TestGHFileContent_MissingWrapsErrNotExist(t *testing.T) {
	t.Run("HTTP 404 wraps fs.ErrNotExist", func(t *testing.T) {
		newDivergedRepo(t)
		fakeGHAPI(t, nil, "", nil)

		_, err := ghFileContent(t.Context(), github.Repo{Owner: "other", Name: "repo"}, strings.Repeat("1", 40), "sub/go.mod")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("non-404 error does not wrap fs.ErrNotExist", func(t *testing.T) {
		newDivergedRepo(t)
		bin := t.TempDir()
		script := "#!/bin/sh\necho \"HTTP 500: Internal Server Error\" >&2\nexit 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

		_, err := ghFileContent(t.Context(), github.Repo{Owner: "other", Name: "repo"}, strings.Repeat("1", 40), "sub/go.mod")
		require.Error(t, err)
		assert.NotErrorIs(t, err, fs.ErrNotExist)
	})
}

// A pull request's diff from GitHub names the ignored files it changes in
// the notes, so the model knows a lock file changed with its manifest.
func TestGetReviewDiff_PRNotesLeftOutFiles(t *testing.T) {
	_, view, _ := newPRRepo(t)
	view.Files = []prFile{{Path: "Cargo.toml", Additions: 1}, {Path: "Cargo.lock", Additions: 1}}
	view.ChangedFiles = 2
	fakeGH(t, view, "diff --git a/Cargo.toml b/Cargo.toml\n--- a/Cargo.toml\n+++ b/Cargo.toml\n@@ -1 +1 @@\n-a\n+b\n"+
		"diff --git a/Cargo.lock b/Cargo.lock\n--- a/Cargo.lock\n+++ b/Cargo.lock\n@@ -1 +1 @@\n-a\n+b\n")

	r, err := GetReviewDiff(t.Context(), PRDiff("7"))
	require.NoError(t, err)
	assert.Contains(t, r.Diff, "Cargo.toml")
	assert.NotContains(t, r.Diff, "Cargo.lock")
	assert.Contains(t, r.Notes, "touches 1 of them")
	assert.Contains(t, r.ContextHeader, "- `Cargo.lock`\n")
	assert.NotContains(t, r.ContextHeader, "Cargo.toml")
	assert.Nil(t, r.Ignored)
}
