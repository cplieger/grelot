package client

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestRetryStatus(t *testing.T) {
	for code, want := range map[int]bool{
		408: true, 429: false, 500: true, 502: true, 503: true, 504: true, 599: true,
		501: false, 505: false, 506: false, 508: false, 510: false, 511: false,
		200: false, 400: false, 404: false, 600: false,
	} {
		if got := retryStatus(code); got != want {
			t.Errorf("retryStatus(%d) = %v, want %v", code, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	future := time.Now().Add(30 * time.Second).UTC().Format(http.TimeFormat)
	past := time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat)
	cases := []struct {
		in       string
		min, max time.Duration
	}{
		{"", 0, 0},
		{"1", time.Second, time.Second},
		{"0000001", time.Second, time.Second},
		{"0", 0, 0},
		{" 2 ", 2 * time.Second, 2 * time.Second},
		{"120", retryAfterCap, retryAfterCap},
		{"99999999999999999999", retryAfterCap, retryAfterCap},
		{"-1", 0, 0},
		{"soon", 0, 0},
		{future, 25 * time.Second, 30 * time.Second},
		{past, 0, 0},
	}
	for _, c := range cases {
		if got := retryAfter(c.in); got < c.min || got > c.max {
			t.Errorf("retryAfter(%q) = %v, want %v to %v", c.in, got, c.min, c.max)
		}
	}
}

func TestFailureOf(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
	cases := []struct {
		name      string
		err       error
		want      failure
		transient bool
	}{
		{"a refused dial", refused, failRefused, true},
		{"a reset", &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, failReset, true},
		{"a hang-up before any answer", fmt.Errorf("wrapped: %w", io.EOF), failClosed, true},
		{"a cut answer", io.ErrUnexpectedEOF, failClosed, true},
		{"a dial timeout", &net.OpError{Op: "dial", Err: timeoutError{}}, failTimeout, true},
		{"the call's deadline", context.DeadlineExceeded, failDeadline, false},
		{"a cancel", context.Canceled, failCanceled, false},
		{"no such host", &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, failNoHost, false},
		{"a DNS timeout", &net.DNSError{Err: "timeout", Name: "x", IsTimeout: true}, failDNS, true},
		{"an unknown authority", x509.UnknownAuthorityError{}, failTLS, false},
		{"a proxy that cannot be reached", &net.OpError{Op: "proxyconnect", Err: errors.New("x")}, failProxy, true},
		{"a SOCKS proxy's failure", &net.OpError{Op: "socks connect", Err: errors.New("unknown code: host unreachable")}, failProxy, true},
		{"a proxy answering 503 to CONNECT", &proxyAnswerError{status: 503}, failProxy, true},
		{"a proxy asking for its login", &proxyAnswerError{status: 407}, failProxyRefused, false},
		{"a proxy answering 500 to CONNECT", &proxyAnswerError{status: 500}, failProxy, true},
		{"a proxy answering 501 to CONNECT", &proxyAnswerError{status: 501}, failProxyRefused, false},
		{"a SOCKS proxy refusing the login", &net.OpError{Op: "socks connect", Err: errors.New("username/password authentication failed")}, failProxyRefused, false},
		{"a SOCKS ruleset's denial", &net.OpError{Op: "socks connect", Err: errors.New("connection not allowed by ruleset")}, failProxyRefused, false},
		{"a SOCKS reply cut short", &net.OpError{Op: "socks connect", Err: io.ErrUnexpectedEOF}, failProxy, true},
		{"a SOCKS handshake timeout", &net.OpError{Op: "socks connect", Err: timeoutError{}}, failTimeout, true},
		{"a body over the cap", errTooLarge, failTooLarge, false},
		{"an HTTP/2 GOAWAY", errors.New("http2: server sent GOAWAY and closed the connection"), failReset, true},
		{"anything else", errors.New("odd"), failOther, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := failureOf(c.err)
			if f != c.want || f.transient() != c.transient {
				t.Errorf("failureOf = %v (transient %v), want %v (transient %v)", f, f.transient(), c.want, c.transient)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

// A Retry-After the server sends is waited out, but never past the call's
// deadline: a wait that would pass it ends the call as a timeout.
func TestDo_honoursRetryAfterWithinTheDeadline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, strings.Repeat("x", 1024))
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	a, err := NewAPI(&Config{Server: srv.URL, Token: "test-token"}, env(), "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if took := time.Since(start); took < 900*time.Millisecond || hits.Load() != 2 {
		t.Errorf("%d requests in %v, want 2 with the 1 s Retry-After between them", hits.Load(), took)
	}
	hits.Store(0)
	short := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(short.Close)
	b, err := NewAPI(&Config{Server: short.URL, Token: "test-token"}, env(), "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	_, err = b.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me", Timeout: 500 * time.Millisecond}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) || !ue.Timeout || time.Since(start) > 5*time.Second || hits.Load() != 1 {
		t.Errorf("err %v after %v and %d requests, want a timeout at the call's 500 ms deadline after one", err, time.Since(start), hits.Load())
	}
}

// An unreachable server is named by its configured URL and the failure's
// class: no proxy login, address or error text of the network's.
func TestDo_unreachableNamesNoProxyCredential(t *testing.T) {
	const secret = "proxy-secret-7c1"
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	proxyAddr := ln.Addr().String()
	_ = ln.Close()
	a, err := NewAPI(&Config{Server: "http://grelot.invalid:9737/base", Token: "test-token"},
		env("http_proxy", "http://user:"+secret+"@"+proxyAddr), "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me", Timeout: 5 * time.Second}, nil)
	if err == nil {
		t.Fatal("Do succeeded through a closed proxy port")
	}
	msg := err.Error()
	if !strings.Contains(msg, "cannot reach the server http://grelot.invalid:9737/base: the proxy could not be reached") ||
		strings.Contains(msg, secret) || strings.Contains(msg, proxyAddr) || strings.Contains(msg, "user") {
		t.Errorf("err = %q, want the server's URL and a failure class, and no proxy detail", msg)
	}
}

// A discarded answer is read and closed before the next attempt, so its
// connection serves the retry.
func TestRetryTransport_drainsADiscardedAnswer(t *testing.T) {
	var conns, hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = io.WriteString(w, strings.Repeat("y", 4096))
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	rt := &retryTransport{next: newTransport(nil), retry: retryAnswer, attempts: maxAttempts, delay: time.Millisecond}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "ok" || hits.Load() != 2 || conns.Load() != 1 {
		t.Errorf("body %q after %d requests on %d connections, want ok after 2 on one", body, hits.Load(), conns.Load())
	}
}

// A proxy that answers CONNECT with 503 failed on its side: the call is
// tried again, as with the library.
func TestDo_retriesAProxyThatIsUnavailable(t *testing.T) {
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connects.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(proxy.Close)
	a, err := NewAPI(&Config{Server: "https://grelot.invalid", Token: "test-token"}, env("https_proxy", proxy.URL), "v1.1.0", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me", Timeout: 10 * time.Second}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) || ue.failure != failProxy || connects.Load() != maxAttempts {
		t.Errorf("err %v after %d CONNECTs, want the proxy failure after %d", err, connects.Load(), maxAttempts)
	}
}
