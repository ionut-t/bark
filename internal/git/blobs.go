package git

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// blobIdle is how long a blobReader's git process waits for the next read
// before it stops; the next read starts it again.
const blobIdle = 5 * time.Second

// blobReader reads files at a revision, or in the index, through one git
// cat-file --batch process instead of a git process per file: related-code
// lookup reads hundreds of files for one review, and probes as many paths
// that don't exist (a TypeScript import's candidate extensions, a
// tsconfig.json in every parent directory). The process starts on the
// first read and stops after blobIdle without one, so a long-lived TUI
// doesn't keep it. The zero value is ready to use.
type blobReader struct {
	// idle overrides blobIdle (tests).
	idle time.Duration

	mu    sync.Mutex
	cmd   *exec.Cmd
	in    io.WriteCloser
	out   *bufio.Reader
	timer *time.Timer
	// starts counts the processes started (tests).
	starts int
}

// read returns path at rev (":" for the index), like GetFileContent. A path
// that isn't a file there (missing, a directory, an unknown revision) is
// an error wrapping os.ErrNotExist.
func (b *blobReader) read(ctx context.Context, rev, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if strings.ContainsAny(path, "\n\r") || strings.ContainsAny(rev, " \t\n\r") {
		return GetFileContent(ctx, rev, path) // cat-file takes one name per line
	}

	spec := rev + ":" + path
	if rev == ":" {
		spec = ":" + path
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cmd == nil {
		if err := b.start(ctx); err != nil {
			return GetFileContent(ctx, rev, path)
		}
	}
	b.touch()

	content, err := b.readLocked(spec)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// The pipe broke: drop the process and read this one file the
		// old way; the next read starts a new process.
		b.stop()
		return GetFileContent(ctx, rev, path)
	}

	return content, err
}

func (b *blobReader) readLocked(spec string) ([]byte, error) {
	if _, err := io.WriteString(b.in, spec+"\n"); err != nil {
		return nil, err
	}
	header, err := b.out.ReadString('\n')
	if err != nil {
		return nil, err
	}
	header = strings.TrimSuffix(header, "\n")
	// "<name> missing" or "<name> ambiguous"; else "<oid> <type> <size>".
	if strings.HasSuffix(header, " missing") || strings.HasSuffix(header, " ambiguous") {
		return nil, fmt.Errorf("%s: %w", spec, os.ErrNotExist)
	}
	fields := strings.Fields(header)
	if len(fields) != 3 {
		return nil, fmt.Errorf("git cat-file: unexpected header %q", header)
	}
	size, err := strconv.Atoi(fields[2])
	if err != nil {
		return nil, fmt.Errorf("git cat-file: unexpected header %q", header)
	}
	content := make([]byte, size+1) // the object and a newline
	if _, err := io.ReadFull(b.out, content); err != nil {
		return nil, err
	}
	if fields[1] != "blob" {
		return nil, fmt.Errorf("%s is a %s: %w", spec, fields[1], os.ErrNotExist)
	}
	return content[:size], nil
}

// start starts the git process, in the repository root (b.mu held). It
// isn't tied to ctx: later reads with other contexts share it.
func (b *blobReader) start(ctx context.Context) error {
	root, err := RepoRoot(ctx)
	if err != nil {
		return err
	}
	cmd := exec.Command("git", "cat-file", "--batch")
	cmd.Dir = root
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	b.cmd, b.in, b.out = cmd, in, bufio.NewReaderSize(out, 64<<10)
	b.starts++
	return nil
}

// touch restarts the idle countdown (b.mu held).
func (b *blobReader) touch() {
	idle := b.idle
	if idle == 0 {
		idle = blobIdle
	}
	if b.timer == nil {
		b.timer = time.AfterFunc(idle, b.close)
		return
	}
	b.timer.Reset(idle)
}

// close stops the git process, if running.
func (b *blobReader) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.stop()
}

// stop stops the git process (b.mu held). It's killed, not only sent EOF:
// after a broken read it may be blocked writing output nobody reads.
func (b *blobReader) stop() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.cmd == nil {
		return
	}
	_ = b.in.Close()
	_ = b.cmd.Process.Kill()
	_ = b.cmd.Wait()
	b.cmd, b.in, b.out = nil, nil, nil
}
