//go:build linux

package store

import (
	"context"
	"slices"

	"github.com/cplieger/grelot/internal/rule"
)

// Sweep ends the roots whose time is over, each with all that lies in it and in a
// save of its own, and takes away what was left of others, and returns them. Like [Store.EndNames] it finds nothing while the
// last beat is further away than [rule.OffAfter]: the next one moves every deadline.
func (s *Store) Sweep(ctx context.Context) ([]int64, error) {
	due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
		return each[int64](ctx, w, overRoots, w.now, millis(rule.OffAfter))
	})
	if err != nil {
		return nil, err
	}
	gone, err := oneByOne(ctx, s, due, func(w work, ctx context.Context, id int64) (int64, error) {
		over, failed := w.end(ctx, id)
		if !over {
			id = 0
		}
		return id, failed
	})
	return slices.DeleteFunc(gone, func(id int64) bool { return id == 0 }), err
}

// Night writes the file anew when a message was taken back since the last time and the next night has come, so that none of
// its words are left in it. Saves wait for that, some seconds in a large store. It says whether it did.
func (s *Store) Night(ctx context.Context) (bool, error) {
	wiped, err := seen(ctx, s, func(ctx context.Context, w work) (maybe, error) {
		var at maybe
		_, err := scanned(ctx, w, []any{&at}, "select wiped_at from clock")
		return at, err
	})
	now := s.now()
	if err != nil || wiped.IsZero() || now.Before(rule.Night(wiped.In(now.Location()))) {
		return false, err
	}
	if err := s.db.Rewrite(ctx); err != nil {
		return false, err
	}
	return true, s.save(ctx, func(ctx context.Context, w work) error { // what was taken back since then waits for the next night
		return w.run(ctx, "update clock set wiped_at = iif(wiped_last_at >= ?, wiped_last_at, null)", now.UnixMilli())
	})
}

// end ends a root, or takes away what was left of one, when its time is still over. The clock can have jumped since somebody
// looked, and nothing ends before the next beat has moved the deadlines.
func (w work) end(ctx context.Context, id int64) (bool, error) {
	if beats, _, err := one[bool](ctx, w, "select "+beating, w.now, millis(rule.OffAfter)); err != nil || !beats {
		return false, err
	}
	left, err := scanned(ctx, w, []any{new(int)}, "select 1 from items where id = ? and left_over = 1 and ends_at <= ?", id, w.now)
	if err != nil || left {
		return left, w.runIf(ctx, err, endRoot, id)
	}
	r, found, err := w.ending(ctx, id)
	if err != nil || !found {
		return false, err
	}
	if end, ends := r.Ends(); !ends || end.After(w.time()) {
		return false, w.reckon(ctx, id)
	}
	return true, w.leave(ctx, id)
}

// waitsFor works out anew the ends of what is private to an agent that has still to
// read something in it, when the agent went or came back.
func (w work) waitsFor(ctx context.Context, agent int64) error {
	return w.reckonAll(ctx, waiting, agent)
}

// reckonAll works out anew the ends of the roots that a query finds.
func (w work) reckonAll(ctx context.Context, query string, args ...any) error {
	roots, err := each[int64](ctx, w, query, args...)
	for _, root := range roots {
		if err == nil {
			err = w.reckon(ctx, root)
		}
	}
	return err
}

const (
	waiting = `select distinct i.root from news n join items i on i.id = n.item join items r on r.id = i.root
		where n.agent = ? and n.printed_at is null and r.path is null and r.everyone = 0`
	overRoots = "select id from items where ends_at <= ?1 and " + beating + " order by ends_at limit 1000"
)
