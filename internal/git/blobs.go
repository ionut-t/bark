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
	// idle overrides blobIdle, argv the command (tests).
	idle time.Duration
	argv []string

	// sem is the lock: one read at a time, waited for with a context
	// (see lock).
	semOnce sync.Once
	sem     chan struct{}

	cmd     *exec.Cmd
	in      io.WriteCloser
	rawOut  io.ReadCloser
	out     *bufio.Reader
	timer   *time.Timer
	lastUse time.Time
	// starts counts the processes started (tests).
	starts int
}

// lock takes b's lock, or gives up when ctx ends.
func (b *blobReader) lock(ctx context.Context) error {
	b.semOnce.Do(func() { b.sem = make(chan struct{}, 1) })
	select {
	case b.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *blobReader) unlock() { <-b.sem }

// read returns path at rev (":" for the index), like GetFileContent. A path
// that isn't a file there (missing, a directory, an unknown revision) is
// an error wrapping os.ErrNotExist. When ctx ends, waiting or mid-read, it
// returns ctx's error, and a read cut short kills the process (its reply
// would otherwise be the next read's) and closes our ends of its pipes: a
// child of git's, such as the git fetch of a partial clone's missing
// blob, may hold the other end open after git dies.
func (b *blobReader) read(ctx context.Context, rev, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if strings.ContainsAny(path, "\x00\n\r") || strings.ContainsAny(rev, "\x00 \t\n\r") {
		// cat-file takes one name per line, and a NUL would end it early.
		return GetFileContent(ctx, rev, path)
	}

	spec := rev + ":" + path
	if rev == ":" {
		spec = ":" + path
	}

	if err := b.lock(ctx); err != nil {
		return nil, err
	}
	defer b.unlock()
	// lock picks either way when ctx ended just as the lock came free:
	// an expired read mustn't go on to kill the healthy process.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.cmd == nil {
		if err := b.start(ctx); err != nil {
			return GetFileContent(ctx, rev, path)
		}
	}
	b.lastUse = time.Now()

	proc, in, out := b.cmd.Process, b.in, b.rawOut
	kill := context.AfterFunc(ctx, func() {
		_ = proc.Kill()
		_ = in.Close()
		_ = out.Close()
	})
	content, err := b.readLocked(spec)
	if !kill() {
		b.stop() // killed, perhaps after its reply: don't reuse it
		return nil, ctx.Err()
	}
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
	argv := b.argv
	if argv == nil {
		argv = []string{"git", "cat-file", "--batch"}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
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
	b.cmd, b.in, b.rawOut, b.out = cmd, in, out, bufio.NewReaderSize(out, 64<<10)
	b.starts++
	b.timer = time.AfterFunc(b.idleTime(), b.idleClose)
	return nil
}

func (b *blobReader) idleTime() time.Duration {
	if b.idle > 0 {
		return b.idle
	}
	return blobIdle
}

// idleClose is the idle timer's callback: it stops the process if no read
// came for the idle time, else waits again for what remains. A read only
// records when it came, so a callback already waiting for the lock when a
// read arrives sees it.
func (b *blobReader) idleClose() {
	_ = b.lock(context.Background())
	defer b.unlock()
	if b.cmd == nil {
		return
	}
	if left := b.idleTime() - time.Since(b.lastUse); left > 0 {
		b.timer.Reset(left)
		return
	}
	b.stop()
}

// close stops the process, if running.
func (b *blobReader) close() {
	_ = b.lock(context.Background())
	defer b.unlock()
	b.stop()
}

// stop stops the git process (lock held). It's killed, not only sent EOF:
// after a broken read it may be blocked writing output nobody reads.
// Our pipe ends are closed explicitly before reaping it. Wait doesn't wait
// for a child of git's that holds the other ends (these are plain pipes);
// a read does, which is why read's cancellation closes them too.
func (b *blobReader) stop() {
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	if b.cmd == nil {
		return
	}
	_ = b.in.Close()
	_ = b.rawOut.Close()
	_ = b.cmd.Process.Kill()
	_ = b.cmd.Wait()
	b.cmd, b.in, b.rawOut, b.out = nil, nil, nil, nil
}
