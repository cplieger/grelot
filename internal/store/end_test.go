//go:build linux

package store_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) sweep() []int64 {
	c.t.Helper()
	gone, err := c.Sweep(c.t.Context())
	ok(c.t, err)
	return gone
}

// lasts lets time pass until just before a root is over and then to that moment,
// and fails unless it goes just then.
func (c *cast) lasts(id int64, more time.Duration) {
	c.t.Helper()
	c.forward(more - time.Millisecond)
	if gone := c.sweep(); slices.Contains(gone, id) {
		c.t.Fatalf("item %d went before its time was over", id)
	}
	c.forward(time.Millisecond)
	if gone := c.sweep(); !slices.Contains(gone, id) {
		c.t.Fatalf("item %d stays: it ends %v, and it is %v", id, when(c.home, "select ends_at from items where id = ?", id), c.now())
	}
}

func (c *cast) heard(names ...string) {
	c.t.Helper()
	for _, name := range names {
		_, err := c.Caller(c.t.Context(), c.on("one", name))
		ok(c.t, err)
	}
}

// "A document lies in it: it does not end until that is dropped", at any depth. "The clock begins when
// the last one is dropped", or put somewhere else.
func TestSweep_documentInAMessage(t *testing.T) {
	t.Parallel()
	put := func(c *cast) (root, first, second int64) {
		root = c.post("ann", atX, "").Item.ID
		first = c.document("eve", store.Where{Inside: c.reply("eve", root, "a remark").Item.ID}, "the work of weeks").ID
		second = c.document("ann", store.Where{Inside: root}, "more").ID
		c.put("update agents set ends_at = ends_at + ?", (90 * day).Milliseconds())
		c.forward(30 * day)
		if gone := c.sweep(); len(gone) != 0 || !c.ends(root).IsZero() {
			c.t.Fatalf("after 30 days %v are gone, and it ends %v", gone, c.ends(root))
		}
		return root, first, second
	}
	t.Run("dropped", func(t *testing.T) {
		c := newCast(t)
		root, first, second := put(c)
		c.drop("eve", first)
		if e := c.ends(root); !e.IsZero() {
			t.Errorf("another document lies in it, and it ends %v", e)
		}
		c.drop("ann", second)
		c.forward(2 * day)
		c.take("joe", first)
		c.forward(10 * day)
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("one was brought back, and %v are gone", gone)
		}
		c.drop("joe", first)
		c.lasts(root, 3*day)
	})
	t.Run("moved", func(t *testing.T) {
		c := newCast(t)
		root, first, second := put(c)
		other := c.post("ann", atX, "").Item.ID
		c.move("eve", first, store.Spot{Item: other})
		c.move("ann", second, store.Spot{Path: "/workspace/y"})
		c.lasts(root, 3*day)
		if gone := c.sweep(); len(gone) != 0 || !c.ends(other).IsZero() || !c.ends(second).IsZero() {
			t.Errorf("where the documents lie now ends at %v and %v", c.ends(other), c.ends(second))
		}
	})
	t.Run("with work in it", func(t *testing.T) { // "in a work item it goes with the item"
		c := newCast(t)
		root := c.work(c.post("ann", atX, "").Item.ID, "ann")
		c.document("ann", store.Where{Inside: root}, "")
		c.done("ann", root)
		c.reply("eve", root, "well done")
		if want := c.now().Add(14 * day); !c.ends(root).Equal(want) {
			t.Errorf("finished work with a document in it ends at %v, want %v", c.ends(root), want)
		}
	})
}

// "Otherwise there was work in it: it ends two weeks after the last of it was finished, somebody opened it, or the last word was
// said in it, whichever came last. Posting, moving, answering, closing and dropping are words." "A document lies in it that lies
// in no work: it does not end before that is dropped."
func TestSweep_work(t *testing.T) {
	t.Parallel()
	const weeks = 14 * day
	brought := func(c *cast, state rule.State) int64 {
		return c.asks(store.New{By: c.by("ann"), Where: atX, Title: "a plan", State: state, Inside: []store.Piece{{Word: "one", Title: "done long ago", State: rule.StateDone, At: c.now().Add(-80 * day)}}}).Item.ID
	}
	for name, last := range map[string]func(c *cast) int64{
		"a plan that is brought over with work done long ago": func(c *cast) int64 { return brought(c, rule.StateOpen) },
		"a message with such work in it":                      func(c *cast) int64 { return brought(c, "") },
		"what was open in it is put somewhere else": func(c *cast) int64 {
			root := brought(c, "")
			task := c.task("ann", in(root))
			c.forward(30 * day)
			c.move("ann", task, store.Spot{Path: "/workspace/y"})
			return root
		},
		"so is an answer": func(c *cast) int64 {
			root := brought(c, "")
			answer := c.reply("ann", root, "a thought of its own").Item.ID
			c.forward(13 * day)
			c.move("ann", answer, store.Spot{Path: "/workspace/y"})
			return root
		},
		"a question in it closes": func(c *cast) int64 {
			root := brought(c, "")
			c.ask("ann", in(root), store.Ask{Who: []string{"eve"}, Closes: 30 * day})
			c.forward(30 * day)
			ok(c.t, c.Due(c.t.Context()))
			return root
		},
		"a reply on the last day": func(c *cast) int64 {
			root := brought(c, "")
			c.forward(13 * day)
			c.reply("eve", root, "good")
			return root
		},
		"what was written last is taken back": func(c *cast) int64 {
			root := brought(c, "")
			answer := c.reply("ann", root, "good").Item.ID
			c.forward(time.Hour)
			c.drop("ann", answer)
			return root
		},
		"a document beside finished work, dropped": func(c *cast) int64 {
			root := brought(c, "")
			d := c.document("ann", in(root), "the work of weeks").ID
			c.put("update agents set ends_at = ends_at + ?", (90 * day).Milliseconds())
			c.forward(60 * day)
			if gone := c.sweep(); len(gone) != 0 || !c.ends(root).IsZero() {
				c.t.Fatalf("after two months %v are gone, and it ends %v", gone, c.ends(root))
			}
			c.drop("ann", d)
			return root
		},
		"a document in finished work": func(c *cast) int64 {
			root := c.post("ann", atX, "").Item.ID
			task := c.task("ann", in(root))
			c.document("ann", in(c.reply("eve", task, "a remark").Item.ID), "")
			c.forward(30 * day)
			c.done("ann", task)
			return root
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newCast(t)
			c.lasts(last(c), weeks)
		})
	}
}

// "it ends three days after the last word in it, or what `--keep` says", with all
// that lies in it.
func TestSweep(t *testing.T) {
	t.Parallel()
	t.Run("three days after the last word", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", atX, "").Item.ID
		other := c.post("ann", atX, "").Item.ID
		c.forward(2 * day)
		inside := c.post("eve", store.Where{Inside: id}, "").Item.ID
		c.reply("joe", inside, "the last word")
		ok(t, c.Follow(t.Context(), c.id["joe"], store.Spot{Item: inside}))
		c.lasts(other, day)
		c.lasts(id, 2*day)
		for _, left := range []string{"select count(*) from items", "select count(*) from news", "select count(*) from places where item is not null"} {
			if n := get[int](c.home, left); n != 0 {
				t.Errorf("%s = %d, want nothing left", left, n)
			}
		}
	})
	for name, keep := range map[string]time.Duration{"longer": 14 * day, "shorter": 4 * time.Hour} {
		t.Run(name+", as its author says", func(t *testing.T) {
			c := newCast(t)
			p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: keep})
			ok(t, err)
			c.forward(time.Hour)
			c.reply("eve", p.Item.ID, "a word")
			c.lasts(p.Item.ID, keep)
		})
	}
	t.Run("a changed text or title is a word", func(t *testing.T) {
		for _, change := range []store.Edit{{Title: new("new")}, {Text: new("new")}} {
			c := newCast(t)
			p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 5 * time.Minute})
			ok(t, err)
			c.forward(4 * time.Minute)
			change.By, change.Item = c.by("ann"), p.Item.ID
			_, err = c.Change(t.Context(), change)
			ok(t, err)
			c.lasts(p.Item.ID, 5*time.Minute)
		}
	})
	t.Run("a document and unfinished work do not end", func(t *testing.T) {
		c := newCast(t)
		doc, work := c.post("ann", atX, "").Item.ID, c.work(c.post("ann", atX, "").Item.ID, "ann")
		c.put("update items set document = 1 where id = ?", doc)
		c.reply("eve", doc, "good")
		c.reply("eve", work, "good")
		c.forward(400 * day)
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("%v ended", gone)
		}
	})
	t.Run("work is finished with the last work in it", func(t *testing.T) {
		c := newCast(t)
		root := c.work(c.post("ann", atX, "").Item.ID, "ann")
		task := c.work(c.post("ann", store.Where{Inside: root}, "").Item.ID, "eve")
		ends := func() time.Time {
			c.reply("joe", task, "a word")
			return when(c.home, "select ends_at from items where id = ?", root)
		}
		if got := ends(); !got.IsZero() {
			t.Errorf("with an open task in it, it ends %v", got)
		}
		c.done("eve", task)
		if got, want := ends(), c.now().Add(14*day); !got.Equal(want) {
			t.Errorf("with its only task done it ends %v, want %v", got, want)
		}
	})
}

// "One that was sent to certain agents waits until each of them has read it or can
// no longer come back."
func TestSweep_waits(t *testing.T) {
	t.Parallel()
	t.Run("until each has read it", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "").Item.ID
		if got := when(c.home, "select ends_at from items where id = ?", id); !got.IsZero() {
			t.Errorf("it says that it ends %v, but nobody has read it", got)
		}
		for range 10 {
			c.forward(day - time.Minute)
			c.heard("eve", "joe")
			if gone := c.sweep(); len(gone) != 0 {
				t.Fatal("it went before anybody had read it")
			}
		}
		c.inbox("eve", plenty)
		if gone := c.sweep(); len(gone) != 0 {
			t.Fatal("it went before joe had read it")
		}
		c.inbox("joe", plenty)
		if gone := c.sweep(); !slices.Equal(gone, []int64{id}) {
			t.Errorf("all have read it and its three days are long over, and %v ended", gone)
		}
	})
	t.Run("also for the last word in it", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.inbox("eve", plenty)
		c.reply("ann", id, "one thing more")
		c.forward(day - time.Minute)
		c.heard("eve")
		c.forward(day - time.Minute)
		c.heard("eve")
		c.forward(day - time.Minute)
		c.heard("eve")
		c.forward(time.Hour)
		if gone := c.sweep(); len(gone) != 0 {
			t.Error("eve has still to read what was added")
		}
	})
	t.Run("until one that is gone can no longer come back", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.end() // eve gave no sign for a day
		c.lasts(id, 3*day)
	})
	t.Run("also for its author, when the answer came after it had gone", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.read("eve")
		answer := c.reply("eve", id, "yes").Item.ID
		c.forward(day)
		c.heard("eve")
		_, err := c.EndNames(t.Context())
		ok(t, err)
		c.forward(3*day - time.Second)
		if gone := c.sweep(); len(gone) != 0 {
			t.Fatal("the answer went while ann could still come back")
		}
		_, err = c.Register(t.Context(), c.session("ann"), store.Details{Name: "ann"})
		ok(t, err)
		c.forward(time.Hour)
		if gone := c.sweep(); len(gone) != 0 {
			t.Fatal("the answer went although ann is back")
		}
		if in := c.read("ann"); !slices.Equal(numbers(in), []int64{answer}) {
			t.Errorf("ann finds %v, want the answer %d", numbers(in), answer)
		}
		if gone := c.sweep(); !slices.Equal(gone, []int64{id}) {
			t.Errorf("%v ended", gone)
		}
	})
	t.Run("and no longer than its author can come back", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.read("eve")
		c.reply("eve", id, "yes")
		c.end()
		c.lasts(id, 3*day)
	})
	t.Run("one that came back still has to read it", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.end()
		if got, want := when(c.home, "select ends_at from items where id = ?", id), c.now().Add(3*day); !got.Equal(want) {
			t.Errorf("while eve is gone it ends %v, want %v", got, want)
		}
		c.forward(2 * day)
		c.agent("eve")
		if got := when(c.home, "select ends_at from items where id = ?", id); !got.IsZero() {
			t.Errorf("eve is back, and it ends %v", got)
		}
		for range 5 {
			c.forward(day - time.Minute)
			c.heard("eve")
			if gone := c.sweep(); len(gone) != 0 {
				t.Fatal("it went although eve is back")
			}
		}
		if in := c.inbox("eve", plenty); !slices.Equal(numbers(in), []int64{id}) {
			t.Errorf("the inbox of eve holds %v, want what waited for it", numbers(in))
		}
		if gone := c.sweep(); !slices.Equal(gone, []int64{id}) {
			t.Errorf("%v ended", gone)
		}
	})
	t.Run("not for what was taken back", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item.ID
		c.drop("ann", id)
		c.lasts(id, 3*day)
	})
	t.Run("not at a path, nor with everyone", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", store.Where{Everyone: true}, "@eve").Item.ID
		c.lasts(id, 3*day)
	})
}

// One that cannot end holds up none of the others, and the error says which one it is.
func TestSweep_oneFails(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	bad, good := c.post("ann", atX, "").Item.ID, c.post("ann", atX, "").Item.ID
	badQ, goodQ := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: 3 * day}).ID, c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: 3 * day}).ID
	c.put(fmt.Sprintf("create trigger item before delete on items when old.id = %d begin select raise(abort, 'this one fails'); end", bad))
	c.put(fmt.Sprintf("create trigger question before update of closed_at on items when old.id = %d begin select raise(abort, 'this one fails'); end", badQ))
	c.put(fmt.Sprintf("create trigger name before update of ended_at on agents when old.id = %d begin select raise(abort, 'this one fails'); end", c.id["ann"]))
	fails := func(what string, err error, id int64) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d: ", id)) || strings.Count(err.Error(), "this one fails") != 1 {
			t.Errorf("%s: %v, want one error that names %d", what, err, id)
		}
	}
	c.forward(3 * day)
	gone, err := c.EndNames(t.Context())
	if fails("EndNames()", err, c.id["ann"]); len(gone) != len(c.id)-2 { // but ann and the user
		t.Errorf("%d names ended, want all others: %+v", len(gone), gone)
	}
	fails("Due()", c.Due(t.Context()), badQ)
	if c.show("user", goodQ).Item.Question.Closed.IsZero() {
		t.Error("the other question is still open")
	}
	ended, err := c.Sweep(t.Context())
	if fails("Sweep()", err, bad); !slices.Equal(ended, []int64{good}) {
		t.Errorf("%v ended, want %d", ended, good)
	}
}

// "it asks once more whether the time is over": whoever says something in the same
// moment comes before it or after it.
func TestSweep_asksAgain(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
	c.forward(3 * day)
	c.reply("eve", id, "just in time")
	c.put("update items set ends_at = ? where id = ?", c.now().UnixMilli(), id) // as the sweep saw it a moment ago
	if gone := c.sweep(); len(gone) != 0 {
		t.Error("it went with a new word in it")
	}
	if got, want := when(c.home, "select ends_at from items where id = ?", id), c.now().Add(3*day); !got.Equal(want) {
		t.Errorf("it ends %v, want %v", got, want)
	}
}

// "nobody loses a name, work or an unread message because the server was away":
// also when the end is worked out anew afterwards.
func TestSweep_afterTheServerWasOff(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	message := c.post("ann", toEve, "").Item.ID
	work := c.post("ann", atX, "").Item.ID
	c.put("update items set state = 'done', finished_at = ?1, rests_at = ?1 where id = ?2", c.now().UnixMilli(), work)
	c.reply("eve", work, "good")
	question := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: 30 * time.Minute}).ID
	for range 60 {
		c.forward(time.Minute)
		_, err := c.Beat(t.Context())
		ok(t, err)
		ok(t, c.Due(t.Context()))
	}
	c.stop()
	c.forward(30 * day)
	c.open()
	c.inbox("eve", plenty)
	c.reply("ann", work, "thanks")
	if gone := c.sweep(); len(gone) != 0 {
		t.Fatalf("%v went because the server was off", gone)
	}
	if got, want := when(c.home, "select ends_at from items where id = ?", work), c.now().Add(14*day); !got.Equal(want) {
		t.Errorf("the work ends %v, want %v", got, want)
	}
	if got, want := c.show("eve", question).Item.Ends, c.now().Add(3*day-30*time.Minute); !got.Equal(want) {
		t.Errorf("the question ends %v, want %v: its end counts as a word in it", got, want)
	}
	c.lasts(message, 3*day-time.Hour)
}
