//go:build linux

package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"syscall"
	"time"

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
	codes := slices.DeleteFunc(st.Conditions(), func(c string) bool { return c == sqlitestore.CondDiskLow })
	free, all, unknown := s.disk(s.dir)
	if unknown == nil && (free < lowDisk || free < all/20 || free < st.Bytes) {
		codes = append(codes, sqlitestore.CondDiskLow)
	}
	return codes, err
}

// lowDisk is how much has to be free on the disk of the store, and a twentieth of it, before somebody is warned.
const lowDisk = 2 << 30

func diskOf(dir string) (free, all int64, err error) {
	var fs syscall.Statfs_t
	if err := syscall.Statfs(dir, &fs); err != nil {
		return 0, 0, err
	}
	return int64(fs.Bavail) * fs.Bsize, int64(fs.Blocks) * fs.Bsize, nil //nolint:gosec // no disk has so many
}

// Limit has the store grow no further than this, 0 for no limit.
func (s *Store) Limit(ctx context.Context, mb int64) error {
	s.most.Store(mb << 20)
	return s.db.Limit(ctx, mb<<20)
}

// Full says that the store has nine tenths of the size that it may have.
func (s *Store) Full(ctx context.Context) (bool, error) {
	most := s.most.Load()
	if most == 0 {
		return false, nil
	}
	st, err := s.db.State(ctx)
	return err == nil && st.Bytes-st.FreeBytes >= most/10*9, err
}

// Keep is how many backups stay, for the library.
func Keep(b backupapi.Settings) map[string]backup.Keep {
	of := func(n backupapi.Kept) int {
		if n == 0 {
			return backup.None
		}
		return int(n)
	}
	return map[string]backup.Keep{FileName: {Nightly: of(b.Nightly), ByHand: of(b.ByHand), ByKey: of(b.ByKey)}}
}

// Night does once a night what makes the file smaller and leaves no words in it that are gone: it thins out the older versions of
// documents, and writes the file anew when a message was taken back since the last time, or versions were deleted by hand. Saves
// wait for that, some seconds in a large store, and it waits for a backup under way, however long. It says whether it did.
func (s *Store) Night(ctx context.Context) (bool, error) {
	var wiped, thinned maybe
	zone, err := seen(ctx, s, func(ctx context.Context, w work) (*time.Location, error) {
		if _, err := scanned(ctx, w, []any{&wiped, &thinned}, "select wiped_at, thinned_at from clock"); err != nil {
			return nil, err
		}
		return w.zone(ctx)
	})
	if err != nil {
		return false, err
	}
	now := s.now().In(zone)
	due := func(last maybe) bool { return !now.Before(rule.Night(last.In(now.Location()))) }
	if due(thinned) {
		err = s.save(ctx, func(ctx context.Context, w work) error { return w.thins(ctx, now.Location()) })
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
