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
	"net/url"
	"os"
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
	expired, cancelExpired := context.WithDeadline(t.Context(), time.Now())
	t.Cleanup(cancelExpired)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	cases := []struct {
		ended     context.Context
		err       error
		name      string
		want      failure
		transient bool
	}{
		{name: "a refused dial", err: refused, want: failRefused, transient: true},
		{name: "a reset", err: &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, want: failReset, transient: true},
		{name: "a hang-up before any answer", err: fmt.Errorf("wrapped: %w", io.EOF), want: failClosed, transient: true},
		{name: "a cut answer", err: io.ErrUnexpectedEOF, want: failClosed, transient: true},
		{name: "a dial timeout", err: &net.OpError{Op: "dial", Err: timeoutError{}}, want: failTimeout, transient: true},
		{name: "a dial's own timeout with the call's time left", err: dialTimeout(t), want: failTimeout, transient: true},
		{name: "the call's deadline", ended: expired, err: context.DeadlineExceeded, want: failDeadline},
		{name: "a dial timeout past the call's deadline", ended: expired, err: dialTimeout(t), want: failDeadline},
		{name: "a cancel", ended: cancelled, err: context.Canceled, want: failCanceled},
		{name: "no such host", err: &net.DNSError{Err: "no such host", Name: "x", IsNotFound: true}, want: failNoHost},
		{name: "a DNS timeout", err: &net.DNSError{Err: "timeout", Name: "x", IsTimeout: true}, want: failDNS, transient: true},
		{name: "an unknown authority", err: x509.UnknownAuthorityError{}, want: failUntrusted},
		{name: "a proxy's unknown authority", err: &net.OpError{Op: "proxyconnect", Err: x509.UnknownAuthorityError{}}, want: failProxyCert},
		{name: "a certificate for another name", err: x509.HostnameError{}, want: failOtherName},
		{name: "a proxy's certificate for another name", err: &net.OpError{Op: "proxyconnect", Err: x509.HostnameError{}}, want: failTLS},
		{name: "a proxy that cannot be reached", err: &net.OpError{Op: "proxyconnect", Err: errors.New("x")}, want: failProxy, transient: true},
		{name: "a SOCKS proxy's failure", err: &net.OpError{Op: "socks connect", Err: errors.New("unknown code: host unreachable")}, want: failProxy, transient: true},
		{name: "a proxy answering 503 to CONNECT", err: &proxyAnswerError{status: 503}, want: failProxy, transient: true},
		{name: "a proxy asking for its login", err: &proxyAnswerError{status: 407}, want: failProxyRefused},
		{name: "a proxy answering 500 to CONNECT", err: &proxyAnswerError{status: 500}, want: failProxy, transient: true},
		{name: "a proxy answering 501 to CONNECT", err: &proxyAnswerError{status: 501}, want: failProxyRefused},
		{name: "a SOCKS proxy refusing the login", err: &net.OpError{Op: "socks connect", Err: errors.New("username/password authentication failed")}, want: failProxyRefused},
		{name: "a SOCKS ruleset's denial", err: &net.OpError{Op: "socks connect", Err: errors.New("connection not allowed by ruleset")}, want: failProxyRefused},
		{name: "a SOCKS reply cut short", err: &net.OpError{Op: "socks connect", Err: io.ErrUnexpectedEOF}, want: failProxy, transient: true},
		{name: "a SOCKS handshake timeout", err: &net.OpError{Op: "socks connect", Err: timeoutError{}}, want: failTimeout, transient: true},
		{name: "a body over the cap", err: errTooLarge, want: failTooLarge},
		{name: "an HTTP/2 GOAWAY", err: errors.New("http2: server sent GOAWAY and closed the connection"), want: failReset, transient: true},
		{name: "anything else", err: errors.New("odd"), want: failOther},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ctx := c.ended
			if ctx == nil {
				ctx = t.Context()
			}
			f := failureOf(ctx, c.err)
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
// deadline: a wait that would pass it ends the call.
func TestDo_honoursRetryAfterWithinTheDeadline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", r.URL.Query().Get("wait"))
		w.Header().Set("Wire-Version", "1.0")
		if hits.Add(1) == 1 || r.URL.Query().Get("wait") == "30" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	a := newTestAPI(t, srv.URL)
	began := time.Now()
	c := getMe()
	c.Query = url.Values{"wait": {"1"}}
	if _, err := a.Do(t.Context(), c, nil); err != nil || time.Since(began) < 900*time.Millisecond || hits.Load() != 2 {
		t.Errorf("%d requests in %v, %v; want 2 with the 1 s Retry-After between them", hits.Load(), time.Since(began), err)
	}
	hits.Store(0)
	c.Query, c.Timeout = url.Values{"wait": {"30"}}, 500*time.Millisecond
	if _, err := a.Do(t.Context(), c, nil); err == nil || hits.Load() != 1 || time.Since(began) > 10*time.Second {
		t.Errorf("err %v after %d requests, want the end at the call's 500 ms deadline after one", err, hits.Load())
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
	a, err := NewAPI(&Config{Server: "https://grelot.invalid:9737/base", Key: "test-token"}, env("https_proxy", "http://user:"+secret+"@"+proxyAddr))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), getMe(), nil)
	if err == nil || err.Error() != "the server https://grelot.invalid:9737/base cannot be reached: the proxy could not be reached" {
		t.Errorf("err = %v, want the server's URL and a failure class, and no proxy detail", err)
	}
}

// A proxy that answers CONNECT with 503 failed on its side: the call is tried again.
func TestDo_retriesAProxyThatIsUnavailable(t *testing.T) {
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			connects.Add(1)
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(proxy.Close)
	a, err := NewAPI(&Config{Server: "https://grelot.invalid", Key: "test-token"}, env("https_proxy", proxy.URL))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), getMe(), nil)
	if gone, ok := errors.AsType[*UnreachableError](err); !ok || gone.failure != failProxy || connects.Load() != maxAttempts {
		t.Errorf("err %v after %d CONNECTs, want the proxy failure after %d", err, connects.Load(), maxAttempts)
	}
}

// dialTimeout is the error a net.Dialer answers when its own time is up.
// It matches context.DeadlineExceeded, though no caller's deadline passed.
func dialTimeout(t *testing.T) error {
	t.Helper()
	_, err := (&net.Dialer{Deadline: time.Now().Add(-time.Second)}).DialContext(t.Context(), "tcp", "192.0.2.1:9")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the dial answered %v, want its own timeout", err)
	}
	return err
}
