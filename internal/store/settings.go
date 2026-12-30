//go:build linux

package store

import (
	"context"
	"errors"
	"slices"
	"time"
	_ "time/tzdata" // the image has none

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/safetext"
)

// General is what holds for all of the app.
type General struct {
	TimeZone string `json:"time_zone"`
}

// Keeping is how long things stay.
type Keeping struct {
	MessageDays  int64 `json:"message_days"`
	EveryoneDays int64 `json:"everyone_days"`
	WorkDays     int64 `json:"work_days"`
	RecordDays   int64 `json:"record_days"` // 0 is for ever
	VersionDays  int64 `json:"version_days"`
	NameHours    int64 `json:"name_hours"`
}

// Size is how large the store may become.
type Size struct {
	MaxMB int64 `json:"max_mb"` // 0 is without a limit
}

// Paths is where all repositories lie, as every agent names it.
type Paths struct {
	Root string `json:"root"`
}

// Log is what the server says of itself.
type Log struct {
	Level string `json:"level"`
}

// Settings are the sections that a person saves. Those of one store belong to it alone.
type Settings struct {
	General *settings.Section[General]
	Keeping *settings.Section[Keeping]
	Size    *settings.Section[Size]
	Backups *settings.Section[backupapi.Settings]
	Paths   *settings.Section[Paths]
	Log     *settings.Section[Log]
	All     *settings.Settings
}

// span is what a number can be. A stored one that is outside of it deletes nothing, see [work.keeping].
type span struct {
	path   string
	lo, hi int64
	zero   bool // 0 is one too
}

func (s span) check(f settings.Findings, v int64) {
	if (v < s.lo || v > s.hi) && (v != 0 || !s.zero) {
		f.RefuseRange(s.path, errcode.Range{Min: new(s.lo), Max: new(s.hi), Of: errcode.RangeValue}, s.path)
	}
}

// NewSettings are the sections before anybody has saved one.
func NewSettings() *Settings {
	const year = 365
	s := &Settings{
		General: &settings.Section[General]{
			Name: "general", Default: func() General { return General{TimeZone: "UTC"} },
			Check: func(f settings.Findings, g General) {
				if _, err := time.LoadLocation(g.TimeZone); err != nil || g.TimeZone == "" || g.TimeZone == "Local" {
					f.Refuse("time_zone", errcode.FieldUnknown, "time_zone")
				}
			},
		},
		Keeping: &settings.Section[Keeping]{
			Name: "keeping",
			Default: func() Keeping {
				d, days := rule.Default, func(d time.Duration) int64 { return int64(d / (24 * time.Hour)) }
				return Keeping{days(d.Message), days(d.Everyone), days(d.Work), days(d.Left), days(d.Version), int64(d.Name / time.Hour)}
			},
			Check: func(f settings.Findings, k Keeping) {
				span{"message_days", 1, year, false}.check(f, k.MessageDays)
				span{"everyone_days", 1, year, false}.check(f, k.EveryoneDays)
				span{"work_days", 1, year, false}.check(f, k.WorkDays)
				span{"record_days", 30, 10 * year, true}.check(f, k.RecordDays)
				span{"version_days", 1, year, false}.check(f, k.VersionDays)
				span{"name_hours", 2, 720, false}.check(f, k.NameHours)
			},
		},
		Size: &settings.Section[Size]{
			Name: "store", Check: func(f settings.Findings, s Size) { span{"max_mb", 100, 1_000_000, true}.check(f, s.MaxMB) },
		},
		Backups: backupapi.Section(),
		Paths: &settings.Section[Paths]{
			Name: "paths", Default: func() Paths { return Paths{Root: protopath.DefaultRoot} },
			Check: func(f settings.Findings, p Paths) {
				if !protopath.IsCanonical(p.Root) || p.Root == "/" || len(p.Root) > 256 || safetext.Line(p.Root) != p.Root {
					f.Refuse("root", errcode.FieldMalformed, "root")
				}
			},
		},
		Log: &settings.Section[Log]{
			Name: "log", Local: true, Default: func() Log { return Log{Level: "info"} },
			Check: func(f settings.Findings, l Log) {
				if !slices.Contains([]string{"debug", "info", "warn", "error"}, l.Level) {
					f.Refuse("level", errcode.FieldUnknown, "level")
				}
			},
		},
	}
	var err error
	s.All, err = settings.New(App, nil, s.General, s.Keeping, s.Size, s.Backups, s.Paths, s.Log)
	if err != nil {
		panic(err) // the sections above do not fit, whatever is stored
	}
	return s
}

// Rule is what these numbers say. bad are the fields that this version no longer takes: nothing ends by them until a person has
// saved them again.
func (k *Keeping) Rule(bad errcode.FieldErrors) rule.Keeping {
	const day = 24 * time.Hour
	of := func(path string, n int64, unit time.Duration) time.Duration {
		if slices.ContainsFunc(bad, func(f errcode.Field) bool { return f.Path == path }) {
			return 0
		}
		return time.Duration(n) * unit
	}
	return rule.Keeping{
		Message: of("message_days", k.MessageDays, day), Everyone: of("everyone_days", k.EveryoneDays, day), Work: of("work_days", k.WorkDays, day),
		Left: of("record_days", k.RecordDays, day), Version: of("version_days", k.VersionDays, day), Name: of("name_hours", k.NameHours, time.Hour),
	}
}

// keeping is how long things stay at the moment of this save or read.
func (w work) keeping(ctx context.Context) (rule.Keeping, error) {
	st, err := w.sections.Keeping.Get(ctx, w.Tx)
	if err != nil {
		return rule.Keeping{}, err
	}
	return st.Value.Rule(st.Invalid), nil
}

// Settings are the sections of this store.
func (s *Store) Settings() *Settings { return s.sections }

// Set are the settings of a store as they are now.
type Set struct {
	Zone    *time.Location
	Root    string
	Level   string
	Keeping rule.Keeping
	MaxMB   int64
	Backups backupapi.Settings
}

// Now reads the settings.
func (s *Store) Now(ctx context.Context) (Set, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (out Set, err error) {
		general, err1 := s.sections.General.Get(ctx, w.Tx)
		size, err2 := s.sections.Size.Get(ctx, w.Tx)
		backups, err3 := s.sections.Backups.Get(ctx, w.Tx)
		paths, err4 := s.sections.Paths.Get(ctx, w.Tx)
		log, err5 := s.sections.Log.Get(ctx, w.Tx)
		out.Keeping, err = w.keeping(ctx)
		out.Root, out.Level, out.MaxMB, out.Backups = paths.Value.Root, log.Value.Level, size.Value.MaxMB, backups.Value
		out.Zone, _ = time.LoadLocation(general.Value.TimeZone)
		if out.Zone == nil {
			out.Zone = time.UTC // a name that this version does not know any more
		}
		return out, errors.Join(err, err1, err2, err3, err4, err5)
	})
}

// zone is the one that a day of the user is counted in.
func (w work) zone(ctx context.Context) (*time.Location, error) {
	st, err := w.sections.General.Get(ctx, w.Tx)
	if err != nil {
		return nil, err
	}
	if z, err := time.LoadLocation(st.Value.TimeZone); err == nil {
		return z, nil
	}
	return time.UTC, nil
}

// Shorten works out anew when everything ends, in the save that has changed how long things stay. What would end at once has
// [rule.Regret] more.
func (s *Store) Shorten(ctx context.Context, tx *sqlitestore.Tx) error {
	w := s.work(tx)
	if _, err := w.begin(ctx, s.gap); err != nil {
		return err
	}
	w.shortened = w.now
	var before int64
	_, err := scanned(ctx, w, []any{&before}, "select name_ms from clock")
	err = w.runIf(ctx, err, "update clock set shortened_at = ?1, name_ms = ?2, thinned_at = ?3", w.now, millis(w.keep.ForNames()), w.now+millis(rule.Regret))
	err = w.runIf(ctx, err, "update agents set ends_at = max(ends_at + ?1, iif(ends_at + ?1 <= ?2, ?2 + ?3, 0)) where ended_at is null and id > 1", millis(w.keep.ForNames())-before, w.now, millis(rule.Regret))
	err = w.runIf(ctx, err, endLeft, w.now, millis(w.keep.Left), w.shortened, millis(rule.Regret))
	if err != nil {
		return err
	}
	return w.roots(ctx, func(e *anEnding) error {
		var end any
		if t, ends := w.endOf(&e.Root); ends {
			end = t.UnixMilli()
		}
		return w.run(ctx, "update items set ends_at = ?2 where id = ?1 and ends_at is not ?2", e.id, end)
	})
}

// roots does something with what the end of each root hangs on.
func (w work) roots(ctx context.Context, do func(*anEnding) error) error {
	all, err := sqlitestore.All(ctx, w, scanEnding, endFacts)
	for i := range all {
		e := &all[i]
		if err == nil && e.some && !e.Unfinished && !e.Document {
			e.Unread, err = w.unreadIn(ctx, e.id)
		}
		if err == nil {
			err = do(e)
		}
	}
	return err
}

// Fewer is what would end at the next look of the clock if these were the numbers, for each of them alone: how many messages,
// messages to everybody, finished work, lines of what is left, older versions and names.
type Fewer struct{ Message, Everyone, Work, Left, Version, Name int }

// Ending counts what a save of other numbers would end. It changes nothing.
func (s *Store) Ending(ctx context.Context, q sqlitestore.Queryer, k rule.Keeping) (n Fewer, err error) {
	tx, ok := q.(*sqlitestore.Tx)
	if !ok {
		return n, errors.New("the settings are looked at outside of the store")
	}
	w := s.work(tx)
	now := w.time()
	err = w.roots(ctx, func(e *anEnding) error {
		if end, ends := e.Ends(&k); !ends || end.After(now) || e.ends.Valid && e.ends.V <= w.now {
			return nil
		}
		switch {
		case !e.Finished.IsZero():
			n.Work++
		case e.Everyone:
			n.Everyone++
		default:
			n.Message++
		}
		return nil
	})
	if err != nil {
		return n, err
	}
	_, err = scanned(ctx, w, []any{&n.Left, &n.Version, &n.Name}, wouldEnd, w.now, millis(k.Left), millis(k.Version), millis(k.ForNames()))
	return n, err
}

const wouldEnd = `select iif(?2 = 0, 0, (select count(*) from items r indexed by items_over join items i on i.root = r.id where r.over_at + ?2 <= ?1 and ` + isLine + `)),
	iif(?3 = 0, 0, (select count(*) from versions where aside_at <= ?1 - ?3 and 1 not in (title_by, text_by))),
	(select count(*) from agents where ended_at is null and id > 1 and ends_at - (select name_ms from clock) + ?4 <= ?1)`

// Stored are how many places have a path: of items, of agents and of repositories.
func (s *Store) Stored(ctx context.Context, q sqlitestore.Queryer) (n int, err error) {
	n, _, err = sqlitestore.One(ctx, q, value[int], "select (select count(*) from items where path is not null) + (select count(*) from places where path is not null) + (select count(*) from repositories)")
	return n, err
}
