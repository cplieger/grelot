//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/storetest"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const plenty = 1 << 20

func (c *cast) inbox(name string, bytes int) store.Inbox {
	c.t.Helper()
	in, err := c.Inbox(c.t.Context(), c.id[name], bytes)
	if err != nil {
		c.t.Fatalf("the inbox of %s: %v", name, err)
	}
	return in
}

// read is an inbox that was printed.
func (c *cast) read(name string) store.Inbox { c.t.Helper(); return c.inbox(name, plenty) }

func (c *cast) unread(name string) store.Unread {
	c.t.Helper()
	n, err := c.Unread(c.t.Context(), c.id[name])
	ok(c.t, err)
	return n
}

func numbers(in store.Inbox) []int64 {
	ids := make([]int64, len(in.Entries))
	for i, e := range in.Entries {
		ids[i] = e.Item.ID
	}
	return ids
}

// "`inbox` prints what woke first."
func TestInbox_order(t *testing.T) {
	c := newCast(t)
	quiet1 := c.post("ann", atX, "").Item
	woke1 := c.post("ann", atX, "@works").Item
	quiet2 := c.post("ann", atX, "").Item
	woke2 := c.post("ann", store.Where{To: []string{"works"}}, "").Item
	if n := c.unread("works"); n != (store.Unread{Waking: 2, Quiet: 2}) {
		t.Errorf("unread: %+v, want 2 that wake and 2 that do not", n)
	}
	in := c.inbox("works", plenty)
	if want := []int64{woke1, woke2, quiet1, quiet2}; !slices.Equal(numbers(in), want) {
		t.Errorf("the inbox holds %v, want %v", numbers(in), want)
	}
	if in.Left != (store.Unread{}) || c.unread("works") != (store.Unread{}) {
		t.Errorf("left: %+v, unread: %+v, want nothing", in.Left, c.unread("works"))
	}
	if again := c.inbox("works", plenty); len(again.Entries) != 0 {
		t.Errorf("a second time it holds %v, want nothing", numbers(again))
	}
	if n := c.unread("follows"); n.Waking != 3 {
		t.Errorf("another agent has %+v unread, want its 3", n)
	}
}

func TestInbox_entry(t *testing.T) {
	c := newCast(t)
	text := strings.Repeat("a long text ", 1000)
	root, err := c.Post(t.Context(), store.New{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Where: store.Where{To: []string{"joe", "eve"}}, Title: "the question", Text: text})
	ok(t, err)
	posted := c.now()
	c.forward(time.Minute)
	answer := c.reply("eve", root.Item, "@joe the answer").Item
	in := c.inbox("joe", plenty)
	if len(in.Entries) != 2 {
		t.Fatalf("the inbox holds %v", numbers(in))
	}
	q := in.Entries[0]
	if i := q.Item; i.Author != "ann/scout" || i.Title != "the question" || i.Text != text || i.Size != len(text) || !i.Created.Equal(posted) || i.Parent != 0 || i.Root != root.Item || q.Why != rule.Sent || !q.Wakes {
		t.Errorf("the question is %+v", q)
	}
	if at := q.Item.At; at.Path != "" || at.Everyone || !slices.Equal(at.To, []string{"eve", "joe"}) {
		t.Errorf("it was sent to %+v, want eve and joe", at)
	}
	a := in.Entries[1]
	if i := a.Item; i.ID != answer || i.Author != "eve" || i.Title != "" || i.Text != "@joe the answer" || i.Parent != root.Item || i.Answers != root.Item || i.RootTitle != "the question" || a.Why != rule.Named {
		t.Errorf("the answer is %+v", a)
	}
	at := c.post("ann", atX, "@joe")
	if i := c.inbox("joe", plenty).Entries[0].Item; i.At.Path != "/workspace/x" || len(i.At.To) != 0 || i.ID != at.Item {
		t.Errorf("at a path: %+v", i)
	}
}

// "up to a set length, and only what was printed counts as read"
func TestInbox_pages(t *testing.T) {
	c := newCast(t)
	var ids []int64
	for range 5 {
		ids = append(ids, c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item)
	}
	large := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 9000)).Item
	small := c.post("ann", store.Where{To: []string{"eve"}}, "").Item
	for i, want := range [][]int64{{ids[0], ids[1]}, {ids[2], ids[3]}, {ids[4]}, {large}, {small}, {}} {
		in := c.inbox("eve", 2500)
		if !slices.Equal(numbers(in), want) {
			t.Errorf("page %d holds %v, want %v", i+1, numbers(in), want)
		}
		if left := c.unread("eve"); in.Left != left {
			t.Errorf("page %d says %+v is left, and %+v is", i+1, in.Left, left)
		}
	}
	if in := c.inbox("eve", plenty); in.Left.Waking != 0 {
		t.Errorf("left: %+v", in.Left)
	}
}

// "`--again` prints that page once more."
func TestAgain(t *testing.T) {
	c := newCast(t)
	again := func(want ...int64) {
		t.Helper()
		in, err := c.Again(t.Context(), c.id["eve"])
		ok(t, err)
		if !slices.Equal(numbers(in), want) {
			t.Errorf("the last page holds %v, want %v", numbers(in), want)
		}
	}
	again()
	one := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item
	two := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item
	c.inbox("eve", 1500)
	again(one)
	again(one)
	if n := c.unread("eve"); n.Waking != 1 {
		t.Errorf("unread: %+v, want 1: the page before is no news", n)
	}
	c.inbox("eve", 1500)
	again(two)
	c.inbox("eve", 1500) // holds nothing
	again(two)
}

func TestInbox_savedOrNot(t *testing.T) {
	c := newCast(t)
	id := c.post("ann", store.Where{To: []string{"eve"}}, "").Item
	undo := storetest.RefuseSaves(t, c.DB(), sqlitestore.ErrFull)
	if in, err := c.Inbox(t.Context(), c.id["eve"], plenty); err == nil || len(in.Entries) != 0 {
		t.Errorf("Inbox() = %v, %v, want the error alone: what is not marked is not given out", numbers(in), err)
	}
	undo()
	if in := c.inbox("eve", plenty); !slices.Equal(numbers(in), []int64{id}) {
		t.Errorf("afterwards it holds %v, want %d", numbers(in), id)
	}
	_, err := c.Inbox(t.Context(), 99, plenty)
	refused(t, err, store.NoName)
	_, err = c.Unread(t.Context(), 99)
	refused(t, err, store.NoName)
	_, err = c.Again(t.Context(), 99)
	refused(t, err, store.NoName)
}
