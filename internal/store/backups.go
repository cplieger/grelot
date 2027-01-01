//go:build linux

package store

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
)

// App is how the names of the backups begin.
const App = "grelot"

// Backup is how the backups are made. open gives the files as they are open now, or nil.
func (c Config) Backup(open func() *sqlitestore.Set) backup.Config {
	return backup.Config{
		Store: c.library(), App: App, Program: "grelotd", Dir: c.backups(), Logger: c.Logger, Open: open,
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
	if st.Gone {
		err = sqlitestore.ErrGone
	}
	return err == nil && st.MaxBytes != sqlitestore.NoLimit && st.Bytes-st.FreeBytes >= st.MaxBytes/10*9, err
}

// Kept is how many backups stay by the settings of a store that is closed, for a command that makes one. When nobody can read that,
// or for the day after somebody has chosen fewer, all stay.
func (c Config) Kept(ctx context.Context) map[string]backup.Keep {
	kept := KeepAll()
	_ = c.look(ctx, func(ctx context.Context, sections *Settings, tx *sqlitestore.Tx) error {
		keep, err1 := sections.backups(ctx, tx)
		spared, err2 := settingsapi.SparedBefore(ctx, tx, sections.Backups.Name)
		if err1 == nil && err2 == nil && spared.IsZero() {
			kept = keep
		}
		return errors.Join(err1, err2)
	})
	return kept
}

// Chosen are the settings by which a closed store deletes something, for a command that says what counts now, and whether somebody
// has confirmed them.
func (c Config) Chosen(ctx context.Context) (k Keeping, b backupapi.Settings, confirmed bool, err error) {
	err = c.look(ctx, func(ctx context.Context, sections *Settings, tx *sqlitestore.Tx) error {
		keeping, err1 := sections.Keeping.Get(ctx, tx)
		backups, err2 := sections.Backups.Get(ctx, tx)
		is, err3 := settingsapi.Confirmed(ctx, tx, settingsapi.Deletes)
		k, b, confirmed = keeping, backups, is
		return errors.Join(err1, err2, err3)
	})
	return k, b, confirmed && err == nil, err
}

// look reads a store that is closed, and neither makes nor updates one.
func (c Config) look(ctx context.Context, read func(context.Context, *Settings, *sqlitestore.Tx) error) error {
	files, err := sqlitestore.Examine(ctx, c.library())
	if err != nil {
		return err
	}
	if slices.ContainsFunc(files, func(x sqlitestore.Examined) bool { return x.Err != nil || x.Behind }) {
		return errors.New("the store cannot be read as it is")
	}
	sections := NewSettings()
	set, err := sqlitestore.Open(ctx, c.with(sections))
	if err != nil {
		return err
	}
	defer func() { _ = set.Close(context.WithoutCancel(ctx)) }()
	db, err := set.DB(FileName)
	if err != nil {
		return err
	}
	return db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error { return read(ctx, sections, tx) })
}

// backupNumbers are the fields that say how many backups of each kind stay.
var backupNumbers = []string{"nightly", "by_hand", "by_key"}

// all is more backups than anybody has.
const all = math.MaxInt32

// KeepAll has every backup stay.
func KeepAll() map[string]backup.Keep {
	return both(backup.Keep{Nightly: all, ByHand: all, ByKey: all})
}

// keeps is how many backups stay, for the library: all of a kind whose number is among bad, that this version no longer takes.
func keeps(b backupapi.Settings, bad errcode.FieldErrors) map[string]backup.Keep {
	of := func(path string, n backupapi.Kept) int {
		switch {
		case notTaken(bad, path):
			return all
		case n == 0:
			return backup.None
		}
		return int(n)
	}
	return both(backup.Keep{Nightly: of(backupNumbers[0], b.Nightly), ByHand: of(backupNumbers[1], b.ByHand), ByKey: of(backupNumbers[2], b.ByKey)})
}

func both(k backup.Keep) map[string]backup.Keep {
	return map[string]backup.Keep{FileName: k, PeopleName: k}
}

// backups is how many stay by the settings, for a command. The server leaves that to the library.
func (s *Settings) backups(ctx context.Context, q sqlitestore.Queryer) (map[string]backup.Keep, error) {
	if ok, err := settingsapi.Confirmed(ctx, q, settingsapi.Deletes); err != nil || !ok {
		return KeepAll(), err
	}
	b, bad, err := taken(ctx, q, s.Backups, backupNumbers)
	return keeps(b, bad), err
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
