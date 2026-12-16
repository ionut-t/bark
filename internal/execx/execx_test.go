// An external test package: execxtest imports execx.
package execx_test

import (
	"context"
	"testing"

	"github.com/ionut-t/bark/v2/internal/execx"
	"github.com/ionut-t/bark/v2/internal/execx/execxtest"
	"github.com/stretchr/testify/assert"
)

func TestCommandContext_SetsWaitDelay(t *testing.T) {
	t.Parallel()

	cmd := execx.CommandContext(t.Context(), "echo", "hello", "world")

	assert.Equal(t, execx.WaitDelay, cmd.WaitDelay)
	assert.Equal(t, []string{"echo", "hello", "world"}, cmd.Args)
}

// Not parallel: the stand-in is put on PATH.
func TestCommandContext_ReturnsSoonAfterCancel(t *testing.T) {
	execxtest.AssertReturnsSoonAfterCancel(t, "holder", func(ctx context.Context) error {
		_, err := execx.CommandContext(ctx, "holder").Output()
		return err
	})
}
