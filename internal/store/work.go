//go:build linux

package store

import (
	"context"
	"database/sql"
	"slices"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// noteOpened is what is written down when something is open again.
const noteOpened = "opened"

// wave is what follows from one thing that somebody did, or the clock with nobody: work that is
// finished or open again because of it, work that can start now, and who hears of all this.
type wave struct {
	by     rule.Who
	posted Posted
	quiet  bool // of a tree that is new only its root is news
}

// hears has an agent hear of an item, unless it is the one who did it. That is false then.
func (w work) hears(ctx context.Context, v *wave, item, agent int64, why rule.Why) (told bool, err error) {
	switch {
	case v.quiet, agent == 0:
		return true, nil
	case v.by.Is(rule.Who{Agent: agent}):
		return false, nil
	}
	return true, w.spread(ctx, v, item, []rule.News{{Agent: agent, Why: why, Wakes: true}})
}

// spread tells the news of an item, in the place of what these agents had to hear of it before.
func (w work) spread(ctx context.Context, v *wave, item int64, news []rule.News) error {
	if err := w.forget(ctx, item, news); err != nil {
		return err
	}
	p, err := w.told(ctx, item, news, nil, people{})
	v.posted.also(p)
	return err
}

// also adds who hears of something else that came of the same call, each once. Who would have heard of it and
// is gone was not called by anybody.
func (p *Posted) also(o Posted) {
	p.Woken, p.Quiet = joined(p.Woken, o.Woken), joined(p.Quiet, o.Quiet)
	p.Finished, p.Starts = append(p.Finished, o.Finished...), append(p.Starts, o.Starts...)
}

func joined(all, more []Told) []Told {
	for _, t := range more {
		if !slices.ContainsFunc(all, func(h Told) bool { return h.Agent == t.Agent }) {
			all = append(all, t)
		}
	}
	return all
}

// becomes makes work of an item.
func (w work) becomes(ctx context.Context, id int64, s rule.State) error {
	return w.run(ctx, "update items set state = ?2, keep = null, free_at = iif(owner is null, ?3, null) where id = ?1", id, s, w.now)
}

// owned gives work or a document to an agent, or to nobody for 0. Whoever takes work begins it where it
// can start. A dropped document is one again. Nobody has looked after a root in vain any more once somebody has something in it.
func (w work) owned(ctx context.Context, n *node, owner int64, begins bool) error {
	err := w.run(ctx, `update items set owner = ?2, begun_at = iif(?3 and state = 'open' and ready_at is not null, ?4, null), free_at = iif(?2 is null, ?4, null), told_at = null,
		state = iif(document = 1, null, state), result = iif(document = 1, null, result), finished_at = iif(document = 1, null, finished_at) where id = ?1`,
		n.id, orNull(owner), begins, w.now)
	if err == nil && owner != 0 {
		err = w.run(ctx, "update items set called_at = null, user_at = null, kept = 0 where id = ? and (called_at is not null or kept = 1)", n.root)
	}
	return err
}

// finished ends work that is unfinished, as done or as dropped.
func (w work) finished(ctx context.Context, v *wave, id int64, s rule.State, result string, at int64) error {
	err := w.run(ctx, finishWork, id, s, orNull(result), at)
	if err != nil {
		return err
	}
	return w.turned(ctx, v, id)
}

// reopened makes finished work what it was before. Its owner has it still, unless the name has ended.
func (w work) reopened(ctx context.Context, v *wave, id int64) error {
	err := w.run(ctx, reopenWork, id, w.now)
	if err == nil {
		err = w.refresh(ctx, v, id)
	}
	if err != nil {
		return err
	}
	return w.turned(ctx, v, id)
}

// turned works out what follows when work was finished, or is open again: for what needs it, and for the
// work it lies in.
func (w work) turned(ctx context.Context, v *wave, id int64) error {
	if err := w.run(ctx, meetNeed, id); err != nil {
		return err
	}
	needing, err := each[int64](ctx, w, needIt, id)
	if err != nil {
		return err
	}
	s, _, err := one[rule.State](ctx, w, "select state from items where id = ?", id)
	why := map[rule.State]rule.Why{rule.StateDone: rule.NeedDone, rule.StateDropped: rule.NeedDropped}[s]
	for _, item := range needing {
		if err != nil || why == "" {
			break
		}
		var keeper int64
		if keeper, err = w.keeperOf(ctx, item, s == rule.StateDropped); err == nil {
			_, err = w.hears(ctx, v, id, keeper, why)
		}
	}
	if err == nil {
		err = w.refresh(ctx, v, needing...)
	}
	if err != nil {
		return err
	}
	return w.settle(ctx, v, id)
}

// keeperOf is who has an item, 0 for nobody. When somebody has to hear of it all the same, it is who
// keeps what it lies in, or who wrote it.
func (w work) keeperOf(ctx context.Context, id int64, always bool) (int64, error) {
	above, _, err := w.above(ctx, id)
	switch {
	case err != nil || len(above) == 0:
		return 0, err
	case above[0].Owner != nil:
		return *above[0].Owner, nil
	case !always:
		return 0, nil
	case len(above) == 1:
		return above[0].Author.Agent, nil
	}
	return rule.Keeper(above[1:]).Agent, nil
}

// settle finishes the work that an item lies in with the last work in it, or opens it again with a new
// one. Who has it hears of that, or who wrote it.
func (w work) settle(ctx context.Context, v *wave, inside int64) error {
	id, found, err := one[int64](ctx, w, workAbove, inside)
	if err != nil || !found {
		return err
	}
	return w.settled(ctx, v, id)
}

func (w work) settled(ctx context.Context, v *wave, id int64) error {
	var s rule.State
	var last sql.Null[int64]
	var parts, open, done int
	if _, err := scanned(ctx, w, []any{&s, &parts, &open, &done, &last}, partsOf, id); err != nil || parts == 0 {
		return err
	}
	why := rule.Opened
	var turn func() error
	switch {
	case s.Finished() && open > 0:
		turn = func() error { return w.reopened(ctx, v, id) }
	case s == rule.StateOpen && open == 0:
		why, s = rule.Finishes, rule.StateDropped
		if done > 0 {
			s = rule.StateDone
		}
		v.posted.Finished = append(v.posted.Finished, id)
		when := w.now
		if v.quiet { // a tree that is new can have been finished long ago
			when = last.V
		}
		turn = func() error { return w.finished(ctx, v, id, s, "", when) }
	default:
		return nil
	}
	err := w.note(ctx, id, rule.Who{}, map[rule.Why]string{rule.Opened: noteOpened, rule.Finishes: string(s)}[why], "")
	if err == nil {
		err = turn()
	}
	if err != nil {
		return err
	}
	keeper, _, err := one[int64](ctx, w, "select coalesce(owner, author) from items where id = ?", id)
	if err == nil && !slices.ContainsFunc(v.posted.Woken, func(t Told) bool { return why == rule.Opened && t.Agent == keeper }) {
		_, err = w.hears(ctx, v, id, keeper, why)
	}
	return err
}

// refresh works out anew whether these items and the work in them can start. Who has work that could not
// until now, and has not begun it, hears that.
func (w work) refresh(ctx context.Context, v *wave, ids ...int64) error {
	if len(ids) == 0 {
		return nil
	}
	type ready struct{ item, owner int64 }
	now, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (i ready, err error) {
		var can bool
		if err = r.Scan(&i.item, &i.owner, &can); !can {
			i.owner = 0
		}
		return i, err
	}, refreshReady, list(ids), w.now)
	for _, i := range now {
		if err != nil || i.owner == 0 {
			continue
		}
		var told bool
		if told, err = w.hears(ctx, v, i.item, i.owner, rule.Starts); !told {
			v.posted.Starts = append(v.posted.Starts, i.item)
		}
	}
	return err
}

const (
	finishWork = `update items set was = state, state = ?2, result = ?3, finished_at = ?4, ready_at = null, free_at = null, told_at = null where id = ?1`
	nameEnded  = "(select 1 from agents a where a.id = items.owner and a.ended_at is not null)"
	reopenWork = `update items set state = was, was = null, result = null, finished_at = null,
		owner = iif(exists` + nameEnded + `, null, owner), begun_at = iif(exists` + nameEnded + `, null, begun_at), free_at = iif(owner is null or exists` + nameEnded + `, ?2, null) where id = ?1`
	// meetNeed notes what became of ?1 for all that needs it, and needIt is what of that is unfinished.
	meetNeed = `update needs set met_at = iif(x.state = 'done', x.finished_at, null), dropped_at = iif(x.state = 'dropped', x.finished_at, null)
		from items x where x.id = ?1 and needs.needed = ?1`
	needIt = "select i.id from needs n cross join items i on i.id = n.item where n.needed = ?1 and i.state in ('idea', 'open') order by i.id"
	// workAbove is the nearest work that ?1 lies in. A message or a document between them does not count.
	workAbove = `with recursive up(id, parent, is_work) as (
			select p.id, p.parent, p.state is not null and p.document = 0 from items i cross join items p on p.id = i.parent where i.id = ?1
			union all select p.id, p.parent, p.state is not null and p.document = 0 from up cross join items p on p.id = up.parent where not up.is_work)
		select id from up where is_work`
	// partIn are the works in ?1 with no other work between, by their numbers.
	partIn = ` recursive below(id, is_work) as (select id, state is not null and document = 0 from items where parent = ?1
			union all select c.id, c.state is not null and c.document = 0 from below cross join items c on c.parent = below.id where not below.is_work),
		part(id) as (select id from below where is_work)`
	partsOf = "with" + partIn + ` select (select state from items where id = ?1), count(*), count(*) filter (where i.state in ('idea', 'open')), count(*) filter (where i.state = 'done'), max(i.finished_at)
		from part cross join items i on i.id = part.id`
	// halts says that an item i lets nothing in it start, nor itself.
	halts     = `(i.document = 0 and coalesce(i.state, '') in ('idea', 'dropped') or exists(select 1 from needs n where n.item = i.id and n.met_at is null))`
	heldAbove = `exists(with recursive up(parent, halt) as (select i.parent, ` + halts + ` from items i where i.id = (select parent from items where id = value)
			union all select i.parent, ` + halts + ` from up cross join items i on i.id = up.parent) select 1 from up where halt)`
	refreshReady = `with recursive tree(id, waits) as (
			select i.id, ` + heldAbove + ` or ` + halts + ` from json_each(?1) cross join items i on i.id = value
			union select i.id, tree.waits or ` + halts + ` from tree cross join items i on i.parent = tree.id)
		update items set ready_at = iif(t.waits, null, ?2) from (select id, max(waits) as waits from tree group by id) t
		where items.id = t.id and items.state = 'open' and items.document = 0 and (items.ready_at is null) <> t.waits
		returning id, iif(begun_at is null, coalesce(owner, 0), 0), ready_at is not null`
)
