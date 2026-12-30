//go:build linux

package store

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/rule"
)

// App is how the names of the backups begin.
const App = "grelot"

// Backup is how the backups of the store are made. open gives the store as it is open now, or nil. Before the one of a night, what
// was taken back until then leaves the file, see [Store.Night].
func (c Config) Backup(open func() *Store) backup.Config {
	return backup.Config{
		Store: c.library(), App: App, Dir: c.backups(), Logger: c.Logger,
		Open: func() *sqlitestore.Set {
			if s := open(); s != nil {
				return s.set
			}
			return nil
		},
		Before: func(ctx context.Context) error {
			s := open()
			if s == nil {
				return nil
			}
			_, err := s.Night(ctx, 0)
			return err
		},
	}
}

func (c Config) backups() string { return filepath.Join(c.Dir, "backups") }

// Lost reports whether [Open] has failed since the store is not there or cannot be read, and only a person can say what comes in
// its place.
func Lost(err error) bool {
	for _, lost := range []error{sqlitestore.ErrMissing, sqlitestore.ErrDamaged, sqlitestore.ErrCopied, sqlitestore.ErrLogMissing} {
		if errors.Is(err, lost) {
			return true
		}
	}
	return false
}

// Ran is when the server ran last before the store was opened, and long ago for a new store. In one that was put back it is
// when the backup was made.
func (s *Store) Ran() time.Time { return s.ran }

// Examine reads all of the file, while saves go on. It has no words about one that is in order.
func (s *Store) Examine(ctx context.Context) (problems []string, err error) { return s.db.Check(ctx) }

// Wrong are the codes of the library for what is wrong with the file now.
func (s *Store) Wrong(ctx context.Context) ([]string, error) {
	st, err := s.db.State(ctx)
	return st.Conditions(), err
}

// Night does once a night what makes the file smaller and leaves no words in it that are gone: it thins out the older versions of
// documents, and writes the file anew when a message was taken back since the last time, or versions were deleted by hand. Saves
// wait for that, some seconds in a large store. It says whether it did. The night begins at [rule.NightAt], and late after that for
// one that asks only in case the backup has not.
func (s *Store) Night(ctx context.Context, late time.Duration) (bool, error) {
	var wiped, thinned maybe
	_, err := seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		return scanned(ctx, w, []any{&wiped, &thinned}, "select wiped_at, thinned_at from clock")
	})
	now := s.now()
	due := func(last maybe) bool { return !now.Before(rule.Night(last.In(now.Location())).Add(late)) }
	if err == nil && due(thinned) {
		err = s.save(ctx, func(ctx context.Context, w work) error { return w.thins(ctx) })
	}
	if err != nil || wiped.IsZero() || !due(wiped) {
		return false, err
	}
	began := time.Now()
	if err := s.db.Rewrite(ctx); err != nil {
		return false, err
	}
	s.log.InfoContext(ctx, "store.rewrite.done", "seconds", time.Since(began).Seconds())
	return true, s.save(ctx, func(ctx context.Context, w work) error { // what was taken back since then waits for the next night
		return w.run(ctx, "update clock set wiped_at = iif(wiped_last_at >= ?, wiped_last_at, null)", now.UnixMilli())
	})
}
