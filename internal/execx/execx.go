// Package execx wraps os/exec so context-bound commands don't outlive their
// deadline when a child process keeps their output pipes open.
package execx

import (
	"context"
	"os/exec"
	"time"
)

// WaitDelay is how long a command's output is waited for once its context
// has killed it: a process it started, such as a lazy fetch in a partial
// clone or a credential helper, can keep stdout or stderr open past the
// deadline.
const WaitDelay = time.Second

// CommandContext returns exec.CommandContext(ctx, name, args...) with
// WaitDelay set so waiting on the command's I/O doesn't block past the
// context's deadline when a descendant holds stdout or stderr open.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = WaitDelay
	return cmd
}
