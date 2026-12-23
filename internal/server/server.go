package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Principal is the credential a request was admitted with: a machine key
// or a person's session, named by its ID, never by a secret.
type Principal struct {
	ID  string
	Key bool
}

// Credential is p qualified by its kind, the credential httpwire keys
// sealed handles and the key rate by, so a key and a session whose IDs are
// equal never share one.
func (p Principal) Credential() string {
	if p.Key {
		return "key:" + p.ID
	}
	return "session:" + p.ID
}

// acting is the identity headers a key's request names (actingOf).
type acting struct {
	Session string
	As      string
	Self    bool
}

// The identity headers' paths in a refusal's field errors.
const (
	fieldSession = "grelot_session"
	fieldAs      = "grelot_as"
	fieldSelf    = "grelot_self"
)

// codeIdentityHeader is the guard's refusal of a key's identity headers.
const codeIdentityHeader errcode.Code = "identity_header_invalid"

// msgIdentityHeader is codeIdentityHeader's message; its field errors name
// each header that is wrong.
const msgIdentityHeader = "the identity headers are wrong: the field errors name each one"

// actingOf parses h's identity headers for row once, before any identity
// is looked up or any body is read, or answers the refusal naming each
// one that is wrong. Grelot-Self asks for the session's own identity,
// which a binding row acts as anyway, so it is taken there.
func actingOf(h http.Header, row string) (acting, *httpwire.Error) {
	p := headerParse{h: h, binds: bindingRows[row]}
	a := acting{Session: p.session(), As: p.as(), Self: p.self()}
	if a.As != "" && a.Self {
		p.refuse(fieldAs, errcode.FieldEnum)
	}
	if len(p.bad) > 0 {
		return acting{}, refuse(codeIdentityHeader, msgIdentityHeader, p.bad)
	}
	return a, nil
}

// headerParse is one actingOf parse of h: the field errors so far, and
// whether its row binds the session's own identity.
type headerParse struct {
	h     http.Header
	bad   errcode.FieldErrors
	binds bool
}

func (p *headerParse) refuse(field string, code errcode.Code) {
	p.bad = append(p.bad, errcode.Field{Path: field, Code: code})
}

// The ways a header is sent.
const (
	headerAbsent = iota
	headerOnce
	headerRepeated
)

// one answers name's value and how it was sent; a header sent more than
// once is refused as field's duplicate.
func (p *headerParse) one(name, field string) (value string, sent int) {
	switch vs := p.h.Values(name); len(vs) {
	case 0:
		return "", headerAbsent
	case 1:
		return vs[0], headerOnce
	}
	p.refuse(field, errcode.FieldDuplicate)
	return "", headerRepeated
}

func (p *headerParse) session() string {
	s, sent := p.one(wire.HeaderSession, fieldSession)
	switch {
	case sent == headerOnce && wire.ValidSession(s):
		return s
	case sent == headerOnce:
		p.refuse(fieldSession, errcode.FieldPattern)
	case sent == headerAbsent && p.binds:
		p.refuse(fieldSession, errcode.FieldRequired)
	}
	return ""
}

func (p *headerParse) as() string {
	as, sent := p.one(wire.HeaderAs, fieldAs)
	switch {
	case sent != headerOnce:
	case !rule.ValidHandle(as):
		p.refuse(fieldAs, errcode.FieldPattern)
	case p.binds:
		p.refuse(fieldAs, errcode.FieldEnum)
	default:
		return as
	}
	return ""
}

func (p *headerParse) self() bool {
	self, sent := p.one(wire.HeaderSelf, fieldSelf)
	if sent == headerOnce && self != wire.SelfOn {
		p.refuse(fieldSelf, errcode.FieldEnum)
	}
	return sent == headerOnce && self == wire.SelfOn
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
	// Events serves GET /api/events from the change feed; nil answers
	// store_unavailable.
	Events http.Handler
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Version is the server's build version, which GET /api/version answers.
	Version string
}

// Server holds the stores behind grelot's API.
type Server struct {
	stores  Stores
	events  http.Handler
	now     func() time.Time
	marks   *wakeMarks
	version string
}

// New answers a Server over c.
func New(c *Config) *Server {
	now := c.Now
	if now == nil {
		now = time.Now
	}
	return &Server{stores: c.Stores, events: c.Events, now: now, version: c.Version, marks: newWakeMarks()}
}

// Decision is an Admitter's answer for one request: a refusal, or Who
// admitted by Scheme, a table scheme the row's Access names.
type Decision struct {
	// Ctx is the context the row runs under, nil for the request's; a
	// held row's should end when its credential does.
	Ctx     context.Context
	Refusal *httpwire.Error
	// Challenge is the refusal's WWW-Authenticate value, which a 401 needs.
	Challenge string
	Scheme    string
	// Hint is a session's 128-bit base64url account hint.
	Hint string
	Who  Principal
}

// Admitter decides who a request is for the guard API builds around it,
// which admits a Public row's request as anonymous without asking it.
type Admitter interface {
	// Admit decides r on a row with Access a; holds is true on a Held or
	// Stream row.
	Admit(r *http.Request, a httpwire.Access, holds bool) Decision
	// Codes are the refusal codes Admit may answer for a, each PreLookup
	// in the catalog.
	Codes(a httpwire.Access) []errcode.Code
}

// caller is who a call acts as: the identity the guard resolved, or on a
// row in unresolved only the identity headers it names.
type caller struct {
	acting
	ID ids.Identity
}

// resolved is every admitted principal's Ext: its credential, the caller
// the guard resolved for it, and the error its row answers when none could
// be, since a guard refuses only with codes that run nothing.
type resolved struct {
	err    error
	who    Principal
	act    store.ActQuery
	caller caller
	bound  store.Bound
}

// The rows that bind the session's own identity to the session.
const (
	rowRegister = "identities.register"
	rowRevive   = "identities.revive"
)

// bindingRows are the rows that bind the session's own identity to the
// session: by_session indexes no empty session, so the guard refuses one
// that names none before it writes an identity no later call could act
// as; and a delegate ends with its lease and is never revived, so they
// take no Grelot-As.
var bindingRows = map[string]bool{rowRegister: true, rowRevive: true}

// unresolved reports whether a credential may call row with no identity
// acting for it: register and revive bind one, and /api/me must answer a
// key's agent session that binds no live identity.
func unresolved(row string) bool { return bindingRows[row] || row == "me.get" }

// keyRow reports whether a row with Access a takes a key, whose identity
// headers the guard parses.
func keyRow(a httpwire.Access) bool { return slices.Contains(a.Schemes, schemeKey) }

// msgNoIdentity answers a row that needs an identity when none acts for the
// call.
const msgNoIdentity = "no identity acts for this credential and session: run grelot register"

// shared reports whether ep is a read whose answer is the same for every
// caller, which a key whose pair matches no identity still reads; such a
// call's caller has no ID.
func shared(ep *httpwire.Endpoint) bool {
	return ep.Method == http.MethodGet && !ep.Personal
}

func resolvedOf(p httpwire.Principal) resolved {
	r, _ := p.Ext().(resolved)
	return r
}

// callerOf answers the caller the guard resolved for ctx.
func callerOf(ctx context.Context) caller { return resolvedOf(httpwire.PrincipalOf(ctx)).caller }

// principalOf answers the credential ctx's request was admitted with.
func principalOf(ctx context.Context) Principal { return resolvedOf(httpwire.PrincipalOf(ctx)).who }

// bind binds a JSON row's handler behind its caller's resolution: a call
// whose identity could not be resolved answers that error and runs nothing.
// A key's call acting as an identity runs with its admitted binding
// attached to ctx (store.WithActing).
func bind[P, Q, B, H, R any](name string, h httpwire.Handler[P, Q, B, H, R]) httpwire.Binding {
	return httpwire.Bind(name, func(ctx context.Context, c httpwire.Call[P, Q, B, H]) (R, error) {
		res := resolvedOf(httpwire.PrincipalOf(ctx))
		if res.err != nil {
			var zero R
			return zero, res.err
		}
		if res.caller.ID != 0 && res.act.Key {
			ctx = store.WithActing(ctx, &store.Acting{Query: res.act, Bound: res.bound})
		}
		return h(ctx, c)
	})
}

// Options are the httpwire options that tie t's API to s: the guard built
// around g, which resolves every admitted call's identity, and the cursor
// owner.
func (s *Server) Options(g Admitter, t *httpwire.Table) []httpwire.Option {
	reads := map[string]bool{}
	for i := range t.Endpoints {
		reads[t.Endpoints[i].Name] = shared(&t.Endpoints[i])
	}
	return []httpwire.Option{
		httpwire.WithGuard(resolving{inner: g, s: s, shared: reads}),
		httpwire.WithCursorOwner(cursorOwner),
	}
}

// cursorOwner binds a list cursor to the identity that read it, or, for a
// shared read by a key acting for no identity, to its credential.
func cursorOwner(p httpwire.Principal) string {
	if id := resolvedOf(p).caller.ID; id != 0 {
		return "identity:" + strconv.FormatInt(int64(id), 10)
	}
	return "credential:" + p.Credential()
}

// resolving is the guard that admits each call through inner, then
// resolves the identity it acts as into its principal's Ext.
type resolving struct {
	inner  Admitter
	s      *Server
	shared map[string]bool
}

// Codes are inner's and, on a row a key calls, the identity headers'
// refusal (GuardCodes).
func (g resolving) Codes(a httpwire.Access) []errcode.Code {
	switch {
	case a.Class == httpwire.Public:
		return nil
	case keyRow(a):
		return append(slices.Clip(g.inner.Codes(a)), codeIdentityHeader)
	}
	return g.inner.Codes(a)
}

func (g resolving) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	d := g.inner.Admit(r, a, holds)
	if d.Refusal != nil {
		return httpwire.Refuse(d.principal(&resolved{who: d.Who}), d.Refusal, d.Challenge)
	}
	ctx := d.Ctx
	if ctx == nil {
		ctx = r.Context()
	}
	// The identity headers are a key's: a person's session acts as @user
	// whatever they name.
	var act acting
	if d.Who.Key {
		var refusal *httpwire.Error
		if act, refusal = actingOf(r.Header, row); refusal != nil {
			return httpwire.Refuse(d.principal(&resolved{who: d.Who}), refusal, "")
		}
	}
	res := g.resolve(ctx, row, d.Who, act)
	return httpwire.Admitted(ctx, d.principal(&res), d.Scheme)
}

// resolve answers who's caller on row under the headers a.
func (g resolving) resolve(ctx context.Context, row string, who Principal, a acting) resolved {
	res := resolved{who: who}
	if unresolved(row) {
		res.caller = caller{acting: a}
		return res
	}
	res.act = actQuery(who, a)
	b, err := g.s.stores.Identities.Act(ctx, res.act)
	switch {
	case err == nil:
		res.caller, res.bound = caller{ID: b.ID}, b
	case errors.Is(err, store.ErrNotFound) && g.shared[row]:
		res.caller = caller{Session: a.Session}
	case errors.Is(err, store.ErrNotFound):
		res.err = &httpwire.Error{Code: codeNotFound, Message: msgNoIdentity}
	default:
		res.err = err
	}
	return res
}

// actQuery is the store's question for a call admitted as p under a.
func actQuery(p Principal, a acting) store.ActQuery {
	q := store.ActQuery{Key: p.Key, Session: a.Session, As: a.As, Self: a.Self}
	if p.Key {
		q.KeyID = p.ID
	}
	return q
}

// principal answers d.Who as httpwire's principal carrying ext, the zero
// Principal, which no row admits, when d names none.
func (d *Decision) principal(ext *resolved) httpwire.Principal {
	switch {
	case d.Who.ID == "":
		return httpwire.Principal{}
	case d.Who.Key:
		return httpwire.KeyPrincipal(d.Who.Credential(), *ext)
	}
	return httpwire.SessionPrincipal(d.Who.Credential(), d.Hint, *ext)
}
