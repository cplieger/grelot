//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// output is the log of a lab. The test reads and empties it while the server runs.
type output struct {
	buf bytes.Buffer
	mu  sync.Mutex
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

func (o *output) Reset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.buf.Reset()
}

// lab is a server without a network, on a store of its own.
type lab struct {
	*Server
	t        *testing.T
	log      *output
	end      func()
	over     chan struct{} // closed when it ends
	began    time.Time     // when the watcher of eve started
	got      atomic.Value  // the last wake it got
	watchers sync.WaitGroup
}

// newLab builds a server with its clockwork. end stops both, as a bubble has to.
func newLab(t *testing.T) *lab { t.Helper(); return newLabIn(t, t.TempDir(), false) }

// newLabIn has its data in a folder, and makes backups if it should.
func newLabIn(t *testing.T, dir string, backups bool) *lab {
	t.Helper()
	log := &output{}
	logger := slog.New(slog.NewJSONHandler(log, nil))
	c := store.Config{Dir: dir, Version: "test", Logger: logger}
	st, err := store.Open(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	var nights *backup.Backups
	if backups {
		if nights, err = backup.New(c.Backup(func() *store.Store { return st })); err != nil {
			t.Fatal(err)
		}
	}
	l := &lab{t: t, log: log, over: make(chan struct{}), began: time.Now()}
	l.got.Store("")
	if l.Server, err = New(Config{Store: st, Backups: nights, Key: masked.NewSecret("test-key"), Sealer: sealed.NewEphemeral(), Version: "test", Logger: logger}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	l.end = func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
		close(l.over)
		l.stop()
		l.watchers.Wait()
		if err := st.Close(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	}
	return l
}

func (l *lab) request(who, method, path string, body any) *http.Request {
	l.t.Helper()
	var sent io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			l.t.Fatal(err)
		}
		sent = bytes.NewReader(b)
	}
	r := httptest.NewRequestWithContext(l.t.Context(), method, path, sent)
	r.Header.Set("Authorization", "Bearer test-key")
	r.Header.Set(wire.HeaderMachine, "one")
	r.Header.Set(wire.HeaderSession, "claude:"+who)
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if method == "POST" && (path == "/api/items" || strings.HasSuffix(path, "/take") || strings.HasSuffix(path, "/leave") || strings.HasSuffix(path, "/give") || strings.HasSuffix(path, "/done")) {
		r.Header.Set("Idempotency-Key", `"`+rand.Text()+`"`)
		r.Header.Set("Wire-Version", wire.Version)
	}
	return r
}

// port answers as those of the server do, without its gate.
func port(s *Server) http.Handler {
	site := s.Site()
	return httpserver.Chain(site.Handler, append(site.Outer, httpserver.Logging(append(site.Log, httpserver.WithLogger(s.log))...), httpserver.Recoverer())...)
}

// stop lets the calls go that are held open, as the end of the program does.
func (s *Server) stop() {
	s.Stop()
	s.Site().Drain(context.Background())
}

func (l *lab) Handler() http.Handler { return port(l.Server) }

// say makes a call for the agent whose session has its name.
func say[T any](l *lab, who, method, path string, body any) T {
	l.t.Helper()
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request(who, method, path, body))
	var v T
	select {
	case <-l.over: // a watcher waits until the server stops, and hears that
		return v
	default:
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code >= 300 {
		l.t.Fatalf("%s %s of %s: %d %v\n%s", method, path, who, w.Code, err, w.Body)
	}
	return v
}

func (l *lab) session(who string) store.Session {
	l.t.Helper()
	on, err := l.machine(l.t.Context(), "one")
	if err != nil {
		l.t.Fatal(err)
	}
	return store.Session{Machine: on, Tool: "claude", ID: who}
}

func (l *lab) register(names ...string) {
	l.t.Helper()
	for _, name := range names {
		say[wire.Me](l, name, "POST", "/api/register", wire.Register{Name: wire.Name(name), Description: "works"})
	}
}

// send sends something from ann to eve.
func (l *lab) send() wire.Posted {
	l.t.Helper()
	return say[wire.Posted](l, "ann", "POST", "/api/items", wire.NewItem{To: wire.Names{"eve"}, Title: "for you"})
}

func (l *lab) report(who string, e wire.Event) {
	l.t.Helper()
	say[wire.Reported](l, who, "POST", "/api/lifecycle/report", wire.Report{Event: e})
}

// stands is what an agent hears of itself.
func (l *lab) stands(name string) wire.Status {
	l.t.Helper()
	return *say[wire.Me](l, name, "GET", "/api/me", nil).Status
}

// idle reports whether nothing can wake an agent, as others see it.
func (l *lab) idle(name string) bool {
	l.t.Helper()
	p := say[agentsPage](l, "ann", "GET", "/api/agents?name="+name, nil)
	if len(p.Items) != 1 {
		l.t.Fatalf("%d agents are called %s", len(p.Items), name)
	}
	return p.Items[0].IdleSince != nil
}
