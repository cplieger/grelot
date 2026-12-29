//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Due does for work what the time brings, once a minute, each thing once: a day has come that work waited
// for; nobody has taken work that is free for [rule.FreeFor]; nobody has unfinished work or anything in it
// for [rule.UnkeptFor], and then for as long again. Like [Store.EndNames] it does nothing while the last
// beat is further away than [rule.OffAfter].
func (s *Store) Due(ctx context.Context) error {
	for _, d := range []struct {
		query string
		after int64
		do    func(work, context.Context, int64) error
	}{
		{overDays, 0, work.dayHasCome},
		{freeRoots, millis(rule.FreeFor), work.tellsFree},
		{unkeptRoots, millis(rule.UnkeptFor), work.callsOut},
		{askedRoots, millis(rule.UnkeptFor), work.asksUser},
	} {
		due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
			return each[int64](ctx, w, d.query, w.now, millis(rule.OffAfter), w.now-d.after)
		})
		for _, id := range due {
			if err == nil {
				err = s.save(ctx, func(ctx context.Context, w work) error { return d.do(w, ctx, id) })
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (w work) dayHasCome(ctx context.Context, item int64) error {
	err := w.run(ctx, "update needs set met_at = day_at where item = ?1 and met_at is null and day_at <= ?2", item, w.now)
	if err == nil {
		err = w.refresh(ctx, &wave{}, item)
	}
	return err
}

// atPlace are those who would hear of something new at the place of a root, and who follows one of these
// items in it.
func (w work) atPlace(ctx context.Context, root int64, items ...int64) (e rule.Event, err error) {
	n, err := w.item(ctx, rule.User, root)
	if err != nil {
		return e, err
	}
	var path string
	var everyone bool
	if _, err = scanned(ctx, w, []any{&path, &everyone}, "select coalesce(path, ''), everyone from items where id = ?", root); err != nil {
		return e, err
	}
	if path != "" {
		if e, err = w.newAt(ctx, path, rule.Who{}, nil); err != nil {
			return e, err
		}
	}
	e.Readers = n.readers
	if everyone {
		e.Sent, err = each[int64](ctx, w, everybody)
	} else if path == "" {
		e.Sent = append([]int64{n.readers.Author}, n.readers.Sent...)
	}
	if err != nil {
		return e, err
	}
	followers, err := each[int64](ctx, w, followersOf, list(append(items, root)))
	e.Follow = append(e.Follow, followers...)
	return e, err
}

// tellsFree tells those at the place of a root that work or documents in it are free: with the one that
// comes first, however many there are.
func (w work) tellsFree(ctx context.Context, root int64) error {
	free, err := each[int64](ctx, w, freeInRoot, root, w.now-millis(rule.FreeFor))
	if err != nil || len(free) == 0 {
		return err
	}
	err = w.run(ctx, "update items set told_at = ? where id in (select value from json_each(?))", w.now, list(free))
	if err != nil {
		return err
	}
	_, above, err := w.above(ctx, free[0])
	if err != nil {
		return err
	}
	e, err := w.atPlace(ctx, root, above...)
	if err != nil {
		return err
	}
	e.Paths = nil // it wakes who follows the place, and is no news for who only works there
	return w.says(ctx, free[0], e, rule.Frees)
}

// says tells all of an event for one reason.
func (w work) says(ctx context.Context, item int64, e rule.Event, why rule.Why) error {
	news, _ := e.Heard()
	for i := range news {
		news[i].Why = why
	}
	return w.spread(ctx, &wave{}, item, news)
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
	return w.says(ctx, root, e, rule.Unkept)
}

// asksUser puts a root before the user that nobody took after it was called out.
func (w work) asksUser(ctx context.Context, root int64) error {
	err := w.run(ctx, "update items set user_at = ? where id = ?", w.now, root)
	if err != nil {
		return err
	}
	return w.spread(ctx, &wave{}, root, []rule.News{{Agent: rule.User, Why: rule.Unkept, Wakes: true}})
}

// calledAtOnce calls out the roots among these that lost their owner with its name, where nobody else has
// anything in them. Whoever hears that is not told once more that work in them is free.
func (w work) calledAtOnce(ctx context.Context, freed []int64) error {
	roots, err := each[int64](ctx, w, lostRoots, list(freed))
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
	// nobodys says of a root r with unfinished work in it that nobody has it, nor any of that.
	nobodys     = `r.owner is null and not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open') and u.owner is not null)`
	unkeptRoots = `select r.id from (select distinct root from items indexed by items_unowned where free_at is not null and state in ('idea', 'open') and free_at <= ?3) o cross join items r on r.id = o.root
		where ` + beating + " and r.called_at is null and r.kept = 0 and " + nobodys + ` and not exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open') and u.free_at > ?3) limit 1000`
	askedRoots = `select r.id from items r indexed by items_called where r.called_at <= ?3 and r.user_at is null and r.called_at is not null and ` + beating + " and " + nobodys + `
		and exists(select 1 from items u indexed by items_work where u.root = r.id and u.state in ('idea', 'open')) limit 1000`
	lostRoots = `select r.id from json_each(?1) cross join items r on r.id = value where r.parent is null and r.state in ('idea', 'open') and ` + nobodys
)
