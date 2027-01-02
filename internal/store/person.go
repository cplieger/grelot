//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// What only the user can do with an item. The server lets nobody else ask for it.

// Keep has nobody ask any more whether an unfinished root that nobody looks after shall stay. It is asked again once somebody had
// something of it.
func (s *Store) Keep(ctx context.Context, id int64) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		n, err := w.item(ctx, rule.User, id)
		if err == nil {
			err = w.run(ctx, "update items set kept = 1 where id = ?", n.root)
		}
		return w.runIf(ctx, err, "delete from news where agent = ? and item = ? and why = ?", rule.User, n.root, rule.Unkept)
	})
}

// Delete takes an item away for good, with all that lies in it and whatever else would stay of it. Unfinished work in it counts as
// dropped and open questions as closed for all that waits for them. It says how many items that were.
func (s *Store) Delete(ctx context.Context, id int64) (int64, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (gone int64, err error) {
		by := rule.Who{Agent: rule.User}
		n, err := w.reached(ctx, by, id)
		if err != nil {
			return 0, err
		}
		if _, err = w.dropWork(ctx, n, by, ""); err != nil {
			return 0, err
		}
		v := &wave{by: by}
		if err = w.closesAll(ctx, v, id); err == nil {
			_, err = scanned(ctx, w, []any{&gone}, "with"+inThis+" select count(*) from tree", id)
		}
		err = w.runIf(ctx, err, "delete from items where id in (with"+inThis+" select id from tree)", id)
		err = w.runIf(ctx, err, wipes, w.now)
		if err == nil {
			err = w.withoutPart(ctx, v, n)
		}
		if err == nil {
			w.happened("items.item.deleted", "item_id", id, "items", gone)
		}
		return gone, err
	})
}

// withoutPart counts anew what an item that is gone was counted in.
func (w work) withoutPart(ctx context.Context, v *wave, gone node) error {
	if gone.parent != 0 {
		if err := w.settle(ctx, v, gone.parent); err != nil {
			return err
		}
		if err := w.reckon(ctx, gone.root); err != nil {
			return err
		}
	}
	return w.recountUser(ctx)
}

// closesAll closes the open questions in an item, and that item if it is one.
func (w work) closesAll(ctx context.Context, v *wave, id int64) error {
	open, err := each[int64](ctx, w, openQuestionsIn, id)
	for _, q := range open {
		if err == nil {
			err = w.closes(ctx, v, q)
		}
	}
	return err
}

const openQuestionsIn = "with" + inThis + " select i.id from tree cross join items i on i.id = tree.id where i.asks = 1 and i.closed_at is null and i.taken_back_at is null"
