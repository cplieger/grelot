package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
)

// check is the command a post's result is read with.
const check = "grelot history"

// postChecked is a post, which a second send would repeat.
func postChecked() *Request {
	return &Request{
		Method: http.MethodPost, Path: "/api/v1/posts", Body: map[string]string{"subject": "hello"}, Check: check,
	}
}

// dropServer is a fake that drops the connection, unanswered, on the
// first drops requests, then answers answer; it keeps every request it
// read.
type dropServer struct {
	srv    *httptest.Server
	answer http.HandlerFunc
	seen   []captured
	mu     sync.Mutex
	drops  int
}

func newDropServer(t *testing.T, drops int, answer http.HandlerFunc) *dropServer {
	t.Helper()
	k := &dropServer{answer: answer, drops: drops}
	k.srv = newTLS(t, http.HandlerFunc(k.serve))
	t.Cleanup(k.srv.Close)
	return k
}

func (k *dropServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	k.mu.Lock()
	k.seen = append(k.seen, captured{header: r.Header.Clone(), method: r.Method, uri: r.RequestURI, body: string(body)})
	drop := len(k.seen) <= k.drops
	k.mu.Unlock()
	if !drop {
		k.answer(w, r)
		return
	}
	conn, _, err := http.NewResponseController(w).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

func (k *dropServer) requests() []captured {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]captured(nil), k.seen...)
}

// A dropped send is never resent: it may have run, so the call names the
// command that reads its result.
func TestDoChecked_aDroppedSendIsNotResent(t *testing.T) {
	k := newDropServer(t, 1, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), postChecked(), nil)
	oe, ok := errors.AsType[*OutcomeError](err)
	if !ok {
		t.Fatalf("err = %v, want an *OutcomeError", err)
	}
	if !strings.Contains(oe.Error(), "outcome is unknown: check "+check+" before you try again") {
		t.Errorf("err = %q, want the outcome unknown naming %s", oe, check)
	}
	seen := k.requests()
	if len(seen) != 1 {
		t.Fatalf("server saw %d sends, want 1", len(seen))
	}
	if seen[0].body != `{"subject":"hello"}` {
		t.Errorf("body = %q, want the post", seen[0].body)
	}
}

func TestDoChecked_sendsTheDocumentsWireVersionAndNoKey(t *testing.T) {
	k := newDropServer(t, 0, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	if _, err := a.Do(t.Context(), postChecked(), nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/v1/inbox/ack"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	seen := k.requests()
	want := httpwire.WireVersion(docs.OpenAPI)
	if want == "" || seen[0].header.Get("Wire-Version") != want {
		t.Errorf("checked Wire-Version = %q, want the document's %q", seen[0].header.Get("Wire-Version"), want)
	}
	if _, sent := seen[1].header["Wire-Version"]; sent {
		t.Error("an unchecked write sent Wire-Version")
	}
	for i := range seen {
		if _, sent := seen[i].header["Idempotency-Key"]; sent {
			t.Errorf("send %d carried an Idempotency-Key", i)
		}
	}
}

// Every answer ends the call at one send, reported by what arrived.
func TestDoChecked_anAnswerIsNeverResent(t *testing.T) {
	cut := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"mess`)
	}
	withWait := func(seconds string, status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", seconds)
			answerJSON(status, body)(w, r)
		}
	}
	for _, c := range []struct {
		answer  http.HandlerFunc
		name    string
		want    string
		wait    time.Duration
		outcome bool
	}{
		{name: "a 503", answer: answerJSON(http.StatusServiceUnavailable, envelope("store_unavailable", "the store is not open")), want: "grelot: the store is not open"},
		{name: "a 429", answer: withWait("30", http.StatusTooManyRequests, envelope("rate_limited", "too many requests")), wait: 30 * time.Second, want: "grelot: too many requests; try again in 30s"},
		{name: "a wait in the body", answer: answerJSON(http.StatusServiceUnavailable, `{"code":"store_unavailable","message":"the store is restarting","remediation":"","request_id":"r1","retry_after_ms":2000}`), wait: 2 * time.Second, want: "grelot: the store is restarting; try again in 2s"},
		{name: "outcome unknown", answer: answerJSON(http.StatusBadGateway, envelope("outcome_unknown", "the action may have run")), outcome: true, want: "could not tell whether this command ran"},
		{name: "a gateway's 504", answer: answerJSON(http.StatusGatewayTimeout, `<html>timeout</html>`), outcome: true, want: "a gateway answered 504"},
		{name: "internal error", answer: answerJSON(http.StatusInternalServerError, envelope("internal_error", "the server failed")), outcome: true, want: "the server failed after it may have run this command"},
		{name: "a bare 500", answer: answerJSON(http.StatusInternalServerError, `<html>oops</html>`), outcome: true, want: "the server answered 500"},
		{name: "internal not run", answer: answerJSON(http.StatusInternalServerError, envelope("internal_not_run", "the server failed before it ran")), want: "grelot: the server failed before it ran"},
		{name: "a body cut after the headers", answer: cut, outcome: true, want: "the server's answer was cut off"},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newDropServer(t, 0, c.answer)
			a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), postChecked(), nil)
			if err == nil {
				t.Fatal("Do answered no error")
			}
			if n := len(k.requests()); n != 1 {
				t.Errorf("server saw %d sends, want 1", n)
			}
			_, isOutcome := errors.AsType[*OutcomeError](err)
			if isOutcome != c.outcome {
				t.Errorf("err = %T %v, want an *OutcomeError: %t", err, err, c.outcome)
			}
			if ae, ok := errors.AsType[*APIError](err); ok && ae.Wait != c.wait {
				t.Errorf("wait = %s, want %s", ae.Wait, c.wait)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %q, want it to carry %q", err, c.want)
			}
		})
	}
}

// A command stopped once a send went out may have run, before or after
// the answer's headers arrived.
func TestDoChecked_aStopAfterTheSendMayHaveRun(t *testing.T) {
	for _, c := range []struct {
		name    string
		headers bool
	}{{name: "before the headers"}, {name: "inside the body", headers: true}} {
		t.Run(c.name, func(t *testing.T) {
			read, release := make(chan struct{}), make(chan struct{})
			// The handler never finishes its answer while the test runs: a
			// return on its request's end would write a whole answer.
			k := newDropServer(t, 0, func(w http.ResponseWriter, _ *http.Request) {
				if c.headers {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(http.StatusCreated)
					_, _ = io.WriteString(w, `{"mess`)
					http.NewResponseController(w).Flush()
				}
				close(read)
				<-release
			})
			t.Cleanup(func() { close(release) })
			a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				<-read
				cancel()
			}()
			_, err := a.Do(ctx, postChecked(), nil)
			oe, ok := errors.AsType[*OutcomeError](err)
			if !ok {
				t.Fatalf("err = %T %v, want an *OutcomeError", err, err)
			}
			if want := "the command was stopped before the server answered, so the outcome is unknown: check " + check; !strings.Contains(oe.Error(), want) {
				t.Errorf("err = %q, want it to carry %q", oe, want)
			}
			if n := len(k.requests()); n != 1 {
				t.Errorf("server saw %d sends, want 1", n)
			}
		})
	}
}

func TestDoChecked_aRedirectIsNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hit atomic.Int64
			other := newTLS(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Add(1) }))
			t.Cleanup(other.Close)
			k := newDropServer(t, 0, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/api/v1/posts", status)
			})
			a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), postChecked(), nil)
			ae, ok := errors.AsType[*APIError](err)
			if !ok || ae.HTTP != status {
				t.Fatalf("err = %v, want the %d as an *APIError", err, status)
			}
			if !strings.Contains(ae.Msg, "a redirect to "+other.URL+"/api/v1/posts") {
				t.Errorf("msg = %q, want it to name the redirect", ae.Msg)
			}
			if n := len(k.requests()); n != 1 {
				t.Errorf("the origin saw %d sends, want 1", n)
			}
			if n := hit.Load(); n != 0 {
				t.Errorf("the redirect target saw %d sends, want 0", n)
			}
		})
	}
}

func TestDoChecked_nothingSentCannotReachTheServer(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	addr := f.srv.URL
	f.srv.Close()
	a, _ := newTestAPI(t, addr, "v1.1.0")
	_, err := a.Do(t.Context(), postChecked(), nil)
	if _, ok := errors.AsType[*UnreachableError](err); !ok {
		t.Errorf("err = %v, want an *UnreachableError: nothing reached the server", err)
	}
}
