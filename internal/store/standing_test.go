//go:build linux

package store_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// "name, new, of them waking, can it be woken"
func TestStanding(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	registered := c.now()
	c.forward(time.Hour)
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
	ok(t, c.watched(c.session("works")))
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
	t.Parallel()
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

// What runs last in a save sees all of it, and its error leaves nothing of it behind: an
// answer is kept together with what the call has done, or neither is.
func TestLast(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("eve", atX, "").Item.ID
	c.forward(day)
	c.heard("ann", "eve")
	_, err := c.Post(t.Context(), store.New{
		By: rule.Who{Agent: c.id["ann"], Helper: "reader"}, Where: atX, Title: "t",
		Last: func(_ context.Context, _ *sqlitestore.Tx, _ store.Posted, s store.Standing) error {
			if s.Old {
				t.Error("the helper of ann is asked about her description")
			}
			return nil
		},
	})
	ok(t, err)
	broken := errors.New("the answer cannot be kept")
	for name, post := range map[string]func(store.Last) (store.Posted, error){
		"Post": func(last store.Last) (store.Posted, error) {
			return c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Last: last})
		},
		"Reply": func(last store.Last) (store.Posted, error) {
			return c.Reply(t.Context(), store.Reply{By: c.by("eve"), To: root, Text: "t", Last: last})
		},
	} {
		before := c.dump()
		p, err := post(func(context.Context, *sqlitestore.Tx, store.Posted, store.Standing) error { return broken })
		if !errors.Is(err, broken) || p.Item.ID != 0 || c.dump() != before {
			t.Errorf("%s: %+v, %v, want the error alone and nothing stored", name, p, err)
		}
		var lies bool
		var saw store.Posted
		var stands store.Standing
		p, err = post(func(ctx context.Context, tx *sqlitestore.Tx, p store.Posted, s store.Standing) error {
			saw, stands = p, s
			return tx.QueryRowContext(ctx, "select exists(select 1 from items where id = ?)", p.Item.ID).Scan(&lies)
		})
		if err != nil || !lies || saw.Item.ID != p.Item.ID || saw.Item.Tag != p.Item.Tag || !stands.Old || stands.Name == "" {
			t.Errorf("%s: it saw %+v of %+v, there: %t, %v, want %+v and the question about an old description", name, saw, stands, lies, err, p)
		}
	}
}

// Five answers at the same time ask one agent once.
func TestStanding_Concurrent(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob := h.agent("bob")
	h.forward(day)
	var asked atomic.Int64
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if st, err := h.Standing(t.Context(), bob, true); err != nil {
				t.Error(err)
			} else if st.Old {
				asked.Add(1)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Errorf("bob was asked %d times, want once", n)
	}
}
