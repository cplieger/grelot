//go:build linux

package store

import (
	"context"
	"slices"

	"github.com/cplieger/go/storewire/settingsapi"
)

// Sweep ends the roots whose time is over, each with all that lies in it and in a
// save of its own, and takes away what was left of others, and returns them.
func (s *Store) Sweep(ctx context.Context) ([]int64, error) {
	due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
		if ok, err := w.mayEnd(ctx); err != nil || !ok {
			return nil, err
		}
		return each[int64](ctx, w, overRoots, w.now)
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

// mayEnd says that something may end by its time: not while nobody has confirmed the settings, also where an item has a lifetime of its
// own. After a restore they are those of another day, and nobody has seen yet what is there.
func (w work) mayEnd(ctx context.Context) (bool, error) {
	return settingsapi.Confirmed(ctx, w.Tx, settingsapi.Deletes)
}

// end ends a root, or takes away what was left of one, when its time is still over.
func (w work) end(ctx context.Context, id int64) (bool, error) {
	err := w.run(ctx, endLeft+" and id = ?4", millis(w.keep.Left), w.spared, w.reprieve(), id) // that may have changed
	var left, over bool
	if err == nil {
		left, err = scanned(ctx, w, []any{&over}, "select coalesce(ends_at <= ?2, 0) from items where id = ?1 and left_over = 1", id, w.now)
	}
	if err != nil || left && !over {
		return false, err
	}
	if left {
		return true, w.run(ctx, endRoot, id)
	}
	r, found, err := w.ending(ctx, id)
	if err != nil || !found {
		return false, err
	}
	if end, ends := w.endOf(&r); !ends || end.After(w.time()) {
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
	overRoots = "select id from items where ends_at <= ? order by ends_at limit 1000"
)
