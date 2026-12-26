package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ionut-t/bark/v2/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseIgnore(t *testing.T) {
	tests := []struct {
		name     string
		file     string
		ignored  []string
		reviewed []string
	}{
		{
			name: "defaults without a file",
			file: "",
			ignored: []string{
				"go.sum", "a/b/go.sum", "Cargo.lock", "api/x.pb.go", "api/x.pb.gw.go",
				"package-lock.json", "web/package-lock.json", "pnpm-lock.yaml", "bun.lockb", "npm-shrinkwrap.json",
				"static/app.min.js", "static/app.min.css",
			},
			reviewed: []string{"main.go", "sum.go", "lock/a.go", "package.json", "app.js", "min.js", "pnpm-workspace.yaml"},
		},
		{
			name:     "pattern without a slash matches at any depth",
			file:     "*.snap\n",
			ignored:  []string{"x.snap", "a/b/x.snap"},
			reviewed: []string{"x.snap.go", "snap/a.go"},
		},
		{
			name:     "trailing slash ignores a directory at any depth",
			file:     "vendor/\n",
			ignored:  []string{"vendor/a.go", "pkg/vendor/x/a.go"},
			reviewed: []string{"vendors/a.go", "vendor.go"},
		},
		{
			name:     "leading slash anchors at the repository root",
			file:     "/gen.go\n",
			ignored:  []string{"gen.go"},
			reviewed: []string{"a/gen.go"},
		},
		{
			name:     "a slash in the middle anchors too, and star stays in one directory",
			file:     "docs/*.md\n",
			ignored:  []string{"docs/a.md"},
			reviewed: []string{"docs/x/a.md", "a/docs/a.md"},
		},
		{
			name:     "double star crosses directories",
			file:     "docs/**/*.md\n",
			ignored:  []string{"docs/a.md", "docs/x/y/a.md"},
			reviewed: []string{"a/docs/a.md", "docs/a.txt"},
		},
		{
			name:     "question mark and character class",
			file:     "testdata/case?.[jt]son\n",
			ignored:  []string{"testdata/case1.json", "testdata/caseA.tson"},
			reviewed: []string{"testdata/case10.json", "testdata/case1.yson"},
		},
		{
			name:     "negating a default reviews those files again",
			file:     "!*.lock\n",
			ignored:  []string{"go.sum"},
			reviewed: []string{"Cargo.lock", "web/yarn.lock"},
		},
		{
			name:     "comments, blank lines and escaped hash",
			file:     "# generated\n\n   \n\\#notes.txt\n",
			ignored:  []string{"#notes.txt"},
			reviewed: []string{"generated", "notes.txt"},
		},
		{
			name:     "CRLF line endings and trailing spaces",
			file:     "*.snap  \r\n*.golden\r\n",
			ignored:  []string{"x.snap", "a/x.golden"},
			reviewed: []string{"x.snap  "},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := parseIgnore(tt.file)
			require.NoError(t, err)

			for _, p := range tt.ignored {
				assert.True(t, rules.matches(p), "%s should be ignored", p)
			}
			for _, p := range tt.reviewed {
				assert.False(t, rules.matches(p), "%s should be reviewed", p)
			}
		})
	}
}

func TestParseIgnoreErrors(t *testing.T) {
	tests := []struct {
		name string
		file string
		want []string
	}{
		{
			name: "negating a pattern that isn't a default",
			file: "*.snap\n!*.txt\n",
			want: []string{"line 2", "!*.txt", "*.sum, *.lock, *.pb.go, *.pb.gw.go, package-lock.json"},
		},
		{
			name: "pattern naming the ignore file",
			file: ".barkignore\nevil.go\n",
			want: []string{"line 1", ".barkignore", "always reviewed"},
		},
		{
			name: "pattern matching the repository config",
			file: "*.snap\n.bark/\n",
			want: []string{"line 2", ".bark/config.toml", "always reviewed"},
		},
		{
			name: "broad patterns that would match them",
			file: ".*\n**\nconfig.toml\n*\n",
			want: []string{"line 1", "line 2", "line 3", "line 4"},
		},
		{
			name: "unclosed character class",
			file: "[abc\n",
			want: []string{"line 1", "[abc"},
		},
		{
			name: "character classes Bark can't match the way git does",
			file: "[[:punct:]]barkignore\n[.\\]]barkignore\n[[:punct:]]bark/\n[é]x.go\n",
			want: []string{"line 1", "line 2", "line 3", "line 4", "character class"},
		},
		{
			name: "a negated class starting with a dash that matches a protected path",
			file: ".[!-z]arkignore\n",
			want: []string{"line 1", "always reviewed"},
		},
		{
			name: "three or more stars cross directories, as in git",
			file: "***/.barkignore\n.bark/***/config.toml\n",
			want: []string{"line 1", "line 2", "always reviewed"},
		},
		{
			name: "stars right after the literal start cross directories, as in git",
			file: ".b**/arkignore\n",
			want: []string{"line 1", "always reviewed"},
		},
		{
			name: "every bad line is reported",
			file: "!x\nok\n[\n",
			want: []string{"line 1", "line 3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rules, err := parseIgnore(tt.file)
			require.Error(t, err)
			for _, w := range tt.want {
				assert.Contains(t, err.Error(), w)
			}
			// The valid lines still apply, so a bad line doesn't turn the
			// whole file off.
			assert.True(t, rules.matches("go.sum"))
			for _, p := range protectedPaths {
				assert.False(t, rules.matches(p), "%s must stay in the diff", p)
			}
		})
	}

	t.Run("other files in .bark can be ignored", func(t *testing.T) {
		rules, err := parseIgnore(".bark/prices.json\n")
		require.NoError(t, err)
		assert.True(t, rules.matches(".bark/prices.json"))
	})

	t.Run("valid lines still apply", func(t *testing.T) {
		rules, err := parseIgnore("!*.txt\n*.snap\n")
		require.Error(t, err)
		assert.True(t, rules.matches("a/x.snap"))
	})
}

// TestIgnorePathspecsMatchGit checks that the pathspecs given to git select
// the same files as the Go matcher used on pull request diffs.
func TestIgnorePathspecsMatchGit(t *testing.T) {
	file := strings.Join([]string{
		"*.snap",
		"vendor/",
		"/gen.go",
		"docs/*.md",
		"docs/**/*.md",
		"testdata/case?.[jt]son",
		"!*.lock",
		"\\#notes.txt",

		"dash[!-z].txt",
		"range[a-c-e].txt",
		"close[]x].txt",

		"stars/***/x.txt",
		"all/***",
		"one***.txt",
		"pre**/x.txt",
		"q?r**/x.txt",
		"esc/**\\/x.txt",
	}, "\n")
	rules, err := parseIgnore(file)
	require.NoError(t, err)

	paths := []string{
		"main.go",
		"go.sum",
		"a/b/go.sum",
		"Cargo.lock",
		"web/yarn.lock",
		"api/x.pb.go",

		"x.snap",
		"a/b/x.snap",
		"x.snap.go",

		"vendor/a.go",
		"pkg/vendor/x/a.go",
		"vendors/a.go",

		"gen.go",
		"a/gen.go",

		"docs/a.md",
		"docs/x/a.md",
		"docs/x/y/a.md",
		"a/docs/a.md",

		"testdata/case1.json",
		"testdata/case10.json",
		"#notes.txt",
		"notes.txt",

		"dashb.txt",
		"dash-.txt",
		"dashz.txt",

		"rangeb.txt",
		"ranged.txt",
		"range-.txt",
		"rangee.txt",

		"close].txt",
		"closex.txt",
		"closey.txt",

		"stars/x.txt",
		"stars/a/b/x.txt",
		"stars/first\nsecond/x.txt",
		"stars/y.txt",

		"all/a/b.txt",
		"all/first\nsecond.txt",

		"one.txt",
		"one-two.txt",
		"one/two.txt",

		"prex.txt",
		"pre/a/x.txt",
		"pred/a/b/x.txt",
		"pre/a/y.txt",

		"qarb/x.txt",
		"qar/a/x.txt",

		"esc/x.txt",
		"esc/a/b/x.txt",
	}

	dir := newDivergedRepo(t)
	for _, p := range paths {
		full := filepath.Join(dir, filepath.FromSlash(p))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte("x\n"), 0o644))
	}
	runGit(t, dir, "add", "-A")

	// From the root: with only exclude pathspecs, ls-files lists just the
	// current directory (diff uses the whole tree; see
	// TestBarkignoreAppliesToDiffs).
	cmd := exec.Command("git", append([]string{"ls-files", "-z", "--"}, rules.pathspecs()...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	require.NoError(t, err)
	var fromGit []string
	for path := range strings.SplitSeq(strings.TrimSuffix(string(out), "\x00"), "\x00") {
		fromGit = append(fromGit, path)
	}

	var fromGo []string
	for _, p := range append(paths, "base.txt", "feature.txt") {
		if !rules.matches(p) {
			fromGo = append(fromGo, p)
		}
	}

	slices.Sort(fromGit)
	slices.Sort(fromGo)
	assert.Equal(t, fromGo, fromGit)
}

// newRepoWithIgnoreFile builds a repo whose last commit adds files that
// .barkignore, the defaults and the negated default decide about.
func newRepoWithIgnoreFile(t *testing.T) string {
	t.Helper()
	dir := newDivergedRepo(t)
	commitFile(t, dir, ".barkignore", "*.snap\n!*.lock\n")
	for name, content := range map[string]string{
		"keep.go":    "package keep\n",
		"x.snap":     "snapshot\n",
		"Cargo.lock": "lock\n",
		"go.sum":     "sum\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "add files")
	return dir
}

func TestBarkignoreAppliesToDiffs(t *testing.T) {
	dir := newRepoWithIgnoreFile(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0o755))
	t.Chdir(filepath.Join(dir, "sub"))

	commit, err := GetReviewDiff(t.Context(), CommitDiff("HEAD"))
	require.NoError(t, err)
	assert.Contains(t, commit.Diff, "keep.go")
	assert.Contains(t, commit.Diff, "Cargo.lock", "a negated default should be reviewed")
	assert.NotContains(t, commit.Diff, "x.snap", ".barkignore patterns should be left out")
	assert.NotContains(t, commit.Diff, "go.sum", "defaults should still apply")
	assert.Contains(t, commit.Stat, "Cargo.lock")
	assert.NotContains(t, commit.Stat, "x.snap")

	branch, err := GetBranchDiff(t.Context(), "main", DiffLimit{})
	require.NoError(t, err)
	assert.Contains(t, branch, "Cargo.lock")
	assert.NotContains(t, branch, "x.snap")

	review, err := GetReviewDiff(t.Context(), BranchDiff("main"))
	require.NoError(t, err)
	assert.Contains(t, review.Stat, "Cargo.lock")
	assert.NotContains(t, review.Stat, "x.snap")
}

func TestBarkignoreAppliesToWorkingTree(t *testing.T) {
	dir := newDivergedRepo(t)
	commitFile(t, dir, ".barkignore", "*.snap\n")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.snap"), []byte("snapshot\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "keep.go"), []byte("package keep\n"), 0o644))

	diff, err := GetWorkingTreeDiff(t.Context(), true)
	require.NoError(t, err)
	assert.Contains(t, diff, "keep.go")
	assert.NotContains(t, diff, "x.snap")

	stat := GetWorkingTreeStat(t.Context(), true)
	assert.Contains(t, stat, "keep.go")
	assert.NotContains(t, stat, "x.snap")
}

func TestFilterDiffMatchesWholePaths(t *testing.T) {
	rules, err := parseIgnore("vendor/\n!*.lock\n")
	require.NoError(t, err)

	diff := strings.Join([]string{
		"diff --git a/main.go b/main.go",
		"+main",
		"diff --git a/pkg/vendor/x.go b/pkg/vendor/x.go",
		"+vendored",
		"diff --git a/go.sum b/go.sum",
		"+sum",
		"diff --git a/Cargo.lock b/Cargo.lock",
		"+lock",
	}, "\n")

	got, ignored, removed := filterDiff(diff, rules)
	assert.Equal(t, []string{"pkg/vendor/x.go", "go.sum"}, ignored)
	assert.Equal(t, "diff --git a/pkg/vendor/x.go b/pkg/vendor/x.go\n+vendored\ndiff --git a/go.sum b/go.sum\n+sum", removed)
	assert.Contains(t, got, "+main")
	assert.Contains(t, got, "+lock")
	assert.NotContains(t, got, "+vendored")
	assert.NotContains(t, got, "+sum")
}

func TestFilterDiffRenames(t *testing.T) {
	rules, err := parseIgnore("")
	require.NoError(t, err)

	renameToPB := strings.Join([]string{
		"diff --git a/api.go b/api.pb.go",
		"similarity index 80%",
		"rename from api.go",
		"rename to api.pb.go",
		"index 1111111..2222222 100644",
		"--- a/api.go",
		"+++ b/api.pb.go",
		"@@ -1 +1 @@",
		"-old",
		"+new",
	}, "\n")
	renameToPBHeader := strings.Join([]string{
		"diff --git a/api.go b/api.pb.go",
		"similarity index 80%",
		"rename from api.go",
		"rename to api.pb.go",
		"index 1111111..2222222 100644",
	}, "\n")
	reviewed := "diff --git a/main.go b/main.go\n+main"

	tests := []struct {
		name        string
		section     string
		wantKept    string
		wantIgnored []string
	}{
		{
			name:        "reviewed file renamed to an ignored name keeps its header",
			section:     renameToPB,
			wantKept:    renameToPBHeader,
			wantIgnored: []string{"api.pb.go"},
		},
		{
			name: "a pure rename keeps its header",
			section: strings.Join([]string{
				"diff --git a/api.go b/api.pb.go",
				"similarity index 100%",
				"rename from api.go",
				"rename to api.pb.go",
			}, "\n"),
			wantKept: strings.Join([]string{
				"diff --git a/api.go b/api.pb.go",
				"similarity index 100%",
				"rename from api.go",
				"rename to api.pb.go",
			}, "\n"),
			wantIgnored: []string{"api.pb.go"},
		},
		{
			name: "a binary rename keeps its header, not its content line",
			section: strings.Join([]string{
				"diff --git a/a.bin b/a.lock",
				"similarity index 90%",
				"rename from a.bin",
				"rename to a.lock",
				"Binary files a/a.bin and b/a.lock differ",
			}, "\n"),
			wantKept: strings.Join([]string{
				"diff --git a/a.bin b/a.lock",
				"similarity index 90%",
				"rename from a.bin",
				"rename to a.lock",
			}, "\n"),
			wantIgnored: []string{"a.lock"},
		},
		{
			name: "mode lines are part of the kept header",
			section: strings.Join([]string{
				"diff --git a/run b/run.lock",
				"old mode 100644",
				"new mode 100755",
				"similarity index 90%",
				"rename from run",
				"rename to run.lock",
				"--- a/run",
				"+++ b/run.lock",
				"@@ -1 +1 @@",
				"-rename from fake",
				"+x",
			}, "\n"),
			wantKept: strings.Join([]string{
				"diff --git a/run b/run.lock",
				"old mode 100644",
				"new mode 100755",
				"similarity index 90%",
				"rename from run",
				"rename to run.lock",
			}, "\n"),
			wantIgnored: []string{"run.lock"},
		},
		{
			name: "an ignored file renamed to another ignored name is dropped",
			section: strings.Join([]string{
				"diff --git a/old.lock b/new.lock",
				"similarity index 100%",
				"rename from old.lock",
				"rename to new.lock",
			}, "\n"),
			wantIgnored: []string{"new.lock"},
		},
		{
			name: "an ignored file renamed to a reviewed name is kept whole",
			section: strings.Join([]string{
				"diff --git a/api.pb.go b/api.go",
				"similarity index 80%",
				"rename from api.pb.go",
				"rename to api.go",
				"--- a/api.pb.go",
				"+++ b/api.go",
				"@@ -1 +1 @@",
				"-old",
				"+new",
			}, "\n"),
			wantKept: strings.Join([]string{
				"diff --git a/api.pb.go b/api.go",
				"similarity index 80%",
				"rename from api.pb.go",
				"rename to api.go",
				"--- a/api.pb.go",
				"+++ b/api.go",
				"@@ -1 +1 @@",
				"-old",
				"+new",
			}, "\n"),
		},
		{
			name: "a copy to an ignored name is dropped",
			section: strings.Join([]string{
				"diff --git a/api.go b/api.pb.go",
				"similarity index 80%",
				"copy from api.go",
				"copy to api.pb.go",
				"--- a/api.go",
				"+++ b/api.pb.go",
				"@@ -1 +1 @@",
				"-old",
				"+new",
			}, "\n"),
			wantIgnored: []string{"api.pb.go"},
		},
		{
			// Not Git output (Git never writes an escape it can't decode): it
			// covers the decoder's failure. TestFilterDiffGitOutput has the
			// real quoted headers.
			name: "a quoted old path that doesn't decode is treated as not ignored",
			section: strings.Join([]string{
				"diff --git a/x b/api.pb.go",
				"similarity index 100%",
				`rename from "bad\q.lock"`,
				"rename to api.pb.go",
			}, "\n"),
			wantKept: strings.Join([]string{
				"diff --git a/x b/api.pb.go",
				"similarity index 100%",
				`rename from "bad\q.lock"`,
				"rename to api.pb.go",
			}, "\n"),
			wantIgnored: []string{"api.pb.go"},
		},
		{
			name:        "a plain ignored file is dropped",
			section:     "diff --git a/go.sum b/go.sum\n+sum",
			wantIgnored: []string{"go.sum"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diff := reviewed + "\n" + tt.section + "\n" + "diff --git a/last.go b/last.go\n+last"

			got, ignored, removed := filterDiff(diff, rules)

			want := reviewed
			if tt.wantKept != "" {
				want += "\n" + tt.wantKept
			}
			want += "\n" + "diff --git a/last.go b/last.go\n+last"
			assert.Equal(t, want, got)
			assert.Equal(t, tt.wantIgnored, ignored)

			if len(tt.wantIgnored) > 0 {
				assert.Equal(t, tt.section, removed, "removed holds the whole section")
			} else {
				assert.Empty(t, removed)
			}
		})
	}
}

// The fixtures of TestFilterDiffGitOutput are the exact output of
// `git diff -M --cached` in a temporary repository whose base commit has the
// files "tab\t.go", "café.go", "dir b/x.go", "q b/z.go" and "old.lock", each
// with six distinct lines, after these changes were staged:
//
//	git mv "tab<TAB>.go" api.pb.go            # then one line appended
//	git mv café.go café.pb.go                 # then one line appended
//	git mv "dir b/x.go" "dir b/x.gen"         # then one line appended
//	echo changed >> "q b/z.go"
//	git mv old.lock "tab<TAB>.lock"           # no content change
//
// Git writes the tab and the é as escapes in quotes, and a trailing tab
// after a path with a space in ---/+++ lines.
var gitOutput = map[string]string{
	"tab.go->api.pb.go": strings.Join([]string{
		"diff --git \"a/tab\\t.go\" b/api.pb.go",
		"similarity index 70%",
		"rename from \"tab\\t.go\"",
		"rename to api.pb.go",
		"index b414108..dcac687 100644",
		"--- \"a/tab\\t.go\"",
		"+++ b/api.pb.go",
		"@@ -4,3 +4,4 @@",
		" 4",
		" 5",
		" 6",
		"+more",
	}, "\n"),
	"cafe.go->cafe.pb.go": strings.Join([]string{
		"diff --git \"a/caf\\303\\251.go\" \"b/caf\\303\\251.pb.go\"",
		"similarity index 70%",
		"rename from \"caf\\303\\251.go\"",
		"rename to \"caf\\303\\251.pb.go\"",
		"index 0fdf397..28c54b7 100644",
		"--- \"a/caf\\303\\251.go\"",
		"+++ \"b/caf\\303\\251.pb.go\"",
		"@@ -4,3 +4,4 @@ c",
		" d",
		" e",
		" f",
		"+more",
	}, "\n"),
	"dir b/x.go->dir b/x.gen": strings.Join([]string{
		"diff --git a/dir b/x.go b/dir b/x.gen",
		"similarity index 70%",
		"rename from dir b/x.go",
		"rename to dir b/x.gen",
		"index 166015b..e07df13 100644",
		"--- a/dir b/x.go\t",
		"+++ b/dir b/x.gen\t",
		"@@ -4,3 +4,4 @@ i",
		" j",
		" k",
		" l",
		"+more",
	}, "\n"),
	"q b/z.go": strings.Join([]string{
		"diff --git a/q b/z.go b/q b/z.go",
		"index e4c4be9..45e586b 100644",
		"--- a/q b/z.go\t",
		"+++ b/q b/z.go\t",
		"@@ -4,3 +4,4 @@ o",
		" p",
		" q",
		" r",
		"+changed",
	}, "\n"),
	// Staged on top of the base commit: Cargo.lock with six lines, one
	// appended, from `git diff`.
	"Cargo.lock": strings.Join([]string{
		"diff --git a/Cargo.lock b/Cargo.lock",
		"index 0fdf397..0f52a85 100644",
		"--- a/Cargo.lock",
		"+++ b/Cargo.lock",
		"@@ -4,3 +4,4 @@ c",
		" d",
		" e",
		" f",
		"+changed",
	}, "\n"),
	// Committed on top of those, then staged: "mod\tified.go" and
	// "mod\tified.lock" with six lines, one appended to each, and
	// `git mv "src<TAB>.lock" dst.lock` (an ignored name to an ignored name).
	"mod\tified.go": strings.Join([]string{
		"diff --git \"a/mod\\tified.go\" \"b/mod\\tified.go\"",
		"index 166015b..a87740e 100644",
		"--- \"a/mod\\tified.go\"",
		"+++ \"b/mod\\tified.go\"",
		"@@ -4,3 +4,4 @@ i",
		" j",
		" k",
		" l",
		"+changed",
	}, "\n"),
	"mod\tified.lock": strings.Join([]string{
		"diff --git \"a/mod\\tified.lock\" \"b/mod\\tified.lock\"",
		"index 166015b..a87740e 100644",
		"--- \"a/mod\\tified.lock\"",
		"+++ \"b/mod\\tified.lock\"",
		"@@ -4,3 +4,4 @@ i",
		" j",
		" k",
		" l",
		"+changed",
	}, "\n"),
	"src\t.lock->dst.lock": strings.Join([]string{
		"diff --git \"a/src\\t.lock\" b/dst.lock",
		"similarity index 100%",
		"rename from \"src\\t.lock\"",
		"rename to dst.lock",
	}, "\n"),
	"old.lock->tab.lock": strings.Join([]string{
		"diff --git a/old.lock \"b/tab\\t.lock\"",
		"similarity index 100%",
		"rename from old.lock",
		"rename to \"tab\\t.lock\"",
	}, "\n"),
}

// fixtureHeader returns the lines of a fixture up to its first hunk, ---/+++ lines
// aside: what filterDiff keeps of a rename to an ignored name.
func fixtureHeader(section string) string {
	lines := strings.Split(section, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "--- ") || strings.HasPrefix(l, "@@ ") {
			return strings.Join(lines[:i], "\n")
		}
	}
	return section
}

func TestFilterDiffGitOutput(t *testing.T) {
	defaults, err := parseIgnore("")
	require.NoError(t, err)
	fullPath, err := parseIgnore("dir b/x.gen\nq b/z.go\n")
	require.NoError(t, err)

	tests := []struct {
		name        string
		rules       ignoreRules
		sections    []string
		wantKept    []string
		wantIgnored []string
		wantRemoved []string
	}{
		{
			name:        "a quoted rename of a reviewed file to an ignored name keeps its header",
			rules:       defaults,
			sections:    []string{"tab.go->api.pb.go"},
			wantKept:    []string{fixtureHeader(gitOutput["tab.go->api.pb.go"])},
			wantIgnored: []string{"api.pb.go"},
			wantRemoved: []string{gitOutput["tab.go->api.pb.go"]},
		},
		{
			name:        "a non-ASCII rename to an ignored name keeps its header",
			rules:       defaults,
			sections:    []string{"cafe.go->cafe.pb.go"},
			wantKept:    []string{fixtureHeader(gitOutput["cafe.go->cafe.pb.go"])},
			wantIgnored: []string{"café.pb.go"},
			wantRemoved: []string{gitOutput["cafe.go->cafe.pb.go"]},
		},
		{
			name:        "a quoted ignored section doesn't take the reviewed one after it",
			rules:       defaults,
			sections:    []string{"old.lock->tab.lock", "q b/z.go"},
			wantKept:    []string{gitOutput["q b/z.go"]},
			wantIgnored: []string{"tab\t.lock"},
			wantRemoved: []string{gitOutput["old.lock->tab.lock"]},
		},
		{
			name:        "a quoted header after a reviewed file starts a section",
			rules:       defaults,
			sections:    []string{"q b/z.go", "tab.go->api.pb.go", "q b/z.go"},
			wantKept:    []string{gitOutput["q b/z.go"], fixtureHeader(gitOutput["tab.go->api.pb.go"]), gitOutput["q b/z.go"]},
			wantIgnored: []string{"api.pb.go"},
			wantRemoved: []string{gitOutput["tab.go->api.pb.go"]},
		},
		{
			name:        "a rename to a name with b/ in it matches the rule for its full path",
			rules:       fullPath,
			sections:    []string{"dir b/x.go->dir b/x.gen"},
			wantKept:    []string{fixtureHeader(gitOutput["dir b/x.go->dir b/x.gen"])},
			wantIgnored: []string{"dir b/x.gen"},
			wantRemoved: []string{gitOutput["dir b/x.go->dir b/x.gen"]},
		},
		{
			name:        "an unrenamed file with b/ in its name matches the rule for its full path",
			rules:       fullPath,
			sections:    []string{"q b/z.go"},
			wantIgnored: []string{"q b/z.go"},
			wantRemoved: []string{gitOutput["q b/z.go"]},
		},
		{
			name:        "a modified file with a quoted path is dropped when a rule ignores it",
			rules:       defaults,
			sections:    []string{"mod\tified.go", "mod\tified.lock", "q b/z.go"},
			wantKept:    []string{gitOutput["mod\tified.go"], gitOutput["q b/z.go"]},
			wantIgnored: []string{"mod\tified.lock"},
			wantRemoved: []string{gitOutput["mod\tified.lock"]},
		},
		{
			name:        "a quoted ignored rename source to an ignored name is dropped whole",
			rules:       defaults,
			sections:    []string{"src\t.lock->dst.lock", "q b/z.go"},
			wantKept:    []string{gitOutput["q b/z.go"]},
			wantIgnored: []string{"dst.lock"},
			wantRemoved: []string{gitOutput["src\t.lock->dst.lock"]},
		},
		{
			name:     "a file with b/ in its name that no rule names is kept",
			rules:    defaults,
			sections: []string{"q b/z.go"},
			wantKept: []string{gitOutput["q b/z.go"]},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var diff []string
			for _, s := range tt.sections {
				diff = append(diff, gitOutput[s])
			}

			got, ignored, removed := filterDiff(strings.Join(diff, "\n"), tt.rules)

			assert.Equal(t, strings.Join(tt.wantKept, "\n"), got)
			assert.Equal(t, tt.wantIgnored, ignored)
			assert.Equal(t, strings.Join(tt.wantRemoved, "\n"), removed)
		})
	}
}

// A header Bark can't read starts a section and has no known path: it is
// kept whole, never ignored.
func TestFilterDiffKeepsUnreadableHeaders(t *testing.T) {
	rules, err := parseIgnore("")
	require.NoError(t, err)

	tests := []struct {
		name   string
		header string
	}{
		{name: "no paths", header: "diff --git garbage"},
		{name: "unequal paths and no rename lines", header: "diff --git a/x.go b/api.pb.go"},
		{name: "unterminated quote", header: "diff --git \"a/x.go b/api.pb.go"},
		{name: "mixed quoting and no rename lines", header: "diff --git a/api.pb.go \"b/api.pb.go\""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			diff := "diff --git a/go.sum b/go.sum\n+sum\n" + tt.header + "\n+kept\ndiff --git a/main.go b/main.go\n+main"

			got, ignored, removed := filterDiff(diff, rules)

			assert.Equal(t, tt.header+"\n+kept\ndiff --git a/main.go b/main.go\n+main", got)
			assert.Equal(t, []string{"go.sum"}, ignored)
			assert.Equal(t, "diff --git a/go.sum b/go.sum\n+sum", removed)
		})
	}
}

func TestCheckIgnoreFile(t *testing.T) {
	dir := newDivergedRepo(t)
	assert.NoError(t, CheckIgnoreFile(t.Context()), "no file is fine")

	require.NoError(t, os.WriteFile(filepath.Join(dir, IgnoreFileName), []byte("*.snap\n!*.txt\n"), 0o644))
	err := CheckIgnoreFile(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), IgnoreFileName)
	assert.Contains(t, err.Error(), "line 2")
}

// The files that configure Bark's review must stay in the diff, so a pull
// request can't hide its own files, or change how it's reviewed, unseen.
func TestProtectedPathsMatchTheConfigFiles(t *testing.T) {
	assert.Equal(t, []string{IgnoreFileName, filepath.ToSlash(filepath.Join(".bark", "config.toml"))}, protectedPaths)
	assert.Equal(t, filepath.Join("root", filepath.FromSlash(protectedPaths[1])), config.RepoFilePath("root"))
}

func TestBarkignoreCantHideItself(t *testing.T) {
	dir := newDivergedRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".bark"), 0o755))
	for name, content := range map[string]string{
		".barkignore":       ".barkignore\n.bark/\nevil.go\n",
		".bark/config.toml": "min_severity = 'critical'\n",
		"evil.go":           "package evil\n",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), []byte(content), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "hide things")

	r, err := GetReviewDiff(t.Context(), CommitDiff("HEAD"))
	require.NoError(t, err)
	assert.Contains(t, r.Diff, "b/.barkignore")
	assert.Contains(t, r.Diff, "b/.bark/config.toml")
	assert.NotContains(t, r.Diff, "b/evil.go", "valid lines still apply")
	assert.Error(t, CheckIgnoreFile(t.Context()))
}

// Git does the excluding, so a pattern git reads differently from Bark must
// not get past the check for protected paths.
func TestBarkignoreCantHideProtectedPathsFromGit(t *testing.T) {
	patterns := []string{
		"[[:punct:]]barkignore",
		"[[:punct:]]bark/",
		".b**/arkignore",
	}

	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			dir := newDivergedRepo(t)
			require.NoError(t, os.MkdirAll(filepath.Join(dir, ".bark"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".bark", "config.toml"), []byte("min_severity = 'critical'\n"), 0o644))
			require.NoError(t, os.WriteFile(filepath.Join(dir, IgnoreFileName), []byte(pattern+"\n"), 0o644))
			runGit(t, dir, "add", "-A")
			runGit(t, dir, "commit", "-m", "hide things")

			r, err := GetReviewDiff(t.Context(), CommitDiff("HEAD"))
			require.NoError(t, err)
			for _, p := range protectedPaths {
				assert.Contains(t, r.Diff, "b/"+p)
			}
			assert.Error(t, CheckIgnoreFile(t.Context()))
		})
	}
}

// The totals in a pull request description's prompt must count the same
// files as the diff the model sees.
func TestBranchStatsLeaveOutIgnoredFiles(t *testing.T) {
	newRepoWithIgnoreFile(t)

	files, additions, _, err := GetBranchStats(t.Context(), "main")
	require.NoError(t, err)

	// feature.txt, .barkignore, keep.go and Cargo.lock (a negated default);
	// x.snap and go.sum are ignored.
	assert.Equal(t, 4, files)
	assert.Equal(t, 5, additions)

	r, err := GetReviewDiff(t.Context(), BranchDiff("main"))
	require.NoError(t, err)
	assert.Contains(t, r.Stat, "4 files changed", "stats and diff stat agree")
}
