//go:build linux

// Package server is grelot's API: the table of its calls, who may make them, and the
// waits of the watchers that are held open.
package server

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/filesafe"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/measure/v3"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/needsapi"
	"github.com/cplieger/go/webhook"
	"github.com/cplieger/grelot/docs"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// Config is what a server is built from.
type Config struct {
	// Store is nil when it does not open and only a person can help, see [store.Lost]. The server then answers every call with
	// store_not_open, and says in its health what helps.
	Store *store.Store
	// Backups are made each night while Run runs, of what Data says.
	Backups *backup.Backups
	Data    backup.Config
	// Restart ends the server so that its start runs again, for a backup that somebody wants back.
	Restart func()
	// Now is the clock, time.Now when nil.
	Now func() time.Time
	// Logger is slog.Default() when nil. It never gets a title, a text or a key.
	Logger *slog.Logger
	// People says who may call, nobody when nil: their file cannot be read then.
	People *people.People
	// Level is that of Logger, which the settings change.
	Level *slog.LevelVar
	// Errors counts the lines that it writes at ERROR, nil when nobody does.
	Errors *measure.LabeledCounter
	// Sealer makes the marks by which a repeat of a save is known, also after a restart.
	Sealer *sealed.Sealer
	// Key says what is wrong with the key file now, nil when nothing is.
	Key func() *health.Condition
	// KeyFile is where that has to be.
	KeyFile string
	// Secrets seals what a person types for a connection, nil while the server has no key of its own.
	Secrets *sealed.Sealer
	// Webhooks is the folder with the files of whoever runs the server that say how to reach a tool.
	Webhooks string
	// Proxy names the proxy for a call to a tool, nil for none.
	Proxy func(*http.Request) (*url.URL, error)
	// Version is the app's.
	Version string
}

// Server answers the calls. Build it with New, and have Run running while it serves.
type Server struct {
	store     *store.Store
	now       func() time.Time
	log       *slog.Logger
	sessions  *sessions
	posts     posts
	numbers   *numbers
	api       *httpwire.API
	stopped   atomic.Bool
	endNews   func()
	people    *people.People
	machines  sync.Map // each [machine] by the number of its key
	clock     *health.Status
	secrets   *sealed.Sealer
	templates templates
	tools     tools
	sender    *webhook.Sender
	reach     webhook.Reach // how far a connection may go
	blinked   bool          // the store has not taken what the last round saved
	version   string
	key       func() *health.Condition
	shut      atomic.Pointer[time.Time]                  // when nobody could sign in, by the last look
	private   map[string]string                          // the folders that the server alone should read, by the id of their condition
	readers   atomic.Pointer[map[string]*filesafe.Reach] // who else can, by the last look

	set      atomic.Pointer[store.Set] // the settings as they are now
	logLevel *slog.LevelVar
	backups  *backup.Backups
	files    func() *sqlitestore.Set // as they are open now
	calls    *backupapi.Calls
	ofSignIn []string                                            // the sections of the settings that lie beside the accounts
	nightly  func(context.Context, func() (int, *time.Location)) // makes the backups
	needs    *needsapi.Needs[NeedCode]
	beat     time.Duration // from one round of the clock to the next
	found    found
	known    health.LastKnown
	told     *health.ConditionLog      // what the log says is wrong
	words    atomic.Bool               // what was taken back can still be in the file, for its last night has failed
	whole    atomic.Pointer[time.Time] // when the last round without a fault was over, or the server was made
	unread   atomic.Bool               // nobody can tell whether somebody has an account
}

// New builds the server of an open store.
func New(c Config) (*Server, error) {
	s := &Server{store: c.Store, backups: c.Backups, files: c.Data.Open, now: c.Now, log: c.Logger, logLevel: c.Level, version: c.Version, people: c.People, key: c.Key}
	s.private = map[string]string{"data_dir:store": c.Data.Store.Dir, "data_dir:keys": filepath.Dir(c.KeyFile)}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.key == nil {
		s.key = func() *health.Condition { return nil }
	}
	s.secrets, s.templates.dir, s.sender = c.Secrets, c.Webhooks, webhook.NewSender(webhook.Config{UserAgent: app, Proxy: c.Proxy})
	s.tools.changed, s.tools.all = make(chan struct{}, 1), map[int64]*tool{}
	s.reach.Home = true // only whoever sets the server up says where
	s.templates.load(context.Background())
	s.comesIn()
	s.LookAtFolders()
	s.nightly, s.beat = c.Backups.Nights, beat
	var err error
	if s.told, err = health.NewConditionLog(codes, health.ConditionLogOptions{Logger: s.log, Detail: detail}); err != nil {
		return nil, err
	}
	s.sessions, s.numbers, s.clock = newSessions(s.now), newNumbers(s, c.Version, s.look, cmp.Or(c.Errors, measure.NewErrorsLogged())), health.NewStatus(health.WithLogger(s.log))
	s.whole.Store(new(s.now()))
	s.endNews = func() {}
	if s.people == nil {
		err = s.begin()
		return s, err
	}
	// A session makes some calls at once when it starts, and many can start at once.
	rate, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1000, Interval: 5 * time.Millisecond})
	if err != nil {
		return nil, err
	}
	limit := keyRate{rate, s}
	table, guard, err := tableOf(s, &c, limit)
	if err != nil {
		return nil, err
	}
	var bindings []httpwire.Binding
	for _, r := range rows() {
		bindings = append(bindings, r.bind(s))
	}
	bindings = append(bindings, statusBindings(s)...)
	s.api, err = httpwire.New(table, bindings,
		httpwire.WithSchema(docs.OpenAPI), httpwire.WithReference(docs.Reference), httpwire.WithAppVersion(c.Version), httpwire.WithLogger(s.log), httpwire.WithSealer(c.Sealer),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: keptAnswers{storewire.Answers(func(string) (*sqlitestore.DB, error) { return s.store.DB(), nil }), s}}),
		httpwire.WithGuard(guard), httpwire.WithKeyRate(limit),
		httpwire.WithCursorOwner(func(p httpwire.Principal) string { return cmp.Or(p.Hint(), p.Credential()) }),
	)
	if err != nil {
		return nil, err
	}
	s.people.AsksAlsoAtHome(func(ctx context.Context) bool { return s.calls.Found(ctx) || s.store != nil && s.store.HadPeople(ctx) })
	err = s.begin()
	return s, err
}

// begin has the server go by its settings, and hear of what is new.
func (s *Server) begin() error {
	if s.store == nil {
		return nil
	}
	s.endNews = s.store.OnNews(s.sessions.news)
	return s.takeOver(context.Background())
}

// Site is what the two product ports answer with, with one line in the log for each call but those of a watcher.
func (s *Server) Site() *httpserver.Site {
	if s.api == nil {
		return s.closed()
	}
	wait := prefix + pathWait
	return &httpserver.Site{
		Handler: s.patient(visiting(ownKeys(s.api))), CredentialNames: s.api.Table().CredentialNames, Errors: s.api.Responder(),
		Outer: []httpserver.Middleware{s.built},
		Drain: func(ctx context.Context) {
			if err := s.api.Shutdown(ctx); err != nil {
				s.log.WarnContext(ctx, "calls.end.failed", "error_type", errorType(err))
			}
		},
		Log: []httpserver.LogOption{
			httpserver.WithRecordRouteMetric(s.numbers.called), httpserver.WithPathFunc(loggedPath), httpserver.WithClientIPFunc(s.people.Visitor),
			httpserver.WithLogLevel(func(r *http.Request, status int) slog.Level {
				if r.URL.Path == wait && status < http.StatusBadRequest {
					return slog.LevelDebug
				}
				return slog.LevelInfo
			}),
		},
	}
}

// closed says of every call that nobody can be asked whether it is allowed.
func (s *Server) closed() *httpserver.Site {
	return &httpserver.Site{
		CredentialNames: func() httpserver.CredentialNames { return httpserver.CredentialNames{} },
		Outer:           []httpserver.Middleware{s.built},
		Log:             []httpserver.LogOption{httpserver.WithClientIP()},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "60")
			httpserver.WriteError(w, r, http.StatusServiceUnavailable, codeNotOpen, specs[codeNotOpen].Remediation)
		}),
	}
}

// loggedPath is a call as the log has it: its route with the number of the item, and no other text of a caller. An address of no route
// is there as it was sent, so that whoever reads the log for robots finds what they try. The library cuts and escapes it.
func loggedPath(r *http.Request) string {
	at := strings.Index(r.Pattern, "/")
	if at < 0 {
		return r.URL.Path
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

// ownKeys makes the key of a repeat one of its session, so that another one with the same key has made nothing yet. That of
// another machine is no repeat for httpwire, which refuses it.
func ownKeys(next http.Handler) http.Handler {
	const name = "Idempotency-Key"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if keys := r.Header.Values(name); len(keys) == 1 && keyShape.MatchString(keys[0]) {
			h := sha256.New()
			for _, part := range []string{r.Header.Get(wire.HeaderSession), r.Header.Get(wire.HeaderAs), keys[0]} {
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

// Emptied lets everybody who waits know that the store was emptied: nobody has a name any more.
func (s *Server) Emptied() {
	s.sessions.lookAll()
	s.tools.look()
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
			s.log.WarnContext(ctx, "status.read.failed", "error_type", errorType(err))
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
