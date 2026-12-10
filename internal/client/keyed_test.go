package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/docs"
)

// keyFormat is a quoted RFC 8941 String of 16 to 64 characters of
// [A-Za-z0-9_-], the Idempotency-Key the server reads.
var keyFormat = regexp.MustCompile(`^"[A-Za-z0-9_-]{16,64}"$`)

// check is the command a keyed post's result is read with.
const check = "grelot history"

// postKeyed is a keyed post.
func postKeyed() *Request {
	return &Request{
		Method: http.MethodPost, Path: "/api/v1/posts", Body: map[string]string{"subject": "hello"},
		Keyed: &Keyed{Op: "posts.create", Check: check},
	}
}

// keyedServer is a fake that drops the connection, unanswered, on the
// first drops requests, then answers answer; it keeps every request it
// read with the client's address.
type keyedServer struct {
	srv    *httptest.Server
	answer http.HandlerFunc
	seen   []captured
	addrs  []string
	mu     sync.Mutex
	drops  int
}

func newKeyedServer(t *testing.T, drops int, answer http.HandlerFunc) *keyedServer {
	t.Helper()
	k := &keyedServer{answer: answer, drops: drops}
	k.srv = newTLS(t, http.HandlerFunc(k.serve))
	t.Cleanup(k.srv.Close)
	return k
}

func (k *keyedServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	k.mu.Lock()
	k.seen = append(k.seen, captured{header: r.Header.Clone(), method: r.Method, uri: r.RequestURI, body: string(body)})
	k.addrs = append(k.addrs, r.RemoteAddr)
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

func (k *keyedServer) requests() []captured {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]captured(nil), k.seen...)
}

func TestDoKeyed_aDroppedSendIsResentOnceWithTheSameKeyAndBytes(t *testing.T) {
	k := newKeyedServer(t, 1, answerJSON(http.StatusCreated, `{"message":7}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	var out struct{ Message int }
	if _, err := a.Do(t.Context(), postKeyed(), &out); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if out.Message != 7 {
		t.Errorf("message = %d, want the resend's answer 7", out.Message)
	}
	seen := k.requests()
	if len(seen) != 2 {
		t.Fatalf("server saw %d sends, want 2", len(seen))
	}
	key := seen[0].header.Get("Idempotency-Key")
	if !keyFormat.MatchString(key) {
		t.Errorf("Idempotency-Key = %q, want a quoted key of 16 to 64 of [A-Za-z0-9_-]", key)
	}
	if got := seen[1].header.Get("Idempotency-Key"); got != key {
		t.Errorf("the resend's key = %q, want the first send's %q", got, key)
	}
	if seen[1].body != seen[0].body || seen[0].body != `{"subject":"hello"}` {
		t.Errorf("bodies = %q then %q, want the same request twice", seen[0].body, seen[1].body)
	}
	if seen[1].header.Get("Authorization") != seen[0].header.Get("Authorization") {
		t.Error("the resend carried another credential")
	}
	if k.addrs[0] == k.addrs[1] {
		t.Errorf("both sends came from %s, want a fresh connection for the resend", k.addrs[0])
	}
}

func TestDoKeyed_twoDroppedSendsMayHaveRun(t *testing.T) {
	k := newKeyedServer(t, 2, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	_, err := a.Do(t.Context(), postKeyed(), nil)
	oe, ok := errors.AsType[*OutcomeError](err)
	if !ok {
		t.Fatalf("err = %v, want an *OutcomeError", err)
	}
	if !strings.Contains(oe.Error(), "outcome is unknown: check "+check+" before you try again") {
		t.Errorf("err = %q, want the outcome unknown naming %s", oe, check)
	}
	if n := len(k.requests()); n != 2 {
		t.Errorf("server saw %d sends, want 2", n)
	}
}

func TestDoKeyed_aDropPastTheWindowIsNotResent(t *testing.T) {
	k := newKeyedServer(t, 1, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	a.windows = map[string]time.Duration{"posts.create": 0}
	_, err := a.Do(t.Context(), postKeyed(), nil)
	if _, ok := errors.AsType[*OutcomeError](err); !ok {
		t.Errorf("err = %v, want an *OutcomeError", err)
	}
	if n := len(k.requests()); n != 1 {
		t.Errorf("server saw %d sends, want 1", n)
	}
}

func TestDoKeyed_aNewCallSendsANewKey(t *testing.T) {
	k := newKeyedServer(t, 0, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	for range 2 {
		if _, err := a.Do(t.Context(), postKeyed(), nil); err != nil {
			t.Fatalf("Do: %v", err)
		}
	}
	seen := k.requests()
	if len(seen) != 2 || seen[0].header.Get("Idempotency-Key") == seen[1].header.Get("Idempotency-Key") {
		t.Errorf("two calls sent keys %q and %q, want two different keys", seen[0].header.Get("Idempotency-Key"), seen[len(seen)-1].header.Get("Idempotency-Key"))
	}
	if k.addrs[0] == k.addrs[1] {
		t.Errorf("both calls came from %s, want a fresh connection for each", k.addrs[0])
	}
}

func TestDoKeyed_sendsTheDocumentsWireVersion(t *testing.T) {
	k := newKeyedServer(t, 0, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	if _, err := a.Do(t.Context(), postKeyed(), nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodPost, Path: "/api/v1/inbox/ack"}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	seen := k.requests()
	want := httpwire.WireVersion(docs.OpenAPI)
	if want == "" || seen[0].header.Get("Wire-Version") != want {
		t.Errorf("keyed Wire-Version = %q, want the document's %q", seen[0].header.Get("Wire-Version"), want)
	}
	if _, sent := seen[1].header["Wire-Version"]; sent {
		t.Error("an unkeyed write sent Wire-Version")
	}
	if _, sent := seen[1].header["Idempotency-Key"]; sent {
		t.Error("an unkeyed write sent Idempotency-Key")
	}
}

// Every answer ends the call at one send, reported by what arrived.
func TestDoKeyed_anAnswerIsNeverResent(t *testing.T) {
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
		{name: "a full store", answer: withWait("30", http.StatusServiceUnavailable, envelope("idempotency_store_full", "the server keeps no more answers")), wait: 30 * time.Second, want: "grelot: the server keeps no more answers; try again in 30s"},
		{name: "a wait in the body", answer: answerJSON(http.StatusServiceUnavailable, `{"code":"store_unavailable","message":"the store is restarting","remediation":"","request_id":"r1","retry_after_ms":2000}`), wait: 2 * time.Second, want: "grelot: the store is restarting; try again in 2s"},
		{name: "in flight", answer: withWait("5", http.StatusConflict, envelope("idempotency_in_flight", "still running")), outcome: true, wait: 5 * time.Second, want: "check " + check + " in 5s before you try again"},
		{name: "outcome unknown", answer: answerJSON(http.StatusBadGateway, envelope("outcome_unknown", "the action may have run")), outcome: true, want: "could not tell whether this command ran"},
		{name: "credential changed", answer: answerJSON(http.StatusConflict, envelope("idempotency_credential_changed", "another credential")), outcome: true, want: "the credential changed"},
		{name: "a gateway's 504", answer: answerJSON(http.StatusGatewayTimeout, `<html>timeout</html>`), outcome: true, want: "a gateway answered 504"},
		{name: "a body cut after the headers", answer: cut, outcome: true, want: "the server's answer was cut off"},
		{name: "an answer too large to keep", answer: answerJSON(http.StatusConflict, envelope("idempotency_answer_too_large", "no longer replayable")), want: "no longer keeps its answer: read the result with " + check},
	} {
		t.Run(c.name, func(t *testing.T) {
			k := newKeyedServer(t, 0, c.answer)
			a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), postKeyed(), nil)
			if err == nil {
				t.Fatal("Do answered no error")
			}
			if n := len(k.requests()); n != 1 {
				t.Errorf("server saw %d sends, want 1", n)
			}
			oe, isOutcome := errors.AsType[*OutcomeError](err)
			if isOutcome != c.outcome {
				t.Errorf("err = %T %v, want an *OutcomeError: %t", err, err, c.outcome)
			}
			if isOutcome && oe.Wait != c.wait {
				t.Errorf("wait = %s, want %s", oe.Wait, c.wait)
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
func TestDoKeyed_aStopAfterTheSendMayHaveRun(t *testing.T) {
	for _, c := range []struct {
		name    string
		headers bool
	}{{name: "before the headers"}, {name: "inside the body", headers: true}} {
		t.Run(c.name, func(t *testing.T) {
			read, release := make(chan struct{}), make(chan struct{})
			// The handler never finishes its answer while the test runs: a
			// return on its request's end would write a whole answer.
			k := newKeyedServer(t, 0, func(w http.ResponseWriter, _ *http.Request) {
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
			_, err := a.Do(ctx, postKeyed(), nil)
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

func TestDoKeyed_aRedirectIsNotFollowed(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var hit atomic.Int64
			other := newTLS(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit.Add(1) }))
			t.Cleanup(other.Close)
			k := newKeyedServer(t, 0, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, other.URL+"/api/v1/posts", status)
			})
			a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
			_, err := a.Do(t.Context(), postKeyed(), nil)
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
				t.Errorf("the redirect target saw %d sends carrying the key, want 0", n)
			}
		})
	}
}

func TestDoKeyed_nothingSentCannotReachTheServer(t *testing.T) {
	f := newFake(t, answerJSON(http.StatusOK, `{}`))
	addr := f.srv.URL
	f.srv.Close()
	a, _ := newTestAPI(t, addr, "v1.1.0")
	_, err := a.Do(t.Context(), postKeyed(), nil)
	if _, ok := errors.AsType[*UnreachableError](err); !ok {
		t.Errorf("err = %v, want an *UnreachableError: nothing reached the server", err)
	}
}

func TestDoKeyed_anUnknownRowIsRefusedUnsent(t *testing.T) {
	k := newKeyedServer(t, 0, answerJSON(http.StatusCreated, `{}`))
	a, _ := newTestAPI(t, k.srv.URL, "v1.1.0")
	r := postKeyed()
	r.Keyed.Op = "posts.retract"
	if _, err := a.Do(t.Context(), r, nil); err == nil || !strings.Contains(err.Error(), "posts.retract is no keyed row") {
		t.Errorf("err = %v, want the unknown row named", err)
	}
	if n := len(k.requests()); n != 0 {
		t.Errorf("server saw %d sends, want 0", n)
	}
}

// The keyed rows' windows come from the committed document.
func TestKeyedWindows_areTheDocumentsKeyedRows(t *testing.T) {
	got := keyedWindows()
	for _, op := range []string{"posts.create", "reservations.create", "reservations.renew", "reservations.release", "tasks.takenext"} {
		if got[op] != 10*time.Minute {
			t.Errorf("window of %s = %s, want 10m0s", op, got[op])
		}
	}
	if len(got) != 5 {
		t.Errorf("%d keyed rows, want 5: %v", len(got), got)
	}
}

// A server offering HTTP/2 still gets each keyed send over HTTP/1.1, on a
// connection no earlier read warmed.
func TestDoKeyed_goesOverAFreshHTTP1Connection(t *testing.T) {
	var mu sync.Mutex
	var protos, addrs []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		protos, addrs = append(protos, r.Proto), append(addrs, r.RemoteAddr)
		mu.Unlock()
		answerJSON(http.StatusOK, `{}`)(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	a, _ := newTestAPI(t, srv.URL, "v1.1.0")
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	a.keyed.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	reads := srv.Client().Transport.(*http.Transport).Clone()
	a.http = &http.Client{Transport: reads}
	if _, err := a.Do(t.Context(), &Request{Method: http.MethodGet, Path: "/api/v1/me"}, nil); err != nil {
		t.Fatalf("read: %v", err)
	}
	for range 2 {
		if _, err := a.Do(t.Context(), postKeyed(), nil); err != nil {
			t.Fatalf("keyed write: %v", err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if protos[0] != "HTTP/2.0" {
		t.Fatalf("the read went over %s, want HTTP/2.0: the server must offer it", protos[0])
	}
	for i := 1; i < 3; i++ {
		if protos[i] != "HTTP/1.1" {
			t.Errorf("keyed send %d went over %s, want HTTP/1.1", i, protos[i])
		}
	}
	if addrs[1] == addrs[0] || addrs[2] == addrs[1] {
		t.Errorf("connections %v, want a new one for each keyed send", addrs)
	}
}
