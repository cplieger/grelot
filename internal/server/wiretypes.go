package server

import (
	"context"
	"strconv"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// IdentityRef names an identity on the wire: its id, and its current name
// read at answer time. Registered is false for a retired identity's
// tombstone, whose Retired says why it ended; Name is absent for an
// identity with no row left.
type IdentityRef struct {
	Retired    *store.FreedReason `json:"retired,omitempty"`
	Name       wire.Name          `json:"name,omitempty"`
	ID         wire.IdentityID    `json:"id"`
	Registered bool               `json:"registered"`
}

// Presence is whether a previous holder is live, dormant or retired.
type Presence string

// The presences: retired is a tombstone, or an id nothing holds.
const (
	PresenceLive    Presence = "live"
	PresenceDormant Presence = "dormant"
	PresenceRetired Presence = "retired"
)

// Values is the Presence values the server takes, in document order.
func (Presence) Values() []string {
	return []string{string(PresenceLive), string(PresenceDormant), string(PresenceRetired)}
}

// PreviousHolder is a task's last owner or a released reservation's last
// holder: the identity under its current name, with its presence and, for
// a dormant one, its lease end, or for a retired one why it ended.
type PreviousHolder struct {
	DormantSince *time.Time         `json:"dormant_since,omitempty"`
	Retired      *store.FreedReason `json:"retired,omitempty"`
	Name         wire.Name          `json:"name,omitempty"`
	Presence     Presence           `json:"presence"`
	ID           wire.IdentityID    `json:"id"`
	Registered   bool               `json:"registered"`
}

// previousOf renders id as names holds it, with its presence.
func previousOf(names map[ids.Identity]store.Named, id ids.Identity) PreviousHolder {
	n, ok := names[id]
	p := PreviousHolder{ID: wire.IdentityID(id), Name: wire.Name(n.Name), Registered: n.Registered, Presence: PresenceLive, Retired: retiredOf(&n)}
	switch {
	case !ok || !n.Registered:
		p.Presence = PresenceRetired
	case !n.DormantSince.IsZero():
		p.Presence, p.DormantSince = PresenceDormant, new(n.DormantSince)
	}
	return p
}

// grelot's access classes, as httpwire's classes: agent is a key
// with the agent scope, agent-or-owner that or a person's session.
var (
	accessAgent        = httpwire.Access{Class: httpwire.Key, Scope: scopeAgent, Schemes: []string{schemeKey}}
	accessAgentOrOwner = httpwire.Access{Class: httpwire.Scoped, Scope: scopeAgent, Schemes: []string{schemeSession, schemeKey}}
)

// scopeAgent is the one scope a machine key carries.
const scopeAgent = "agent"

// refuse answers a refusal with code c and message msg naming fields; a
// refusal of the request as a whole passes none.
func refuse(c errcode.Code, msg string, fields errcode.FieldErrors) *httpwire.Error {
	return &httpwire.Error{Code: c, Message: msg, Fields: fields}
}

// checkName refuses n, the request member at path, unless it is an
// identity's own name.
func checkName(path string, n wire.Name) error {
	if rule.ValidName(string(n)) {
		return nil
	}
	return refuse(codeInvalidBody, "a name is 2 to 48 lowercase letters, digits and dashes, starting with a letter or a digit", errcode.FieldErrors{{Path: path, Code: errcode.FieldPattern}})
}

// The request members the handlers' own refusals name most.
const (
	fieldName = "name"
	fieldPath = "path"
)

// sentAndCleared refuses an update body that sends a field and names it
// in clear.
func sentAndCleared() *httpwire.Error {
	return refuse(codeInvalidBody, "a field is either sent or named in clear, not both", errcode.FieldErrors{{Path: "clear", Code: errcode.FieldDuplicate}})
}

// refs renders who as IdentityRefs under their current names.
func (s *Server) refs(ctx context.Context, who ...ids.Identity) ([]IdentityRef, error) {
	names, err := s.stores.Identities.Names(ctx, who)
	if err != nil {
		return nil, err
	}
	out := make([]IdentityRef, len(who))
	for i, id := range who {
		out[i] = refOf(names, id)
	}
	return out, nil
}

// refOf renders id under the name names holds for it.
func refOf(names map[ids.Identity]store.Named, id ids.Identity) IdentityRef {
	n := names[id]
	return IdentityRef{ID: wire.IdentityID(id), Name: wire.Name(n.Name), Registered: n.Registered, Retired: retiredOf(&n)}
}

func retiredOf(n *store.Named) *store.FreedReason {
	if n.Retired == "" {
		return nil
	}
	return new(n.Retired)
}

// idsAs converts each id of s to To; a nil s stays nil.
func idsAs[To, From ~int64](s []From) []To {
	if s == nil {
		return nil
	}
	out := make([]To, len(s))
	for i, v := range s {
		out[i] = To(v)
	}
	return out
}

// textsAs converts each value of s to To; a nil s stays nil.
func textsAs[To, From ~string](s []From) []To {
	if s == nil {
		return nil
	}
	out := make([]To, len(s))
	for i, v := range s {
		out[i] = To(v)
	}
	return out
}

// checkoutsOnce refuses a where naming one repo's checkout twice.
func checkoutsOnce(w *wire.Where) error {
	if w == nil {
		return nil
	}
	seen := make(map[wire.WorkPath]bool, len(w.Checkouts))
	for i, c := range w.Checkouts {
		if seen[c.Repo] {
			return refuse(codeInvalidBody, "a session names each repo's checkout once", errcode.FieldErrors{{Path: "where.checkouts[" + strconv.Itoa(i) + "].repo", Code: errcode.FieldDuplicate}})
		}
		seen[c.Repo] = true
	}
	return nil
}

// whereOf is w as the store records it.
func whereOf(w *wire.Where) *store.Where {
	if w == nil {
		return nil
	}
	out := &store.Where{Machine: string(w.Machine), Environment: string(w.Environment), Checkouts: make([]store.Checkout, len(w.Checkouts))}
	for i, c := range w.Checkouts {
		out.Checkouts[i] = store.Checkout{Repo: ids.WorkPath(c.Repo), ID: string(c.ID), Remote: string(c.Remote)}
	}
	return out
}
