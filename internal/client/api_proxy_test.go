package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

// serverHost is the name the proxy tests address the server by: the proxy
// rules never proxy a loopback address, and the test server's certificate
// names example.com.
const serverHost = "example.com"

// tlsServer is a TLS server answering every request with a 2xx and
// counting them.
func tlsServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		answerJSON(http.StatusOK, `{"version":"v1.1.0"}`)(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

// reachAs makes the transport NewAPI clones from http.DefaultTransport
// trust srv's certificate and dial srv for serverHost, and answers the
// addresses that transport dialed. It swaps a process global, so a test
// calling it must not run in parallel.
func reachAs(t *testing.T, srv *httptest.Server) (dialed func() []string) {
	t.Helper()
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := orig.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	var mu sync.Mutex
	var addrs []string
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		addrs = append(addrs, addr)
		mu.Unlock()
		if host, _, _ := net.SplitHostPort(addr); host == serverHost {
			addr = srv.Listener.Addr().String()
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	http.DefaultTransport = tr
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(addrs)
	}
}

// connectProxy is a stub HTTPS proxy tunnelling every CONNECT to target,
// whatever authority it names, and keeping the authorities asked for.
type connectProxy struct {
	srv   *httptest.Server
	asked []string
	mu    sync.Mutex
}

func newConnectProxy(t *testing.T, target string) *connectProxy {
	t.Helper()
	p := &connectProxy{}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		p.mu.Lock()
		p.asked = append(p.asked, r.Host)
		p.mu.Unlock()
		up, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", target)
		if err != nil {
			http.Error(w, "upstream unreachable", http.StatusBadGateway)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() {
			_, _ = io.Copy(up, rw)
			_ = up.Close()
		}()
		_, _ = io.Copy(conn, up)
		_ = conn.Close()
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *connectProxy) authorities() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.asked)
}

// proxyTestAPI is an API for the server srv answers as serverHost, whose
// environment is lookup.
func proxyTestAPI(t *testing.T, srv *httptest.Server, lookup func(string) (string, bool)) (a *API, authority string) {
	t.Helper()
	authority = net.JoinHostPort(serverHost, strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port))
	a, err := NewAPI(&Config{Server: "https://" + authority, Token: "test-token"}, lookup, "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	t.Cleanup(a.http.CloseIdleConnections)
	return a, authority
}

func TestNewAPI_sendsThroughTheHTTPSProxy(t *testing.T) {
	srv, hits := tlsServer(t)
	dialed := reachAs(t, srv)
	proxy := newConnectProxy(t, srv.Listener.Addr().String())
	a, authority := proxyTestAPI(t, srv, env("HTTPS_PROXY", proxy.srv.URL))
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/version"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := proxy.authorities(); !slices.Equal(got, []string{authority}) {
		t.Errorf("the proxy was asked for %q, want [%s]", got, authority)
	}
	if hits.Load() != 1 {
		t.Errorf("the server saw %d requests, want 1", hits.Load())
	}
	if got := dialed(); slices.Contains(got, authority) {
		t.Errorf("the client dialed %q, want the proxy alone", got)
	}
}

func TestNewAPI_dialsDirectWithNoProxySet(t *testing.T) {
	srv, hits := tlsServer(t)
	dialed := reachAs(t, srv)
	a, authority := proxyTestAPI(t, srv, env())
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/version"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := dialed(); !slices.Equal(got, []string{authority}) {
		t.Errorf("the client dialed %q, want [%s]", got, authority)
	}
	if hits.Load() != 1 {
		t.Errorf("the server saw %d requests, want 1", hits.Load())
	}
}
