//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const plenty = 1 << 20

// give is a page of an inbox that nobody has printed yet.
func (c *cast) give(name string, bytes int) store.Inbox {
	c.t.Helper()
	in, err := c.Inbox(c.t.Context(), c.id[name], store.Most{Bytes: bytes})
	if err != nil {
		c.t.Fatalf("the inbox of %s: %v", name, err)
	}
	return in
}

func (c *cast) printed(name string, g store.Given) {
	c.t.Helper()
	ok(c.t, c.Printed(c.t.Context(), c.session(name), g))
}

// inbox is a page that was printed.
func (c *cast) inbox(name string, bytes int) store.Inbox {
	c.t.Helper()
	in := c.give(name, bytes)
	c.printed(name, in.Given)
	return in
}

// read is all that is new for one, printed.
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
	t.Parallel()
	c := newCast(t)
	quiet1 := c.post("ann", atX, "").Item.ID
	woke1 := c.post("ann", atX, "@works").Item.ID
	quiet2 := c.post("ann", atX, "").Item.ID
	woke2 := c.post("ann", store.Where{To: []string{"works"}}, "").Item.ID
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
	t.Parallel()
	c := newCast(t)
	text := strings.Repeat("a long text ", 1000)
	root, err := c.Post(t.Context(), store.New{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Where: store.Where{To: []string{"joe", "eve"}}, Title: "the question", Text: text})
	ok(t, err)
	posted := c.now()
	c.forward(time.Minute)
	answer := c.reply("eve", root.Item.ID, "@joe the answer").Item.ID
	in := c.inbox("joe", plenty)
	if len(in.Entries) != 2 {
		t.Fatalf("the inbox holds %v", numbers(in))
	}
	q := in.Entries[0]
	if i := q.Item; i.Author != "ann/scout" || i.Title != "the question" || i.Text != text || i.Size != len(text) || !i.Created.Equal(posted) || i.Parent != 0 || i.Root != root.Item.ID || q.Why != rule.Sent || !q.Wakes {
		t.Errorf("the question is %+v", q)
	}
	if at := q.Item.At; at.Path != "" || at.Everyone || !slices.Equal(at.To, []string{"eve", "joe"}) {
		t.Errorf("it was sent to %+v, want eve and joe", at)
	}
	a := in.Entries[1]
	if i := a.Item; i.ID != answer || i.Author != "eve" || i.Title != "" || i.Text != "@joe the answer" || i.Parent != root.Item.ID || i.Answers != root.Item.ID || i.RootTitle != "the question" || a.Why != rule.Named {
		t.Errorf("the answer is %+v", a)
	}
	at := c.post("ann", atX, "@joe")
	if i := c.inbox("joe", plenty).Entries[0].Item; i.At.Path != "/workspace/x" || len(i.At.To) != 0 || i.ID != at.Item.ID {
		t.Errorf("at a path: %+v", i)
	}
}

// "up to a set length, and only what was printed counts as read"
func TestInbox_pages(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	var ids []int64
	for range 5 {
		ids = append(ids, c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item.ID)
	}
	large := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 9000)).Item.ID
	small := c.post("ann", store.Where{To: []string{"eve"}}, "").Item.ID
	for i, want := range [][]int64{{ids[0], ids[1]}, {ids[2], ids[3]}, {ids[4]}, {large}, {small}, {}} {
		in := c.inbox("eve", 2500)
		if !slices.Equal(numbers(in), want) {
			t.Errorf("page %d holds %v, want %v", i+1, numbers(in), want)
		}
		if left := c.unread("eve"); in.Left != left {
			t.Errorf("page %d says %+v is left, and %+v is", i+1, in.Left, left)
		}
	}
	for i := range 3 {
		ids[i] = c.post("ann", store.Where{To: []string{"eve"}}, "").Item.ID
	}
	for _, want := range [][]int64{ids[:2], ids[2:3]} {
		in, err := c.Inbox(t.Context(), c.id["eve"], store.Most{Bytes: plenty, Items: 2})
		ok(t, err)
		if c.printed("eve", in.Given); !slices.Equal(numbers(in), want) || in.Left != c.unread("eve") {
			t.Errorf("a page of two holds %v, want %v, and %+v is left", numbers(in), want, in.Left)
		}
	}
	if in := c.inbox("eve", plenty); in.Left.Waking != 0 {
		t.Errorf("left: %+v", in.Left)
	}
}

// "only what was printed counts as read": a page that nobody printed is given again,
// and one that was printed never is.
func TestPrinted(t *testing.T) {
	t.Parallel()
	same := func(t *testing.T, what string, in store.Inbox, want ...int64) {
		t.Helper()
		if !slices.Equal(numbers(in), want) {
			t.Errorf("%s holds %v, want %v", what, numbers(in), want)
		}
	}
	long := strings.Repeat("a", 1000)
	t.Run("a page that never arrived", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.forward(time.Minute)
		c.give("eve", plenty)
		if n := c.unread("eve"); n.Waking != 1 {
			t.Errorf("unread: %+v, but nothing was printed", n)
		}
		if r := c.show("ann", id).Readers; len(r) != 1 || !r[0].Read.IsZero() {
			t.Errorf("ann sees that eve has read it: %+v", r)
		}
		c.stop()
		c.open()
		in := c.give("eve", plenty)
		same(t, "the page after a start", in, id)
		c.printed("eve", in.Given)
		same(t, "the next page", c.give("eve", plenty))
		if r := c.show("ann", id).Readers; !r[0].Read.Equal(c.now()) {
			t.Errorf("ann does not see that eve has read it: %+v", r)
		}
	})
	t.Run("just what that page gave out", func(t *testing.T) {
		c := newCast(t)
		old := c.post("ann", atX, long).Item.ID // quiet, and older than what wakes
		one, two := c.post("ann", atX, "@works "+long).Item.ID, c.post("ann", atX, "@works "+long).Item.ID
		quiet := c.post("ann", atX, long).Item.ID
		first := c.give("works", 1500)
		same(t, "the first page", first, one)
		all := c.give("works", plenty)
		same(t, "a longer one", all, one, two, old, quiet)
		late, lateQuiet := c.post("ann", atX, "@works").Item.ID, c.post("ann", atX, "").Item.ID
		c.printed("works", first.Given)
		same(t, "after the first was printed, the inbox", c.give("works", plenty), two, late, old, quiet, lateQuiet)
		c.printed("works", all.Given)
		same(t, "after the longer one was printed, the inbox", c.give("works", plenty), late, lateQuiet)
	})
	t.Run("printed twice", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		in := c.inbox("eve", plenty)
		next := c.post("ann", toEve, "").Item.ID
		c.printed("eve", in.Given)
		same(t, "the inbox", c.give("eve", plenty), next)
		again, err := c.Again(t.Context(), c.id["eve"])
		ok(t, err)
		same(t, "the last page", again, id)
	})
	t.Run("a text that changed before it was printed stays new", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "old").Item.ID
		in := c.give("eve", plenty)
		c.change("ann", id, "new")
		c.printed("eve", in.Given)
		if in := c.give("eve", plenty); len(in.Entries) != 1 || in.Entries[0].Item.Text != "new" {
			t.Errorf("the inbox holds %+v, want the new text", in.Entries)
		}
	})
	t.Run("a private message stays until then", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		for range 4 {
			c.forward(day - time.Minute)
			c.heard("ann", "eve")
		}
		in := c.give("eve", plenty)
		if gone := c.sweep(); len(gone) != 0 {
			t.Fatal("it went before eve had it printed")
		}
		c.printed("eve", in.Given)
		if gone := c.sweep(); !slices.Equal(gone, []int64{id}) {
			t.Errorf("%v ended, want %d", gone, id)
		}
	})
	t.Run("a session that has the name no longer", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		in := c.give("eve", plenty)
		c.forward(time.Hour)
		_, err := c.Register(t.Context(), c.session("eve-2"), store.Details{Name: "eve"})
		ok(t, err)
		refused(t, c.Printed(t.Context(), c.session("eve"), in.Given), store.TakenOver)
		same(t, "the inbox of the new session", c.give("eve", plenty), id)
	})
	t.Run("the first call arms the next wake", func(t *testing.T) {
		c := newCast(t)
		c.post("ann", toEve, "")
		c.wake("eve")
		c.give("eve", plenty)
		if !c.wake("eve") {
			t.Error("the page never arrived, and nothing wakes eve")
		}
	})
}

// "`--again` prints that page once more."
func TestAgain(t *testing.T) {
	t.Parallel()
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
	one := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item.ID
	two := c.post("ann", store.Where{To: []string{"eve"}}, strings.Repeat("a", 1000)).Item.ID
	c.inbox("eve", 1500)
	again(one)
	again(one)
	if n := c.unread("eve"); n.Waking != 1 {
		t.Errorf("unread: %+v, want 1: the page before is no news", n)
	}
	in := c.give("eve", 1500)
	again(one) // nobody has printed the other
	c.printed("eve", in.Given)
	again(two)
	c.inbox("eve", 1500) // holds nothing
	again(two)

	three, four := c.post("ann", toEve, strings.Repeat("a", 1000)).Item.ID, c.post("ann", toEve, "").Item.ID
	short, long := c.give("eve", 1100), c.give("eve", plenty)
	c.printed("eve", short.Given)
	again(three)
	c.printed("eve", long.Given)
	again(three, four) // all that the page gave out, also what was read before
	c.printed("eve", short.Given)
	again(three, four)
}

func TestInbox_ofNobody(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	_, err := c.Inbox(t.Context(), 99, store.Most{Bytes: plenty})
	refused(t, err, store.NotRegistered)
	_, err = c.Unread(t.Context(), 99)
	refused(t, err, store.NotRegistered)
	_, err = c.Again(t.Context(), 99)
	refused(t, err, store.NotRegistered)
}

// "only what was printed counts as read": a page of another agent confirms nothing.
func TestPrinted_byAnother(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", store.Where{To: []string{"eve", "far"}}, "")
	page := c.give("eve", plenty).Given
	before := c.dump()
	err := c.Printed(t.Context(), c.session("far"), page)
	says(t, err, store.Invalid, store.Facts{Field: "page", Problem: errcode.FieldUnknown})
	if c.dump() != before {
		t.Error("it has changed something all the same")
	}
}
