package serve

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/obs"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

type principalKey struct{}

// guard admits the Principal header "key <id>" or "session <id>" on every
// row that is not Public, refusing a key on a session or person row and a
// session on a key row.
type guard struct{}

// refusedClass reports whether a's class refuses p.
func refusedClass(p server.Principal, a httpwire.Access) bool {
	if p.Key {
		return a.Class == httpwire.Session || a.PersonOnly
	}
	return a.Class == httpwire.Key
}

func parse(r *http.Request) (server.Principal, bool) {
	f := strings.Fields(r.Header.Get("Principal"))
	if len(f) != 2 || (f[0] != "key" && f[0] != "session") {
		return server.Principal{}, false
	}
	return server.Principal{ID: f[1], Key: f[0] == "key"}, true
}

func (guard) Wrap(ep *httpwire.Endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := parse(r)
		switch {
		case ep.Access.Class == httpwire.Public:
		case !ok:
			http.Error(w, "refused", http.StatusUnauthorized)
			return
		case refusedClass(p, ep.Access):
			http.Error(w, "refused", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

func (guard) Codes(a httpwire.Access) []httpserver.ErrorCode { return server.GuardCodes(a) }

func (guard) Shape(r *http.Request) httpwire.Shape {
	p, ok := parse(r)
	switch {
	case !ok:
		return httpwire.Shape{Principal: httpwire.ShapeAnonymous}
	case p.Key:
		return httpwire.Shape{Principal: httpwire.ShapeKey, Scopes: []string{"agent"}}
	}
	return httpwire.Shape{Principal: httpwire.ShapeSession}
}

func (guard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{{Principal: httpwire.ShapeAnonymous}, {Principal: httpwire.ShapeSession}, {Principal: httpwire.ShapeKey, Scopes: []string{"agent"}}}
}

func (guard) Admits(s httpwire.Shape, a httpwire.Access) bool {
	switch {
	case a.Class == httpwire.Public:
		return true
	case s.Principal == httpwire.ShapeAnonymous:
		return false
	}
	return !refusedClass(server.Principal{Key: s.Principal == httpwire.ShapeKey}, a)
}

func (guard) Person(context.Context) error { return nil }

func principalOf(ctx context.Context) (server.Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(server.Principal)
	return p, ok && p.ID != ""
}

// everyone acts as identity 1.
type everyone struct{ server.Identities }

func (everyone) Act(context.Context, server.Principal, server.Acting) (wire.IdentityID, error) {
	return 1, nil
}

// noStats answers a statistics read with no days counted.
type noStats struct{}

func (noStats) DailyPosts(context.Context, time.Time, int) (store.Daily[rule.ThreadKind], error) {
	return store.Daily[rule.ThreadKind]{}, nil
}

// heldWakes never wakes a wait, sending on held once each wait watches, so
// a wait holds until its deadline or its context ends.
type heldWakes struct{ held chan struct{} }

func (d heldWakes) Watch(wire.IdentityID) (<-chan struct{}, func()) {
	d.held <- struct{}{}
	return nil, func() {}
}

// nothingUnread is a message store with no delivery past any read.
type nothingUnread struct{ server.Messages }

func (nothingUnread) Unread(context.Context, wire.IdentityID) (store.Unread, error) {
	return store.Unread{}, nil
}

func newAPI(t *testing.T, l Limits) (*API, heldWakes) {
	t.Helper()
	bell := heldWakes{held: make(chan struct{}, 16)}
	s := server.New(&server.Config{
		Stores:    server.Stores{Identities: everyone{}, Messages: nothingUnread{}, Wakes: bell, Stats: noStats{}},
		Principal: principalOf,
	})
	a, err := NewAPI(s, guard{}, httpwire.ClientFloor{
		Below: func(string) bool { return false }, Message: func(string) string { return "" },
	}, l)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return a, bell
}

func waitRequest(ctx context.Context, t *testing.T, base, principal string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/events/wait", bytes.NewReader([]byte(`{"wait_ms":600000}`)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Principal", principal)
	return r
}

// answer is a finished request's status and envelope code.
type answer struct {
	body   string
	code   string
	status int
}

func record(h http.Handler, r *http.Request) answer {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	a := answer{status: rec.Code, body: rec.Body.String()}
	if env, err := httpwire.DecodeEnvelope(rec.Body.Bytes()); err == nil {
		a.code = string(env.Code)
	}
	return a
}

// refused sends a wait as principal that must be refused; a wait the caps
// let through is held only until a short deadline, so it fails, not hangs.
func refused(t *testing.T, a *API, principal string) answer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	return record(a.Handler(), waitRequest(ctx, t, "", principal))
}

// hold starts a wait as principal and returns once it is held, with the
// channel its answer arrives on.
func hold(t *testing.T, a *API, bell heldWakes, principal string) <-chan answer {
	t.Helper()
	done := make(chan answer, 1)
	go func() { done <- record(a.Handler(), waitRequest(t.Context(), t, "", principal)) }()
	select {
	case <-bell.held:
	case got := <-done:
		t.Fatalf("the wait as %s answered %d %s, want it held", principal, got.status, got.body)
	}
	return done
}

// answered is a held wait's answer, failing the test when none arrives
// within 10 s: a stop must answer every held wait.
func answered(t *testing.T, done <-chan answer) answer {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("a held wait was not answered within 10 s of the stop")
		return answer{}
	}
}

func TestHeldCaps(t *testing.T) {
	t.Run("per credential", func(t *testing.T) {
		a, bell := newAPI(t, Limits{HeldPerCredential: 1, HeldTotal: 8})
		first := hold(t, a, bell, "key k1")
		if got := refused(t, a, "key k1"); got.status != http.StatusTooManyRequests || got.code != "held_limit" {
			t.Errorf("a second wait on k1 answered %d %q, want 429 held_limit", got.status, got.code)
		}
		other := hold(t, a, bell, "session k1")
		a.holds.stop(t.Context())
		for _, done := range []<-chan answer{first, other} {
			if got := answered(t, done); got.status != http.StatusOK || !strings.Contains(got.body, `"wake":false`) {
				t.Errorf("a held wait at stop answered %d %s, want 200 wake false", got.status, got.body)
			}
		}
	})
	t.Run("per server", func(t *testing.T) {
		a, bell := newAPI(t, Limits{HeldPerCredential: 4, HeldTotal: 2})
		hold(t, a, bell, "key k1")
		hold(t, a, bell, "key k2")
		if got := refused(t, a, "key k3"); got.status != http.StatusTooManyRequests || got.code != "held_limit" {
			t.Errorf("a third wait answered %d %q, want 429 held_limit", got.status, got.code)
		}
		a.holds.stop(t.Context())
	})
	t.Run("a freed slot", func(t *testing.T) {
		a, bell := newAPI(t, Limits{HeldPerCredential: 1, HeldTotal: 1})
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan answer, 1)
		go func() { done <- record(a.Handler(), waitRequest(ctx, t, "", "key k1")) }()
		<-bell.held
		cancel()
		<-done
		next := hold(t, a, bell, "key k1")
		a.holds.stop(t.Context())
		answered(t, next)
	})
	t.Run("after a stop", func(t *testing.T) {
		a, _ := newAPI(t, Limits{})
		a.holds.stop(t.Context())
		done := make(chan answer, 1)
		go func() { done <- record(a.Handler(), waitRequest(t.Context(), t, "", "key k1")) }()
		if got := answered(t, done); got.status != http.StatusOK || !strings.Contains(got.body, `"wake":false`) {
			t.Errorf("a wait after stop answered %d %s, want 200 wake false", got.status, got.body)
		}
	})
	t.Run("negative", func(t *testing.T) {
		s := server.New(&server.Config{Principal: principalOf})
		if _, err := NewAPI(s, guard{}, httpwire.ClientFloor{}, Limits{HeldTotal: -1}); err == nil {
			t.Error("a negative cap built an API")
		}
	})
}

func TestKeyRate(t *testing.T) {
	a, _ := newAPI(t, Limits{KeyRate: httpserver.KeyedRate{Burst: 1, Interval: time.Hour}})
	get := func(principal string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/stats", http.NoBody)
		r.Header.Set("Principal", principal)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, r)
		return rec
	}
	if rec := get("key k1"); rec.Code != http.StatusOK {
		t.Fatalf("the first call answered %d %s", rec.Code, rec.Body)
	}
	if rec := get("key k1"); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "3600" {
		t.Errorf("the second call answered %d, Retry-After %q, want 429 and 3600", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := get("key k2"); rec.Code != http.StatusOK {
		t.Errorf("another key answered %d, want its own bucket", rec.Code)
	}
	for range 3 {
		if rec := get("session k1"); rec.Code != http.StatusOK {
			t.Errorf("a session answered %d: sessions are never counted", rec.Code)
		}
	}
}

func TestListenRefusesOneSocketForBoth(t *testing.T) {
	a, _ := newAPI(t, Limits{})
	_, err := Listen(t.Context(), &Config{Metrics: obs.New(), Addr: "127.0.0.1:9737", OpsAddr: ":9737"}, a)
	if err == nil || !strings.Contains(err.Error(), SettingAddr) || !strings.Contains(err.Error(), SettingOpsAddr) {
		t.Errorf("Listen = %v, want a refusal naming both settings", err)
	}
}

func listen(t *testing.T) (*Listeners, heldWakes) {
	t.Helper()
	a, bell := newAPI(t, Limits{})
	l, err := Listen(t.Context(), &Config{Metrics: obs.New(), Logger: slog.New(slog.DiscardHandler), Addr: "127.0.0.1:0", OpsAddr: "127.0.0.1:0"}, a)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	return l, bell
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Principal", "key k1")
	res, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestServe(t *testing.T) {
	l, bell := listen(t)
	api, ops := "http://"+l.Addr().String(), "http://"+l.OpsAddr().String()
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()

	if code, body := get(t, api+"/api/v1/stats"); code != http.StatusOK || !strings.Contains(body, `"posts"`) {
		t.Errorf("the API answered %d %s", code, body)
	}
	if code, _ := get(t, api+"/healthz"); code != http.StatusNotFound {
		t.Errorf("/healthz on the API port answered %d, want 404", code)
	}
	if code, body := get(t, ops+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz answered %d %q", code, body)
	}
	if code, body := get(t, ops+"/metrics"); code != http.StatusOK || !strings.Contains(body, "grelot_posts_refused_total") {
		t.Errorf("/metrics answered %d", code)
	}
	if code, _ := get(t, ops+"/api/v1/stats"); code != http.StatusNotFound {
		t.Errorf("the API on the operations port answered %d, want 404", code)
	}

	waited := make(chan answer, 1)
	go func() {
		res, err := http.DefaultTransport.RoundTrip(waitRequest(t.Context(), t, api, "key k1"))
		if err != nil {
			waited <- answer{body: err.Error()}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		waited <- answer{status: res.StatusCode, body: string(b)}
	}()
	<-bell.held
	stop()
	if got := answered(t, waited); got.status != http.StatusOK || !strings.Contains(got.body, `"wake":false`) {
		t.Errorf("the held wait at stop answered %d %s, want 200 wake false", got.status, got.body)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Errorf("Serve = %v, want nil after a stop", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return within 10 s of the stop")
	}
	if code, _ := get(t, ops+"/healthz"); code != 0 {
		t.Errorf("the operations listener answered %d after Serve returned", code)
	}
	rec := httptest.NewRecorder()
	l.healthz(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/healthz after the drain began answered %d, want 503", rec.Code)
	}
}

// broken fails its first Accept.
type broken struct {
	net.Listener
	once sync.Once
}

var errAccept = errors.New("accept failed")

func (b *broken) Accept() (net.Conn, error) {
	var fail bool
	b.once.Do(func() { fail = true })
	if fail {
		return nil, errAccept
	}
	return b.Listener.Accept()
}

func TestServeAPIFailureStopsBoth(t *testing.T) {
	l, _ := listen(t)
	ops := "http://" + l.OpsAddr().String()
	l.api = &broken{Listener: l.api}
	err := l.Serve(t.Context())
	if !errors.Is(err, errAccept) {
		t.Errorf("Serve = %v, want the API's accept error", err)
	}
	if code, _ := get(t, ops+"/healthz"); code != 0 {
		t.Errorf("the operations listener answered %d after the API failed", code)
	}
}

// PR-21: a rate refusal's Retry-After is the wait rounded up to whole
// seconds, at least 1 (RFC 9110 section 10.2.3 takes whole seconds).
func TestRetryAfterRoundsUp(t *testing.T) {
	for _, tc := range []struct {
		name     string
		interval time.Duration
		want     string
	}{
		{name: "under a second", interval: 100 * time.Millisecond, want: "1"},
		{name: "a second and a half", interval: 1500 * time.Millisecond, want: "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newAPI(t, Limits{KeyRate: httpserver.KeyedRate{Burst: 1, Interval: tc.interval}})
			var rec *httptest.ResponseRecorder
			for range 2 {
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/stats", http.NoBody)
				r.Header.Set("Principal", "key k1")
				rec = httptest.NewRecorder()
				a.Handler().ServeHTTP(rec, r)
			}
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != tc.want {
				t.Errorf("the second call answered %d, Retry-After %q, want 429 and %s", rec.Code, rec.Header().Get("Retry-After"), tc.want)
			}
		})
	}
}

// removals counts the removals that reach the store.
type removals struct {
	server.Messages
	calls *atomic.Int32
}

func (m removals) Remove(context.Context, store.Remove) (store.Message, bool, error) {
	m.calls.Add(1)
	return store.Message{}, false, store.ErrNotFound
}

func (m removals) DeleteThread(context.Context, store.ThreadDelete) error {
	m.calls.Add(1)
	return store.ErrNotFound
}

func TestGuardRefusesByClass(t *testing.T) {
	var calls atomic.Int32
	s := server.New(&server.Config{
		Stores:    server.Stores{Identities: everyone{}, Messages: removals{calls: &calls}, Stats: noStats{}},
		Principal: principalOf,
	})
	a, err := NewAPI(s, guard{}, httpwire.ClientFloor{
		Below: func(string) bool { return false }, Message: func(string) string { return "" },
	}, Limits{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	for _, tc := range []struct{ principal, method, target string }{
		{"key k1", http.MethodDelete, "/api/v1/threads/7"},
		{"session s1", http.MethodPost, "/api/v1/posts/1/retract"},
	} {
		r := httptest.NewRequestWithContext(t.Context(), tc.method, tc.target, http.NoBody)
		r.Header.Set("Principal", tc.principal)
		if got := record(a.Handler(), r); got.status != http.StatusForbidden {
			t.Errorf("%s %s as %s answered %d %s, want 403", tc.method, tc.target, tc.principal, got.status, got.body)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("%d refused calls reached the store, want none", n)
	}
}
