//go:build linux

package store_test

import (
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
	by     int64 // 0 for the clock
	target int64
	clock  bool // the clock ran
	ended  bool // names ended with it
}

// ears hold what everybody hears to what the design says of it. The states alone do not show news that never
// came.
type ears struct {
	since  map[int64]time.Time // since when a task can be taken
	told   map[int64]bool      // whoever follows the place has heard of it since then
	busy   map[int64]time.Time // when somebody last had something to do with a piece of work
	owned  map[int64]time.Time // when somebody last had it, or something in it
	called map[int64]time.Time // when it was said of a root that nobody has it
	last   int64               // the last news that was looked at
}

func newEars() *ears {
	return &ears{map[int64]time.Time{}, map[int64]bool{}, map[int64]time.Time{}, map[int64]time.Time{}, map[int64]time.Time{}, 0}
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
			}
			return err
		}, "select id, agent, item, why from news where id > ? and (wakes = 1 or why = 'unkept') order by id", p.last)
	}))
	says := func(id int64, format string, args ...any) {
		wrong = append(wrong, fmt.Sprintf("%d: ", id)+fmt.Sprintf(format, args...))
	}
	wrong = append(wrong, p.owners(d, now, heard)...)
	for _, i := range now {
		if i.work() {
			p.notes(d, now, i)
		}
	}
	for _, name := range listeners {
		for id, why := range heard[p.id[name]] {
			p.listens(now, id, why, says, d)
		}
	}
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
	if d.by != 0 {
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
			switch _, told := heard[i.owner][i.id]; {
			case i.owner != d.by && !told:
				wrong = append(wrong, fmt.Sprintf("%d can start, and %d, who has it, is not woken", i.id, i.owner))
			case i.owner == d.by && b.owner == i.owner && !in(d.got.Starts, i.id):
				wrong = append(wrong, fmt.Sprintf("%d can start, and the answer to %d does not say so: %v", i.id, d.by, d.got.Starts))
			}
		}
		if b.unfinished() && !i.unfinished() && i.id != d.target && !d.was.inside(b, d.target) {
			keeper := i.owner
			if keeper == 0 {
				keeper = i.author
			}
			_, reads := heard[keeper] // else the name has ended
			switch _, told := heard[keeper][i.id]; {
			case keeper != d.by && reads && !told:
				wrong = append(wrong, fmt.Sprintf("%d is finished with the last in it, and %d is not told", i.id, keeper))
			case keeper == d.by && !in(d.got.Finished, i.id):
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
		if !i.work() || !i.unfinished() || p.where[i.root] && d.by == p.id["joe"] {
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

// notes keeps since when a task can be taken, and when somebody had to do with it.
func (p *player) notes(d *deed, now forest, i *piece) {
	at, b := p.now(), d.was[i.id]
	if b != nil && (b.root != i.root || b.path != i.path) { // what was said of it where it lay is over
		delete(p.called, i.id)
	}
	if now.stands(i) != rule.StateFree || !now.leaf(i) {
		delete(p.since, i.id)
		delete(p.told, i.id)
	} else if _, was := p.since[i.id]; !was || b != nil && (d.was.stands(b) != rule.StateFree || !d.was.leaf(b)) {
		p.since[i.id] = at
		delete(p.told, i.id)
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

// listens takes what one hears who only listens. "Who follows the root's place, once": of all that has been free
// for five minutes. A new root says it at once of all in it.
func (p *player) listens(now forest, id int64, why rule.Why, says func(int64, string, ...any), d *deed) {
	at, root := p.now(), now[id].root
	for _, i := range now {
		if since, free := p.since[i.id]; i.root == root && free {
			atOnce := why != rule.Frees && (since.Equal(at) || i.id == id) // with its posting, or where it was put
			if atOnce || (why == rule.Frees || why == rule.Unkept) && !at.Before(since.Add(5*time.Minute)) {
				p.told[i.id] = true
			}
		}
	}
	if why != rule.Unkept {
		return
	}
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
	for id, since := range p.since {
		if !p.told[id] && !at.Before(since.Add(5*time.Minute)) {
			says(id, "it can be taken for %v, and nobody at the place has heard of it", at.Sub(since))
		}
	}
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
