//go:build linux

package store

import (
	"cmp"
	"context"
	"errors"
	"slices"

	"github.com/cplieger/grelot/internal/rule"
)

// Due does what the time brings, once a minute, each thing once: the time of a question is over; a day has come that
// work waited for; nobody has taken work that is free for [rule.FreeFor]; nobody has unfinished work or anything in it
// for [rule.UnkeptFor], and then for as long again. Like [Store.EndNames] it does nothing while the last
// beat is further away than [rule.OffAfter].
func (s *Store) Due(ctx context.Context) error {
	var errs []error
	for _, d := range []struct {
		query string
		after int64
		do    func(work, context.Context, int64) error
	}{
		{overQuestions, 0, work.questionEnds},
		{overDays, 0, work.dayHasCome},
		{freeRoots, millis(rule.FreeFor), work.tellsFree},
		{unkeptRoots, millis(rule.UnkeptFor), work.unkept},
		{askedRoots, millis(rule.UnkeptFor), work.asksUser},
	} {
		due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
			return each[int64](ctx, w, d.query, w.now, millis(rule.OffAfter), w.now-d.after)
		})
		if err == nil {
			_, err = oneByOne(ctx, s, due, func(w work, ctx context.Context, id int64) (none struct{}, err error) { return none, d.do(w, ctx, id) })
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (w work) dayHasCome(ctx context.Context, item int64) error {
	err := w.run(ctx, "update needs set met_at = day_at where item = ?1 and met_at is null and day_at <= ?2", item, w.now)
	if err == nil {
		v := &wave{}
		if err = w.refresh(ctx, v, item); err == nil {
			err = w.starts(ctx, v)
		}
	}
	return err
}

// atPlace are those who would hear of something new at the place of a root.
func (w work) atPlace(ctx context.Context, root int64) (e rule.Event, err error) {
	n, err := w.item(ctx, rule.User, root)
	if err != nil {
		return e, err
	}
	var path string
	var everyone bool
	if _, err = scanned(ctx, w, []any{&path, &everyone}, "select coalesce(path, ''), everyone from items where id = ?", root); err != nil {
		return e, err
	}
	switch {
	case path != "":
		e, err = w.newAt(ctx, path, rule.Who{}, nil)
	case everyone:
		e.Sent, err = each[int64](ctx, w, everybody)
	default:
		e.Sent = append([]int64{n.readers.Author}, n.readers.Sent...)
	}
	e.Readers = n.readers
	return e, err
}

// tellsFree tells those at the place of a root that work or documents in it are free: each once, with the first
// that they do not know of already. Who only works there is not told.
func (w work) tellsFree(ctx context.Context, root int64) error {
	free, err := each[int64](ctx, w, freeInRoot, root, w.now-millis(rule.FreeFor))
	if err != nil || len(free) == 0 {
		return err
	}
	err = w.run(ctx, "update items set told_at = ? where id in (select value from json_each(?))", w.now, list(free))
	if err != nil {
		return err
	}
	e, err := w.atPlace(ctx, root)
	if err != nil {
		return err
	}
	e.Paths = nil
	all, _ := e.Heard()
	var told []int64
	for _, id := range free {
		if err != nil || len(told) == len(all) {
			break
		}
		if _, err = scanned(ctx, w, []any{&e.By.Agent, &e.By.Helper}, "select coalesce(freed_by, 0), freed_helper from items where id = ?", id); err != nil {
			return err
		}
		know, knowErr := each[int64](ctx, w, knowFree, id)
		tell, _ := e.Heard()
		tell = slices.DeleteFunc(tell, func(n rule.News) bool { return slices.Contains(told, n.Agent) || slices.Contains(know, n.Agent) })
		for _, n := range tell {
			told = append(told, n.Agent)
		}
		err = cmp.Or(knowErr, w.says(ctx, id, tell, rule.Frees))
	}
	return err
}

// says tells all this news for one reason.
func (w work) says(ctx context.Context, item int64, news []rule.News, why rule.Why) error {
	for i := range news {
		news[i].Why = why
	}
	return w.spread(ctx, &wave{}, item, news)
}

// still says whether a root is one of those that a query finds, in the save that acts on it.
func (w work) still(ctx context.Context, query string, root int64) (bool, error) {
	all, err := each[int64](ctx, w, query, w.now, millis(rule.OffAfter), w.now-millis(rule.UnkeptFor))
	return slices.Contains(all, root), err
}

// unkept calls out a root that nobody has had for long, unless somebody took it just now.
func (w work) unkept(ctx context.Context, root int64) error {
	if is, err := w.still(ctx, unkeptRoots, root); err != nil || !is {
		return err
	}
	return w.callsOut(ctx, root)
}

// callsOut tells all who can read a root that nobody has it, nor any unfinished work in it.
func (w work) callsOut(ctx context.Context, root int64) error {
	err := w.run(ctx, "update items set called_at = ? where id = ?", w.now, root)
	if err != nil {
		return err
	}
	e, err := w.atPlace(ctx, root)
	if err == nil && e.Readers.Everybody { // it wakes those at the place, and all others find it
		e.Paths, err = each[int64](ctx, w, everybody)
	}
	if err != nil {
		return err
	}
	news, _ := e.Heard()
	return w.says(ctx, root, news, rule.Unkept)
}

// asksUser puts a root before the user that nobody took after it was called out.
func (w work) asksUser(ctx context.Context, root int64) error {
	if is, err := w.still(ctx, askedRoots, root); err != nil || !is {
		return err
	}
	err := w.run(ctx, "update items set user_at = ? where id = ?", w.now, root)
	if err != nil {
		return err
	}
	return w.says(ctx, root, []rule.News{{Agent: rule.User, Wakes: true}}, rule.Unkept)
}

// calledAtOnce calls out the roots among these that lost their owner with its name, where nobody else has
// anything in them, or finished something in the last days. Whoever hears that is not told once more that work in them is free.
func (w work) calledAtOnce(ctx context.Context, freed []int64, owner int64) error {
	roots, err := each[int64](ctx, w, lostRoots, list(freed), owner, w.now-millis(rule.UnkeptFor))
	for _, root := range roots {
		if err == nil {
			err = w.run(ctx, "update items set told_at = ?3 where root = ?1 and id in (select value from json_each(?2))", root, list(freed), w.now)
		}
		if err == nil {
			err = w.callsOut(ctx, root)
		}
	}
	return err
}

const (
	everybody = "select id from agents where id > 1 and ended_at is null order by name"
	overDays  = "select distinct item from needs indexed by needs_day where day_at <= ?3 and day_at is not null and met_at is null and day_at <= ?1 and " + beating + " limit 1000"
	// untold are the free ones that nobody at the place has heard of: work that can start, or a document.
	untold = `i.free_at is not null and i.told_at is null and i.owner is null
		and (i.document = 1 and i.state is null or i.state = 'open' and i.ready_at <= ?3` + noWorkIn + ")"
	freeRoots  = "select distinct i.root from items i indexed by items_untold where i.free_at <= ?3 and " + beating + " and " + untold + " limit 1000"
	freeInRoot = `select i.id from items i indexed by items_root where i.root = ?1 and i.free_at <= ?2 and i.told_at is null and i.owner is null
		and (i.document = 1 and i.state is null or i.state = 'open' and i.ready_at <= ?2` + noWorkIn + ") order by i.first desc, i.id"
	// knowFree are those whom the posting of ?1 has woken when it could start already.
	knowFree = `select n.agent from news n cross join items i on i.id = n.item where n.item = ?1 and n.wakes = 1 and i.ready_at = i.created_at and not exists(select 1 from moves m where m.item = i.id)`
	// nobodys says of a root r with unfinished work in it that nobody has it, nor any of that.
	nobodys = `r.owner is null and not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open') and u.owner is not null)`
	// quiet says of it that nobody finished any work in it since ?3, nor gave any back or put it there.
	quiet = `not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('done', 'dropped') and u.rests_at > ?3)
		and not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open') and u.free_at > ?3)`
	unkeptRoots = `select r.id from (select distinct root from items indexed by items_unowned where free_at is not null and state in ('idea', 'open') and free_at <= ?3) o cross join items r on r.id = o.root
		where ` + beating + " and r.called_at is null and r.kept = 0 and " + nobodys + " and " + quiet + " limit 1000"
	askedRoots = `select r.id from items r indexed by items_called where r.called_at <= ?3 and r.user_at is null and r.called_at is not null and ` + beating + " and " + nobodys + " and " + quiet + `
		and exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open')) limit 1000`
	lostRoots = `select r.id from json_each(?1) cross join items r on r.id = value where r.parent is null and r.state in ('idea', 'open') and ` + nobodys + `
		and not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('done', 'dropped') and u.rests_at > ?3 and u.owner is not ?2)`
)
