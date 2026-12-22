package server

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// MeUpdateBody changes the fields it sets on the caller's identity:
// Name renames it, TTLMS renews its lease from now, Where is where the
// session runs now.
type MeUpdateBody struct {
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
	Wake  wire.Count `json:"wake"`
	Quiet wire.Count `json:"quiet"`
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
// named an earlier process of an identity. LastRead is its newest inbox
// ack, absent before the first.
type MeAnswer struct {
	Identity     *IdentityRow     `json:"identity,omitempty"`
	LeaseEnd     *time.Time       `json:"lease_end,omitempty"`
	Current      *wire.TaskID     `json:"current,omitempty"`
	LastRead     *time.Time       `json:"last_read,omitempty"`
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
	Ended []IdentityRef `json:"ended"`
	Link  bool          `json:"link"`
}

// nameHeld is the reasons a held name's 409 carries.
var nameHeld = map[errcode.Code]httpwire.ReasonSet{
	store.CodeNameHeld: {Listed: []string{reasonLive, reasonDormant, reasonOldName, reasonRetired}},
}

// meRowPath is the caller's own identity row, under the table's prefix.
const meRowPath = "/me"

func meRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	row := reflect.TypeFor[IdentityRow]()
	return []httpwire.Endpoint{
		{
			Name: "identities.revive", Method: http.MethodPost, Path: "/revive", Summary: "Revive",
			Description: "Makes the session's dormant identity live again, or with name a dormant identity of this environment moved to this session. The session is the required Grelot-Session header: the provider's name, a colon, then the host's session id.",
			Request:     reflect.TypeFor[ReviveBody](), Response: reflect.TypeFor[ReviveAnswer](),
			Access: accessAgent, Owners: owners, Reasons: nameHeld,
			Codes: []errcode.Code{store.CodeNameHeld, CodeNotWholeMinutes, codeBadHeader, codeInvalidBody},
		},
		{
			Name: "me.get", Method: http.MethodGet, Path: meRowPath, Summary: "Who acts for the caller",
			Description: "Answers the identity acting for the caller's credential and session, with its live delegates and the links a spend can still register (before their deadline, their handle free), or state none; it changes nothing.",
			Query:       reflect.TypeFor[MeQueryParams](), Response: reflect.TypeFor[MeAnswer](),
			Personal: true, Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "me.update", Method: http.MethodPost, Path: meRowPath + "/update", Summary: "Change the caller's identity",
			Description: "Sets the caller's description and work paths, renews its lease, or renames it.",
			Request:     reflect.TypeFor[MeUpdateBody](), Response: row,
			Access: accessAgent, Owners: owners,
			Codes:   []errcode.Code{store.CodeNameHeld, CodeNotWholeMinutes, codeInvalidBody},
			Reasons: nameHeld,
		},
		{
			Name: "me.delete", Method: http.MethodDelete, Path: meRowPath, Summary: "Retire the caller's identity",
			Description: "Retires the caller's identity and ends its delegates; refused while it or a delegate holds work.",
			Access:      accessAgent, Owners: []*httpwire.Owner{store.RowOwner, store.IdentityOwner},
			Codes: []errcode.Code{store.CodeHoldsWork},
		},
		{
			Name: "delegates.revoke", Method: http.MethodPost, Path: "/delegates/{label}/revoke", Summary: "Revoke a delegate",
			Description: "Revokes the caller's unspent link of the label and ends every live delegate of that label, freeing their work.",
			Params:      reflect.TypeFor[DelegateParams](), Response: reflect.TypeFor[RevokeAnswer](),
			Access: accessAgent, Owners: owners,
		},
	}
}

func (s *Server) meBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("identities.revive", s.revive),
		bind("me.get", s.me),
		bind("me.update", s.updateMe),
		bind("me.delete", s.retire),
		bind("delegates.revoke", s.revoke),
	}
}

// revive runs unresolved, before any identity acts for the call. A
// delegate ends with its lease and is never revived, so a revive as one
// is refused.
func (s *Server) revive(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ReviveBody, httpwire.None]) (ReviveAnswer, error) {
	if callerOf(ctx).As != "" {
		return ReviveAnswer{}, refuse(codeBadHeader, "a delegate ends with its lease and is not revived: run grelot revive without grelot as", errcode.FieldErrors{{Path: "grelot_as", Code: errcode.FieldEnum}})
	}
	session, serr := sessionOf(ctx)
	if serr != nil {
		return ReviveAnswer{}, serr
	}
	if err := checkoutsOnce(c.Body.Where); err != nil {
		return ReviveAnswer{}, err
	}
	r := &store.Revival{Session: session, KeyID: principalOf(ctx).ID, Where: whereOf(c.Body.Where)}
	if c.Body.Name != nil {
		if err := checkName(fieldName, *c.Body.Name); err != nil {
			return ReviveAnswer{}, err
		}
		r.Name = ids.Name(*c.Body.Name)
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
		return ReviveAnswer{}, err
	}
	return ReviveAnswer{Identity: identityAnswer(&got.Identity), Unread: unreadOf(got.Unread), Moved: got.Moved}, nil
}

func unreadOf(u store.Unread) UnreadCounts {
	return UnreadCounts{Wake: wire.Count(u.Wake), Quiet: wire.Count(u.Quiet)}
}

// me runs unresolved: a key acting for no identity reads state none, a
// key naming a delegate with Grelot-As reads that delegate, and a session
// reads @user's row.
func (s *Server) me(ctx context.Context, c httpwire.Call[httpwire.None, MeQueryParams, httpwire.None, httpwire.None]) (MeAnswer, error) {
	ctx, q, err := s.meQuery(ctx)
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
		LeaseEnd: instant(m.LeaseEnd), LastRead: instant(m.LastRead), Reservations: []ReservationRow{}, Delegates: []IdentityRow{}, Links: []LinkRow{},
	}
	if m.Current != 0 {
		out.Current = new(wire.TaskID(m.Current))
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
		out.Links = append(out.Links, LinkRow{Expires: l.Expires, Handle: wire.Handle(l.Handle)})
	}
	return out, nil
}

// meQuery is who a GET /api/me asks about: a key's credential and session,
// the delegate its Grelot-As names, or a session's @user. The context it
// answers carries the binding a delegate's Grelot-As resolved under.
func (s *Server) meQuery(ctx context.Context) (context.Context, store.MeQuery, error) {
	p := principalOf(ctx)
	a := callerOf(ctx).acting
	q := store.MeQuery{Session: a.Session}
	if p.Key && a.As == "" {
		q.KeyID = p.ID
		return ctx, q, nil
	}
	if !p.Key {
		a = acting{}
	}
	act := actQuery(p, a)
	b, err := s.stores.Identities.Act(ctx, act)
	if p.Key && errors.Is(err, store.ErrNotFound) {
		return ctx, q, &httpwire.Error{Code: codeNotFound, Message: "no delegate @" + a.As + " acts for this credential and session: grelot me lists your delegates"}
	}
	if p.Key && err == nil {
		ctx = store.WithActing(ctx, &store.Acting{Query: act, Bound: b})
	}
	q.ID = b.ID
	return ctx, q, err
}

func (s *Server) updateMe(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, MeUpdateBody, httpwire.None]) (IdentityRow, error) {
	b := &c.Body
	if err := checkoutsOnce(b.Where); err != nil {
		return IdentityRow{}, err
	}
	p := &store.IdentityPatch{Where: whereOf(b.Where)}
	if b.Name != nil {
		if err := checkName(fieldName, *b.Name); err != nil {
			return IdentityRow{}, err
		}
		p.Name = new(ids.Name(*b.Name))
	}
	if b.Description != nil {
		p.Description = new(string(*b.Description))
	}
	if b.Paths != nil {
		p.Paths = new(textsAs[ids.WorkPath](*b.Paths))
	}
	if b.TTLMS != nil {
		d, err := ttl(*b.TTLMS)
		if err != nil {
			return IdentityRow{}, err
		}
		p.Lease = s.now().Add(d)
	}
	got, err := s.stores.Agents.Set(ctx, callerOf(ctx).ID, p)
	if errors.Is(err, store.ErrHandleRename) {
		return IdentityRow{}, refuse(codeInvalidBody, "a delegate's name is its handle, which no rename changes", errcode.FieldErrors{{Path: fieldName, Code: errcode.FieldEnum}})
	}
	if err != nil {
		return IdentityRow{}, err
	}
	return identityAnswer(&got), nil
}

func (s *Server) retire(ctx context.Context, _ httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
	return httpwire.None{}, s.stores.Agents.Retire(ctx, callerOf(ctx).ID)
}

func (s *Server) revoke(ctx context.Context, c httpwire.Call[DelegateParams, httpwire.None, httpwire.None, httpwire.None]) (RevokeAnswer, error) {
	got, err := s.stores.Agents.Revoke(ctx, callerOf(ctx).ID, ids.Name(c.Params.Label))
	if err != nil {
		return RevokeAnswer{}, err
	}
	out := RevokeAnswer{Ended: make([]IdentityRef, len(got.Ended)), Link: got.Link}
	for i, id := range got.Ended {
		out.Ended[i] = refOf(got.Names, id)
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

// Values lists every HoldFor, in the order the document does.
func (HoldFor) Values() []string { return []string{string(holdStop)} }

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
	Shown  *ids.MessageRef `json:"shown,omitempty"`
	Wake   string          `json:"wake"`
	Counts UnreadCounts    `json:"counts"`
	Block  bool            `json:"block"`
	Down   bool            `json:"down"`
}

func hookRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	return []httpwire.Endpoint{
		{
			Name: "lifecycle.report", Method: http.MethodPost, Path: "/lifecycle/report", Summary: "Report a session or turn boundary",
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
		bind("lifecycle.report", s.lifecycle),
		bind("events.hold", s.hold),
	}
}

func (s *Server) lifecycle(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, LifecycleBody, httpwire.None]) (LifecycleAnswer, error) {
	b := &c.Body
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
	h, err := s.stores.Hooks.Hold(ctx, callerOf(ctx).ID, c.Body.Last)
	if err != nil {
		return HoldAnswer{}, err
	}
	return HoldAnswer{Shown: h.Shown, Wake: h.Wake, Counts: unreadOf(h.Unread), Block: h.Block, Down: h.Down}, nil
}
