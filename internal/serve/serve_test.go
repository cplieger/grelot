package serve

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/obs"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
)

// guard admits the Principal header "key <id>" or "session <id>" on every
// row that is not Public, refusing a key on a session or person row and a
// session on a key row.
type guard struct{}

func parse(r *http.Request) (server.Principal, bool) {
	f := strings.Fields(r.Header.Get("Principal"))
	if len(f) != 2 || (f[0] != "key" && f[0] != "session") {
		return server.Principal{}, false
	}
	return server.Principal{ID: f[1], Key: f[0] == "key"}, true
}

func (guard) Admit(r *http.Request, a httpwire.Access, _ bool) server.Decision {
	p, ok := parse(r)
	refuse := func(code errcode.Code) server.Decision {
		return server.Decision{Refusal: &httpwire.Error{Code: code, Message: "refused"}, Challenge: `Bearer realm="grelot"`}
	}
	switch {
	case !ok:
		return refuse("auth_required")
	case p.Key && a.PersonOnly:
		return refuse("person_required")
	case p.Key && a.Class == httpwire.Session:
		return refuse("auth_session_required")
	case !p.Key && a.Class == httpwire.Key:
		return refuse("auth_key_required")
	case p.Key:
		return server.Decision{Who: p, Scheme: "key"}
	}
	return server.Decision{Who: p, Scheme: "session", Hint: sessionHint}
}

// sessionHint is every test session's account hint.
const sessionHint = "AAAAAAAAAAAAAAAAAAAAAA"

func (guard) Codes(a httpwire.Access) []errcode.Code { return server.AdmitterCodes(a) }

// everyone acts as identity 1.
type everyone struct{ server.Identities }

func (everyone) Act(context.Context, store.ActQuery) (store.Bound, error) {
	return store.Bound{ID: 1}, nil
}

// noStats answers a statistics read with no days counted.
type noStats struct{}

func (noStats) DailyPosts(context.Context, time.Time, int, ids.Identity) (store.Daily[rule.ThreadKind], error) {
	return store.Daily[rule.ThreadKind]{}, nil
}

// heldWakes never wakes a wait, sending on held once each wait watches, so
// a wait holds until its deadline or its context ends.
type heldWakes struct{ held chan struct{} }

func (d heldWakes) Watch(ids.Identity) (<-chan struct{}, func()) {
	d.held <- struct{}{}
	return nil, func() {}
}

// nothingUnread is a message store with no delivery past any read.
type nothingUnread struct{ server.Messages }

func (nothingUnread) Unread(context.Context, ids.Identity) (store.Unread, error) {
	return store.Unread{}, nil
}

// origins is the origin a test browser reaches the server at.
func origins() []string { return []string{"https://grelot.example"} }

func newAPI(t *testing.T, l Limits) (*API, heldWakes) {
	t.Helper()
	bell := heldWakes{held: make(chan struct{}, 16)}
	return newAPIOver(t, l, &server.Stores{Identities: everyone{}, Messages: nothingUnread{}, Wakes: bell, Stats: noStats{}}), bell
}

// newAPIOver is the API over stores, behind the test guard.
func newAPIOver(t *testing.T, l Limits, stores *server.Stores) *API {
	t.Helper()
	s := server.New(&server.Config{Stores: *stores})
	a, err := NewAPI(s, guard{}, origins, httpwire.ClientFloor{
		Below: func(string) bool { return false }, Message: func(string) string { return "" },
	}, l)
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	return a
}

func waitRequest(ctx context.Context, t *testing.T, base, principal string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/events/wait", bytes.NewReader([]byte(`{"wait_ms":600000}`)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Principal", principal)
	if strings.HasPrefix(principal, "session ") {
		r.Header.Set("Account-Expect", strconv.Quote(sessionHint))
	}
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

func hold(ctx context.Context, t *testing.T, a *API, bell heldWakes, principal string) <-chan answer {
	t.Helper()
	done := make(chan answer, 1)
	go func() { done <- record(a.Handler(), waitRequest(ctx, t, "", principal)) }()
	synctest.Wait()
	select {
	case <-bell.held:
	default:
		t.Fatalf("the wait as %s watched nothing", principal)
	}
	select {
	case got := <-done:
		t.Fatalf("the wait as %s answered %d %s, want it held", principal, got.status, got.body)
	default:
	}
	return done
}

// stopped fails t unless every wait on dones answered 200 with wake
// false before the bubble's clock moved.
func stopped(t *testing.T, dones ...<-chan answer) {
	t.Helper()
	synctest.Wait()
	for i, done := range dones {
		select {
		case got := <-done:
			if got.status != http.StatusOK || !noWake(got.body) {
				t.Errorf("wait %d answered %d %s, want 200 wake false", i+1, got.status, got.body)
			}
		default:
			t.Errorf("wait %d is still held, want its answer now", i+1)
		}
	}
}

func noWake(body string) bool {
	var a map[string]json.RawMessage
	return json.Unmarshal([]byte(body), &a) == nil && string(a["wake"]) == "false"
}

func idle(t *testing.T, a *API) {
	t.Helper()
	a.holds.mu.Lock()
	defer a.holds.mu.Unlock()
	if a.holds.total != 0 || len(a.holds.per) != 0 || len(a.holds.cancels) != 0 {
		t.Errorf("the holds keep %d held, %d credentials and %d cancel funcs, want none", a.holds.total, len(a.holds.per), len(a.holds.cancels))
	}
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
		synctest.Test(t, func(t *testing.T) {
			a, bell := newAPI(t, Limits{HeldPerCredential: 1, HeldTotal: 8})
			first := hold(t.Context(), t, a, bell, "key k1")
			if got := refused(t, a, "key k1"); got.status != http.StatusTooManyRequests || got.code != "held_limit" {
				t.Errorf("a second wait on k1 answered %d %q, want 429 held_limit", got.status, got.code)
			}
			other := hold(t.Context(), t, a, bell, "session k1")
			a.holds.stop(t.Context())
			stopped(t, first, other)
			idle(t, a)
		})
	})
	t.Run("per server", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, bell := newAPI(t, Limits{HeldPerCredential: 4, HeldTotal: 2})
			first := hold(t.Context(), t, a, bell, "key k1")
			second := hold(t.Context(), t, a, bell, "key k2")
			if got := refused(t, a, "key k3"); got.status != http.StatusTooManyRequests || got.code != "held_limit" {
				t.Errorf("a third wait answered %d %q, want 429 held_limit", got.status, got.code)
			}
			a.holds.stop(t.Context())
			stopped(t, first, second)
			idle(t, a)
		})
	})
	t.Run("a freed slot", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, bell := newAPI(t, Limits{HeldPerCredential: 1, HeldTotal: 1})
			ctx, cancel := context.WithCancel(t.Context())
			first := hold(ctx, t, a, bell, "key k1")
			cancel()
			stopped(t, first)
			idle(t, a)
			next := hold(t.Context(), t, a, bell, "key k1")
			a.holds.stop(t.Context())
			stopped(t, next)
			idle(t, a)
		})
	})
	t.Run("after a stop", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			a, _ := newAPI(t, Limits{})
			a.holds.stop(t.Context())
			done := make(chan answer, 1)
			go func() { done <- record(a.Handler(), waitRequest(t.Context(), t, "", "key k1")) }()
			stopped(t, done)
			idle(t, a)
		})
	})
	t.Run("negative", func(t *testing.T) {
		s := server.New(&server.Config{})
		if _, err := NewAPI(s, guard{}, origins, httpwire.ClientFloor{}, Limits{HeldTotal: -1}); err == nil {
			t.Error("a negative cap built an API")
		}
	})
}

// hold ends the context it was handed when it refuses a request and when
// it releases one it admitted, while that context's parent lives on.
func TestHoldEndsTheContextOfARefusalAndARelease(t *testing.T) {
	h := newHolds(1, 8)
	ended := 0
	ctx := context.WithValue(t.Context(), cancelKey{}, context.CancelFunc(func() { ended++ }))
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/events/wait", http.NoBody)
	release, refusal := h.hold(r)
	if refusal != nil || ended != 0 {
		t.Fatalf("the first hold answered %v with %d ends, want it held", refusal, ended)
	}
	if _, refusal := h.hold(r); refusal == nil || refusal.Code != "held_limit" || ended != 1 {
		t.Errorf("the second hold answered %v with %d ends, want held_limit with its context ended", refusal, ended)
	}
	release()
	if ended != 2 {
		t.Errorf("the release left %d ends, want the held context ended too", ended)
	}
}

func TestKeyRate(t *testing.T) {
	a, _ := newAPI(t, Limits{KeyRate: httpserver.KeyedRate{Burst: 1, Interval: time.Hour}})
	get := func(principal string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stats", http.NoBody)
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

func TestListenRefusesOneSocketForTwo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		c     Config
		names []string
	}{
		{name: "the HTTPS and operations ports", c: Config{Addr: "127.0.0.1:9737", PlainAddr: "127.0.0.1:9738", OpsAddr: ":9737"}, names: []string{SettingAddr, SettingOpsAddr}},
		{name: "the HTTPS and HTTP ports", c: Config{Addr: "127.0.0.1:9737", PlainAddr: ":9737"}, names: []string{SettingAddr, SettingPlainAddr}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newAPI(t, Limits{})
			tc.c.Metrics, tc.c.DataDir = obs.New(), t.TempDir()
			_, err := Listen(t.Context(), &tc.c, a)
			for _, name := range tc.names {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("Listen = %v, want a refusal naming %s", err, name)
				}
			}
			if entries, _ := os.ReadDir(tc.c.DataDir); len(entries) != 0 {
				t.Errorf("a refused Listen left %d entries in DATA_DIR, want none", len(entries))
			}
		})
	}
}

func testConfig(t *testing.T) *Config {
	t.Helper()
	return &Config{
		Metrics: obs.New(), Logger: slog.New(slog.DiscardHandler), DataDir: t.TempDir(),
		Addr: "127.0.0.1:0", PlainAddr: "127.0.0.1:0", OpsAddr: "127.0.0.1:0",
	}
}

// client trusts the bundle Listen wrote in c's DATA_DIR and follows no
// redirect.
func client(t *testing.T, c *Config) http.RoundTripper {
	t.Helper()
	pem, err := os.ReadFile(filepath.Join(c.DataDir, "tls-public", "bundle.pem"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("the trust bundle holds no certificate")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	t.Cleanup(tr.CloseIdleConnections)
	return tr
}

// needsCerts skips on Windows, where filesafe refuses the private
// directory httpserver.OpenCerts keeps the TLS key in.
func needsCerts(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("OpenCerts needs a private directory, which filesafe refuses on Windows")
	}
}

func listen(t *testing.T) (*Listeners, heldWakes, http.RoundTripper) {
	t.Helper()
	a, bell := newAPI(t, Limits{})
	l, rt := listenAPI(t, a)
	return l, bell, rt
}

// listenAPI binds a's listeners as a server does, with a client that
// trusts their bundle.
func listenAPI(t *testing.T, a *API) (*Listeners, http.RoundTripper) {
	t.Helper()
	needsCerts(t)
	c := testConfig(t)
	l, err := Listen(t.Context(), c, a)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	return l, client(t, c)
}

// reply is a finished round trip's status, headers and body.
type reply struct {
	header http.Header
	body   string
	status int
}

func send(t *testing.T, rt http.RoundTripper, method, url string) reply {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Principal", "key k1")
	res, err := rt.RoundTrip(r)
	if err != nil {
		return reply{header: http.Header{}, body: err.Error()}
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return reply{status: res.StatusCode, header: res.Header, body: string(b)}
}

func get(t *testing.T, rt http.RoundTripper, url string) (int, string) {
	t.Helper()
	res := send(t, rt, http.MethodGet, url)
	return res.status, res.body
}

func TestServe(t *testing.T) {
	l, bell, rt := listen(t)
	api, plain, ops := "https://"+l.Addr().String(), "http://"+l.PlainAddr().String(), "http://"+l.OpsAddr().String()
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()

	res := send(t, rt, http.MethodGet, api+"/api/stats")
	if res.status != http.StatusOK || !strings.Contains(res.body, `"posts"`) {
		t.Errorf("the API answered %d %s", res.status, res.body)
	}
	if hsts := res.header.Get("Strict-Transport-Security"); hsts != "max-age=31536000" {
		t.Errorf("an HTTPS answer carried Strict-Transport-Security %q, want max-age=31536000", hsts)
	}
	if code, _ := get(t, rt, api+"/healthz"); code != http.StatusNotFound {
		t.Errorf("/healthz on the API port answered %d, want 404", code)
	}
	if code, body := get(t, rt, api+httpwire.APICatalogPath); code != http.StatusOK || !strings.Contains(body, "/api/openapi.json") {
		t.Errorf("the API catalog answered %d %s, want 200 linking the document", code, body)
	}
	res = send(t, http.DefaultTransport, http.MethodGet, plain+"/api/stats?limit=1")
	if want := api + "/api/stats?limit=1"; res.status != http.StatusPermanentRedirect || res.header.Get("Location") != want {
		t.Errorf("a GET on the HTTP port answered %d to %q, want 308 to %s", res.status, res.header.Get("Location"), want)
	}
	res = send(t, http.DefaultTransport, http.MethodPost, plain+"/api/events/wait")
	if env, err := httpwire.DecodeEnvelope([]byte(res.body)); res.status != http.StatusForbidden || err != nil || env.Code != "auth_https_required" {
		t.Errorf("a POST on the HTTP port answered %d %s, want 403 auth_https_required", res.status, res.body)
	}
	cookie, err := http.NewRequestWithContext(t.Context(), http.MethodGet, plain+"/api/stats", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	cookie.Header.Set("Cookie", "__Host-auth_session=x")
	if res, err := http.DefaultTransport.RoundTrip(cookie); err != nil {
		t.Errorf("a GET with the session cookie on the HTTP port failed: %v", err)
	} else {
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if env, err := httpwire.DecodeEnvelope(b); res.StatusCode != http.StatusForbidden || err != nil || env.Code != "auth_https_required" {
			t.Errorf("a GET with the session cookie on the HTTP port answered %d %s, want 403 auth_https_required", res.StatusCode, b)
		}
	}
	if code, body := get(t, http.DefaultTransport, ops+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz answered %d %q", code, body)
	}
	if code, body := get(t, http.DefaultTransport, ops+"/metrics"); code != http.StatusOK || !strings.Contains(body, "grelot_posts_refused_total") {
		t.Errorf("/metrics answered %d", code)
	}
	if code, _ := get(t, http.DefaultTransport, ops+"/api/stats"); code != http.StatusNotFound {
		t.Errorf("the API on the operations port answered %d, want 404", code)
	}

	waited := make(chan answer, 1)
	go func() {
		res, err := rt.RoundTrip(waitRequest(t.Context(), t, api, "key k1"))
		if err != nil {
			waited <- answer{body: err.Error()}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		waited <- answer{status: res.StatusCode, body: string(b)}
	}()
	// Real sockets stay outside a bubble, so a real-time watchdog bounds
	// each wait here.
	select {
	case <-bell.held:
		select {
		case got := <-waited:
			t.Fatalf("the wait answered %d %s before the stop", got.status, got.body)
		default:
		}
	case got := <-waited:
		t.Fatalf("the wait answered %d %s before it was held", got.status, got.body)
	case <-time.After(10 * time.Second):
		t.Fatal("the wait was not held within 10 s")
	}
	stop()
	if got := answered(t, waited); got.status != http.StatusOK || !noWake(got.body) {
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
	if code, _ := get(t, http.DefaultTransport, ops+"/healthz"); code != 0 {
		t.Errorf("the operations listener answered %d after Serve returned", code)
	}
	rec := httptest.NewRecorder()
	l.healthz(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", http.NoBody))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/healthz after the drain began answered %d, want 503", rec.Code)
	}
}

// freeAddr is a loopback address no listener holds when it returns.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func TestListenReleasesItsPortsWhenOpsFails(t *testing.T) {
	needsCerts(t)
	a, _ := newAPI(t, Limits{})
	c := testConfig(t)
	// 192.0.2.1 (RFC 5737) is on no interface, so the bind fails at once,
	// where a held port is retried for 5 s.
	c.Addr, c.PlainAddr, c.OpsAddr = freeAddr(t), freeAddr(t), "192.0.2.1:0"
	if _, err := Listen(t.Context(), c, a); err == nil || !strings.Contains(err.Error(), SettingOpsAddr) {
		t.Fatalf("Listen = %v, want a refusal naming %s", err, SettingOpsAddr)
	}
	for _, addr := range []string{c.Addr, c.PlainAddr} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			t.Errorf("%s is still bound after the failed Listen: %v", addr, err)
			continue
		}
		_ = ln.Close()
	}
}

func TestListenRefusesARelativeDataDir(t *testing.T) {
	a, _ := newAPI(t, Limits{})
	wd := t.TempDir()
	t.Chdir(wd)
	c := testConfig(t)
	c.DataDir = ""
	if _, err := Listen(t.Context(), c, a); err == nil || !strings.Contains(err.Error(), SettingDataDir) {
		t.Errorf("Listen = %v, want a refusal naming %s", err, SettingDataDir)
	}
	if entries, _ := os.ReadDir(wd); len(entries) != 0 {
		t.Errorf("a refused Listen left %d entries in the working directory, want none", len(entries))
	}
}

func TestListenDropsABadAllowedHost(t *testing.T) {
	needsCerts(t)
	a, _ := newAPI(t, Limits{})
	c := testConfig(t)
	var logs bytes.Buffer
	c.Logger, c.OpsHosts = slog.New(slog.NewJSONHandler(&logs, nil)), []string{"not a host", "scrape.example"}
	l, err := Listen(t.Context(), c, a)
	if err != nil {
		t.Fatalf("Listen = %v, want a start past a bad %s entry", err, SettingOpsHosts)
	}
	line := logs.String()
	for _, want := range []string{"dropped the ops host entries", `"setting":"` + SettingOpsHosts + `"`, `"positions":[1]`} {
		if !strings.Contains(line, want) {
			t.Errorf("the log %s, want %s", line, want)
		}
	}
	if strings.Contains(line, "not a host") {
		t.Errorf("the log %s names the dropped entry", line)
	}
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()
	ops := "http://" + l.OpsAddr().String()
	for _, tc := range []struct {
		host   string
		status int
	}{{"scrape.example", http.StatusOK}, {"evil.example", http.StatusForbidden}} {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, ops+"/healthz", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		r.Host = tc.host
		res, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatalf("GET /healthz as %s: %v", tc.host, err)
		}
		b, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != tc.status {
			t.Errorf("GET /healthz as %s answered %d %s, want %d", tc.host, res.StatusCode, b, tc.status)
		}
		if tc.status == http.StatusOK {
			continue
		}
		if env, err := httpwire.DecodeEnvelope(b); err != nil || env.Code != "host_not_allowed" || !strings.Contains(env.Remediation, SettingOpsHosts) {
			t.Errorf("the refusal of %s was %s, want host_not_allowed naming %s", tc.host, b, SettingOpsHosts)
		}
	}
	stop()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

func TestServeRefusesANonCanonicalPath(t *testing.T) {
	l, _, rt := listen(t)
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()
	api := "https://" + l.Addr().String()
	for _, path := range []string{"//x", "/a/../api/stats"} {
		res := send(t, rt, http.MethodGet, api+path)
		if env, err := httpwire.DecodeEnvelope([]byte(res.body)); res.status != http.StatusBadRequest || err != nil || env.Code != "non_canonical_path" {
			t.Errorf("GET %s answered %d %s, want 400 non_canonical_path", path, res.status, res.body)
		}
	}
	stop()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

// refusedTransfers answers every transfer as the store answers a
// delegate's, sending the name the route decoded on names.
type refusedTransfers struct {
	server.Agents
	names chan ids.Name
}

func (f refusedTransfers) Transfer(_ context.Context, _ string, t *store.Transfer) (store.Identity, error) {
	f.names <- t.Name
	return store.Identity{}, store.ErrDelegateTransfer
}

// A delegate's handle, its slash escaped inside one path segment, passes
// the production gates to the transfer route, which answers the delegate
// refusal on the name field.
func TestServeAnswersADelegatesTransferOnItsName(t *testing.T) {
	names := make(chan ids.Name, 1)
	a := newAPIOver(t, Limits{}, &server.Stores{
		Identities: everyone{}, Agents: refusedTransfers{names: names}, Messages: nothingUnread{}, Wakes: heldWakes{held: make(chan struct{}, 1)}, Stats: noStats{},
	})
	l, rt := listenAPI(t, a)
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()
	body := `{"id":5,"generation":1,"old_key":"k1","new_key":"k2"}`
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+l.Addr().String()+"/api/identities/ada%2Freview/transfer", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Principal", "session s1")
	r.Header.Set("Account-Expect", strconv.Quote(sessionHint))
	r.Header.Set("If-Match", `"open1.1"`)
	res, err := rt.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	env, err := httpwire.DecodeEnvelope(b)
	if res.StatusCode != http.StatusBadRequest || err != nil || env.Code != "invalid_body" || len(env.Fields) != 1 || env.Fields[0].Path != "name" || env.Fields[0].Code != errcode.FieldEnum {
		t.Errorf("the transfer of ada/review answered %d %s, want 400 invalid_body on name, enum", res.StatusCode, b)
	}
	select {
	case n := <-names:
		if n != "ada/review" {
			t.Errorf("the route decoded the name %q, want ada/review", n)
		}
	default:
		t.Error("the transfer never reached the store")
	}
	stop()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

func TestRouteLabels(t *testing.T) {
	l, _, rt := listen(t)
	ctx, stop := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- l.Serve(ctx) }()
	api := "https://" + l.Addr().String()
	for path, want := range map[string]int{"/api/stats": http.StatusOK, "/api/version": http.StatusOK, "/api/nope": http.StatusNotFound} {
		if code, body := get(t, rt, api+path); code != want {
			t.Errorf("GET %s answered %d %s, want %d", path, code, body, want)
		}
	}
	_, page := get(t, http.DefaultTransport, "http://"+l.OpsAddr().String()+"/metrics")
	var lines []string
	for line := range strings.Lines(page) {
		if strings.HasPrefix(line, "grelot_http_requests_total{") {
			lines = append(lines, line)
		}
	}
	for _, want := range [][2]string{{`route="/api/stats"`, `code="200"`}, {`route="/api/version"`, `code="200"`}, {`route="unmatched"`, `code="404"`}} {
		if !slices.ContainsFunc(lines, func(line string) bool {
			return strings.Contains(line, want[0]) && strings.Contains(line, want[1])
		}) {
			t.Errorf("no request line carries %s and %s in %q", want[0], want[1], lines)
		}
	}
	if slices.ContainsFunc(lines, func(line string) bool { return strings.Contains(line, `route="/api/"`) }) {
		t.Errorf("a request line carries the API prefix as its route: %q", lines)
	}
	stop()
	if err := <-served; err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

func TestListenStartsPastARefusedProxy(t *testing.T) {
	needsCerts(t)
	a, _ := newAPI(t, Limits{})
	c := testConfig(t)
	var logs bytes.Buffer
	c.Logger, c.TrustedProxies = slog.New(slog.NewJSONHandler(&logs, nil)), []string{"10.0.0.0/8"}
	l, err := Listen(t.Context(), c, a)
	if err != nil {
		t.Fatalf("Listen = %v, want a start past a refused trusted proxy", err)
	}
	if line := logs.String(); !strings.Contains(line, `"positions":[1]`) || strings.Contains(line, "10.0.0.0") {
		t.Errorf("the log %s, want the refused position counted from 1 and never the entry", line)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := l.Serve(ctx); err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

func TestListenStartsPastARefusedHostEntry(t *testing.T) {
	needsCerts(t)
	a, _ := newAPI(t, Limits{})
	c := testConfig(t)
	var logs bytes.Buffer
	c.Logger = slog.New(slog.NewJSONHandler(&logs, nil))
	c.PublicURLs = []string{"https://grelot.example", "http://plain.example"}
	c.Aliases = []string{"https://alias.example/path"}
	l, err := Listen(t.Context(), c, a)
	if err != nil {
		t.Fatalf("Listen = %v, want a start past refused host entries", err)
	}
	line := logs.String()
	for _, want := range []string{"host list entries refused", `"public_urls":[2]`, `"aliases":[1]`} {
		if !strings.Contains(line, want) {
			t.Errorf("the log %s, want %s", line, want)
		}
	}
	if strings.Contains(line, "plain.example") || strings.Contains(line, "alias.example") {
		t.Errorf("the log %s names a refused entry", line)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if err := l.Serve(ctx); err != nil {
		t.Errorf("Serve = %v after a stop", err)
	}
}

func TestFromOne(t *testing.T) {
	if got := fromOne([]int{0, 3}); !slices.Equal(got, []int{1, 4}) {
		t.Errorf("fromOne([0 3]) = %v, want [1 4]", got)
	}
	if got := fromOne(nil); len(got) != 0 {
		t.Errorf("fromOne(nil) = %v, want empty", got)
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
	l, _, _ := listen(t)
	ops := "http://" + l.OpsAddr().String()
	l.https = &broken{Listener: l.https}
	err := l.Serve(t.Context())
	if !errors.Is(err, errAccept) {
		t.Errorf("Serve = %v, want the API's accept error", err)
	}
	if code, _ := get(t, http.DefaultTransport, ops+"/healthz"); code != 0 {
		t.Errorf("the operations listener answered %d after the API failed", code)
	}
}

// A rate refusal's Retry-After is the wait rounded up to whole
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
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/stats", http.NoBody)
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

func (m removals) Remove(context.Context, store.Remove) (store.Removed, error) {
	m.calls.Add(1)
	return store.Removed{}, store.ErrNotFound
}

func (m removals) DeleteThread(context.Context, store.ThreadDelete) error {
	m.calls.Add(1)
	return store.ErrNotFound
}

func TestGuardRefusesByClass(t *testing.T) {
	var calls atomic.Int32
	s := server.New(&server.Config{
		Stores: server.Stores{Identities: everyone{}, Messages: removals{calls: &calls}, Stats: noStats{}},
	})
	a, err := NewAPI(s, guard{}, origins, httpwire.ClientFloor{
		Below: func(string) bool { return false }, Message: func(string) string { return "" },
	}, Limits{})
	if err != nil {
		t.Fatalf("NewAPI: %v", err)
	}
	for _, tc := range []struct{ principal, method, target string }{
		{"key k1", http.MethodDelete, "/api/threads/7"},
		{"session s1", http.MethodPost, "/api/posts/1/retract"},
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
