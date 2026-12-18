package tui

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/require"
)

// Deltas arriving within the coalesce window must be batched into one message.
func TestWatchStreamCoalescesDeltas(t *testing.T) {
	respChan := make(chan llm.Response)
	errChan := make(chan error, 1)

	go func() {
		for _, s := range []string{"a", "b", "c", "d"} {
			respChan <- llm.Response{Content: s, Time: time.Now()}
			time.Sleep(5 * time.Millisecond)
		}
	}()

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamChunkMsg{}, msg)
	require.Equal(t, "abcd", msg.(streamChunkMsg).content)
}

// Providers close errChan before respChan (defers run LIFO); the watch must
// keep draining respChan instead of dying on the closed error channel.
func TestWatchStreamSurvivesErrChanClosingFirst(t *testing.T) {
	respChan := make(chan llm.Response, 1)
	errChan := make(chan error)
	close(errChan)

	respChan <- llm.Response{Content: "tail", Time: time.Now()}

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamChunkMsg{}, msg)
	require.Equal(t, "tail", msg.(streamChunkMsg).content)

	close(respChan)
	require.Equal(t, streamCompleteMsg{}, watchStreamCmd(respChan, errChan)())
}

// Content buffered when respChan closes mid-window must be flushed, with
// completion reported by the following watch.
func TestWatchStreamFlushesBufferOnClose(t *testing.T) {
	respChan := make(chan llm.Response, 2)
	errChan := make(chan error, 1)

	respChan <- llm.Response{Content: "last ", Time: time.Now()}
	respChan <- llm.Response{Content: "words", Time: time.Now()}
	close(respChan)
	close(errChan)

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamChunkMsg{}, msg)
	require.Equal(t, "last words", msg.(streamChunkMsg).content)

	require.Equal(t, streamCompleteMsg{}, watchStreamCmd(respChan, errChan)())
}

// An error buffered just before the provider closes both channels must be
// surfaced, not randomly swallowed as a normal completion.
func TestWatchStreamPrefersPendingErrorOverCompletion(t *testing.T) {
	boom := errors.New("boom")

	for range 20 {
		respChan := make(chan llm.Response)
		errChan := make(chan error, 1)
		errChan <- boom
		close(errChan)
		close(respChan)

		msg := watchStreamCmd(respChan, errChan)()
		require.IsType(t, streamErrorMsg{}, msg)
		require.ErrorIs(t, msg.(streamErrorMsg).error, boom)
	}
}

// A buffered context cancellation still reads as a normal completion.
func TestWatchStreamTreatsCancellationAsCompletion(t *testing.T) {
	respChan := make(chan llm.Response)
	errChan := make(chan error, 1)
	errChan <- context.Canceled
	close(errChan)
	close(respChan)

	require.Equal(t, streamCompleteMsg{}, watchStreamCmd(respChan, errChan)())
}

// A final response bearing usage metadata must propagate to the completion message.
func TestWatchStreamPropagatesUsage(t *testing.T) {
	respChan := make(chan llm.Response, 1)
	errChan := make(chan error)

	usage := llm.Usage{InputTokens: 10, OutputTokens: 20, TotalTokens: 30}
	respChan <- llm.Response{Usage: &usage, Time: time.Now()}
	close(respChan)
	close(errChan)

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamCompleteMsg{}, msg)
	require.True(t, msg.(streamCompleteMsg).hasUsage)
	require.Equal(t, usage, msg.(streamCompleteMsg).usage)
}

// Usage arriving alongside content mid-stream must ride out on the coalesced
// chunk message, not be lost when the deadline flushes the buffer.
func TestWatchStreamPropagatesUsageOnChunk(t *testing.T) {
	respChan := make(chan llm.Response, 1)
	errChan := make(chan error, 1)

	usage := llm.Usage{InputTokens: 10, OutputTokens: 20, TotalTokens: 30}
	respChan <- llm.Response{Content: "tail", Usage: &usage, Time: time.Now()}

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamChunkMsg{}, msg)
	chunk := msg.(streamChunkMsg)
	require.Equal(t, "tail", chunk.content)
	require.True(t, chunk.hasUsage)
	require.Equal(t, usage, chunk.usage)
}

// A mid-stream error must surface as streamErrorMsg.
func TestWatchStreamReportsError(t *testing.T) {
	respChan := make(chan llm.Response)
	errChan := make(chan error, 1)

	boom := errors.New("boom")
	errChan <- boom

	msg := watchStreamCmd(respChan, errChan)()
	require.IsType(t, streamErrorMsg{}, msg)
	require.ErrorIs(t, msg.(streamErrorMsg).error, boom)
}

// The truncated flag on the stream's last response reaches the model,
// whether it ends a batch of content or comes on its own.
func TestWatchStreamReportsTruncated(t *testing.T) {
	for _, last := range []llm.Response{
		{Content: "tail", Truncated: true},
		{Truncated: true},
	} {
		respChan := make(chan llm.Response, 2)
		errChan := make(chan error)
		respChan <- llm.Response{Content: "head"}
		respChan <- last
		close(respChan)
		close(errChan)

		var truncated bool
		for done := false; !done; {
			switch msg := watchStreamCmd(respChan, errChan)().(type) {
			case streamChunkMsg:
				truncated = truncated || msg.truncated
			case streamCompleteMsg:
				truncated = truncated || msg.truncated
				done = true
			default:
				t.Fatalf("unexpected message %#v", msg)
			}
		}
		require.True(t, truncated, "last response %+v", last)
	}
}

// Reasoning deltas are coalesced apart from the answer, in arrival order.
// The coalescing window may close between them, so every message is read.
func TestWatchStreamKeepsReasoningApart(t *testing.T) {
	respChan := make(chan llm.Response, 4)
	errChan := make(chan error, 1)
	respChan <- llm.Response{Reasoning: "Reading "}
	respChan <- llm.Response{Reasoning: "the diff."}
	respChan <- llm.Response{Content: "answer"}
	close(respChan)

	var content, reasoning string
	for {
		msg := watchStreamCmd(respChan, errChan)()
		if _, done := msg.(streamCompleteMsg); done {
			break
		}
		require.IsType(t, streamChunkMsg{}, msg)
		content += msg.(streamChunkMsg).content
		reasoning += msg.(streamChunkMsg).reasoning
	}
	require.Equal(t, "answer", content)
	require.Equal(t, "Reading the diff.", reasoning)
}

// A stream that fails keeps what arrived since the last chunk, reasoning
// included, for the debug log.
func TestWatchStreamErrorKeepsBufferedReasoning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		respChan := make(chan llm.Response)
		errChan := make(chan error, 1)
		go func() {
			respChan <- llm.Response{Reasoning: "Reading the diff."}
			errChan <- errors.New("boom")
		}()

		msg := watchStreamCmd(respChan, errChan)()
		require.IsType(t, streamErrorMsg{}, msg)
		require.Equal(t, "Reading the diff.", msg.(streamErrorMsg).reasoning)
	})
}
