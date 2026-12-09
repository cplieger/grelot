package server

import (
	"context"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// IdentityRef names an identity on the wire: its id, and its current name
// read at answer time. Registered is false for a retired identity's
// tombstone; Name is absent for an identity with no row left.
type IdentityRef struct {
	Name       wire.Name       `json:"name,omitempty"`
	ID         wire.IdentityID `json:"id"`
	Registered bool            `json:"registered"`
}

// Presence is whether a previous holder is live, dormant or retired.
type Presence string

// The presences: retired is a tombstone, or an id nothing holds.
const (
	PresenceLive    Presence = "live"
	PresenceDormant Presence = "dormant"
	PresenceRetired Presence = "retired"
)

// PreviousHolder is a task's last owner or a released reservation's last
// holder: the identity under its current name, with its presence and, for
// a dormant one, its lease end.
type PreviousHolder struct {
	DormantSince *time.Time      `json:"dormant_since,omitempty"`
	Name         wire.Name       `json:"name,omitempty"`
	Presence     Presence        `json:"presence"`
	ID           wire.IdentityID `json:"id"`
	Registered   bool            `json:"registered"`
}

// previousOf renders id as names holds it, with its presence.
func previousOf(names map[wire.IdentityID]store.Named, id wire.IdentityID) PreviousHolder {
	n, ok := names[id]
	p := PreviousHolder{ID: id, Name: n.Name, Registered: n.Registered, Presence: PresenceLive}
	switch {
	case !ok || !n.Registered:
		p.Presence = PresenceRetired
	case !n.DormantSince.IsZero():
		p.Presence, p.DormantSince = PresenceDormant, new(n.DormantSince)
	}
	return p
}

// The access classes of design 5, as httpwire's classes: agent is a key
// with the agent scope, agent-or-owner that or a person's session.
var (
	accessAgent        = httpwire.Access{Class: httpwire.Key, Scope: scopeAgent}
	accessAgentOrOwner = httpwire.Access{Class: httpwire.Scoped, Scope: scopeAgent}
)

// scopeAgent is the one scope a machine key carries.
const scopeAgent = "agent"

// storeOwner answers the store's sentinels as wire codes.
var storeOwner = &httpwire.Owner{
	Name: "store",
	Sentinels: map[string]error{
		"ErrNotFound": store.ErrNotFound,
		"ErrStale":    store.ErrStale,
		"ErrNotDraft": store.ErrNotDraft,
	},
	Codes: []httpwire.OwnerCode{
		{Err: store.ErrNotFound, Code: codeNotFound},
		{Err: store.ErrStale, Code: codeStale},
		{Err: store.ErrNotDraft, Code: codeBadBody},
	},
}

// grelotCode is c as httpwire's slots hold it.
func grelotCode(c errcode.Code) httpserver.ErrorCode { return httpserver.ErrorCode(c) }

// refuse answers a refusal with code c naming one field.
func refuse(c httpserver.ErrorCode, field, fieldCode, msg string) *httpwire.Error {
	return &httpwire.Error{Code: c, Message: msg, Fields: []httpwire.FieldError{{Path: field, Code: fieldCode, Message: msg}}}
}

// refs renders ids as IdentityRefs under their current names.
func (s *Server) refs(ctx context.Context, ids ...wire.IdentityID) ([]IdentityRef, error) {
	names, err := s.stores.Identities.Names(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]IdentityRef, len(ids))
	for i, id := range ids {
		out[i] = refOf(names, id)
	}
	return out, nil
}

// refOf renders id under the name names holds for it.
func refOf(names map[wire.IdentityID]store.Named, id wire.IdentityID) IdentityRef {
	n := names[id]
	return IdentityRef{ID: id, Name: n.Name, Registered: n.Registered}
}
