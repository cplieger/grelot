//go:build !windows

package server

import (
	"net/http"
	"time"

	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// who is GET /v1/agents: every live agent, with all=1 the dormant ones
// too, narrowed by the filters, which combine with AND, by name. A session
// with no identity, no Grelot-Session at all, or @user sees every
// relation as unknown.
func (s *Server) who(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	q, err := queryParams[wire.AgentsQuery](r)
	if err != nil {
		return 0, nil, err
	}
	p := pagingOf(r)
	wq := store.WhoQuery{
		Path: string(q.Path), Repo: q.Repo, Holds: string(q.Holds), Queued: string(q.Queued), Text: q.Q,
		ReadAs: p.readAs, After: string(p.after), Limit: p.limit,
	}
	var online bool
	for _, f := range []struct {
		dst  *bool
		v    wire.Flag
		name string
	}{{&online, q.Online, "online"}, {&wq.Here, q.Here, "here"}, {&wq.All, q.All, "all"}} {
		if *f.dst, err = flag(f.v, f.name); err != nil {
			return 0, nil, err
		}
	}
	now := s.now()
	isOnline := s.onlineAt(now)
	if online {
		wq.Online = isOnline
	}
	got, err := s.store.Who(r.Context(), c, &wq)
	if err != nil {
		return 0, nil, err
	}
	out := wire.Agents{List: wire.List[wire.Agent]{Items: make([]wire.Agent, 0, len(got.Items)), Total: got.Total}}
	for i := range got.Items {
		out.Items = append(out.Items, whoOut(&got.Items[i], isOnline, now))
	}
	if n := len(got.Items); n > 0 {
		out.NextCursor, err = s.next(r, got.More, got.ReadAs, []byte(got.Items[n-1].Name))
	}
	return http.StatusOK, out, err
}

// agent is GET /v1/agents/{name}: the live or dormant agent of that name,
// as one item of who, or a live delegate as who nests it.
func (s *Server) agent(r *http.Request, c store.Caller, _ store.Keyed) (status int, body any, err error) {
	p, err := pathParams[wire.AgentParams](r)
	if err != nil {
		return 0, nil, err
	}
	got, err := s.store.Agent(r.Context(), c, p.Name)
	if err != nil {
		return 0, nil, err
	}
	now := s.now()
	return http.StatusOK, whoOut(&got, s.onlineAt(now), now), nil
}

func whoOut(p *store.Peer, online func(*store.Identity) bool, now time.Time) wire.Agent {
	e := wire.Agent{
		Expires: p.Expires.UTC(), RegisteredAt: p.RegisteredAt.UTC(), LastSeen: p.LastSeen.UTC(), DormantSince: p.DormantSince.UTC(),
		Name: p.Name, Description: p.Description, State: wire.AgentState(p.State), Host: p.Host, OS: p.OS, Arch: p.Arch,
		Provider: p.Provider, Relation: p.Relation, Paths: nonNil(p.Paths), Follows: nonNil(p.Follows),
		Reservations: []wire.AgentReservation{}, Queued: []wire.AgentQueued{}, Delegates: []wire.AgentDelegate{},
		Online: p.State == stateLive && online(&p.Identity),
	}
	for _, v := range p.Reservations {
		e.Reservations = append(e.Reservations, wire.AgentReservation{Expires: v.Expires.UTC(), Path: v.Path, Queue: v.Queue})
	}
	for _, v := range p.Queued {
		e.Queued = append(e.Queued, wire.AgentQueued{Path: v.Path, Place: v.Place})
	}
	for i := range p.Delegates {
		d := &p.Delegates[i]
		e.Delegates = append(e.Delegates, wire.AgentDelegate{
			LastSeen: d.LastSeen.UTC(), Name: d.Name, Description: d.Description, Online: delegateOnline(&d.Identity, now),
		})
	}
	return e
}

// flag reads the query parameter name, a wire.Flag.
func flag(v wire.Flag, name string) (bool, error) {
	switch v {
	case "", wire.FlagOff:
		return false, nil
	case wire.FlagOn:
		return true, nil
	}
	return false, fieldRefusal(name+" must be 1 or 0",
		wire.FieldError{Field: name, Code: wire.FieldOneOf, Allowed: []string{string(wire.FlagOff), string(wire.FlagOn)}})
}
