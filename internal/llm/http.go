package llm

import (
	"net/http"
	"time"
)

// KeepAlivePing is how long a connection can sit quiet before the HTTP/2
// transport sends a ping frame, keeping VPNs, proxies and NATs from
// dropping it while waiting on a long model call.
const KeepAlivePing = 20 * time.Second

// HTTPTransport returns a copy of http.DefaultTransport configured to send
// HTTP/2 pings when a connection is quiet.
func HTTPTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	if t.HTTP2 == nil {
		t.HTTP2 = &http.HTTP2Config{}
	}
	t.HTTP2.SendPingTimeout = KeepAlivePing

	return t
}

// HTTPClient returns an HTTP client whose transport sends HTTP/2 pings when
// a connection is quiet (see HTTPTransport).
func HTTPClient() *http.Client {
	return &http.Client{Transport: HTTPTransport()}
}
