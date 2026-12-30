package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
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

func newTestAPI(t *testing.T, server string) *API {
	t.Helper()
	a, err := NewAPI(&Config{Server: server, Token: "test-token", Machine: "box"}, env())
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return a
}

func answerJSON(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if w.Header().Get("Wire-Version") == "" {
			w.Header().Set("Wire-Version", wire.Version)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// foreign is an answer of something else than grelot: it does not say which version it is.
func foreign(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func getMe() *Call { return &Call{Method: http.MethodGet, Path: "/api/me"} }
func postIt() *Call {
	return &Call{Method: http.MethodPost, Path: "/api/items", Body: map[string]int{"n": 1}}
}

func TestDo_sendsTheHeaders(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{"ok":true}`))
	a := newTestAPI(t, f.srv.URL)
	a.Session, a.As = "alpha:s-1", "scout"
	var out struct{ OK bool }
	c := &Call{Method: http.MethodPut, Path: "/api/items/1", Query: url.Values{"path": {"/workspace/a b"}}, Body: map[string]string{"title": "a & b <c>"}, IfMatch: "r-1", Passive: true}
	if _, err := a.Do(t.Context(), c, &out); err != nil || !out.OK {
		t.Fatalf("Do: %v, read %+v", err, out)
	}
	r := f.requests()[0]
	for k, v := range map[string]string{
		"Authorization": "Bearer test-token", "Grelot-Machine": "box", "Grelot-Session": "alpha:s-1", "Grelot-As": "scout",
		"Content-Type": "application/json", "If-Match": `"r-1"`, "Wire-Passive": "?1", "Wire-Version": wire.Version, "Idempotency-Key": "",
	} {
		if r.header.Get(k) != v {
			t.Errorf("header %s = %q, want %q", k, r.header.Get(k), v)
		}
	}
	if r.method != http.MethodPut || r.uri != "/api/items/1?path=%2Fworkspace%2Fa+b" || r.body != `{"title":"a & b <c>"}` {
		t.Errorf("request = %s %s %s", r.method, r.uri, r.body)
	}
}

// A call says only what is known of who calls, and a hook sends its call a single time, also one with a key.
func TestDo_ofAHook(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusServiceUnavailable, `{"code":"store_unavailable"}`))
	a := newTestAPI(t, f.srv.URL)
	a.Machine, a.Once = "", true
	c := postIt()
	c.Makes = true
	if _, err := a.Do(t.Context(), c, nil); err == nil || len(f.requests()) != 1 {
		t.Fatalf("Do() = %v after %d tries, want one", err, len(f.requests()))
	}
	for _, name := range []string{"Grelot-Machine", "Grelot-Session", "Grelot-As", "If-Match", "Wire-Passive"} {
		if v, sent := f.requests()[0].header[name]; sent {
			t.Errorf("%s is sent as %q, and nobody has said it", name, v)
		}
	}
}

// How often a call is made when the server cannot take it, or its line breaks.
func TestDo_repeats(t *testing.T) {
	const busy, broken = `{"code":"store_unavailable"}`, `{"code":"internal_error"}`
	repeats, makes, changes := postIt(), postIt(), postIt()
	repeats.Repeats, makes.Makes, changes.Method = true, true, http.MethodPut
	line := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	for name, c := range map[string]struct {
		call   *Call
		answer http.HandlerFunc
		once   bool
		want   int
	}{
		"a read":                                   {getMe(), answerJSON(503, broken), false, 3},
		"one that can be made twice":               {repeats, answerJSON(503, broken), false, 3},
		"any other, when nothing ran":              {postIt(), answerJSON(503, busy), false, 3},
		"any other, when nobody knows":             {postIt(), answerJSON(503, broken), false, 1},
		"a refusal":                                {getMe(), answerJSON(409, busy), false, 1},
		"too many":                                 {getMe(), answerJSON(429, `{"code":"rate_limited"}`), false, 1},
		"that of a hook":                           {getMe(), answerJSON(503, busy), true, 1},
		"a read whose line breaks":                 {getMe(), line, false, 3},
		"a read that a proxy answers":              {getMe(), answerJSON(502, "<html>"), false, 3},
		"any other that a proxy answers":           {postIt(), answerJSON(502, "<html>"), false, 1},
		"any other whose line breaks":              {postIt(), line, false, 1},
		"one that makes something, and nobody ran": {makes, answerJSON(503, busy), false, 3},
		"a change from an old state":               {changes, answerJSON(412, `{"code":"stale_version"}`), false, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, c.answer)
			f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			a := newTestAPI(t, f.srv.URL)
			a.Once = c.once
			_, err := a.Do(t.Context(), c.call, nil)
			if err == nil {
				t.Fatal("Do found nothing wrong")
			}
			seen := f.requests()
			if len(seen) != c.want {
				t.Fatalf("the server saw %d calls, want %d", len(seen), c.want)
			}
			for _, r := range seen {
				if key := r.header.Get("Idempotency-Key"); key != seen[0].header.Get("Idempotency-Key") || (key != "") != c.call.Makes {
					t.Errorf("a call has the key %q, the first %q", key, seen[0].header.Get("Idempotency-Key"))
				}
			}
			if gone, ok := errors.AsType[*UnreachableError](err); ok && !gone.Sent {
				t.Error("it says that the server never had the call")
			}
		})
	}
}

// Nothing of a call has arrived when nobody listens: it is made again, and can be given
// again.
func TestDo_neverSent(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	addr := f.srv.URL
	f.srv.Close()
	_, err := newTestAPI(t, addr).Do(t.Context(), postIt(), nil)
	if gone, ok := errors.AsType[*UnreachableError](err); !ok || gone.Sent || err.Error() != "the server "+addr+" cannot be reached: connection refused" {
		t.Errorf("err = %v, want that the server cannot be reached and has nothing", err)
	}
}

// An answer has more time as long as something of it comes: a long document, on a slow line.
func TestDo_slowAnswer(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Wire-Version", wire.Version)
		for _, piece := range []string{`{"text":"a`, " plan", " of", " some", " length", `"}`} {
			_, _ = io.WriteString(w, piece)
			_ = http.NewResponseController(w).Flush()
			time.Sleep(100 * time.Millisecond) // the line
		}
	})
	c := getMe()
	c.Timeout = 300 * time.Millisecond
	var got struct{ Text string }
	if _, err := newTestAPI(t, f.srv.URL).Do(t.Context(), c, &got); err != nil || got.Text != "a plan of some length" || len(f.requests()) != 1 {
		t.Errorf("Do: %v, %q, after %d calls", err, got.Text, len(f.requests()))
	}
}

func TestDo_aNewCallHasANewKey(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	a := newTestAPI(t, f.srv.URL)
	for range 2 {
		c := postIt()
		c.Makes = true
		if _, err := a.Do(t.Context(), c, nil); err != nil {
			t.Fatal(err)
		}
	}
	seen := f.requests()
	one, two := seen[0].header.Get("Idempotency-Key"), seen[1].header.Get("Idempotency-Key")
	if one == two || !regexp.MustCompile(`^"[A-Za-z0-9_-]{22,255}"$`).MatchString(one) {
		t.Errorf("the keys are %s and %s", one, two)
	}
}

func TestDo_refusal(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusConflict, `{"code":"name_taken","message":"m","remediation":"r","detail":{"name":"ann","here":true,"free_at":"2026-12-28T10:00:00Z"},
		"fields":[{"path":"paths[2]","code":"range","range":{"max":64,"of":"items"}}],"retry_after_ms":1500,"request_id":"x"}`))
	_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), getMe(), nil)
	no, ok := errors.AsType[*RefusedError](err)
	if !ok || no.Code != "name_taken" || no.Status != http.StatusConflict || no.Facts.Name != "ann" || !no.Facts.Here || no.Facts.FreeAt == nil || no.RetryAfter != 1500*time.Millisecond {
		t.Fatalf("err = %#v", err)
	}
	if len(no.Fields) != 1 || no.Fields[0].Path != "paths[2]" || no.Fields[0].Range == nil || *no.Fields[0].Range.Max != 64 || !strings.Contains(string(no.Body), `"request_id":"x"`) {
		t.Errorf("fields %+v, body %s", no.Fields, no.Body)
	}
	for name, answer := range map[string]http.HandlerFunc{
		"a page of a proxy": foreign(502, "<html>"), "nothing": foreign(502, ""), "JSON of a proxy": foreign(502, `{"code":"bad_gateway"}`),
		"another server": foreign(200, `{}`), "a refusal of another": foreign(403, `{"code":"name_taken"}`), "ours, and unreadable": answerJSON(403, `{"code":7}`),
	} {
		f := newFake(t, answer)
		a := newTestAPI(t, f.srv.URL)
		a.Once = true
		_, err := a.Do(t.Context(), getMe(), nil)
		gone, ok := errors.AsType[*UnreachableError](err)
		if !ok || !gone.Sent {
			t.Errorf("%s: err = %v, want that the server has not answered", name, err)
			continue
		}
		want := "the server " + f.srv.URL + " cannot be reached: something in front of it answered 502"
		if gone.status < 500 {
			want = fmt.Sprintf("what answers at %s is no grelot server (%d): look at server in config.json", f.srv.URL, gone.status)
		}
		if err.Error() != want {
			t.Errorf("%s: err = %v, want %s", name, err, want)
		}
	}
}

// A proxy can send back what it was sent, in every way that JSON can write it.
func TestDo_refusalWithoutTheKey(t *testing.T) {
	const key = `a"b\\c/d+e&f`
	inJSON, _ := json.Marshal(key)
	f := newFake(t, answerJSON(http.StatusForbidden, `{"code":"forbidden","message":`+string(inJSON)+`,"nested":[{"slash":"a\"b\\\\c\/d+e&f"},{"number":"a\u0022b\\\\c/d\u002be\u0026f"},{"query":"`+url.QueryEscape(key)+`"}],"id":12345678901234567890}`))
	a, err := NewAPI(&Config{Server: f.srv.URL, Token: key, Machine: "box"}, env())
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), getMe(), nil)
	no, ok := errors.AsType[*RefusedError](err)
	if want := `{"code":"forbidden","id":12345678901234567890,"message":"[redacted]","nested":[{"slash":"[redacted]"},{"number":"[redacted]"},{"query":"[redacted]"}]}`; !ok || string(no.Body) != want || no.Message != "[redacted]" {
		t.Errorf("err = %v, body\n%s, want\n%s", err, no.Body, want)
	}
}

// A call that makes something goes out with one key until the server says what became of it:
// nobody knows whether a try without an answer was saved.
func TestDo_makesOnce(t *testing.T) {
	line := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	page := func(status int) http.HandlerFunc { return foreign(status, "<html>") }
	saved, no := answerJSON(201, `{"saved":true}`), func(status int, code string) http.HandlerFunc { return answerJSON(status, `{"code":"`+code+`"}`) }
	for name, c := range map[string]struct {
		answers []http.HandlerFunc // the last one again and again
		code    string             // "" for an answer that never comes, "saved" for one that does
		sent    bool               // the server may have it
		least   int                // that many calls
		most    int
	}{
		"a proxy answers":                        {[]http.HandlerFunc{page(502), page(504), saved}, "saved", false, 3, 3},
		"the line breaks":                        {[]http.HandlerFunc{line, line, line, saved}, "saved", false, 4, 4},
		"then the server is busy":                {[]http.HandlerFunc{page(502), no(429, "rate_limited"), no(503, "store_unavailable"), saved}, "saved", false, 4, 4},
		"the first one still runs":               {[]http.HandlerFunc{line, no(409, "idempotency_in_flight"), saved}, "saved", false, 3, 3},
		"the server does not know":               {[]http.HandlerFunc{no(502, "outcome_unknown"), saved}, "saved", false, 2, 2},
		"a proxy answers in JSON":                {[]http.HandlerFunc{foreign(502, `{"code":"bad_gateway"}`), foreign(200, `{}`), foreign(404, `{"code":"no_item"}`), saved}, "saved", false, 4, 4},
		"something else is there":                {[]http.HandlerFunc{foreign(200, `{}`)}, "", true, 4, 20},
		"a proxy answers to the end":             {[]http.HandlerFunc{page(503)}, "", true, 4, 20},
		"the first one runs to the end":          {[]http.HandlerFunc{line, no(409, "idempotency_in_flight")}, "idempotency_in_flight", true, 3, 20},
		"no, behind one that may have arrived":   {[]http.HandlerFunc{page(502), no(403, "not_registered")}, "not_registered", true, 2, 2},
		"wait, behind one that may have arrived": {[]http.HandlerFunc{page(502), answerJSON(429, `{"code":"rate_limited","retry_after_ms":60000}`)}, "rate_limited", true, 2, 2},
		"no":                                     {[]http.HandlerFunc{no(403, "not_registered")}, "not_registered", false, 1, 1},
		"wait":                                   {[]http.HandlerFunc{no(429, "rate_limited")}, "rate_limited", false, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
				c.answers[min(int(calls.Add(1)), len(c.answers))-1](w, r)
			})
			f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
			call := postIt()
			call.Makes, call.Timeout = true, 4*time.Second
			_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), call, nil)
			code := "saved"
			if err != nil {
				no, _ := errors.AsType[*RefusedError](err)
				if code = ""; no != nil {
					code = no.Code
				}
			}
			if code != c.code || Sent(err) != c.sent {
				t.Errorf("it ended with %v, the server may have it: %t", err, Sent(err))
			}
			seen := f.requests()
			if len(seen) < c.least || len(seen) > c.most {
				t.Errorf("the server saw %d calls, want %d to %d", len(seen), c.least, c.most)
			}
			for _, r := range seen {
				if key := r.header.Get("Idempotency-Key"); key == "" || key != seen[0].header.Get("Idempotency-Key") {
					t.Errorf("a call has the key %q, the first %q", key, seen[0].header.Get("Idempotency-Key"))
				}
			}
		})
	}
}

// The answer's version says whether this program can read it.
func TestDo_versionsThatDoNotFit(t *testing.T) {
	for v, fits := range map[string]bool{"1.0": true, "1.7": true, "2.0": false, "0.9": false, "x": false} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			if v != "" {
				w.Header().Set("Wire-Version", v)
			}
			answerJSON(http.StatusOK, `{}`)(w, r)
		})
		_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), getMe(), nil)
		if no, _ := errors.AsType[*RefusedError](err); (err == nil) != fits || !fits && (no == nil || no.Code != "wire_mismatch") {
			t.Errorf("a server of version %q: %v, want that it fits: %t", v, err, fits)
		}
	}
}

func TestDo_answerThatIsNotJSON(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `not json`))
	var out struct{}
	if _, err := newTestAPI(t, f.srv.URL).Do(t.Context(), postIt(), &out); !Sent(err) || !strings.Contains(err.Error(), "no grelot server (200)") {
		t.Errorf("err = %v, want that this is no grelot server, and that one may have the call", err)
	}
}

func TestDo_answerOverTheCap(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, maxResponse+1)) })
	_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), postIt(), nil)
	if gone, ok := errors.AsType[*UnreachableError](err); !ok || gone.failure != failTooLarge || !gone.Sent {
		t.Errorf("err = %v, want one that is over the limit", err)
	}
}

func TestDo_timeout(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	c := postIt()
	c.Timeout = 50 * time.Millisecond
	_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), c, nil)
	if gone, ok := errors.AsType[*UnreachableError](err); !ok || !gone.Sent || !strings.Contains(err.Error(), "did not answer in time") {
		t.Errorf("err = %v, want that the server did not answer in time and may have it", err)
	}
}

func TestDo_callerCancelIsTheContextError(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(http.ResponseWriter, *http.Request) { <-release })
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	if _, err := newTestAPI(t, f.srv.URL).Do(ctx, postIt(), nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestDo_noRedirectFollowed(t *testing.T) {
	var hit atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Store(true) }))
	t.Cleanup(other.Close)
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	})
	_, err := newTestAPI(t, f.srv.URL).Do(t.Context(), getMe(), nil)
	if err == nil || !strings.Contains(err.Error(), "no grelot server (302)") {
		t.Errorf("err = %v, want that no grelot server answers there", err)
	}
	if hit.Load() {
		t.Error("the redirect target was called, carrying the bearer")
	}
}

// A proxy can send back the key that it was sent.
func TestDo_refusalNeverCarriesTheBearer(t *testing.T) {
	const bearer = "sentinel bearer/91c+"
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		msg, _ := json.Marshal(map[string]string{"code": "x", "message": "refused " + got + " / " + url.QueryEscape(got) + " / " + url.PathEscape(got)})
		answerJSON(http.StatusUnauthorized, string(msg))(w, r)
	})
	a, err := NewAPI(&Config{Server: f.srv.URL, Token: bearer}, env())
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.Do(t.Context(), getMe(), nil)
	no, ok := errors.AsType[*RefusedError](err)
	if !ok || strings.Contains(no.Message, "91c") || !strings.Contains(no.Message, "[redacted]") {
		t.Errorf("the refusal says %q", no.Message)
	}
}

// "TLS handshake failed" names no cause. The usual one, an authority of one's
// own, is repaired on this machine; an unknown one must not be trusted blindly.
func TestDo_saysThatTheCertificateIsNotTrusted(t *testing.T) {
	srv := httptest.NewUnstartedServer(answerJSON(http.StatusOK, `{}`))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	for name, tc := range map[string]struct {
		server, want string
		env          []string
	}{
		"the server's":     {server: srv.URL, want: "does not trust its certificate. If it comes from an authority of your own"},
		"an HTTPS proxy's": {server: "https://grelot.example", env: []string{"HTTPS_PROXY", srv.URL}, want: "does not trust the certificate of the HTTPS proxy. If it comes from an authority of your own"},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := NewAPI(&Config{Server: tc.server, Token: "test-token"}, env(tc.env...))
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.Do(t.Context(), getMe(), nil); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), tc.server) {
				t.Errorf("err = %v, want the server and %q", err, tc.want)
			}
		})
	}
}
