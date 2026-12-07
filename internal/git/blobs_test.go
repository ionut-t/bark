package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Related-code lookup reads hundreds of files per review, most of them
// candidates that don't exist; each read was a git process (two with the
// repository check). They now share one cat-file process.
func TestReviewDiff_ReadsFilesInOneProcess(t *testing.T) {
	dir := newDivergedRepo(t)
	for i := range 20 {
		require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.txt", i)), fmt.Appendf(nil, "file %d\n", i), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "files")

	r, err := GetReviewDiff(t.Context(), CommitDiff("HEAD"))
	require.NoError(t, err)

	for i := range 20 {
		content, err := r.RepoFile(t.Context(), fmt.Sprintf("f%d.txt", i))
		require.NoError(t, err)
		assert.Equal(t, fmt.Sprintf("file %d\n", i), string(content))

		_, err = r.RepoFile(t.Context(), fmt.Sprintf("missing%d.ts", i))
		require.Error(t, err)
	}
	content, err := r.NewSideFile(t.Context(), "f3.txt")
	require.NoError(t, err)
	assert.Equal(t, "file 3\n", string(content))

	assert.Equal(t, 1, r.files.blobs.starts)
}

func TestBlobReader(t *testing.T) {
	dir := newDivergedRepo(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub dir"), 0o755))
	files := map[string]string{
		"sub dir/a b.ts":  "spaces\n",
		"empty.txt":       "",
		"no-newline.txt":  "last line",
		"binary.bin":      "a\x00b\nc",
		"line\nbreak.txt": "newline in the name\n",
	}
	for name, content := range files {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "files")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty.txt"), []byte("staged\n"), 0o644))
	runGit(t, dir, "add", "empty.txt")

	b := &blobReader{}
	t.Cleanup(b.close)
	for name, want := range files {
		got, err := b.read(t.Context(), "HEAD", name)
		require.NoError(t, err, name)
		assert.Equal(t, want, string(got), name)
	}

	t.Run("the index", func(t *testing.T) {
		got, err := b.read(t.Context(), ":", "empty.txt")
		require.NoError(t, err)
		assert.Equal(t, "staged\n", string(got))
	})

	t.Run("missing files, directories and revisions are errors", func(t *testing.T) {
		for _, c := range [][2]string{{"HEAD", "missing.txt"}, {"HEAD", "sub dir"}, {"no-such-rev", "base.txt"}, {":", "missing.txt"}} {
			_, err := b.read(t.Context(), c[0], c[1])
			assert.ErrorIs(t, err, os.ErrNotExist, c)
		}
		got, err := b.read(t.Context(), "HEAD", "base.txt")
		require.NoError(t, err, "a miss leaves the process usable")
		assert.Equal(t, "base\n", string(got))
	})

	t.Run("concurrent reads", func(t *testing.T) {
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for name, want := range files {
					got, err := b.read(t.Context(), "HEAD", name)
					assert.NoError(t, err)
					assert.Equal(t, want, string(got))
				}
			})
		}
		wg.Wait()
	})

	t.Run("stops when idle and starts again on the next read", func(t *testing.T) {
		b := &blobReader{idle: 10 * time.Millisecond}
		t.Cleanup(b.close)
		_, err := b.read(t.Context(), "HEAD", "base.txt")
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			b.mu.Lock()
			defer b.mu.Unlock()
			return b.cmd == nil
		}, time.Second, 5*time.Millisecond)

		got, err := b.read(t.Context(), "HEAD", "base.txt")
		require.NoError(t, err)
		assert.Equal(t, "base\n", string(got))
		assert.Equal(t, 2, b.starts)
	})

	t.Run("a cancelled context reads nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := b.read(ctx, "HEAD", "base.txt")
		assert.ErrorIs(t, err, context.Canceled)
	})
}
