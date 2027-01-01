//go:build linux

package store_test

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// news is what an agent hears since it has looked last, each as "why item", and "quietly" where it does not
// wake it.
func (c *cast) news(name string) (all []string) {
	c.t.Helper()
	if !get[bool](c.home, "select exists(select 1 from news where agent = ? and printed_at is null)", c.id[name]) { // most have none
		return nil
	}
	in := c.give(name, plenty)
	for _, e := range in.Entries {
		line := fmt.Sprintf("%s %d", e.Why, e.Item.ID)
		if !e.Wakes {
			line += " quietly"
		}
		all = append(all, line)
	}
	if name != "user" {
		c.printed(name, in.Given)
	}
	slices.Sort(all)
	return all
}

// The rows of the table "Waking" that speak of work: each done by an agent at a path, and by a helper among
// certain agents. eve does it, and the others hear of it.
func TestWaking_work(t *testing.T) {
	t.Parallel()
	among := []string{"ann", "eve", "joe", "far", "follows"}
	type news = map[string][]string
	hears := func(all map[string]string) news {
		out := news{}
		for name, lines := range all {
			out[name] = strings.Split(lines, ", ")
		}
		return out
	}
	for name, row := range map[string]struct {
		// before says what is there, and then what eve does. It gives what each hears of it.
		before func(c *cast, at store.Where) (do func(eve rule.Who) error, want map[string]string)
	}{
		"work is given to somebody": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			id := c.task("ann", at)
			c.take("eve", id)
			return func(eve rule.Who) error {
				_, err := c.Give(c.t.Context(), store.Hand{By: eve, Item: id, To: "joe"})
				return err
			}, map[string]string{"joe": fmt.Sprint("given ", id)}
		}},
		"what somebody waits for is done, and that can start": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("ann", at)
			id := c.task("ann", at, need)
			c.take("joe", id)
			return finishes(c, need), map[string]string{"joe": fmt.Sprintf("needdone %d, starts %d", need, id), "ann": fmt.Sprintf("made %d quietly", need)}
		}},
		"who made it waits for it too, and hears once": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("ann", at)
			id := c.task("ann", at, need)
			c.take("ann", id)
			return finishes(c, need), map[string]string{"ann": fmt.Sprintf("needdone %d, starts %d", need, id)}
		}},
		"what somebody waits for is done, and that waits for more": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need, more := c.task("ann", at), c.task("ann", at)
			id := c.task("ann", at, need, more)
			c.take("joe", id)
			return finishes(c, need), map[string]string{"joe": fmt.Sprint("needdone ", need), "ann": fmt.Sprintf("made %d quietly", need)}
		}},
		"what a work item waits for is done: who has something in it can start": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("ann", at)
			w := c.task("ann", at, need)
			id := c.task("ann", in(w))
			c.take("far", w)
			c.take("joe", id)
			return finishes(c, need), map[string]string{"joe": fmt.Sprint("starts ", id), "far": fmt.Sprintf("needdone %d, starts %d", need, w), "ann": fmt.Sprintf("made %d quietly", need)}
		}},
		"what nobody has waits for it: only who made it hears": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("ann", at)
			c.task("ann", at, need)
			return finishes(c, need), map[string]string{"ann": fmt.Sprintf("made %d quietly", need)}
		}},
		"what somebody needs is dropped": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("ann", at)
			c.take("joe", c.task("ann", at, need))
			return drops(c, need), map[string]string{"joe": fmt.Sprint("needdropped ", need), "ann": fmt.Sprintf("made %d quietly", need)}
		}},
		"what is needed by work that nobody has is dropped: who wrote that": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need := c.task("far", at)
			c.task("ann", at, need)
			return drops(c, need), map[string]string{"ann": fmt.Sprint("needdropped ", need), "far": fmt.Sprintf("made %d quietly", need)}
		}},
		"what is needed by work that nobody has is dropped: who has what that lies in": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			need, w := c.task("far", at), c.task("ann", at)
			c.task("ann", in(c.post("ann", in(w), "").Item.ID), need)
			c.take("joe", w)
			return drops(c, need), map[string]string{"joe": fmt.Sprint("needdropped ", need), "far": fmt.Sprintf("made %d quietly", need)}
		}},
		"the last work in it is done: who has it, and who waits for it": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("ann", at)
			last := c.task("ann", in(w))
			id := c.task("ann", at, w)
			c.take("joe", w)
			c.take("far", id)
			return finishes(c, last), map[string]string{"joe": fmt.Sprint("finishes ", w), "far": fmt.Sprintf("needdone %d, starts %d", w, id), "ann": fmt.Sprintf("made %d quietly, made %d quietly", w, last)}
		}},
		"the last work in it is done: who wrote it, when nobody has it": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("ann", at)
			last := c.task("ann", in(w))
			return finishes(c, last), map[string]string{"ann": fmt.Sprintf("finishes %d, made %d quietly", w, last)}
		}},
		"not the last": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("ann", at)
			c.task("ann", in(w))
			one := c.task("ann", in(w))
			return finishes(c, one), map[string]string{"ann": fmt.Sprintf("made %d quietly", one)}
		}},
		"new work in what was finished": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("ann", at)
			c.take("joe", w)
			c.done("far", c.task("ann", in(w)))
			next := get[int64](c.home, "select max(id) + 1 from items")
			return func(eve rule.Who) error {
				_, err := c.Post(c.t.Context(), store.New{By: eve, Where: in(w), Title: "more", State: rule.StateOpen})
				return err
			}, map[string]string{"joe": fmt.Sprint("keeps ", next)}
		}},
		"what was finished is taken again": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("ann", at)
			c.take("joe", w)
			id := c.task("ann", in(w))
			c.done("far", id)
			return func(eve rule.Who) error {
				_, err := c.Take(c.t.Context(), store.Hand{By: eve, Item: id})
				return err
			}, map[string]string{"joe": fmt.Sprint("opened ", w), "far": fmt.Sprint("opened ", id)}
		}},
		"a work item is dropped, with what is unfinished in it": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			w := c.task("far", at)
			id := c.task("ann", in(w))
			c.hand("ann", id, "joe")
			c.task("joe", in(w))
			c.done("joe", c.task("ann", in(w)))
			return drops(c, w), map[string]string{"joe": fmt.Sprintf("dropped %d, made %d quietly", id, id+1), "far": fmt.Sprintf("made %d quietly", w), "ann": fmt.Sprintf("made %d quietly", id)}
		}},
		"something is said to work": {func(c *cast, at store.Where) (func(rule.Who) error, map[string]string) {
			id := c.task("ann", at)
			c.take("joe", id)
			return func(eve rule.Who) error {
				_, err := c.Reply(c.t.Context(), store.Reply{By: eve, To: id, Text: "how?"})
				return err
			}, map[string]string{"ann": fmt.Sprint("answered ", id+1), "joe": fmt.Sprint("keeps ", id+1)}
		}},
	} {
		for _, how := range []struct {
			place  string
			at     store.Where
			helper string
		}{{"at a path", atX, ""}, {"among some", store.Where{To: among}, "scout"}} {
			t.Run(name+", "+how.place, func(t *testing.T) {
				t.Parallel()
				c := newCast(t)
				do, says := row.before(c, how.at)
				for name := range c.id {
					c.news(name)
				}
				ok(t, do(rule.Who{Agent: c.id["eve"], Helper: how.helper}))
				want := hears(says)
				for name := range c.id {
					if got := c.news(name); name != "user" && !slices.Equal(got, want[name]) {
						t.Errorf("%s hears %v, want %v", name, got, want[name])
					}
				}
			})
		}
	}
}

func finishes(c *cast, id int64) func(rule.Who) error {
	return func(eve rule.Who) error {
		_, err := c.Done(c.t.Context(), store.Hand{By: eve, Item: id, Result: "so"})
		return err
	}
}

func drops(c *cast, id int64) func(rule.Who) error {
	return func(eve rule.Who) error { _, err := c.Drop(c.t.Context(), eve, id, "why"); return err }
}

// "Nobody is woken by what it did itself." Its answer says what can start. What a helper did is not done by its
// agent.
func TestWaking_workOfOneself(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("eve", atX)
	c.take("eve", w)
	needs := []int64{c.task("eve", in(w)), c.task("eve", in(w))}
	id := c.task("eve", in(w), needs[0])
	c.take("eve", id)
	c.news("eve")
	if p := c.done("eve", needs[0]); !slices.Equal(p.Starts, []int64{id}) || len(p.Woken) != 0 {
		t.Errorf("eve can go on with %v, want %d, and wakes %+v", p.Starts, id, p.Woken)
	}
	if got := c.news("eve"); len(got) != 0 {
		t.Errorf("eve hears of what she did: %v", got)
	}
	c.done("eve", id)
	p, err := c.Done(t.Context(), store.Hand{By: rule.Who{Agent: c.id["eve"], Helper: "scout"}, Item: needs[1], Result: "so"})
	ok(t, err)
	if want := []string{fmt.Sprint("finishes ", w), fmt.Sprintf("made %d quietly", needs[1])}; !slices.Equal(c.news("eve"), want) || !slices.Equal(p.Finished, []int64{w}) {
		t.Errorf("her helper finishes %v, and she has to hear %v", p.Finished, want)
	}
}

// "A plan of 165 parts with needs across it, in one save: who is woken, how long it takes." "Only the root is
// news. Who owns a part, or is named in one, gets the root, once." "All or nothing."
func TestTree(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	october := c.now().AddDate(0, -2, 0)
	var parts []store.Piece
	for g := range 15 {
		group := fmt.Sprintf("group-%d", g)
		parts = append(parts, store.Piece{Word: group, Title: group, State: rule.StateOpen})
		if g > 0 {
			parts[len(parts)-1].Needs = []store.Need{{Part: fmt.Sprintf("group-%d", g-1)}}
		}
		for i := range 10 {
			p := store.Piece{Word: fmt.Sprintf("%d.%d", g, i), In: group, Title: "a task", Text: "Done when: it works", State: rule.StateOpen}
			switch {
			case g == 0:
				p.State, p.Owner, p.Result, p.At = rule.StateDone, "far", "it came home", october.Add(time.Duration(i)*time.Hour)
			case g == 1 && i == 0:
				p.State, p.Owner, p.At = rule.StateTaken, "eve", october
			case g == 1 && i == 1:
				p.Owner, p.Text = "eve", "@joe knows how"
			case g == 1 && i == 2:
				p.Needs = []store.Need{{Part: "1.0"}, {Words: "the user has decided"}}
			case g == 2 && i == 5:
				p.State, p.Result = rule.StateDropped, "not needed"
			case g == 3 && i == 0:
				p.State = rule.StateIdea
			case i > 0:
				p.Needs = []store.Need{{Part: fmt.Sprintf("%d.%d", g, i-1)}}
			}
			parts = append(parts, p)
		}
	}
	new := store.New{By: c.by("ann"), Where: atX, Title: "the plan", Text: "for @far", State: rule.StateOpen, Inside: parts}
	began := time.Now()
	p := c.asks(new)
	t.Logf("%d parts in %v", len(parts), time.Since(began))
	if len(parts) != 165 || len(p.Numbers) != 165 || p.Item.Count != 165 || p.Item.Open != 165-1-10-1 {
		t.Fatalf("of %d parts it has %d, with %d numbers, and %d are open", len(parts), p.Item.Count, len(p.Numbers), p.Item.Open)
	}
	want := heard{
		woken: why{"follows": rule.Follows, "follows-above": rule.Follows, "far": rule.Named, "joe": rule.Named, "eve": rule.Owns},
		quiet: why{"works": rule.AtPath, "works-above": rule.AtPath},
	}
	if got := said(p); !got.equal(want) {
		t.Errorf("heard by %+v, want %+v", got, want)
	}
	for name := range want.woken {
		if n := c.unread(name); n.Waking != 1 || n.Quiet != 0 {
			t.Errorf("%s has %+v to read, want the plan alone", name, n)
		}
	}
	c.sound(t, "the plan")
	at := p.Numbers
	c.stands("the plan", map[int64]rule.State{
		p.Item.ID: rule.StateFree, at["group-0"]: rule.StateDone, at["0.3"]: rule.StateDone, at["group-1"]: rule.StateFree, at["1.0"]: rule.StateTaken, at["1.1"]: rule.StateGiven,
		at["1.2"]: rule.StateWaiting, at["group-2"]: rule.StateWaiting, at["2.0"]: rule.StateWaiting, at["2.5"]: rule.StateDropped, at["3.0"]: rule.StateIdea,
	})
	if i := c.show("eve", at["0.3"]).Item; !i.Finished.Equal(october.Add(3*time.Hour)) || i.Owner != "far" || i.Finisher != "far" || i.Result != "it came home" {
		t.Errorf("what was done in October is %+v", i)
	}
	if i := c.show("eve", at["group-0"]).Item; !i.Finished.Equal(october.Add(9 * time.Hour)) {
		t.Errorf("the group was finished %v, want with the last in it", i.Finished)
	}
	c.forward(10 * time.Minute)
	ok(t, c.Due(t.Context()))
	if got := c.unread("follows"); got.Waking != 1 {
		t.Errorf("ten minutes later who follows the place has %+v to read: its posting has woken them", got)
	}

	before := c.dump()
	for name, bad := range map[string]struct {
		change func(*store.New)
		code   string
		field  string
	}{
		"a word that no part has":     {func(n *store.New) { n.Inside[3].Needs = []store.Need{{Part: "none"}} }, "invalid", "inside[3].needs[0].part"},
		"a word twice":                {func(n *store.New) { n.Inside[4].Word = n.Inside[3].Word }, "invalid", "inside[4].word"},
		"in a part that comes later":  {func(n *store.New) { n.Inside[1].In = "group-2" }, "invalid", "inside[1].in"},
		"an owner nobody knows":       {func(n *store.New) { n.Inside[3].Owner = "nobody" }, "no_agent", "inside[3].owner"},
		"a text that is too long":     {func(n *store.New) { n.Inside[3].Text = strings.Repeat("a", 64<<10+1) }, "invalid", "inside[3].text"},
		"without a title":             {func(n *store.New) { n.Inside[3].Title = "" }, "invalid", "inside[3].title"},
		"taken by nobody":             {func(n *store.New) { n.Inside[164].State = rule.StateTaken }, "invalid", "inside[164].owner"},
		"a sentence for what is open": {func(n *store.New) { n.Inside[164].Result = "x" }, "invalid", "inside[164].result"},
		"needs of a message":          {func(n *store.New) { n.Inside[164].State = "" }, "invalid", "inside[164].needs"},
		"what it lies in":             {func(n *store.New) { n.Inside[164].Needs = []store.Need{{Part: "group-14"}} }, "circle", "inside[164].needs"},
		"done tomorrow":               {func(n *store.New) { n.Inside[3].At = c.now().Add(day) }, "invalid", "inside[3].at"},
		"a circle":                    {func(n *store.New) { n.Inside[1].Needs = []store.Need{{Part: "14.9"}} }, "circle", "inside[1].needs"},
		"too many":                    {func(n *store.New) { n.Inside = slices.Concat(n.Inside, n.Inside, n.Inside, n.Inside) }, "invalid", "inside"},
		"too much": {func(n *store.New) {
			for i := range 160 {
				n.Inside[i].Text = strings.Repeat("a", 60<<10)
			}
		}, "invalid", "inside"},
	} {
		n := new
		n.Inside = slices.Clone(parts)
		bad.change(&n)
		_, err := c.Post(t.Context(), n)
		e, no := errors.AsType[*store.Error](err)
		if !no || string(e.Code) != bad.code || e.Field != bad.field {
			t.Errorf("%s: %v, want %s at %s", name, err, bad.code, bad.field)
		}
		if no && e.Code == store.Circle && (len(e.Items) != 0 || len(e.Parts) < 3 || e.Parts[0] != e.Parts[len(e.Parts)-1] || !slices.ContainsFunc(n.Inside, func(p store.Piece) bool { return p.Word == e.Parts[0] })) {
			t.Errorf("%s: the way is told as %v and %q, want the words of the parts", name, e.Items, e.Parts)
		}
	}
	if c.dump() != before {
		t.Error("something of what was refused is there")
	}

	// into work that was finished, and among certain agents
	w := c.task("ann", toEve)
	c.take("eve", w)
	c.done("ann", c.task("ann", in(w)))
	c.news("eve")
	small := store.New{By: c.by("ann"), Where: in(w), Title: "more", Inside: []store.Piece{{Word: "a", Title: "a", State: rule.StateOpen, Owner: "eve"}, {Word: "b", In: "a", Title: "b", Document: true}}}
	p = c.asks(small)
	if got := c.news("eve"); !slices.Equal(got, []string{fmt.Sprint("owns ", p.Item.ID)}) {
		t.Errorf("eve hears %v, want the one item", got)
	}
	c.stands("with more in it", map[int64]rule.State{w: rule.StateTaken, p.Numbers["a"]: rule.StateGiven})
	small.Inside[0].Owner = "joe"
	_, err := c.Post(t.Context(), small)
	says(t, err, store.CannotRead, store.Facts{Field: "inside[0].owner"})
	if !maps.Equal(map[string]int64{"a": p.Item.ID + 1, "b": p.Item.ID + 2}, p.Numbers) {
		t.Errorf("the numbers are %v", p.Numbers)
	}
}

// A tree that was finished long ago is put into open work: that is finished now, by who put it there, and who has it
// hears of it. The day of before is only the tree's own.
func TestTree_finishesWhatItIsPutInto(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	needing := c.task("ann", atX, w)
	c.take("joe", w)
	c.take("far", needing)
	for _, name := range []string{"joe", "far"} {
		c.news(name)
	}
	long := c.now().Add(-60 * day)
	p := c.asks(store.New{By: c.by("ann"), Where: in(w), Title: "what was done before", State: rule.StateOpen, Inside: []store.Piece{
		{Word: "a", Title: "a", State: rule.StateDone, At: long, Result: "so"}, {Word: "b", Title: "b", State: rule.StateDone, At: long.Add(-day)},
	}})
	if got, want := c.news("joe"), []string{fmt.Sprint("finishes ", w), fmt.Sprint("keeps ", p.Item.ID)}; !slices.Equal(got, want) {
		t.Errorf("who has the work hears %v, want %v", got, want)
	}
	if got, want := c.news("far"), []string{fmt.Sprint("needdone ", w), fmt.Sprint("starts ", needing)}; !slices.Equal(got, want) {
		t.Errorf("who waits for it hears %v, want %v", got, want)
	}
	if i := c.show("ann", w).Item; i.State != rule.StateDone || !i.Finished.Equal(c.now()) || !slices.Equal(p.Finished, []int64{w}) {
		t.Errorf("it is %s since %v, and the answer says %v", i.State, i.Finished, p.Finished)
	}
	if !p.Item.Finished.Equal(long) {
		t.Errorf("the tree was finished %v, want %v", p.Item.Finished, long)
	}
	c.sound(t, "all of it")
}
