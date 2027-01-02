//go:build linux

package store_test

import (
	"slices"
	"testing"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// "Who can read: what is sent to certain agents (`@name`, `here`) can be read by
// its author, those receivers and the user, with everything inside it, on every
// way: lists, searches, `show @name`, events, the inbox ... All other items can be
// read by every agent." Each part that adds a way out adds it here.
func TestWhoCanRead(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	const reads, not = true, false
	type item struct {
		id      int64
		readers map[string]bool
	}
	some := map[string]bool{"ann": reads, "eve": reads, "user": reads, "joe": not, "follows": not}
	all := map[string]bool{"ann": reads, "eve": reads, "user": reads, "joe": reads, "follows": reads}
	private := c.post("ann", store.Where{To: []string{"eve"}}, "@joe").Item.ID
	inside := c.post("eve", store.Where{Inside: private}, "").Item.ID
	here := c.post("far", store.Where{Everyone: true}, "").Item.ID
	items := map[string]item{
		"sent to certain agents":        {private, some},
		"put inside that":               {inside, some},
		"an answer in that":             {c.reply("ann", inside, "@joe").Item.ID, some},
		"to everyone":                   {here, all},
		"at a path":                     {c.post("ann", atX, "").Item.ID, all},
		"an answer to what lies at one": {c.reply("ann", here, "yes").Item.ID, all},
	}
	alone := c.agentOn("two", "near")
	c.id["near"] = alone
	items["here"] = item{c.post("far", store.Where{Here: true}, "").Item.ID, map[string]bool{"far": reads, "near": reads, "user": reads, "ann": not, "eve": not}}

	// Whatever goes wrong elsewhere, nobody gets news of what it cannot read.
	for _, i := range items {
		for reader := range i.readers {
			c.put("insert into news(agent, item, why, wakes, came_at) values(?, ?, 'planted', 1, 1) on conflict do nothing", c.id[reader], i.id)
		}
	}
	type way struct {
		name string
		sees func(reader string) []int64
	}
	lists := func(name string, list func(reader int64) (store.List, error)) way {
		return way{name, once(func(reader string) []int64 {
			l, err := list(c.id[reader])
			ok(t, err)
			return ids(l.Items)
		})}
	}
	inbox := map[string][]int64{}
	count := map[string]int{}
	for reader := range c.id {
		count[reader] = c.unread(reader).Waking + c.unread(reader).Quiet
		in := c.give(reader, plenty)
		inbox[reader] = numbers(in)
		if reader == "user" { // has no session: a later part says when the page has shown it
			c.put("update news set printed_at = 1, page = 1 where agent = ?", rule.User)
			c.put("update agents set page = 1 where id = ?", rule.User)
			continue
		}
		c.printed(reader, in.Given)
	}
	ways := []way{
		{"its inbox", func(reader string) []int64 { return inbox[reader] }},
		{"the last page again", func(reader string) []int64 {
			in, err := c.Again(t.Context(), c.id[reader])
			ok(t, err)
			return numbers(in)
		}},
		{"opened", func(reader string) (seen []int64) {
			for _, i := range items {
				if _, err := c.Show(t.Context(), c.by(reader), i.id, store.Part{}); err == nil {
					seen = append(seen, i.id)
				} else {
					refused(t, err, store.NoItem)
				}
			}
			return seen
		}},
		{"looked at", func(reader string) (seen []int64) {
			for _, i := range items {
				if s, err := c.Look(t.Context(), c.by(reader), i.id, store.Part{}); err == nil {
					seen = append(append(seen, s.Item.ID), ids(s.Inside)...)
				}
			}
			return seen
		}},
		{"opened, in what lies in the root", func(reader string) (seen []int64) {
			for _, i := range items {
				if s, err := c.Show(t.Context(), c.by(reader), i.id, store.Part{}); err == nil {
					seen = append(append(seen, s.Item.ID), ids(s.Inside)...)
				}
			}
			return seen
		}},
	}
	wrote := map[string]way{}
	for _, author := range []string{"ann", "eve", "far"} {
		wrote[author] = lists("what "+author+" wrote", func(reader int64) (store.List, error) {
			return c.List(t.Context(), reader, store.Which{By: author}, store.Page{})
		})
	}
	for i := range ways {
		ways[i].sees = once(ways[i].sees)
	}
	for name, i := range items {
		author := get[string](c.home, "select a.name from items i join agents a on a.id = i.author where i.id = ?", i.id)
		for reader, want := range i.readers {
			for _, w := range ways {
				if got := slices.Contains(w.sees(reader), i.id); got != want {
					t.Errorf("%s: %s sees it in %s = %t, want %t", name, reader, w.name, got, want)
				}
			}
			if w := wrote[author]; slices.Contains(w.sees(reader), i.id) != want {
				t.Errorf("%s: %s sees it in %s = %t, want %t", name, reader, w.name, !want, want)
			}
		}
	}
	everywhere := map[string]store.Which{"found at any path": {At: "/", Find: []string{"t"}}, "found with eve": {With: "eve", Find: []string{"t"}}, "found with everyone": {Everyone: true, Find: []string{"t"}}}
	for _, author := range []string{"ann", "eve", "far"} {
		everywhere["found by "+author] = store.Which{By: author, Find: []string{"t"}}
	}
	for name, which := range everywhere {
		for _, reader := range []string{"ann", "eve", "user", "joe", "follows", "far", "near"} {
			l, err := c.List(t.Context(), c.id[reader], which, store.Page{})
			ok(t, err)
			for _, i := range items {
				if want, asked := i.readers[reader]; asked && slices.Contains(ids(l.Items), i.id) && !want || l.Total != len(l.Items) {
					t.Errorf("%s: %s sees %d, or that there are %d", name, reader, i.id, l.Total)
				}
			}
		}
	}
	for reader, n := range count {
		if n != len(inbox[reader]) {
			t.Errorf("%s: %d unread are counted, and its inbox holds %d", reader, n, len(inbox[reader]))
		}
	}
	with := lists("what lies with eve", func(reader int64) (store.List, error) {
		return c.List(t.Context(), reader, store.Which{With: "eve"}, store.Page{})
	})
	for reader, want := range some {
		if got := slices.Contains(with.sees(reader), private); got != want {
			t.Errorf("%s sees %s = %t, want %t", reader, with.name, got, want)
		}
	}
	everyone := lists("what everyone was sent", func(reader int64) (store.List, error) {
		return c.List(t.Context(), reader, store.Which{Everyone: true}, store.Page{})
	})
	for name, i := range items {
		for reader := range i.readers {
			if got := slices.Contains(everyone.sees(reader), i.id); got != (i.id == here) {
				t.Errorf("%s: %s sees it among what was sent to everyone = %t", name, reader, got)
			}
		}
	}
	refused(t, c.Follow(t.Context(), c.id["joe"], store.Spot{Item: inside}), store.NoItem)
	ok(t, c.Follow(t.Context(), c.id["eve"], store.Spot{Item: inside}))
	ok(t, c.Follow(t.Context(), c.id["eve"], store.Spot{Item: here}))
	everybody, err := c.Who(t.Context(), rule.User, store.Filter{})
	ok(t, err)
	for _, a := range append(everybody, c.who("eve")) {
		if a.Name == "eve" && !slices.Equal(a.FollowsItem, []int64{here}) {
			t.Errorf("others see that eve follows %v, want only %d: the other is private", a.FollowsItem, here)
		}
	}
	if me, err := c.Caller(t.Context(), c.on("one", "eve")); err != nil || !slices.Equal(me.FollowsItem, []int64{inside, here}) {
		t.Errorf("eve itself sees that it follows %v, %v", me.FollowsItem, err)
	}
	_, err = c.Post(t.Context(), store.New{By: c.by("joe"), Where: store.Where{Inside: private}, Title: "t"})
	refused(t, err, store.NoItem)
	_, hidden := c.Show(t.Context(), rule.Who{Agent: c.id["joe"]}, private, store.Part{})
	_, none := c.Show(t.Context(), rule.Who{Agent: c.id["joe"]}, 1000+private, store.Part{})
	for _, err := range []error{hidden, none} { // the first must not say that there is one
		says(t, err, store.NoItem, store.Facts{})
	}
}

// One that cannot read an item is not woken by news of it.
// once is what each reader sees, looked up once.
func once(sees func(reader string) []int64) func(string) []int64 {
	seen := map[string][]int64{}
	return func(reader string) []int64 {
		if _, is := seen[reader]; !is {
			seen[reader] = sees(reader)
		}
		return seen[reader]
	}
}

func TestWhoCanRead_wake(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	private := c.post("ann", store.Where{To: []string{"eve"}}, "").Item.ID
	c.put("insert into news(agent, item, why, wakes, came_at) values(?, ?, 'planted', 1, 1)", c.id["joe"], private)
	if c.wake("joe") {
		t.Error("joe was woken by what it cannot read")
	}
	if !c.wake("eve") {
		t.Error("eve was not woken")
	}
}
