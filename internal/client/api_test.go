package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	f.srv = newTLS(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func newTestAPI(t *testing.T, server, version string) (*API, string) {
	t.Helper()
	dir := t.TempDir()
	a, err := NewAPI(&Config{Server: server, Token: "test-token", Pin: pinOf(server)}, version, dir, env())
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

func TestDo_sendsTheHeaders(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{"ok":true}`))
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	a.Session, a.As, a.Self = "alpha:s-1", "tool-dev/review", true
	var out struct{ OK bool }
	_, err := a.Do(t.Context(), &Request{
		Method: http.MethodPost, Path: "/api/posts",
		Query:  url.Values{"path": {"/workspace/a b"}},
		Header: http.Header{"X-Extra": {"extra"}},
		Body:   map[string]string{"subject": "hello"},
	}, &out)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !out.OK {
		t.Error("the 200 body was not decoded into out")
	}
	got := f.requests()
	if len(got) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(got))
	}
	r := got[0]
	want := map[string]string{
		"Authorization":  "Bearer test-token",
		"Grelot-Version": "v1.1.0",
		"Grelot-Session": "alpha:s-1",
		"Grelot-As":      "tool-dev/review",
		"Grelot-Self":    "true",
		"X-Extra":        "extra",
		"Content-Type":   "application/json",
	}
	for k, v := range want {
		if r.header.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, r.header.Get(k), v)
		}
	}
	if r.method != http.MethodPost || r.uri != "/api/posts?path=%2Fworkspace%2Fa+b" {
		t.Errorf("request = %s %s, want POST /api/posts with the path query", r.method, r.uri)
	}
	if r.body != `{"subject":"hello"}` {
		t.Errorf("body = %q, want the JSON of Body", r.body)
	}
}

func TestDo_noIdentityHeadersWhenUnset(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/identities"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	h := f.requests()[0].header
	for _, k := range []string{"Grelot-Session", "Grelot-As", "Grelot-Self", "Content-Type"} {
		if _, ok := h[k]; ok {
			t.Errorf("header %s sent as %q, want it absent", k, h.Get(k))
		}
	}
}

// A GET is retried on a 503; a write carries no key, so neither this
// client nor its transport may send it twice.
func TestDo_retriesAGetAndSendsAWriteOnce(t *testing.T) {
	for _, c := range []struct {
		name   string
		method string
		want   int
	}{
		{name: "GET", method: http.MethodGet, want: 3},
		{name: "POST", method: http.MethodPost, want: 1},
		{name: "PUT", method: http.MethodPut, want: 1},
		{name: "PATCH", method: http.MethodPatch, want: 1},
		{name: "DELETE", method: http.MethodDelete, want: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, answerJSON(http.StatusServiceUnavailable, envelope("timeout", "the request ran out of time before anything was stored; nothing changed: send it again")))
			a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), &Request{Method: c.method, Path: "/api/me", Body: map[string]int{"n": 1}}, nil)
			var ae *APIError
			if !errors.As(err, &ae) || ae.HTTP != http.StatusServiceUnavailable {
				t.Errorf("err = %v, want the 503 as an *APIError", err)
			}
			seen := f.requests()
			if len(seen) != c.want {
				t.Errorf("server saw %d requests, want %d", len(seen), c.want)
			}
			for i, r := range seen {
				if _, sent := r.header["Idempotency-Key"]; sent {
					t.Errorf("attempt %d sent Idempotency-Key %q, want none", i+1, r.header.Get("Idempotency-Key"))
				}
			}
		})
	}
}

func TestDo_a429IsNotRetried(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		answerJSON(http.StatusTooManyRequests, envelope("rate_limited", "over 30 reads a minute: read again in 1s"))(w, nil)
	})
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.HTTP != http.StatusTooManyRequests {
		t.Errorf("err = %v, want the 429 as an *APIError", err)
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("server saw %d requests, want 1", n)
	}
}

func TestNewOnceAPI_sendsAGetOnce(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusServiceUnavailable, envelope("unavailable", "store unavailable")))
	a, err := NewOnceAPI(&Config{Server: f.srv.URL, Token: "test-token", Pin: pinOf(f.srv.URL)}, "v1.1.0", t.TempDir(), env())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil); err == nil {
		t.Error("Do answered no error for a 503")
	}
	if n := len(f.requests()); n != 1 {
		t.Errorf("server saw %d requests, want 1", n)
	}
}

func TestDo_refusal(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Grelot-Status", "grelot: @a · 0 unread · wake: watcher")
		answerJSON(http.StatusConflict, envelope("conflict", "/workspace/docs is another repository for docs-dev; give one of them another name with repos: in your client config"))(w, nil)
	})
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/register"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	if ae.HTTP != http.StatusConflict || ae.Code != "conflict" || ae.Status != "grelot: @a · 0 unread · wake: watcher" {
		t.Errorf("APIError = %+v, want the 409, its code and status line", ae)
	}
	if want := "grelot: /workspace/docs is another repository for docs-dev; give one of them another name with repos: in your client config"; ae.Error() != want {
		t.Errorf("Error() = %q, want %q", ae.Error(), want)
	}
}

func TestDo_refusalWithoutAnErrorBody(t *testing.T) {
	for name, body := range map[string]string{"not JSON": "<html>bad gateway</html>", "no message": `{"code":"x","remediation":"","request_id":"r1"}`, "a v1 body": `{"error":"refused","code":"x"}`} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, body)
			})
			a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/posts"}, nil)
			if err == nil || err.Error() != "grelot: the server answered 502 Bad Gateway" {
				t.Errorf("err = %v, want the status named", err)
			}
		})
	}
}

func TestDo_refusalTextIsOneSafeLine(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusBadRequest, envelope("bad_request", "bad\u001b[2J\nline\u202e")))
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/posts"}, nil)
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
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	var out struct{}
	_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, &out)
	if err == nil || !strings.Contains(err.Error(), "grelot version") {
		t.Errorf("err = %v, want a line naming grelot version", err)
	}
}

func TestDo_answerOverTheCap(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, maxResponse+1))
	})
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/inbox/ack"}, nil)
	if _, ok := errors.AsType[*UnreachableError](err); !ok {
		t.Errorf("err = %v, want an *UnreachableError", err)
	}
}

func TestDo_unreachable(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	addr := f.srv.URL
	f.srv.Close()
	a, _ := newTestAPI(t, addr+"/sentinel-path-Zq9", "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/posts"}, nil)
	var ue *UnreachableError
	if !errors.As(err, &ue) || ue.Timeout {
		t.Fatalf("err = %v, want an *UnreachableError that is no timeout", err)
	}
	// The host and port only: the URL's path can carry a gateway credential.
	if !strings.Contains(err.Error(), "cannot reach the server "+strings.TrimPrefix(addr, "https://")+": ") || strings.Contains(err.Error(), "sentinel") {
		t.Errorf("err = %q, want it to name the server's host and port only", err)
	}
}

func TestDo_timeout(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/posts", Timeout: 50 * time.Millisecond}, nil)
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
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := a.Do(ctx, &Request{Method: http.MethodPost, Path: "/api/posts"}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if _, ok := errors.AsType[*UnreachableError](err); ok {
		t.Errorf("err = %v, want the caller's end, not a server never answering", err)
	}
}

func TestDo_noRedirectFollowed(t *testing.T) {
	var hit atomic.Bool
	other := newTLS(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	t.Cleanup(other.Close)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.HTTP != http.StatusFound {
		t.Errorf("err = %v, want the 302 as an *APIError", err)
	}
	if hit.Load() {
		t.Error("the redirect target was called, carrying the bearer")
	}
}

// A refusal an older client cannot act on, such as a newer server's
// missing-key 400, names the client to install; a refusal from a server
// of the client's own build, or one an old client still reads, does not.
func TestDo_aNewerServersRefusalNamesTheUpgrade(t *testing.T) {
	const upgrade = "this client is v1.1.0-dev.24 and the server v1.1.0-dev.25: install grelot v1.1.0-dev.25 with go install github.com/cplieger/grelot@v1.1.0-dev.25, then check both with grelot version"
	for _, tc := range []struct {
		name, server string
		status       int
		want         string
	}{
		{"a newer server's 400", "v1.1.0-dev.25", http.StatusBadRequest, upgrade},
		{"a newer server's 404", "v1.1.0-dev.25", http.StatusNotFound, upgrade},
		{"a newer server's 422", "v1.1.0-dev.25", http.StatusUnprocessableEntity, upgrade},
		{"a newer server's conflict", "v1.1.0-dev.25", http.StatusConflict, ""},
		{"a newer server's 410", "v1.1.0-dev.25", http.StatusGone, ""},
		{"the same server's 400", "v1.1.0-dev.24", http.StatusBadRequest, ""},
		{"an older server's 400", "v1.1.0-dev.23", http.StatusBadRequest, ""},
		{"a server naming no version", "", http.StatusBadRequest, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.server != "" {
					w.Header().Set("Grelot-Version", tc.server)
				}
				answerJSON(tc.status, envelope("invalid", "this route no longer takes this body"))(w, r)
			})
			a, dir := newTestAPI(t, f.srv.URL, "v1.1.0-dev.24")
			_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/inbox/ack"}, nil)
			ae, ok := errors.AsType[*APIError](err)
			if !ok {
				t.Fatalf("err = %v, want an *APIError", err)
			}
			if ae.Upgrade != tc.want {
				t.Errorf("Upgrade = %q, want %q", ae.Upgrade, tc.want)
			}
			if got := LoadFacts(dir).Version; tc.server != "" && got != tc.server {
				t.Errorf("cached server version %q, want %q", got, tc.server)
			}
		})
	}
}

func TestDo_refusalNeverCarriesTheBearer(t *testing.T) {
	const bearer = "sentinel bearer/91c+"
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Grelot-Status", "grelot: sent "+got+" and "+url.QueryEscape(got))
		w.Header().Set("Grelot-Version", got)
		answerJSON(http.StatusUnauthorized, envelope("auth_required", "refused "+got+" / "+url.PathEscape(got)))(w, r)
	})
	a, err := NewAPI(&Config{Server: f.srv.URL, Token: bearer, Pin: pinOf(f.srv.URL)}, "v1.1.0", t.TempDir(), env())
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	resp, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/me"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	for _, field := range []string{ae.Msg, ae.Code, ae.Status, resp.Status, resp.Version} {
		for _, form := range []string{bearer, url.QueryEscape(bearer), url.PathEscape(bearer)} {
			if strings.Contains(field, form) {
				t.Errorf("a response field carries the bearer: %d bytes, at %d", len(field), strings.Index(field, form))
			}
		}
	}
	if !strings.Contains(ae.Msg, "[redacted]") {
		t.Errorf("Msg is %d bytes with no [redacted] mark", len(ae.Msg))
	}
}

func TestDo_refusalCarriesTheRemediationAndFields(t *testing.T) {
	body := `{"code":"bad_request","message":"the ttl is too long","remediation":"Send a ttl of 24 hours or less.\nNow.","request_id":"r1",` +
		`"fields":[{"path":"ttl_ms","code":"range","message":"the ttl is too long"},{"path":"names[0]","code":"malformed","message":"not a name\nx"}]}`
	f := newFake(t, answerJSON(http.StatusBadRequest, body))
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/reservations"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	want := []string{
		"grelot: Send a ttl of 24 hours or less. Now.",
		"grelot: field ttl_ms (range)",
		"grelot: field names[0]: not a name x (malformed)",
	}
	got := ae.Detail()
	if len(got) != len(want) {
		t.Fatalf("Detail() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Detail()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

// A field carrying its row code's remediation, as httpwire's envelope
// does, prints the remediation once.
func TestDo_fieldMessageRepeatingTheRemediationIsLeftOut(t *testing.T) {
	body := `{"code":"duration_not_whole_minutes","message":"a time to live is a whole number of minutes","remediation":"Send the duration as a whole number of minutes.","request_id":"r1",` +
		`"fields":[{"path":"ttl_ms","code":"duration_not_whole_minutes","message":"Send the duration as a whole number of minutes."}]}`
	f := newFake(t, answerJSON(http.StatusBadRequest, body))
	a, _ := newTestAPI(t, f.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/reservations"}, nil)
	var ae *APIError
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want an *APIError", err)
	}
	want := []string{"grelot: Send the duration as a whole number of minutes.", "grelot: field ttl_ms (duration_not_whole_minutes)"}
	if got := ae.Detail(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("Detail() = %q, want %q", got, want)
	}
}

func TestAPIError_detailIsEmptyWithoutRemediationOrFields(t *testing.T) {
	if d := (&APIError{Msg: "x"}).Detail(); d != nil {
		t.Errorf("Detail() = %q, want none", d)
	}
}
