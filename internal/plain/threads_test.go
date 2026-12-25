package plain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/check"
	"github.com/ionut-t/bark/v2/internal/findings"
	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/ionut-t/bark/v2/internal/git/gittest"
	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const postedOn = "c0ffee1234567890c0ffee1234567890c0ffee12"

func openThread(id, file string, line int) prreview.Thread {
	return prreview.Thread{ID: id, Point: findings.Finding{File: file, Line: line, EndLine: line + 1, Title: id, Commit: postedOn}}
}

// Only threads whose code changed since they were posted are checked: an
// untouched point can't have been fixed there.
func TestChangedThreads(t *testing.T) {
	t.Parallel()

	threads := []prreview.Thread{
		openThread("changed", "a.go", 10),
		openThread("untouched", "a.go", 20),
		openThread("missing commit", "b.go", 5),
		openThread("unreadable", "c.go", 5),
	}
	code := threadCode{
		span: func(commit, path string, start, end int) (int, int, bool, error) {
			assert.Equal(t, postedOn, commit)
			switch {
			case path == "b.go":
				return 0, 0, false, errors.New("commit isn't in the local repository: c0ffee1")
			case start == 20:
				return 22, 23, false, nil
			}
			return start + 2, end + 5, true, nil
		},
		file: func(commit, path string) ([]byte, error) {
			if path == "c.go" {
				return nil, errors.New("gone")
			}
			return []byte("old " + path), nil
		},
	}
	var w strings.Builder
	kept, toCheck := changedThreads(&w, threads, code)

	assert.Equal(t, []prreview.Thread{threads[0]}, kept)
	assert.Equal(t, []check.Thread{{
		ID:      threads[0].ID,
		Point:   threads[0].Point,
		Line:    12,
		EndLine: 16,
		Before:  "old a.go",
	}}, toCheck)
	assert.Equal(t, "bark: left unchecked: \"untouched\": its code didn't change, and this run's diff doesn't start at or after the commit it was raised on\n"+
		"bark: warning: couldn't compare 2 open thread(s) with the code now, so they're left open: "+
		"commit isn't in the local repository: c0ffee1\ngone\n", w.String())
}

// A thread whose code didn't change may have been fixed elsewhere: it is
// checked against the diff when the diff starts at or after the commit it
// was raised on, newest first, up to maxElsewhereThreads. Only the picked
// threads' files are read, each once; a thread whose file can't be read
// makes room for the next.
func TestChangedThreadsFixedElsewhere(t *testing.T) {
	t.Parallel()

	changed := openThread("changed", "a.go", 10)
	again := openThread("changed again", "a.go", 30)
	threads := []prreview.Thread{changed, again}
	// Thread i is on file i.go; the newest, maxElsewhereThreads+2, can't
	// be read.
	n := maxElsewhereThreads + 3
	for i := range n {
		th := openThread(fmt.Sprintf("untouched %d", i), fmt.Sprintf("%d.go", i), 20)
		th.Comment = int64(100 + i)
		threads = append(threads, th)
	}
	older := openThread("older than the diff", "b.go", 20)
	older.Point.Commit = "0ld"
	threads = append(threads, older)

	unreadable := fmt.Sprintf("%d.go", n-1)
	reads := map[string]int{}
	code := threadCode{
		span: func(commit, path string, start, end int) (int, int, bool, error) {
			if path == "a.go" {
				return start, end, true, nil
			}
			return start + 1, end + 1, false, nil
		},
		file: func(commit, path string) ([]byte, error) {
			reads[path]++
			if path == unreadable {
				return nil, errors.New("gone")
			}
			return []byte("old " + path), nil
		},
		startsAfter: func(commit string) bool { return commit == postedOn },
	}
	var w strings.Builder
	kept, toCheck := changedThreads(&w, threads, code)

	require.Len(t, kept, 2+maxElsewhereThreads)
	require.Len(t, toCheck, len(kept))
	assert.Equal(t, []prreview.Thread{changed, again}, kept[:2])
	assert.False(t, toCheck[0].Elsewhere)
	assert.True(t, toCheck[0].DiffIsNew, "the diff starts after it was raised")
	for i, th := range kept[2:] {
		want := int64(100 + n - 2 - i)
		assert.Equal(t, want, th.Comment, "newest readable first")
		assert.Equal(t, check.Thread{
			ID:        th.ID,
			Point:     th.Point,
			Line:      21,
			EndLine:   22,
			Before:    "old " + th.Point.File,
			Elsewhere: true,
			DiffIsNew: true,
		}, toCheck[i+2])
	}
	assert.Equal(t, 1, reads["a.go"], "a file is read once for threads sharing it")
	assert.Equal(t, 1, reads[unreadable])
	assert.Zero(t, reads["0.go"], "threads over the cap aren't read")
	assert.Zero(t, reads["b.go"], "threads the diff doesn't start after aren't read")
	assert.Equal(t,
		"bark: left unchecked: \"untouched 1\": its code didn't change, and only 10 such threads are checked per run\n"+
			"bark: left unchecked: \"untouched 0\": its code didn't change, and only 10 such threads are checked per run\n"+
			"bark: left unchecked: \"older than the diff\": its code didn't change, and this run's diff doesn't start at or after the commit it was raised on\n"+
			"bark: warning: couldn't compare 1 open thread(s) with the code now, so they're left open: gone\n",
		w.String())
}

func TestFixedThreads(t *testing.T) {
	t.Parallel()

	threads := []prreview.Thread{openThread("a", "a.go", 1), openThread("b", "a.go", 5), openThread("c", "a.go", 9)}
	got := fixedThreads(threads, map[int]string{2: "Third.", 0: "First."})
	assert.Equal(t, []prreview.Fixed{{Thread: threads[0], Reason: "First."}, {Thread: threads[2], Reason: "Third."}}, got)
}

// Threads on the same file and commit fail the same way; the warning
// counts them all but says why once.
func TestChangedThreadsSameErrorOnce(t *testing.T) {
	t.Parallel()

	code := threadCode{span: func(string, string, int, int) (int, int, bool, error) {
		return 0, 0, false, errors.New("commit isn't in the local repository: c0ffee1")
	}}
	var w strings.Builder
	kept, _ := changedThreads(&w, []prreview.Thread{openThread("a", "a.go", 1), openThread("b", "a.go", 9)}, code)
	assert.Empty(t, kept)
	assert.Equal(t, "bark: warning: couldn't compare 2 open thread(s) with the code now, so they're left open: "+
		"commit isn't in the local repository: c0ffee1\n", w.String())
}

// After the check, the run says how many threads it found fixed and why
// each other one stays open, one line each, in order.
func TestThreadSummary(t *testing.T) {
	t.Parallel()

	threads := []check.Thread{
		{Point: findings.Finding{Title: "Nil map"}},
		{Point: findings.Finding{Title: "Non-atomic"}},
		{Point: findings.Finding{Title: "Ellipsis"}},
	}
	var out bytes.Buffer
	threadSummary(&out, threads, check.Result{
		Fixed: map[int]string{0: "Checked now."},
		Open: map[int]string{
			2: "the check gave no verdict",
			1: "Resolving and replying\n  are still two calls. " + strings.Repeat("x", 400),
		},
	})
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, 3)
	assert.Equal(t, "bark: the check found 1 of 3 open thread(s) fixed", lines[0])
	assert.True(t, strings.HasPrefix(lines[1], `bark: left open: "Non-atomic": Resolving and replying are still two calls. xxx`), lines[1])
	assert.True(t, strings.HasSuffix(lines[1], "x…"), "a long reason is cut")
	assert.Less(t, len(lines[1]), 360)
	assert.Equal(t, `bark: left open: "Ellipsis": the check gave no verdict`, lines[2])
}

func TestLineMapsCachesLookups(t *testing.T) {
	t.Chdir(t.TempDir())
	maps := newLineMaps("HEAD")

	_, err1 := maps.get(postedOn, "a.go")
	require.Error(t, err1)
	_, err2 := maps.get(postedOn, "a.go")
	assert.Same(t, err1, err2, "the failed lookup is kept, not repeated")
	assert.Len(t, maps.lookups, 1)
}

func TestThreadsToCheckSkips(t *testing.T) {
	threads := []prreview.Thread{openThread("t1", "a.go", 3)}

	tests := []struct {
		name     string
		hist     prreview.History
		checking bool
		head     string
		out      string
	}{
		{
			name:     "threads couldn't be read",
			hist:     prreview.History{ThreadsErr: errors.New("no access"), Threads: threads},
			checking: true, head: "abc",
			out: "bark: warning: no access; fixed threads won't be resolved\n",
		},
		{name: "no open threads", hist: prreview.History{}, checking: true, head: "abc"},
		{
			name: "check is off",
			hist: prreview.History{Threads: threads}, head: "abc",
			out: "bark: fixed threads aren't resolved without Bark's check (--check)\n",
		},
		{name: "head unknown", hist: prreview.History{Threads: threads}, checking: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var w bytes.Buffer
			kept, toCheck := threadsToCheck(&w, tt.hist, tt.checking, tt.head, "", newLineMaps(tt.head))
			assert.Nil(t, kept)
			assert.Nil(t, toCheck)
			assert.Equal(t, tt.out, w.String())
		})
	}
}

func TestThreadCodeAtFailsOutsideARepo(t *testing.T) {
	t.Chdir(t.TempDir())
	code := threadCodeAt(newLineMaps("HEAD"), "")

	_, _, _, err := code.span(postedOn, "a.go", 1, 2)
	assert.Error(t, err)
	_, err = code.file(postedOn, "a.go")
	assert.Error(t, err)
	assert.False(t, code.startsAfter(postedOn), "a diff of the whole pull request starts after no thread")
	assert.False(t, threadCodeAt(newLineMaps("HEAD"), postedOn).startsAfter(postedOn), "nothing is known outside a repository")
}

func TestResolveFixed(t *testing.T) {
	var w bytes.Buffer
	assert.Nil(t, resolveFixed(&w, nil, "abc"))
	assert.Empty(t, w.String(), "nothing fixed says nothing")

	failingGHOnPath(t)
	fixed := []prreview.Fixed{{Thread: openThread("t1", "a.go", 3), Reason: "done"}}
	got := resolveFixed(&w, fixed, "abcdef1234")
	assert.Empty(t, got)
	assert.Contains(t, w.String(), "bark: warning: couldn't resolve 1 fixed thread(s):")
}

// The lines of the check's answer Bark couldn't read are shown, cut short,
// so a CI log says what the model sent without BARK_DEBUG.
func TestUnreadableSummary(t *testing.T) {
	t.Parallel()

	var b strings.Builder
	unreadableSummary(&b, nil)
	assert.Empty(t, b.String())

	long := `{"thread":1,"evidence":"` + strings.Repeat("x", 400) + `"}`
	unreadableSummary(&b, []string{`{"thread":1,"evidence":"Cut(r, ":")"}`, long, "{a}", "{b}"})
	assert.Equal(t, `bark: the check's answer had a line Bark couldn't read as JSON: {"thread":1,"evidence":"Cut(r, ":")"}`+"\n"+
		`bark: the check's answer had a line Bark couldn't read as JSON: `+long[:maxUnreadableLine]+"…\n"+
		"bark: the check's answer had a line Bark couldn't read as JSON: {a}\n"+
		"bark: and 1 more line it couldn't read\n", b.String())
}

// runGitCmd runs git in dir and fails the test on error.
func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)

	return strings.TrimSpace(string(out))
}

func fileRemoteURL(dir string) string {
	p := filepath.ToSlash(dir)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}

	return (&url.URL{Scheme: "file", Path: p}).String()
}

// newRebasedRepo sets up a bare "remote" with a commit no branch points to
// (simulating a force-push after a rebase) and a fresh clone checked out at the
// rebased head. It chdirs into the clone and returns the orphaned commit SHA,
// the new head SHA, and the remote URL.
func newRebasedRepo(t *testing.T) (orphaned, head, remoteURL string) {
	t.Helper()

	gittest.IsolateConfig(t)
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	clone := filepath.Join(root, "clone")

	runGitCmd(t, root, "init", "--bare", "-b", "main", remote)
	runGitCmd(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")

	remoteURL = fileRemoteURL(remote)
	runGitCmd(t, root, "clone", remoteURL, work)

	writeCommit := func(files map[string]string, msg string) string {
		for name, content := range files {
			full := filepath.Join(work, filepath.FromSlash(name))
			require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
			require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
			runGitCmd(t, work, "add", name)
		}
		runGitCmd(t, work, "commit", "-m", msg)
		return runGitCmd(t, work, "rev-parse", "HEAD")
	}

	writeCommit(map[string]string{
		"a.go": "package p\n\nfunc a() int { return 0 }\n",
		"b.go": "package p\n\nfunc b() int { return 0 }\n",
	}, "init")
	runGitCmd(t, work, "push", "-u", "origin", "main")

	// Push a PR commit that Bark reviews.
	runGitCmd(t, work, "checkout", "-b", "pr")
	orphaned = writeCommit(map[string]string{
		"a.go": "package p\n\nfunc a() int { return 1 }\n",
		"b.go": "package p\n\nfunc b() int { return 2 }\n",
	}, "before rebase")
	runGitCmd(t, work, "push", "-u", "origin", "pr")

	// Rebase / rewrite the branch and force-push: a.go is fixed, b.go only shifts down by one line.
	runGitCmd(t, work, "reset", "--hard", "main")
	head = writeCommit(map[string]string{
		"a.go": "package p\n\nfunc a() int { return 42 }\n",
		"b.go": "// shifted\npackage p\n\nfunc b() int { return 2 }\n",
	}, "after rebase")
	runGitCmd(t, work, "push", "--force", "origin", "pr")

	// Fresh full clone (like CI with fetch-depth: 0) does not have orphaned.
	runGitCmd(t, root, "clone", "-b", "pr", remoteURL, clone)
	t.Chdir(clone)

	return orphaned, head, remoteURL
}

// newTwoCommitRebasedRepo sets up a bare remote with two pre-rebase commits
// (older -> newer) orphaned by a force-push and chdirs into a fresh clone at
// the rebased head.
func newTwoCommitRebasedRepo(t *testing.T) (older, newer, head string) {
	t.Helper()

	gittest.IsolateConfig(t)
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	work := filepath.Join(root, "work")
	clone := filepath.Join(root, "clone")

	runGitCmd(t, root, "init", "--bare", "-b", "main", remote)
	runGitCmd(t, remote, "config", "uploadpack.allowAnySHA1InWant", "true")

	remoteURL := fileRemoteURL(remote)
	runGitCmd(t, root, "clone", remoteURL, work)

	writeCommit := func(name, content, msg string) string {
		full := filepath.Join(work, filepath.FromSlash(name))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
		runGitCmd(t, work, "add", name)
		runGitCmd(t, work, "commit", "-m", msg)
		return runGitCmd(t, work, "rev-parse", "HEAD")
	}

	writeCommit("a.go", "package p\n\nfunc a() int { return 0 }\n", "init")
	runGitCmd(t, work, "push", "-u", "origin", "main")

	// Two pre-rebase commits: older -> newer, both orphaned after force-push.
	runGitCmd(t, work, "checkout", "-b", "pr")
	older = writeCommit("a.go", "package p\n\nfunc a() int { return 1 }\n", "first review")
	newer = writeCommit("b.go", "package p\n\nfunc b() int { return 1 }\n", "second review")
	runGitCmd(t, work, "push", "-u", "origin", "pr")

	runGitCmd(t, work, "reset", "--hard", "main")
	writeCommit("a.go", "package p\n\nfunc a() int { return 42 }\n", "rebased a")
	head = writeCommit("b.go", "package p\n\nfunc b() int { return 2 }\n", "rebased b")
	runGitCmd(t, work, "push", "--force", "origin", "pr")

	runGitCmd(t, root, "clone", "-b", "pr", remoteURL, clone)
	t.Chdir(clone)

	return older, newer, head
}

func TestLineMapsFetchesMissingCommit(t *testing.T) {
	t.Run("fetches orphaned commit for threads and dismissed points", func(t *testing.T) {
		orphaned, head, _ := newRebasedRepo(t)

		// Confirm the commit is genuinely missing before lineMaps runs.
		_, err := git.GetLineMap(t.Context(), orphaned, head, "a.go")
		require.ErrorIs(t, err, git.ErrCommitMissing)

		maps := newLineMaps(head)
		threads := []prreview.Thread{
			{
				ID:      "t-changed",
				Comment: 10,
				Point: findings.Finding{
					File:    "a.go",
					Line:    3,
					EndLine: 3,
					Title:   "wrong return",
					Commit:  orphaned,
				},
			},
			{
				ID:      "t-unchanged",
				Comment: 11,
				Point: findings.Finding{
					File:    "b.go",
					Line:    3,
					EndLine: 3,
					Title:   "still there",
					Commit:  orphaned,
				},
			},
		}

		var w strings.Builder
		kept, toCheck := threadsToCheck(&w, prreview.History{Threads: threads}, true, head, "", maps)

		require.Len(t, kept, 1)
		assert.Equal(t, "t-changed", kept[0].ID)
		require.Len(t, toCheck, 1)
		assert.Equal(t, "package p\n\nfunc a() int { return 1 }\n", toCheck[0].Before)
		assert.Contains(t, w.String(), "bark: fetching 1 missing commit(s) from origin\n")
		assert.NotContains(t, w.String(), "warning:")

		// Dismissed-point matching uses the same lineMaps and maps the shifted line in b.go
		// without printing a second fetch progress message.
		prior := []findings.Finding{
			{
				File:      "b.go",
				Line:      3,
				EndLine:   3,
				Title:     "still there",
				Commit:    orphaned,
				Dismissed: "👎 from o",
			},
		}
		fs := []findings.Finding{
			{
				File: "b.go",
				Line: 4,
			},
		}

		var dismissW strings.Builder
		maps.fetchMissing(t.Context(), &dismissW, prreview.DismissedCommits(fs, prior))
		assert.Empty(t, dismissW.String())

		mapper := lineMapper(maps)
		start, end, ok, err := mapper(orphaned, "b.go", 3, 3)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, [2]int{4, 4}, [2]int{start, end})
	})

	t.Run("fetches orphaned commit for dismissed points only for files in fs", func(t *testing.T) {
		orphaned, head, _ := newRebasedRepo(t)
		unrelatedSHA := strings.Repeat("d", 40)

		prior := []findings.Finding{
			{
				File:      "b.go",
				Line:      3,
				EndLine:   3,
				Title:     "still there",
				Commit:    orphaned,
				Dismissed: "👎 from o",
			},
			{
				File:      "untouched.go",
				Line:      1,
				EndLine:   1,
				Title:     "other file",
				Commit:    unrelatedSHA,
				Dismissed: "👎 from o",
			},
		}
		fs := []findings.Finding{
			{
				File:     "b.go",
				Line:     4,
				EndLine:  4,
				Severity: findings.Medium,
				Title:    "rephrased",
			},
		}

		var w strings.Builder
		maps := newLineMaps(head)
		maps.fetchMissing(t.Context(), &w, prreview.DismissedCommits(fs, prior))
		got := sameLinesHint(&w, prior, lineMapper(maps))(fs)

		assert.Equal(t, map[int]findings.Finding{0: prior[0]}, got)
		assert.Equal(t, "bark: fetching 1 missing commit(s) from origin\n", w.String())
		assert.NotContains(t, maps.fetched, unrelatedSHA, "dismissed findings on unrelated files must not be fetched")
	})

	t.Run("fetches each missing commit at most once", func(t *testing.T) {
		orphaned, head, remoteURL := newRebasedRepo(t)

		// Break origin so the first fetch fails.
		runGitCmd(t, ".", "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))

		var w strings.Builder
		maps := newLineMaps(head)
		maps.fetchMissing(t.Context(), &w, []string{orphaned})
		assert.Equal(t, "bark: fetching 1 missing commit(s) from origin\n", w.String())

		_, err1 := maps.get(orphaned, "a.go")
		require.ErrorIs(t, err1, git.ErrCommitMissing)
		assert.ErrorContains(t, err1, "failed to fetch commit")

		// Restore origin; calling fetchMissing again for the same commit must neither
		// print progress nor retry the fetch, while still reporting the recorded reason.
		runGitCmd(t, ".", "remote", "set-url", "origin", remoteURL)
		w.Reset()
		maps.fetchMissing(t.Context(), &w, []string{orphaned})
		assert.Empty(t, w.String())

		_, err2 := maps.get(orphaned, "b.go")
		require.ErrorIs(t, err2, git.ErrCommitMissing)
		assert.ErrorContains(t, err2, "failed to fetch commit")

		// And repeating the same (commit, path) returns the cached error.
		_, err3 := maps.get(orphaned, "a.go")
		assert.Same(t, err1, err3)
		assert.False(t, git.HasCommit(t.Context(), orphaned))
	})

	t.Run("fetches newest commit first so its ancestor is available for earlier threads", func(t *testing.T) {
		older, newer, head := newTwoCommitRebasedRepo(t)

		// Fetching older directly fails, while fetching newer succeeds and brings older in.
		var fetchedOrder []string
		maps := newLineMaps(head)
		maps.fetch = func(ctx context.Context, sha string) error {
			fetchedOrder = append(fetchedOrder, sha)
			if sha == older {
				return errors.New("older commit unavailable directly")
			}

			return git.FetchCommit(ctx, sha)
		}

		threads := []prreview.Thread{
			{
				ID:      "t-older",
				Comment: 10,
				Point: findings.Finding{
					File:    "a.go",
					Line:    3,
					EndLine: 3,
					Title:   "older point",
					Commit:  older,
				},
			},
			{
				ID:      "t-newer",
				Comment: 20,
				Point: findings.Finding{
					File:    "b.go",
					Line:    3,
					EndLine: 3,
					Title:   "newer point",
					Commit:  newer,
				},
			},
		}

		var w strings.Builder
		kept, toCheck := threadsToCheck(&w, prreview.History{Threads: threads}, true, head, "", maps)

		require.Len(t, kept, 2)
		require.Len(t, toCheck, 2)
		assert.Equal(t, "t-older", kept[0].ID)
		assert.Equal(t, "t-newer", kept[1].ID)
		assert.Equal(t, []string{newer}, fetchedOrder, "fetching newer first brings older in without fetching older")
		assert.Equal(t, "bark: fetching 2 missing commit(s) from origin\n", w.String())

		// Ancestor brought in by newer is recorded as fetched so later phases skip it.
		err, recorded := maps.fetched[older]
		assert.True(t, recorded)
		assert.NoError(t, err)
	})

	t.Run("does not fetch when commit is already local", func(t *testing.T) {
		_, head, _ := newRebasedRepo(t)
		runGitCmd(t, ".", "remote", "remove", "origin")

		var w strings.Builder
		maps := newLineMaps(head)
		maps.fetchMissing(t.Context(), &w, []string{head})
		assert.Empty(t, w.String())
		assert.Empty(t, maps.fetched)

		_, err := maps.get(head, "a.go")
		require.NoError(t, err)

		// When commit is local and head is missing, commit must not be fetched.
		missingHead := newLineMaps(strings.Repeat("c", 40))
		missingHead.fetchMissing(t.Context(), &w, []string{head})
		assert.Empty(t, w.String())
		assert.Empty(t, missingHead.fetched)

		_, err = missingHead.get(head, "a.go")
		require.ErrorIs(t, err, git.ErrCommitMissing)
	})

	t.Run("leaves threads open with warning when fetch fails", func(t *testing.T) {
		orphaned, head, _ := newRebasedRepo(t)

		t.Run("commit missing on remote", func(t *testing.T) {
			gcSHA := strings.Repeat("a", 40)
			threads := []prreview.Thread{
				{
					ID: "t-gc",
					Point: findings.Finding{
						File:    "a.go",
						Line:    3,
						EndLine: 3,
						Title:   "gc commit",
						Commit:  gcSHA,
					},
				},
			}

			var w strings.Builder
			kept, toCheck := threadsToCheck(&w, prreview.History{Threads: threads}, true, head, "", newLineMaps(head))

			assert.Empty(t, kept)
			assert.Empty(t, toCheck)
			assert.Contains(t, w.String(), "bark: fetching 1 missing commit(s) from origin\n")
			assert.Contains(t, w.String(), "bark: warning: couldn't compare 1 open thread(s) with the code now, so they're left open:")
			assert.Contains(t, w.String(), git.ErrCommitMissing.Error())
			assert.Contains(t, w.String(), "failed to fetch commit")
		})

		t.Run("no remote", func(t *testing.T) {
			runGitCmd(t, ".", "remote", "remove", "origin")

			threads := []prreview.Thread{
				{
					ID: "t-noremote",
					Point: findings.Finding{
						File:    "a.go",
						Line:    3,
						EndLine: 3,
						Title:   "no remote",
						Commit:  orphaned,
					},
				},
			}

			var w strings.Builder
			kept, toCheck := threadsToCheck(&w, prreview.History{Threads: threads}, true, head, "", newLineMaps(head))

			assert.Empty(t, kept)
			assert.Empty(t, toCheck)
			assert.Contains(t, w.String(), "bark: fetching 1 missing commit(s) from origin\n")
			assert.Contains(t, w.String(), "bark: warning: couldn't compare 1 open thread(s) with the code now, so they're left open:")
			assert.Contains(t, w.String(), git.ErrCommitMissing.Error())
			assert.Contains(t, w.String(), "remote origin is not configured")
		})
	})

	t.Run("clears stale ErrCommitMissing cache when a later phase fetches an ancestor", func(t *testing.T) {
		older, newer, head := newTwoCommitRebasedRepo(t)

		// Phase 1: fetching older fails and maps.get caches ErrCommitMissing.
		maps := newLineMaps(head)
		maps.fetch = func(ctx context.Context, sha string) error {
			if sha == older {
				return errors.New("older commit unavailable directly")
			}

			return git.FetchCommit(ctx, sha)
		}

		maps.fetchMissing(t.Context(), nil, []string{older})
		_, err := maps.get(older, "a.go")
		require.ErrorIs(t, err, git.ErrCommitMissing)

		// Phase 2 (e.g. dismissed points): fetching newer brings older in as an ancestor
		// and clears the stale ErrCommitMissing entry from l.lookups.
		maps.fetchMissing(t.Context(), nil, []string{newer})

		m, err := maps.get(older, "a.go")
		require.NoError(t, err)
		_, _, ok := m.Map(3, 3)
		assert.False(t, ok)
	})

	t.Run("stops fetching remaining commits and later phases on ErrNoOrigin or timeout", func(t *testing.T) {
		_, head, _ := newRebasedRepo(t)
		c1 := strings.Repeat("1", 40)
		c2 := strings.Repeat("2", 40)
		c3 := strings.Repeat("3", 40)

		t.Run("ErrNoOrigin", func(t *testing.T) {
			calls := 0
			maps := newLineMaps(head)
			maps.fetch = func(_ context.Context, _ string) error {
				calls++
				return fmt.Errorf("failed to fetch commit: %w", git.ErrNoOrigin)
			}

			var w strings.Builder
			maps.fetchMissing(t.Context(), &w, []string{c1, c2})
			assert.Equal(t, 1, calls, "must stop after first ErrNoOrigin")

			// A later phase with a brand-new commit must not fetch again or print progress.
			w.Reset()
			maps.fetchMissing(t.Context(), &w, []string{c3})
			assert.Equal(t, 1, calls, "subsequent phase must not retry after ErrNoOrigin")
			assert.Empty(t, w.String())

			_, err2 := maps.get(c2, "a.go")
			require.ErrorIs(t, err2, git.ErrCommitMissing)
			assert.ErrorContains(t, err2, git.ErrNoOrigin.Error())

			_, err3 := maps.get(c3, "a.go")
			require.ErrorIs(t, err3, git.ErrCommitMissing)
			assert.ErrorContains(t, err3, git.ErrNoOrigin.Error())
		})

		t.Run("timeout", func(t *testing.T) {
			calls := 0
			maps := newLineMaps(head)
			maps.fetch = func(_ context.Context, _ string) error {
				calls++
				return fmt.Errorf("failed to fetch commit: %w", context.DeadlineExceeded)
			}

			var w strings.Builder
			maps.fetchMissing(t.Context(), &w, []string{c1, c2})
			assert.Equal(t, 1, calls, "must stop after first timeout")

			// A later phase with a brand-new commit must not fetch again or print progress.
			w.Reset()
			maps.fetchMissing(t.Context(), &w, []string{c3})
			assert.Equal(t, 1, calls, "subsequent phase must not retry after timeout")
			assert.Empty(t, w.String())

			_, err2 := maps.get(c2, "a.go")
			require.ErrorIs(t, err2, git.ErrCommitMissing)
			assert.ErrorContains(t, err2, context.DeadlineExceeded.Error())

			_, err3 := maps.get(c3, "a.go")
			require.ErrorIs(t, err3, git.ErrCommitMissing)
			assert.ErrorContains(t, err3, context.DeadlineExceeded.Error())
		})

		t.Run("per-fetch context deadline expires", func(t *testing.T) {
			calls := 0
			maps := newLineMaps(head)
			maps.fetchTimeout = 10 * time.Millisecond
			maps.totalTimeout = time.Second
			maps.fetch = func(ctx context.Context, _ string) error {
				calls++
				<-ctx.Done()
				// Return a non-DeadlineExceeded error to verify ctxErr != nil is what stops the loop.
				return errors.New("killed by deadline")
			}

			var w strings.Builder
			maps.fetchMissing(t.Context(), &w, []string{c1, c2})
			assert.Equal(t, 1, calls, "must stop once fetchCtx expires")

			_, err2 := maps.get(c2, "a.go")
			require.ErrorIs(t, err2, git.ErrCommitMissing)
			assert.ErrorContains(t, err2, context.DeadlineExceeded.Error())
		})

		t.Run("total fetch budget bounds fetch deadline and stops before next commit", func(t *testing.T) {
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()

			calls := 0
			maps := newLineMaps(head)
			maps.fetchTimeout = time.Hour
			maps.totalTimeout = time.Minute
			maps.fetch = func(ctx context.Context, _ string) error {
				calls++
				deadline, ok := ctx.Deadline()
				require.True(t, ok, "fetch context must inherit totalTimeout deadline")
				assert.LessOrEqual(t, time.Until(deadline), maps.totalTimeout)
				assert.Greater(t, time.Until(deadline), time.Duration(0))
				cancel()
				return nil
			}

			var w strings.Builder
			maps.fetchMissing(parent, &w, []string{c1, c2})
			assert.Equal(t, 1, calls, "must stop when totalCtx ends between commits")

			_, err2 := maps.get(c2, "a.go")
			require.ErrorIs(t, err2, git.ErrCommitMissing)
			assert.ErrorContains(t, err2, context.Canceled.Error())
		})
	})

	t.Run("fetchMissing skips invalid SHAs and accepts nil writer", func(t *testing.T) {
		orphaned, head, _ := newRebasedRepo(t)

		var w strings.Builder
		maps := newLineMaps(head)
		maps.fetchMissing(t.Context(), &w, []string{"", "abc1234", "HEAD:main"})
		assert.Empty(t, w.String())
		assert.Empty(t, maps.fetched)

		// Actually exercises w == nil when fetching a missing commit.
		maps.fetchMissing(t.Context(), nil, []string{orphaned})
		assert.True(t, git.HasCommit(t.Context(), orphaned))
	})
}

// The lines a thread is on are compared with real history: a repeat gets a
// reply when they changed, and not when only the rest of the file did.
func TestReplyStillThereOnRepeats(t *testing.T) {
	log := fakeGH(t)
	posted, head := replyRepo(t)

	point := findings.Finding{
		File:     "a.go",
		Line:     2,
		Title:    "Nil map",
		Commit:   posted,
		Severity: findings.Low,
	}
	untouched := findings.Finding{
		File:     "a.go",
		Line:     5,
		Title:    "Leak",
		Commit:   posted,
		Severity: findings.Low,
	}
	hist := prreview.History{
		Findings: []findings.Finding{point, untouched},
		Threads:  []prreview.Thread{{ID: "T1", Comment: 1, Point: point}, {ID: "T2", Comment: 2, Point: untouched}},
	}
	events := []findings.Event{
		{Finding: &findings.Finding{
			File:         "a.go",
			Line:         2,
			Title:        "Again",
			RaisedBefore: "Nil map",
			Repeats:      &point,
		}},
		{Finding: &findings.Finding{
			File:         "a.go",
			Line:         5,
			Title:        "Again too",
			RaisedBefore: "Leak",
			Repeats:      &untouched,
		}},
	}

	var w strings.Builder
	got := replyStillThere(&w, prreview.ReplyParams{
		Events:  events,
		Scope:   prreview.Scope{Head: head},
		History: hist,
	}, newLineMaps(head))

	assert.True(t, got.NoReview)
	assert.True(t, got.Events[0].Finding.Replied)
	assert.False(t, got.Events[1].Finding.Replied)
	assert.Equal(t, "bark: replied on 1 earlier thread(s) whose point is still there: \"Nil map\"\n", w.String())
	calls, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Contains(t, string(calls), "/comments/1/replies")
	assert.NotContains(t, string(calls), "/comments/2/replies")
}

// replyRepo makes a repository of a.go and changes its line 2, returning the
// commits before and after. The test runs in it.
func replyRepo(t *testing.T) (posted, head string) {
	t.Helper()
	gittest.IsolateConfig(t)
	dir := t.TempDir()
	t.Chdir(dir)
	runGitCmd(t, dir, "init", "-b", "main")
	runGitCmd(t, dir, "config", "user.email", "t@example.com")
	runGitCmd(t, dir, "config", "user.name", "t")

	commit := func(content string) string {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.go"), []byte(content), 0o644))
		runGitCmd(t, dir, "add", "a.go")
		runGitCmd(t, dir, "commit", "-m", "change")
		return strings.TrimSpace(runGitCmd(t, dir, "rev-parse", "HEAD"))
	}
	return commit("1\n2\n3\n4\n5\n"), commit("1\ntwo\n3\n4\n5\n")
}

// fakeGH puts a gh on PATH that accepts every call and logs its arguments
// to the returned file.
func fakeGH(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as gh")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "calls")
	script := "#!/bin/sh\necho \"$@\" >> '" + log + "'\n"
	require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return log
}

// The review may miss a point its check still sees in the thread's code.
func TestReplyStillThereFoundByCheck(t *testing.T) {
	log := fakeGH(t)
	posted, head := replyRepo(t)
	thread := prreview.Thread{
		ID:      "T1",
		Comment: 1,
		Point: findings.Finding{
			File:     "a.go",
			Line:     2,
			Title:    "Nil map",
			Commit:   posted,
			Severity: findings.Low,
		},
	}

	var w strings.Builder
	got := replyStillThere(&w, prreview.ReplyParams{
		Events:  []findings.Event{{Verdict: "Fine."}},
		Scope:   prreview.Scope{Head: head},
		History: prreview.History{Threads: []prreview.Thread{thread}},
		Still:   stillThreads([]prreview.Thread{{ID: "T0"}, thread}, map[int]check.Still{1: {Reason: "m is written."}}),
	}, newLineMaps(head))

	assert.True(t, got.NoReview)
	assert.Equal(t, "bark: replied on 1 earlier thread(s) whose point is still there: \"Nil map\"\n", w.String())
	calls, err := os.ReadFile(log)
	require.NoError(t, err)
	assert.Contains(t, string(calls), "/comments/1/replies")
}

func TestStillApproval(t *testing.T) {
	t.Parallel()

	still := func(point, now findings.Severity) []prreview.Still {
		return []prreview.Still{{Thread: prreview.Thread{Point: findings.Finding{Severity: point}}, Severity: now}}
	}
	tests := []struct {
		name  string
		still []prreview.Still
		want  bool
	}{
		{name: "none", want: true},
		{name: "below", still: still(findings.Low, findings.Low), want: true},
		{name: "raised at it", still: still(findings.High, ""), want: false},
		{name: "worse now", still: still(findings.Low, findings.High), want: false},
		{name: "milder now", still: still(findings.High, findings.Low), want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ok, why := stillApproval(tt.still, findings.Medium)
			assert.Equal(t, tt.want, ok)
			assert.Equal(t, tt.want, why == "")
		})
	}
}
