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
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/backupapi"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/safetext"
)

// What the numbers of [Keeping] and [Size] can be. A stored one that is outside of it deletes nothing, see [work.keeping].
type (
	// Days is how long something stays.
	Days int64
	// RecordDays is how long what is left of it stays.
	RecordDays int64
	// NameHours is how long a name stays that nothing can wake.
	NameHours int64
	// WaitDays is how long a name waits for its agent.
	WaitDays int64
	// MB is a size.
	MB int64
)

// Range is up to a year.
func (Days) Range() (lo, hi int64) { return 1, 365 }

// Range is up to ten years, and 0 is for ever. Less than 30 is refused by the section.
func (RecordDays) Range() (lo, hi int64) { return 0, 3650 }

// Range is up to a month.
func (NameHours) Range() (lo, hi int64) { return 2, 720 }

// Range is up to a month.
func (WaitDays) Range() (lo, hi int64) { return 1, 30 }

// Range is up to a TB, and 0 is without a limit. Less than 100 is refused by the section.
func (MB) Range() (lo, hi int64) { return 0, 1_000_000 }

// Keeping is how long things stay.
type Keeping struct {
	MessageDays  Days       `json:"message_days"`
	EveryoneDays Days       `json:"everyone_days"`
	WorkDays     Days       `json:"work_days"`
	RecordDays   RecordDays `json:"record_days"`
	VersionDays  Days       `json:"version_days"`
	NameHours    NameHours  `json:"name_hours"`
	NameWaits    WaitDays   `json:"name_waits_days"`
}

// Size is how large the store may become.
type Size struct {
	MaxMB MB `json:"max_mb"`
}

// Paths is where all repositories lie, as every agent names it.
type Paths struct {
	Root string `json:"root"`
}

// Log is what the server says of itself.
type Log struct {
	Level LogLevel `json:"level"`
}

// LogLevel is how much it says.
type LogLevel string

// LevelInfo is that of the start.
const LevelInfo LogLevel = "info"

// Values lists them.
func (LogLevel) Values() []string { return []string{"debug", string(LevelInfo), "warn", "error"} }

// Bytes is the length of one.
func (LogLevel) Bytes() (lo, hi int) { return 1, 16 }

// Settings are the sections that a person saves. Those of one store belong to it alone.
type Settings struct {
	General *settings.Section[settingsapi.GeneralSettings]
	Keeping *settings.Section[Keeping]
	Size    *settings.Section[Size]
	Backups *settings.Section[backupapi.Settings]
	Paths   *settings.Section[Paths]
	Log     *settings.Section[Log]
	All     *settings.Settings
}

// zeroOr refuses what lies between 0 and the least that a number can be else, which its type cannot say.
func zeroOr[T interface {
	~int64
	Range() (lo, hi int64)
}](f settings.Findings, path string, v T, least int64) {
	if _, most := v.Range(); v > 0 && int64(v) < least {
		f.RefuseRange(path, errcode.Range{Min: &least, Max: &most, Of: errcode.RangeValue}, path)
	}
}

// sectionKeeping is the name of [Keeping] among the sections.
const sectionKeeping = "keeping"

// The fields of [Keeping].
const (
	fieldMessage  = "message_days"
	fieldEveryone = "everyone_days"
	fieldWork     = "work_days"
	fieldRecord   = "record_days"
	fieldVersion  = "version_days"
	fieldName     = "name_hours"
	fieldWaits    = "name_waits_days"
)

// Deletes are the fields of [Keeping] that make things end, which a person confirms once after a restore.
var Deletes = []settingsapi.SectionEffect{{
	Effect: settingsapi.Deletes, Fields: []string{fieldMessage, fieldEveryone, fieldWork, fieldRecord, fieldVersion, fieldName, fieldWaits},
}}

// ask has a store that holds something wait with every end, when nobody has seen the settings that it goes by: they came with a
// backup, or are those of the start beside data that is older than they are.
func (s *Settings) ask(ctx context.Context, tx *sqlitestore.Tx, holds bool) error {
	set := settingsapi.Set{Settings: s.All, Rows: []settingsapi.Row{
		&settingsapi.Section[Keeping, settingsapi.NoSecrets]{Section: s.Keeping, Effects: Deletes},
		&settingsapi.Section[backupapi.Settings, settingsapi.NoSecrets]{Section: s.Backups, Effects: []settingsapi.SectionEffect{{Effect: settingsapi.Deletes, Fields: []string{"nightly", "by_hand", "by_key"}}}}, // as in the row of backupapi
	}}
	return set.Begin(ctx, tx, holds)
}

// ofSettings are what is wrong with the settings: one that is not valid any more, and that somebody has to say that they are right.
func (s *Store) ofSettings(ctx context.Context) (all []health.Condition, err error) {
	err = s.db.Read(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
		asks, err1 := settingsapi.Conditions(ctx, tx)
		invalid, err2 := s.sections.All.Conditions(ctx, tx)
		all = slices.Concat(asks, invalid)
		return errors.Join(err1, err2)
	})
	return all, err
}

// NewSettings are the sections before anybody has saved one.
func NewSettings() *Settings {
	s := &Settings{
		General: settingsapi.General(),
		Keeping: &settings.Section[Keeping]{
			Name: sectionKeeping,
			Default: func() Keeping {
				d, days := rule.Default, func(d time.Duration) Days { return Days(d / (24 * time.Hour)) }
				return Keeping{days(d.Message), days(d.Everyone), days(d.Work), RecordDays(days(d.Left)), days(d.Version), NameHours(d.Name / time.Hour), WaitDays(days(d.Waits))}
			},
			Check: func(f settings.Findings, k Keeping) { zeroOr(f, fieldRecord, k.RecordDays, 30) },
		},
		Size: &settings.Section[Size]{
			Name: "store", Default: func() Size { return Size{MaxMB: 2048} },
			Check: func(f settings.Findings, s Size) { zeroOr(f, "max_mb", s.MaxMB, 100) },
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
			Name: "log", Local: true, Default: func() Log { return Log{Level: LevelInfo} },
		},
	}
	var err error
	s.All, err = settings.New(App, nil, httpwire.FieldsRefused, s.General, s.Keeping, s.Size, s.Backups, s.Paths, s.Log)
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
		Message: of(fieldMessage, int64(k.MessageDays), day), Everyone: of(fieldEveryone, int64(k.EveryoneDays), day), Work: of(fieldWork, int64(k.WorkDays), day),
		Left: of(fieldRecord, int64(k.RecordDays), day), Version: of(fieldVersion, int64(k.VersionDays), day), Name: of(fieldName, int64(k.NameHours), time.Hour),
		Waits: of(fieldWaits, int64(k.NameWaits), day),
	}
}

func notTaken(bad errcode.FieldErrors, path string) bool {
	return slices.ContainsFunc(bad, func(f errcode.Field) bool { return f.Path == path })
}

// keeping is how long things stay at the moment of this save or read: for ever while nobody has confirmed the settings.
func (w work) keeping(ctx context.Context) (rule.Keeping, error) {
	if ok, err := settingsapi.Confirmed(ctx, w.Tx, settingsapi.Deletes); err != nil || !ok {
		return rule.Keeping{}, err
	}
	k, bad, err := taken(ctx, w.Tx, w.sections.Keeping, Deletes[0].Fields)
	if err != nil {
		return rule.Keeping{}, err
	}
	return k.Rule(bad), nil
}

// taken is a section with those of these fields that this version does not take, or cannot read. Nothing is deleted by one of them,
// and the others count.
func taken(ctx context.Context, q sqlitestore.Queryer, s *settings.Section[Keeping], fields []string) (v Keeping, bad errcode.FieldErrors, err error) {
	if v, err = s.Get(ctx, q, fields...); !errors.Is(err, settings.ErrInvalid) {
		return v, nil, err
	}
	for _, field := range fields {
		if _, err = s.Get(ctx, q, field); errors.Is(err, settings.ErrInvalid) {
			bad = append(bad, errcode.Field{Path: field})
		} else if err != nil {
			return v, nil, err
		}
	}
	st, err := s.Stored(ctx, q)
	return st.Value, bad, err
}

// Rule is what a section says that was stored before.
func (s *Settings) Rule(k Keeping) rule.Keeping {
	no, _ := httpwire.FieldsRefused(k) // a request could have each of its numbers
	bad := refused(no)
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
	Zone  *time.Location
	Root  string
	Level string
	MaxMB int64
}

// Now reads the settings.
func (s *Store) Now(ctx context.Context) (Set, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (out Set, err error) {
		size, err1 := s.sections.Size.Get(ctx, w.Tx, "max_mb")
		if errors.Is(err1, settings.ErrInvalid) {
			err1 = nil // no limit then
		}
		paths, err2 := s.sections.Paths.Stored(ctx, w.Tx)
		log, err3 := s.sections.Log.Stored(ctx, w.Tx)
		var err4 error
		if out.Zone, err4 = w.zone(ctx); errors.Is(err4, settings.ErrInvalid) {
			out.Zone, err4 = time.Local, nil
		}
		out.Root, out.Level, out.MaxMB = paths.Value.Root, string(log.Value.Level), int64(size.MaxMB)
		return out, errors.Join(err1, err2, err3, err4)
	})
}

// zone is the one that a day of the user is counted in, and the clock of the container where nothing is set.
func (w work) zone(ctx context.Context) (*time.Location, error) {
	g, err := w.sections.General.Get(ctx, w.Tx, "time_zone")
	if err != nil {
		return nil, err
	}
	return g.TimeZone.Location()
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

// Resettle works out anew when everything ends, in the save that has changed how long things stay. When that has made one of the
// times shorter, the library has written it down before, and nothing that is there ends for now, see [work.reprieve].
func (s *Store) Resettle(ctx context.Context, tx *sqlitestore.Tx) error {
	w := s.work(tx)
	if _, err := w.begin(ctx, s.gap); err != nil {
		return err
	}
	was, err := Applied(ctx, w)
	if err != nil || was == w.keep {
		return err
	}
	return w.resettle(ctx, was)
}

func (w *work) resettle(ctx context.Context, was rule.Keeping) error {
	err, grace := w.apply(ctx, &w.keep), w.reprieve()
	most := func(d time.Duration) int64 { return max(w.now+millis(d), grace) } // no longer than from now on, but for a day that was promised
	names := w.keep.ForNames()
	err = w.runIf(ctx, err, "update agents set ends_at = max(min(ends_at + ?1, ?2), ?3) where ended_at is null and id > 1", millis(names-was.ForNames()), most(names), grace)
	if err == nil {
		waits := w.keep.ForWaits()
		err = w.moveWaits(ctx, waits-was.ForWaits(), most(waits), grace)
	}
	err = w.runIf(ctx, err, endLeft, millis(w.keep.Left), w.spared, grace)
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

// Losing counts what a save of other numbers ends by one of its fields once its day of grace is over, as if the others stayed as
// they are. It changes nothing.
func (s *Store) Losing(ctx context.Context, q sqlitestore.Queryer, k rule.Keeping, field string) (settingsapi.Loss, error) {
	tx, ok := q.(*sqlitestore.Tx)
	if !ok {
		return settingsapi.Loss{}, errors.New("the settings are looked at outside of the store")
	}
	w := s.work(tx)
	was, err := Applied(ctx, w)
	if err != nil {
		return settingsapi.Loss{}, err
	}
	over, only := w.time().Add(rule.Regret), was
	switch field {
	case fieldRecord:
		return w.lost(ctx, "select count(*), min(r.over_at) from items r indexed by items_over join items i on i.root = r.id where r.over_at + ?2 <= ?1 and "+isLine, over.UnixMilli(), millis(k.Left))
	case fieldVersion:
		return w.lost(ctx, "select count(*), min(aside_at) from versions where aside_at + ?2 <= ?1 and 1 not in (title_by, text_by)", over.UnixMilli(), millis(k.Version))
	case fieldName:
		return w.lost(ctx, "select count(*), min(heard_at) from agents where ended_at is null and id > 1 and ends_at + ?2 <= ?1", over.UnixMilli(), millis(k.ForNames()-was.ForNames()))
	case fieldMessage:
		only.Message = k.Message
	case fieldEveryone:
		only.Everyone = k.Everyone
	case fieldWork:
		only.Work = k.Work
	case fieldWaits:
		only.Waits = k.Waits
	}
	return w.lostRoots(ctx, &was, &only, over)
}

// lost is what a query counts, with the oldest of it.
func (w work) lost(ctx context.Context, query string, args ...any) (settingsapi.Loss, error) {
	n, _, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (l settingsapi.Loss, err error) {
		var oldest maybe
		err = r.Scan(&l.Count, &oldest)
		l.OldestAt = oldest.Time
		return l, err
	}, query, args...)
	return n, err
}

// lostRoots are the names and the roots that end sooner by other numbers, and are over by then.
func (w work) lostRoots(ctx context.Context, was, now *rule.Keeping, over time.Time) (settingsapi.Loss, error) {
	longer := now.ForWaits() - was.ForWaits()
	n, err := w.lost(ctx, "select count(*), min(ended_at) from agents where ?3 < 0 and ended_at is not null and ends_at > ?1 and ends_at + ?3 <= ?2", w.now, over.UnixMilli(), millis(longer))
	if err != nil {
		return n, err
	}
	err = w.roots(ctx, func(e *anEnding) error {
		before, ended := e.Ends(was)
		e.Wait(longer)
		if end, ends := e.Ends(now); !ends || end.After(over) || ended && !end.Before(before) {
			return nil
		}
		n.Count++
		if n.OldestAt.IsZero() || e.Said.Before(n.OldestAt) {
			n.OldestAt = e.Said
		}
		return nil
	})
	return n, err
}

// Stored are how many places have a path: of items, of agents and of repositories.
func (s *Store) Stored(ctx context.Context, q sqlitestore.Queryer) (n int, err error) {
	n, _, err = sqlitestore.One(ctx, q, value[int], "select (select count(*) from items where path is not null) + (select count(*) from places where path is not null) + (select count(*) from repositories)")
	return n, err
}
