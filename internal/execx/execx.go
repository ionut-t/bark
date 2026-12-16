// Package execx wraps os/exec so descendants cannot keep exec-managed
// output pipes open indefinitely after cancellation or command exit.
package execx

import (
	"context"
	"os/exec"
	"time"
)

// WaitDelay bounds the extra wait for exec-managed pipes after the context
// is done or Wait observes that the command has exited, whichever comes
// first (for example, when a lazy fetch in a partial clone or a credential
// helper keeps stdout or stderr open).
const WaitDelay = time.Second

// CommandContext returns exec.CommandContext(ctx, name, args...) with
// WaitDelay set so a descendant cannot keep exec-managed stdout or stderr
// pipes open indefinitely after cancellation or command exit.
func CommandContext(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = WaitDelay
	return cmd
}
