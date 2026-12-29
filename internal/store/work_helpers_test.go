//go:build linux

package store_test

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// task puts open work somewhere that needs these.
func (c *cast) task(by string, where store.Where, needs ...int64) int64 {
	c.t.Helper()
	return c.asks(store.New{By: c.by(by), Where: where, Title: "a task", State: rule.StateOpen}, needs...).Item.ID
}

func (c *cast) asks(n store.New, needs ...int64) store.Posted {
	c.t.Helper()
	for _, id := range needs {
		n.Needs = append(n.Needs, store.Need{Item: id})
	}
	p, err := c.Post(c.t.Context(), n)
	if err != nil {
		c.t.Fatalf("post work: %v", err)
	}
	return p
}

func in(id int64) store.Where { return store.Where{Inside: id} }

func (c *cast) done(by string, id int64) store.Posted {
	c.t.Helper()
	p, err := c.Done(c.t.Context(), store.Hand{By: c.by(by), Item: id, Result: "it works"})
	if err != nil {
		c.t.Fatalf("%s finishes %d: %v", by, id, err)
	}
	return p
}

func (c *cast) edit(by string, e store.Edit) store.Posted {
	c.t.Helper()
	e.By = c.by(by)
	p, err := c.Change(c.t.Context(), e)
	if err != nil {
		c.t.Fatalf("%s changes %d: %v", by, e.Item, err)
	}
	return p
}

// next takes the next free task and gives its number, 0 when nothing is free.
func (c *cast) next(by, below string) int64 {
	c.t.Helper()
	p, err := c.Next(c.t.Context(), store.Hand{By: c.by(by)}, below)
	if err != nil {
		c.t.Fatalf("%s takes the next one: %v", by, err)
	}
	return p.Item.ID
}

// state is how an item stands, as everybody who opens it sees it.
func (c *cast) state(id int64) rule.State {
	c.t.Helper()
	return c.show("user", id).Item.State
}

// stands fails unless each of these stands so.
func (c *cast) stands(when string, want map[int64]rule.State) {
	c.t.Helper()
	for id, w := range want {
		if got := c.state(id); got != w {
			c.t.Errorf("%s: %d is %q, want %q", when, id, got, w)
		}
	}
}

// piece is an item as it is stored.
type piece struct {
	needs         []want
	state         rule.State
	id, parent    int64
	root, owner   int64
	author        int64
	begun, ready  bool
	document      bool
	first, exists bool
	alive         bool // its owner is there
	path          string
	question      rule.State // how one stands for what needs it, empty for all else
}

type want struct {
	item            int64
	other, met, off bool // other: a day or words
}

// forest is all that is stored, worked out anew by the words of the design alone.
type forest map[int64]*piece

func (h *home) forest() forest {
	h.t.Helper()
	all := forest{}
	err := h.DB().Read(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		err := sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			p := &piece{exists: true}
			err := r.Scan(&p.id, &p.parent, &p.root, &p.state, &p.owner, &p.author, &p.begun, &p.ready, &p.document, &p.first, &p.alive, &p.path, &p.question)
			all[p.id] = p
			return err
		}, `select i.id, coalesce(i.parent, 0), i.root, coalesce(i.state, ''), coalesce(i.owner, 0), i.author, i.begun_at is not null, i.ready_at is not null, i.document, i.first, a.ended_at is null, coalesce(r.path, ''),
			case when i.asks = 0 then '' when i.taken_back_at is not null then 'dropped' when i.closed_at is not null then 'done' else 'open' end
			from items i join items r on r.id = i.root left join agents a on a.id = i.owner`)
		if err != nil {
			return err
		}
		return sqlitestore.Each(ctx, tx, func(r *sql.Rows) error {
			var item int64
			var n want
			err := r.Scan(&item, &n.item, &n.other, &n.met, &n.off)
			all[item].needs = append(all[item].needs, n)
			return err
		}, "select item, coalesce(needed, 0), needed is null, met_at is not null, dropped_at is not null from needs")
	})
	ok(h.t, err)
	return all
}

func (p *piece) work() bool       { return p.state != "" && !p.document }
func (p *piece) is() rule.State   { return cmp.Or(p.question, p.state) }
func (p *piece) unfinished() bool { return p.state == rule.StateIdea || p.state == rule.StateOpen }

// around is the nearest work that an item lies in, nil for none.
func (f forest) around(p *piece) *piece {
	for up := f[p.parent]; up != nil; up = f[up.parent] {
		if up.work() {
			return up
		}
	}
	return nil
}

// allows says whether nothing that an item needs stands in the way: "a need that was dropped does not
// count as done".
func (f forest) allows(p *piece) bool {
	return !slices.ContainsFunc(p.needs, func(n want) bool {
		if n.other || f[n.item] == nil || f[n.item].is() == "" { // gone, or only the place where it was
			return !n.met
		}
		return f[n.item].is() != rule.StateDone
	})
}

// canStart: "when all it needs is done, the day has come, no words stand in the way, and the same holds for
// everything above it; nothing above it is an idea or dropped".
func (f forest) canStart(p *piece) bool {
	if p.state != rule.StateOpen || !f.allows(p) {
		return false
	}
	for up := f.around(p); up != nil; up = f.around(up) {
		if !f.allows(up) || up.state == rule.StateIdea || up.state == rule.StateDropped {
			return false
		}
	}
	return true
}

// stands: "dropped, done, idea, waiting, free, given, taken", and what was begun goes on.
func (f forest) stands(p *piece) rule.State {
	switch {
	case p.state != rule.StateOpen:
		return p.state
	case p.begun:
		return rule.StateTaken
	case !f.canStart(p):
		return rule.StateWaiting
	case p.owner == 0:
		return rule.StateFree
	}
	return rule.StateGiven
}

// next is what `take` has to give out below a path, 0 for nothing: "marked --first, then the lowest number.
// Only work without open work inside". "--first holds for all that lies in it."
func (f forest) next(below string, readable func(root int64) bool) int64 {
	var best *piece
	ahead := func(p *piece) bool {
		for ; p != nil; p = f[p.parent] {
			if p.first && p.unfinished() {
				return true
			}
		}
		return false
	}
	holds := map[int64]bool{}
	for _, p := range f {
		if up := f.around(p); p.work() && up != nil {
			holds[up.id] = true
		}
	}
	for _, p := range f {
		in := below == "" || p.path == below || strings.HasPrefix(p.path, below+"/")
		if !p.work() || f.stands(p) != rule.StateFree || holds[p.id] || !in || !readable(p.root) {
			continue
		}
		if best == nil || cmp.Or(cmp.Compare(b2i(ahead(best)), b2i(ahead(p))), cmp.Compare(p.id, best.id)) < 0 {
			best = p
		}
	}
	if best == nil {
		return 0
	}
	return best.id
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// wrong are the rules of the design that the stored work breaks.
func (f forest) wrong() (all []string) {
	says := func(p *piece, format string, args ...any) {
		all = append(all, fmt.Sprintf("%d (%s, in %d, of %d): ", p.id, p.state, p.parent, p.owner)+fmt.Sprintf(format, args...))
	}
	parts := map[int64][]*piece{}
	for _, p := range f {
		if up := f.around(p); p.work() && up != nil {
			parts[up.id] = append(parts[up.id], p)
		}
	}
	for _, p := range f {
		if !p.work() {
			continue
		}
		open := slices.IndexFunc(parts[p.id], func(c *piece) bool { return c.unfinished() })
		switch {
		case !p.unfinished() && open >= 0:
			says(p, "it is finished with the unfinished %d in it", parts[p.id][open].id)
		case p.state == rule.StateOpen && len(parts[p.id]) > 0 && open < 0:
			says(p, "it is open, and all the work in it is finished")
		}
		if !p.unfinished() {
			continue
		}
		if p.owner != 0 && !p.alive {
			says(p, "the name of its owner has ended")
		}
		if can := f.canStart(p); p.state == rule.StateOpen && p.ready != can {
			says(p, "it is stored that it can start: %t, and it can: %t", p.ready, can)
		}
		for _, n := range p.needs {
			if x := f[n.item]; !n.other && x != nil && x.is() != "" && (n.met != (x.is() == rule.StateDone) || n.off != (x.is() == rule.StateDropped)) {
				says(p, "it needs %d, which is %s, and it is noted as met %t, dropped %t", x.id, x.is(), n.met, n.off)
			}
		}
	}
	slices.Sort(all)
	return all
}

func (c *cast) sound(t testing.TB, after string) {
	t.Helper()
	if wrong := c.forest().wrong(); len(wrong) > 0 {
		t.Fatalf("after %s:\n%s", after, strings.Join(wrong, "\n"))
	}
}
