package plain

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/ionut-t/bark/v2/internal/prreview"
	"github.com/stretchr/testify/assert"
)

// A review that doesn't approve withdraws Bark's earlier approvals and
// says so; with none, nothing is called.
func TestWithdrawApprovals(t *testing.T) {
	t.Parallel()

	approvals := []prreview.Approval{{ID: 1, Commit: "aaaaaaa1"}, {ID: 2, Commit: "bbbbbbb2"}}
	tests := []struct {
		name      string
		approvals []prreview.Approval
		n         int
		err       error
		want      string
		called    bool
	}{
		{name: "none", want: ""},
		{name: "withdrawn", approvals: approvals, n: 2, called: true,
			want: "bark: withdrew Bark's 2 earlier approval(s): it found blocking findings\n"},
		{name: "partly", approvals: approvals, n: 1, err: errors.New("failed to dismiss Bark's approval of bbbbbbb: HTTP 403"), called: true,
			want: "bark: withdrew Bark's 1 earlier approval(s): it found blocking findings\n" +
				"bark: warning: couldn't withdraw 1 earlier approval(s), so they still approve the pull request: failed to dismiss Bark's approval of bbbbbbb: HTTP 403\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer
			called := false
			withdrawApprovals(&out, tt.approvals, "ccccccc3", "it found blocking findings",
				func(_ context.Context, got []prreview.Approval, head, why string) (int, error) {
					called = true
					assert.Equal(t, tt.approvals, got)
					assert.Equal(t, "ccccccc3", head)
					assert.Equal(t, "it found blocking findings", why)
					return tt.n, tt.err
				})
			assert.Equal(t, tt.called, called)
			assert.Equal(t, tt.want, out.String())
		})
	}
}

// A --comment --approve review with nothing to review still withdraws
// Bark's earlier approvals when the pull request now changes Bark's
// settings: the review that approved read the old ones.
func TestWithdrawForSettings(t *testing.T) {
	t.Parallel()

	approvals := []prreview.Approval{{ID: 1, Commit: "aaaaaaa1"}}
	why := "the pull request changes .bark/review.md, which Bark reads from the pull request's own checkout to decide how to review it; a person needs to approve it"
	tests := []struct {
		name      string
		approve   bool
		approvals []prreview.Approval
		changed   []string
		listed    bool
		want      string
	}{
		{name: "settings changed", approve: true, approvals: approvals, changed: []string{".bark/review.md"}, listed: true,
			want: "bark: withdrew Bark's 1 earlier approval(s): " + why + "\n"},
		{name: "settings alone", approve: true, approvals: approvals, changed: []string{"x.go"}, listed: true},
		{name: "not approving", approvals: approvals, changed: []string{".bark/review.md"}},
		{name: "no approvals", approve: true, changed: []string{".bark/review.md"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			listed := false
			settings := &settingsCheck{timeout: time.Second, list: func(context.Context) ([]string, error) {
				listed = true
				return tt.changed, nil
			}}
			var out bytes.Buffer
			withdrawForSettings(&out, tt.approve, settings, tt.approvals, "ccccccc3",
				func(_ context.Context, got []prreview.Approval, head, gotWhy string) (int, error) {
					assert.Equal(t, "ccccccc3", head)
					assert.Equal(t, why, gotWhy)
					return len(got), nil
				})
			assert.Equal(t, tt.want, out.String())
			assert.Equal(t, tt.listed, listed, "the files are listed only when there's an approval to withdraw")
		})
	}
}
