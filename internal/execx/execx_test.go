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

	t.Cleanup(func() { _ = os.Remove(started) })

	const deadline = 200 * time.Millisecond

	start := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), deadline)
	defer cancel()

	cmd := CommandContext(ctx, "sh", "-c", script)
	cmd.Env = append(os.Environ(), "HOLDER_STARTED="+started)

	_, err := cmd.Output()
	elapsed := time.Since(start)

	_, statErr := os.Stat(started)
	require.NoError(t, statErr, "the command never started the child that holds its output")

	require.Error(t, err)
	assert.GreaterOrEqual(t, elapsed, deadline+WaitDelay, "returned without waiting on the output, so nothing held it open")
	assert.Less(t, elapsed, deadline+WaitDelay+4*time.Second, "waited on the child holding the output past the deadline")
}
