//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func ids(items []store.Item) []int64 {
	out := make([]int64, len(items))
	for i := range items {
		out[i] = items[i].ID
	}
	return out
}

func (c *cast) show(by string, id int64) store.Shown {
	c.t.Helper()
	s, err := c.Show(c.t.Context(), c.by(by), id, store.Part{})
	if err != nil {
		c.t.Fatalf("%s opens %d: %v", by, id, err)
	}
	return s
}

func TestAt(t *testing.T) {
	c := newCast(t)
	at := func(path string) int64 { return c.post("ann", store.Where{Path: path}, "").Item }
	x := at("/workspace/x")
	below := at("/workspace/x/cmd")
	at("/workspace/xyz")
	at("/workspace/x-old")
	at("/workspace/x0")
	at("/workspace")
	c.reply("eve", x, "an answer lies in it, not at the path")
	newest := at("/workspace/x")
	root := at("/")
	for name, b := range map[string]struct {
		path string
		want []int64
	}{
		"a path and all below it, the newest first": {"/workspace/x", []int64{newest, below, x}},
		"a path with nothing":                       {"/workspace/y", nil},
		"all paths":                                 {"/", []int64{root, newest, x + 5, x + 4, x + 3, x + 2, below, x}},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := c.At(t.Context(), c.id["joe"], b.path, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.More {
				t.Errorf("At(%q) = %v, more: %t, want %v", b.path, ids(l.Items), l.More, b.want)
			}
		})
	}
	_, err := c.At(t.Context(), c.id["joe"], "x", store.Page{})
	refused(t, err, store.Invalid)
}

func TestAt_pages(t *testing.T) {
	c := newCast(t)
	var all, got []int64
	for range 7 {
		all = append(all, c.post("ann", atX, strings.Repeat("é", 5000)).Item)
	}
	slices.Reverse(all)
	page := store.Page{Limit: 3}
	for n := 1; ; n++ {
		l, err := c.At(t.Context(), c.id["joe"], "/workspace/x", page)
		ok(t, err)
		if got = append(got, ids(l.Items)...); !l.More {
			break
		}
		if len(l.Items) != 3 || n > 3 {
			t.Fatalf("page %d holds %v, and more follows", n, ids(l.Items))
		}
		if i := l.Items[0]; i.Text != strings.Repeat("é", 200) || i.Size != 10000 {
			t.Errorf("a line has %d bytes of the text and says that it has %d, want 200 characters of 10,000 bytes", len(i.Text), i.Size)
		}
		page.Before = l.Items[2].ID
	}
	if !slices.Equal(got, all) {
		t.Errorf("the pages hold %v, want %v", got, all)
	}
	if l, err := c.At(t.Context(), c.id["joe"], "/workspace/x", store.Page{Limit: 7}); err != nil || len(l.Items) != 7 || l.More {
		t.Errorf("a page that holds all of it: %d items, more: %t, %v", len(l.Items), l.More, err)
	}
}

// "what an agent wrote and has"
func TestWithAndBy(t *testing.T) {
	c := newCast(t)
	open := c.post("ann", atX, "").Item
	toEve := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "").Item
	c.post("ann", store.Where{To: []string{"joe"}}, "")
	answer := c.reply("eve", open, "yes").Item
	own := c.post("eve", store.Where{Everyone: true}, "").Item
	with, err := c.With(t.Context(), c.id["eve"], "eve", store.Page{})
	ok(t, err)
	if !slices.Equal(ids(with.Items), []int64{toEve}) {
		t.Errorf("with eve lie %v, want %d", ids(with.Items), toEve)
	}
	by, err := c.By(t.Context(), c.id["joe"], "eve", store.Page{})
	ok(t, err)
	if !slices.Equal(ids(by.Items), []int64{own, answer}) {
		t.Errorf("eve wrote %v, want %d and the answer %d", ids(by.Items), own, answer)
	}
	if i := by.Items[1]; i.RootTitle != "a title" || i.At.Path != "/workspace/x" || i.Text != "yes" {
		t.Errorf("the answer in the list: %+v", i)
	}
	for _, list := range []func() (store.List, error){
		func() (store.List, error) { return c.With(t.Context(), c.id["eve"], "nobody", store.Page{}) },
		func() (store.List, error) { return c.By(t.Context(), c.id["eve"], "nobody", store.Page{}) },
	} {
		_, err := list()
		refused(t, err, store.NoAgent)
	}
}

func TestShow(t *testing.T) {
	c := newCast(t)
	root := c.post("ann", atX, "@eve "+strings.Repeat("long ", 2000)).Item
	one := c.reply("eve", root, "yes").Item
	part := c.post("joe", store.Where{Inside: root}, "").Item
	in := c.reply("ann", part, "deeper").Item
	c.post("ann", atX, "another")
	read := c.forward(time.Minute)
	c.inbox("eve", plenty)

	s := c.show("joe", root)
	if s.Item.ID != root || len(s.Item.Text) != 5+5*2000 || !slices.Equal(ids(s.Inside), []int64{one, part, in}) || s.More {
		t.Errorf("%d with %d bytes holds %v", s.Item.ID, len(s.Item.Text), ids(s.Inside))
	}
	got := map[string]store.Reader{}
	for _, r := range s.Readers {
		got[r.Name] = r
	}
	if e := got["eve"]; len(got) != 5 || !e.Read.Equal(read) || !e.Wakes || e.Why != rule.Named {
		t.Errorf("who had it: %+v, want five, and eve read it", s.Readers)
	}
	if w := got["works"]; !w.Read.IsZero() || w.Wakes {
		t.Errorf("works has it quietly and unread: %+v", w)
	}
	if s := c.show("joe", part); s.Item.ID != part || !slices.Equal(ids(s.Inside), []int64{in}) || s.Item.Root != root {
		t.Errorf("a part holds %v, want %d", ids(s.Inside), in)
	}
	_, err := c.Show(t.Context(), c.by("joe"), 99, store.Part{})
	refused(t, err, store.NoItem)
	_, err = c.Show(t.Context(), rule.Who{Agent: 99}, root, store.Part{})
	refused(t, err, store.NotRegistered)
}

// "Opening is `show <number>` ..., never a list, a search": it moves the end of
// finished work, and not that of a message.
func TestShow_opens(t *testing.T) {
	c := newCast(t)
	message := c.post("ann", atX, "").Item
	start := c.now()
	work := c.post("ann", atX, "").Item
	c.put("update items set state = 'done', finished_at = ?2 where id = ?1", work, start.UnixMilli())
	part := c.reply("eve", work, "good").Item // works out the end anew
	ends := func(id int64) time.Time { return when(c.home, "select ends_at from items where id = ?", id) }
	if got := ends(work); !got.Equal(start.Add(14 * day)) {
		t.Fatalf("the work ends %v, want two weeks after it was finished", got)
	}
	c.forward(2 * day)
	for _, list := range []func() (store.List, error){
		func() (store.List, error) { return c.At(t.Context(), c.id["joe"], "/workspace/x", store.Page{}) },
		func() (store.List, error) { return c.By(t.Context(), c.id["joe"], "ann", store.Page{}) },
	} {
		l, err := list()
		if err != nil || len(l.Items) < 2 || !l.Items[0].Ends.Equal(start.Add(14*day)) {
			t.Errorf("a list says %+v, %v", l, err)
		}
	}
	if got := ends(work); !got.Equal(start.Add(14 * day)) {
		t.Errorf("a list moved the end to %v", got)
	}
	if s := c.show("joe", part); !s.Item.Ends.Equal(c.now().Add(14 * day)) {
		t.Errorf("after something in it was opened it ends %v, want two weeks from now", s.Item.Ends)
	}
	if s := c.show("joe", message); !s.Item.Ends.Equal(start.Add(3 * day)) {
		t.Errorf("an opened message ends %v, want three days after the last word", s.Item.Ends)
	}
}

// What lies in an item comes in pages, so that none of it is out of reach.
func TestShow_pages(t *testing.T) {
	c := newCast(t)
	root := c.post("ann", atX, "").Item
	part := c.post("ann", store.Where{Inside: root}, "").Item
	want := map[int64][]int64{root: {part}}
	for range 6 {
		id := c.reply("eve", part, "yes").Item
		want[root], want[part] = append(want[root], id), append(want[part], id)
	}
	c.post("ann", atX, "another")
	for id, all := range want {
		var got []int64
		for after, more := int64(0), true; more; {
			s, err := c.Show(t.Context(), c.by("joe"), id, store.Part{After: after, Limit: 3})
			ok(t, err)
			if s.Item.ID != id || len(s.Inside) > 3 || len(s.Inside) == 0 {
				t.Fatalf("a page of %d holds %v in %d", id, ids(s.Inside), s.Item.ID)
			}
			got, after, more = append(got, ids(s.Inside)...), s.Inside[len(s.Inside)-1].ID, s.More
		}
		if !slices.Equal(got, all) {
			t.Errorf("the pages of %d hold %v, want %v", id, got, all)
		}
	}
}

func TestFollow_item(t *testing.T) {
	c := newCast(t)
	id := c.post("ann", atX, "").Item
	ok(t, c.Follow(t.Context(), c.id["joe"], store.Spot{Item: id}))
	ok(t, c.Follow(t.Context(), c.id["joe"], store.Spot{Item: id}))
	if a := c.who("joe"); !slices.Equal(a.FollowsItem, []int64{id}) {
		t.Errorf("joe follows %v, want %d", a.FollowsItem, id)
	}
	ok(t, c.Unfollow(t.Context(), c.id["joe"], store.Spot{Item: id}))
	if p := c.reply("eve", id, "yes"); len(p.Woken) != 1 {
		t.Errorf("woken: %+v, want only ann: joe follows it no longer", p.Woken)
	}
}
