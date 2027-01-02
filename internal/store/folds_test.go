//go:build linux

package store_test

import (
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/textfold"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// A search has each word anywhere, without case and accents, by whatever save the words came.
func TestList_folded(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	find := func(pieces ...string) []int64 {
		t.Helper()
		for i := range pieces {
			pieces[i] = textfold.Fold(pieces[i])
		}
		l, err := c.List(t.Context(), c.id["ann"], store.Which{At: "/", Find: pieces}, store.Page{})
		ok(t, err)
		var ids []int64
		for i := range l.Items {
			ids = append(ids, l.Items[i].ID)
		}
		return ids
	}
	posted := c.post("ann", atX, "Le cœur de l'été").Item.ID
	answer := c.reply("eve", posted, "Pokémon").Item.ID
	d := c.document("ann", atX, "Straße").ID
	tree, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "a tree", Inside: []store.Piece{{Word: "a", Title: "Ägypten", Text: "plain"}}})
	ok(t, err)
	for _, b := range []struct {
		pieces []string
		want   int64
	}{{[]string{"COEUR"}, posted}, {[]string{"ete", "coeur"}, posted}, {[]string{"lete"}, posted}, {[]string{"a title", "coeur"}, posted}, {[]string{"pokemon"}, answer}, {[]string{"strasse"}, d}, {[]string{"agypten"}, tree.Item.ID + 1}} {
		if got := find(b.pieces...); !slices.Equal(got, []int64{b.want}) {
			t.Errorf("%q finds %v, want %d", b.pieces, got, b.want)
		}
	}
	if got := find("coeur", "pokemon"); len(got) != 0 {
		t.Errorf("two words of two items find %v", got)
	}
	c.save("ann", d, "Plätze")
	if got := find("strasse"); len(got) != 0 {
		t.Errorf("the words of before find %v", got)
	}
	if got := find("platze"); !slices.Equal(got, []int64{d}) {
		t.Errorf("the new words find %v", got)
	}
	c.save("ann", d, "plain")
	c.drop("ann", posted)
	if a, b := find("platze"), find("coeur"); len(a)+len(b) != 0 {
		t.Errorf("words that are gone find %v and %v", a, b)
	}
}

// By the last word, both ways and page after page, and how the work stands beside it.
func TestList_ordersAndCounts(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	var want []int64
	for range 7 {
		want = append(want, c.post("ann", atX, "").Item.ID)
		c.forward(time.Second)
	}
	for _, i := range []int{3, 0} {
		c.reply("eve", want[i], "a word")
		want = append(slices.Delete(slices.Clone(want), i, i+1), want[i])
		c.forward(time.Second)
	}
	walk := func(which store.Which) (ids []int64) {
		t.Helper()
		for from := int64(0); ; {
			l, err := c.List(t.Context(), c.id["ann"], which, store.Page{Limit: 3, From: from})
			ok(t, err)
			for i := range l.Items {
				ids = append(ids, l.Items[i].ID)
				from = l.Items[i].Key()
			}
			if l.Offset+len(l.Items) == l.Total {
				return ids
			}
		}
	}
	if got := walk(store.Which{At: "/workspace/x", Said: true, Up: true}); !slices.Equal(got, want) {
		t.Errorf("the last word last: %v, want %v", got, want)
	}
	slices.Reverse(want)
	if got := walk(store.Which{At: "/workspace/x", Said: true}); !slices.Equal(got, want) {
		t.Errorf("the last word first: %v, want %v", got, want)
	}
	slices.Sort(want)
	if got := walk(store.Which{At: "/workspace/x", Up: true}); !slices.Equal(got, want) {
		t.Errorf("the oldest first: %v, want %v", got, want)
	}

	free, taken, over := c.task("ann", atX), c.task("ann", atX), c.task("ann", atX)
	c.take("eve", taken)
	c.done("ann", over)
	c.task("ann", in(free))
	for name, which := range map[string]store.Which{"all": {At: "/workspace/x"}, "whatever it asks for": {At: "/workspace/x", State: []rule.State{rule.StateDone}}} {
		l, err := c.List(t.Context(), c.id["ann"], which, store.Page{Count: true})
		ok(t, err)
		for state, n := range l.Stand {
			which.State = []rule.State{state}
			if of, err := c.List(t.Context(), c.id["ann"], which, store.Page{}); err != nil || int64(of.Total) != n {
				t.Errorf("%s: it counts %d that are %s, and lists %d, %v", name, n, state, of.Total, err)
			}
		}
		if keys := slices.Sorted(maps.Keys(l.Stand)); len(keys) < 3 || l.Stand[rule.StateDone] != 1 {
			t.Errorf("%s: it counts %v", name, l.Stand)
		}
	}
}

// How long a search takes in 100,000 items with 1 KB each. GRELOT_LARGE=1 runs it.
func TestList_large(t *testing.T) {
	if os.Getenv("GRELOT_LARGE") == "" {
		t.Skip("it takes a minute: GRELOT_LARGE=1")
	}
	c := newCast(t)
	c.put(`with recursive n(i) as (select 1000 union all select i + 1 from n where i < 100999) insert into items(id, root, parent, depth, author, path, title, text, text_fold, said_at, created_at)
		select i, i, null, 0, ?1, '/workspace/x' || (i % 50), 'title ' || i, t, iif(i % 3 = 0, t, null), ?2 + i, ?2 + i from (select i, 'number ' || i || replace(hex(zeroblob(165)), '00', 'a word') as t from n)`, c.id["ann"], c.now().UnixMilli())
	for name, b := range map[string]struct {
		which store.Which
		first int64
		total int
	}{
		"a list":     {store.Which{At: "/"}, 100_999, 100_000},
		"last word":  {store.Which{At: "/", Said: true}, 100_999, 100_000},
		"one word":   {store.Which{At: "/", Find: []string{"50999"}}, 50_999, 1},
		"two words":  {store.Which{At: "/", Find: []string{"number", "50999"}}, 50_999, 1},
		"five words": {store.Which{At: "/", Find: []string{"word", "number", "title", "a", "50999"}}, 50_999, 1},
		"below one":  {store.Which{At: "/workspace/x7", Find: []string{"word"}}, 100_957, 2000},
		"nothing":    {store.Which{At: "/", Find: []string{"zebra"}}, 0, 0},
	} {
		began := time.Now()
		l, err := c.List(t.Context(), c.id["eve"], b.which, store.Page{})
		ok(t, err)
		t.Logf("%-10s %4d ms", name, time.Since(began).Milliseconds())
		if l.Total != b.total || b.total > 0 && l.Items[0].ID != b.first {
			t.Errorf("%s: %d in all, and the first is %+v, want %d and %d", name, l.Total, l.Items[:min(1, len(l.Items))], b.total, b.first)
		}
	}
	c.put("update items set state = 'done', was = 'open', finished_at = 1, rests_at = 1 where id >= 91000")
	began := time.Now()
	n, err := c.Count(t.Context())
	ok(t, err)
	t.Logf("%-10s %4d ms", "a count", time.Since(began).Milliseconds())
	for _, i := range n.Items {
		if want := map[string]int{"workdone": 10_000, "messageopen": 90_000}[i.Kind+i.State]; i.N != want {
			t.Errorf("%d of %s, %s, want %d", i.N, i.Kind, i.State, want)
		}
	}
}
