package client

import (
	"context"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// captured is one request a fake server saw.
type captured struct {
	header http.Header
	method string
	uri    string
	body   string
}

// fakeServer answers every request with answer and keeps what it saw.
type fakeServer struct {
	srv  *httptest.Server
	seen []captured
	mu   sync.Mutex
}

func newFake(t *testing.T, answer http.HandlerFunc) *fakeServer {
	t.Helper()
	f := &fakeServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.seen = append(f.seen, captured{header: r.Header.Clone(), method: r.Method, uri: r.RequestURI, body: string(body)})
		f.mu.Unlock()
		answer(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServer) requests() []captured {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]captured(nil), f.seen...)
}

func newTestAPI(t *testing.T, server string) (*API, string) {
	t.Helper()
	dir := t.TempDir()
	a, err := NewAPI(&Config{Server: server, Token: "test-token"}, env(), dir)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return a, dir
}

func answerJSON(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func TestDo_noIdentityHeadersWhenUnset(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	a, _ := newTestAPI(t, f.srv.URL)
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/identities"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	h := f.requests()[0].header
	for _, k := range []string{"Grelot-Session", "Grelot-As", "Grelot-Self", "Content-Type"} {
		if _, ok := h[k]; ok {
			t.Errorf("header %s sent as %q, want it absent", k, h.Get(k))
		}
	}
}

// keyed is a quoted RFC 8941 String of 16 to 64 characters of
// [A-Za-z0-9_-], the Idempotency-Key the server reads.
var keyed = regexp.MustCompile(`^"[A-Za-z0-9_-]{16,64}"$`)

func TestDo_retriesAGetAndAKeyedWriteAndSendsAOnceRequestOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		method string
		want   int
		once   bool
	}{
		{name: "GET", method: http.MethodGet, want: 3},
		{name: "POST", method: http.MethodPost, want: 3},
		{name: "PUT", method: http.MethodPut, want: 3},
		{name: "PATCH", method: http.MethodPatch, want: 3},
		{name: "DELETE", method: http.MethodDelete, want: 3},
		{name: "a Once POST", method: http.MethodPost, want: 1, once: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, answerJSON(http.StatusServiceUnavailable, `{"error":"the request ran out of time before anything was stored; nothing changed: send it again","code":"timeout"}`))
			a, _ := newTestAPI(t, f.srv.URL)
			_, err := a.Do(t.Context(), &Request{Method: c.method, Path: "/v1/me", Body: map[string]int{"n": 1}, Once: c.once}, nil)
			var ae *APIError
			if !errors.As(err, &ae) || ae.HTTP != http.StatusServiceUnavailable {
				t.Errorf("err = %v, want the 503 as an *APIError", err)
			}
			seen := f.requests()
			if len(seen) != c.want {
				t.Fatalf("server saw %d requests, want %d", len(seen), c.want)
			}
			first := seen[0].header.Get("Idempotency-Key")
			switch {
			case c.method == http.MethodGet || c.once:
				if _, sent := seen[0].header["Idempotency-Key"]; sent {
					t.Errorf("Idempotency-Key %q sent, want none", first)
				}
			case !keyed.MatchString(first):
				t.Errorf("Idempotency-Key = %q, want a quoted key of 16 to 64 of [A-Za-z0-9_-]", first)
			}
			for i, r := range seen[1:] {
				if got := r.header.Get("Idempotency-Key"); got != first {
					t.Errorf("attempt %d sent Idempotency-Key %q, want the first attempt's %q", i+2, got, first)
				}
			}
		})
	}
}

func TestDo_aNewCallSendsANewKey(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	a, _ := newTestAPI(t, f.srv.URL)
	for range 2 {
		if _, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts", Body: map[string]int{"n": 1}}, nil); err != nil {
			t.Fatalf("Do: %v", err)
		}
	}
	seen := f.requests()
	if len(seen) != 2 || seen[0].header.Get("Idempotency-Key") == seen[1].header.Get("Idempotency-Key") {
		t.Errorf("two calls sent keys %q and %q, want two different keys", seen[0].header.Get("Idempotency-Key"), seen[len(seen)-1].header.Get("Idempotency-Key"))
	}
}

func TestDo_a429IsNotRetried(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		answerJSON(http.StatusTooManyRequests, `{"error":"over 30 posts a minute from this identity and its delegates: post again in 1s","code":"rate_limited"}`)(w, nil)
	})
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts", Body: map[string]int{"n": 1}}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.HTTP != http.StatusTooManyRequests {
		t.Errorf("err = %v, want the 429 as an *APIError", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("server saw %d requests, want 1", n)
	}
}

func TestNewOnceAPI_sendsAKeyedWriteOnce(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusServiceUnavailable, `{"error":"store unavailable","code":"unavailable"}`))
	a, err := NewOnceAPI(&Config{Server: f.srv.URL, Token: "test-token"}, env(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/inbox/ack", Body: map[string]int{"upto": 1}}, nil); err == nil {
		t.Error("Do answered no error for a 503")
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("server saw %d requests, want 1", n)
	}
}

func TestNewOnceAPI_sendsAGetOnce(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusServiceUnavailable, `{"error":"store unavailable","code":"unavailable"}`))
	a, err := NewOnceAPI(&Config{Server: f.srv.URL, Token: "test-token"}, env(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me"}, nil); err == nil {
		t.Error("Do answered no error for a 503")
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("server saw %d requests, want 1", n)
	}
}

func TestDo_refusalWithoutAnErrorBody(t *testing.T) {
	for name, body := range map[string]string{"not JSON": "<html>bad gateway</html>", "no error field": `{"code":"x"}`} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, body)
			})
			a, _ := newTestAPI(t, f.srv.URL)
			_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts"}, nil)
			if err == nil || err.Error() != "grelot: the server answered 502 Bad Gateway" {
				t.Errorf("err = %v, want the status named", err)
			}
		})
	}
}

func TestDo_refusalTextIsOneSafeLine(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusBadRequest, `{"error":"bad\u001b[2J\nline\u202e","code":"in\nvalid"}`))
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if strings.ContainsAny(ae.Msg+ae.Code, "\x1b\n\u202e") {
		t.Errorf("APIError = %q %q, want no escape, line break or bidi control", ae.Msg, ae.Code)
	}
}

func TestDo_answerThatIsNotJSON(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `not json`))
	a, _ := newTestAPI(t, f.srv.URL)
	var out struct{}
	_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me"}, &out)
	if err == nil || !strings.Contains(err.Error(), "grelot version") {
		t.Errorf("err = %v, want a line naming grelot version", err)
	}
}

func TestDo_answerOverTheCap(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, maxResponse+1))
	})
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/inbox/ack"}, nil)
	if _, ok := errors.AsType[*UnreachableError](err); !ok {
		t.Errorf("err = %v, want an *UnreachableError", err)
	}
}

func TestDo_unreachable(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	addr := f.srv.URL
	f.srv.Close()
	a, _ := newTestAPI(t, addr)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts"}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) || ue.Timeout {
		t.Fatalf("err = %v, want an *UnreachableError that is no timeout", err)
	}
	if !strings.Contains(err.Error(), "cannot reach the server "+addr) {
		t.Errorf("err = %q, want it to name the server", err)
	}
}

func TestDo_timeout(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/v1/posts", Timeout: 50 * time.Millisecond}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) || !ue.Timeout {
		t.Fatalf("err = %v, want an *UnreachableError with Timeout", err)
	}
	if !strings.Contains(err.Error(), "did not answer in time") {
		t.Errorf("err = %q, want the timeout named", err)
	}
}

func TestDo_callerCancelIsTheContextError(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	a, _ := newTestAPI(t, f.srv.URL)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := a.Do(ctx, &Request{Method: http.MethodPost, Path: "/v1/posts"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if _, ok := errors.AsType[*UnreachableError](err); ok {
		t.Errorf("err = %v, want the caller's end, not a server never answering", err)
	}
}

func TestDo_noRedirectFollowed(t *testing.T) {
	var hit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	t.Cleanup(other.Close)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/v1/me"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.HTTP != http.StatusFound {
		t.Errorf("err = %v, want the 302 as an *APIError", err)
	}
	if hit.Load() {
		t.Error("the redirect target was called, carrying the bearer")
	}
}

func TestDo_saysWhoAsksAndReadsWhatIsSaidOfIt(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{"you":{"name":"ann","unread":3,"wakes":1,"watched":true,"until":"2099-01-01T00:00:00Z"},"server":"v2.0.1"}`))
	a, dir := newTestAPI(t, f.srv.URL)
	a.Session = "claude-code:s1"
	resp, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/agent"}, nil)
	if err != nil || resp.Status != "grelot: @ann · 3 unread (1 wake) · wake: watcher" {
		t.Errorf("Do = %q, %v; want the status line", resp.Status, err)
	}
	h := f.requests()[0].header
	for k, want := range map[string]string{"Authorization": "Bearer test-token", "Grelot-Session": "claude-code:s1", "Api-Version": Calls} {
		if got := h.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	if got := LoadFacts(dir).Version; got != "v2.0.1" {
		t.Errorf("the server's version is kept as %q", got)
	}
}

func TestDo_aRefusalNamesEveryFaultyPartAndNeverTheKey(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusBadRequest, `{"code":"invalid_request","message":"Correct the parts named in fields. test-token","fields":[{"path":"name","code":"out_of_range","min":2,"max":48},{"path":"about","code":"missing"}]}`))
	a, _ := newTestAPI(t, f.srv.URL)
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/agent", Once: true}, nil)
	ae, ok := errors.AsType[*APIError](err)
	if !ok || ae.Code != "invalid_request" || strings.Contains(ae.Msg, "test-token") || !strings.HasSuffix(ae.Msg, "; name out of range (2 to 48); about missing") {
		t.Errorf("err = %+v, want both parts and no key", err)
	}
}

// The server's own certificate is trusted once the config names it, and not
// before.
func TestDo_theServersOwnCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(answerJSON(http.StatusOK, `{}`))
	t.Cleanup(srv.Close)
	file := filepath.Join(t.TempDir(), "bundle.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	ask := func(ca string) error {
		a, err := NewOnceAPI(&Config{Server: srv.URL, Token: "test-token", CA: ca}, env(), t.TempDir())
		if err != nil {
			return err
		}
		_, err = a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/version"}, nil)
		return err
	}
	if err := ask(""); err == nil || !strings.Contains(err.Error(), "certificate is not trusted here") || !strings.Contains(err.Error(), "ca:") {
		t.Errorf("without ca: %v, want a line that names the certificate and ca:", err)
	}
	if err := ask(file); err != nil {
		t.Errorf("with ca: %v", err)
	}
	if err := os.WriteFile(file, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ask(file); err == nil || !strings.Contains(err.Error(), "holds no certificate") {
		t.Errorf("with a file of something else: %v", err)
	}
}
