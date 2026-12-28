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

// Twenty posts and five inboxes at the same time: nothing is lost, and nothing is
// given out twice.
func TestTogether_Concurrent(t *testing.T) {
	c := newCast(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var posted, given []int64
	failed := func(err error) bool {
		if err != nil {
			t.Error(err)
		}
		return err != nil
	}
	read := func() {
		in, err := c.Inbox(t.Context(), c.id["eve"], 500)
		if failed(err) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		given = append(given, numbers(in)...)
	}
	for i := range 20 {
		wg.Go(func() {
			where := toEve
			if i%2 == 0 {
				where = store.Where{Everyone: true}
			}
			p, err := c.Post(t.Context(), store.New{By: c.by([]string{"ann", "joe", "works", "far"}[i%4]), Where: where, Title: fmt.Sprint(i)})
			if failed(err) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			posted = append(posted, p.Item)
		})
	}
	for range 5 {
		wg.Go(func() {
			for range 8 {
				read()
			}
		})
	}
	wg.Wait()
	for range 20 {
		read()
	}
	slices.Sort(posted)
	slices.Sort(given)
	if len(posted) != 20 || !slices.Equal(posted, given) {
		t.Errorf("posted %v, given out %v", posted, given)
	}
	if n := c.unread("eve"); n != (store.Unread{}) {
		t.Errorf("unread: %+v", n)
	}
}

func TestWake_Concurrent(t *testing.T) {
	c := newCast(t)
	c.post("ann", toEve, "")
	var wakes atomic.Int64
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if wake, err := c.Wake(t.Context(), c.session("eve")); err != nil {
				t.Error(err)
			} else if wake != 0 {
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
	h := newHome(t)
	on := h.machine("one")
	var has, told atomic.Int64
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Go(func() {
			_, err := h.Register(t.Context(), store.Session{Machine: on, Tool: "claude", ID: fmt.Sprint(i)}, store.Details{Name: "bob", Description: "works"})
			if e, refused := errors.AsType[*store.Error](err); refused && e.Kind == store.Taken {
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
