//go:build linux

package store_test

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// passes lets time pass for a store in which everybody goes on living, and gives what has ended then.
func (c *cast) passes(d time.Duration) []int64 {
	c.t.Helper()
	c.forward(d)
	c.put("update agents set ends_at = ? where ended_at is null", c.now().Add(1000*day).UnixMilli())
	ok(c.t, c.Due(c.t.Context()))
	return c.sweep()
}

// "each finished or dropped piece of work with number, title, sentence, owner and day, its text empty; each question to the
// user with its text, its title and every reply of the user in it. They hang from the root directly, or a reply from its
// question. The root stays as a shell: place, receivers, and nothing of its own words, unless it is work itself."
func TestLeft(t *testing.T) {
	t.Parallel()
	for name, root := range map[string]func(c *cast) int64{
		"in a message": func(c *cast) int64 {
			return c.post("ann", store.Where{To: []string{"eve", "user"}}, "the words of the root").Item.ID
		},
		"in work": func(c *cast) int64 {
			return c.asks(store.New{By: c.by("ann"), Where: store.Where{To: []string{"eve", "user"}}, Title: "a title", Text: "the words of the root", State: rule.StateOpen}).Item.ID
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			id := root(c)
			c.put("update news set printed_at = 1, page = 1") // everybody has read what is private
			other := c.task("ann", atX)
			group := c.asks(store.New{By: c.by("ann"), Where: in(id), Title: "a group", Text: "words", State: rule.StateOpen}).Item.ID
			task := c.asks(store.New{By: c.by("ann"), Where: in(group), Title: "a task", Text: "words @eve", State: rule.StateOpen}).Item.ID
			waits := c.task("ann", store.Where{To: []string{"eve", "user"}}, task)
			c.edit("ann", store.Edit{Item: task, Needs: []store.Need{{Item: other}, {Words: "the user has decided"}}})
			c.edit("ann", store.Edit{Item: task, Needs: whole()})
			q := c.ask("ann", in(task), store.Ask{Who: []string{"user"}, Choices: []string{"yes", "no"}}).ID
			c.reply("eve", q, "I would")
			yes := c.choose("user", q, "yes").Item.ID
			c.reply("eve", yes, "and the others?")
			more := c.reply("user", yes+1, "those too").Item.ID
			said := c.now()
			agents := c.ask("ann", in(task), store.Ask{Who: []string{"eve"}}).ID
			c.reply("user", agents, "not asked")
			doc := c.document("eve", in(group), "a design").ID
			ok(t, c.Follow(t.Context(), c.id["eve"], store.Spot{Item: task}))
			c.done("ann", agents)
			c.passes(3 * day) // the question to the user closes
			c.take("eve", task)
			c.done("eve", task)
			finished := c.now()
			if name == "in a message" {
				c.stands("all is done", map[int64]rule.State{task: rule.StateDone, group: rule.StateDone})
			}
			c.put("update news set printed_at = 1, page = 1 where printed_at is null")
			ok(t, c.Follow(t.Context(), c.id["eve"], store.Spot{Item: group}))
			if gone := c.passes(14*day - time.Millisecond); len(gone) != 0 {
				t.Fatalf("%v ended before the two weeks were over", gone)
			}
			if gone := c.passes(time.Millisecond); !slices.Equal(gone, []int64{id}) {
				t.Fatalf("%v ended, want %d", gone, id)
			}

			type line struct {
				parent, answers     int64
				title, text, result string
				state               rule.State
				owner, by           string
				finished, ends      time.Time
			}
			want := map[int64]line{
				group: {parent: id, title: "a group", state: rule.StateDone, finished: finished, ends: finished.Add(365 * day)},
				task:  {parent: id, title: "a task", result: "it works", state: rule.StateDone, owner: "eve", by: "eve", finished: finished, ends: finished.Add(365 * day)},
				q:     {parent: id, title: "a question", text: "why?", ends: said.Add(365 * day)},
				yes:   {parent: q, answers: q, text: "yes"},
				more:  {parent: q, answers: q, text: "those too"},
				id:    {},
			}
			if name == "in work" {
				want[id] = line{title: "a title", state: rule.StateDone, finished: finished, ends: finished.Add(365 * day)}
			}
			got := map[int64]line{}
			for _, s := range []store.Shown{c.show("eve", id)} {
				for _, i := range append(s.Inside, s.Item) {
					got[i.ID] = line{i.Parent, i.Answers, i.Title, i.Text, i.Result, i.State, i.Owner, i.Finisher, i.Finished, i.Ends}
					if !i.Left || i.At.Path != "" || !slices.Equal(i.At.To, []string{"user", "eve"}) || i.Document || len(i.Needs) != 0 {
						t.Errorf("%d says left %t, at %+v, needs %v", i.ID, i.Left, i.At, i.Needs)
					}
				}
			}
			if !maps.Equal(got, want) {
				t.Errorf("left are\n%+v\nwant\n%+v", got, want)
			}
			if u := c.show("ann", q).Item.Question; u.Closed.IsZero() || !slices.Equal(u.Asked[0].Chosen, []string{"yes"}) {
				t.Errorf("of the question is left %+v", u)
			}
			for _, words := range []string{"the words of the root", "a design", "I would", "not asked", "the user has decided"} {
				if n := get[int](c.home, "select count(*) from items where instr(title || text || coalesce(result, ''), ?) > 0", words); n != 0 {
					t.Errorf("%q is still there", words)
				}
			}
			for _, left := range []string{"needs", "news", "places"} {
				if n := get[int](c.home, "select count(*) from "+left+" where item in (select id from items where root = ?)", id); n != 0 {
					t.Errorf("%d of %s are still there", n, left)
				}
			}
			if n := c.show("ann", waits).Item.Needs[0]; n.Met.IsZero() || n.Item != task || n.Title != "a task" {
				t.Errorf("what needed it says %+v", n)
			}
			_, err := c.Show(t.Context(), c.by("eve"), doc, store.Part{})
			refused(t, err, store.NoItem)
			for _, i := range slices.Collect(maps.Keys(want)) {
				_, err := c.Show(t.Context(), c.by("joe"), i, store.Part{})
				refused(t, err, store.NoItem)
			}
		})
	}
}

// "A year after its day a line goes, the shell with its last line. The day of a question is that of the user's last word."
func TestLeft_aYear(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	one := c.task("ann", in(w))
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	word := c.reply("user", q, "yes").Item.ID
	c.done("ann", one) // finishes w
	c.passes(3 * day)  // closes q
	two := c.task("ann", in(w))
	c.drop("ann", two)
	c.passes(14 * day)
	is := func(when string, want ...int64) {
		t.Helper()
		var got []int64
		for _, id := range []int64{w, one, q, word, two} {
			if get[int](c.home, "select count(*) from items where id = ?", id) == 1 {
				got = append(got, id)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v are left, want %v", when, got, want)
		}
	}
	is("ended", w, one, q, word, two)
	c.passes(365*day - 17*day - time.Millisecond)
	is("before the year of the first is over", w, one, q, word, two)
	c.stop()
	c.clock.forward(50 * day)
	c.open()
	c.sweep()
	is("the server was off", w, one, q, word, two)
	c.passes(time.Millisecond)
	is("the year of what was done first is over", w, two)
	if s := c.show("eve", w); s.Item.Title != "a task" || s.Item.State != rule.StateDropped && s.Item.State != rule.StateDone {
		t.Errorf("the root is a line too: %+v", s.Item)
	}
	c.passes(3*day - time.Millisecond)
	is("before the last one", w, two)
	c.passes(time.Millisecond)
	is("the last one goes with the root")
	if n := get[int](c.home, "select count(*) from items"); n != 0 {
		t.Errorf("%d items are left", n)
	}

	// a root whose own year is over first holds the others as an empty one
	w = c.task("ann", atX)
	c.done("ann", w)
	c.passes(10 * day)
	q = c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	c.reply("user", q, "yes")
	c.passes(14 * day)
	c.passes(365*day - 24*day)
	if s := c.show("eve", w); s.Item.Title != "" || s.Item.State != "" || !slices.Equal(ids(s.Inside)[:1], []int64{q}) || s.Item.At.Path != "/workspace/x" {
		t.Errorf("its year is over, and what it holds is %v in %+v", ids(s.Inside), s.Item)
	}
	c.passes(10 * day)
	if n := get[int](c.home, "select count(*) from items"); n != 0 {
		t.Errorf("%d items are left", n)
	}
}

// "Found they are by `--find`, by number and by `GET /api/items` with `left=true`. A list without that does not show them and
// says how many there are." "Who could not read the root finds no line of it, by no way, and no count."
func TestLeft_lists(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	open, private := c.task("ann", atX), c.task("ann", toEve)
	message := c.post("ann", atX, "zebra").Item.ID
	task := c.asks(store.New{By: c.by("ann"), Where: in(message), Title: "the zebra", State: rule.StateOpen}).Item.ID
	everyone := c.post("ann", store.Where{Everyone: true}, "").Item.ID
	q := c.ask("ann", in(everyone), store.Ask{Who: []string{"user"}}).ID
	word := c.reply("user", q, "a zebra").Item.ID
	for _, id := range []int64{task, private, q} {
		c.done("ann", id)
	}
	c.put("update news set printed_at = 1, page = 1 where printed_at is null")
	c.passes(14 * day)
	later := c.post("ann", atX, "").Item.ID
	for name, b := range map[string]struct {
		which store.Which
		joe   []int64 // what a list, a search for the word and one for what is left give joe, and how many a list does not have
		found []int64
		left  []int64
		eve   int // how many more are left for eve
	}{
		"at a path":     {store.Which{At: "/workspace"}, []int64{open, later}, []int64{task}, []int64{task}, 0},
		"with everyone": {store.Which{Everyone: true}, nil, []int64{word}, []int64{q}, 0},
		"with eve":      {store.Which{With: "eve"}, nil, nil, nil, 1},
		"by ann":        {store.Which{By: "ann"}, []int64{later, open}, []int64{task}, []int64{q, task}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			see := func(who string, which store.Which) store.List {
				t.Helper()
				l, err := c.List(t.Context(), c.id[who], which, store.Page{})
				ok(t, err)
				return l
			}
			same := func(what string, l store.List, want []int64) {
				t.Helper()
				got := ids(l.Items)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) || l.Total != len(want) {
					t.Errorf("%s: %v of %d, want %v", what, got, l.Total, want)
				}
			}
			l := see("joe", b.which)
			same("the list", l, b.joe)
			if more := see("eve", b.which).Left; l.Left != len(b.left) || more != len(b.left)+b.eve {
				t.Errorf("it says to joe that %d are left and to eve %d, want %d and %d", l.Left, more, len(b.left), len(b.left)+b.eve)
			}
			b.which.Find = "ZEBRA"
			same("a search", see("joe", b.which), b.found)
			b.which.Find, b.which.Left = "", true
			l = see("joe", b.which)
			same("what is left", l, b.left)
			if l.Left != 0 {
				t.Errorf("a list of what is left says that %d are not in it", l.Left)
			}
			if got := len(see("eve", b.which).Items); got != len(b.left)+b.eve {
				t.Errorf("eve finds %d of what is left", got)
			}
			b.which.Left, b.which.State = false, []rule.State{rule.StateDone}
			same("what is done", see("joe", b.which), nil)
		})
	}
	l, err := c.List(t.Context(), c.id["ann"], store.Which{Mine: true}, store.Page{})
	ok(t, err)
	if got := ids(l.Items); !slices.Equal(got, []int64{later, open}) || l.Left != 3 {
		t.Errorf("ann has %v, and %d are left", got, l.Left)
	}
}

// What the user has said in a question and then put somewhere else is no word in it any more. Neither root takes anything
// of the other with it.
func TestLeft_movedAnswer(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	word := c.reply("user", q, "yes").Item.ID
	c.move("user", word, store.Spot{Path: "/workspace/y"})
	task := c.task("ann", in(word))
	c.done("ann", w)
	c.passes(3 * day)
	c.passes(14 * day)
	c.done("ann", task)
	c.passes(14 * day)
	c.passes(365*day - 28*day)
	if s := c.show("eve", word); !slices.Equal(ids(s.Inside), []int64{task}) || s.Item.Text != "" || s.Item.Answers != 0 {
		t.Errorf("the year of the question is over, and where its answer lies now is %+v with %v", s.Item, ids(s.Inside))
	}
	_, err := c.Show(t.Context(), c.by("eve"), q, store.Part{})
	refused(t, err, store.NoItem)
}

// Nothing can be done any more with what is left, and it says so.
func TestLeft_isOver(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	c.done("ann", w)
	c.done("ann", q)
	other := c.post("ann", atX, "").Item.ID
	c.passes(14 * day)
	other = c.post("ann", atX, "").Item.ID
	before := c.dump()
	for _, id := range []int64{w, q} {
		hand := store.Hand{By: c.by("ann"), Item: id, Result: "x"}
		for name, do := range map[string]func() error{
			"take": func() error { _, err := c.Take(t.Context(), hand); return err },
			"give": func() error { _, err := c.Give(t.Context(), hand); return err },
			"done": func() error { _, err := c.Done(t.Context(), hand); return err },
			"drop": func() error { _, err := c.Drop(t.Context(), c.by("ann"), id, ""); return err },
			"reply": func() error {
				_, err := c.Reply(t.Context(), store.Reply{By: c.by("ann"), To: id, Text: "x"})
				return err
			},
			"post": func() error {
				_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: in(id), Title: "x"})
				return err
			},
			"title": func() error {
				_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Title: new("x")})
				return err
			},
			"move": func() error {
				_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, To: store.Spot{Path: "/x"}})
				return err
			},
			"put into": func() error {
				_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: other, To: store.Spot{Item: id}})
				return err
			},
			"follow": func() error { return c.Follow(t.Context(), c.id["ann"], store.Spot{Item: id}) },
		} {
			t.Run(fmt.Sprint(name, " ", id), func(t *testing.T) { refused(t, do(), store.Over) })
		}
		i := c.show("ann", id).Item
		if can := i.Can(c.by("ann"), c.now()); can.Ask || can.Closes || can.Become || can.Keep || can.Plan || can.Shelve {
			t.Errorf("%d can be %+v", id, can)
		}
	}
	if after := c.dump(); after != before {
		t.Errorf("something was saved:\n%s\nbefore:\n%s", after, before)
	}
}

// "Somebody opens the root in the very moment in which it ends, 200 times: it is whole or over, never half."
func TestSweep_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	type tree struct{ root, task, doc int64 }
	rounds, _ := asked("GRELOT_ROUNDS", 200)
	var opened, over int
	for range rounds {
		tree := tree{root: c.task("ann", atX)}
		tree.task, tree.doc = c.task("ann", in(tree.root)), c.document("ann", in(tree.root), "text").ID
		c.done("ann", tree.task)
		c.forward(14 * day)
		c.put("update agents set ends_at = ?", c.now().Add(1000*day).UnixMilli())
		var got store.Shown
		var gone []int64
		var errs [2]error
		var both sync.WaitGroup
		both.Go(func() { got, errs[0] = c.Show(t.Context(), c.by("eve"), tree.root, store.Part{}) })
		both.Go(func() { gone, errs[1] = c.Sweep(t.Context()) })
		both.Wait()
		ok(t, errs[0])
		ok(t, errs[1])
		wasThere := len(got.Inside) == 2 && !got.Item.Left
		switch isOver := slices.Contains(gone, tree.root); {
		case !wasThere && (!got.Item.Left || len(got.Inside) != 1 || got.Inside[0].Text != ""):
			t.Fatalf("it is seen half: %+v", got)
		case wasThere == isOver:
			t.Fatalf("whoever opened it found it whole: %t, and it ended: %t", wasThere, isOver)
		case isOver:
			over++
		default:
			opened++
			if e := c.ends(tree.root); !e.Equal(c.now().Add(14 * day)) {
				t.Fatalf("it was opened, and ends %v", e)
			}
		}
		c.put("delete from items")
	}
	t.Logf("opened first %d times, ended first %d times", opened, over)
}
