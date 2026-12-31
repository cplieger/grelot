//go:build linux

// Package server is grelot's API: the table of its calls, who may make them, and the
// waits of the watchers that are held open.
package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/grelot/docs"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// Config is what a server is built from.
type Config struct {
	// Store is nil when it does not open and only a person can help, see [store.Lost]. The server then answers every call with
	// store_not_open, and says in its health what helps.
	Store *store.Store
	// Backups are made each night while Run runs, none when nil.
	Backups *backup.Backups
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// Logger is slog.Default() when nil. It never gets a title, a text or a key.
	Logger *slog.Logger
	Key    masked.Secret
	// Level is that of Logger, which the settings change.
	Level *slog.LevelVar
	// Sealer makes the marks by which a repeat of a save is known, also after a restart.
	Sealer *sealed.Sealer
	// Version is the app's.
	Version string
}

// Server answers the calls. Build it with New, and have Run running while it serves.
type Server struct {
	store    *store.Store
	now      func() time.Time
	log      *slog.Logger
	sessions *sessions
	posts    posts
	numbers  *numbers
	api      *httpwire.API
	stopped  atomic.Bool
	endNews  func()
	guard    *guard
	key      httpserver.StaticTokenVerifier
	machines sync.Map // the number of each machine by its name
	clock    *health.Status
	version  string

	set        atomic.Pointer[store.Set] // the settings as they are now
	logLevel   *slog.LevelVar
	person     func(*http.Request) bool // says of a call that the user makes it, once people can sign in
	backups    *backup.Backups
	conditions map[string]condition // what is wrong, by its code
	words      atomic.Bool          // what was taken back can still be in the file, for its last night has failed
	faulty     bool                 // the last pass could not do all that was due
}

// New builds the server of an open store.
func New(c Config) (*Server, error) {
	s := &Server{store: c.Store, backups: c.Backups, now: c.Now, log: c.Logger, logLevel: c.Level, version: c.Version, key: httpserver.NewStaticTokenVerifier(c.Key)}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	s.sessions, s.numbers, s.clock = newSessions(s.now), newNumbers(s, c.Version), health.NewStatus(health.WithLogger(s.log))
	table, err := tableOf(s)
	if err != nil {
		return nil, err
	}
	// A session makes some calls at once when it starts, and many can start at once.
	rate, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1000, Interval: 5 * time.Millisecond})
	if err != nil {
		return nil, err
	}
	s.guard = &guard{s: s, rows: map[string]row{}}
	var bindings []httpwire.Binding
	for _, r := range rows() {
		s.guard.rows[r.Name] = r
		bindings = append(bindings, r.bind(s))
	}
	s.api, err = httpwire.New(table, bindings,
		httpwire.WithSchema(docs.OpenAPI), httpwire.WithReference(docs.Reference), httpwire.WithAppVersion(c.Version), httpwire.WithLogger(s.log), httpwire.WithSealer(c.Sealer),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: keptAnswers{storewire.Answers(func(string) (*sqlitestore.DB, error) { return s.store.DB(), nil }), s.numbers}}),
		httpwire.WithGuard(s.guard), httpwire.WithKeyRate(keyRate{rate, s}), httpwire.WithHold(s.holdOne(newOpen())),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string {
			me, ok := p.Ext().(*caller)
			if !ok {
				return ""
			}
			return "agent:" + strconv.FormatInt(me.as.ID, 10)
		}),
	)
	if err != nil {
		return nil, err
	}
	s.endNews = func() {}
	if s.store != nil {
		if err := s.takeOver(context.Background()); err != nil {
			return nil, err
		}
		s.endNews = s.store.OnNews(s.sessions.news)
	}
	return s, nil
}

// Site is what the two product ports answer with, with one line in the log for each call but those of a watcher.
func (s *Server) Site() *httpserver.Site {
	wait := prefix + pathWait
	return &httpserver.Site{
		Handler: s.patient(ownKeys(s.api)), CredentialNames: s.api.Table().CredentialNames, Errors: s.api.Responder(),
		Outer: []httpserver.Middleware{s.built},
		Drain: func(ctx context.Context) {
			if err := s.api.Shutdown(ctx); err != nil {
				s.log.WarnContext(ctx, "calls.end.failed", "error_type", errorType(err))
			}
		},
		Log: []httpserver.LogOption{
			httpserver.WithRecordRouteMetric(s.numbers.called), httpserver.WithPathFunc(loggedPath),
			httpserver.WithLogLevel(func(r *http.Request, status int) slog.Level {
				if r.URL.Path == wait && status < http.StatusBadRequest {
					return slog.LevelDebug
				}
				return slog.LevelInfo
			}),
		},
	}
}

// loggedPath is a call as the log has it: its route with the number of the item, and no text that a caller has put into the address.
func loggedPath(r *http.Request) string {
	at := strings.Index(r.Pattern, "/")
	if at < 0 {
		return "(unmatched)"
	}
	route, sent := strings.Split(r.Pattern[at:], "/"), strings.Split(r.URL.Path, "/")
	for i, part := range route {
		if strings.HasPrefix(part, "{") && i < len(sent) && strings.Trim(sent[i], "0123456789") == "" {
			route[i] = sent[i]
		}
	}
	return strings.Join(route, "/")
}

// built names the build of the server in each answer. One with the same API can still do something that the one before did not.
func (s *Server) built(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderBuild, s.version)
		if set := s.set.Load(); set != nil {
			w.Header().Set(wire.HeaderPaths, set.Root)
		}
		next.ServeHTTP(w, r)
	})
}

// ownKeys makes the key of a repeat one of its session, so that another one with the same key
// has made nothing yet. httpwire would refuse it: to it a machine is one caller.
func ownKeys(next http.Handler) http.Handler {
	const name = "Idempotency-Key"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if keys := r.Header.Values(name); len(keys) == 1 && keyShape.MatchString(keys[0]) {
			h := sha256.New()
			for _, part := range []string{r.Header.Get(wire.HeaderMachine), r.Header.Get(wire.HeaderSession), r.Header.Get(wire.HeaderAs), keys[0]} {
				fmt.Fprintf(h, "%d:%s", len(part), part)
			}
			// not in a copy of the request: the log reads from this one which call it was
			r.Header = r.Header.Clone()
			r.Header.Set(name, `"`+base64.RawURLEncoding.EncodeToString(h.Sum(nil))+`"`)
		}
		next.ServeHTTP(w, r)
	})
}

// keyShape is a key as httpwire takes one. It says itself what is wrong with any other.
var keyShape = regexp.MustCompile(`^"[A-Za-z0-9_-]{22,255}"$`)

// Stop says that the server takes no new calls soon. The ones that are held open end with [httpserver.Site.Drain].
func (s *Server) Stop() {
	s.stopped.Store(true)
	s.endNews()
}

// machine is the number of a machine by its name.
func (s *Server) machine(ctx context.Context, name string) (int64, error) {
	if id, ok := s.machines.Load(name); ok {
		return id.(int64), nil //nolint:errcheck,forcetypeassert // only numbers are stored
	}
	id, err := s.store.Machine(ctx, name)
	if err == nil {
		s.machines.Store(name, id)
	}
	return id, err
}

// status is what every answer to an agent begins with. It is nil when it cannot be
// read: what the call has done is done all the same.
func (s *Server) status(ctx context.Context, me *caller) *wire.Status {
	if me.as.ID == 0 {
		return nil
	}
	st, err := s.store.Standing(ctx, me.as.ID, !me.unasked && !me.passive && me.helper == "")
	if err != nil {
		if _, ended := errors.AsType[*store.Error](err); !ended && ctx.Err() == nil {
			s.log.ErrorContext(ctx, "status.read.failed", "error_type", errorType(err))
		}
		return nil
	}
	return me.stands(st)
}

func (c *caller) stands(st store.Standing) *wire.Status {
	out := &wire.Status{Name: st.Name, Agent: wire.Number(c.as.ID), IdleSince: moment(st.Idle), New: wire.Count(st.New.Waking + st.New.Quiet), Waking: wire.Count(st.New.Waking), Questions: wire.Count(st.Questions)}
	if c.helper != "" {
		out.Name += "/" + c.helper
	}
	if st.Old {
		out.Asks = []wire.Ask{wire.AskDescription}
	}
	if st.Work > 0 {
		out.Asks = append(out.Asks, wire.AskWork)
	}
	return out
}

// open counts the calls that are held open.
type open struct {
	by  map[string]int // the credential
	all int
	mu  sync.Mutex
}

const (
	openMost    = 2000
	openMostFor = 500 // one machine
)

func newOpen() *open { return &open{by: map[string]int{}} }

// holdOne is [open.hold], and says in the log when that refuses.
func (s *Server) holdOne(o *open) func(*http.Request) (func(), *httpwire.Error) {
	return func(r *http.Request) (func(), *httpwire.Error) {
		release, refusal := o.hold(r)
		if refusal != nil {
			s.refused(r.Context(), r.URL.Path, callerOf(r.Context()), refusal)
		}
		return release, refusal
	}
}

// hold counts one that waits. An inbox that is only read does not.
func (o *open) hold(r *http.Request) (release func(), refusal *httpwire.Error) {
	if r.Method == http.MethodGet && !r.URL.Query().Has("wait_ms") {
		return func() {}, nil
	}
	who := httpwire.PrincipalOf(r.Context()).Credential()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.all >= openMost || o.by[who] >= openMostFor {
		return nil, &httpwire.Error{Code: httpwire.CodeHeldLimit}
	}
	o.all++
	o.by[who]++
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.all--
		o.by[who]--
		if o.by[who] == 0 {
			delete(o.by, who)
		}
	}, nil
}
