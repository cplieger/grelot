package client

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// stubProxy tunnels every CONNECT to backend, whatever host it names, and
// keeps the hosts it was asked for.
type stubProxy struct {
	srv     *httptest.Server
	targets []string
	mu      sync.Mutex
}

func newStubProxy(t *testing.T, backend string) *stubProxy {
	t.Helper()
	return startStubProxy(t, backend, false)
}

// newStubProxyTLS is newStubProxy served over TLS, under httptest's own
// certificate.
func newStubProxyTLS(t *testing.T, backend string) *stubProxy {
	t.Helper()
	return startStubProxy(t, backend, true)
}

func startStubProxy(t *testing.T, backend string, useTLS bool) *stubProxy {
	t.Helper()
	p := &stubProxy{}
	p.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		p.mu.Lock()
		p.targets = append(p.targets, r.Host)
		p.mu.Unlock()
		up, err := net.Dial("tcp", backend)
		if err != nil {
			http.Error(w, "backend down", http.StatusBadGateway)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
		_ = rw.Flush()
		go func() {
			_, _ = io.Copy(up, rw)
			_ = up.Close()
		}()
		_, _ = io.Copy(conn, up)
	}))
	if useTLS {
		p.srv.StartTLS()
	} else {
		p.srv.Start()
	}
	t.Cleanup(p.srv.Close)
	return p
}

func (p *stubProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.targets)
}

// With HTTPS_PROXY set, a read and a write each reach the server through
// the proxy, asked for the configured host: a name, since loopback is never
// proxied, which the stub proxy routes to the server.
func TestNewAPI_sendsThroughTheProxyTheEnvironmentNames(t *testing.T) {
	ca := newChain(t, chainSpec{dns: []string{"grelot.example"}, sendRoot: true})
	var n atomic.Int64
	srv := httptest.NewUnstartedServer(countingHandler(&n))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.tls}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	proxy := newStubProxy(t, srv.Listener.Addr().String())
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	target := net.JoinHostPort("grelot.example", port)
	a, err := NewAPI(&Config{Server: "https://" + target, Token: "test-token", Pin: pemOf(ca.root)}, "v1.1.0", t.TempDir(), env("HTTPS_PROXY", proxy.srv.URL))
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	for _, r := range []*Request{
		{Method: http.MethodGet, Path: "/api/me"},
		{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "grelot inbox"},
	} {
		if _, err := a.Do(t.Context(), r, nil); err != nil {
			t.Errorf("%s %s: %v", r.Method, r.Path, err)
		}
	}
	if got := proxy.seen(); len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != target }) {
		t.Errorf("the proxy was asked for %q, want %q alone", got, target)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("the server took %d requests, want 2", got)
	}
}

// With nothing set, or with an https:// proxy that NO_PROXY skips for the
// server, a pinned client's read and write each dial the configured host
// itself. The host is a name, not loopback, so a proxy would be used were one
// chosen; the swapped newTransport records each dial and routes the name to
// the server, so this test must not run in parallel.
func TestNewAPI_dialsDirectWithoutAnEffectiveProxy(t *testing.T) {
	for _, c := range []struct {
		lookup func(string) (string, bool)
		name   string
	}{
		{env(), "nothing set"},
		{env("HTTPS_PROXY", "https://proxy.example:3128", "NO_PROXY", "grelot.example"), "an https proxy NO_PROXY skips"},
	} {
		t.Run(c.name, func(t *testing.T) { testDialsDirect(t, c.lookup) })
	}
}

func testDialsDirect(t *testing.T, lookup func(string) (string, bool)) {
	ca := newChain(t, chainSpec{dns: []string{"grelot.example"}, sendRoot: true})
	var n atomic.Int64
	srv := httptest.NewUnstartedServer(countingHandler(&n))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{ca.tls}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	target := net.JoinHostPort("grelot.example", port)
	orig := newTransport
	t.Cleanup(func() { newTransport = orig })
	var mu sync.Mutex
	var dialed []string
	newTransport = func(opts ...httpclient.TransportOption) *http.Transport {
		tr := orig(opts...)
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			mu.Lock()
			dialed = append(dialed, addr)
			mu.Unlock()
			if addr == target {
				addr = srv.Listener.Addr().String()
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		return tr
	}
	a, err := NewAPI(&Config{Server: "https://" + target, Token: "test-token", Pin: pemOf(ca.root)}, "v1.1.0", t.TempDir(), lookup)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	for _, r := range []*Request{
		{Method: http.MethodGet, Path: "/api/me"},
		{Method: http.MethodPost, Path: "/api/posts", Body: map[string]string{}, Check: "grelot inbox"},
	} {
		if _, err := a.Do(t.Context(), r, nil); err != nil {
			t.Errorf("%s %s: %v", r.Method, r.Path, err)
		}
	}
	mu.Lock()
	got := slices.Clone(dialed)
	mu.Unlock()
	if len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != target }) {
		t.Errorf("the client dialed %q, want %q alone", got, target)
	}
	if got := n.Load(); got != 2 {
		t.Errorf("the server took %d requests, want 2", got)
	}
}
