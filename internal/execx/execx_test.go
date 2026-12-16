package execx

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandContext_SetsWaitDelay(t *testing.T) {
	t.Parallel()

	cmd := CommandContext(t.Context(), "echo", "hello", "world")

	assert.Equal(t, WaitDelay, cmd.WaitDelay)
	assert.Equal(t, []string{"echo", "hello", "world"}, cmd.Args)
}

func TestCommandContext_ReturnsWhenChildHoldsOutputOpen(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script")
	}

	dir := t.TempDir()
	started := filepath.Join(dir, "holder.started")

	script := "(: > \"$HOLDER_STARTED\" || exit 1; i=0; while [ -e \"$HOLDER_STARTED\" ] && [ $i -lt 20 ]; do sleep 1; i=$((i+1)); done) &\n" +
		"exec sleep 20\n"

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	done := make(chan struct{})
	var callErr error
	go func() {
		defer close(done)

		cmd := CommandContext(ctx, "sh", "-c", script)
		cmd.Env = append(os.Environ(), "HOLDER_STARTED="+started)
		_, callErr = cmd.Output()
	}()

	t.Cleanup(func() {
		cancel()
		_ = os.Remove(started)
		<-done
	})

	startup := time.NewTimer(5 * time.Second)
	defer startup.Stop()

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		if _, err := os.Stat(started); err == nil {
			break
		}

		select {
		case <-done:
			t.Fatalf("command exited before holder started: %v", callErr)
		case <-startup.C:
			t.Fatal("the command never started the child that holds its output")
		case <-poll.C:
		}
	}

	cancelledAt := time.Now()
	cancel()
	<-done
	elapsed := time.Since(cancelledAt)

	require.Error(t, callErr)
	assert.GreaterOrEqual(t, elapsed, WaitDelay, "returned without waiting on the output, so nothing held it open")
	assert.Less(t, elapsed, WaitDelay+4*time.Second, "waited on the child holding the output past WaitDelay")
}
