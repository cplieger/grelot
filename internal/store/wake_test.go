//go:build linux

package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/store"
)

var toEve = store.Where{To: []string{"eve"}}

func (c *cast) wake(name string) bool { c.t.Helper(); return c.woken(name).Number != 0 }

func (c *cast) woken(name string) store.Wake {
	c.t.Helper()
	wake, err := c.Wake(c.t.Context(), c.session(name), false)
	ok(c.t, err)
	return wake
}

// "After one wake there is no second until the agent has run `inbox`; every
// `inbox` arms the next one, also when it did not print everything."
func TestWake(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	step := func(what, who string, want bool) {
		t.Helper()
		if got := c.wake(who); got != want {
			t.Errorf("%s: wake %s = %t, want %t", what, who, got, want)
		}
	}
	step("nothing is new", "eve", false)
	c.post("ann", atX, "")
	step("something came quietly", "works", false)
	c.post("ann", toEve, strings.Repeat("a", 1000))
	step("something came", "eve", true)
	step("it has had its wake", "eve", false)
	c.post("ann", toEve, strings.Repeat("a", 1000))
	step("more came", "eve", false)
	step("another follows the path", "follows", true)
	c.inbox("eve", 1100)
	step("its inbox did not print everything", "eve", true)
	step("and once is enough", "eve", false)
	c.inbox("eve", 1100)
	step("all is read", "eve", false)
	c.post("ann", toEve, "")
	step("something is new after that", "eve", true)
	_, err := c.Again(t.Context(), c.id["eve"])
	ok(t, err)
	step("it asked for the last page only", "eve", true)
	_, err = c.Wake(t.Context(), c.session("nobody"), false)
	refused(t, err, store.NotRegistered)
}

// A wake that nobody got goes out once more under its number, until the agent has asked
// for its inbox: what is new then is another one.
func TestWake_again(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	again := func(want int64) store.Wake {
		t.Helper()
		wake, err := c.Wake(t.Context(), c.session("eve"), true)
		if err != nil || wake.Number != want {
			t.Errorf("Wake() = %v, %v, want number %d", wake, err, want)
		}
		return wake
	}
	again(0)
	c.post("ann", toEve, "")
	first := c.woken("eve")
	if got := again(first.Number); got != first {
		t.Errorf("%v again is %v", first, got)
	}
	given := c.give("eve", plenty)
	c.post("ann", toEve, "")
	again(first.Number + 1)
	c.read("eve")
	again(0)
	if len(given.Entries) != 1 {
		t.Errorf("the page held %d", len(given.Entries))
	}
}

// What a watcher says about a wake is for that one, however late it comes.
func TestWake_late(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	ok(t, c.watched(c.session("eve")))
	c.post("ann", toEve, "")
	first := c.woken("eve")
	c.inbox("eve", plenty)
	c.forward(time.Minute)
	c.post("ann", toEve, "")
	second := c.woken("eve")
	if first.Number == 0 || second.Number == 0 || first == second {
		t.Fatalf("the wakes are %v and %v", first, second)
	}
	for _, late := range []store.Wake{first, {Mark: first.Mark}} {
		ok(t, c.noReaction(t.Context(), c.session("eve"), late))
		if a := c.who("eve"); !a.Idle.IsZero() {
			t.Errorf("wake %v brought no reaction, and eve is idle since %v because of wake %v", late, a.Idle, second)
		}
	}
	ok(t, c.noReaction(t.Context(), c.session("eve"), second))
	if a := c.who("eve"); a.Idle.IsZero() {
		t.Error("the last wake brought no reaction, and eve can be woken")
	}
}

// An inbox that could only be read lets the next wake come later, and that never puts a
// wake out of force which went out since.
func TestRearm(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	first := c.woken("eve")
	ok(t, c.Rearm(t.Context(), c.session("eve"), c.now().Add(-time.Second)))
	if got := c.woken("eve"); got.Number != 0 {
		t.Errorf("woken again by %d: the wake went out after the inbox was read", got.Number)
	}
	c.forward(time.Second)
	ok(t, c.Rearm(t.Context(), c.session("eve"), c.now()))
	if got := c.woken("eve"); got.Number != first.Number+1 {
		t.Errorf("the next wake is %d, want %d", got.Number, first.Number+1)
	}
}

// A wake whose server stopped before the inbox may never have arrived. It is given
// once more: "a wake may go out twice", and never is one missing.
func TestWake_afterAStart(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	if !c.wake("eve") || c.wake("eve") {
		t.Fatal("eve has one wake")
	}
	again := func() store.Wake {
		c.stop()
		c.forward(time.Second)
		c.open()
		w, err := c.Wake(t.Context(), c.session("eve"), false)
		ok(t, err)
		return w
	}
	w := again()
	if w.Number == 0 {
		t.Error("nobody knows whether eve has the wake, and it does not go out again")
	}
	ok(t, c.Took(t.Context(), c.session("eve"), w))
	if again().Number != 0 {
		t.Error("the watcher of eve has the wake, and it goes out again")
	}
}

// The watcher of a session runs on after another session has taken the name. It can
// do nothing for the agent then, and is told why.
func TestWake_anotherSession(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	old, now := c.session("eve"), c.session("eve-2")
	ok(t, c.watched(old))
	c.post("ann", toEve, "")
	wake := c.woken("eve")
	ok(t, c.noReaction(t.Context(), old, wake))
	c.forward(time.Hour)
	ok(t, c.watched(old)) // it runs, and nobody listens
	taken := c.now()
	_, err := c.Register(t.Context(), now, store.Details{Name: "eve"})
	ok(t, err)
	c.forward(time.Minute)
	wake = c.wokenOn(now)
	before := c.dump()
	for name, call := range map[string]func() error{
		"Reachable":   func() error { return c.watched(old) },
		"Unreachable": func() error { return c.Unreachable(t.Context(), old, false) },
		"Wake":        func() error { _, err := c.Wake(t.Context(), old, true); return err },
		"NoReaction":  func() error { return c.noReaction(t.Context(), old, wake) },
		"Caller":      func() error { _, err := c.Caller(t.Context(), old); return err },
	} {
		err := call()
		says(t, err, store.TakenOver, store.Facts{Name: "eve", Taken: taken})
		if after := c.dump(); after != before {
			t.Errorf("%s of the session before has changed something", name)
		}
	}
	if a := c.who("eve"); !a.Idle.Equal(taken) {
		t.Errorf("eve is idle since %v, want since its new session began: only the old watcher runs", a.Idle)
	}
	ok(t, c.watched(now))
	if a := c.who("eve"); !a.Idle.IsZero() {
		t.Error("the watcher of the new session does not count")
	}
}

func (c *cast) wokenOn(on store.Session) store.Wake {
	c.t.Helper()
	wake, err := c.Wake(c.t.Context(), on, false)
	if err != nil || wake.Number == 0 {
		c.t.Fatalf("Wake() = %v, %v, want one", wake, err)
	}
	return wake
}

// What waited for an agent whose name had ended can wake it when it is back, also
// when it had a wake before.
func TestWake_back(t *testing.T) {
	t.Parallel()
	for name, session := range map[string]string{"in its session": "eve", "in another": "another"} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			c.post("ann", toEve, "")
			c.wake("eve")
			c.end()
			_, err := c.Register(t.Context(), c.on("one", session), store.Details{Name: "eve", Description: "is back"})
			ok(t, err)
			if wake, err := c.Wake(t.Context(), c.session(session), false); err != nil || wake.Number == 0 {
				t.Errorf("Wake() = %v, %v: it is not woken by what waits for it", wake, err)
			}
		})
	}
}

// "a wake brought no reaction. From that moment the 24 hours count, also when a
// forgotten watcher still runs."
func TestNoReaction(t *testing.T) {
	t.Parallel()
	var last store.Wake
	woken := func(t *testing.T) (*cast, time.Time) {
		t.Helper()
		c := newCast(t)
		ok(t, c.watched(c.session("eve")))
		c.forward(time.Hour)
		c.post("ann", toEve, "")
		if last = c.woken("eve"); last.Number == 0 {
			t.Fatal("no wake")
		}
		return c, c.now()
	}
	silent := func(c *cast) store.Agent {
		c.t.Helper()
		ok(c.t, c.noReaction(c.t.Context(), c.session("eve"), last))
		return c.who("eve")
	}
	t.Run("idle since the wake, and a watcher keeps the name no longer", func(t *testing.T) {
		c, wake := woken(t)
		c.forward(10 * time.Minute)
		if a := silent(c); !a.Idle.Equal(wake) || !a.Ends.Equal(c.now().Add(day)) {
			t.Errorf("idle since %v, want %v; the name ends %v, want a day from now", a.Idle, wake, a.Ends)
		}
		if noted, err := c.NoReaction(t.Context(), c.session("eve"), last); err != nil || noted {
			t.Errorf("a second time it says %t, %v, and nothing has changed", noted, err)
		}
		for range 23 {
			c.forward(time.Hour)
			ok(t, c.Unreachable(t.Context(), c.session("eve"), false))
			ok(t, c.watched(c.session("eve")))
		}
		if a := c.who("eve"); !a.Idle.Equal(wake) {
			t.Errorf("idle since %v, want %v: the watcher is a forgotten one", a.Idle, wake)
		}
		c.forward(time.Hour)
		_, err := c.EndNames(t.Context())
		ok(t, err)
		if a := c.who("eve"); a.Ended.IsZero() {
			t.Error("the forgotten watcher kept the name")
		}
	})
	t.Run("back after its end, nothing is there to wake it yet", func(t *testing.T) {
		c, _ := woken(t)
		silent(c) // its watcher runs on
		c.end()
		a, err := c.Register(t.Context(), c.on("one", "eve"), store.Details{Name: "eve", Description: "is back"})
		if err != nil || !a.Idle.Equal(c.now()) {
			t.Errorf("idle since %v, %v, want now", a.Idle, err)
		}
	})
	t.Run("so does one after a start, seconds after the last", func(t *testing.T) {
		c := newCast(t)
		ok(t, c.watched(c.session("eve")))
		c.post("ann", toEve, "")
		last = c.woken("eve")
		silent(c)
		c.stop()
		c.open()
		ok(t, c.watched(c.session("eve")))
		c.forward(10 * time.Second)
		c.heard("eve")
		if a := c.who("eve"); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but it is there, and its watcher runs", a.Idle)
		}
	})
	t.Run("a command afterwards ends it", func(t *testing.T) {
		c, _ := woken(t)
		c.forward(10 * time.Minute)
		silent(c)
		c.forward(time.Minute)
		_, err := c.Caller(t.Context(), c.on("one", "eve"))
		ok(t, err)
		if a := c.who("eve"); !a.Idle.IsZero() || !a.Ends.Equal(c.now().Add(day)) {
			t.Errorf("idle since %v, ends %v: it is there, and its watcher runs", a.Idle, a.Ends)
		}
	})
	t.Run("its inbox ends it", func(t *testing.T) {
		c, _ := woken(t)
		silent(c)
		c.inbox("eve", plenty)
		if a := c.who("eve"); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but it ran its inbox", a.Idle)
		}
	})
	t.Run("it reacted, seconds after its last command", func(t *testing.T) {
		c := newCast(t)
		ok(t, c.watched(c.session("eve")))
		c.post("ann", toEve, "")
		last = c.woken("eve")
		c.forward(10 * time.Second)
		_, err := c.Caller(t.Context(), c.on("one", "eve"))
		ok(t, err)
		if a := silent(c); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but it reacted", a.Idle)
		}
	})
	t.Run("it ran its inbox", func(t *testing.T) {
		c, _ := woken(t)
		c.inbox("eve", plenty)
		if a := silent(c); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but it ran its inbox", a.Idle)
		}
	})
	t.Run("there was no wake", func(t *testing.T) {
		c := newCast(t)
		last = store.Wake{Mark: get[string](c.home, "select mark from clock")}
		ok(t, c.watched(c.session("eve")))
		if a := silent(c); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but nothing woke it", a.Idle)
		}
	})
}

// "After a start every agent counts as unwatched until its watcher asks again."
func TestStart_nobodyIsWatched(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	asleep := c.now()
	c.forward(time.Hour)
	ok(t, c.watched(c.session("eve")))
	c.stop()
	start := c.forward(time.Minute)
	c.open()
	letter := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "").Woken
	if letter[0].Name != "eve" || !letter[0].Idle.IsZero() || letter[1].Idle.IsZero() {
		t.Errorf("right after a start only one who had no watcher before cannot be woken: %+v", letter)
	}
	c.clock.forward(90*time.Second - time.Millisecond)
	if a := c.who("eve"); !a.Idle.IsZero() {
		t.Errorf("its watcher has some time to ask again, and eve is idle since %v", a.Idle)
	}
	c.clock.forward(time.Millisecond)
	if a := c.who("eve"); !a.Idle.Equal(start) || !a.Ends.Equal(start.Add(day)) {
		t.Errorf("eve is idle since %v and its name ends %v, want since the start, and a day later", a.Idle, a.Ends)
	}
	if a := c.who("joe"); !a.Idle.Equal(asleep) {
		t.Errorf("joe never had a watcher, and is idle since %v, want %v", a.Idle, asleep)
	}
	ok(t, c.watched(c.session("eve")))
	if a := c.who("eve"); !a.Idle.IsZero() {
		t.Errorf("its watcher asked again, and eve is idle since %v", a.Idle)
	}
}

// A page or a wake from before a backup was put back is refused: the numbers in it mean
// something else by now.
func TestRestored(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "").Item.ID
	page, wake := c.give("eve", plenty).Given, c.woken("eve")
	c.stop()
	c.open()
	ok(t, c.noReaction(t.Context(), c.session("eve"), wake)) // a start alone changes nothing about them
	ok(t, c.Took(t.Context(), c.session("eve"), wake))
	backup := filepath.Join(t.TempDir(), "backup.db")
	ok(t, c.DB().Backup(t.Context(), backup))
	tag := c.show("ann", id).Item.Tag
	c.stop()
	ok(t, store.Restore(t.Context(), store.Config{Dir: c.dir, Version: "test"}, backup))
	c.open()
	if !c.wake("eve") {
		t.Error("eve has read it since the backup, for all anybody knows, and is not woken for it again")
	}
	before := c.dump()
	for name, err := range map[string]error{
		"Printed":    c.Printed(t.Context(), c.session("eve"), page),
		"NoReaction": c.noReaction(t.Context(), c.session("eve"), wake),
	} {
		says(t, err, store.Restored, store.Facts{})
		if c.dump() != before {
			t.Errorf("%s has changed something", name)
		}
	}
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Text: new("new"), From: tag})
	says(t, err, store.Newer, store.Facts{Name: "ann", Saved: c.now()})
	if in := c.read("eve"); !slices.Equal(numbers(in), []int64{id}) {
		t.Errorf("asked again, the inbox holds %v, want %d", numbers(in), id)
	}
	c.stop()
	ok(t, store.Back(t.Context(), store.Config{Dir: c.dir, Version: "test"})) // to where the page was given out, and never confirmed
	c.open()
	says(t, c.Printed(t.Context(), c.session("eve"), page), store.Restored, store.Facts{})
	if !c.wake("eve") {
		t.Error("back again, nothing wakes eve")
	}
}

// A backup that somebody has changed is not put back: a trigger in it would act on what is
// in the store.
func TestRestored_foreign(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "").Item.ID
	backup := filepath.Join(t.TempDir(), "backup.db")
	c.put("create trigger more after insert on machines begin update agents set machine = new.id; end")
	ok(t, c.DB().Backup(t.Context(), backup))
	c.put("drop trigger more")
	c.stop()
	if err := store.Restore(t.Context(), store.Config{Dir: c.dir, Version: "test"}, backup); !errors.Is(err, sqlitestore.ErrForeign) {
		t.Errorf("Restore() = %v, want ErrForeign", err)
	}
	c.open()
	if got := c.show("ann", id); got.Item.ID != id {
		t.Errorf("the store is another one now: %+v", got)
	}
}

func TestOnNews(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	heard := make(chan int64, 10)
	stop := c.OnNews(func(agent int64) { heard <- agent })
	id := c.post("ann", store.Where{To: []string{"eve", "far"}}, "").Item.ID
	c.post("ann", store.Where{Path: "/workspace"}, "") // works-above has it quietly, follows-above is woken
	c.change("ann", id, "for @eve and @joe")           // joe cannot read it
	stop()
	close(heard)
	var got []int64
	for agent := range heard {
		got = append(got, agent)
	}
	slices.Sort(got)
	want := []int64{c.id["eve"], c.id["follows-above"], c.id["far"]}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("told of %v, want %v", got, want)
	}
}

// A wake is settled once nothing that wakes is left to read, or another one was given.
func TestSettled(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	settled := func(what string, wake store.Wake, want bool) {
		t.Helper()
		if got, err := c.Settled(t.Context(), c.session("eve"), wake); err != nil || got != want {
			t.Errorf("%s: settled %t, %v, want %t", what, got, err, want)
		}
	}
	c.post("ann", toEve, "")
	first := c.woken("eve")
	settled("eve has done nothing", first, false)
	c.stop()
	c.open()
	settled("the server was started again", first, false)
	page := c.give("eve", plenty).Given
	settled("nobody has confirmed its inbox", first, false)
	ok(t, c.Printed(t.Context(), c.session("eve"), page))
	settled("it has run its inbox", first, true)
	c.post("ann", toEve, "")
	second := c.woken("eve")
	settled("the first, after another one", first, true)
	settled("the other one", second, false)
	_, err := c.Settled(t.Context(), c.session("eve"), store.Wake{Mark: "another", Number: 1})
	refused(t, err, store.Restored)
	_, err = c.Settled(t.Context(), c.session("nobody"), second)
	refused(t, err, store.NotRegistered)
}

// Two stops of the server take nothing from the time to react, neither the first nor the second.
func TestUnanswered_overTwoStops(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	w := c.woken("eve")
	ok(t, c.Took(t.Context(), c.session("eve"), w))
	for range 2 {
		c.forward(time.Minute)
		c.stop()
		c.clock.forward(3 * time.Hour)
		c.open()
	}
	got, since, err := c.Unanswered(t.Context(), c.session("eve"))
	ok(t, err)
	if waited := c.now().Sub(since); got != w || waited < 2*time.Minute || waited > 4*time.Minute {
		t.Errorf("it is %+v, without an answer for %v", got, waited)
	}
}

// Two stops within a minute, with no beat between them: each gives back its own time, and none twice.
func TestUnanswered_twoShortStops(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	w := c.woken("eve")
	ok(t, c.Took(t.Context(), c.session("eve"), w))
	c.clock.forward(time.Minute)
	ok(t, c.Beat(t.Context()))
	for range 2 {
		c.stop()
		c.clock.forward(5 * time.Second)
		c.open()
	}
	_, since, err := c.Unanswered(t.Context(), c.session("eve"))
	ok(t, err)
	if waited := c.now().Sub(since); waited != time.Minute {
		t.Errorf("without an answer for %v, want the minute that the server ran", waited)
	}
}

// A wake from between the last beat and the stop has its time to react before it, however long the server is off.
func TestUnanswered_afterTheLastBeat(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	ok(t, c.Beat(t.Context()))
	c.clock.forward(40 * time.Second)
	w := c.woken("eve")
	ok(t, c.Took(t.Context(), c.session("eve"), w))
	c.stop()
	c.clock.forward(3 * time.Hour)
	c.open()
	got, since, err := c.Unanswered(t.Context(), c.session("eve"))
	ok(t, err)
	if got != w || c.now().Sub(since) > time.Minute {
		t.Errorf("it is %+v, without an answer for %v", got, c.now().Sub(since))
	}
}

func (h *home) noReaction(ctx context.Context, on store.Session, wake store.Wake) error {
	_, err := h.NoReaction(ctx, on, wake)
	return err
}
