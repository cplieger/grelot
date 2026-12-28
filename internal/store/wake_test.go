//go:build linux

package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

var toEve = store.Where{To: []string{"eve"}}

func (c *cast) wake(name string) bool { c.t.Helper(); return c.woken(name) != 0 }

// woken is the number of a wake, 0 for none.
func (c *cast) woken(name string) int64 {
	c.t.Helper()
	wake, err := c.Wake(c.t.Context(), c.session(name))
	ok(c.t, err)
	return wake
}

// "After one wake there is no second until the agent has run `inbox`; every
// `inbox` arms the next one, also when it did not print everything."
func TestWake(t *testing.T) {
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
	wake := c.woken("eve")
	if wake == 0 {
		t.Error("something new after that does not wake eve")
	}
	_, err := c.Again(t.Context(), c.id["eve"])
	ok(t, err)
	step("it asked for the last page only", "eve", true)
	c.inbox("eve", plenty)
	c.post("ann", toEve, "")
	wake = c.woken("eve")
	ok(t, c.WakeLost(t.Context(), c.session("eve"), wake))
	step("the wake did not reach it", "eve", true)
	_, err = c.Wake(t.Context(), c.session("nobody"))
	refused(t, err, store.NoName)
}

// What a watcher says about a wake is for that one, however late it comes.
func TestWake_late(t *testing.T) {
	c := newCast(t)
	ok(t, c.Reachable(t.Context(), c.session("eve")))
	c.post("ann", toEve, "")
	first := c.woken("eve")
	c.inbox("eve", plenty)
	c.forward(time.Minute)
	c.post("ann", toEve, "")
	second := c.woken("eve")
	if first == 0 || second == 0 || first == second {
		t.Fatalf("the wakes are %d and %d", first, second)
	}
	for _, late := range []int64{first, 0} {
		ok(t, c.WakeLost(t.Context(), c.session("eve"), late))
		if c.wake("eve") {
			t.Errorf("wake %d was lost, and there is a second one beside wake %d", late, second)
		}
		ok(t, c.NoReaction(t.Context(), c.session("eve"), late))
		if a := c.who("eve"); !a.Idle.IsZero() {
			t.Errorf("wake %d brought no reaction, and eve is idle since %v because of wake %d", late, a.Idle, second)
		}
	}
	ok(t, c.NoReaction(t.Context(), c.session("eve"), second))
	if a := c.who("eve"); a.Idle.IsZero() {
		t.Error("the last wake brought no reaction, and eve can be woken")
	}
}

// A wake whose server stopped before the inbox may never have arrived. It is given
// once more: "a wake may go out twice", and never is one missing.
func TestWake_afterAStart(t *testing.T) {
	c := newCast(t)
	c.post("ann", toEve, "")
	if !c.wake("eve") || c.wake("eve") {
		t.Fatal("eve has one wake")
	}
	c.stop()
	c.open()
	if !c.wake("eve") {
		t.Error("after a start nothing wakes eve any more")
	}
}

// The watcher of a session runs on after another session has taken the name. It can
// do nothing for the agent then, and is told why.
func TestWake_anotherSession(t *testing.T) {
	c := newCast(t)
	old, now := c.session("eve"), c.session("eve-2")
	ok(t, c.Reachable(t.Context(), old))
	c.post("ann", toEve, "")
	wake := c.woken("eve")
	ok(t, c.NoReaction(t.Context(), old, wake))
	c.forward(time.Hour)
	ok(t, c.Reachable(t.Context(), old)) // it runs, and nobody listens
	taken := c.now()
	_, err := c.Register(t.Context(), now, store.Details{Name: "eve"})
	ok(t, err)
	c.forward(time.Minute)
	wake = c.wokenOn(now)
	before := c.dump()
	for name, call := range map[string]func() error{
		"Reachable":   func() error { return c.Reachable(t.Context(), old) },
		"Unreachable": func() error { return c.Unreachable(t.Context(), old) },
		"Wake":        func() error { _, err := c.Wake(t.Context(), old); return err },
		"WakeLost":    func() error { return c.WakeLost(t.Context(), old, wake) },
		"NoReaction":  func() error { return c.NoReaction(t.Context(), old, wake) },
		"Caller":      func() error { _, err := c.Caller(t.Context(), old); return err },
	} {
		err := call()
		if refused(t, err, store.NoName); err != nil && !strings.Contains(err.Error(), "another session on this machine took the name @eve at "+taken.Format("2006-01-02 15:04")) {
			t.Errorf("%s: the reason is %q", name, err)
		}
		if after := c.dump(); after != before {
			t.Errorf("%s of the session before has changed something", name)
		}
	}
	if a := c.who("eve"); !a.Idle.Equal(taken) {
		t.Errorf("eve is idle since %v, want since its new session began: only the old watcher runs", a.Idle)
	}
	ok(t, c.Reachable(t.Context(), now))
	if a := c.who("eve"); !a.Idle.IsZero() {
		t.Error("the watcher of the new session does not count")
	}
}

func (c *cast) wokenOn(on store.Session) int64 {
	c.t.Helper()
	wake, err := c.Wake(c.t.Context(), on)
	if err != nil || wake == 0 {
		c.t.Fatalf("Wake() = %d, %v, want one", wake, err)
	}
	return wake
}

// What waited for an agent whose name had ended can wake it when it is back, also
// when it had a wake before.
func TestWake_back(t *testing.T) {
	for name, session := range map[string]string{"in its session": "eve", "in another": "another"} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			c.post("ann", toEve, "")
			c.wake("eve")
			c.end()
			_, err := c.Register(t.Context(), c.on("one", session), store.Details{Name: "eve", Description: "is back"})
			ok(t, err)
			if wake, err := c.Wake(t.Context(), c.session(session)); err != nil || wake == 0 {
				t.Errorf("Wake() = %d, %v: it is not woken by what waits for it", wake, err)
			}
		})
	}
}

// "a wake brought no reaction. From that moment the 24 hours count, also when a
// forgotten watcher still runs."
func TestNoReaction(t *testing.T) {
	last := int64(0)
	woken := func(t *testing.T) (*cast, time.Time) {
		t.Helper()
		c := newCast(t)
		ok(t, c.Reachable(t.Context(), c.session("eve")))
		c.forward(time.Hour)
		c.post("ann", toEve, "")
		if last = c.woken("eve"); last == 0 {
			t.Fatal("no wake")
		}
		return c, c.now()
	}
	silent := func(c *cast) store.Agent {
		c.t.Helper()
		ok(c.t, c.NoReaction(c.t.Context(), c.session("eve"), last))
		return c.who("eve")
	}
	t.Run("idle since the wake, and a watcher keeps the name no longer", func(t *testing.T) {
		c, wake := woken(t)
		c.forward(10 * time.Minute)
		if a := silent(c); !a.Idle.Equal(wake) || !a.Ends.Equal(c.now().Add(day)) {
			t.Errorf("idle since %v, want %v; the name ends %v, want a day from now", a.Idle, wake, a.Ends)
		}
		for range 23 {
			c.forward(time.Hour)
			ok(t, c.Unreachable(t.Context(), c.session("eve")))
			ok(t, c.Reachable(t.Context(), c.session("eve")))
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
		ok(t, c.Reachable(t.Context(), c.session("eve")))
		c.post("ann", toEve, "")
		last = c.woken("eve")
		silent(c)
		c.stop()
		c.open()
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
		ok(t, c.Reachable(t.Context(), c.session("eve")))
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
		ok(t, c.Reachable(t.Context(), c.session("eve")))
		if a := silent(c); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but nothing woke it", a.Idle)
		}
	})
}
