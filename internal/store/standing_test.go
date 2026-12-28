//go:build linux

package store_test

import (
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

// "name, new, of them waking, can it be woken"
func TestStanding(t *testing.T) {
	c := newCast(t)
	registered := c.now()
	c.post("ann", atX, "@works")
	c.post("ann", atX, "")
	stands := func() store.Standing {
		t.Helper()
		st, err := c.Standing(t.Context(), c.id["works"], true)
		ok(t, err)
		return st
	}
	want := store.Standing{Name: "works", Idle: registered, New: store.Unread{Waking: 1, Quiet: 1}}
	if got := stands(); got != want {
		t.Errorf("without a watcher it stands so: %+v, want %+v", got, want)
	}
	ok(t, c.Reachable(t.Context(), c.session("works")))
	c.read("works")
	if got := stands(); got != (store.Standing{Name: "works"}) {
		t.Errorf("with a watcher and nothing new: %+v", got)
	}
	_, err := c.Standing(t.Context(), 99, true)
	refused(t, err, store.NotRegistered)
}

// "When an agent speaks and its description ... look old (a day), the answer asks once
// whether they still hold."
func TestStanding_asksOnce(t *testing.T) {
	h := newHome(t)
	bob := h.agent("bob")
	h.agent("eve")
	asks := func(when string, ask, want bool) {
		t.Helper()
		st, err := h.Standing(t.Context(), bob, ask)
		ok(t, err)
		if st.Old != want {
			t.Errorf("%s it is asked: %t, want %t", when, st.Old, want)
		}
	}
	h.forward(day - time.Millisecond)
	asks("just before the day is over", true, false)
	h.forward(time.Millisecond)
	asks("by a program that nobody reads", false, false)
	asks("a day later", true, true)
	asks("a second time", true, false)
	h.forward(5 * day)
	asks("days later", true, false)
	_, err := h.Set(t.Context(), bob, store.Details{Description: "works"})
	ok(t, err)
	asks("after it said so again", true, false)
	h.forward(day)
	asks("a day after that", true, true)
}
