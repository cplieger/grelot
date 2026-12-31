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
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/grelot/internal/rule"
)

// App is how the names of the backups begin.
const App = "grelot"

// Backup is how the backups of the store are made. open gives the store as it is open now, or nil.
func (c Config) Backup(open func() *Store) backup.Config {
	return backup.Config{
		Store: c.library(), App: App, Program: "grelotd", Dir: c.backups(), Logger: c.Logger,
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
	switch most, used := s.most.Load(), st.Bytes-st.FreeBytes; {
	case err != nil || most == 0:
	case used >= most:
		codes = append(codes, sqlitestore.CondFull)
	case used >= most/10*8:
		codes = append(codes, sqlitestore.CondNearFull)
	}
	return codes, err
}

// Limit is how large the store may become, 0 for no limit. The library gets none: at its own not even the user could say
// something, and no name would end.
func (s *Store) Limit(mb int64) { s.most.Store(mb << 20) }

// Full says that the store has nine tenths of the size that it may have.
func (s *Store) Full(ctx context.Context) (bool, error) {
	most := s.most.Load()
	if most == 0 {
		return false, nil
	}
	st, err := s.db.State(ctx)
	return err == nil && st.Bytes-st.FreeBytes >= most/10*9, err
}

// Kept is how many backups stay by the settings of a store that is closed, for a command that makes one. When nobody can read that,
// all stay.
func (c Config) Kept(ctx context.Context) map[string]backup.Keep {
	kept := KeepAll()
	files, err := sqlitestore.Examine(ctx, c.library())
	if err != nil || slices.ContainsFunc(files, func(x sqlitestore.Examined) bool { return x.Err != nil || x.Behind }) {
		return kept
	}
	sections := NewSettings()
	set, err := sqlitestore.Open(ctx, c.with(sections))
	if err != nil {
		return kept
	}
	defer func() { _ = set.Close(context.WithoutCancel(ctx)) }()
	db, err := set.DB(FileName)
	if err != nil {
		return kept
	}
	_ = db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, keep, err := sections.backups(ctx, tx)
		if err == nil {
			kept = keep
		}
		return err
	})
	return kept
}

// all is more backups than anybody has.
const all = math.MaxInt32

// KeepAll has every backup stay.
func KeepAll() map[string]backup.Keep {
	return map[string]backup.Keep{FileName: {Nightly: all, ByHand: all, ByKey: all}}
}

// Keep is how many backups stay, for the library: all of a kind whose number is among bad, that this version no longer takes.
func Keep(b backupapi.Settings, bad errcode.FieldErrors) map[string]backup.Keep {
	of := func(path string, n backupapi.Kept) int {
		switch {
		case notTaken(bad, path):
			return all
		case n == 0:
			return backup.None
		}
		return int(n)
	}
	return map[string]backup.Keep{FileName: {Nightly: of("nightly", b.Nightly), ByHand: of("by_hand", b.ByHand), ByKey: of("by_key", b.ByKey)}}
}

// backups is the section of that name, with how many stay by it. The library checks its types alone, so what is out of its range is
// looked for here.
func (s *Settings) backups(ctx context.Context, q sqlitestore.Queryer) (backupapi.Settings, map[string]backup.Keep, error) {
	st, err := s.Backups.Get(ctx, q)
	if err != nil {
		return st.Value, nil, err
	}
	bad, err := httpwire.FieldsRefused(st.Value)
	bad = append(bad, st.Invalid...)
	if notTaken(bad, "hour") {
		st.Value.Hour = s.Backups.Default().Hour
	}
	return st.Value, Keep(st.Value, bad), err
}

// Night does once a night what makes the file smaller and leaves no words in it that are gone: it thins out the older versions of
// documents, and writes the file anew when a message was taken back since the last time, or versions were deleted by hand. Saves
// wait for that, some seconds in a large store, and it waits for a backup under way, however long. It says whether it did.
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
		if err != nil {
			return err
		}
		if now = w.time().In(zone); !due(thinned) {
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
