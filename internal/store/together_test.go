//go:build linux

package store_test

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cplieger/grelot/internal/store"
)

// Twenty posts and five inboxes at the same time: nothing is lost, and nothing that
// was printed is given out again.
func TestTogether_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	var wg sync.WaitGroup
	posted := make([]int64, 20)
	for i := range posted {
		wg.Go(func() {
			p, err := c.Post(t.Context(), store.New{By: c.by([]string{"ann", "far"}[i%2]), Where: store.Where{Everyone: true}, Title: fmt.Sprint(i)})
			if err != nil {
				t.Error(err)
			}
			posted[i] = p.Item.ID
		})
	}
	readers := []string{"eve", "joe", "works", "follows", "works-above"}
	given := make([][]int64, len(readers))
	read := func(i int) {
		in, err := c.Inbox(t.Context(), c.id[readers[i]], store.Most{Bytes: 500})
		if n, err := c.Unread(t.Context(), c.id[readers[i]]); err != nil || n.Waking+n.Quiet < len(in.Entries) {
			t.Errorf("%d are unread before the page with %d is printed, %v", n.Waking+n.Quiet, len(in.Entries), err)
		}
		if err == nil {
			err = c.Printed(t.Context(), c.session(readers[i]), in.Given)
		}
		if err != nil {
			t.Error(err)
		}
		given[i] = append(given[i], numbers(in)...)
	}
	for i := range readers {
		wg.Go(func() {
			for range 8 {
				read(i)
			}
		})
	}
	wg.Wait()
	slices.Sort(posted)
	for i, name := range readers {
		for range 20 {
			read(i)
		}
		slices.Sort(given[i])
		if !slices.Equal(posted, given[i]) {
			t.Errorf("posted %v, and %s got %v", posted, name, given[i])
		}
	}
}

func TestWake_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", toEve, "")
	var wakes atomic.Int64
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if wake, err := c.Wake(t.Context(), c.session("eve"), false); err != nil {
				t.Error(err)
			} else if wake.Number != 0 {
				wakes.Add(1)
			}
		})
	}
	wg.Wait()
	if n := wakes.Load(); n != 1 {
		t.Errorf("five watchers got %d wakes, want 1", n)
	}
}

// Two that choose one name at the same time: one has it, the others are told.
func TestRegister_Concurrent(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	on := h.machine("one")
	var has, told atomic.Int64
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			_, err := h.Register(t.Context(), store.Session{Machine: on, Tool: "claude", ID: fmt.Sprint(i)}, store.Details{Name: "bob", Description: "works"})
			if e, refused := errors.AsType[*store.Error](err); refused && e.Code == store.NameTaken {
				told.Add(1)
			} else if err == nil {
				has.Add(1)
			}
		})
	}
	wg.Wait()
	if has.Load() != 1 || told.Load() != 4 {
		t.Errorf("%d have the name and %d were told that it is taken, want 1 and 4", has.Load(), told.Load())
	}
}
