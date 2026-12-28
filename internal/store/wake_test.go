//go:build linux

package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

var toEve = store.Where{To: []string{"eve"}}

func (c *cast) wake(name string) bool {
	c.t.Helper()
	due, err := c.Wake(c.t.Context(), c.id[name])
	ok(c.t, err)
	return due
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
	step("something new after that", "eve", true)
	_, err := c.Again(t.Context(), c.id["eve"])
	ok(t, err)
	step("it asked for the last page only", "eve", true)
	ok(t, c.WakeLost(t.Context(), c.id["eve"]))
	step("the wake did not reach it", "eve", true)
	_, err = c.Wake(t.Context(), 99)
	refused(t, err, store.NoName)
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
			if !c.wake("eve") {
				t.Error("it is not woken by what waits for it")
			}
		})
	}
}

// "a wake brought no reaction. From that moment the 24 hours count, also when a
// forgotten watcher still runs."
func TestNoReaction(t *testing.T) {
	woken := func(t *testing.T) (*cast, time.Time) {
		t.Helper()
		c := newCast(t)
		ok(t, c.Reachable(t.Context(), c.id["eve"]))
		c.forward(time.Hour)
		c.post("ann", toEve, "")
		if !c.wake("eve") {
			t.Fatal("no wake")
		}
		return c, c.now()
	}
	silent := func(c *cast) store.Agent {
		c.t.Helper()
		ok(c.t, c.NoReaction(c.t.Context(), c.id["eve"]))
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
			ok(t, c.Unreachable(t.Context(), c.id["eve"]))
			ok(t, c.Reachable(t.Context(), c.id["eve"]))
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
		ok(t, c.Reachable(t.Context(), c.id["eve"]))
		c.post("ann", toEve, "")
		c.wake("eve")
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
		ok(t, c.Reachable(t.Context(), c.id["eve"]))
		if a := silent(c); !a.Idle.IsZero() {
			t.Errorf("idle since %v, but nothing woke it", a.Idle)
		}
	})
}
