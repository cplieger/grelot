//go:build linux

package store_test

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// deed is what one step was: who did it, what they got for an answer, and what it was done to.
type deed struct {
	was    forest // all as it was before
	got    store.Posted
	by     rule.Who // nobody for the clock
	target int64
	clock  bool // the clock ran
	ended  bool // names ended with it
}

// ears hold what everybody hears to what the design says of it. The states alone do not show news that never
// came.
type ears struct {
	since  map[int64]free      // the tasks that can be taken
	posted map[int64][]int64   // whom an item woke, with its posting or where it was put
	busy   map[int64]time.Time // when somebody last had something to do with a piece of work
	owned  map[int64]time.Time // when somebody last had it, or something in it
	called map[int64]time.Time // when it was said of a root that nobody has it
	last   int64               // the last news that was looked at
}

// free is a task that can be taken.
type free struct {
	at      time.Time // since then
	by      rule.Who  // who made it so, nobody when the time did
	told    bool      // those at the place have heard of it since then
	untaken bool      // since it was posted
}

func newEars() *ears {
	return &ears{map[int64]free{}, map[int64][]int64{}, map[int64]time.Time{}, map[int64]time.Time{}, map[int64]time.Time{}, 0}
}

// listeners do nothing themselves: one follows the place of all that lies at a path, the other is one of those
// who were sent what is private.
var listeners = []string{"follows", "works"}

// hear compares what everybody heard of the last step with what they should have, and says what is wrong.
func (p *player) hear(d *deed) (wrong []string) {
	p.t.Helper()
	now, at := p.forest(), p.now()
	heard := map[int64]map[int64]rule.Why{} // by agent and item
	for _, name := range slices.Concat(p.names, listeners) {
		heard[p.id[name]] = map[int64]rule.Why{}
	}
	ok(p.t, p.DB().Read(p.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var agent, item int64
			var why rule.Why
			err := r.Scan(&p.last, &agent, &item, &why)
			if all := heard[agent]; all != nil {
				all[item] = why
			} else if why != rule.Unkept && why != rule.Frees { // it finds that when it comes back
				p.posted[item] = append(p.posted[item], agent)
			}
			return err
		}, "select id, agent, item, why from news where id > ? and (wakes = 1 or why = 'unkept') order by id", p.last)
	}))
	says := func(id int64, format string, args ...any) {
		wrong = append(wrong, fmt.Sprintf("%d: ", id)+fmt.Sprintf(format, args...))
	}
	wrong = append(wrong, p.owners(d, now, heard)...)
	for _, i := range now {
		p.frees(d, now, i, heard)
		if i.work() {
			p.notes(d, i)
		}
	}
	for _, name := range listeners {
		for id, why := range heard[p.id[name]] {
			if why == rule.Unkept {
				p.callsOut(now, id, says, d)
			}
		}
	}
	p.atPlace(d, now, heard, says)
	if d.clock {
		p.missed(now, at, says)
	}
	slices.Sort(wrong)
	return wrong
}

// owners: "work can start (its needs are done, its day has come): its owner", "nobody is woken by what it did
// itself", and then the answer says it. The last work in a work item finishes that, and who has it, or wrote it,
// is told.
func (p *player) owners(d *deed, now forest, heard map[int64]map[int64]rule.Why) (wrong []string) {
	in := func(all []int64, id int64) bool { return slices.Contains(all, id) }
	did := func(agent int64) bool { return d.by.Is(rule.Who{Agent: agent}) }
	if d.by.Agent != 0 {
		wrong = p.stuck(d, now)
	}
	for agent, all := range heard {
		for id, why := range all {
			if b := d.was[id]; why == rule.Starts && (now.stands(now[id]) != rule.StateGiven || b != nil && b.owner == agent && d.was.canStart(b)) {
				wrong = append(wrong, fmt.Sprintf("%d hears that %d can start, and it is %s, or could before", agent, id, now.stands(now[id])))
			}
		}
	}
	for _, i := range now {
		b := d.was[i.id]
		if !i.work() || b == nil {
			continue
		}
		if now.stands(i) == rule.StateGiven && !d.was.canStart(b) {
			switch why := heard[i.owner][i.id]; {
			case !did(i.owner) && why != rule.Starts:
				wrong = append(wrong, fmt.Sprintf("%d can start, and %d, who has it, is not told so but %q", i.id, i.owner, why))
			case did(i.owner) && b.owner == i.owner && !in(d.got.Starts, i.id):
				wrong = append(wrong, fmt.Sprintf("%d can start, and the answer to %v does not say so: %v", i.id, d.by, d.got.Starts))
			}
		}
		if b.unfinished() && !i.unfinished() && i.id != d.target && !d.was.inside(b, d.target) {
			keeper := i.owner
			if keeper == 0 {
				keeper = i.author
			}
			_, reads := heard[keeper] // else the name has ended
			switch why := heard[keeper][i.id]; {
			case !did(keeper) && reads && why != rule.Finishes:
				wrong = append(wrong, fmt.Sprintf("%d is finished with the last in it, and %d is not told so but %q", i.id, keeper, why))
			case did(keeper) && !in(d.got.Finished, i.id):
				wrong = append(wrong, fmt.Sprintf("%d is finished with the last in it, and the answer does not say so", i.id))
			}
		}
	}
	return wrong
}

// stuck: the answer says which work waits for what was dropped with this call, or made an idea, or for such work with a
// new need.
func (p *player) stuck(d *deed, now forest) (wrong []string) {
	halts := func(i *piece) bool { return i.state == rule.StateDropped || i.state == rule.StateIdea }
	for _, i := range now {
		if !i.work() || !i.unfinished() || p.where[i.root] && d.by.Agent == p.id["joe"] {
			continue
		}
		for _, n := range i.needs {
			x, b := now[n.item], d.was[i.id]
			if n.other || x == nil || !halts(x) {
				continue
			}
			before := d.was[x.id]
			new := b == nil || !slices.ContainsFunc(b.needs, func(o want) bool { return o.item == n.item })
			said := slices.ContainsFunc(d.got.Stuck, func(s store.Stuck) bool { return s.Item == i.id && s.Needs == x.id && s.State == x.state })
			if (new || before == nil || before.state != x.state) && !said {
				wrong = append(wrong, fmt.Sprintf("%d waits for %d, which is %s now, and the answer does not say so", i.id, x.id, x.state))
			}
		}
	}
	return wrong
}

// inside says whether an item lies in another, at any depth.
func (f forest) inside(p *piece, id int64) bool {
	for up := f[p.parent]; up != nil; up = f[up.parent] {
		if up.id == id {
			return true
		}
	}
	return false
}

// leaf says that no other work lies in a piece.
func (f forest) leaf(p *piece) bool {
	for _, c := range f {
		if c.work() && f.around(c) == p {
			return false
		}
	}
	return true
}

// takeable says of a task or a document that nobody has it and that somebody could.
func (f forest) takeable(i *piece) bool {
	return i.document && i.state == "" && i.owner == 0 || i.work() && f.stands(i) == rule.StateFree && f.leaf(i)
}

// frees keeps since when something can be taken, and whom its posting woke.
func (p *player) frees(d *deed, now forest, i *piece, heard map[int64]map[int64]rule.Why) {
	b := d.was[i.id]
	for agent, all := range heard {
		if why, has := all[i.id]; has && why != rule.Unkept && why != rule.Frees {
			p.posted[i.id] = append(p.posted[i.id], agent)
		}
	}
	if !now.takeable(i) {
		delete(p.since, i.id)
	} else if _, was := p.since[i.id]; !was || b != nil && !d.was.takeable(b) {
		// who follows the place hears of a new root with all that is free in it
		p.since[i.id] = free{at: p.now(), by: d.by, told: b == nil && d.was[i.root] == nil, untaken: b == nil}
	}
}

// notes keeps when somebody had to do with work.
func (p *player) notes(d *deed, i *piece) {
	at, b := p.now(), d.was[i.id]
	if b != nil && (b.root != i.root || b.path != i.path) { // what was said of it where it lay is over
		delete(p.called, i.id)
		delete(p.owned, i.id)
	}
	switch {
	case !i.unfinished() && (b == nil || !b.unfinished()): // it came as one that was finished long ago, or got its sentence
		return
	case i.unfinished() && i.owner != 0, b != nil && b.owner != i.owner, b != nil && b.unfinished() != i.unfinished() && i.owner != 0:
		p.owned[i.id], p.owned[i.root] = at, at
		fallthrough
	case b == nil || b.unfinished() != i.unfinished():
		p.busy[i.id] = at
	}
}

// atPlace: "nobody has taken it after five minutes: who follows the root's place, once, unless its own posting has
// woken them". One news for each agent and root: the first of what is free there that they do not know of, which is what
// they made free themselves. Nobody hears it of anything else.
func (p *player) atPlace(d *deed, now forest, heard map[int64]map[int64]rule.Why, says func(int64, string, ...any)) {
	due := map[int64][]int64{}
	if d.clock {
		for id, f := range p.since {
			root := now[id].root
			switch lost := d.ended && f.at.Equal(p.now()) && d.was[root].owner != 0 && d.was[root].owner == d.was[id].owner; { // with the same name
			case f.told:
			case lost && p.called[root].Equal(p.now()): // whoever hears that nobody has the root any more needs no more
				p.since[id] = free{f.at, f.by, true, f.untaken}
			case !p.now().Before(f.at.Add(5 * time.Minute)):
				due[root] = append(due[root], id)
				p.since[id] = free{f.at, f.by, true, f.untaken}
			}
		}
	}
	want := map[int64]map[int64]bool{}
	for root, ids := range due {
		slices.SortFunc(ids, func(a, b int64) int {
			return cmp.Or(cmp.Compare(b2i(now[b].first), b2i(now[a].first)), cmp.Compare(a, b))
		})
		at := []string{"follows", "ann"}
		if now[root].path == "" {
			at = []string{"ann", "eve", "works"}
		}
		for _, name := range at {
			agent := p.id[name]
			i := slices.IndexFunc(ids, func(id int64) bool {
				f := p.since[id]
				return !f.by.Is(rule.Who{Agent: agent}) && (!f.untaken || !slices.Contains(p.posted[id], agent))
			})
			if i >= 0 && heard[agent] != nil {
				if want[agent] == nil {
					want[agent] = map[int64]bool{}
				}
				want[agent][ids[i]] = true
				// a root can be called out in the same minute, and that is said of the same item
				if why := heard[agent][ids[i]]; why != rule.Frees && (why != rule.Unkept || ids[i] != root) {
					says(ids[i], "it is free for five minutes, and %s, who is at the place, is not told so but %q", name, why)
				}
			}
		}
	}
	for agent, all := range heard {
		for id, why := range all {
			if why == rule.Frees && d.clock && !want[agent][id] { // a change can put what is unread there anew
				says(id, "%d hears that it is free, and should not", agent)
			}
		}
	}
}

// callsOut: a root is called out only when nobody had to do with it for three days, and once.
func (p *player) callsOut(now forest, id int64, says func(int64, string, ...any), d *deed) {
	at, root := p.now(), now[id].root
	if last := p.lastBusy(now, root); !d.ended && at.Before(last.Add(3*day)) {
		says(root, "it is called out that nobody works on it, and somebody did %v ago", at.Sub(last))
	}
	if c, was := p.called[root]; was && c.Before(at) && !c.Before(p.lastOwned(now, root)) {
		says(root, "it is called out a second time, and nobody had it since")
	}
	p.called[root] = at
}

// lastBusy is when somebody last had anything to do with the work in a root, now while somebody has something.
func (p *player) lastBusy(now forest, root int64) (last time.Time) {
	for _, i := range now {
		if i.root != root || !i.work() {
			continue
		}
		if i.unfinished() && i.owner != 0 {
			return p.now()
		}
		if p.busy[i.id].After(last) {
			last = p.busy[i.id]
		}
	}
	return last
}

// lastOwned is when somebody last had any of the work in a root.
func (p *player) lastOwned(now forest, root int64) (last time.Time) {
	for _, i := range now {
		if i.root == root && p.owned[i.id].After(last) {
			last = p.owned[i.id]
		}
	}
	return last
}

// missed is what somebody at the place should have heard by now.
func (p *player) missed(now forest, at time.Time, says func(int64, string, ...any)) {
	roots := map[int64]bool{}
	for _, i := range now {
		if i.work() && i.unfinished() {
			roots[i.root] = true
		}
	}
	for root := range roots {
		c, called := p.called[root]
		if now[root].owner == 0 && !at.Before(p.lastBusy(now, root).Add(3*day)) && (!called || c.Before(p.lastOwned(now, root))) {
			says(root, "nobody looks after it for %v, and it is not called out", at.Sub(p.lastBusy(now, root)))
		}
	}
}
