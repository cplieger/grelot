//go:build linux

package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/settings"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// keeps saves how long things stay, as the call of the settings does.
func (h *home) keeps(k store.Keeping) {
	h.t.Helper()
	ok(h.t, h.DB().Save(h.t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		section := h.Settings().Keeping
		was, err := section.Get(ctx, tx)
		if err == nil {
			_, err = section.Set(ctx, tx, "user", settings.Input[store.Keeping]{Tag: was.Tag, Value: k})
		}
		if err != nil {
			return err
		}
		return h.Shorten(ctx, tx)
	}))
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
	var n store.Fewer
	ok(t, c.DB().Read(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) (err error) {
		n, err = c.Ending(ctx, tx, k.Rule(nil))
		return err
	}))
	if n != (store.Fewer{Message: 1, Everyone: 1, Work: 1}) {
		t.Errorf("it would end %+v", n)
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
	for days, want := range map[int64]time.Duration{30: 30 * day, 3650: 3650 * day, 0: 0} {
		k.RecordDays = days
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
	}{{20, 10 * time.Hour}, {2, day}, {720, day + 718*time.Hour}} {
		k.NameHours = x.hours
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

// "A stored value that a new version no longer takes deletes nothing until a person has saved it again."
func TestKeeping_noLongerTaken(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.keeps(store.NewSettings().Keeping.Default())
	id := c.post("ann", atX, "").Item.ID
	d := c.document("ann", atX, "one").ID
	c.forward(time.Minute)
	c.save("ann", d, "two")
	c.put(`update settings_sections set body = '{"message_days":9999,"everyone_days":7,"work_days":0,"record_days":3,"version_days":-1,"name_hours":1}' where name = 'keeping'`)
	c.reply("eve", id, "a word in it") // whatever works its end out
	c.passes(40 * day)
	_, err := c.Night(t.Context())
	ok(t, err)
	if !c.ends(id).IsZero() || len(c.versions("ann", d)) != 1 {
		t.Errorf("the message ends at %v, and %d versions are left", c.ends(id), len(c.versions("ann", d)))
	}
	if gone, err := c.EndNames(t.Context()); err != nil || len(gone) != 0 {
		t.Errorf("%v ended, %v", gone, err)
	}
	c.keeps(store.NewSettings().Keeping.Default())
	if got := c.ends(id); !got.Equal(c.now().Add(day)) {
		t.Errorf("saved again, it ends at %v", got)
	}
}

func TestSettings_checks(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	set := func(do func(context.Context, *sqlitestore.Tx, *store.Settings) error) error {
		return h.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error { return do(ctx, tx, h.Settings()) })
	}
	k := store.NewSettings().Keeping.Default()
	k.MessageDays, k.EveryoneDays, k.WorkDays, k.RecordDays, k.VersionDays, k.NameHours = 0, 366, -1, 29, 9999, 1
	for name, c := range map[string]struct {
		do     func(context.Context, *sqlitestore.Tx, *store.Settings) error
		fields int
	}{
		"numbers": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.Keeping.Change(ctx, tx, "user", func(v *store.Keeping) error { *v = k; return nil })
			return err
		}, 6},
		"a time zone": {func(ctx context.Context, tx *sqlitestore.Tx, s *store.Settings) error {
			_, err := s.General.Change(ctx, tx, "user", func(v *store.General) error { v.TimeZone = "Mars/Base"; return nil })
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
			_, err := s.Size.Change(ctx, tx, "user", func(v *store.Size) error { v.MaxMB = 99; return nil })
			return err
		}, 1},
	} {
		if bad, is := errors.AsType[errcode.FieldErrors](set(c.do)); !is || len(bad) != c.fields {
			t.Errorf("%s: %v", name, bad)
		}
	}
	now, err := h.Now(t.Context())
	if err != nil || now.Keeping != rule.Default || now.Root != "/workspace" || now.Zone != time.UTC || now.Level != "info" || now.MaxMB != 0 || now.Backups.Hour != 2 {
		t.Errorf("Now() = %+v, %v", now, err)
	}
}

// A day is one of the user's time zone.
func TestNight_zone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ok(t, c.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := c.Settings().General.Change(ctx, tx, "user", func(v *store.General) error { v.TimeZone = "Asia/Tokyo"; return nil })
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
