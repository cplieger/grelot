//go:build linux

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Beat notes that the server runs, once a minute. When the clock went further than
// [rule.OffAfter] since the last beat, or back by as much, every deadline moves by
// that time, which Beat returns.
func (s *Store) Beat(ctx context.Context) (off time.Duration, err error) {
	return saved(ctx, s, func(ctx context.Context, w work) (time.Duration, error) { return w.beat(ctx, rule.OffAfter) })
}

// beating says that the last beat is no further away from ?1 than ?2.
const beating = "(select abs(?1 - ran_at) <= ?2 from clock)"

// start is the first save after the store was opened. A restored backup moves its
// deadlines whatever its age.
func (w work) start(ctx context.Context) error {
	if _, err := w.beat(ctx, rule.OffAtStart); err != nil {
		return err
	}
	if err := w.run(ctx, "update agents set signalled_at = null where signalled_at is not null"); err != nil {
		return err
	}
	return w.run(ctx, "update agents set "+unwatched+" where asleep_at is null and ended_at is null and id > 1", nil, w.now, millis(rule.NameLasts))
}

func (w work) beat(ctx context.Context, most time.Duration) (off time.Duration, err error) {
	type row struct {
		ran      int64
		restored bool
	}
	last, found, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (v row, err error) {
		err = r.Scan(&v.ran, &v.restored)
		return v, err
	}, "select ran_at, restored from clock")
	if err != nil {
		return 0, err
	}
	if !found {
		// Not in the step that makes the tables: SQLite measures them right after it,
		// and would take agents for a table of one row for good.
		err = w.run(ctx, "insert into agents(id, name, description, heard_at, described_at, created_at) values(?, 'user', '', ?2, ?2, ?2)", rule.User, w.now)
	}
	if err != nil {
		return 0, err
	}
	gap := time.Duration(w.now-last.ran) * time.Millisecond
	if found && (gap.Abs() > most || last.restored) {
		off = gap
		err = w.move(ctx, millis(off))
	}
	if err != nil {
		return 0, err
	}
	return off, w.run(ctx, "insert into clock(only, ran_at, mark) values(1, ?, "+newMark+") on conflict do update set ran_at = excluded.ran_at, restored = 0", w.now)
}

// move puts every deadline later by some milliseconds. The end of a root is worked
// out from the last word in it, and from when it was opened or its last work
// finished. So those move as well, on the root alone: when a question was closed or
// work finished stays true.
func (w work) move(ctx context.Context, by int64) error {
	for _, query := range []string{
		`update items set
			said_at = max(said_at, coalesce((select max(q.closed_at) from items q indexed by items_asks where q.root = items.id and q.asks = 1), 0)) + ?1,
			opened_at = nullif(max(coalesce(opened_at, 0), coalesce((select max(f.finished_at) from items f indexed by items_work where f.root = items.id and f.state is not null), 0)), 0) + ?1,
			ends_at = ends_at + ?1
			where parent is null`,
		`update items set closes_at = closes_at + ?1 where closes_at is not null and closed_at is null`,
		`update items set free_at = free_at + ?1, called_at = called_at + ?1 where free_at is not null or called_at is not null`,
		`update agents set ends_at = ends_at + ?1`,
		`update names set until_at = until_at + ?1 where until_at is not null`,
	} {
		if err := w.run(ctx, query, by); err != nil {
			return err
		}
	}
	return nil
}
