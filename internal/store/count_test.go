//go:build linux

package store_test

import (
	"testing"
	"time"
)

// What finished work leaves: its line counts as work, and the message that it lay in as an empty place.
func TestCount_left(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	m := c.post("ann", atX, "words").Item.ID
	c.done("ann", c.task("ann", in(m)))
	c.post("ann", atX, "another")
	is := func(what string, want map[string]int) {
		t.Helper()
		s, err := c.Count(t.Context())
		ok(t, err)
		for _, i := range s.Items {
			if i.N != want[i.Kind+" "+i.State] {
				t.Errorf("%s: %d of %s %s, want %d", what, i.N, i.Kind, i.State, want[i.Kind+" "+i.State])
			}
		}
	}
	is("before the end", map[string]int{"message open": 2, "work done": 1})
	c.passes(15*day + time.Minute)
	is("after it", map[string]int{"message left": 1, "work done": 1})
}
