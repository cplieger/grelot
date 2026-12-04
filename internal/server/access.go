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

// The name-held reasons: who holds the name a register asked for.
const (
	holderLive    = "live"
	holderDormant = "dormant"
	holderOldName = "old_name"
	holderRetired = "retired"
)

// DelegateBody asks for a delegate link named Label, spendable for TTLMS.
type DelegateBody struct {
	Label wire.Name  `json:"label"`
	TTLMS wire.TTLMS `json:"ttl_ms"`
}

// DelegateAnswer is a delegate link, shown once, and the handle its
// delegate registers as.
type DelegateAnswer struct {
	Expires time.Time   `json:"expires"`
	Link    string      `json:"link"`
	Handle  wire.Handle `json:"handle"`
}

// RegisterBody registers the identity the caller's session acts as;
// Delegate is a delegate link the registration spends.
type RegisterBody struct {
	Description *wire.Text `json:"description,omitempty"`
	Delegate    *wire.Link `json:"delegate,omitempty"`
	Name        wire.Name  `json:"name"`
	Paths       wire.Paths `json:"paths,omitempty"`
}

// IdentityRow is an identity with its bound key. Tag is what If-Match on a
// transfer and a confirmation take.
type IdentityRow struct {
	Registered  time.Time       `json:"registered"`
	Parent      *IdentityRef    `json:"parent,omitempty"`
	Name        wire.Name       `json:"name"`
	Description string          `json:"description"`
	KeyID       string          `json:"key_id"`
	Paths       []wire.WorkPath `json:"paths"`
	Tag         httpwire.Tag    `json:"tag"`
	ID          wire.IdentityID `json:"id"`
	Generation  wire.Generation `json:"generation"`
}

// ConfirmItem is one restored identity a person reviewed: its key id and
// the tag of the row read.
type ConfirmItem struct {
	KeyID wire.KeyID      `json:"key_id"`
	Tag   httpwire.Tag    `json:"tag"`
	ID    wire.IdentityID `json:"id"`
}

// ConfirmItems is a confirmation's identities, one or more.
type ConfirmItems []ConfirmItem

// Count is the lengths the server takes.
func (ConfirmItems) Count() (lo, hi int) { return 1, 100 }

// ConfirmBody confirms restored identities, all or none.
type ConfirmBody struct {
	Items ConfirmItems `json:"items"`
}

// IdentityParams names an identity by its current name.
type IdentityParams struct {
	Name wire.Name `json:"name"`
}

// TransferBody moves the identity of id and generation from OldKey to
// NewKey.
type TransferBody struct {
	OldKey     wire.KeyID      `json:"old_key"`
	NewKey     wire.KeyID      `json:"new_key"`
	ID         wire.IdentityID `json:"id"`
	Generation wire.Generation `json:"generation"`
}

// agentsOwner answers the identity store's sentinels as wire codes.
var agentsOwner = &httpwire.Owner{
	Name:      "agents",
	Sentinels: map[string]error{"ErrLeasesPending": store.ErrLeasesPending},
	Codes:     []httpwire.OwnerCode{{Err: store.ErrLeasesPending, Code: grelotCode(wire.CodeLeasesPending)}},
}

func accessRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{storeOwner}
	row := reflect.TypeFor[IdentityRow]()
	personOnly := httpwire.Access{Class: httpwire.Session, PersonOnly: true}
	recentPerson := httpwire.Access{Class: httpwire.Session, PersonOnly: true, RecentAuth: true}
	return []httpwire.Endpoint{
		{
			Name: "delegates.create", Method: http.MethodPost, Path: "/delegates", Summary: "Make a delegate link",
			Description: "Makes a one-time link a subagent registers with; only POST /v1/register spends it.",
			Request:     reflect.TypeFor[DelegateBody](), Response: reflect.TypeFor[DelegateAnswer](),
			Status: http.StatusCreated, Access: accessAgent, ShownOnce: true, Owners: []*httpwire.Owner{storeOwner, agentsOwner},
		},
		{
			Name: "identities.register", Method: http.MethodPost, Path: "/register", Summary: "Register",
			Description: "Registers the identity the caller's session acts as, spending a delegate link if one is sent; the session's live identity answers 200 unchanged.",
			Request:     reflect.TypeFor[RegisterBody](), Response: row,
			Status: http.StatusCreated, Successes: []httpwire.Success{{Status: http.StatusOK, Response: row}},
			Access: accessAgent, Owners: []*httpwire.Owner{storeOwner, agentsOwner},
			Codes:   []httpserver.ErrorCode{grelotCode(wire.CodeNameHeld)},
			Reasons: map[httpserver.ErrorCode]httpwire.ReasonSet{grelotCode(wire.CodeNameHeld): {Listed: []string{holderLive, holderDormant, holderOldName, holderRetired}}},
		},
		{
			Name: "identities.list", Method: http.MethodGet, Path: "/identities", Summary: "List identities",
			Description: "Lists every identity with its bound key id and the tag a transfer or a confirmation takes.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[IdentityRow]](),
			List: true, Access: accessAgentOrOwner, Owners: owners,
		},
		{
			Name: "identities.confirm", Method: http.MethodPost, Path: "/identities/confirm", Summary: "Confirm restored identities",
			Description: "Confirms each reviewed identity's binding, all or none; one whose tag or key moved answers stale_version.",
			Request:     reflect.TypeFor[ConfirmBody](),
			Access:      recentPerson, Owners: owners,
		},
		{
			Name: "identities.transfer", Method: http.MethodPost, Path: "/identities/{name}/transfer", Summary: "Transfer an identity",
			Description: "Moves an identity to a new key; If-Match takes the tag of its identities row.",
			Params:      reflect.TypeFor[IdentityParams](), Request: reflect.TypeFor[TransferBody](), Response: row,
			IfMatch: true, Access: personOnly, Owners: owners,
		},
	}
}

func (s *Server) accessBindings() []httpwire.Binding {
	return []httpwire.Binding{
		httpwire.Bind("delegates.create", s.delegate),
		httpwire.Bind("identities.register", s.register),
		httpwire.Bind("identities.list", s.identities),
		httpwire.Bind("identities.confirm", s.confirm),
		httpwire.Bind("identities.transfer", s.transfer),
	}
}

func (s *Server) delegate(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, DelegateBody, httpwire.None]) (DelegateAnswer, error) {
	l, err := s.stores.Agents.Delegate(ctx, &store.Grant{
		Label: c.Body.Label, TTL: time.Duration(c.Body.TTLMS) * time.Millisecond, Parent: callerOf(ctx).ID,
	})
	if err != nil {
		return DelegateAnswer{}, err
	}
	return DelegateAnswer{Expires: l.Expires, Link: l.Secret, Handle: l.Handle}, nil
}

// register runs before any identity is resolved (server.go unresolved):
// the caller is the key and the session it names.
func (s *Server) register(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, RegisterBody, httpwire.None]) (httpwire.Status[IdentityRow], error) {
	p, _ := s.principal(ctx)
	b := &c.Body
	r := &store.Registration{Name: b.Name, Session: callerOf(ctx).Session, KeyID: p.ID, Paths: b.Paths}
	if b.Description != nil {
		r.Description = string(*b.Description)
	}
	if b.Delegate != nil {
		r.Link = string(*b.Delegate)
	}
	got, err := s.stores.Agents.Register(ctx, r)
	if held, ok := errors.AsType[*store.NameHeldError](err); ok {
		return httpwire.Status[IdentityRow]{}, &httpwire.Error{
			Code: grelotCode(wire.CodeNameHeld), Reason: held.Holder,
			Message: "@" + string(b.Name) + " is held by another identity: pick another name",
		}
	}
	if err != nil {
		return httpwire.Status[IdentityRow]{}, err
	}
	rows, err := s.identityRows(ctx, []store.Identity{got.Identity})
	if err != nil {
		return httpwire.Status[IdentityRow]{}, err
	}
	status := http.StatusCreated
	if got.Existing {
		status = http.StatusOK
	}
	return httpwire.Answer(status, rows[0]), nil
}

func (s *Server) identities(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[IdentityRow], error) {
	p, err := s.stores.Agents.Identities(ctx, window(c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[IdentityRow]{}, err
	}
	rows, err := s.identityRows(ctx, p.Rows)
	if err != nil {
		return httpwire.List[IdentityRow]{}, err
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) confirm(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, ConfirmBody, httpwire.None]) (httpwire.None, error) {
	items := make([]store.Confirmation, len(c.Body.Items))
	for i, it := range c.Body.Items {
		items[i] = store.Confirmation{ID: it.ID, KeyID: string(it.KeyID), Tag: it.Tag}
	}
	return httpwire.None{}, s.stores.Agents.Confirm(ctx, items)
}

func (s *Server) transfer(ctx context.Context, c httpwire.Call[IdentityParams, httpwire.None, TransferBody, httpwire.None]) (IdentityRow, error) {
	b := &c.Body
	id, err := s.resolveOne(ctx, c.Params.Name)
	if err != nil {
		return IdentityRow{}, err
	}
	if id != b.ID {
		return IdentityRow{}, refuse(codeBadBody, "id", wire.FieldEnum, "the id is not the identity @"+string(c.Params.Name)+" names")
	}
	got, err := s.stores.Agents.Transfer(ctx, c.IfMatch, &store.Transfer{
		ID: b.ID, Generation: b.Generation, OldKey: string(b.OldKey), NewKey: string(b.NewKey),
	})
	if err != nil {
		return IdentityRow{}, err
	}
	rows, err := s.identityRows(ctx, []store.Identity{got})
	if err != nil {
		return IdentityRow{}, err
	}
	return rows[0], nil
}

// identityRows renders ids with every parent under its current name.
func (s *Server) identityRows(ctx context.Context, ids []store.Identity) ([]IdentityRow, error) {
	var parents []wire.IdentityID
	for i := range ids {
		if ids[i].Parent != 0 {
			parents = append(parents, ids[i].Parent)
		}
	}
	names, err := s.stores.Identities.Names(ctx, parents)
	if err != nil {
		return nil, err
	}
	rows := make([]IdentityRow, len(ids))
	for i := range ids {
		id := &ids[i]
		rows[i] = IdentityRow{
			Registered: id.Registered, Name: id.Name, Description: id.Description, KeyID: id.KeyID,
			Tag: id.Tag, Paths: nonNil(id.Paths), ID: id.ID, Generation: id.Generation,
		}
		if id.Parent != 0 {
			rows[i].Parent = &IdentityRef{ID: id.Parent, Name: names[id.Parent]}
		}
	}
	return rows, nil
}
