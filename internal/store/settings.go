//go:build linux

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"
	_ "time/tzdata" // the image has none

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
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
	NameWaits    int64 `json:"name_waits_days"`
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
					f.Refuse("time_zone", errcode.FieldMalformed, "time_zone")
				}
			},
		},
		Keeping: &settings.Section[Keeping]{
			Name: "keeping",
			Default: func() Keeping {
				d, days := rule.Default, func(d time.Duration) int64 { return int64(d / (24 * time.Hour)) }
				return Keeping{days(d.Message), days(d.Everyone), days(d.Work), days(d.Left), days(d.Version), int64(d.Name / time.Hour), days(d.Waits)}
			},
			Check: func(f settings.Findings, k Keeping) {
				span{"message_days", 1, year, false}.check(f, k.MessageDays)
				span{"everyone_days", 1, year, false}.check(f, k.EveryoneDays)
				span{"work_days", 1, year, false}.check(f, k.WorkDays)
				span{"record_days", 30, 10 * year, true}.check(f, k.RecordDays)
				span{"version_days", 1, year, false}.check(f, k.VersionDays)
				span{"name_hours", 2, 720, false}.check(f, k.NameHours)
				span{"name_waits_days", 1, 30, false}.check(f, k.NameWaits)
			},
		},
		Size: &settings.Section[Size]{
			Name: "store", Default: func() Size { return Size{MaxMB: 2048} },
			Check: func(f settings.Findings, s Size) { span{"max_mb", 100, 1_000_000, true}.check(f, s.MaxMB) },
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
		if notTaken(bad, path) {
			return 0
		}
		return time.Duration(n) * unit
	}
	return rule.Keeping{
		Message: of("message_days", k.MessageDays, day), Everyone: of("everyone_days", k.EveryoneDays, day), Work: of("work_days", k.WorkDays, day),
		Left: of("record_days", k.RecordDays, day), Version: of("version_days", k.VersionDays, day), Name: of("name_hours", k.NameHours, time.Hour),
		Waits: of("name_waits_days", k.NameWaits, day),
	}
}

func notTaken(bad errcode.FieldErrors, path string) bool {
	return slices.ContainsFunc(bad, func(f errcode.Field) bool { return f.Path == path })
}

// keeping is how long things stay at the moment of this save or read.
func (w work) keeping(ctx context.Context) (rule.Keeping, error) {
	st, err := w.sections.Keeping.Get(ctx, w.Tx)
	if err != nil {
		return rule.Keeping{}, err
	}
	return st.Value.Rule(st.Invalid), nil
}

// Rule is what a section says that was stored before.
func (s *Settings) Rule(k Keeping) rule.Keeping {
	var bad refused
	s.Keeping.Check(&bad, k)
	return k.Rule(errcode.FieldErrors(bad))
}

// refused are the fields that a check of a section refuses.
type refused errcode.FieldErrors

// Refuse is that of [settings.Findings].
func (r *refused) Refuse(path string, code errcode.Code, _ ...string) {
	*r = append(*r, errcode.Field{Path: path, Code: code})
}

// RefuseRange is that of [settings.Findings].
func (r *refused) RefuseRange(path string, limits errcode.Range, _ ...string) {
	*r = append(*r, errcode.Field{Path: path, Code: errcode.FieldRange, Range: &limits})
}

// Settings are the sections of this store.
func (s *Store) Settings() *Settings { return s.sections }

// Set are the settings of a store as they are now. Of a number that this version no longer takes nothing is deleted or refused.
type Set struct {
	Zone    *time.Location
	Root    string
	Level   string
	Keeping rule.Keeping
	MaxMB   int64
	Backups backupapi.Settings
	Keep    map[string]backup.Keep // how many backups stay
	Invalid bool                   // something stored is not taken any more
}

// Now reads the settings.
func (s *Store) Now(ctx context.Context) (Set, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (out Set, err error) {
		general, err1 := s.sections.General.Get(ctx, w.Tx)
		size, err2 := s.sections.Size.Get(ctx, w.Tx)
		backups, keep, err3 := s.sections.backups(ctx, w.Tx)
		paths, err4 := s.sections.Paths.Get(ctx, w.Tx)
		log, err5 := s.sections.Log.Get(ctx, w.Tx)
		out.Keeping, err = w.keeping(ctx)
		out.Root, out.Level, out.MaxMB, out.Backups = paths.Value.Root, log.Value.Level, size.Value.MaxMB, backups
		if notTaken(size.Invalid, "max_mb") {
			out.MaxMB = 0
		}
		out.Zone, _ = time.LoadLocation(general.Value.TimeZone)
		if out.Zone == nil {
			out.Zone = time.UTC // a name that this version does not know any more
		}
		bad, err6 := s.sections.All.Invalid(ctx, w.Tx)
		out.Keep, out.Invalid = keep, len(bad) > 0 || slices.Contains([]int{keep[FileName].Nightly, keep[FileName].ByHand, keep[FileName].ByKey}, all)
		return out, errors.Join(err, err1, err2, err3, err4, err5, err6)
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

// Applied is how long things stay by what every end in the store was worked out with. A number that was not taken any more when the
// store was opened is for ever.
func Applied(ctx context.Context, q sqlitestore.Queryer) (k rule.Keeping, err error) {
	text, _, err := sqlitestore.One(ctx, q, value[sql.Null[string]], "select keeping from clock")
	if err != nil || !text.Valid {
		return rule.Default, err
	}
	err = json.Unmarshal([]byte(text.V), &k)
	return k, err
}

func (w work) apply(ctx context.Context, k *rule.Keeping) error {
	text, err := json.Marshal(k)
	return w.runIf(ctx, err, "update clock set keeping = ?1 where keeping is not ?1", string(text))
}

// stillTaken notes at a start which times this version no longer takes. They are for ever, and each number that somebody gives
// them is shorter.
func (w work) stillTaken(ctx context.Context) error {
	k, err := Applied(ctx, w)
	if err != nil {
		return err
	}
	if w.keep.Waits == 0 {
		err = w.moveWaits(ctx, w.keep.ForWaits()-k.ForWaits(), w.now+millis(w.keep.ForWaits()), 0)
	}
	for _, t := range [][2]*time.Duration{{&k.Message, &w.keep.Message}, {&k.Everyone, &w.keep.Everyone}, {&k.Work, &w.keep.Work}, {&k.Left, &w.keep.Left}, {&k.Version, &w.keep.Version}, {&k.Name, &w.keep.Name}, {&k.Waits, &w.keep.Waits}} {
		if *t[1] == 0 {
			*t[0] = 0
		}
	}
	if err != nil {
		return err
	}
	return w.apply(ctx, &k)
}

// moveWaits moves the ends of all names that wait for their agents, none beyond most nor before least.
func (w work) moveWaits(ctx context.Context, by time.Duration, most, least int64) error {
	err := w.run(ctx, "update agents set ends_at = max(min(ends_at + ?2, ?3), ?4) where ended_at is not null and ends_at > ?1", w.now, millis(by), most, least)
	return w.runIf(ctx, err, "update names set until_at = a.ends_at from agents a where a.id = names.agent and a.name = names.name and a.ended_at is not null and a.ends_at > ?1", w.now)
}

// Resettle works out anew when everything ends, in the save that has changed how long things stay. When that makes one of the
// times shorter, nothing that is there ends within [rule.Regret] of it.
func (s *Store) Resettle(ctx context.Context, tx *sqlitestore.Tx) error {
	w := s.work(tx)
	if _, err := w.begin(ctx, s.gap); err != nil {
		return err
	}
	was, err := Applied(ctx, w)
	if err != nil || was == w.keep {
		return err
	}
	err = w.apply(ctx, &w.keep)
	var grace int64
	if w.keep.Shorter(&was) {
		w.shortened, grace = w.now, w.now+millis(rule.Regret)
		err = w.runIf(ctx, err, "update clock set shortened_at = ?, thinned_at = ?", w.now, grace)
	}
	most := func(d time.Duration) int64 { return max(w.now+millis(d), w.shortened+millis(rule.Regret)) } // no longer than from now on, but for a day that was promised
	names := w.keep.ForNames()
	err = w.runIf(ctx, err, "update agents set ends_at = max(min(ends_at + ?1, ?2), ?3) where ended_at is null and id > 1", millis(names-was.ForNames()), most(names), grace)
	if err == nil {
		waits := w.keep.ForWaits()
		err = w.moveWaits(ctx, waits-was.ForWaits(), most(waits), grace)
	}
	err = w.runIf(ctx, err, endLeft, millis(w.keep.Left), w.shortened, millis(rule.Regret))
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

// Fewer is what would end a day after a save of these numbers, since the number for it is smaller: messages, messages to
// everybody, finished work, lines of what is left, older versions, names, and names that wait for their agents.
type Fewer struct{ Message, Everyone, Work, Left, Version, Name, Waits int }

// Ending counts what a save of other numbers would end once its day of grace is over. It changes nothing.
func (s *Store) Ending(ctx context.Context, q sqlitestore.Queryer, k rule.Keeping) (n Fewer, err error) {
	tx, ok := q.(*sqlitestore.Tx)
	if !ok {
		return n, errors.New("the settings are looked at outside of the store")
	}
	w := s.work(tx)
	was, err := Applied(ctx, w)
	if err != nil {
		return n, err
	}
	tomorrow := w.time().Add(rule.Regret)
	err = w.roots(ctx, func(e *anEnding) error {
		before, ended := e.Ends(&was)
		e.Wait(k.ForWaits() - was.ForWaits())
		end, ends := e.Ends(&k)
		switch {
		case !ends || end.After(tomorrow) || ended && !end.Before(before):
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
	for _, c := range []struct {
		n       *int
		smaller bool
		by      time.Duration
		query   string
	}{
		{&n.Left, rule.Less(k.Left, was.Left), k.Left, "select count(*) from items r indexed by items_over join items i on i.root = r.id where r.over_at + ?2 <= ?1 and " + isLine},
		{&n.Version, rule.Less(k.Version, was.Version), k.Version, "select count(*) from versions where aside_at + ?2 <= ?1 and 1 not in (title_by, text_by)"},
		{&n.Name, rule.Less(k.Name, was.Name), k.ForNames() - was.ForNames(), "select count(*) from agents where ended_at is null and id > 1 and ends_at + ?2 <= ?1"},
	} {
		if err == nil && c.smaller {
			*c.n, _, err = one[int](ctx, w, c.query, tomorrow.UnixMilli(), millis(c.by))
		}
	}
	if err == nil && rule.Less(k.Waits, was.Waits) {
		n.Waits, _, err = one[int](ctx, w, "select count(*) from agents where ended_at is not null and ends_at > ?1 and ends_at + ?3 <= ?2", w.now, tomorrow.UnixMilli(), millis(k.ForWaits()-was.ForWaits()))
	}
	return n, err
}

// Stored are how many places have a path: of items, of agents and of repositories.
func (s *Store) Stored(ctx context.Context, q sqlitestore.Queryer) (n int, err error) {
	n, _, err = sqlitestore.One(ctx, q, value[int], "select (select count(*) from items where path is not null) + (select count(*) from places where path is not null) + (select count(*) from repositories)")
	return n, err
}
