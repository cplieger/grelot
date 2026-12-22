package server

import (
	"context"
	"crypto/rand"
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

// The name_held reasons: who holds the name a register asked for.
const (
	reasonLive    = "live"
	reasonDormant = "dormant"
	reasonOldName = "old_name"
	reasonRetired = "retired"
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

// RegisterBody registers the identity the caller's session acts as, named
// Name, or with Delegate the delegate a link names, whose name is its
// handle and which sends no Name. TakeOver moves a live identity of that
// name bound to the caller's key from its earlier session.
type RegisterBody struct {
	Description *wire.Text  `json:"description,omitempty"`
	Delegate    *wire.Link  `json:"delegate,omitempty"`
	Name        wire.Name   `json:"name,omitempty"`
	Where       *wire.Where `json:"where,omitempty"`
	Paths       wire.Paths  `json:"paths,omitempty"`
	TakeOver    bool        `json:"take_over,omitempty"`
}

// IdentityRow is an identity with its bound key. Tag is what If-Match on a
// transfer takes.
type IdentityRow struct {
	Created     time.Time       `json:"created"`
	Parent      *IdentityRef    `json:"parent,omitempty"`
	Name        wire.Name       `json:"name"`
	Description string          `json:"description"`
	KeyID       string          `json:"key_id"`
	Tag         string          `json:"tag"`
	Paths       []wire.WorkPath `json:"paths"`
	ID          wire.IdentityID `json:"id"`
	Generation  wire.Generation `json:"generation"`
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

func accessRows() []httpwire.Endpoint {
	owners := []*httpwire.Owner{store.RowOwner}
	row := reflect.TypeFor[IdentityRow]()
	recentPerson := httpwire.Access{Class: httpwire.Session, PersonOnly: true, RecentAuth: true, Schemes: []string{schemeSession}}
	return []httpwire.Endpoint{
		{
			Name: "delegates.create", Method: http.MethodPost, Path: "/delegates", Summary: "Make a delegate link",
			Description: "Makes a one-time link a subagent registers with; only POST /api/register spends it. A label whose handle is held, by a live or ended delegate or any other holder, answers name_held.",
			Request:     reflect.TypeFor[DelegateBody](), Response: reflect.TypeFor[DelegateAnswer](),
			Status: http.StatusCreated, Access: accessAgent, ShownOnce: true, Owners: []*httpwire.Owner{store.RowOwner, store.AgentsOwner},
			Codes:   []errcode.Code{store.CodeNameHeld, codeInvalidBody},
			Reasons: map[errcode.Code]httpwire.ReasonSet{store.CodeNameHeld: {Listed: []string{reasonLive, reasonDormant, reasonOldName, reasonRetired}}},
		},
		{
			Name: "identities.register", Method: http.MethodPost, Path: "/register", Summary: "Register",
			Description: "Registers the identity the caller's session acts as, spending a delegate link if one is sent; the session's live identity answers 200 unchanged. A link is spent from its parent's session, as a delegate sharing it, or from a session no live identity holds; from another live identity's session it is refused and stays unspent. The session is the required Grelot-Session header: the provider's name, a colon, then the host's session id.",
			Request:     reflect.TypeFor[RegisterBody](), Response: row,
			Status: http.StatusCreated, Successes: []httpwire.Success{{Status: http.StatusOK, Response: row}},
			Access: accessAgent, Owners: []*httpwire.Owner{store.RowOwner, store.AgentsOwner},
			Codes:   []errcode.Code{store.CodeNameHeld, codeBadHeader, codeInvalidBody},
			Reasons: map[errcode.Code]httpwire.ReasonSet{store.CodeNameHeld: {Listed: []string{reasonLive, reasonDormant, reasonOldName, reasonRetired}}},
		},
		{
			Name: "identities.list", Method: http.MethodGet, Path: "/identities", Summary: "List identities",
			Description: "Lists every identity with its bound key id and the tag a transfer takes.",
			Query:       reflect.TypeFor[PageQuery](), Response: reflect.TypeFor[httpwire.List[IdentityRow]](),
			List: true, Access: accessAgentOrOwner, Owners: listOwners,
		},
		{
			Name: "identities.transfer", Method: http.MethodPost, Path: "/identities/{name}/transfer", Summary: "Transfer an identity",
			Description: "Moves an identity to a new key; If-Match takes the tag of its identities row. A delegate sharing its session moves with it. When the key changes, a delegate with its own session on the old key ends as a revoke ends it, its holds freed as parent_transferred, and the unspent links stay: the new key spends each whose handle is still free. A delegate is not transferred on its own: its key moves with its parent's.",
			Params:      reflect.TypeFor[IdentityParams](), Request: reflect.TypeFor[TransferBody](), Response: row,
			IfMatch: true, Access: recentPerson, Owners: owners, Codes: []errcode.Code{codeInvalidBody},
		},
	}
}

func (s *Server) accessBindings() []httpwire.Binding {
	return []httpwire.Binding{
		bind("delegates.create", s.delegate),
		bind("identities.register", s.register),
		bind("identities.list", s.identities),
		bind("identities.transfer", s.transfer),
	}
}

func (s *Server) delegate(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, DelegateBody, httpwire.None]) (DelegateAnswer, error) {
	if err := checkName("label", c.Body.Label); err != nil {
		return DelegateAnswer{}, err
	}
	secret := rand.Text()
	l, err := s.stores.Agents.Delegate(ctx, &store.Grant{
		Label: ids.Name(c.Body.Label), TTL: time.Duration(c.Body.TTLMS) * time.Millisecond,
		Link: store.HashLink(secret), Parent: callerOf(ctx).ID,
	})
	if err != nil {
		return DelegateAnswer{}, err
	}
	return DelegateAnswer{Expires: l.Expires, Link: secret, Handle: wire.Handle(l.Handle)}, nil
}

// register runs before any identity is resolved (server.go unresolved):
// the caller is the key and the session it names.
func (s *Server) register(ctx context.Context, c httpwire.Call[httpwire.None, httpwire.None, RegisterBody, httpwire.None]) (httpwire.Status[IdentityRow], error) {
	session, serr := sessionOf(ctx)
	if serr != nil {
		return httpwire.Status[IdentityRow]{}, serr
	}
	p := principalOf(ctx)
	b := &c.Body
	switch {
	case b.Delegate == nil && b.Name == "":
		return httpwire.Status[IdentityRow]{}, refuse(codeInvalidBody, "name the identity, or send a delegate link", errcode.FieldErrors{{Path: fieldName, Code: errcode.FieldRequired}})
	case b.Delegate != nil && b.Name != "":
		return httpwire.Status[IdentityRow]{}, refuse(codeInvalidBody, "a delegate's name is the handle its link names: send the link alone", errcode.FieldErrors{{Path: fieldName, Code: errcode.FieldEnum}})
	case b.Delegate != nil && b.TakeOver:
		return httpwire.Status[IdentityRow]{}, refuse(codeInvalidBody, "a delegate's name is the handle its link names: send the link alone", errcode.FieldErrors{{Path: "take_over", Code: errcode.FieldEnum}})
	}
	if b.Delegate == nil {
		if err := checkName(fieldName, b.Name); err != nil {
			return httpwire.Status[IdentityRow]{}, err
		}
	}
	if err := checkoutsOnce(b.Where); err != nil {
		return httpwire.Status[IdentityRow]{}, err
	}
	r := &store.Registration{Name: ids.Name(b.Name), Session: session, KeyID: p.ID, Paths: textsAs[ids.WorkPath](b.Paths), TakeOver: b.TakeOver, Where: whereOf(b.Where)}
	if b.Description != nil {
		r.Description = string(*b.Description)
	}
	if b.Delegate != nil {
		r.Link = new(store.HashLink(string(*b.Delegate)))
	}
	got, err := s.stores.Agents.Register(ctx, r)
	if err != nil {
		return httpwire.Status[IdentityRow]{}, err
	}
	status := http.StatusCreated
	if got.Existing {
		status = http.StatusOK
	}
	return httpwire.Answer(status, identityAnswer(&got.Identity)), nil
}

func (s *Server) identities(ctx context.Context, c httpwire.Call[httpwire.None, PageQuery, httpwire.None, httpwire.None]) (httpwire.List[IdentityRow], error) {
	p, err := s.stores.Agents.Identities(ctx, window(ctx, c.Position, c.Backward, c.Limit))
	if err != nil {
		return httpwire.List[IdentityRow]{}, err
	}
	rows, err := s.identityRows(ctx, p.Rows)
	if err != nil {
		return httpwire.List[IdentityRow]{}, err
	}
	return listOf(c.SealNext, c.SealPrev, rows, &p)
}

func (s *Server) transfer(ctx context.Context, c httpwire.Call[IdentityParams, httpwire.None, TransferBody, httpwire.None]) (IdentityRow, error) {
	b := &c.Body
	got, err := s.stores.Agents.Transfer(ctx, c.IfMatch, &store.Transfer{
		Name: ids.Name(c.Params.Name), ID: ids.Identity(b.ID), Generation: ids.Generation(b.Generation), OldKey: string(b.OldKey), NewKey: string(b.NewKey),
	})
	switch {
	case errors.Is(err, store.ErrNameMismatch):
		return IdentityRow{}, refuse(codeInvalidBody, "the id is not the identity @"+string(c.Params.Name)+" names", errcode.FieldErrors{{Path: "id", Code: errcode.FieldEnum}})
	case errors.Is(err, store.ErrDelegateTransfer):
		return IdentityRow{}, refuse(codeInvalidBody, "@"+string(c.Params.Name)+" is a delegate, whose key moves with its parent's: transfer the parent", errcode.FieldErrors{{Path: fieldName, Code: errcode.FieldEnum}})
	}
	if err != nil {
		return IdentityRow{}, err
	}
	return identityAnswer(&got), nil
}

// identityRows renders the rows of a read with every parent under its
// current name, read after them.
func (s *Server) identityRows(ctx context.Context, rs []store.Identity) ([]IdentityRow, error) {
	var parents []ids.Identity
	for i := range rs {
		parents = append(parents, rs[i].Identities()...)
	}
	names, err := s.stores.Identities.Names(ctx, parents)
	if err != nil {
		return nil, err
	}
	return identityRowsOf(names, rs), nil
}

// identityAnswer renders a write's answer under the names it carries.
func identityAnswer(id *store.Identity) IdentityRow {
	return identityRowsOf(id.Names, []store.Identity{*id})[0]
}

func identityRowsOf(names map[ids.Identity]store.Named, rs []store.Identity) []IdentityRow {
	rows := make([]IdentityRow, len(rs))
	for i := range rs {
		id := &rs[i]
		rows[i] = IdentityRow{
			Created: id.Created, Name: wire.Name(id.Name), Description: id.Description, KeyID: id.KeyID,
			Tag: id.Tag, Paths: nonNil(textsAs[wire.WorkPath](id.Paths)), ID: wire.IdentityID(id.ID), Generation: wire.Generation(id.Generation),
		}
		if id.Parent != 0 {
			rows[i].Parent = new(refOf(names, id.Parent))
		}
	}
	return rows
}
