//go:build linux

package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/rule"
)

// App is how the names of the backups begin.
const App = "grelot"

// Backup is how the backups of the store are made. open gives the store as it is open now, or nil.
func (c Config) Backup(open func() *Store) backup.Config {
	return backup.Config{
		Store: c.library(), App: App, Dir: c.backups(), Logger: c.Logger,
		Open: func() *sqlitestore.Set {
			if s := open(); s != nil {
				return s.set
			}
			return nil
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

// Wrong are the codes of the library for what is wrong with the file now. With an error they are those that could be asked.
func (s *Store) Wrong(ctx context.Context) ([]string, error) {
	st, err := s.db.State(ctx)
	codes := st.Conditions()
	if err != nil && st.DiskBytes == 0 { // it was not measured
		codes = slices.DeleteFunc(codes, func(c string) bool { return c == sqlitestore.CondDiskLow })
	}
	return codes, err
}

// Night does once a night what makes the file smaller and leaves no words in it that are gone: it thins out the older versions of
// documents, and writes the file anew when a message was taken back since the last time, or versions were deleted by hand. Saves
// wait for that, some seconds in a large store, and it waits for a backup under way, however long. It says whether it did.
func (s *Store) Night(ctx context.Context) (bool, error) {
	var wiped, thinned maybe
	_, err := seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		return scanned(ctx, w, []any{&wiped, &thinned}, "select wiped_at, thinned_at from clock")
	})
	now := s.now()
	due := func(last maybe) bool { return !now.Before(rule.Night(last.In(now.Location()))) }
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
