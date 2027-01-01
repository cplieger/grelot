//go:build linux

package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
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
	t.Parallel()
	c := newCast(t)
	at := func(path string) int64 { return c.post("ann", store.Where{Path: path}, "").Item.ID }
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
			l, err := c.List(t.Context(), c.id["joe"], store.Which{At: b.path}, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.Total != len(b.want) || l.Offset != 0 {
				t.Errorf("at %q lie %v, %d of %d before them, want %v", b.path, ids(l.Items), l.Offset, l.Total, b.want)
			}
		})
	}
	_, err := c.List(t.Context(), c.id["joe"], store.Which{At: "x"}, store.Page{})
	refused(t, err, store.Invalid)
}

func TestAt_pages(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	var all, got []int64
	for range 7 {
		all = append(all, c.post("ann", atX, strings.Repeat("é", 5000)).Item.ID)
	}
	slices.Reverse(all)
	page := store.Page{Limit: 3}
	for n := 1; ; n++ {
		l, err := c.List(t.Context(), c.id["joe"], store.Which{At: "/workspace/x"}, page)
		ok(t, err)
		if l.Total != 7 || l.Offset != len(got) {
			t.Errorf("page %d comes after %d of %d", n, l.Offset, l.Total)
		}
		if got = append(got, ids(l.Items)...); l.Offset+len(l.Items) == l.Total {
			break
		}
		if len(l.Items) != 3 || n > 3 {
			t.Fatalf("page %d holds %v, and more follows", n, ids(l.Items))
		}
		if i := l.Items[0]; i.Text != strings.Repeat("é", 200) || i.Size != 10000 {
			t.Errorf("a line has %d bytes of the text and says that it has %d, want 200 characters of 10,000 bytes", len(i.Text), i.Size)
		}
		page.From = l.Items[2].ID
	}
	if !slices.Equal(got, all) {
		t.Errorf("the pages hold %v, want %v", got, all)
	}
	if l, err := c.List(t.Context(), c.id["joe"], store.Which{At: "/workspace/x"}, store.Page{Limit: 7}); err != nil || len(l.Items) != 7 || l.Total != 7 {
		t.Errorf("a page that holds all of it: %d items of %d, %v", len(l.Items), l.Total, err)
	}
	for name, b := range map[string]struct {
		page   store.Page
		want   []int64
		offset int
	}{
		"the page before":                        {store.Page{From: all[5], Back: true, Limit: 3}, all[2:5], 2},
		"the first page, when fewer come before": {store.Page{From: all[2], Back: true, Limit: 3}, all[:3], 0},
		"nothing comes before":                   {store.Page{From: all[0], Back: true, Limit: 3}, all[:3], 0},
		"behind the last":                        {store.Page{From: all[6], Limit: 3}, nil, 7},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := c.List(t.Context(), c.id["joe"], store.Which{At: "/workspace/x"}, b.page)
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.Offset != b.offset || l.Total != 7 {
				t.Errorf("the page holds %v after %d of %d, want %v after %d of 7", ids(l.Items), l.Offset, l.Total, b.want, b.offset)
			}
		})
	}
}

// "A search is a plain comparison over title and text inside the place asked for."
func TestList_find(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	put := func(by string, where store.Where, title, text string) int64 {
		t.Helper()
		p, err := c.Post(t.Context(), store.New{By: c.by(by), Where: where, Title: title, Text: text})
		ok(t, err)
		return p.Item.ID
	}
	root := put("ann", atX, "The nightly backup", "")
	put("ann", atX, "another", "nothing")
	inside := c.reply("eve", put("ann", atX, "a question", ""), "it lies in backup-2").Item.ID
	elsewhere := put("ann", store.Where{Path: "/workspace/xyz"}, "backup", "")
	private := put("ann", toEve, "for you", "the BACKUP is gone")
	percent := put("eve", atX, `100% of a_b\c`, "")
	for name, b := range map[string]struct {
		reader string
		which  store.Which
		want   []int64
	}{
		"in titles and texts, also of what lies inside": {"joe", store.Which{At: "/workspace/x", Find: []string{"backup"}}, []int64{inside, root}},
		"everywhere":                            {"joe", store.Which{At: "/", Find: []string{"backup"}}, []int64{elsewhere, inside, root}},
		"in what one wrote":                     {"joe", store.Which{By: "ann", Find: []string{"backup"}}, []int64{elsewhere, root}},
		"in what one wrote, by a reader of all": {"eve", store.Which{By: "ann", Find: []string{"backup"}}, []int64{private, elsewhere, root}},
		"in what was sent to one":               {"eve", store.Which{With: "eve", Find: []string{"backup"}}, []int64{private}},
		"not by one who cannot read it":         {"joe", store.Which{With: "eve", Find: []string{"backup"}}, nil},
		"a sign that means more in a pattern":   {"joe", store.Which{At: "/", Find: []string{"0% o"}}, []int64{percent}},
		"two such signs":                        {"joe", store.Which{At: "/", Find: []string{`_b\c`}}, []int64{percent}},
		"such a sign, and nothing else":         {"joe", store.Which{At: "/workspace/x", Find: []string{"_"}}, []int64{percent}},
		"what is nowhere":                       {"joe", store.Which{At: "/", Find: []string{"restore"}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := c.List(t.Context(), c.id[b.reader], b.which, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.Total != len(b.want) {
				t.Errorf("found %v of %d, want %v", ids(l.Items), l.Total, b.want)
			}
		})
	}
}

// "since when": what was said since then, and the roots in which something was.
// "A search ends after 5 seconds with a code that says so." Nothing else does.
func TestList_tooSlow(t *testing.T) {
	c := newCast(t)
	c.put(`insert into items(id, root, author, path, title, text, said_at, created_at)
		with recursive n(i) as (select 1 union all select i + 1 from n where i < 5000)
		select i, i, ?, '/workspace/x', 't', hex(randomblob(500)), 1, 1 from n`, c.id["ann"])
	store.SearchLasts(t, time.Nanosecond) // over before a fast machine has read the rows
	at := store.Which{At: "/workspace", Find: []string{"word"}}
	_, err := c.List(t.Context(), c.id["eve"], at, store.Page{})
	says(t, err, store.SearchTooSlow, store.Facts{})
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.List(gone, c.id["eve"], at, store.Page{}); !errors.Is(err, context.Canceled) {
		t.Errorf("whoever asked has gone: %v", err)
	}
	at.Find = nil
	if l, err := c.List(t.Context(), c.id["eve"], at, store.Page{}); err != nil || l.Total != 5000 {
		t.Errorf("a list: %d, %v", l.Total, err)
	}
	store.SearchLasts(t, 5*time.Second)
	at.Find = []string{"word"}
	if l, err := c.List(t.Context(), c.id["eve"], at, store.Page{}); err != nil || l.Total != 0 {
		t.Errorf("in time: %d, %v", l.Total, err)
	}
}

func TestList_since(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	silent, spoken := c.post("ann", atX, "").Item.ID, c.post("ann", atX, "").Item.ID
	letter := c.post("ann", toEve, "").Item.ID
	since := c.forward(time.Hour)
	answer := c.reply("eve", spoken, "yes").Item.ID
	late := c.reply("ann", letter, "one thing more").Item.ID
	for name, b := range map[string]struct {
		which store.Which
		want  []int64
	}{
		"at a path":             {store.Which{At: "/workspace/x"}, []int64{spoken}},
		"sent to one":           {store.Which{With: "eve"}, []int64{letter}},
		"written by one":        {store.Which{By: "eve"}, []int64{answer}},
		"written, and answered": {store.Which{By: "ann"}, []int64{late, letter, spoken}},
		"found":                 {store.Which{At: "/", Find: []string{"e"}}, []int64{answer, spoken}},
	} {
		t.Run(name, func(t *testing.T) {
			b.which.Since = since
			l, err := c.List(t.Context(), c.id["eve"], b.which, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || slices.Contains(ids(l.Items), silent) {
				t.Errorf("since then %v, want %v", ids(l.Items), b.want)
			}
		})
	}
}

// "`show` takes `--until=<time>`, `--by='@name'` within a place": what was written before a time, and by one alone.
func TestList_within(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	one := c.post("ann", atX, "").Item.ID
	answer := c.reply("eve", one, "yes").Item.ID
	letter := c.post("ann", toEve, "").Item.ID
	all := c.post("ann", store.Where{Everyone: true}, "").Item.ID
	until := c.now()
	c.forward(time.Hour)
	late := c.post("eve", store.Where{Path: "/workspace/x/cmd"}, "").Item.ID
	c.reply("ann", one, "and more")
	c.post("eve", store.Where{Everyone: true}, "")
	c.post("ann", toEve, "")
	for name, b := range map[string]struct {
		which store.Which
		until time.Time
		want  []int64
	}{
		"at a path until then":          {store.Which{At: "/workspace/x"}, until, []int64{one}},
		"sent to one until then":        {store.Which{With: "eve"}, until, []int64{letter}},
		"to everyone until then":        {store.Which{Everyone: true}, until, []int64{all}},
		"written until then":            {store.Which{By: "ann"}, until, []int64{all, letter, one}},
		"one's own until then":          {store.Which{Mine: true}, until, []int64{answer}},
		"found until then":              {store.Which{At: "/", Find: []string{"e"}}, until, []int64{answer, one}},
		"by one at a path":              {store.Which{At: "/workspace/x", By: "eve"}, time.Time{}, []int64{late, answer}},
		"by one at a path until then":   {store.Which{At: "/workspace/x", By: "eve"}, until, []int64{answer}},
		"by one to everyone":            {store.Which{Everyone: true, By: "ann"}, time.Time{}, []int64{all}},
		"by one who sent it to another": {store.Which{With: "eve", By: "joe"}, time.Time{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			b.which.Until = b.until
			l, err := c.List(t.Context(), c.id["eve"], b.which, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.Total != len(b.want) {
				t.Errorf("%v, %d in all, want %v", ids(l.Items), l.Total, b.want)
			}
		})
	}
}

// "What an agent wrote and has": the unfinished work comes before the documents, also what lies in others, and nothing that is finished.
func TestList_has(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	doc := func(where store.Where) int64 {
		p, err := c.Post(t.Context(), store.New{By: c.by("eve"), Where: where, Title: "a plan", Text: "text", Document: true})
		ok(t, err)
		return p.Item.ID
	}
	plan, part, over, given := doc(atX), c.task("ann", store.Where{Inside: w}), c.task("ann", store.Where{Inside: w}), c.task("joe", store.Where{To: []string{"eve"}})
	c.take("eve", over)
	c.done("eve", over)
	c.take("eve", part)
	c.take("eve", given)
	c.post("eve", atX, "only said")
	for name, b := range map[string]struct {
		reader string
		which  store.Which
		want   []int64
	}{
		"all that it has":           {"eve", store.Which{Has: "eve"}, []int64{given, part, plan}},
		"as far as one can read it": {"ann", store.Which{Has: "eve"}, []int64{part, plan}},
		"found":                     {"ann", store.Which{Has: "eve", Find: []string{"plan"}}, []int64{plan}},
		"that somebody else wrote":  {"ann", store.Which{Has: "eve", By: "ann"}, []int64{part}},
		"begun":                     {"ann", store.Which{Has: "eve", State: []rule.State{rule.StateTaken}}, []int64{part}},
		"of one that has nothing":   {"ann", store.Which{Has: "joe"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			l, err := c.List(t.Context(), c.id[b.reader], b.which, store.Page{})
			ok(t, err)
			if !slices.Equal(ids(l.Items), b.want) || l.Total != len(b.want) {
				t.Errorf("%v, %d in all, want %v", ids(l.Items), l.Total, b.want)
			}
		})
	}
}

// What is finished can be left out of what lies in an item, with all that lies in it, and is given by itself.
func TestShow_only(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	part, open := c.task("ann", store.Where{Inside: w}), c.task("ann", store.Where{Inside: w})
	over := c.task("ann", store.Where{Inside: part})
	said := c.reply("eve", over, "how is it?").Item.ID
	left, word := c.task("ann", store.Where{Inside: part}), c.reply("eve", w, "good luck").Item.ID
	c.done("ann", over)
	look := func(id int64, p store.Part, finished int, want ...int64) {
		t.Helper()
		s, err := c.Show(t.Context(), c.by("eve"), id, p)
		ok(t, err)
		if !slices.Equal(ids(s.Inside), want) || s.Finished != finished {
			t.Errorf("in %d with %+v lie %v and %d that are finished, want %v and %d", id, p, ids(s.Inside), s.Finished, want, finished)
		}
	}
	look(w, store.Part{}, 0, part, open, over, said, left, word)
	look(w, store.Part{Only: store.InsideUnfinished}, 1, part, open, left, word)
	look(w, store.Part{Only: store.InsideUnfinished, After: part, Limit: 1}, 1, open)
	look(w, store.Part{Only: store.InsideFinished}, 0, over, said)
	look(part, store.Part{Only: store.InsideUnfinished}, 1, left)
	look(part, store.Part{Only: store.InsideFinished, After: over}, 0, said)
	c.done("ann", left)
	look(part, store.Part{Only: store.InsideUnfinished}, 0, over, said, left) // it is finished with the last in it
	look(part, store.Part{Only: store.InsideFinished}, 0, over, said, left)
	talk := c.post("eve", store.Where{Inside: said}, "well").Item.ID
	look(said, store.Part{Only: store.InsideUnfinished}, 0, talk) // that it lies in finished work itself hides nothing in it
	last := c.reply("eve", part, "the end").Item.ID
	look(part, store.Part{Only: store.InsideFinished}, 0, over, said, left, talk)
	look(part, store.Part{Only: store.InsideUnfinished}, 0, over, said, left, talk, last)

	p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "a plan", Text: "text", Document: true})
	ok(t, err)
	done := c.task("ann", store.Where{Inside: p.Item.ID})
	c.done("ann", done)
	look(p.Item.ID, store.Part{Only: store.InsideUnfinished}, 1)
	c.drop("ann", p.Item.ID)
	look(p.Item.ID, store.Part{Only: store.InsideUnfinished}, 0, done) // a dropped document is over too
}

func TestShow_whoIsGone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", store.Where{Everyone: true}, "").Item.ID
	c.end()
	_, err := c.Register(t.Context(), c.on("one", "eve"), store.Details{Name: "eve"})
	ok(t, err)
	gone := func() (all []string) {
		for _, r := range c.show("eve", id).Readers {
			if r.Gone {
				all = append(all, r.Name)
			}
		}
		return all
	}
	if got := gone(); len(got) != 0 {
		t.Errorf("%q are gone while they can come back", got)
	}
	c.forward(3 * day)
	if got := gone(); len(got) != 7 || slices.Contains(got, "eve") {
		t.Errorf("gone are %q, want all but eve", got)
	}
}

func TestList_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	for name, b := range map[string]struct {
		which store.Which
		code  errcode.Code
		facts store.Facts
	}{
		"nothing asked for": {store.Which{Find: []string{"x"}}, store.Invalid, store.Facts{Field: "at", Problem: errcode.FieldRequired}},
		"two at once":       {store.Which{At: "/", With: "ann"}, store.Invalid, store.Facts{Field: "with", Problem: errcode.FieldDuplicate}},
		"one's own by one":  {store.Which{Mine: true, By: "ann"}, store.Invalid, store.Facts{Field: "mine", Problem: errcode.FieldDuplicate}},
		"there by nobody":   {store.Which{At: "/", By: "nobody"}, store.NoAgent, store.Facts{Field: "by"}},
		"no path":           {store.Which{At: "x"}, store.Invalid, store.Facts{Field: "at", Problem: errcode.FieldMalformed}},
		"sent to nobody":    {store.Which{With: "nobody"}, store.NoAgent, store.Facts{Field: "with"}},
		"written by nobody": {store.Which{By: "nobody"}, store.NoAgent, store.Facts{Field: "by"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.List(t.Context(), c.id["ann"], b.which, store.Page{})
			says(t, err, b.code, b.facts)
		})
	}
}

// "`show` prints ... what lies in it as one line each with the last word said to it"
func TestItem_lastWord(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	if i := c.show("joe", root).Item; i.Count != 0 || i.Last != (store.Word{}) || !i.Said.Equal(c.now()) {
		t.Errorf("nothing lies in it: %+v", i)
	}
	part := c.post("joe", store.Where{Inside: root}, "").Item.ID
	asked := c.forward(time.Minute)
	_, err := c.Reply(t.Context(), store.Reply{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, To: part, Text: "first line\nsecond line"})
	ok(t, err)
	word := store.Word{Created: asked, Author: "ann/scout", Line: "first line"}
	c.forward(time.Minute)
	later := c.reply("eve", root, "wrong").Item.ID
	c.drop("eve", later) // taken back: it lies there, and says nothing
	s := c.show("joe", root)
	if i := s.Item; i.Count != 3 || i.Last != word || !i.Said.Equal(c.now()) {
		t.Errorf("in the root lie %d, the last word is %+v, said %v, want 3 and %+v", i.Count, i.Last, i.Said, word)
	}
	if i := s.Inside[0]; i.ID != part || i.Count != 1 || i.Last != word {
		t.Errorf("in the part lie %d, the last word is %+v, want 1 and %+v", i.Count, i.Last, word)
	}
	titled := c.post("eve", store.Where{Inside: part}, "a text").Item.ID
	if i := c.show("joe", part).Item; i.Last.Line != "a title" || i.Count != 2 {
		t.Errorf("after %d the last word is %+v, want its title", titled, i.Last)
	}
}

// "what an agent wrote and has"
func TestWithAndBy(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	open := c.post("ann", atX, "").Item.ID
	toEve := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "").Item.ID
	c.post("ann", store.Where{To: []string{"joe"}}, "")
	answer := c.reply("eve", open, "yes").Item.ID
	own := c.post("eve", store.Where{Everyone: true}, "").Item.ID
	with, err := c.List(t.Context(), c.id["eve"], store.Which{With: "eve"}, store.Page{})
	ok(t, err)
	if !slices.Equal(ids(with.Items), []int64{toEve}) {
		t.Errorf("with eve lie %v, want %d", ids(with.Items), toEve)
	}
	by, err := c.List(t.Context(), c.id["joe"], store.Which{By: "eve"}, store.Page{})
	ok(t, err)
	if !slices.Equal(ids(by.Items), []int64{own, answer}) {
		t.Errorf("eve wrote %v, want %d and the answer %d", ids(by.Items), own, answer)
	}
	if i := by.Items[1]; i.RootTitle != "a title" || i.At.Path != "/workspace/x" || i.Text != "yes" {
		t.Errorf("the answer in the list: %+v", i)
	}
	for _, list := range []func() (store.List, error){
		func() (store.List, error) {
			return c.List(t.Context(), c.id["eve"], store.Which{With: "nobody"}, store.Page{})
		},
		func() (store.List, error) {
			return c.List(t.Context(), c.id["eve"], store.Which{By: "nobody"}, store.Page{})
		},
	} {
		_, err := list()
		refused(t, err, store.NoAgent)
	}
}

func TestShow(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "@eve "+strings.Repeat("long ", 2000)).Item.ID
	one := c.reply("eve", root, "yes").Item.ID
	part := c.post("joe", store.Where{Inside: root}, "").Item.ID
	in := c.reply("ann", part, "deeper").Item.ID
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
	t.Parallel()
	c := newCast(t)
	message := c.post("ann", atX, "").Item.ID
	start := c.now()
	work := c.post("ann", atX, "").Item.ID
	c.put("update items set state = 'done', finished_at = ?2, rests_at = ?2 where id = ?1", work, start.UnixMilli())
	part := c.reply("eve", work, "good").Item.ID // works out the end anew
	ends := func(id int64) time.Time { return when(c.home, "select ends_at from items where id = ?", id) }
	if got := ends(work); !got.Equal(start.Add(14 * day)) {
		t.Fatalf("the work ends %v, want two weeks after it was finished", got)
	}
	c.forward(2 * day)
	for _, list := range []func() (store.List, error){
		func() (store.List, error) {
			return c.List(t.Context(), c.id["joe"], store.Which{At: "/workspace/x"}, store.Page{})
		},
		func() (store.List, error) {
			return c.List(t.Context(), c.id["joe"], store.Which{By: "ann"}, store.Page{})
		},
	} {
		l, err := list()
		if err != nil || len(l.Items) < 2 || !l.Items[0].Ends.Equal(start.Add(14*day)) {
			t.Errorf("a list says %+v, %v", l, err)
		}
	}
	if got := ends(work); !got.Equal(start.Add(14 * day)) {
		t.Errorf("a list moved the end to %v", got)
	}
	if s, err := c.Look(t.Context(), c.by("joe"), part, store.Part{}); err != nil || s.Item.ID != part || !ends(work).Equal(start.Add(14*day)) {
		t.Errorf("a page that read itself again saw %d, %v, and moved the end to %v", s.Item.ID, err, ends(work))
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
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	part := c.post("ann", store.Where{Inside: root}, "").Item.ID
	want := map[int64][]int64{root: {part}}
	for range 6 {
		id := c.reply("eve", part, "yes").Item.ID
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
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "").Item.ID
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
