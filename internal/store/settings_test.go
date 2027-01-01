//go:build linux

package store_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// keeps saves how long things stay, as the call of the settings does.
func (h *home) keeps(k store.Keeping) {
	h.t.Helper()
	ok(h.t, h.DB().Save(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		section := h.Settings().Keeping
		was, err := section.Stored(ctx, tx)
		if err == nil {
			_, err = section.Set(ctx, tx, "user", settings.Input[store.Keeping]{Tag: was.Tag, Value: k})
		}
		is, before := h.Settings().Rule(k), was.Value.Rule(was.Invalid)
		if err == nil && is.Shorter(&before) { // as the library does before it calls Resettle
			err = h.spare(ctx, tx)
		}
		if err != nil {
			return err
		}
		return h.Resettle(ctx, tx)
	}))
}

// spare begins the day in which what is there stays, by the clock of the test.
func (h *home) spare(ctx context.Context, tx *sqlitestore.Tx) error {
	_, err := tx.ExecContext(ctx, "insert or replace into settingsapi_shorter values('keeping', ?, 0)", h.now().UnixMilli())
	return err
}

// says yes to the settings as they are, as the call for that does.
func (h *home) yes() {
	h.t.Helper()
	ok(h.t, h.Confirm(h.t.Context()))
	ok(h.t, h.DB().Save(h.t.Context(), h.spare))
}

// losing is what a save of these numbers ends by one of them.
func (c *cast) losing(k store.Keeping, field string) (n settingsapi.Loss) {
	c.t.Helper()
	ok(c.t, c.DB().Read(c.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		n, err = c.Losing(ctx, tx, k.Rule(nil), field)
		return err
	}))
	return n
}

// Every number holds for what is there and for what comes, and what would end at once has a day more.
func TestKeeping(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	k := store.NewSettings().Keeping.Default()
	old := c.post("ann", atX, "two days old").Item.ID
	kept, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 5 * day})
	ok(t, err)
	everyone := c.post("ann", store.Where{Everyone: true}, "to all").Item.ID
	work := c.task("ann", atX)
	c.done("ann", work)
	c.passes(2 * day)
	young := c.post("ann", atX, "of today").Item.ID
	now := c.now()

	k.MessageDays, k.EveryoneDays, k.WorkDays = 1, 1, 1
	for field, want := range map[string]int{"message_days": 2, "everyone_days": 1, "work_days": 1, "record_days": 0} {
		if n := c.losing(k, field); n.Count != want || (want == 0) != n.OldestAt.IsZero() || want > 0 && now.Sub(n.OldestAt) != 2*day {
			t.Errorf("by %s it would end %+v, want %d of two days ago", field, n, want)
		}
	}
	c.keeps(k)
	for id, want := range map[int64]time.Time{old: now.Add(day), everyone: now.Add(day), work: now.Add(day), young: now.Add(day), kept.Item.ID: now.Add(3 * day)} {
		if got := c.ends(id); !got.Equal(want) {
			t.Errorf("%d ends at %v, want %v", id, got, want)
		}
	}
	c.show("ann", work) // opening it takes nothing of the day
	if got := c.ends(work); !got.Equal(now.Add(day)) {
		t.Errorf("opened, the work ends at %v", got)
	}
	k.MessageDays = 365
	c.keeps(k)
	if got := c.ends(old); !got.Equal(now.Add(363 * day)) {
		t.Errorf("with a longer time it ends at %v", got)
	}

	c.passes(2 * day) // the work ends and leaves its line
	if !c.show("ann", work).Item.Left {
		t.Fatal("the work did not end")
	}
	for _, days := range []int64{30, 3650, 0} {
		want := time.Duration(days) * day
		k.RecordDays = httpwire.Null[store.RecordDays]{V: store.RecordDays(days), Valid: days != 0}
		c.keeps(k)
		if got := c.ends(work); want != 0 && !got.Equal(c.now().Add(want)) || want == 0 && !got.IsZero() {
			t.Errorf("with %d days the line ends at %v", days, got)
		}
	}
}

// "What was over at once" for names, and a longer time for them.
func TestKeeping_names(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.forward(10 * time.Hour)
	c.put("update agents set ends_at = ? where id > 1", c.now().Add(14*time.Hour).UnixMilli())
	k := store.NewSettings().Keeping.Default()
	for _, x := range []struct {
		hours int64
		want  time.Duration
	}{{20, day}, {2, day}, {720, 720 * time.Hour}} {
		k.NameHours = store.NameHours(x.hours)
		c.keeps(k)
		if got := c.who("eve").Ends.Sub(c.now()); got != x.want {
			t.Errorf("%d hours: the name ends in %v, want %v", x.hours, got, x.want)
		}
	}
	k.NameHours = 2
	c.keeps(k)
	_, err := c.Caller(t.Context(), c.session("eve"))
	ok(t, err)
	if got := c.who("eve").Ends.Sub(c.now()); got < 2*time.Hour {
		t.Errorf("after a sign of life the name ends in %v", got)
	}
}

// "Nothing from before a save that makes a number smaller ends earlier than a day after it", and only such a save gives that day.
func TestKeeping_grace(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	k := store.NewSettings().Keeping.Default()
	k.MessageDays, k.RecordDays.V = 365, 3650
	c.keeps(k)
	work := c.task("ann", atX)
	c.done("ann", work)
	c.passes(14*day + time.Minute)
	if !c.show("ann", work).Item.Left {
		t.Fatal("the work did not end")
	}
	c.passes(29*day + 20*time.Hour)
	young := c.post("ann", atX, "").Item.ID
	c.passes(23*time.Hour + 55*time.Minute)
	saved := c.now()
	k.MessageDays, k.RecordDays.V, k.NameHours = 1, 30, 2
	c.keeps(k)
	if got := c.ends(young); !got.Equal(saved.Add(day)) {
		t.Errorf("a slip of the finger, and the message ends %v after the save", got.Sub(saved))
	}
	if got := c.ends(work); !got.Equal(saved.Add(day)) {
		t.Errorf("the line of the work ends %v after the save", got.Sub(saved))
	}
	c.forward(20 * time.Hour)
	k.WorkDays, k.NameHours = 99, 3
	c.keeps(k)
	if got := c.ends(young); !got.Equal(saved.Add(day)) {
		t.Errorf("a save that makes nothing smaller, and the message ends %v after the first", got.Sub(saved))
	}
	fresh := c.post("ann", atX, "").Item.ID
	kept, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 5 * time.Minute})
	ok(t, err)
	if a, b := c.ends(fresh), c.ends(kept.Item.ID); !a.Equal(c.now().Add(day)) || !b.Equal(c.now().Add(5*time.Minute)) {
		t.Errorf("what came after it ends at %v and %v", a, b)
	}
}

// "The first start after that day gives one more": nothing from before the save ends on it, and what came after the save does.
func TestKeeping_graceAgain(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	k := store.NewSettings().Keeping.Default()
	old := c.post("ann", atX, "").Item.ID
	d := c.document("ann", atX, "one").ID
	c.forward(2 * day)
	c.put("update agents set ends_at = ? where ended_at is null and id > 1", c.now().Add(time.Hour).UnixMilli())
	k.MessageDays, k.NameHours, k.VersionDays = 1, 2, 1
	c.keeps(k)
	c.save("ann", d, "two")
	c.forward(time.Minute)
	kept, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 26 * time.Hour})
	ok(t, err)
	c.forward(25 * time.Hour)
	c.put("update settingsapi_shorter set again_at = ?", c.now().UnixMilli())
	round := func(d time.Duration) (roots []int64, names int) {
		t.Helper()
		c.forward(d)
		gone, err := c.EndNames(t.Context())
		ok(t, err)
		_, err = c.Night(t.Context())
		ok(t, err)
		return c.sweep(), len(gone)
	}
	for range 11 {
		if roots, names := round(2 * time.Hour); slices.Contains(roots, old) || names != 0 {
			t.Fatalf("on the second day %v and %d names end", roots, names)
		}
	}
	if n := get[int](c.home, "select count(*) from items where id = ?", kept.Item.ID); n != 0 || len(c.versions("ann", d)) != 1 {
		t.Errorf("of what has come since, with a lifetime of its own, there are %d, and %d versions are left", n, len(c.versions("ann", d)))
	}
	if roots, names := round(3 * time.Hour); !slices.Contains(roots, old) || names == 0 {
		t.Errorf("after it %v and %d names end", roots, names)
	}
}

// "A stored value that a new version no longer takes deletes nothing until a person has saved it again": one of each kind, with
// the end that it had before.
func TestKeeping_noLongerTaken(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.keeps(store.NewSettings().Keeping.Default())
	work := c.task("ann", atX)
	c.done("ann", work)
	c.passes(15 * day)
	id, all := c.post("ann", atX, "").Item.ID, c.post("ann", store.Where{Everyone: true}, "").Item.ID
	young := c.task("ann", atX)
	c.done("ann", young)
	d := c.document("ann", atX, "one").ID
	c.forward(time.Minute)
	c.save("ann", d, "two")
	c.put("update agents set ends_at = ? where ended_at is null", c.now().Add(day).UnixMilli())
	_, err := c.leave(c.session("joe"))
	ok(t, err)
	c.put(`update settings_sections set body = '{"message_days":9999,"everyone_days":0,"work_days":0,"record_days":3,"version_days":-1,"name_hours":1,"name_waits_days":31}' where name = 'keeping'`)
	c.stop()
	c.open()
	c.forward(5000 * day)
	ok(t, c.Due(t.Context()))
	if gone := c.sweep(); len(gone) != 0 {
		t.Errorf("%v ended", gone)
	}
	if gone, err := c.EndNames(t.Context()); err != nil || len(gone) != 0 {
		t.Errorf("%v ended, %v", gone, err)
	}
	if names, err := c.Waiting(t.Context()); err != nil || !slices.Equal(names, []string{"joe"}) {
		t.Errorf("%v can come back, %v", names, err)
	}
	if g, err := c.leave(c.session("follows")); err != nil || g.Name != "follows" {
		t.Errorf("a name that is left on purpose: %+v, %v", g, err)
	}
	_, err = c.Night(t.Context())
	ok(t, err)
	if n := len(c.versions("ann", d)); n != 1 {
		t.Errorf("%d versions are left", n)
	}
	c.keeps(store.NewSettings().Keeping.Default())
	ok(t, c.Confirm(t.Context()))
	ok(t, c.Beat(t.Context()))
	for _, id := range []int64{id, all, young, work} {
		if got := c.ends(id); !got.Equal(c.now().Add(day)) {
			t.Errorf("saved again, %d ends at %v, want a day from %v", id, got, c.now())
		}
	}
	for _, name := range []string{"eve", "joe"} {
		if got := c.who(name).Ends.Sub(c.now()); got != day {
			t.Errorf("saved again, @%s ends in %v", name, got)
		}
	}
}

// How long an ended name keeps what is for it, and can come back: a longer time counts for one that waits already, a shorter
// one from a day after the save, and the check says how many that is.
func TestKeeping_waits(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	_, err := c.leave(c.session("eve"))
	ok(t, err)
	over := c.now()
	c.forward(day)
	private := c.post("ann", toEve, "").Item.ID
	k := store.NewSettings().Keeping.Default()
	waits := func(until time.Duration) {
		t.Helper()
		_, err := c.Register(t.Context(), c.on("two", "another"), store.Details{Name: "eve", Description: "is not she"})
		says(t, err, store.NameWaits, store.Facts{Until: over.Add(until)})
		if a, b := c.who("eve").Ends, c.ends(private); !a.Equal(over.Add(until)) || !b.Equal(over.Add(max(until, 4*day))) {
			t.Errorf("she can come back until %v, and what is for her stays until %v", a.Sub(over), b.Sub(over))
		}
	}
	waits(3 * day)
	k.NameWaits = 30
	c.keeps(k)
	waits(30 * day)
	c.forward(9 * day)
	k.NameWaits = 1
	if n := c.losing(k, "name_waits_days"); n.Count != 2 {
		t.Errorf("the check says %+v, want her name and the message to her alone", n)
	}
	c.keeps(k)
	waits(11 * day)
	c.forward(day)
	if gone := c.sweep(); !slices.Equal(gone, []int64{private}) {
		t.Errorf("%v ended with her", gone)
	}
	_, err = c.Register(t.Context(), c.on("two", "another"), store.Details{Name: "eve", Description: "is not she"})
	ok(t, err)
	k.NameWaits = 30
	_, err = c.leave(c.session("joe"))
	ok(t, err)
	c.forward(day)
	c.keeps(k)
	if names, err := c.Waiting(t.Context()); err != nil || len(names) != 0 {
		t.Errorf("a longer time brings back %v, %v", names, err)
	}
}

// No name lasts longer than from now on, whatever was set in between.
func TestKeeping_namesNeverLonger(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	k := store.NewSettings().Keeping.Default()
	for _, hours := range []int64{720, 2, 720} {
		k.NameHours = store.NameHours(hours)
		c.keeps(k)
	}
	if got := c.who("eve").Ends.Sub(c.now()); got > 720*time.Hour {
		t.Errorf("the name ends in %v", got)
	}
}

func TestSettings_checks(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	set := func(do func(context.Context, *sqlitestore.Tx, *store.Settings) error) error {
		return h.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { return do(ctx, tx, h.Settings()) })
	}
	k := store.NewSettings().Keeping.Default()
	k.MessageDays, k.EveryoneDays, k.WorkDays, k.RecordDays.V, k.VersionDays, k.NameHours, k.NameWaits = 0, 366, -1, 29, 9999, 1, 0
	for name, c := range map[string]struct {
		do     func(context.Context, *sqlitestore.Tx, *store.Settings) error
		fields int
	}{
		"numbers": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.Keeping.Change(ctx, tx, "user", func(v *store.Keeping) error { *v = k; return nil })
			return err
		}, 7},
		"a time zone": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.General.Change(ctx, tx, "user", func(v *settingsapi.GeneralSettings) error { v.TimeZone = "Mars/Base"; return nil })
			return err
		}, 1},
		"a path": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.Paths.Change(ctx, tx, "user", func(v *store.Paths) error { v.Root = "work/"; return nil })
			return err
		}, 1},
		"a level": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.Log.Change(ctx, tx, "user", func(v *store.Log) error { v.Level = "loud"; return nil })
			return err
		}, 1},
		"a size": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.Size.Change(ctx, tx, "user", func(v *store.Size) error { v.MaxMB.V = 99; return nil })
			return err
		}, 1},
	} {
		bad, is := errors.AsType[errcode.FieldErrors](set(c.do))
		if !is || len(bad) != c.fields {
			t.Errorf("%s: %v", name, bad)
		}
		if name == "a time zone" && bad[0].Code != errcode.FieldMalformed {
			t.Errorf("a name that is no time zone is %s", bad[0].Code)
		}
	}
	goesBy, failed := h.Keeping(t.Context())
	now, err := h.Now(t.Context())
	if errors.Join(err, failed) != nil || goesBy != rule.Default || now.Root != "/workspace" || now.Zone != time.Local || now.Level != "info" || now.MaxMB != 2048 {
		t.Errorf("Now() = %+v, %v", now, err)
	}
}

// A day is one of the user's time zone.
func TestNight_zone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ok(t, c.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := c.Settings().General.Change(ctx, tx, "user", func(v *settingsapi.GeneralSettings) error { v.TimeZone = "Asia/Tokyo"; return nil })
		return err
	}))
	_, err := c.Night(t.Context())
	ok(t, err)
	c.drop("ann", c.post("ann", atX, "words").Item.ID)
	c.forward(9*time.Hour - time.Minute) // it was nine in the morning, and is one minute before three in Tokyo
	if did, err := c.Night(t.Context()); err != nil || did {
		t.Errorf("before the night: %t, %v", did, err)
	}
	c.forward(time.Minute)
	if did, err := c.Night(t.Context()); err != nil || !did {
		t.Errorf("at three in Tokyo: %t, %v", did, err)
	}
}

// Whatever somebody sets and whoever speaks: no name ends before its time, nor within a day of a save that made one shorter, and
// none lasts longer than from the later of its last sign and the last save.
func TestKeeping_randomNames(t *testing.T) {
	t.Parallel()
	for seed := range uint64(8) {
		c, random := newCast(t), rand.New(rand.NewPCG(seed, 7))
		names := []string{"ann", "eve", "joe"}
		lasts := 24 * time.Hour
		began := c.now()
		sign, never, latest := map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
		speaks := func(name string) {
			_, err := c.Caller(t.Context(), c.session(name))
			ok(t, err)
			sign[name], latest[name] = c.now(), c.now().Add(lasts)
			if never[name].After(latest[name]) { // the day holds for whoever was there at the save, also when they speak
				latest[name] = never[name]
			}
		}
		c.forward(time.Hour)
		for _, name := range names {
			speaks(name)
		}
		for range 150 {
			switch random.IntN(6) {
			case 0:
				k := store.NewSettings().Keeping.Default()
				k.NameHours = store.NameHours([]int64{2, 3, 24, 48, 720, 2 + random.Int64N(100)}[random.IntN(6)])
				now := time.Duration(k.NameHours) * time.Hour
				c.keeps(k)
				for name := range sign {
					if now < lasts {
						never[name] = c.now().Add(24 * time.Hour)
					}
					latest[name] = c.now().Add(now)
					if never[name].After(latest[name]) {
						latest[name] = never[name]
					}
				}
				lasts = now
			case 1:
				if name := names[random.IntN(3)]; !sign[name].IsZero() {
					speaks(name)
				}
			default:
				c.forward(time.Duration(random.Int64N(int64(9 * time.Hour))))
			}
			gone, err := c.EndNames(t.Context())
			ok(t, err)
			for _, g := range gone {
				if s, there := sign[g.Name]; there && (c.now().Before(s.Add(lasts)) || c.now().Before(never[g.Name])) {
					t.Fatalf("seed %d: @%s ended %v after its last sign, with %v, and must not before %v", seed, g.Name, c.now().Sub(s), lasts, never[g.Name].Sub(began))
				}
				delete(sign, g.Name)
			}
			for name, s := range sign {
				if c.now().After(latest[name].Add(time.Second)) {
					t.Fatalf("seed %d: @%s is there %v after its last sign, with %v", seed, name, c.now().Sub(s), lasts)
				}
			}
		}
		if len(sign) == len(names) && seed == 0 {
			t.Error("no name has ended, so nothing was asked")
		}
	}
}
