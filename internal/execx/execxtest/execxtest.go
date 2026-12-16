// Package execxtest checks, in tests, that a command run through execx
// returns soon after cancellation while a process it started keeps its
// output open.
package execxtest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/execx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// holderScript is the stand-in command. It starts a child that inherits
// stdout and stderr, writes the started marker, and holds the output open
// while the keepalive file exists (20s at most); the command itself then
// sleeps until it is killed. Sleeps are whole seconds, all POSIX sleep
// promises. The paths come in through the environment so they stay data,
// whatever characters the temp dir has.
//
// The test creates the keepalive file and cleanup removes it, so a holder
// that starts late still finds it gone and exits: only the test decides
// when the holder stops, and the child's own marker only says it started.
const holderScript = "#!/bin/sh\n" +
	"(: > \"$HOLDER_STARTED\" || exit 1; i=0; while [ -e \"$HOLDER_KEEPALIVE\" ] && [ $i -lt 20 ]; do sleep 1; i=$((i+1)); done) &\n" +
	"exec sleep 20\n"

// startupTimeout is how long the stand-in has to start its holder.
const startupTimeout = 5 * time.Second

// AssertReturnsSoonAfterCancel puts a stand-in for the command name on
// PATH whose child keeps the output open, runs call with a context, waits
// until the holder has started, cancels the context, and checks that call
// fails about execx.WaitDelay later instead of waiting on the holder.
//
// It sets environment variables, so the test can't be parallel.
func AssertReturnsSoonAfterCancel(t *testing.T, name string, call func(context.Context) error) {
	t.Helper()

	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}

	bin := t.TempDir()
	started := filepath.Join(bin, "holder.started")
	keepalive := filepath.Join(bin, "holder.keepalive")
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(holderScript), 0o755))
	require.NoError(t, os.WriteFile(keepalive, nil, 0o644))

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOLDER_STARTED", started)
	t.Setenv("HOLDER_KEEPALIVE", keepalive)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var (
		callErr  error
		returned time.Time
	)
	done := make(chan struct{})
	go func() {
		defer close(done)

		callErr = call(ctx)
		// Taken here, not when the test sees done, so scheduling delay
		// after the call returns isn't counted.
		returned = time.Now()
	}()

	// Removing the keepalive file stops the holder: unlike a kill by pid,
	// it can't reach an unrelated process if the holder exited long ago.
	// Waiting for done ensures the call finishes before t.Setenv restores
	// PATH and t.TempDir removes bin.
	t.Cleanup(func() {
		cancel()
		_ = os.Remove(keepalive)
		<-done
	})

	waitForHolder(t, started, done, &callErr)

	cancelledAt := time.Now()
	cancel()
	<-done
	elapsed := returned.Sub(cancelledAt)

	require.Error(t, callErr)

	// Returning sooner than execx.WaitDelay after cancellation means
	// nothing held the output open after the kill. Taking that long is
	// only a sign that something did: a slow runner could take it too.
	assert.GreaterOrEqual(t, elapsed, execx.WaitDelay, "returned without waiting on the output, so nothing held it open")
	assert.Less(t, elapsed, execx.WaitDelay+4*time.Second, "waited on the child holding the output past WaitDelay")
}

// waitForHolder waits until the started marker exists, failing the test if
// the call returns first or the holder doesn't start within startupTimeout.
// callErr is read only once done is closed.
func waitForHolder(t *testing.T, started string, done <-chan struct{}, callErr *error) {
	t.Helper()

	startup := time.NewTimer(startupTimeout)
	defer startup.Stop()

	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()

	for {
		if _, err := os.Stat(started); err == nil {
			return
		}

		select {
		case <-done:
			t.Fatalf("the command returned before its holder started: %v", *callErr)
		case <-startup.C:
			t.Fatal("the stand-in never started the child that holds its output")
		case <-poll.C:
		}
	}
}
