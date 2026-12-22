package server

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/store"
)

// meFake is fakeAgents' state for the identity's own rows: cyd (5) is
// dormant, bound to k1 and s-cyd; holds names the identities that own an
// open task or hold a reservation; links the unspent links by label;
// delegates each parent's delegates by label; sets and retired record
// the writes, and acting the binding each read of Me ran under.
type meFake struct {
	dormant   map[binding]store.Identity
	holds     map[ids.Identity]bool
	links     map[ids.Name]bool
	delegates map[ids.Identity]map[ids.Name]ids.Identity
	sets      []store.IdentityPatch
	revived   []store.Revival
	retired   []ids.Identity
	acting    []store.Acting
}

func newMeFake() meFake {
	return meFake{
		dormant: map[binding]store.Identity{{"k1", "test:s-cyd"}: {
			ID: 5, Name: "cyd", KeyID: "k1", Generation: 1, Tag: testTag(1), Created: time.Unix(0, 0).UTC(),
		}},
		holds:     map[ids.Identity]bool{},
		links:     map[ids.Name]bool{"spare": true},
		delegates: map[ids.Identity]map[ids.Name]ids.Identity{2: {"review": 6}},
	}
}

// meProc is the CLI process the take-over hint names ada by.
const meProc = "proc-ada"

func (f *fakeAgents) Revive(_ context.Context, r *store.Revival) (store.Revived, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.me.revived = append(f.me.revived, *r)
	if id, ok := f.ids.acts[binding{r.KeyID, r.Session}]; ok && r.Name == "" {
		return store.Revived{Identity: f.answer(f.rowOf(id))}, nil
	}
	for b, id := range f.me.dormant {
		if (r.Name == "" && b == binding{r.KeyID, r.Session}) || (r.Name != "" && id.Name == r.Name) {
			if h, held := f.held[id.Name]; held && h == reasonLive {
				return store.Revived{}, &store.NameHeldError{Name: id.Name, Reason: h}
			}
			delete(f.me.dormant, b)
			f.rows = append(f.rows, id)
			f.ids.names[id.ID] = id.Name
			f.ids.acts[binding{r.KeyID, r.Session}] = id.ID
			return store.Revived{Identity: f.answer(id), Unread: store.Unread{Wake: 2, Quiet: 1}, Moved: b.session != r.Session}, nil
		}
	}
	return store.Revived{}, store.ErrNotFound
}

// rowOf is id's row; the caller holds f.mu.
func (f *fakeAgents) rowOf(id ids.Identity) store.Identity {
	for i := range f.rows {
		if f.rows[i].ID == id {
			return f.rows[i]
		}
	}
	return store.Identity{ID: id, Name: f.ids.names[id]}
}

func (f *fakeAgents) Me(ctx context.Context, q store.MeQuery) (store.Me, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if a, ok := store.ActingOf(ctx); ok {
		f.me.acting = append(f.me.acting, a)
	}
	if q.ID != 0 {
		row := store.Identity{ID: q.ID, Name: f.ids.names[q.ID]}
		return store.Me{Identity: &row, State: store.StateLive, Unread: store.Unread{Wake: 1}, LastRead: f.msg.lastReadOf(q.ID)}, nil
	}
	id, ok := f.ids.acts[binding{q.KeyID, q.Session}]
	if !ok {
		if _, dormant := f.me.dormant[binding{q.KeyID, q.Session}]; dormant {
			row := f.me.dormant[binding{q.KeyID, q.Session}]
			return store.Me{Identity: &row, State: store.StateDormant}, nil
		}
		m := store.Me{State: store.StateNone}
		if q.Proc == meProc {
			m.Hint = "@ada runs in an earlier session of this process: grelot register ada --take-over"
		}
		return m, nil
	}
	row := f.rowOf(id)
	m := store.Me{Identity: &row, State: store.StateLive, Wake: "watcher", LeaseEnd: time.Unix(5000, 0).UTC(), Unread: store.Unread{Wake: 1, Quiet: 2}, LastRead: f.msg.lastReadOf(id)}
	for _, d := range f.me.delegates[id] {
		m.Delegates = append(m.Delegates, store.Identity{ID: d, Name: ids.Name(string(row.Name) + "/review"), Parent: id})
	}
	for label := range f.me.links {
		m.Links = append(m.Links, store.Link{Handle: ids.Handle(string(row.Name) + "/" + string(label)), Expires: time.Unix(3000, 0).UTC()})
	}
	return m, nil
}

func (f *fakeAgents) Set(_ context.Context, id ids.Identity, p *store.IdentityPatch) (store.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if p.Name != nil {
		if h, ok := f.held[*p.Name]; ok {
			return store.Identity{}, &store.NameHeldError{Name: *p.Name, Reason: h}
		}
	}
	f.me.sets = append(f.me.sets, *p)
	for i := range f.rows {
		r := &f.rows[i]
		if r.ID != id {
			continue
		}
		if p.Name != nil {
			f.ids.rename(id, *p.Name)
			r.Name = *p.Name
		}
		if p.Description != nil {
			r.Description = *p.Description
		}
		if p.Paths != nil {
			r.Paths = slices.Clone(*p.Paths)
		}
		return f.answer(*r), nil
	}
	return store.Identity{}, store.ErrNotFound
}

func (f *fakeAgents) Retire(_ context.Context, id ids.Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	holds := f.me.holds[id]
	for _, d := range f.me.delegates[id] {
		holds = holds || f.me.holds[d]
	}
	if holds {
		return store.ErrHoldsWork
	}
	f.me.retired = append(f.me.retired, id)
	for b, bound := range f.ids.acts {
		if bound == id {
			delete(f.ids.acts, b)
		}
	}
	f.ids.retired[id] = true
	return nil
}

func (f *fakeAgents) Revoke(_ context.Context, parent ids.Identity, label ids.Name) (store.Revoked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out store.Revoked
	if f.me.links[label] {
		delete(f.me.links, label)
		out.Link = true
	}
	if d, ok := f.me.delegates[parent][label]; ok {
		delete(f.me.delegates[parent], label)
		out.Ended = append(out.Ended, d)
		f.ids.names[d] = ids.Name(string(f.ids.names[parent]) + "/" + string(label))
		f.ids.retired[d] = true
	}
	out.Names = f.ids.named(out.Ended...)
	for _, d := range out.Ended {
		n := out.Names[d]
		n.Retired = store.FreedDelegateRevoked
		out.Names[d] = n
	}
	return out, nil
}

// lifecycleCall is one Lifecycle the fake took.
type lifecycleCall struct {
	event store.LifecycleEvent
	agent string
	id    ids.Identity
}

// fakeHooks records lifecycle events and answers held for every hold.
type fakeHooks struct {
	mu     sync.Mutex
	events []lifecycleCall
	holds  []bool
	held   store.Held
}

func (f *fakeHooks) Lifecycle(_ context.Context, id ids.Identity, event store.LifecycleEvent, agent string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, lifecycleCall{event: event, agent: agent, id: id})
	return nil
}

func (f *fakeHooks) Hold(_ context.Context, _ ids.Identity, last bool) (store.Held, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holds = append(f.holds, last)
	return f.held, nil
}
