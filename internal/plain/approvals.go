package plain

import (
	"context"
	"fmt"
	"io"

	"github.com/ionut-t/bark/v2/internal/prreview"
)

// withdrawFunc dismisses Bark's earlier approvals (prreview.Withdraw).
type withdrawFunc func(ctx context.Context, approvals []prreview.Approval, head, why string) (int, error)

// withdrawForSettings dismisses Bark's earlier approvals of a pull request
// at head, when approve (--comment --approve) and settings finds it now
// changes Bark's own settings: a review with nothing to review doesn't get
// to the approval's own check, and the approvals came from a review that
// read the old ones.
func withdrawForSettings(w io.Writer, approve bool, settings *settingsCheck, approvals []prreview.Approval, head string, withdraw withdrawFunc) {
	if !approve || len(approvals) == 0 {
		return
	}
	if ok, why := settings.result(); !ok {
		withdrawApprovals(w, approvals, head, why, withdraw)
	}
}

// withdrawApprovals dismisses Bark's earlier approvals of a pull request
// once a review of head doesn't approve it, for why, and says so on w.
func withdrawApprovals(w io.Writer, approvals []prreview.Approval, head, why string, withdraw withdrawFunc) {
	if len(approvals) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	n, err := withdraw(ctx, approvals, head, why)
	if n > 0 {
		_, _ = fmt.Fprintf(w, "bark: withdrew Bark's %d earlier approval(s): %s\n", n, why)
	}
	if err != nil {
		_, _ = fmt.Fprintf(w, "bark: warning: couldn't withdraw %d earlier approval(s), so they still approve the pull request: %v\n",
			len(approvals)-n, err)
	}
}
