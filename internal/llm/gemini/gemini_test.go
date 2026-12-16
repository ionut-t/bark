package gemini

import (
	"context"
	"net/http"
	"testing"

	"github.com/ionut-t/bark/v2/internal/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewBuildsClientWithoutNetwork(t *testing.T) {
	client, err := New(context.Background(), "gemini-test", "fake-key", "low")
	require.NoError(t, err)
	assert.NotNil(t, client)
}

func TestNewUsesKeepAliveTransport(t *testing.T) {
	client, err := New(t.Context(), "gemini-test", "fake-key", "low")
	require.NoError(t, err)
	require.NotNil(t, client.HTTPClient())

	tr, ok := client.HTTPClient().Transport.(*http.Transport)
	require.True(t, ok, "expected *http.Transport, got %T", client.HTTPClient().Transport)
	require.NotNil(t, tr.HTTP2)
	assert.Equal(t, llm.KeepAlivePing, tr.HTTP2.SendPingTimeout)
}
