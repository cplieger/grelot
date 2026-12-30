//go:build linux

package store

import (
	"context"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// Beat notes that the server runs, once a minute.
func (s *Store) Beat(ctx context.Context) error {
	return s.save(ctx, func(ctx context.Context, w work) error { return w.run(ctx, beat, w.now) })
}

const beat = "insert into clock(only, ran_at, mark) values(1, ?, " + newMark + ") on conflict do update set ran_at = excluded.ran_at, restored = 0"

// start is the first save after the store was opened.
func (w work) start(ctx context.Context) error {
	if err := w.run(ctx, "update agents set signalled_at = null where signalled_at is not null"); err != nil {
		return err
	}
	return w.run(ctx, "update agents set "+unwatched+" where asleep_at is null and ended_at is null and id > 1", nil, w.started, millis(rule.NameLasts))
}

// catchUp is the beginning of every save. When the clock went further than most since the last beat, or back by as much, every
// deadline moves by that time before anything is compared with the clock or written down by it. Those of a restored backup move
// whatever its age.
func (w work) catchUp(ctx context.Context, most time.Duration) (off time.Duration, err error) {
	var ran int64
	var restored bool
	known, err := scanned(ctx, w, []any{&ran, &restored}, "select ran_at, restored from clock")
	if off = time.Duration(w.now-ran) * time.Millisecond; err != nil || known && !restored && off.Abs() <= most {
		return 0, err
	}
	if !known {
		return 0, w.run(ctx, beat, w.now)
	}
	return off, w.runIf(ctx, w.move(ctx, millis(off)), beat, w.now)
}

// move puts every deadline later by some milliseconds, and all that one is worked out from.
// When work was finished stays true: rests_at moves in its place.
func (w work) move(ctx context.Context, by int64) error {
	for _, query := range []string{
		`update items set said_at = said_at + ?1, opened_at = opened_at + ?1, ends_at = ends_at + ?1 where parent is null`,
		`update items set rests_at = rests_at + ?1 where rests_at is not null`,
		`update items set closes_at = closes_at + ?1, all_at = all_at + ?1, enough_at = enough_at + ?1 where closes_at is not null and closed_at is null`,
		`update items set free_at = free_at + ?1, ready_at = ready_at + ?1, called_at = called_at + ?1 where free_at is not null or ready_at is not null or called_at is not null`,
		`update agents set ends_at = ends_at + ?1, turn_ends_at = turn_ends_at + ?1`,
		`update versions set aside_at = aside_at + ?1`,
		`update clock set thinned_at = thinned_at + ?1, wiped_at = wiped_at + ?1, wiped_last_at = wiped_last_at + ?1`,
		`update names set until_at = until_at + ?1 where until_at is not null`,
	} {
		if err := w.run(ctx, query, by); err != nil {
			return err
		}
	}
	return nil
}
