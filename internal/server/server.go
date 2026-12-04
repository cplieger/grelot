package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/obs"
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
	Doorbell     Doorbell
	Stats        Stats
}

// Config is what a Server is built from.
type Config struct {
	Stores Stores
	// Principal answers the credential the guard admitted for a request's
	// context; false for none.
	Principal func(context.Context) (Principal, bool)
	// Incarnation answers the replay incarnation every keyed product write
	// must carry.
	Incarnation func() wire.Incarnation
	// Events serves GET /v1/events from the change feed; nil answers
	// store_unavailable.
	Events http.Handler
	// Metrics takes the removal counter; required.
	Metrics *obs.Metrics
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Server holds the stores behind grelot's API.
type Server struct {
	stores      Stores
	principal   func(context.Context) (Principal, bool)
	incarnation func() wire.Incarnation
	events      http.Handler
	metrics     *obs.Metrics
	now         func() time.Time
}

// New answers a Server over c.
func New(c *Config) *Server {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return &Server{stores: c.Stores, principal: c.Principal, incarnation: c.Incarnation, events: c.Events, metrics: c.Metrics, now: now}
}

type callerKey struct{}

// caller is who a call acts as: the identity the guard step resolved, or
// on a row in unresolved only the session it names, and the incarnation
// its request carried.
type caller struct {
	Session     string
	Incarnation wire.Incarnation
	ID          wire.IdentityID
}

// unresolved are the rows a credential calls before any identity acts for
// it: register makes the identity its session acts as.
var unresolved = map[string]bool{"identities.register": true}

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
			// An unresolved row lists nothing, but httpwire needs an owner
			// for every admitted call.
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

// incarnationRefusal answers why a call to ep carrying inc is refused
// incarnation_changed, "" when it is not.
func (g resolving) incarnationRefusal(ep *httpwire.Endpoint, inc wire.Incarnation) string {
	if ep.Keyed && inc != g.s.incarnation() {
		return "the server's replay incarnation changed since this write was prepared"
	}
	// A history-bound row's store compares only the history half, in its
	// write's transaction; the guard refuses the header's absence.
	if inc == "" && slices.Contains(ep.Owners, historyOwner) {
		return "this write names an object by id and carries no " + wire.HeaderIncarnation + ": read GET /v1/incarnation"
	}
	return ""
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
		inc := wire.Incarnation(r.Header.Get(wire.HeaderIncarnation))
		if refusal := g.incarnationRefusal(ep, inc); refusal != "" {
			g.catalog.WriteError(w, r, &httpwire.Error{Code: httpserver.ErrorCode(wire.CodeIncarnationChanged), Message: refusal})
			return
		}
		a := Acting{Session: r.Header.Get(headerSession), As: r.Header.Get(headerAs), Self: r.Header.Get(headerSelf) == "true"}
		if unresolved[ep.Name] {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, caller{Session: a.Session})))
			return
		}
		id, err := g.s.stores.Identities.Act(r.Context(), p, a)
		if err != nil {
			code, msg := codeInternal, "the identity could not be resolved"
			if errors.Is(err, store.ErrNotFound) {
				code, msg = codeNotFound, "no identity acts for this credential and session: run grelot register"
			}
			g.catalog.WriteError(w, r, &httpwire.Error{Code: code, Message: msg})
			return
		}
		ctx := context.WithValue(r.Context(), callerKey{}, caller{Incarnation: inc, ID: id})
		next.ServeHTTP(w, r.WithContext(ctx))
	}))
}
