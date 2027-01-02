//go:build linux

package store

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
)

// App is how the names of the backups begin.
const App = "grelot"

// Backup is how the backups are made. open gives the files as they are open now, or nil.
func (c Config) Backup(open func() *sqlitestore.Set) backup.Config {
	return backup.Config{
		Store: c.library(), App: App, Program: "grelotd", Dir: c.backups(), Logger: c.Logger, Open: open,
		Settings: map[string]*settings.Settings{FileName: NewSettings().All},
	}
}

func (c Config) backups() string { return filepath.Join(c.Dir, "backups") }

// Lost reports whether [Open] has failed since the store is not there or cannot be read, and only a person can say what comes in
// its place.
func Lost(err error) bool {
	for _, lost := range []error{sqlitestore.ErrMissing, sqlitestore.ErrLost, sqlitestore.ErrDamaged, sqlitestore.ErrCopied, sqlitestore.ErrLogMissing} {
		if errors.Is(err, lost) {
			return true
		}
	}
	return false
}

// Ran is when the server ran last before the store was opened, and long ago for a new store. In one that was put back it is
// when the backup was made.
func (s *Store) Ran() time.Time { return s.ran }

// Limit is how large the store may become, 0 for no limit. The library gets none: at its own not even the user could say
// something, and no name would end.
func (s *Store) Limit(mb int64) { s.db.SoftLimit(mb << 20) }

// Full says that the store has nine tenths of the size that it may have.
func (s *Store) Full(ctx context.Context) (bool, error) {
	st, err := s.db.State(ctx)
	if err = cmp.Or(err, st.Why); st.Gone {
		err = sqlitestore.ErrGone
	}
	return err == nil && st.MaxBytes != sqlitestore.NoLimit && st.Bytes-st.FreeBytes >= st.MaxBytes/10*9, err
}

// Confirmed says whether somebody has seen the settings by which a closed store deletes something. In one that cannot be read nobody has.
func (c Config) Confirmed(ctx context.Context) (is bool) {
	err := sqlitestore.ReadClosed(ctx, c.library(), FileName, func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		is, err = settingsapi.Confirmed(ctx, tx, settingsapi.Deletes)
		return err
	})
	return is && err == nil
}

// Night does once a night what makes the file smaller and leaves no words in it that are gone: it thins out the older versions of
// documents, and writes the file anew when a message was taken back since the last time, or versions were deleted by hand. Saves
// wait for that, some seconds in a large store, and it waits for a backup under way, however long. It says whether it did. With a time
// zone that this version does not take, no version goes by a wrong day, and the rest goes by the clock of the container.
func (s *Store) Night(ctx context.Context) (bool, error) {
	var now time.Time
	due := func(last maybe) bool { return !now.Before(rule.Night(last.In(now.Location()))) }
	var wiped maybe
	err := s.save(ctx, func(ctx context.Context, w work) error {
		var thinned maybe
		_, err := scanned(ctx, w, []any{&wiped, &thinned}, "select wiped_at, thinned_at from clock")
		if err != nil {
			return err
		}
		zone, err := w.zone(ctx)
		unknown := errors.Is(err, settings.ErrInvalid)
		if unknown {
			zone, err = time.Local, nil
		}
		if err != nil {
			return err
		}
		if now = w.time().In(zone); unknown || !due(thinned) {
			return nil
		}
		return w.thins(ctx, zone)
	})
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
