package cli

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// An https_proxy URL with an unsupported scheme ends the command with envx's
// refusal, which names the key and never the value, before anything is sent.
func TestRun_refusesAMalformedProxy(t *testing.T) {
	var n atomic.Int64
	srv := newTestServer(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { n.Add(1) }))
	t.Cleanup(srv.Close)
	a := newAgent(t, &testServer{URL: srv.URL}, "s-1", "")
	const value = "socks5://agent:hunter2@proxy.example:1080"
	a.vars["https_proxy"] = value
	code, stdout, stderr := a.run("me")
	if want := "grelot: environment variable https_proxy: bad_scheme\n"; code != exitFailed || stdout != "" || stderr != want {
		t.Errorf("exit %d, stdout %q, stderr %q; want %d, nothing and %q", code, stdout, stderr, exitFailed, want)
	}
	for _, part := range []string{"socks5", "agent", "hunter2", "proxy.example", "1080"} {
		if strings.Contains(stderr, part) {
			t.Errorf("stderr %q shows %q from the value", stderr, part)
		}
	}
	if got := n.Load(); got != 0 {
		t.Errorf("the server took %d requests, want none", got)
	}
}
