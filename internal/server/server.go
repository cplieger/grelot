package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Principal is the credential a request was admitted with: a machine key
// or a person's session, named by its ID, never by a secret.
type Principal struct {
	ID  string
	Key bool
}

// Credential is p as httpwire's WithCredential takes it, qualified by its
// kind, so a key and a session whose IDs are equal never share a replay
// slot or a per-credential budget (PLAN section 8 answer 13).
func (p Principal) Credential() string {
	if p.Key {
		return "key:" + p.ID
	}
	return "session:" + p.ID
}

// Acting is the identity headers a request names, read raw in the guard
// step: wiregen v3 writes no row's Headers yet, so no row declares them.
type Acting struct {
	Session string
	As      string
	Self    bool
}

// Stores is every store the handlers read and write.
type Stores struct {
	Identities   Identities
	Messages     Messages
	Reservations Reservations
	Tasks        Tasks
	Agents       Agents
	Wakes        Wakes
	Hooks        Hooks
	Stats        Stats
}

// Config is what a Server is built from.
type Config struct {
	Stores Stores
	// Principal answers the credential the guard admitted for a request's
	// context; false for none.
	Principal func(context.Context) (Principal, bool)
	// Events serves GET /api/v1/events from the change feed; nil answers
	// store_unavailable.
	Events http.Handler
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Version is the server's build version, which GET /api/v1/version answers.
	Version string
}

// Server holds the stores behind grelot's API.
type Server struct {
	stores    Stores
	principal func(context.Context) (Principal, bool)
	events    http.Handler
	now       func() time.Time
	marks     *wakeMarks
	version   string
}

// New answers a Server over c.
func New(c *Config) *Server {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return &Server{stores: c.Stores, principal: c.Principal, events: c.Events, now: now, version: c.Version, marks: newWakeMarks()}
}

type callerKey struct{}

// caller is who a call acts as: the identity the guard step resolved, or
// on a row in unresolved only the identity headers it names.
type caller struct {
	Acting
	ID wire.IdentityID
}

// unresolved are the rows a credential calls before any identity acts for
// it: register and revive make the identity its session acts as, and me
// answers that none does.
var unresolved = map[string]bool{"identities.register": true, "identities.revive": true, "me.get": true}

// msgNoIdentity answers a row that needs an identity when none acts for the
// call.
const msgNoIdentity = "no identity acts for this credential and session: run grelot register"

// shared reports whether ep is a read whose answer is the same for every
// caller, which a key whose pair matches no identity still reads; such a
// call's caller has no ID.
func shared(ep *httpwire.Endpoint) bool {
	return ep.Method == http.MethodGet && !ep.Personal
}

// callerOf answers the caller the guard step resolved for ctx.
func callerOf(ctx context.Context) caller {
	c, _ := ctx.Value(callerKey{}).(caller)
	return c
}

// Options are the httpwire options that tie the API to s: the guard,
// wrapped so every admitted call resolves its identity before decoding,
// the credential and the cursor owner.
func (s *Server) Options(g httpwire.Guard, catalog *httpwire.Catalog) []httpwire.Option {
	return []httpwire.Option{
		httpwire.WithGuard(resolving{Guard: g, s: s, catalog: catalog}),
		httpwire.WithCredential(s.Credential),
		httpwire.WithCursorOwner(func(r *http.Request) string {
			c := callerOf(r.Context())
			if c.ID != 0 {
				return "identity:" + strconv.FormatUint(uint64(c.ID), 10)
			}
			// A shared read by an unregistered key pages under its
			// credential; httpwire needs an owner for every admitted call.
			if p, ok := s.principal(r.Context()); ok {
				return "credential:" + p.Credential()
			}
			return ""
		}),
	}
}

// Credential answers the replay and held-request credential r was
// admitted with, "" for none.
func (s *Server) Credential(r *http.Request) string {
	p, ok := s.principal(r.Context())
	if !ok {
		return ""
	}
	return p.Credential()
}

// KeyID answers the machine key r was admitted with, the key httpwire's
// WithKeyRate spends a token of; false for a session or none.
func (s *Server) KeyID(r *http.Request) (string, bool) {
	p, ok := s.principal(r.Context())
	return p.ID, ok && p.Key
}

// resolving is a guard that, once its inner guard admits a call, resolves
// the identity the call acts as and keeps it in the request's context.
type resolving struct {
	httpwire.Guard
	s       *Server
	catalog *httpwire.Catalog
}

// Wrap guards ep with the inner guard, then resolves the caller.
func (g resolving) Wrap(ep *httpwire.Endpoint, next http.Handler) http.Handler {
	if ep.Access.Class == httpwire.Public {
		return g.Guard.Wrap(ep, next)
	}
	return g.Guard.Wrap(ep, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := g.s.principal(r.Context())
		if !ok {
			g.catalog.WriteError(w, r, &httpwire.Error{Code: codeInternal, Message: "admitted with no principal"})
			return
		}
		a := Acting{Session: r.Header.Get(wire.HeaderSession), As: r.Header.Get(wire.HeaderAs), Self: r.Header.Get(wire.HeaderSelf) == wire.SelfOn}
		if unresolved[ep.Name] {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{Acting: a})))
			return
		}
		id, err := g.s.stores.Identities.Act(r.Context(), p, a)
		if errors.Is(err, store.ErrNotFound) && shared(ep) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{Session: a.Session})))
			return
		}
		if err != nil {
			code, msg := codeInternal, "the identity could not be resolved"
			if errors.Is(err, store.ErrNotFound) {
				code, msg = codeNotFound, msgNoIdentity
			}
			g.catalog.WriteError(w, r, &httpwire.Error{Code: code, Message: msg})
			return
		}
		ctx := context.WithValue(r.Context(), callerKey{}, caller{ID: id})
		next.ServeHTTP(w, r.WithContext(ctx))
	}))
}
