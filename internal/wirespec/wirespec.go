// Package wirespec is the build-time half of the wire contract: each
// wire.Routes row's types, summary and refusals, and the wiregen registry
// cmd/wire-codegen writes the typed client, docs/openapi.json and
// deadset-edges.json from. Only cmd/wire-codegen and tests import it,
// because wiregen loads golang.org/x/tools/go/packages, which must stay out
// of the binary (TestBinaryImportsNoCodegen).
package wirespec

import (
	"fmt"
	"go/token"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesshttp"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/access/webauthn"
	"github.com/cplieger/go/wiregen/v2"
	"github.com/cplieger/grelot/internal/wire"
	"github.com/cplieger/grelot/internal/wiregate"
)

// Spec documents one row. A nil type is none: no path parameters, no
// query, no body.
type Spec struct {
	Params   reflect.Type
	Query    reflect.Type
	Request  reflect.Type
	Response reflect.Type
	Summary  string
	// Successes are the row's success statuses besides its Status.
	Successes []wiregen.Success
	// Errors are the row's own refusals; Registry adds the gate's, the
	// common ones, a keyed row's and a body's (bodyCodes) and a list
	// row's cursor refusals.
	Errors []wire.ErrorCode
	// Headers are the row's request headers beside Idempotency-Key and the
	// identity headers an agent row takes from its Access.
	Headers []wiregen.Header
	// AnySession is an agent row serving a request with no Grelot-Session
	// as a session with no identity.
	AnySession bool
}

// Lookup is the spec of the row named name, a copy the caller may change.
func Lookup(name string) (Spec, bool) {
	s, ok := specs[name]
	s.Errors = slices.Clone(s.Errors)
	s.Successes = slices.Clone(s.Successes)
	return s, ok
}

func typeOf[T any]() reflect.Type { return reflect.TypeFor[T]() }

// asIdentity is what a request acting as its session's identity can be
// refused: a bad identity header, another key's identity, no live
// identity, an ended delegate, the delegate gate of a session with
// delegates.
var asIdentity = []wire.ErrorCode{wire.ErrInvalid, wire.ErrForbidden, wire.ErrNone, wire.ErrDormant, wire.ErrDelegateEnded, wire.ErrDelegateGate}

// asCaller is what a request reading as its session's identity, or as
// none when it has none, can be refused: asIdentity's but no identity.
var asCaller = []wire.ErrorCode{wire.ErrInvalid, wire.ErrForbidden, wire.ErrDelegateEnded, wire.ErrDelegateGate}

// asSession is what a request acting on its session rather than an
// identity can be refused: a bad identity header, another key's session.
var asSession = []wire.ErrorCode{wire.ErrInvalid, wire.ErrForbidden}

// agent is an agent row's own refusals: own, those of the caller as names
// and the client's version, each code once.
func agent(as []wire.ErrorCode, own ...wire.ErrorCode) []wire.ErrorCode {
	return unique(own, as, []wire.ErrorCode{wire.ErrUpgradeRequired})
}

// unique is the codes of groups in order, each once.
func unique(groups ...[]wire.ErrorCode) []wire.ErrorCode {
	var out []wire.ErrorCode
	for _, c := range slices.Concat(groups...) {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// specs documents every wire.Routes row by its Name.
var specs = map[string]Spec{
	"register": {
		Summary: "Register this session as a new identity, take one over, or register a delegate from its link",
		Request: typeOf[wire.RegisterRequest](), Response: typeOf[wire.Registered](),
		Successes: []wiregen.Success{{Status: http.StatusOK, Response: wiregen.TypeRef[wire.Registered]()}},
		Errors: agent(asSession, wire.ErrConflict, wire.ErrOtherEnv, wire.ErrOtherProvider, wire.ErrNoEnvironment, wire.ErrOtherRepo,
			wire.ErrLinkGone, wire.ErrStoreFull, wire.ErrDelegateGate),
	},
	"revive": {
		Summary: "Make this session's dormant identity, or one of this environment by name, live again",
		Request: typeOf[wire.ReviveRequest](), Response: typeOf[wire.Registered](),
		Errors: agent(asSession, wire.ErrNotFound, wire.ErrConflict, wire.ErrOtherProvider, wire.ErrNoEnvironment, wire.ErrOtherRepo),
	},
	"getMe": {
		Summary: "This session's identity and status; with turn=start, the prompt hook's opening of the turn",
		Query:   typeOf[wire.MeQuery](), Response: typeOf[wire.Me](), Errors: agent(asIdentity),
		Headers: []wiregen.Header{
			{
				Name: wire.HeaderEnvironment, Arg: "grelotEnvironment", MinBytes: 32, MaxBytes: 32,
				Description: "The session's environment id, for the take-over hint.",
			},
			{
				Name: wire.HeaderMachine, Arg: "grelotMachine", MinBytes: 1, MaxBytes: 43,
				Description: "The session's machine id, for the take-over hint.",
			},
		},
	},
	"patchMe": {
		Summary: "Change this session's identity, or renew its lease",
		Request: typeOf[wire.PatchMeRequest](), Response: typeOf[wire.IdentityAnswer](),
		Errors: agent(asIdentity, wire.ErrConflict, wire.ErrOtherRepo, wire.ErrStoreFull),
	},
	"deleteMe": {
		Summary:  "Retire this session's identity",
		Response: typeOf[wire.Retired](), Errors: agent(asIdentity),
	},
	"listAgents": {
		Summary: "Every live agent, or with all=1 the dormant ones too, narrowed by the filters, by name; here=1 is an agent key's alone",
		Query:   typeOf[wire.AgentsQuery](), Response: typeOf[wire.Agents](),
		Errors: agent(asCaller), AnySession: true,
	},
	"getAgent": {
		Summary: "The live or dormant agent, or live delegate, of a name, as GET /v1/agents lists it",
		Params:  typeOf[wire.AgentParams](), Response: typeOf[wire.Agent](),
		Errors: agent(asCaller, wire.ErrNotFound),
	},
	"getVersion": {
		Summary:  "The server's version and path root",
		Response: typeOf[wire.Version](), Errors: []wire.ErrorCode{wire.ErrInvalid, wire.ErrUpgradeRequired}, AnySession: true,
	},
	"createPost": {
		Summary: "Post to announce, a path thread or an agent, as this identity or, for the person, as @user",
		Request: typeOf[wire.PostRequest](), Response: typeOf[wire.Posted](),
		Errors: agent(asIdentity, wire.ErrNotFound, wire.ErrConflict, wire.ErrOtherRepo, wire.ErrStoreFull),
	},
	"listThreads": {
		Summary: "The live path threads under a path, by path",
		Query:   typeOf[wire.ThreadsQuery](), Response: typeOf[wire.Threads](), Errors: agent(asIdentity),
	},
	"getReceipts": {
		Summary: "Who has read a message: one this identity sent or received, or for the person any message",
		Params:  typeOf[wire.MessageParams](), Response: typeOf[wire.Receipts](), Errors: agent(asIdentity, wire.ErrNotFound),
	},
	"getHistory": {
		Summary: "This identity's mailbox, read and unread, or for the person the posts the agent from names sent or received, moving nothing; pages go back in time, each oldest first",
		Query:   typeOf[wire.HistoryQuery](), Response: typeOf[wire.History](), Errors: agent(asIdentity, wire.ErrNotFound),
	},
	"follow": {
		Summary: "Follow a path's threads",
		Query:   typeOf[wire.PathQuery](), Response: typeOf[wire.IdentityAnswer](),
		Errors: agent(asIdentity, wire.ErrStoreFull),
	},
	"unfollow": {
		Summary: "Stop following a path's threads",
		Query:   typeOf[wire.PathQuery](), Response: typeOf[wire.IdentityAnswer](),
		Errors: agent(asIdentity, wire.ErrConflict),
	},
	"ackInbox": {
		Summary: "Mark read every inbox entry up to one",
		Request: typeOf[wire.AckRequest](), Response: typeOf[wire.Acked](),
		Errors: agent(asIdentity),
	},
	"reserve": {
		Summary: "Reserve a path, or queue for it when it is taken",
		Request: typeOf[wire.ReserveRequest](), Response: typeOf[wire.Reserved](),
		Errors: agent(asIdentity, wire.ErrReserved, wire.ErrQueued, wire.ErrStoreFull),
	},
	"listReservations": {
		Summary: "The grants and queue entries overlapping a path and held by a holder, every one when both are absent, by id",
		Query:   typeOf[wire.ReservationsQuery](), Response: typeOf[wire.Reservations](), Errors: agent(asCaller),
	},
	"listHolders": {
		Summary:  "Each grant another agent holds over any of 1 to 256 paths, each sent as a path query value, once, by grant id",
		Response: typeOf[wire.Holders](), Errors: agent(asIdentity),
	},
	"renewReservation": {
		Summary: "Renew one of this identity's reservations",
		Params:  typeOf[wire.ReservationParams](), Request: typeOf[wire.RenewRequest](), Response: typeOf[wire.ReservationAnswer](),
		Errors: agent(asIdentity, wire.ErrNotFound),
	},
	"releaseReservation": {
		Summary: "Free a grant or cancel a queue entry of this identity",
		Params:  typeOf[wire.ReservationParams](), Response: typeOf[wire.ReservationAnswer](),
		Errors: agent(asIdentity, wire.ErrNotFound),
	},
	"grantDelegate": {
		Summary: "A single-use link a subagent registers with",
		Request: typeOf[wire.GrantRequest](), Response: typeOf[wire.Granted](),
		Errors: agent(asIdentity, wire.ErrNotFound, wire.ErrConflict, wire.ErrStoreFull),
	},
	"revokeDelegate": {
		Summary: "Revoke a label's unused link and end its delegate",
		Params:  typeOf[wire.DelegateParams](), Response: typeOf[wire.Revoked](),
		Errors: agent(asIdentity, wire.ErrNotFound),
	},
	"lifecycle": {
		Summary: "A hook's report of a session's end, a turn's end or a subagent's stop",
		Request: typeOf[wire.LifecycleRequest](), Response: typeOf[wire.Lifecycle](), Errors: agent(asIdentity),
	},
	"holdEvent": {
		Summary: "The stop hook's hold: whether wake mail keeps the turn open",
		Request: typeOf[wire.HoldRequest](), Response: typeOf[wire.Held](), Errors: agent(asIdentity),
	},
	"waitEvent": {
		Summary: "A standing wait, held up to 55s, that returns this identity's next nudge",
		Request: typeOf[wire.WaitRequest](), Response: typeOf[wire.Nudge](),
		Successes: []wiregen.Success{{Status: http.StatusNoContent}},
		Errors:    agent(asIdentity, wire.ErrTooManyWaits, wire.ErrEnded, wire.ErrReplaced, wire.ErrRestored),
	},
	"readInbox": {
		Summary: "The unread entries oldest first, marking nothing; with wait_ms, held until wake mail arrives",
		Query:   typeOf[wire.InboxQuery](), Response: typeOf[wire.Inbox](), Errors: agent(asIdentity, wire.ErrTooManyWaits),
	},
	"listConversations": {
		Summary: "Conversations newest activity first, with each filter's count",
		Query:   typeOf[wire.ConversationsQuery](), Response: typeOf[wire.Conversations](), Errors: []wire.ErrorCode{wire.ErrInvalid},
	},
	"getConversation": {
		Summary: "A conversation's thread, the agents its posts reach and a direct thread's remaining sides",
		Params:  typeOf[wire.ConversationParams](), Response: typeOf[wire.Conversation](),
		Errors: []wire.ErrorCode{wire.ErrInvalid, wire.ErrNotFound},
	},
	"listConversationPosts": {
		Summary: "A conversation's posts; pages go back in time, each oldest first",
		Params:  typeOf[wire.ConversationParams](), Query: typeOf[wire.PostsQuery](), Response: typeOf[wire.Posts](),
		Errors: []wire.ErrorCode{wire.ErrInvalid, wire.ErrNotFound},
	},
	"markConversationRead": {
		Summary: "Mark the user's unread posts in a conversation read, up to the newest shown",
		Params:  typeOf[wire.ConversationParams](), Request: typeOf[wire.MarkReadRequest](), Response: typeOf[wire.MarkedRead](),
		Errors: []wire.ErrorCode{wire.ErrInvalid, wire.ErrNotFound},
	},
	"getStats": {
		Summary: "Posts, agents, delivery delays and the server's minutes over a range",
		Query:   typeOf[wire.StatsQuery](), Response: typeOf[wire.Stats](), Errors: []wire.ErrorCode{wire.ErrInvalid},
	},
	"getSettings": {
		Summary:  "The history retention and sign-in methods",
		Response: typeOf[wire.Settings](),
	},
	"putSettings": {
		Summary: "Replace the settings; only a session changes the sign-in methods, after a recent sign-in",
		Request: typeOf[wire.SettingsRequest](), Response: typeOf[wire.Settings](),
		Errors: []wire.ErrorCode{wire.ErrInvalid, wire.ErrStaleRevision, wire.ErrRecentAuthRequired, wire.ErrPersonReserved, wire.ErrWouldLockOut},
	},
	"getSignIn": {
		Summary:  "What the sign-in page shows beside the sign-in routes' state; needs no session",
		Response: typeOf[wire.SignIn](),
	},
	"events": {
		Summary: "A changed event after each commit the web UI shows, resumed from Last-Event-ID, between the sse hub's hello and keepalive events",
		Errors:  []wire.ErrorCode{wire.ErrSSEUnavailable, wire.ErrStreamingUnsupported},
	},
}

// Registry is the contract wiregen generates from: every wire.Routes row
// joined with its spec, in the rows' order. It panics on a row with no
// spec, which TestSpecCoversEveryRow keeps from shipping.
func Registry() *wiregen.Registry {
	return &wiregen.Registry{
		ErrorEnvelope: wiregen.TypeRef[wire.Error](),
		OpenAPI: wiregen.OpenAPIInfo{
			Title:       "grelot API",
			Version:     "2",
			Description: "Every route but the event stream under /v1: an agent key's, acting as its own identities; the person's, a signed-in session or an owner key, acting as @user; and the rows either may call, each served as its caller. The event stream is a signed-in session's alone.",
			SecuritySchemes: map[string]wiregen.SecurityScheme{
				bearerKey: {Type: "http", Scheme: "bearer", Description: "An API key of the agent or owner scope, minted by grelot key create or, from a signed-in session, POST " + wire.AuthPrefix + "/apikeys."},
				sessionCookie: {
					Type: "apiKey", In: "cookie", Name: access.DefaultCookieConfig().Name,
					Description: "A signed-in browser session.",
				},
			},
		},
		// webauthn.Base64URL writes itself as unpadded base64url text, and
		// wire.NotifyRead as its word or its names.
		Mappings: map[string]wiregen.Mapping{
			"github.com/cplieger/access/webauthn.Base64URL": {TS: "string", Decoder: "reqStr", Schema: map[string]any{schemaType: schemaString}},
			"github.com/cplieger/grelot/internal/wire.NotifyRead": {TS: `"` + wire.NotifyReadAll + `" | string[]`, Schema: map[string]any{"oneOf": []any{
				map[string]any{schemaType: schemaString, "enum": []any{wire.NotifyReadAll}},
				map[string]any{schemaType: "array", "minItems": 1, "items": map[string]any{schemaType: schemaString, "pattern": wire.RecipientPattern}},
			}}},
		},
		Enums: []wiregen.EnumRef{
			wiregen.StringEnum[wire.Show](),
			wiregen.StringEnum[wire.Flag](),
			wiregen.StringEnum[wire.Turn](),
			wiregen.StringEnum[wire.ThreadKind](),
			wiregen.StringEnum[wire.SenderKind](),
			wiregen.StringEnum[wire.ReservationState](),
			wiregen.StringEnum[wire.AgentState](),
			wiregen.StringEnum[wire.StatsRange](),
			wiregen.StringEnum[wire.EventKind](),
			wiregen.StringEnum[wire.FieldCode](),
		},
		// The types a route's own types reach; a route's own are registered
		// by naming them on its endpoint.
		Types: []wiregen.Type{
			wiregen.TypeRef[wire.ConversationThread](), wiregen.TypeRef[wire.LastPost](), wiregen.TypeRef[wire.ConversationSummary](),
			wiregen.TypeRef[wire.ConversationCounts](),
			wiregen.TypeRef[wire.ReadCount](), wiregen.TypeRef[wire.Post](), wiregen.TypeRef[wire.PostTarget](),
			wiregen.TypeRef[wire.PostBucket](), wiregen.TypeRef[wire.AgentStats](),
			wiregen.TypeRef[wire.ThreadStats](), wiregen.TypeRef[wire.DelayHistogram](), wiregen.TypeRef[wire.Sample](),
			wiregen.TypeRef[wire.Event](), wiregen.TypeRef[wire.EventCounts](), wiregen.TypeRef[wire.HeldTurns](),
			wiregen.TypeRef[wire.Methods](),
			wiregen.TypeRef[wire.Where](), wiregen.TypeRef[wire.Checkout](), wiregen.TypeRef[wire.Identity](),
			wiregen.TypeRef[wire.Counts](), wiregen.TypeRef[wire.Hint](), wiregen.TypeRef[wire.Reservation](), wiregen.TypeRef[wire.Holding](),
			wiregen.TypeRef[wire.Delegate](), wiregen.TypeRef[wire.Link](),
			wiregen.TypeRef[wire.AgentReservation](), wiregen.TypeRef[wire.AgentQueued](), wiregen.TypeRef[wire.AgentDelegate](),
			wiregen.TypeRef[wire.IdentityFields](), wiregen.TypeRef[wire.Recipients](), wiregen.TypeRef[wire.Thread](),
			wiregen.TypeRef[wire.Receipt](), wiregen.TypeRef[wire.Entry](), wiregen.TypeRef[wire.FieldError](),
			// The types access's operations reach.
			wiregen.TypeRef[accesshttp.MethodsView](), wiregen.TypeRef[accesshttp.MethodLockView](),
			wiregen.TypeRef[accesshttp.CurrentSessionView](), wiregen.TypeRef[accesshttp.UserMethodsView](),
			wiregen.TypeRef[accesshttp.LogClassView](), wiregen.TypeRef[accesshttp.LogEntryView](),
			wiregen.TypeRef[accesshttp.LogActorView](),
			wiregen.TypeRef[webauthn.SignalAllAcceptedCredentials](), wiregen.TypeRef[webauthn.SignalCurrentUserDetails](),
		},
		Endpoints: append(endpoints(wire.Routes), authEndpoints(wiregate.AuthDescriptors())...),
		Events:    []wiregen.Event{{Name: wire.EventChanged, Data: wiregen.TypeRef[wire.Changed]()}},
	}
}

// idempotencyKey is a keyed route's header, whose byte bounds count the
// key's two quotes.
var idempotencyKey = wiregen.Header{
	Name: wire.HeaderIdempotencyKey, Arg: "idempotencyKey", Required: true,
	MinBytes: wire.IdempotencyKeyMin + 2, MaxBytes: wire.IdempotencyKeyMax + 2,
	Description: fmt.Sprintf("A new quoted random key of %d to %d letters, digits, - or _ per write, the same key when it is sent again. "+
		"Once the write succeeds, the server keeps its answer for %d minutes: the key arriving again in that time gets that answer and stores nothing, and after it the key is new. "+
		"A refused write keeps nothing, so its key sent again runs the write again.",
		wire.IdempotencyKeyMin, wire.IdempotencyKeyMax, int(wire.IdempotencyWindow/time.Minute)),
}

// identityHeaders are the headers an agent key's request reads to act as
// its session's identity: the version always, the session unless the row
// is AnySession. On a row the person shares neither is required, since the
// person sends none, and the description says who must.
func identityHeaders(r *wire.Route, s *Spec) []wiregen.Header {
	shared := r.Access == wire.AccessAgentOrOwner
	who := func(required bool) string {
		switch {
		case shared && required:
			return " An agent key must send it; the person sends none."
		case shared:
			return " The person sends none."
		}
		return ""
	}
	return []wiregen.Header{
		{
			Name: wire.HeaderVersion, Arg: "grelotVersion", Required: !shared, MinBytes: 1, MaxBytes: 64,
			Description: "The client's version, which the server answers 426 below its floor." + who(true),
		},
		{
			Name: wire.HeaderSession, Arg: "grelotSession", Required: !shared && !s.AnySession, MinBytes: 3, MaxBytes: 305,
			Description: "<provider>:<host session id>, the session the request acts as." + who(!s.AnySession),
		},
		{
			Name: wire.HeaderAs, Arg: "grelotAs", MinBytes: 1, MaxBytes: 97,
			Description: "A delegate's handle, to act as that delegate of the session's identity.",
		},
		{
			Name: wire.HeaderSelf, Arg: "grelotSelf", MinBytes: 1, MaxBytes: 1,
			Description: "1 when the agent's own command sent the request.",
		},
	}
}

// kindOf is wiregen's kind for r's; it panics on a kind it does not map,
// so a new wire.Kind cannot reach the document as JSON.
func kindOf(r *wire.Route) wiregen.Kind {
	switch r.Kind {
	case wire.KindJSON:
		return wiregen.KindJSON
	case wire.KindEventStream:
		return wiregen.KindEventStream
	}
	panic("wirespec: row " + r.Name + " has a kind wiregen is not given")
}

func endpoints(routes []wire.Route) []wiregen.Endpoint {
	out := make([]wiregen.Endpoint, 0, len(routes))
	for i := range routes {
		r := &routes[i]
		s, ok := Lookup(r.Name)
		if !ok {
			panic("wirespec: row " + r.Name + " has no spec")
		}
		e := wiregen.Endpoint{
			Name: r.Name, Method: r.Method, Path: r.Path, Summary: s.Summary, Status: r.Status,
			Params: wiregen.TypeOf(s.Params), Query: wiregen.TypeOf(s.Query),
			Request: wiregen.TypeOf(s.Request), Response: wiregen.TypeOf(s.Response),
			Kind: kindOf(r), ExtraSuccesses: s.Successes,
		}
		if r.Access == wire.AccessAgent || r.Access == wire.AccessAgentOrOwner {
			e.Headers = identityHeaders(r, &s)
		}
		e.Headers = append(e.Headers, s.Headers...)
		if r.Keyed {
			e.Headers = append(e.Headers, idempotencyKey)
		}
		gr := wiregate.Route(r)
		e.Security = security(r, &gr)
		e.Errors = errorRefs(r, &gr, &s)
		out = append(out, e)
	}
	return out
}

// The security schemes a row's credential is one of.
const (
	bearerKey     = "bearerKey"
	sessionCookie = "sessionCookie"
)

// The JSON Schema words the Mappings schemas spell.
const (
	schemaType   = "type"
	schemaString = "string"
)

// security is each credential g's class admits, a key with g's scope as
// the scheme's one role, or on a row both scopes share one requirement per
// scope; a public row needs none.
func security(r *wire.Route, g *gate.Route) []wiregen.SecurityRequirement {
	if r.Access == wire.AccessAgentOrOwner {
		return []wiregen.SecurityRequirement{
			{sessionCookie: nil}, {bearerKey: {wire.ScopeOwner}}, {bearerKey: {wire.ScopeAgent}},
		}
	}
	var roles []string
	if g.Scope != "" {
		roles = []string{g.Scope}
	}
	switch g.Class {
	case gate.Key:
		return []wiregen.SecurityRequirement{{bearerKey: roles}}
	case gate.Scoped:
		return []wiregen.SecurityRequirement{{sessionCookie: nil}, {bearerKey: roles}}
	case gate.Session:
		return []wiregen.SecurityRequirement{{sessionCookie: nil}}
	case gate.Public:
		return nil
	}
	panic("wirespec: no security scheme for the gate class of " + g.Name)
}

// errorRefs is r's union: its own codes, wire.Common, a key bucket's 429
// on a row the gate authenticates, the gate's codes for g, bodyCodes and,
// on a list row, the cursor's refusals, each code once.
func errorRefs(r *wire.Route, g *gate.Route, s *Spec) []wiregen.ErrorRef {
	codes := slices.Concat(s.Errors, wire.Common)
	if g.Class != gate.Public {
		codes = append(codes, wire.ErrRateLimited)
	}
	for _, c := range wiregate.Codes(r) {
		codes = append(codes, wire.ErrorCode{Code: string(c), Status: access.NewError(c, "", nil).Status})
	}
	codes = append(codes, bodyCodes(r, s)...)
	if r.Paged {
		codes = append(codes, wire.ErrCursorInvalid, wire.ErrCursorMismatch)
	}
	codes = unique(codes)
	out := make([]wiregen.ErrorRef, 0, len(codes))
	for _, c := range codes {
		out = append(out, wiregen.ErrorRef{Code: c.Code, Status: c.Status})
	}
	return out
}

// bodyCodes are the refusals of reading r's body: a keyed row's key sent
// with another request, and past the body cap on a keyed row, whose key
// binds the body it reads, or a row with a request.
func bodyCodes(r *wire.Route, s *Spec) []wire.ErrorCode {
	switch {
	case r.Keyed:
		return []wire.ErrorCode{wire.ErrKeyReused, wire.ErrTooLarge}
	case s.Request != nil:
		return []wire.ErrorCode{wire.ErrTooLarge}
	}
	return nil
}

type (
	// AuthIDParams is the path value of access's routes that take an id,
	// for which a descriptor names no type.
	AuthIDParams struct {
		ID string `json:"id"`
	}
	// AuthMethodParams is the path value of access's routes that take a
	// sign-in method, for which a descriptor names no type.
	AuthMethodParams struct {
		Method string `json:"method"`
	}
)

// authCreated are the access routes that answer 201, which a descriptor
// does not state (access v1.0.0-dev.12, accesshttp routes_admin.go and
// routes_self.go).
var authCreated = []string{"authAdminUserCreate", "authAdminRecovery", "authAdminInvite", "authPasskeyRegisterFinish", "authKeyCreate"}

// undescribedKey marks an access operation whose descriptor leaves out a
// type it needs, so its document states the method, path and envelope
// but not every part it takes or answers.
const undescribedKey = "x-grelot-undescribed"

// authEndpoints are access's routes as operations: typed where their
// descriptor names a type a package outside access can name, marked
// undescribedKey where it leaves one out.
func authEndpoints(ds []accesshttp.Descriptor) []wiregen.Endpoint {
	out := make([]wiregen.Endpoint, 0, len(ds))
	for i := range ds {
		d := &ds[i]
		e := wiregen.Endpoint{
			Name: d.Name, Method: d.Method, Path: d.Path, Summary: d.Doc,
			Query: named(d.Query), Request: named(d.Request), Response: named(d.Response),
			Array: d.Array && exported(d.Response), Kind: authKind(d), Security: authSecurity(d),
		}
		if slices.Contains(authCreated, d.Name) {
			e.Status = http.StatusCreated
		}
		switch {
		case strings.Contains(d.Path, "{method}"):
			e.Params = wiregen.TypeRef[AuthMethodParams]()
		case strings.Contains(d.Path, "{id}"):
			e.Params = wiregen.TypeRef[AuthIDParams]()
		}
		if authUndescribed(d) {
			e.Extensions = map[string]any{undescribedKey: true}
		}
		codes := []wire.ErrorCode{wire.ErrInternal}
		for _, c := range wiregate.AuthCodes(d) {
			codes = append(codes, wire.ErrorCode{Code: string(c), Status: access.NewError(c, "", nil).Status})
		}
		for _, c := range unique(codes) {
			e.Errors = append(e.Errors, wiregen.ErrorRef{Code: c.Code, Status: c.Status})
		}
		out = append(out, e)
	}
	return out
}

// authUndescribed reports whether d leaves out a type its operation needs:
// one only access can name, the body of a route that reads one (it can
// refuse a body as too large) with no Request, or a path value.
func authUndescribed(d *accesshttp.Descriptor) bool {
	body := slices.Contains(d.Codes, access.CodeBodyTooLarge)
	return !exported(d.Request) || !exported(d.Query) || !exported(d.Response) ||
		(body && d.Request == nil) || strings.Contains(d.Path, "{")
}

// exported reports whether a package outside access can name t, or there
// is no t to name.
func exported(t reflect.Type) bool {
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice) {
		t = t.Elem()
	}
	return t == nil || t.Name() == "" || token.IsExported(t.Name())
}

// named is t for the generator, or none when only access can name it.
func named(t reflect.Type) wiregen.Type {
	if !exported(t) {
		return wiregen.Type{}
	}
	return wiregen.TypeOf(t)
}

// authKind is wiregen's kind for d's; it panics on a kind it does not map.
func authKind(d *accesshttp.Descriptor) wiregen.Kind {
	switch d.Kind {
	case accesshttp.KindJSON:
		return wiregen.KindJSON
	case accesshttp.KindRedirect:
		return wiregen.KindRedirect
	}
	panic("wirespec: access route " + d.Name + " has a kind wiregen is not given")
}

// authSecurity is each credential d's class admits: none on a public route,
// the session cookie on a session, step-up or recovery route, and beside
// it a key of d's scope on a key route.
func authSecurity(d *accesshttp.Descriptor) []wiregen.SecurityRequirement {
	switch d.Class {
	case accesshttp.ClassPublic:
		return nil
	case accesshttp.ClassSession, accesshttp.ClassRecentAuth, accesshttp.ClassRecovery:
		return []wiregen.SecurityRequirement{{sessionCookie: nil}}
	case accesshttp.ClassKeyScope, accesshttp.ClassKeyPermission:
		return []wiregen.SecurityRequirement{{sessionCookie: nil}, {bearerKey: {d.Scope}}}
	}
	panic("wirespec: no security scheme for the class of access route " + d.Name)
}
