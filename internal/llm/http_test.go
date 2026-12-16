package llm

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPClient(t *testing.T) {
	c := HTTPClient()

	tr, ok := c.Transport.(*http.Transport)
	require.True(t, ok, "expected *http.Transport, got %T", c.Transport)
	require.NotNil(t, tr.HTTP2)
	assert.Equal(t, KeepAlivePing, tr.HTTP2.SendPingTimeout)
	assert.True(t, tr.ForceAttemptHTTP2)
	assert.NotNil(t, tr.Proxy)

	// http.DefaultTransport is shared by the whole process and must keep
	// its own settings.
	dt := http.DefaultTransport.(*http.Transport)
	assert.NotSame(t, dt, tr)
	if dt.HTTP2 != nil {
		assert.Zero(t, dt.HTTP2.SendPingTimeout)
	}
}

// A replaced http.DefaultTransport is kept as it is, without pings, rather
// than making provider construction panic.
func TestHTTPClientKeepsWrappedDefaultTransport(t *testing.T) {
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })

	wrapper := &wrappedTransport{base: orig}
	http.DefaultTransport = wrapper

	var c *http.Client
	require.NotPanics(t, func() { c = HTTPClient() })
	assert.Same(t, wrapper, c.Transport)
}

type wrappedTransport struct {
	base http.RoundTripper
}

func (w *wrappedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return w.base.RoundTrip(r)
}
