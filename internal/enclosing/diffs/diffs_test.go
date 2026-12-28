package diffs

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestNewFilePath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want string
	}{
		{name: "git path", line: "+++ b/x.go", want: "x.go"},
		{name: "git path with spaces", line: "+++ b/my file.go\t", want: "my file.go"},
		{name: "quoted", line: "+++ \"b/caf\\303\\251.go\"", want: "caf\u00e9.go"},
		{name: "quoted with a timestamp", line: "+++ \"new/caf\\303\\251.go\"\t2026-12-21 17:43:46.000000000 +0100", want: "new/caf\u00e9.go"},
		{name: "deleted", line: "+++ /dev/null", want: ""},
		{name: "plain diff timestamp", line: "+++ new/x.go\t2026-12-21 17:43:46.000000000 +0100", want: "new/x.go"},
		{name: "plain diff timestamp, no fraction", line: "+++ new/x.go\t2026-12-21 17:43:46", want: "new/x.go"},
		{name: "plain diff deletion", line: "+++ /dev/null\t1970-01-01 01:00:00.000000000 +0100", want: ""},
		{name: "plain diff path with spaces", line: "+++ new/my file.go\t2026-12-21 17:43:46", want: "new/my file.go"},
		{name: "b/ prefix of a plain diff is stripped", line: "+++ b/x.go\t2026-12-21 17:43:46", want: "x.go"},
		{name: "bad quote", line: "+++ \"b/x", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, NewFilePath(tt.line))
		})
	}
}

func TestChangedFiles(t *testing.T) {
	t.Parallel()

	diff := "" +
		"diff --git a/real.go b/real.go\n" +
		"--- a/real.go\n" +
		"+++ b/real.go\n" +
		"@@ -1 +1,3 @@\n" +
		" package p\n" +
		"+++ x.go\n" +
		"+++ b/fake.go\n" +
		"diff --git a/gone.go b/gone.go\n" +
		"deleted file mode 100644\n" +
		"--- a/gone.go\n" +
		"+++ /dev/null\n" +
		"@@ -1 +0,0 @@\n" +
		"-package gone\n"

	assert.Equal(t, map[string]bool{"real.go": true}, ChangedFiles(diff))
}

// crlf turns a diff's LF line endings into CRLF.
func crlf(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") }

const (
	gitMulti = "" +
		"diff --git a/caf\u00e9 x.go b/caf\u00e9 x.go\n" +
		"--- \"a/caf\\303\\251 x.go\"\n" +
		"+++ \"b/caf\\303\\251 x.go\"\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package p\n" +
		"+var a = 1\n" +
		" var b = 2\n" +
		"diff --git a/old.go b/new.go\n" +
		"similarity index 90%\n" +
		"rename from old.go\n" +
		"rename to new.go\n" +
		"--- a/old.go\n" +
		"+++ b/new.go\n" +
		"@@ -1 +1,2 @@\n" +
		" package q\n" +
		"+var c = 3\n"

	// plainTimestamped is what `diff -ruN old new` prints.
	plainTimestamped = "" +
		"diff -ruN old/a.go new/a.go\n" +
		"--- old/a.go\t2026-12-21 17:40:01.000000000 +0100\n" +
		"+++ new/a.go\t2026-12-21 17:43:46.000000000 +0100\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package a\n" +
		"+var x = 1\n" +
		" var y = 2\n" +
		"diff -ruN old/b.go new/b.go\n" +
		"--- old/b.go\t2026-12-21 17:40:01.000000000 +0100\n" +
		"+++ new/b.go\t2026-12-21 17:43:46.000000000 +0100\n" +
		"@@ -1 +1,2 @@\n" +
		" package b\n" +
		"+var z = 3\n" +
		"diff -ruN old/c.go new/c.go\n" +
		"--- old/c.go\t2026-12-21 17:40:01.000000000 +0100\n" +
		"+++ new/c.go\t1970-01-01 01:00:00.000000000 +0100\n" +
		"@@ -1 +0,0 @@\n" +
		"-package c\n"

	plainTwoFiles = "" +
		"diff -ruN old/a.go new/a.go\n" +
		"--- old/a.go\n" +
		"+++ b/a.go\n" +
		"@@ -1,2 +1,3 @@\n" +
		" package a\n" +
		"+var x = 1\n" +
		" var y = 2\n" +
		"diff -ruN old/b.go new/b.go\n" +
		"--- old/b.go\n" +
		"+++ b/b.go\n" +
		"@@ -1 +1,2 @@\n" +
		" package b\n" +
		"+var z = 3\n"
)

func TestChangedFilesHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		diff string
		want []string
	}{
		{
			name: "pure rename",
			diff: "diff --git a/old.go b/new.go\nsimilarity index 100%\nrename from old.go\nrename to new.go\n",
			want: []string{"new.go"},
		},
		{
			name: "rename with a hunk",
			diff: "diff --git a/old.go b/new.go\nsimilarity index 90%\nrename from old.go\nrename to new.go\n" +
				"--- a/old.go\n+++ b/new.go\n@@ -1 +1,2 @@\n a\n+b\n",
			want: []string{"new.go"},
		},
		{
			name: "copy",
			diff: "diff --git a/old.go b/copy.go\nsimilarity index 100%\ncopy from old.go\ncopy to copy.go\n",
			want: []string{"copy.go"},
		},
		{
			name: "quoted rename to path",
			diff: "diff --git \"a/old.go\" \"b/caf\\303\\251 x.go\"\nsimilarity index 100%\nrename from old.go\n" +
				"rename to \"caf\\303\\251 x.go\"\n",
			want: []string{"caf\u00e9 x.go"},
		},
		{
			name: "mode only",
			diff: "diff --git a/run.sh b/run.sh\nold mode 100644\nnew mode 100755\n",
			want: []string{"run.sh"},
		},
		{
			name: "binary change",
			diff: "diff --git a/img.png b/img.png\nindex 1..2 100644\nBinary files a/img.png and b/img.png differ\n",
			want: []string{"img.png"},
		},
		{
			name: "binary deletion",
			diff: "diff --git a/img.png b/img.png\ndeleted file mode 100644\nindex 1..0\nBinary files a/img.png and /dev/null differ\n",
		},
		{
			name: "deletion",
			diff: "diff --git a/gone.go b/gone.go\ndeleted file mode 100644\n--- a/gone.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n",
		},
		{
			name: "spaces and no other header",
			diff: "diff --git a/my file.go b/my file.go\nold mode 100644\nnew mode 100755\n",
			want: []string{"my file.go"},
		},
		{
			name: "mode only, path with spaces",
			diff: "diff --git a/my file.sh b/my file.sh\nold mode 100644\nnew mode 100755\n",
			want: []string{"my file.sh"},
		},
		{
			name: "binary change, path with spaces",
			diff: "diff --git a/my file.sh b/my file.sh\nindex 1..2 100644\nBinary files a/my file.sh and b/my file.sh differ\n",
			want: []string{"my file.sh"},
		},
		{
			name: "a and b paths differ",
			diff: "diff --git a/x.go b/y.go\nold mode 100644\nnew mode 100755\n",
		},
		{
			name: "quoted diff line",
			diff: "diff --git \"a/x\\303\\251.go\" \"b/x\\303\\251.go\"\nold mode 100644\nnew mode 100755\n",
			want: []string{"x\u00e9.go"},
		},
		{
			name: "quoted diff line, path with spaces and a quote",
			diff: "diff --git \"a/my \\\"f\\303\\251\\\" file.go\" \"b/my \\\"f\\303\\251\\\" file.go\"\nold mode 100644\nnew mode 100755\n",
			want: []string{"my \"f\u00e9\" file.go"},
		},
		{
			name: "quoted diff line, halves differ",
			diff: "diff --git \"a/x\\303\\251.go\" \"b/y\\303\\251.go\"\nold mode 100644\nnew mode 100755\n",
		},
		{
			name: "quoted diff line, one half unquoted",
			diff: "diff --git \"a/x\\303\\251.go\" b/x\u00e9.go\nold mode 100644\nnew mode 100755\n",
		},
		{
			name: "binary change to a file named like a deletion",
			diff: "diff --git a/dir and /dev/null b/dir and /dev/null\nindex 1..2 100644\nBinary files a/dir and /dev/null and b/dir and /dev/null differ\n",
			want: []string{"dir and /dev/null"},
		},
		{
			name: "quoted diff line, name ends in a quote and a space",
			diff: "diff --git \"a/x\\\" \" \"b/x\\\" \"\nold mode 100644\nnew mode 100755\n",
			want: []string{"x\" "},
		},
		{
			name: "bad hunk header, then a header pair, then another file",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ nonsense @@\n--- old\n+++ b/fake.go\n" +
				"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+z\n",
			want: []string{"a.go", "b.go"},
		},
		{
			name: "mode only, then a combined diff",
			diff: "diff --git a/m.sh b/m.sh\nold mode 100644\nnew mode 100755\n" +
				"diff --cc c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -1,2 -1,2 +1,3 @@@\n  a\n++b\n",
			want: []string{"m.sh", "c.go"},
		},
		{
			name: "mode only, then a --combined diff",
			diff: "diff --git a/m.sh b/m.sh\nold mode 100644\nnew mode 100755\n" +
				"diff --combined c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -1,2 -1,2 +1,3 @@@\n  a\n++b\n",
			want: []string{"m.sh", "c.go"},
		},
		{
			name: "plain diff, bad hunk header: later files without a diff line are left out",
			diff: "--- a/a.go\n+++ b/a.go\n@@ nonsense @@\n+x\n" +
				"--- a/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+z\n",
			want: []string{"a.go"},
		},
		{
			name: "combined mode-only change, no +++ header",
			diff: "diff --cc run.sh\nmode 100644,100644..100755\n",
			want: []string{"run.sh"},
		},
		{
			name: "combined path with a space, no +++ header",
			diff: "diff --combined my run.sh\nmode 100644,100644..100755\n",
			want: []string{"my run.sh"},
		},
		{
			name: "quoted combined path, no +++ header",
			diff: "diff --cc \"caf\\303\\251.sh\"\nmode 100644,100644..100755\n",
			want: []string{"café.sh"},
		},
		{
			name: "combined path that doesn't unquote is left out",
			diff: "diff --cc \"bad\nmode 100644,100644..100755\n",
			want: []string{},
		},
		{
			name: "combined +++ header wins over the diff --cc path",
			diff: "diff --cc old.go\nindex 1,2..3\n--- a/old.go\n+++ b/new.go\n@@@ -1,2 -1,2 +1,3 @@@\n  a\n++b\n",
			want: []string{"new.go"},
		},
		{
			name: "combined deletion is left out",
			diff: "diff --cc gone.go\ndeleted file mode 100644,100644\n",
			want: []string{},
		},
		{
			name: "git diff with added, modified and deleted files",
			diff: "diff --git a/add.go b/add.go\nnew file mode 100644\n--- /dev/null\n+++ b/add.go\n@@ -0,0 +1 @@\n+x\n" +
				"diff --git a/mod.go b/mod.go\n--- a/mod.go\n+++ b/mod.go\n@@ -1 +1 @@\n-x\n+y\n" +
				"diff --git a/del.go b/del.go\ndeleted file mode 100644\n--- a/del.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n",
			want: []string{"add.go", "mod.go"},
		},
		{
			name: "quoted plus header",
			diff: "diff --git a/x b/x\n--- \"a/caf\\303\\251.go\"\n+++ \"b/caf\\303\\251.go\"\n@@ -1 +1 @@\n-a\n+b\n",
			want: []string{"caf\u00e9.go"},
		},
		{
			name: "git diff with CRLF",
			diff: crlf(gitMulti),
			want: []string{"caf\u00e9 x.go", "new.go"},
		},
		{
			name: "plain diff, one hunk per file",
			diff: plainTwoFiles,
			want: []string{"a.go", "b.go"},
		},
		{
			name: "plain diff with timestamps",
			diff: plainTimestamped,
			want: []string{"new/a.go", "new/b.go", "new/c.go"},
		},
		{
			name: "plain diff, two hunks in the first file",
			diff: "--- old/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n a\n+b\n@@ -10 +11,2 @@\n j\n+k\n--- old/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+c\n",
			want: []string{"a.go", "b.go"},
		},
		{
			name: "plain diff with no newline marker",
			diff: "--- old/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file\n--- old/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+c\n",
			want: []string{"a.go", "b.go"},
		},
		{
			name: "plain diff, Cargo.toml second",
			diff: "--- old/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n a\n+b\n--- old/Cargo.toml\n+++ b/Cargo.toml\n@@ -1 +1,2 @@\n [package]\n+x = 1\n",
			want: []string{"a.go", "Cargo.toml"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			want := map[string]bool{}
			for _, p := range tt.want {
				want[p] = true
			}

			assert.Equal(t, want, ChangedFiles(tt.diff))
		})
	}
}

func TestAddedLinesSections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		diff string
		want map[string]map[int]bool
	}{
		{
			name: "git diff",
			diff: gitMulti,
			want: map[string]map[int]bool{"caf\u00e9 x.go": {2: true}, "new.go": {2: true}},
		},
		{
			name: "git diff with CRLF",
			diff: crlf(gitMulti),
			want: map[string]map[int]bool{"caf\u00e9 x.go": {2: true}, "new.go": {2: true}},
		},
		{
			name: "plain diff, one hunk per file",
			diff: plainTwoFiles,
			want: map[string]map[int]bool{"a.go": {2: true}, "b.go": {2: true}},
		},
		{
			name: "plain diff with timestamps",
			diff: plainTimestamped,
			want: map[string]map[int]bool{"new/a.go": {2: true}, "new/b.go": {2: true}},
		},
		{
			name: "plain diff, two hunks in the first file",
			diff: "--- old/a.go\n+++ b/a.go\n@@ -1 +1,2 @@\n a\n+b\n@@ -10 +11,2 @@\n j\n+k\n--- old/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+c\n",
			want: map[string]map[int]bool{"a.go": {2: true, 12: true}, "b.go": {2: true}},
		},
		{
			name: "plain diff with no newline marker",
			diff: "--- old/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n\\ No newline at end of file\n+b\n\\ No newline at end of file\n--- old/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+c\n",
			want: map[string]map[int]bool{"a.go": {1: true}, "b.go": {2: true}},
		},
		{
			name: "added line that looks like a header",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,3 @@\n a\n+++ x.go\n+++ b/fake.go\n",
			want: map[string]map[int]bool{"a.go": {2: true, 3: true}},
		},
		{
			name: "unparsable hunk header credits nothing",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ nonsense @@\n+x\n+++ b/fake.go\n+y\n" +
				"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+z\n",
			want: map[string]map[int]bool{"b.go": {2: true}},
		},
		{
			name: "bad hunk header, then a header pair, then another file",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ nonsense @@\n--- old\n+++ b/fake.go\n@@ -1 +1,2 @@\n a\n+y\n" +
				"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1,2 @@\n a\n+z\n",
			want: map[string]map[int]bool{"b.go": {2: true}},
		},
		{
			name: "combined diff gets no added lines",
			diff: "diff --git a/m.sh b/m.sh\nold mode 100644\nnew mode 100755\n" +
				"diff --cc c.go\nindex 1,2..3\n--- a/c.go\n+++ b/c.go\n@@@ -1,2 -1,2 +1,3 @@@\n  a\n++b\n",
			want: map[string]map[int]bool{},
		},
		{
			name: "text after the closing @@ of a hunk header",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@junk\n a\n+x\n",
			want: map[string]map[int]bool{},
		},
		{
			name: "a hunk header number too large to read",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,99999999999999999999 @@\n a\n+x\n",
			want: map[string]map[int]bool{},
		},
		{
			// The old start isn't used, but a header with a number Bark
			// can't read isn't trusted for the others.
			name: "a hunk header's old start too large to read",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -99999999999999999999 +1,2 @@\n a\n+x\n",
			want: map[string]map[int]bool{},
		},
		{
			name: "function name after the closing @@",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,2 @@ func f()\n a\n+x\n",
			want: map[string]map[int]bool{"a.go": {2: true}},
		},
		{
			name: "plain diff of an emptied file keeps no added lines",
			diff: plainTimestamped[strings.Index(plainTimestamped, "diff -ruN old/c.go"):],
			want: map[string]map[int]bool{},
		},
		{
			name: "deleted file",
			diff: "diff --git a/g.go b/g.go\ndeleted file mode 100644\n--- a/g.go\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n",
			want: map[string]map[int]bool{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, AddedLines(tt.diff))
		})
	}
}

func TestMovedFilesSections(t *testing.T) {
	t.Parallel()

	quoted := "diff --git \"a/caf\\303\\251.go\" b/new.go\nrename from \"caf\\303\\251.go\"\nrename to new.go\n"

	tests := []struct {
		name string
		diff string
		want []Move
	}{
		{
			name: "rename and copy",
			diff: "diff --git a/a.go b/b.go\nrename from a.go\nrename to b.go\n" +
				"diff --git a/c.go b/d.go\ncopy from c.go\ncopy to d.go\n",
			want: []Move{{"a.go", "b.go", false}, {"c.go", "d.go", true}},
		},
		{
			name: "quoted",
			diff: quoted,
			want: []Move{{"caf\u00e9.go", "new.go", false}},
		},
		{
			name: "CRLF",
			diff: crlf(quoted),
			want: []Move{{"caf\u00e9.go", "new.go", false}},
		},
		{
			name: "CRLF git diff",
			diff: crlf(gitMulti),
			want: []Move{{"old.go", "new.go", false}},
		},
		{
			name: "rename lines inside a hunk are content",
			diff: "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1,3 @@\n a\n+rename from x\n+rename to y\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, MovedFiles(tt.diff))
		})
	}
}

// A rename line's path is taken as it is: no tab, prefix or /dev/null is
// read into it, and a quote that doesn't decode gives no path.
func TestChangedFiles_RenameQuoting(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		to   string
		want map[string]bool
	}{
		{name: "every short escape", to: `"\a\b\t\n\v\f\r\"\\.go"`, want: map[string]bool{"\a\b\t\n\v\f\r\"\\.go": true}},
		{name: "octal bytes that aren't UTF-8", to: `"\377\001.go"`, want: map[string]bool{"\xff\x01.go": true}},
		{name: "a leading b/ is kept", to: "b/x.go", want: map[string]bool{"b/x.go": true}},
		{name: "a tab is kept", to: "x.go\t", want: map[string]bool{"x.go\t": true}},
		{name: "a bad escape", to: `"\q.go"`, want: map[string]bool{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, ChangedFiles("diff --git a/old.go b/new.go\nrename from old.go\nrename to "+tt.to+"\n"))
		})
	}
}

func TestBinaryFiles(t *testing.T) {
	diff := "diff --git a/uv.lock b/uv.lock\nindex 1..2 100644\nBinary files a/uv.lock and b/uv.lock differ\n" +
		"diff --git a/gone.lock b/gone.lock\ndeleted file mode 100644\nindex 1..0\nBinary files a/gone.lock and /dev/null differ\n" +
		"diff --git a/old.lock b/new.lock\nsimilarity index 90%\nrename from old.lock\nrename to new.lock\nindex 1..2 100644\nBinary files a/old.lock and b/new.lock differ\n" +
		"diff --git a/kept.lock b/copy.lock\nsimilarity index 90%\ncopy from kept.lock\ncopy to copy.lock\nindex 1..2 100644\nBinary files a/kept.lock and b/copy.lock differ\n" +
		"diff --git a/patch.lock b/patch.lock\nindex 1..2 100644\nGIT binary patch\nliteral 1\nIcmZ\n" +
		"diff --git a/text.lock b/text.lock\n--- a/text.lock\n+++ b/text.lock\n@@ -1,1 +1,1 @@\n Binary files a/x and b/x differ\n"

	assert.Equal(t, []string{"uv.lock", "gone.lock", "old.lock", "new.lock", "copy.lock", "patch.lock"}, BinaryFiles(diff))
}
