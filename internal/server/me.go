package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// MePatchBody changes the fields it sets on the caller's identity:
// Name renames it, TTLMS renews its lease from now, Where is where the
// session runs now.
type MePatchBody struct {
	Name        *wire.Name  `json:"name,omitempty"`
	Description *wire.Text  `json:"description,omitempty"`
	Paths       *wire.Paths `json:"paths,omitempty"`
	TTLMS       *wire.TTLMS `json:"ttl_ms,omitempty"`
	Where       *wire.Where `json:"where,omitempty"`
}

// ReviveBody revives the session's dormant identity, or with Name a
// dormant identity of the environment Where names, for TTLMS or the
// default lease.
type ReviveBody struct {
	Name  *wire.Name  `json:"name,omitempty"`
	TTLMS *wire.TTLMS `json:"ttl_ms,omitempty"`
	Where *wire.Where `json:"where,omitempty"`
}

// UnreadCounts are the caller's deliveries past its read: those that wake
// it, and the quiet ones.
type UnreadCounts struct {
	Wake  int64 `json:"wake"`
	Quiet int64 `json:"quiet"`
}

// ReviveAnswer is the revived identity; Moved says it came from another
// session.
type ReviveAnswer struct {
	Identity IdentityRow  `json:"identity"`
	Unread   UnreadCounts `json:"unread"`
	Moved    bool         `json:"moved"`
}

// MeQueryParams names the caller's CLI process for the take-over hint.
type MeQueryParams struct {
	Proc *wire.Proc `json:"proc,omitempty"`
}

// LinkRow is an unspent delegate link: the handle its delegate registers
// as, and until when it is spendable.
type LinkRow struct {
	Expires time.Time   `json:"expires"`
	Handle  wire.Handle `json:"handle"`
}

// MeAnswer is who acts for the caller: State live or dormant with its
// identity, or none with Hint, the take-over line, when the query's proc
// named an earlier process of an identity.
type MeAnswer struct {
	Identity     *IdentityRow     `json:"identity,omitempty"`
	LeaseEnd     *time.Time       `json:"lease_end,omitempty"`
	Current      *wire.TaskID     `json:"current,omitempty"`
	Hint         string           `json:"hint,omitempty"`
	State        string           `json:"state"`
	Wake         string           `json:"wake"`
	Reservations []ReservationRow `json:"reservations"`
	Delegates    []IdentityRow    `json:"delegates"`
	Links        []LinkRow        `json:"links"`
	Unread       UnreadCounts     `json:"unread"`
	Push         bool             `json:"push"`
}

// DelegateParams names one of the caller's delegate labels.
type DelegateParams struct {
	Label wire.Name `json:"label"`
}

// RevokeAnswer names the delegates a revoke ended and says whether an
// unspent link went.
type RevokeAnswer struct {
	Ended []wire.Name `json:"ended"`
	Link  bool        `json:"link"`
}

// identityRefusals answers the identity store's refusals as wire codes.
var identityRefusals = &httpwire.Owner{
	Name:      "identity",
	Sentinels: map[string]error{"ErrHoldsWork": store.ErrHoldsWork},
	Codes:     []httpwire.OwnerCode{{Err: store.ErrHoldsWork, Code: grelotCode(wire.CodeHoldsWork)}},
}

// nameHeld is the reasons a held name's 409 carries.
var nameHeld = map[httpserver.ErrorCode]httpwire.ReasonSet{
	grelotCode(wire.CodeNameHeld): {Listed: []string{reasonLive, reasonDormant, reasonOldName, reasonRetired}},
}

// meRowPath is the caller's own identity row, under the table's prefix.
const meRowPath = "/me"

func meRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{storeOwner}
	row := reflect.TypeFor[IdentityRow]()
	return []httpwire.Endpoint{
		{
			Name: "identities.revive", Method: http.MethodPost, Path: "/revive", Summary: "Revive",
			Description: "Makes the session's dormant identity live again, or with name a dormant identity of this environment moved to this session.",
			Request:     reflect.TypeFor[ReviveBody](), Response: reflect.TypeFor[ReviveAnswer](),
			Access: accessAgent, Owners: owners, Reasons: nameHeld,
			Codes: []httpserver.ErrorCode{grelotCode(wire.CodeNameHeld), grelotCode(wire.CodeNotWholeMinutes), codeBadHeader},
		},
		{
			Name: "me.get", Method: http.MethodGet, Path: meRowPath, Summary: "Who acts for the caller",
			Description: "Answers the identity acting for the caller's credential and session, or state none; it changes nothing.",
			Query:       reflect.TypeFor[MeQueryParams](), Response: reflect.TypeFor[MeAnswer](),
			Personal: true, Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "me.patch", Method: http.MethodPatch, Path: meRowPath, Summary: "Change the caller's identity",
			Description: "Sets the caller's description and work paths, renews its lease, or renames it.",
			Request:     reflect.TypeFor[MePatchBody](), Response: row,
			Access: accessAgent, Owners: owners,
			Codes:   []httpserver.ErrorCode{grelotCode(wire.CodeNameHeld), grelotCode(wire.CodeNotWholeMinutes)},
			Reasons: nameHeld,
		},
		{
			Name: "me.delete", Method: http.MethodDelete, Path: meRowPath, Summary: "Retire the caller's identity",
			Description: "Retires the caller's identity and ends its delegates; refused while it or a delegate holds work.",
			Access:      accessAgent, Owners: []*httpwire.Owner{storeOwner, identityRefusals},
			Codes: []httpserver.ErrorCode{grelotCode(wire.CodeHoldsWork)},
		},
		{
			Name: "delegates.revoke", Method: http.MethodDelete, Path: "/delegates/{label}", Summary: "Revoke a delegate",
			Description: "Revokes the caller's unspent link of the label and ends the delegate registered from it, freeing its work.",
			Params:      reflect.TypeFor[DelegateParams](), Response: reflect.TypeFor[RevokeAnswer](),
			Access: accessAgent, Owners: owners,
		},
	}
}

func (s *Server) meBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("identities.revive", s.revive),
		httpwire.Bind("me.get", s.me),
		httpwire.Bind("me.patch", s.patchMe),
		httpwire.Bind("me.delete", s.retire),
		httpwire.Bind("delegates.revoke", s.revoke),
	}
}

// heldName answers a *store.NameHeldError for name as name_held with its
// reason, any other err unchanged.
func heldName(err error, name wire.Name) error {
	if h, ok := errors.AsType[*store.NameHeldError](err); ok {
		return &httpwire.Error{
			Code: grelotCode(wire.CodeNameHeld), Reason: h.Reason,
			Message: "@" + string(name) + " is held by another identity: pick another name",
		}
	}
	return err
}

// revive runs unresolved, before any identity acts for the call. A
// delegate ends with its lease and is never revived, so a revive as one
// is refused.
func (s *Server) revive(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ReviveBody, httpwire.None]) (ReviveAnswer, error) {
	if callerOf(ctx).As != "" {
		return ReviveAnswer{}, refuse(codeBadHeader, wire.HeaderAs, wire.FieldEnum, "a delegate ends with its lease and is not revived: run grelot revive without grelot as")
	}
	p, _ := s.principal(ctx)
	r := &store.Revival{Session: callerOf(ctx).Session, KeyID: p.ID, Where: c.Body.Where}
	if c.Body.Name != nil {
		r.Name = *c.Body.Name
	}
	if c.Body.TTLMS != nil {
		d, err := ttl(*c.Body.TTLMS)
		if err != nil {
			return ReviveAnswer{}, err
		}
		r.TTL = d
	}
	got, err := s.stores.Agents.Revive(ctx, r)
	if errors.Is(err, store.ErrNotFound) {
		return ReviveAnswer{}, &httpwire.Error{Code: codeNotFound, Message: "no dormant identity is bound to this session: name the one to revive (grelot revive <name>), or run grelot register"}
	}
	if err != nil {
		return ReviveAnswer{}, heldName(err, r.Name)
	}
	rows, err := s.identityRows(ctx, []store.Identity{got.Identity})
	if err != nil {
		return ReviveAnswer{}, err
	}
	return ReviveAnswer{Identity: rows[0], Unread: unreadOf(got.Unread), Moved: got.Moved}, nil
}

func unreadOf(u store.Unread) UnreadCounts {
	return UnreadCounts{Wake: int64(u.Wake), Quiet: int64(u.Quiet)}
}

// me runs unresolved: a key acting for no identity reads state none, a
// key naming a delegate with Grelot-As reads that delegate, and a session
// reads @user's row.
func (s *Server) me(ctx context.Context, c httpwire.Call[httpwire.None, MeQueryParams, httpwire.None, httpwire.None]) (MeAnswer, error) {
	q, err := s.meQuery(ctx)
	if err != nil {
		return MeAnswer{}, err
	}
	if c.Query.Proc != nil {
		q.Proc = string(*c.Query.Proc)
	}
	m, err := s.stores.Agents.Me(ctx, q)
	if err != nil {
		return MeAnswer{}, err
	}
	out := MeAnswer{
		State: m.State, Hint: m.Hint, Wake: m.Wake, Push: m.Push, Unread: unreadOf(m.Unread),
		LeaseEnd: instant(m.LeaseEnd), Reservations: []ReservationRow{}, Delegates: []IdentityRow{}, Links: []LinkRow{},
	}
	if m.Current != 0 {
		out.Current = new(m.Current)
	}
	if m.Identity != nil {
		rows, rerr := s.identityRows(ctx, append([]store.Identity{*m.Identity}, m.Delegates...))
		if rerr != nil {
			return MeAnswer{}, rerr
		}
		out.Identity, out.Delegates = &rows[0], rows[1:]
	}
	if out.Reservations, err = s.reservationRows(ctx, m.Reservations); err != nil {
		return MeAnswer{}, err
	}
	for _, l := range m.Links {
		out.Links = append(out.Links, LinkRow{Expires: l.Expires, Handle: l.Handle})
	}
	return out, nil
}

// meQuery is who a GET /v1/me asks about: a key's credential and session,
// the delegate its Grelot-As names, or a session's @user.
func (s *Server) meQuery(ctx context.Context) (MeQuery, error) {
	p, _ := s.principal(ctx)
	a := callerOf(ctx).Acting
	q := MeQuery{Session: a.Session}
	if p.Key && a.As == "" {
		q.KeyID = p.ID
		return q, nil
	}
	if !p.Key {
		a = Acting{}
	}
	id, err := s.stores.Identities.Act(ctx, p, a)
	if p.Key && errors.Is(err, store.ErrNotFound) {
		return q, &httpwire.Error{Code: codeNotFound, Message: "no delegate @" + a.As + " acts for this credential and session: grelot me lists your delegates"}
	}
	q.ID = id
	return q, err
}

func (s *Server) patchMe(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, MePatchBody, httpwire.None]) (IdentityRow, error) {
	b := &c.Body
	p := &store.IdentityPatch{Name: b.Name, Where: b.Where}
	if b.Description != nil {
		p.Description = new(string(*b.Description))
	}
	if b.Paths != nil {
		p.Paths = new([]wire.WorkPath(*b.Paths))
	}
	if b.TTLMS != nil {
		d, err := ttl(*b.TTLMS)
		if err != nil {
			return IdentityRow{}, err
		}
		p.Lease = s.now().Add(d)
	}
	got, err := s.stores.Agents.Set(ctx, callerOf(ctx).ID, p)
	if err != nil {
		if b.Name != nil {
			return IdentityRow{}, heldName(err, *b.Name)
		}
		return IdentityRow{}, err
	}
	rows, err := s.identityRows(ctx, []store.Identity{got})
	if err != nil {
		return IdentityRow{}, err
	}
	return rows[0], nil
}

func (s *Server) retire(ctx context.Context, _ httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	return httpwire.None{}, s.stores.Agents.Retire(ctx, callerOf(ctx).ID)
}

func (s *Server) revoke(ctx context.Context, c httpwire.Call[DelegateParams, httpwire.None, httpwire.None, httpwire.None]) (RevokeAnswer, error) {
	got, err := s.stores.Agents.Revoke(ctx, callerOf(ctx).ID, c.Params.Label)
	if err != nil {
		return RevokeAnswer{}, err
	}
	ended, err := s.refs(ctx, got.Ended...)
	if err != nil {
		return RevokeAnswer{}, err
	}
	out := RevokeAnswer{Ended: make([]wire.Name, len(ended)), Link: got.Link}
	for i := range ended {
		out.Ended[i] = ended[i].Name
	}
	return out, nil
}

// LifecycleBody is a hook's session or turn boundary; AgentID set on a
// turn or session event says it came from inside a subagent.
type LifecycleBody struct {
	AgentID *wire.AgentID        `json:"agent_id,omitempty"`
	Event   store.LifecycleEvent `json:"event"`
}

// LifecycleAnswer echoes the event applied.
type LifecycleAnswer struct {
	Event store.LifecycleEvent `json:"event"`
}

// HoldFor is what a hold is for; stop is the one value.
type HoldFor string

// holdStop is the stop hook's hold.
const holdStop HoldFor = "stop"

// HoldBody is the stop hook's hold; Last says the host runs no second
// stop hook this turn.
type HoldBody struct {
	For  HoldFor `json:"for"`
	Last bool    `json:"last,omitempty"`
}

// HoldAnswer is a stop hold: the unread counts, the newest delivery
// counted, whether the turn is held for the waking ones, and Down once
// per episode the wake is down with none to show.
type HoldAnswer struct {
	Shown  *wire.MessageRef `json:"shown,omitempty"`
	Wake   string           `json:"wake"`
	Counts UnreadCounts     `json:"counts"`
	Block  bool             `json:"block"`
	Down   bool             `json:"down"`
}

func hookRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{storeOwner}
	return []httpwire.Endpoint{
		{
			Name: "lifecycle.report", Method: http.MethodPost, Path: "/lifecycle", Summary: "Report a session or turn boundary",
			Description: "Opens or closes the caller's turn, marks its session ended, or ends a delegate at its subagent's stop; an event from inside a subagent changes nothing.",
			Request:     reflect.TypeFor[LifecycleBody](), Response: reflect.TypeFor[LifecycleAnswer](),
			Access: accessAgent, Owners: owners,
		},
		{
			Name: "events.hold", Method: http.MethodPost, Path: "/events/hold", Summary: "Hold the turn for unread messages",
			Description: "Answers the stop hook's hold: the unread counts and whether the turn is held for the waking ones; it marks nothing read.",
			Request:     reflect.TypeFor[HoldBody](), Response: reflect.TypeFor[HoldAnswer](),
			Personal: true, Access: accessAgent, Owners: owners,
		},
	}
}

func (s *Server) hookBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("lifecycle.report", s.lifecycle),
		httpwire.Bind("events.hold", s.hold),
	}
}

// lifecycleEvents are the events lifecycle.report takes.
var lifecycleEvents = map[store.LifecycleEvent]bool{
	store.EventTurnStart: true, store.EventTurnEnd: true, store.EventSessionEnd: true, store.EventSubagentStop: true,
}

func (s *Server) lifecycle(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, LifecycleBody, httpwire.None]) (LifecycleAnswer, error) {
	b := &c.Body
	if !lifecycleEvents[b.Event] {
		return LifecycleAnswer{}, refuse(codeBadBody, "event", wire.FieldEnum, "event is turn_start, turn_end, session_end or subagent_stop")
	}
	agent := ""
	if b.AgentID != nil {
		agent = string(*b.AgentID)
	}
	if agent != "" && b.Event != store.EventSubagentStop {
		return LifecycleAnswer{Event: b.Event}, nil
	}
	return LifecycleAnswer{Event: b.Event}, s.stores.Hooks.Lifecycle(ctx, callerOf(ctx).ID, b.Event, agent)
}

func (s *Server) hold(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, HoldBody, httpwire.None]) (HoldAnswer, error) {
	if c.Body.For != holdStop {
		return HoldAnswer{}, refuse(codeBadBody, "for", wire.FieldEnum, "for is stop")
	}
	h, err := s.stores.Hooks.Hold(ctx, callerOf(ctx).ID, c.Body.Last)
	if err != nil {
		return HoldAnswer{}, err
	}
	return HoldAnswer{Shown: h.Shown, Wake: h.Wake, Counts: unreadOf(h.Unread), Block: h.Block, Down: h.Down}, nil
}
