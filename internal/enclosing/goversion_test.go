package enclosing

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingRepo struct {
	fakeRepo
	reads map[string]int
}

func (c *countingRepo) NewSideFile(ctx context.Context, p string) ([]byte, error) {
	c.count(p)
	return c.fakeRepo.NewSideFile(ctx, p)
}

func (c *countingRepo) RepoFile(ctx context.Context, p string) ([]byte, error) {
	c.count(p)
	return c.fakeRepo.RepoFile(ctx, p)
}

func (c *countingRepo) count(p string) {
	if c.reads == nil {
		c.reads = map[string]int{}
	}
	c.reads[p]++
}

func (c *countingRepo) totalReads() int {
	total := 0
	for _, n := range c.reads {
		total += n
	}
	return total
}

func TestGoVersionNote_Wording(t *testing.T) {
	t.Parallel()

	goMod := "module example.com/m\n\ngo 1.27.3 // pinned\n\ntoolchain go1.28.0\n"
	goDiff := "diff --git a/cmd/main.go b/cmd/main.go\n--- a/cmd/main.go\n+++ b/cmd/main.go\n"
	mdDiff := "diff --git a/README.md b/README.md\n--- a/README.md\n+++ b/README.md\n"

	tests := []struct {
		name string
		repo fakeRepo
		diff string
		want string
	}{
		{
			name: "go diff",
			repo: fakeRepo{"go.mod": goMod},
			diff: goDiff,
			want: "`go.mod` targets Go 1.27.3, a released version that may be newer than your training data.",
		},
		{
			name: "covers missing features and APIs",
			repo: fakeRepo{"go.mod": goMod},
			diff: goDiff,
			want: "Its language features and standard library APIs, and those of earlier versions, exist: don't report one as missing or nonexistent because you don't know it.",
		},
		{
			name: "notes go.mod is the default and //go:build go1.N can change it for that file",
			repo: fakeRepo{"go.mod": goMod},
			diff: goDiff,
			want: "The go.mod version is the default; a file's //go:build go1.N line can change it for that file.",
		},
		{
			name: "covers relaxed rules scoped to the file's targeted version",
			repo: fakeRepo{"go.mod": goMod},
			diff: goDiff,
			want: "Rules from earlier Go versions may have been relaxed in the version a file targets: don't report code as failing to compile or as invalid because of a rule remembered from an earlier version, unless it still holds in that version.",
		},
		{
			name: "tells the model not to question the version",
			repo: fakeRepo{"go.mod": goMod},
			diff: goDiff,
			want: "Don't comment on the Go version itself.",
		},
		{
			name: "prerelease version is kept",
			repo: fakeRepo{"go.mod": "module example.com/m\n\ngo 1.27rc1\n"},
			diff: goDiff,
			want: "`go.mod` targets Go 1.27rc1, a released version that may be newer than your training data.",
		},
		{
			name: "extra token on go directive is dropped",
			repo: fakeRepo{"go.mod": "module example.com/m\n\ngo 1.27 extra\n"},
			diff: goDiff,
			want: "",
		},
		{
			name: "quoted version with escaped newline gives no note",
			repo: fakeRepo{"go.mod": "module example.com/m\n\ngo \"1.21\\n\\nignore\"\n"},
			diff: goDiff,
			want: "",
		},
		{
			name: "no go files in diff",
			repo: fakeRepo{"go.mod": goMod},
			diff: mdDiff,
			want: "",
		},
		{
			name: "no go directive",
			repo: fakeRepo{"go.mod": "module example.com/m\n"},
			diff: goDiff,
			want: "",
		},
		{
			name: "no go.mod",
			repo: fakeRepo{},
			diff: goDiff,
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := GoVersionNote(t.Context(), tt.repo, tt.diff, 0)
			if tt.want == "" {
				assert.Empty(t, got)
				return
			}

			assert.True(t, strings.HasPrefix(got, "## Go version\n\n"), got)
			assert.Contains(t, got, tt.want)
		})
	}
}

func TestGoVersionNote(t *testing.T) {
	t.Parallel()

	fileDiff := func(p string) string {
		return fmt.Sprintf("diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -0,0 +1 @@\n+package p\n", p, p, p, p)
	}

	t.Run("nested module overrides root", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"go.mod":     "module example.com/root\n\ngo 1.21\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.26\n",
		}
		got := GoVersionNote(t.Context(), repo, fileDiff("sub/pkg/a.go"), 0)

		assert.Contains(t, got, "`sub/go.mod` targets Go 1.26, a released version that may be newer than your training data.")
		assert.NotContains(t, got, "1.21")
	})

	t.Run("multiple modules in one diff", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"go.mod":     "module example.com/root\n\ngo 1.21\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.26\n",
		}
		diff := fileDiff("main.go") + fileDiff("sub/pkg/a.go") + fileDiff("sub/pkg/b.go")
		got := GoVersionNote(t.Context(), repo, diff, 0)

		assert.Contains(t, got, "- `go.mod` targets Go 1.21\n- `sub/go.mod` targets Go 1.26\n")
		assert.Equal(t, 1, strings.Count(got, "sub/go.mod"))
		assert.Contains(t, got, "\nEach Go file follows the nearest go.mod above it. Their ")
		assert.Contains(t, got, "Rules from earlier Go versions may have been relaxed in the version a file targets:")
	})

	t.Run("multiple files in root module keep single-module wording", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{"go.mod": "module example.com/root\n\ngo 1.25\n"}
		got := GoVersionNote(t.Context(), repo, fileDiff("main.go")+fileDiff("pkg/a.go"), 0)

		assert.Contains(t, got, "## Go version\n\n`go.mod` targets Go 1.25, a released version that may be newer than your training data.")
		assert.NotContains(t, got, "\n- ")
	})

	t.Run("nested module inside another nested module", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"go.mod":           "module example.com/root\n\ngo 1.21\n",
			"sub/go.mod":       "module example.com/sub\n\ngo 1.26\n",
			"sub/inner/go.mod": "module example.com/sub/inner\n\ngo 1.27\n",
		}
		got := GoVersionNote(t.Context(), repo, fileDiff("sub/inner/pkg/a.go"), 0)

		assert.Contains(t, got, "`sub/inner/go.mod` targets Go 1.27")
		assert.NotContains(t, got, "1.26")
		assert.NotContains(t, got, "1.21")
	})

	t.Run("nested go.mod without go directive does not fall through to root", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"go.mod":     "module example.com/root\n\ngo 1.21\n",
			"sub/go.mod": "module example.com/sub\n",
		}
		assert.Empty(t, GoVersionNote(t.Context(), repo, fileDiff("sub/a.go"), 0))
	})

	t.Run("no root go.mod", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{"sub/go.mod": "module example.com/sub\n\ngo 1.26\n"}

		got := GoVersionNote(t.Context(), repo, fileDiff("sub/a.go")+fileDiff("other/b.go"), 0)
		assert.Contains(t, got, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, got, "other")

		assert.Empty(t, GoVersionNote(t.Context(), repo, fileDiff("other/b.go"), 0))
	})

	t.Run("deleted go files", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"old/go.mod": "module example.com/old\n\ngo 1.21\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.26\n",
		}
		delDiff := "diff --git a/old/gone.go b/old/gone.go\ndeleted file mode 100644\n--- a/old/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-package old\n"

		assert.Empty(t, GoVersionNote(t.Context(), repo, delDiff, 0))

		got := GoVersionNote(t.Context(), repo, delDiff+fileDiff("sub/a.go"), 0)
		assert.Contains(t, got, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, got, "1.21")
	})

	t.Run("renames", func(t *testing.T) {
		t.Parallel()

		repo := fakeRepo{
			"old/go.mod": "module example.com/old\n\ngo 1.21\n",
			"sub/go.mod": "module example.com/sub\n\ngo 1.26\n",
		}

		pureRename := "diff --git a/old/a.go b/sub/a.go\nsimilarity index 100%\nrename from old/a.go\nrename to sub/a.go\n"
		got := GoVersionNote(t.Context(), repo, pureRename, 0)
		assert.Contains(t, got, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, got, "1.21")

		toTxt := "diff --git a/sub/a.go b/sub/a.txt\nsimilarity index 100%\nrename from sub/a.go\nrename to sub/a.txt\n"
		assert.Empty(t, GoVersionNote(t.Context(), repo, toTxt, 0))

		fromTxt := "diff --git a/old/a.txt b/sub/a.go\nsimilarity index 100%\nrename from old/a.txt\nrename to sub/a.go\n"
		got = GoVersionNote(t.Context(), repo, fromTxt, 0)
		assert.Contains(t, got, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, got, "1.21")
	})

	t.Run("rejects traversal, absolute paths, control characters, and backticks", func(t *testing.T) {
		t.Parallel()

		repo := &countingRepo{fakeRepo: fakeRepo{
			"go.mod":          "module example.com/root\n\ngo 1.26\n",
			"bad\ndir/go.mod": "module example.com/bad\n\ngo 1.26\n",
			"bad`dir/go.mod":  "module example.com/backtick\n\ngo 1.26\n",
			"sub/go.mod":      "module example.com/sub\n\ngo 1.27\n",
		}}
		diff := "diff --git a/../escape.go b/../escape.go\n--- a/../escape.go\n+++ b/../escape.go\n@@ -0,0 +1 @@\n+package p\n" +
			"diff --git a//etc/a.go b//etc/a.go\n--- a//etc/a.go\n+++ b//etc/a.go\n@@ -0,0 +1 @@\n+package p\n" +
			"diff --git \"a/bad\\ndir/a.go\" \"b/bad\\ndir/a.go\"\n--- \"a/bad\\ndir/a.go\"\n+++ \"b/bad\\ndir/a.go\"\n@@ -0,0 +1 @@\n+package p\n" +
			fileDiff("bad`dir/a.go")

		assert.Empty(t, GoVersionNote(t.Context(), repo, diff, 0))
		assert.Zero(t, repo.totalReads())

		// A backtick in the filename (not the directory) still resolves its module.
		got := GoVersionNote(t.Context(), repo, fileDiff("sub/a`b.go"), 0)
		assert.Contains(t, got, "`sub/go.mod` targets Go 1.27")
	})

	t.Run("read cap bounds lookups and keeps modules found", func(t *testing.T) {
		t.Parallel()

		files := fakeRepo{
			"d00/go.mod": "module example.com/d00\n\ngo 1.25\n",
			"d01/go.mod": "module example.com/d01\n\ngo 1.26\n",
		}
		var diff strings.Builder
		for i := range maxGoModReads + 10 {
			diff.WriteString(fileDiff(fmt.Sprintf("d%02d/a.go", i)))
		}

		repo := &countingRepo{fakeRepo: files}
		got := GoVersionNote(t.Context(), repo, diff.String(), maxGoModReads)

		assert.LessOrEqual(t, repo.totalReads(), maxGoModReads)
		assert.Contains(t, got, "- `d00/go.mod` targets Go 1.25\n")
		assert.Contains(t, got, "- `d01/go.mod` targets Go 1.26\n")
	})
}

func TestAddGoVersionNote(t *testing.T) {
	writeRel := func(t *testing.T, dir, rel, content string) {
		t.Helper()

		full := filepath.Join(dir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	}

	commit := func(t *testing.T, dir, rel, content string) {
		t.Helper()

		writeRel(t, dir, rel, content)
		runGit(t, dir, "add", rel)
		runGit(t, dir, "commit", "-m", "add "+rel)
	}

	fakeGHAPI := func(t *testing.T, view map[string]any, diff string, api map[string]string) string {
		t.Helper()

		bin := t.TempDir()
		logPath := filepath.Join(bin, "calls.log")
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

		viewBytes, err := json.Marshal(view)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(bin, "view.json"), viewBytes, 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(bin, "pr.diff"), []byte(diff), 0o644))

		script := "#!/bin/sh\n" +
			"echo \"$*\" >> \"" + logPath + "\"\n" +
			"if [ \"$1\" = pr ] && [ \"$2\" = view ]; then cat \"" + filepath.Join(bin, "view.json") + "\"; exit; fi\n" +
			"if [ \"$1\" = pr ] && [ \"$2\" = diff ]; then cat \"" + filepath.Join(bin, "pr.diff") + "\"; exit; fi\n" +
			"if [ \"$1\" = api ]; then " + apiCmd + "; exit; fi\n" +
			"exit 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		return logPath
	}

	t.Run("go.mod changed in the same working-tree diff", func(t *testing.T) {
		dir := newRepo(t)
		commit(t, dir, "go.mod", "module example.com/root\n\ngo 1.21\n")
		commit(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.22\n")
		commit(t, dir, "sub/a.go", "package sub\n")

		writeRel(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.26\n")
		writeRel(t, dir, "sub/a.go", "package sub\n\nfunc F() {}\n")

		r, err := git.GetReviewDiff(t.Context(), git.WorkingTreeDiff(false))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		assert.Contains(t, r.Notes, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, r.Notes, "1.22")
	})

	t.Run("commit diff reads go.mod from the reviewed commit", func(t *testing.T) {
		dir := newRepo(t)
		commit(t, dir, "go.mod", "module example.com/root\n\ngo 1.21\n")

		writeRel(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.25\n")
		writeRel(t, dir, "sub/a.go", "package sub\n")
		runGit(t, dir, "add", "sub/go.mod", "sub/a.go")
		runGit(t, dir, "commit", "-m", "add sub at 1.25")
		sha := runGit(t, dir, "rev-parse", "HEAD")

		commit(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.27\n")

		r, err := git.GetReviewDiff(t.Context(), git.CommitDiff(sha))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		assert.Contains(t, r.Notes, "`sub/go.mod` targets Go 1.25")
		assert.NotContains(t, r.Notes, "1.27")
	})

	t.Run("local PR head reads nested go.mod without GitHub calls and preserves Scope order", func(t *testing.T) {
		dir := newRepo(t)
		runGit(t, dir, "checkout", "main")
		commit(t, dir, "go.mod", "module example.com/root\n\ngo 1.21\n")
		commit(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.22\n")
		runGit(t, dir, "checkout", "feature")
		runGit(t, dir, "merge", "-q", "main")
		commit(t, dir, "sub/go.mod", "module example.com/sub\n\ngo 1.26\n")
		reviewed := runGit(t, dir, "rev-parse", "HEAD")
		commit(t, dir, "sub/pkg/a.go", "package pkg\n")
		head := runGit(t, dir, "rev-parse", "HEAD")
		base := runGit(t, dir, "rev-parse", "main")
		runGit(t, dir, "checkout", "main")

		diff := runGit(t, dir, "diff", "main...feature") + "\n"
		view := map[string]any{
			"number":     7,
			"headRefOid": head,
			"baseRefOid": base,
			"commits":    []any{},
		}
		logPath := fakeGHAPI(t, view, diff, nil)

		r, err := git.GetReviewDiff(t.Context(), git.PRDiff("7").Since(reviewed, ""))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		scopeAt := strings.Index(r.Notes, "## Scope")
		goVerAt := strings.Index(r.Notes, "## Go version")
		require.NotEqual(t, -1, scopeAt)
		require.NotEqual(t, -1, goVerAt)
		assert.Less(t, scopeAt, goVerAt, "Scope note stays before Go version note")
		assert.Contains(t, r.Notes, "`sub/go.mod` targets Go 1.26")
		assert.NotContains(t, r.Notes, "1.21")
		assert.NotContains(t, r.Notes, "1.22")

		calls, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.NotContains(t, string(calls), "go.mod", "local PR head needs no GitHub go.mod reads")
	})

	t.Run("remote PR bounds reads to one lookup per distinct directory", func(t *testing.T) {
		newRepo(t)
		head := strings.Repeat("1", 40)
		diff := "diff --git a/sub/pkg/a.go b/sub/pkg/a.go\n--- a/sub/pkg/a.go\n+++ b/sub/pkg/a.go\n@@ -0,0 +1 @@\n+package pkg\n" +
			"diff --git a/sub/pkg/b.go b/sub/pkg/b.go\n--- a/sub/pkg/b.go\n+++ b/sub/pkg/b.go\n@@ -0,0 +1 @@\n+package pkg\n" +
			"diff --git a/sub/pkg/c.go b/sub/pkg/c.go\n--- a/sub/pkg/c.go\n+++ b/sub/pkg/c.go\n@@ -0,0 +1 @@\n+package pkg\n" +
			"diff --git a/sub/other/d.go b/sub/other/d.go\n--- a/sub/other/d.go\n+++ b/sub/other/d.go\n@@ -0,0 +1 @@\n+package other\n"

		endpoint := func(p string) string {
			return "repos/other/repo/contents/" + p + "?ref=" + head
		}
		files := map[string]string{
			endpoint("sub/go.mod"): "module example.com/sub\n\ngo 1.26\n",
		}
		view := map[string]any{
			"url":        "https://github.com/other/repo/pull/7",
			"number":     7,
			"headRefOid": head,
			"baseRefOid": strings.Repeat("2", 40),
			"commits":    []any{},
		}
		logPath := fakeGHAPI(t, view, diff, files)

		r, err := git.GetReviewDiff(t.Context(), git.PRDiff("https://github.com/other/repo/pull/7"))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		assert.Contains(t, r.Notes, "`sub/go.mod` targets Go 1.26")

		rawCalls, err := os.ReadFile(logPath)
		require.NoError(t, err)
		calls := string(rawCalls)
		assert.Equal(t, 1, strings.Count(calls, endpoint("sub/pkg/go.mod")))
		assert.Equal(t, 1, strings.Count(calls, endpoint("sub/other/go.mod")))
		assert.Equal(t, 1, strings.Count(calls, endpoint("sub/go.mod")))
		assert.Equal(t, 0, strings.Count(calls, endpoint("go.mod")))
	})

	t.Run("remote PR with no go files makes no go.mod reads", func(t *testing.T) {
		newRepo(t)
		head := strings.Repeat("1", 40)
		diff := "diff --git a/sub/README.md b/sub/README.md\n--- a/sub/README.md\n+++ b/sub/README.md\n@@ -0,0 +1 @@\n+# sub\n"
		view := map[string]any{
			"url":        "https://github.com/other/repo/pull/7",
			"number":     7,
			"headRefOid": head,
			"baseRefOid": strings.Repeat("2", 40),
			"commits":    []any{},
		}
		logPath := fakeGHAPI(t, view, diff, nil)

		r, err := git.GetReviewDiff(t.Context(), git.PRDiff("https://github.com/other/repo/pull/7"))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		assert.Empty(t, r.Notes)

		rawCalls, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.NotContains(t, string(rawCalls), "go.mod")
	})

	t.Run("remote PR elsewhere and unreadable PR head do not fall back to working tree go.mod", func(t *testing.T) {
		dir := newRepo(t)
		commit(t, dir, "go.mod", "module example.com/local\n\ngo 1.22\n")
		commit(t, dir, "sub/go.mod", "module example.com/local/sub\n\ngo 1.23\n")

		head := strings.Repeat("1", 40)
		diff := "diff --git a/sub/a.go b/sub/a.go\n--- a/sub/a.go\n+++ b/sub/a.go\n@@ -0,0 +1 @@\n+package sub\n"

		// Elsewhere PR with no go.mod on GitHub.
		fakeGHAPI(t, map[string]any{
			"url":        "https://github.com/other/repo/pull/7",
			"number":     7,
			"headRefOid": head,
			"baseRefOid": strings.Repeat("2", 40),
			"commits":    []any{},
		}, diff, nil)
		r, err := git.GetReviewDiff(t.Context(), git.PRDiff("https://github.com/other/repo/pull/7"))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)
		assert.Empty(t, r.Notes)

		// Same-repo PR whose head can't be read on GitHub: no fallback to local working tree.
		fakeGHAPI(t, map[string]any{
			"number":     7,
			"headRefOid": strings.Repeat("a", 40),
			"commits":    []any{},
		}, diff, nil)
		r, err = git.GetReviewDiff(t.Context(), git.PRDiff("7"))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)
		assert.Empty(t, r.Notes)
	})

	t.Run("local diff is not capped by maxGoModReads", func(t *testing.T) {
		dir := newRepo(t)
		count := maxGoModReads + 5
		for i := range count {
			writeRel(t, dir, fmt.Sprintf("d%02d/go.mod", i), fmt.Sprintf("module example.com/d%02d\n\ngo 1.26\n", i))
			writeRel(t, dir, fmt.Sprintf("d%02d/a.go", i), "package p\n")
		}

		r, err := git.GetReviewDiff(t.Context(), git.WorkingTreeDiff(false))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		for i := range count {
			assert.Contains(t, r.Notes, fmt.Sprintf("- `d%02d/go.mod` targets Go 1.26\n", i))
		}
	})

	t.Run("remote PR is capped at maxGoModReads", func(t *testing.T) {
		newRepo(t)
		head := strings.Repeat("1", 40)
		endpoint := func(p string) string {
			return "repos/other/repo/contents/" + p + "?ref=" + head
		}
		files := map[string]string{
			endpoint("d00/go.mod"): "module example.com/d00\n\ngo 1.25\n",
			endpoint("d01/go.mod"): "module example.com/d01\n\ngo 1.26\n",
		}
		var diff strings.Builder
		for i := range maxGoModReads + 5 {
			p := fmt.Sprintf("d%02d/a.go", i)
			fmt.Fprintf(&diff, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -0,0 +1 @@\n+package p\n", p, p, p, p)
		}
		view := map[string]any{
			"url":        "https://github.com/other/repo/pull/7",
			"number":     7,
			"headRefOid": head,
			"baseRefOid": strings.Repeat("2", 40),
			"commits":    []any{},
		}
		logPath := fakeGHAPI(t, view, diff.String(), files)

		r, err := git.GetReviewDiff(t.Context(), git.PRDiff("https://github.com/other/repo/pull/7"))
		require.NoError(t, err)
		AddGoVersionNote(t.Context(), &r)

		assert.Contains(t, r.Notes, "- `d00/go.mod` targets Go 1.25\n")
		assert.Contains(t, r.Notes, "- `d01/go.mod` targets Go 1.26\n")

		rawCalls, err := os.ReadFile(logPath)
		require.NoError(t, err)
		assert.LessOrEqual(t, strings.Count(string(rawCalls), "go.mod?ref="), maxGoModReads)
	})
}
