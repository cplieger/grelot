//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Sweep ends the roots whose time is over, each with all that lies in it and in a
// save of its own, and returns them. Like [Store.EndNames] it finds nothing while the
// last beat is further away than [rule.OffAfter]: the next one moves every deadline.
func (s *Store) Sweep(ctx context.Context) ([]int64, error) {
	due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
		return each[int64](ctx, w, overRoots, w.now, millis(rule.OffAfter))
	})
	var gone []int64
	for _, id := range due {
		var over bool
		if over, err = saved(ctx, s, func(ctx context.Context, w work) (bool, error) { return w.end(ctx, id) }); err != nil {
			break
		}
		if over {
			gone = append(gone, id)
		}
	}
	return gone, err
}

// end ends a root when its time is still over. One with work or a question in it
// stays whole: what has to be left of those is not written yet.
func (w work) end(ctx context.Context, root int64) (bool, error) {
	r, alone, found, err := w.ending(ctx, root)
	if err != nil || !found {
		return false, err
	}
	if end, ends := r.Ends(); !ends || end.After(w.time()) {
		return false, w.reckon(ctx, root)
	}
	if !alone {
		return false, nil
	}
	return true, w.run(ctx, endRoot, root)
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
	endRoot   = "delete from items where root = ?"
)
