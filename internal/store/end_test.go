//go:build linux

package store_test

import (
	"slices"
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

// "it ends three days after the last word in it, or what `--keep` says", with all
// that lies in it.
func TestSweep(t *testing.T) {
	t.Run("three days after the last word", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", atX, "").Item
		other := c.post("ann", atX, "").Item
		c.forward(2 * day)
		inside := c.post("eve", store.Where{Inside: id}, "").Item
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
			c.reply("eve", p.Item, "a word")
			c.lasts(p.Item, keep)
		})
	}
	t.Run("a changed text or title is a word", func(t *testing.T) {
		for _, change := range []store.Edit{{Title: new("new")}, {Text: new("new")}} {
			c := newCast(t)
			p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: 5 * time.Minute})
			ok(t, err)
			c.forward(4 * time.Minute)
			change.By, change.Item = c.by("ann"), p.Item
			_, err = c.Change(t.Context(), change)
			ok(t, err)
			c.lasts(p.Item, 5*time.Minute)
		}
	})
	t.Run("a document and unfinished work do not end", func(t *testing.T) {
		c := newCast(t)
		doc, work := c.post("ann", atX, "").Item, c.work(c.post("ann", atX, "").Item, "ann")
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
		root := c.work(c.post("ann", atX, "").Item, "ann")
		task := c.work(c.post("ann", store.Where{Inside: root}, "").Item, "eve")
		ends := func() time.Time {
			c.reply("joe", task, "a word")
			return when(c.home, "select ends_at from items where id = ?", root)
		}
		if got := ends(); !got.IsZero() {
			t.Errorf("with an open task in it, it ends %v", got)
		}
		c.put("update items set state = 'done', finished_at = ? where id = ?", c.now().UnixMilli(), task)
		if got, want := ends(), c.now().Add(14*day); !got.Equal(want) {
			t.Errorf("with its only task done it ends %v, want %v", got, want)
		}
	})
	t.Run("nor does an open question", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", atX, "").Item
		c.put("insert into asked(item, who) values(?, ?)", c.reply("ann", id, "?").Item, rule.User)
		c.reply("eve", id, "hm")
		c.forward(400 * day)
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("%v ended", gone)
		}
	})
	t.Run("nothing of finished work is lost yet", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", atX, "").Item
		c.put("update items set state = 'done', finished_at = ? where id = ?", c.now().UnixMilli(), id)
		c.reply("eve", id, "good")
		c.forward(400 * day)
		if gone := c.sweep(); len(gone) != 0 {
			t.Errorf("%v ended, and what has to stay of it for a year is gone with it", gone)
		}
	})
}

// "One that was sent to certain agents waits until each of them has read it or can
// no longer come back."
func TestSweep_waits(t *testing.T) {
	t.Run("until each has read it", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "").Item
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
		id := c.post("ann", toEve, "").Item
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
		id := c.post("ann", toEve, "").Item
		c.end() // eve gave no sign for a day
		c.lasts(id, 3*day)
	})
	t.Run("also for its author, when the answer came after it had gone", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item
		c.read("eve")
		answer := c.reply("eve", id, "yes").Item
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
		id := c.post("ann", toEve, "").Item
		c.read("eve")
		c.reply("eve", id, "yes")
		c.end()
		c.lasts(id, 3*day)
	})
	t.Run("one that came back still has to read it", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", toEve, "").Item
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
		id := c.post("ann", toEve, "").Item
		c.drop("ann", id)
		c.lasts(id, 3*day)
	})
	t.Run("not at a path, nor with everyone", func(t *testing.T) {
		c := newCast(t)
		id := c.post("ann", store.Where{Everyone: true}, "@eve").Item
		c.lasts(id, 3*day)
	})
}

// "it asks once more whether the time is over": whoever says something in the same
// moment comes before it or after it.
func TestSweep_asksAgain(t *testing.T) {
	c := newCast(t)
	id := c.post("ann", atX, "").Item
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
	c := newCast(t)
	message := c.post("ann", toEve, "").Item
	work := c.post("ann", atX, "").Item
	c.put("update items set state = 'done', finished_at = ? where id = ?", c.now().UnixMilli(), work)
	c.reply("eve", work, "good")
	question := c.post("ann", atX, "").Item
	c.put("insert into asked(item, who) values(?, ?)", question, c.id["eve"])
	c.put("update items set closed_at = ? where id = ?", c.now().Add(30*time.Minute).UnixMilli(), question)
	for range 60 {
		c.forward(time.Minute)
		_, err := c.Beat(t.Context())
		ok(t, err)
	}
	c.stop()
	c.forward(30 * day)
	c.open()
	c.inbox("eve", plenty)
	c.reply("ann", work, "thanks")
	if gone := c.sweep(); len(gone) != 0 {
		t.Fatalf("%v went because the server was off", gone)
	}
	if got, want := when(c.home, "select ends_at from items where id = ?", work), c.now().Add(14*day-time.Hour); !got.Equal(want) {
		t.Errorf("the work ends %v, want %v", got, want)
	}
	if got, want := c.show("eve", question).Item.Ends, c.now().Add(3*day-30*time.Minute); !got.Equal(want) {
		t.Errorf("the question ends %v, want %v: its end counts as a word in it", got, want)
	}
	c.lasts(message, 3*day-time.Hour)
}
