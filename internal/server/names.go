//go:build linux

package server

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

func nameRows() []row {
	return []row{
		answers(row{
			session: true,
			agents:  true, Name: "agents.register", Method: http.MethodPost, Path: "/register", Summary: "Make a session known under a name",
			Description: explained("The same session is the same agent again, with all that waits for it. So is another session on the same machine, once nothing can wake the first one and it was silent for ten minutes. A name that has ended comes back on its machine, for as long as the settings of the server say. Sent twice it changes nothing more.",
				"`name`: a new one, or the one to come back to.",
				"`description`: what the agent does, in one line of at most 280 characters. Only a new name needs it.",
				"`environment`: a word for where the agent runs on its machine, the same for all in one container.",
				"`system`: the operating system of its machine, as linux.",
				"`paths`: where it works. Each has its `path`, a word for the working copy there (`copy`), and where its repository comes from (`repository`), so that a second repository of one name is refused. They stay as they were when the list is left out.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.HasName, store.NameTaken, store.NameWaits, store.RepositoryTaken},
		}, (*Server).register),
		answers(row{
			agents: true, Name: "me.get", Method: http.MethodGet, Path: "/me", Summary: "Read who one is",
			Description: "Gives the agent that calls, with its paths and all that it follows.",
		}, func(_ *Server, _ context.Context, me *caller, _ call[none, none, none]) (wire.Me, error) {
			return wire.Me{Agent: agentOf(&me.as)}, nil
		}),
		answers(row{
			agents: true, Name: "me.change", Method: http.MethodPost, Path: "/me/change", Summary: "Change what one says about oneself",
			Description: explained("The name of before leads to the agent for a day. Sent twice it changes nothing more.",
				"`name`, `description`, `paths` with their `path`, `copy` and `repository`: as for agents.register. What is left out stays as it was.",
			),
			Codes: []errcode.Code{httpwire.CodeInvalidBody, store.NameTaken, store.NameWaits, store.RepositoryTaken},
		}, (*Server).changeMe),
		once(row{
			nameless: true,
			agents:   true, Name: "me.leave", Method: http.MethodPost, Path: "/me/leave", Summary: "End one's name",
			Description: explained("Ends the name of the agent at once, as a long time without a sign of life does: nobody has its work any more, its watcher stops, and it can come back for as long as the settings of the server say. Without a name it does nothing. Send it with an Idempotency-Key.",
				"`name`, `until`: the name, left out without one, and until when its agent can come back to it.",
				"`free`: the open work and the documents that nobody has now.",
			),
		}, (*Server).leave),
		answers(row{
			helpers: true, nameless: true,
			Name: "agents.list", Method: http.MethodGet, Path: "/agents", List: true, Summary: "List the agents",
			Description: explained("Lists the agents that are there, by name. One asked for by name is given also when its name has ended, while it can come back. A session without a name can ask too.",
				"`name`: the one agent that has it, or had it until a while ago.",
				"`path`: those that work there or follow it, or something above or below it.",
				"`here`: those on the same machine.",
				"`ended`: the names that have ended and that their agents can still come back to, in a list of all.",
			),
			Codes: []errcode.Code{httpwire.CodeBadQuery},
		}, (*Server).agents),
	}
}

func (s *Server) register(ctx context.Context, me *caller, c call[none, none, wire.Register]) (wire.Me, error) {
	b := c.Body
	a, err := s.store.Register(ctx, me.on, store.Details{
		Name: string(b.Name), Description: string(b.Description), Environment: string(b.Environment), System: string(b.System), Paths: placesOf(b.Paths),
	})
	if err != nil {
		return wire.Me{}, err
	}
	me.as = a
	s.sessions.back(me.on, a.ID)
	s.sessions.anew(me.on)
	s.tools.look()
	path, names, err := s.store.Beside(ctx, a.ID)
	return wire.Me{Agent: agentOf(&a), Beside: names, BesideAt: path}, err
}

// leave keeps its answer in the save that ends the name: sent again, it ends no name that the session has taken since.
func (s *Server) leave(ctx context.Context, me *caller, _ call[none, none, none]) (out wire.Gone, err error) {
	err = s.store.Leave(ctx, me.on, func(ctx context.Context, tx *sqlitestore.Tx, g store.Gone) error {
		out = wire.Gone{Name: g.Name, Until: moment(g.Until), Free: numbersOf(g.Free)}
		return storewire.Keep(ctx, tx, out, nil)
	})
	if err == nil && out.Name != "" {
		s.sessions.end(me.on)
		s.tools.look()
	}
	return out, err
}

func (s *Server) changeMe(ctx context.Context, me *caller, c call[none, none, wire.ChangeMe]) (wire.Me, error) {
	b := c.Body
	a, err := s.store.Set(ctx, me.as.ID, store.Details{Name: string(b.Name), Description: string(b.Description), Paths: placesOf(b.Paths)})
	return wire.Me{Agent: agentOf(&a)}, err
}

type (
	agentsQuery struct {
		httpwire.Page
		wire.AgentsQuery
	}
	agentsPage struct {
		wire.Answer
		httpwire.List[wire.Agent]
		Ended []string `json:"ended,omitempty"`
	}
)

func (s *Server) agents(ctx context.Context, me *caller, c call[none, agentsQuery, none]) (agentsPage, error) {
	at, back, err := c.OpenCursor(me.bind())
	if err != nil {
		return agentsPage{}, err
	}
	q := c.Query
	all, err := s.store.Who(ctx, me.as.ID, store.Filter{Name: string(q.Name), Path: string(q.Path), Here: q.Here, Machine: me.on.Machine})
	if err != nil {
		return agentsPage{}, err
	}
	begin, _ := slices.BinarySearchFunc(all, string(at), func(a store.Agent, name string) int { return strings.Compare(a.Name, name) })
	switch {
	case back:
		begin = max(0, begin-c.Limit)
	case len(at) > 0 && begin < len(all) && all[begin].Name == string(at):
		begin++
	}
	page := agentsPage{Total: int64(len(all)), Offset: int64(begin)}
	if q.AgentsQuery == (wire.AgentsQuery{}) {
		if page.Ended, err = s.store.Waiting(ctx); err != nil {
			return page, err
		}
	}
	for i := range all[begin:min(begin+c.Limit, len(all))] {
		page.Items = append(page.Items, agentOf(&all[begin+i]))
	}
	return page, seal(&c, &page.List, string(at), func(a wire.Agent) string { return a.Name })
}

// seal gives a page the cursors to the one before and the one behind it. from is where
// it began, for a page with nothing on it.
func seal[P, Q, T any](c *call[P, Q, none], l *httpwire.List[T], from string, at func(T) string) (err error) {
	first, last := from, from
	if n := len(l.Items); n > 0 {
		first, last = at(l.Items[0]), at(l.Items[n-1])
	}
	if l.Offset > 0 {
		l.PrevCursor, err = c.SealPrev([]byte(first))
	}
	if err == nil && l.Offset+int64(len(l.Items)) < l.Total {
		l.NextCursor, err = c.SealNext([]byte(last))
	}
	return err
}

func placesOf(all wire.Places) []store.Place {
	if all == nil {
		return nil
	}
	out := make([]store.Place, len(all))
	for i, p := range all {
		out[i] = store.Place{Path: string(p.Path), Copy: string(p.Copy), Repository: string(p.Repository)}
	}
	return out
}

func agentOf(a *store.Agent) wire.Agent {
	out := wire.Agent{
		RegisteredAt: a.Registered, IdleSince: moment(a.Idle), EndedAt: moment(a.Ended),
		Name: a.Name, Description: a.Description, Machine: a.Machine, Tool: a.Tool, System: a.System, OtherCopy: a.OtherCopy,
		Paths: a.Paths, Follows: spotsOf(a), SameCopy: a.SameCopy, Here: a.Here, SameEnvironment: a.SameEnvironment,
	}
	for i := range a.Work {
		w := &a.Work[i]
		out.Work = append(out.Work, wire.Work{ID: wire.Number(w.ID), Title: w.Title, State: wire.State(w.State), Since: moment(w.Since)})
	}
	if !a.Ended.IsZero() {
		out.Until = moment(a.Ends)
	}
	return out
}

func spotsOf(a *store.Agent) []wire.Spot {
	all := make([]wire.Spot, 0, len(a.Follows)+len(a.FollowsItem))
	for _, p := range a.Follows {
		all = append(all, wire.Spot{Path: wire.Path(p)})
	}
	for _, id := range a.FollowsItem {
		all = append(all, wire.Spot{Item: wire.Number(id)})
	}
	return all
}
