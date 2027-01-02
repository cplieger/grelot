//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Hand is work or a document that goes to somebody, or is finished.
type Hand struct {
	Last   Last
	To     string // for Give: an agent by name, or the user. Empty for nobody
	Result string // for Done: what came of it
	By     rule.Who
	Item   int64
}

// Take makes work or a document the one of whoever asks for it, when nobody has it, and brings back what
// was finished or dropped. Work is begun with it, once it can start. Of two at once one gets it, and the
// other hears who has it.
func (s *Store) Take(ctx context.Context, h Hand) (Posted, error) {
	return s.hands(ctx, h, func(ctx context.Context, w work, n node) (Posted, error) {
		if no := n.Take(h.By); no != rule.Already {
			if err := n.refuse(no, h.By); err != nil {
				return Posted{}, err
			}
			return w.take(ctx, &n, h.By)
		}
		p := Posted{Already: true}
		var err error
		if p.Item, err = w.as(ctx, n.id); err == nil {
			p.AtWork, err = w.atWork(ctx, h.By.Agent, n.root)
		}
		return p, err
	})
}

func (w work) take(ctx context.Context, n *node, by rule.Who) (p Posted, err error) {
	v := &wave{by: by}
	switch {
	case n.State.Finished():
		err = w.takeAgain(ctx, v, n)
	default:
		err = w.owned(ctx, n, by, by.Agent, true)
	}
	if err != nil {
		return p, err
	}
	what := "taken"
	if n.Dropped || n.State.Finished() {
		what = noteOpened
	}
	if p, err = w.handed(ctx, v, n, what, people{}); err == nil {
		p.AtWork, err = w.atWork(ctx, by.Agent, n.root)
	}
	return p, err
}

// takeAgain opens finished work for who takes it, as work also when it was an idea, and all in it that was dropped in the same step. That
// belongs to nobody then, since who had it has turned to something else.
func (w work) takeAgain(ctx context.Context, v *wave, n *node) error {
	back, err := each[int64](ctx, w, takeBack, n.id, n.finished.UnixMilli(), w.now)
	if err != nil {
		return err
	}
	if err = w.run(ctx, reopenWork, n.id, w.now); err == nil {
		err = w.run(ctx, "update items set state = 'open' where id = ?", n.id)
	}
	if err == nil {
		err = w.owned(ctx, n, v.by, 0, false)
	}
	if err == nil {
		_, err = w.hears(ctx, v, n.id, n.Owner, rule.Opened)
	}
	for _, id := range append(back, n.id) { // what it lies in is open again before anybody asks whether it can start
		if err == nil {
			err = w.turned(ctx, v, id)
		}
	}
	for _, id := range slices.Backward(back) { // what was put into it since can be finished already
		if err == nil {
			err = w.settled(ctx, v, id)
		}
	}
	if s, _, stateErr := one[rule.State](ctx, w, "select state from items where id = ?", n.id); err == nil && s.Finished() {
		err = cmp.Or(stateErr, refuse(AllFinished, Facts{}))
	}
	if err == nil {
		err = w.refresh(ctx, v, n.id)
	}
	if err == nil {
		err = w.owned(ctx, n, v.by, v.by.Agent, true)
	}
	return err
}

// Next takes the next free task for whoever asks, at a path and below it, or everywhere: first what is
// marked as first or lies in such work, then the one with the lowest number. It has no item when nothing
// is free, and says what waits then.
func (s *Store) Next(ctx context.Context, h Hand, below string) (Posted, error) {
	if below != "" {
		if err := checkPath("below", below); err != nil {
			return Posted{}, err
		}
	}
	return saved(ctx, s, func(ctx context.Context, w work) (p Posted, err error) {
		if _, err = w.speaker(ctx, h.By); err != nil {
			return p, err
		}
		from, to := bounds(below)
		id, found, err := one[int64](ctx, w, nextFirst, h.By.Agent, below, from, to)
		if err == nil && !found {
			id, found, err = one[int64](ctx, w, atOrAll(below, nextFreeAt, nextFree), h.By.Agent, below, from, to)
		}
		switch {
		case err != nil:
		case found:
			var n node
			if n, err = w.item(ctx, h.By.Agent, id); err == nil {
				p, err = w.take(ctx, &n, h.By)
			}
		default:
			p, err = w.nothingFree(ctx, h.By.Agent, below)
		}
		if err != nil {
			return Posted{}, err
		}
		return h.Last.ran(ctx, w, h.By, p)
	})
}

func atOrAll(below, at, all string) string {
	if below == "" {
		return all
	}
	return at
}

// nothingFree says who is at work there, and what waits, or was given to the one who asks.
func (w work) nothingFree(ctx context.Context, agent int64, below string) (p Posted, err error) {
	from, to := bounds(below)
	ids, err := each[int64](ctx, w, atOrAll(below, waitingWorkAt, waitingWork), agent, below, from, to)
	if err == nil {
		p.Waiting, err = w.items(ctx, theseItems, list(ids), lineText)
		slices.Reverse(p.Waiting) // as they would be given out
	}
	if err == nil {
		p.AtWork, err = w.workers(ctx, agent, below, from, to, 0)
	}
	return p, err
}

// Worker is one who has begun work.
type Worker struct {
	Name string
	Item int64
}

// atWork are the others who have begun something at the place of a root.
func (w work) atWork(ctx context.Context, agent, root int64) ([]Worker, error) {
	path, _, err := one[string](ctx, w, "select coalesce(path, '') from items where id = ?", root)
	if err != nil {
		return nil, err
	}
	if path != "" {
		root = 0
	}
	return w.workers(ctx, agent, path, path, path, root)
}

func (w work) workers(ctx context.Context, agent int64, path, from, to string, root int64) ([]Worker, error) {
	return sqlitestore.All(ctx, w, func(r *sql.Rows) (o Worker, err error) {
		err = r.Scan(&o.Name, &o.Item)
		return o, err
	}, workersAt, agent, path, from, to, root)
}

// Give makes work or a document somebody else's who can read it, and wakes them, or leaves it to nobody.
func (s *Store) Give(ctx context.Context, h Hand) (Posted, error) {
	return s.hands(ctx, h, func(ctx context.Context, w work, n node) (p Posted, err error) {
		err = n.refuse(n.Give(h.By), h.By)
		if err != nil {
			return p, err
		}
		to, calls, what := int64(0), people{}, "free"
		if h.To != "" {
			what = "given"
			if to, calls, err = w.receiver(ctx, n, h.To); err != nil {
				return p, err
			}
		}
		if to == n.Owner { // the user can give it to who has it
			p.Already = true
			p.Item, err = w.as(ctx, n.id)
			return p, err
		}
		err = w.owned(ctx, &n, h.By, to, false)
		if err != nil {
			return p, err
		}
		return w.handed(ctx, &wave{by: h.By}, &n, what, calls)
	})
}

// receiver is the agent of a name that work or a document can be given to.
func (w work) receiver(ctx context.Context, n node, name string) (int64, people, error) {
	calls, err := w.called(ctx, []string{name})
	if err != nil {
		return 0, calls, err
	}
	if len(calls.who) == 0 {
		return 0, calls, refuse(NoAgent, Facts{Field: "to"})
	}
	to := calls.who[0].Agent
	return to, calls, within(w.canOwn(ctx, n.readers, to), "to")
}

// canOwn says whether an agent can have something that these can read. Only the end of a name frees what
// its agent has, so one that has ended gets nothing.
func (w work) canOwn(ctx context.Context, readers rule.Readers, agent int64) error {
	if !readers.Can(agent) {
		return refuse(CannotRead, Facts{})
	}
	found, err := scanned(ctx, w, []any{new(int)}, "select 1 from agents where id = ? and ended_at is null", agent)
	if err == nil && !found {
		err = refuse(NoAgent, Facts{})
	}
	return err
}

func (s *Store) hands(ctx context.Context, h Hand, do func(context.Context, work, node) (Posted, error)) (Posted, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.reached(ctx, h.By, h.Item)
		if err != nil {
			return Posted{}, err
		}
		p, err := do(ctx, w, n)
		if err == nil && (n.State.Finished() || n.Dropped || n.Ended) { // what came of it gives way to something else, or to nothing
			err = w.run(ctx, wipes, w.now)
		}
		if err != nil {
			return Posted{}, err
		}
		return h.Last.ran(ctx, w, h.By, p)
	})
}

// handed notes that something has another owner, and tells it who had it and who has it. That is a word:
// a document does not end just when somebody begins with it. The state of the item stays the one it was, so
// that a file of it can still be saved.
func (w work) handed(ctx context.Context, v *wave, n *node, what string, calls people) (Posted, error) {
	err := w.note(ctx, n.id, v.by, what, "")
	if err == nil {
		err = w.word(ctx, n.root)
	}
	var news []rule.News
	if what != noteOpened {
		news = n.hears(v.by, rule.GivenOn)
	}
	owner, _, ownerErr := one[int64](ctx, w, "select coalesce(owner, 0) from items where id = ?", n.id)
	if owner != 0 && owner != v.by.Agent {
		news = append(news, rule.News{Agent: owner, Why: rule.Given, Wakes: true})
	}
	if err == nil {
		err = ownerErr
	}
	if err == nil {
		err = w.forget(ctx, n.id, news)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tell(ctx, v, n.id, n.root, news, calls)
}

// Done finishes work with what came of it, or closes a question. Whoever finishes what nobody has is its owner from
// then on. The owners of all that needed it hear of it.
func (s *Store) Done(ctx context.Context, h Hand) (Posted, error) {
	if err := oneLine("result", h.Result, rule.MaxDescription); err != nil {
		return Posted{}, err
	}
	return s.hands(ctx, h, func(ctx context.Context, w work, n node) (Posted, error) {
		if err := n.refuse(n.Done(h.By), h.By); err != nil {
			return Posted{}, err
		}
		if n.Asks {
			return w.closed(ctx, &n, h)
		}
		return w.done(ctx, &n, h)
	})
}

func (w work) done(ctx context.Context, n *node, h Hand) (Posted, error) {
	err := w.note(ctx, n.id, h.By, "done", h.Result)
	if err == nil {
		err = w.run(ctx, "update items set owner = coalesce(owner, ?2), result = ?3 where id = ?1", n.id, h.By.Agent, h.Result)
	}
	v := &wave{by: h.By}
	if err == nil && n.State != rule.StateDone { // else it was finished with the last work in it, and has its sentence now
		err = w.finished(ctx, v, n.id, rule.StateDone, h.Result, w.now)
		if err == nil {
			err = w.madeIt(ctx, v, n.id)
		}
		if err == nil {
			err = w.lookedAfter(ctx, n.root)
		}
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tell(ctx, v, n.id, n.root, nil, people{})
}

// dropWork drops work with all that is unfinished in it. Who had something of it hears that.
func (w work) dropWork(ctx context.Context, n node, by rule.Who, reason string) (Posted, error) {
	type part struct{ id, owner int64 }
	all, err := sqlitestore.All(ctx, w, func(r *sql.Rows) (p part, err error) {
		err = r.Scan(&p.id, &p.owner)
		return p, err
	}, dropUnfinished, n.id, w.now, orNull(reason))
	if err == nil {
		err = w.run(ctx, "update items set "+changedNow+" where id = ?1", n.id, w.now, by.Agent, nil, nil)
	}
	v := &wave{by: by}
	for _, p := range all {
		if err == nil {
			err = w.note(ctx, p.id, by, "dropped", reason)
		}
		if err == nil {
			_, err = w.hears(ctx, v, p.id, p.owner, rule.Dropped)
		}
		if err == nil {
			err = w.turned(ctx, v, p.id)
		}
		if err == nil {
			err = w.madeIt(ctx, v, p.id)
		}
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tell(ctx, v, n.id, n.root, nil, people{})
}

const (
	unfinishedIn   = "with" + inThis + " select i.id from tree cross join items i on i.id = tree.id where i.state in ('idea', 'open')"
	dropUnfinished = "update items set was = state, state = 'dropped', result = ?3, finished_at = ?2, rests_at = ?2, ready_at = null, free_at = null, told_at = null where id in (" + unfinishedIn + ") returning id, coalesce(owner, 0)"
	takeBack       = "with" + inThis + ` update items set state = was, was = null, result = null, finished_at = null, rests_at = null, owner = null, begun_at = null, free_at = ?3
		where id in (select id from tree where id <> ?1) and state = 'dropped' and document = 0 and finished_at = ?2 returning id`

	// what can be given out: a piece of work with no other work in it, which nobody has and nothing holds up
	freeWork  = "i.state = 'open' and i.owner is null and i.ready_at is not null"
	noWorkIn  = " and not exists(with" + inIt + " select 1 from below cross join items c on c.id = below.id where c.state is not null and c.document = 0)"
	belowPath = "(?2 = '' or r.path >= ?2 and r.path < ?4 and (r.path = ?2 or r.path >= ?3))"
	rootsIn   = "(select * from items indexed by items_path where path >= ?2 and path < ?4 and (path = ?2 or path >= ?3)) r"

	nextFirst = `with recursive ahead(id) as (select id from items indexed by items_first where first = 1 and state in ('idea', 'open')
			union select c.id from ahead cross join items c on c.parent = ahead.id)
		select i.id from ahead cross join items i on i.id = ahead.id cross join items r on r.id = i.root where ` + freeWork + noWorkIn + " and " + belowPath + " and " + readable + " order by i.id limit 1"
	nextFree      = "select i.id from items i indexed by items_free cross join items r on r.id = i.root where " + freeWork + noWorkIn + " and " + readable + " order by i.id limit 1"
	nextFreeAt    = "select i.id from " + rootsIn + " cross join items i indexed by items_free_in on i.root = r.id where " + freeWork + noWorkIn + " and " + readable + " order by i.id limit 1"
	mineOrNobodys = "i.state = 'open' and i.begun_at is null and (i.owner is null or i.owner = ?1)"
	waitingWork   = "select i.id from items i indexed by items_unbegun cross join items r on r.id = i.root where " + mineOrNobodys + noWorkIn + " and " + readable + " order by i.id limit 20"
	waitingWorkAt = "select i.id from " + rootsIn + " cross join items i indexed by items_work on i.root = r.id where " + mineOrNobodys + noWorkIn + " and " + readable + " order by i.id limit 20"
	workersAt     = `select a.name, i.id from items i indexed by items_begun cross join items r on r.id = i.root cross join agents a on a.id = i.owner
		where i.state = 'open' and i.begun_at is not null and i.owner <> ?1 and (?5 = 0 or r.id = ?5) and (?2 = '' or r.path = ?2 or r.path >= ?3 and r.path < ?4) and ` + readable + ` order by i.begun_at desc, i.id limit 1000`
)
