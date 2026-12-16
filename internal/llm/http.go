package llm

import (
	"net/http"
	"time"
)

// KeepAlivePing is how long a connection can sit quiet before the HTTP/2
// transport sends a ping frame, keeping VPNs, proxies and NATs from
// dropping it while waiting on a long model call.
const KeepAlivePing = 20 * time.Second

// HTTPClient returns an HTTP client whose transport is a copy of
// http.DefaultTransport that sends HTTP/2 pings when a connection is quiet.
// If http.DefaultTransport was replaced by a wrapper, such as a tracing
// transport, the client keeps the wrapper without changing its ping settings.
func HTTPClient() *http.Client {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Client{Transport: http.DefaultTransport}
	}

	t = t.Clone()
	if t.HTTP2 == nil {
		t.HTTP2 = &http.HTTP2Config{}
	}
	t.HTTP2.SendPingTimeout = KeepAlivePing

	return &http.Client{Transport: t}
}
