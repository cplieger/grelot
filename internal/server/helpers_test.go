//go:build linux

package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// The day begins by the clock of the machine where nobody has set another, and that is this one in the tests.
func init() { time.Local = time.UTC }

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
	on       *data
	t        *testing.T
	log      *output
	end      func()
	over     chan struct{} // closed when it ends
	began    time.Time     // when the watcher of eve started
	got      atomic.Value  // the last wake it got
	account  string        // that of the person, as a page names it
	watchers sync.WaitGroup
}

// newLab builds a server with its clockwork. end stops both, as a bubble has to.
func newLab(t *testing.T) *lab { t.Helper(); return newLabIn(t, t.TempDir(), false) }

// data is what a server works on: its files with the store and the people in them. The person has just signed in, and the machines
// one and two have a key.
type data struct {
	t      *testing.T
	c      store.Config
	files  *store.Files
	store  *store.Store
	people *people.People
}

func openData(t *testing.T, c store.Config, key *sealed.Sealer) *data {
	t.Helper()
	settings := people.NewSettings(c.Logger)
	c.Beside = []sqlitestore.File{settings.File()}
	begins(t, c.Dir)
	d := &data{t: t, c: c}
	var accounts *sqlitestore.DB
	var err error
	if d.files, err = store.OpenFiles(t.Context(), c); err == nil {
		d.store, err = d.files.Store(t.Context())
	}
	if err == nil {
		accounts, err = d.files.DB(people.FileName)
	}
	if err != nil {
		t.Fatal(err)
	}
	peopletest.Person(t, accounts)
	for _, machine := range []string{"one", "two"} {
		peopletest.Key(t, accounts, machine)
	}
	if d.people, err = people.Open(t.Context(), people.Config{Settings: settings, DB: accounts, Key: key, Logger: c.Logger}); err != nil {
		t.Fatal(err)
	}
	return d
}

// tables are the files of a store with nothing in it. They are made once: to make the tables is most of what a short test does.
var tables = sync.OnceValues(func() (files map[string][]byte, err error) {
	dir, err := os.MkdirTemp("", "grelot")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	settings := people.NewSettings(slog.New(slog.DiscardHandler))
	made, err := store.OpenFiles(context.Background(), store.Config{Dir: dir, Version: "test", Logger: slog.New(slog.DiscardHandler), Beside: []sqlitestore.File{settings.File()}})
	if err != nil {
		return nil, err
	}
	files = map[string][]byte{}
	if err := made.Close(context.Background()); err != nil {
		return nil, err
	}
	for _, name := range []string{store.FileName, store.PeopleName} {
		if files[name], err = os.ReadFile(filepath.Join(dir, "sqlite-live", name+".db")); err != nil {
			return nil, err
		}
	}
	return files, nil
})

// begins puts these files into a folder that is empty.
func begins(t *testing.T, dir string) {
	t.Helper()
	if there, err := os.ReadDir(dir); err != nil || len(there) > 0 {
		return
	}
	files, err := tables()
	live := filepath.Join(dir, "sqlite-live")
	if err == nil {
		err = os.Mkdir(live, 0o700)
	}
	for name, content := range files {
		if err == nil {
			err = os.WriteFile(filepath.Join(live, name+".db"), content, 0o600)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

// config is that of a server on it.
func (d *data) config() Config {
	d.t.Helper()
	of := d.c.Backup(func() *sqlitestore.Set { return d.files.Set })
	backups, err := backup.New(of)
	if err != nil {
		d.t.Fatal(err)
	}
	return Config{Store: d.store, Backups: backups, Data: of, Restart: func() {}, People: d.people, Version: "test", Logger: d.c.Logger}
}

func (d *data) close() {
	d.t.Helper()
	ctx := context.WithoutCancel(d.t.Context())
	if err := errors.Join(d.people.Close(ctx), d.files.Close(ctx)); err != nil {
		d.t.Error(err)
	}
}

// slow is a beat for a test that lets days pass: each round costs time under the race detector, and the store takes a longer gap for a
// server that was off.
const slow = rule.OffAfter - time.Minute

// newLabIn has its data in a folder, and makes backups if it should. It has another beat when one is given.
func newLabIn(t *testing.T, dir string, backups bool, beats ...time.Duration) *lab {
	t.Helper()
	log := &output{}
	logger := slog.New(slog.NewJSONHandler(log, nil))
	d := openData(t, store.Config{Dir: dir, Version: "test", Logger: logger}, sealed.NewEphemeral())
	conf := d.config()
	l := &lab{on: d, t: t, log: log, over: make(chan struct{}), began: time.Now()}
	l.got.Store("")
	conf.Sealer = sealed.NewEphemeral()
	var err error
	if l.Server, err = New(conf); err != nil {
		t.Fatal(err)
	}
	if len(beats) > 0 {
		l.beat = beats[0]
	}
	if !backups {
		l.nightly = func(context.Context, func() (int, *time.Location)) {}
	}
	w := httptest.NewRecorder()
	l.Handler().ServeHTTP(w, l.request(userName, http.MethodGet, "/api/auth/me", nil))
	if l.account = w.Header().Get("Account-Hint"); w.Code != http.StatusOK || l.account == "" {
		t.Fatalf("the person is answered %d %s", w.Code, w.Body)
	}
	log.Reset()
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
		d.close()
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
	if who == userName {
		r.AddCookie(l.cookie())
		if l.account != "" {
			r.Header.Set("Account-Expect", l.account)
		}
	} else {
		from(r, "one")
		r.Header.Set(wire.HeaderSession, "claude:"+who)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if method == "POST" && (path == "/api/items" || strings.HasSuffix(path, "/take") || strings.HasSuffix(path, "/leave") || strings.HasSuffix(path, "/give") || strings.HasSuffix(path, "/done")) {
		r.Header.Set("Idempotency-Key", `"`+rand.Text()+`"`)
		r.Header.Set("Wire-Version", wire.Version)
	}
	return visited(r)
}

// cookie is that of the person, who has signed in a moment ago.
func (l *lab) cookie() *http.Cookie {
	l.t.Helper()
	if l.on == nil || time.Since(l.began) < time.Minute {
		return peopletest.Cookie("now")
	}
	db, err := l.on.files.DB(people.FileName)
	if err != nil {
		l.t.Fatal(err)
	}
	now := time.Now().Truncate(time.Minute)
	return peopletest.SignedIn(l.t, db, now.String(), now)
}

// from has a machine make a call.
func from(r *http.Request, machine string) *http.Request {
	r.Header.Set("Authorization", "Bearer "+peopletest.KeyOf(machine))
	return r
}

// visited is a call as the API gets it, encrypted and behind the look of the port at where it comes from.
func visited(r *http.Request) *http.Request {
	ctx := httpserver.WithTestAuthorityCovering(r.Context(), r.Host, httpserver.CredentialNames{Cookies: []string{peopletest.Cookie("").Name}})
	r = r.WithContext(context.WithValue(ctx, visitKey{}, &visit{said: r.Header}))
	r.TLS = &tls.ConnectionState{}
	return r
}

// port answers as those of the server do, without its gate.
func port(s *Server) http.Handler {
	site := s.Site()
	h := httpserver.Chain(site.Handler, append(site.Outer, httpserver.Logging(append(site.Log, httpserver.WithLogger(s.log))...), httpserver.Recoverer())...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, visited(r)) })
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
	on, err := l.store.Machine(l.t.Context(), strconv.FormatInt(l.numberOf("one"), 10), "one", l.people.Keys)
	if err != nil {
		l.t.Fatal(err)
	}
	return store.Session{Machine: on, Tool: "claude", ID: who}
}

// numberOf is the number of the key of a machine.
func (l *lab) numberOf(machine string) int64 {
	l.t.Helper()
	p, err := l.people.Authenticator().Authenticate(visited(from(httptest.NewRequest(http.MethodGet, "/", nil), machine)))
	if err != nil {
		l.t.Fatal(err)
	}
	return p.KeyID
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
