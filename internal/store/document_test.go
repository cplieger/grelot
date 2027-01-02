//go:build linux

package store_test

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// document puts a new document somewhere.
func (c *cast) document(by string, where store.Where, text string) store.Item {
	c.t.Helper()
	p, err := c.Post(c.t.Context(), store.New{By: c.by(by), Where: where, Title: "a plan", Text: text, Document: true})
	if err != nil {
		c.t.Fatalf("%s posts a document: %v", by, err)
	}
	return p.Item
}

// ends is when a root ends, zero while nothing says so.
func (c *cast) ends(id int64) time.Time {
	c.t.Helper()
	return when(c.home, "select ends_at from items where id = ?", id)
}

// "Its owner is its author, for a helper its parent." "A document at a path stays until it is
// dropped."
func TestDocument(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "the text")
	if !d.Document || d.Owner != "ann" || !c.ends(d.ID).IsZero() {
		t.Errorf("posted: %+v, ends %v: want a document of ann that does not end", d, c.ends(d.ID))
	}
	p, err := c.Post(t.Context(), store.New{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Where: store.Where{Inside: d.ID}, Title: "a part", Text: "x", Document: true})
	ok(t, err)
	if p.Item.Owner != "ann" || p.Item.Author != "ann/scout" || !p.Item.Document {
		t.Errorf("the document of a helper is %+v, want its agent as the owner", p.Item)
	}
	c.forward(200 * day)
	c.put("update agents set ends_at = ?", c.now().Add(day).UnixMilli())
	gone, err := c.Sweep(t.Context())
	ok(t, err)
	if len(gone) != 0 || c.show("eve", d.ID).Item.Text != "the text" {
		t.Errorf("after 200 days %v are gone", gone)
	}
	_, err = c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Document: true, Keep: day})
	says(t, err, store.Invalid, store.Facts{Field: "keep_ms", Problem: errcode.FieldUnknown})
}

// "Up to 2 MiB of text, a message stays at 64 KiB."
func TestDocument_size(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	large := strings.Repeat("a plan. ", 2<<20/8)
	d := c.document("ann", atX, large)
	if got := c.show("eve", d.ID).Item; got.Text != large || got.Size != len(large) {
		t.Errorf("it comes back with %d bytes, and says %d, want %d", len(got.Text), got.Size, len(large))
	}
	text := large + "a"
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &text})
	says(t, err, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldRange, Most: 2 << 20, Of: errcode.RangeBytes})
	message := strings.Repeat("a", 64<<10+1)
	_, err = c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Text: message})
	says(t, err, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldRange, Most: 64 << 10, Of: errcode.RangeBytes})
	id := c.post("ann", atX, "short").Item.ID
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Text: &message})
	says(t, err, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldRange, Most: 64 << 10, Of: errcode.RangeBytes})
}

// "No list and no inbox reads or prints the whole text of a document."
func TestDocument_beginning(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	text := "the first line\n" + strings.Repeat("é", 100_000)
	root := c.post("ann", store.Where{To: []string{"eve"}}, "").Item.ID
	d := c.document("ann", store.Where{Inside: root}, text+" the end")
	ok(t, c.Follow(t.Context(), c.id["eve"], store.Spot{Item: root}))
	second := c.document("ann", store.Where{Inside: root}, text+" the end")
	begins := func(where string, i store.Item, most int) {
		t.Helper()
		if n := len([]rune(i.Text)); !strings.HasPrefix(text, i.Text) || n < 200 || n > most || i.Size != len(text)+len(" the end") || !i.Document {
			t.Errorf("%s gives %d characters of it, and says %d bytes: want its beginning, and the size of all", where, n, i.Size)
		}
	}
	list, err := c.List(t.Context(), c.id["eve"], store.Which{By: "ann"}, store.Page{})
	ok(t, err)
	begins("a list", list.Items[0], 200)
	for _, e := range c.inbox("eve", 1<<20).Entries {
		if e.Item.ID == second.ID {
			begins("the inbox", e.Item, 4000)
		}
	}
	begins("what it lies in", c.show("eve", root).Inside[0], 4000)
	begins("the answer to who posted it", d, 4000)
	if got := c.show("eve", d.ID).Item.Text; got != text+" the end" {
		t.Errorf("opened, it has %d bytes, want all %d", len(got), len(text)+len(" the end"))
	}
}

// "Only the owner and the user change it, at any time."
func TestDocument_whoChangesIt(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	private := c.document("ann", toEve, "v1")
	d := c.document("ann", atX, "v1")
	c.forward(time.Hour)
	c.put("update agents set ends_at = ends_at + ?", (30 * day).Milliseconds())
	c.forward(20 * day)
	for name, b := range map[string]struct {
		by   rule.Who
		item int64
		code errcode.Code
	}{
		"its owner":              {c.by("ann"), d.ID, ""},
		"a helper of its owner":  {rule.Who{Agent: c.id["ann"], Helper: "scout"}, d.ID, ""},
		"the user":               {c.by("user"), d.ID, ""},
		"somebody else":          {c.by("eve"), d.ID, store.NotYours},
		"one who cannot read it": {c.by("joe"), private.ID, store.NoItem},
		"one it was sent to":     {c.by("eve"), private.ID, store.NotYours},
	} {
		t.Run(name, func(t *testing.T) {
			text := "by " + name
			_, err := c.Change(t.Context(), store.Edit{By: b.by, Item: b.item, Text: &text})
			if b.code != "" {
				refused(t, err, b.code)
				text = "v1"
			} else {
				ok(t, err)
			}
			if got := c.show("ann", b.item).Item.Text; b.code == "" && got != text || b.item == private.ID && got != "v1" {
				t.Errorf("it reads %q", got)
			}
		})
	}
	_, err := c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: d.ID, Text: new("x")})
	says(t, err, store.NotYours, store.Facts{Name: "ann"})
}

// "With an old one it says who saved it and when, and nothing is overwritten." "What is said to a
// document does not raise its revision."
func TestDocument_save(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1")
	c.reply("eve", d.ID, "a remark")
	c.post("eve", store.Where{Inside: d.ID}, "a part")
	c.forward(time.Minute)
	saved := c.now()
	p, err := c.Change(t.Context(), store.Edit{By: c.by("user"), Item: d.ID, Text: new("v2 of the user"), From: d.Tag})
	ok(t, err)
	c.forward(time.Minute)
	for name, from := range map[string]string{"the state before": d.Tag, "one that never was": "9" + d.Tag} {
		_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: new("v2 of ann"), From: from})
		says(t, err, store.Newer, store.Facts{Name: "user", Saved: saved})
		if got := c.show("ann", d.ID).Item; got.Text != "v2 of the user" || got.Tag != p.Item.Tag {
			t.Errorf("from %s: it reads %q", name, got.Text)
		}
	}
	for _, text := range []string{"", " \n"} {
		_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &text, From: p.Item.Tag})
		says(t, err, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldRequired})
	}
}

// "Two saves from the same revision at once: one wins, the other is told."
func TestDocument_save_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1")
	var all sync.WaitGroup
	won := make([]string, 8)
	for i := range won {
		all.Go(func() {
			text := strings.Repeat("x", i+1)
			_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &text, From: d.Tag, Attempt: text})
			if e, refused := errors.AsType[*store.Error](err); err == nil {
				won[i] = text
			} else if !refused || e.Code != store.Newer || e.Name != "ann" {
				t.Errorf("the other one hears %v", err)
			}
		})
	}
	all.Wait()
	won = slices.DeleteFunc(won, func(s string) bool { return s == "" })
	if got := c.show("ann", d.ID).Item.Text; len(won) != 1 || got != won[0] {
		t.Errorf("%q were saved, and it reads %q", won, got)
	}
}

// "A save counts as a word in what it lies in."
func TestDocument_saveIsAWord(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	d := c.document("ann", store.Where{Inside: root}, "v1")
	c.forward(20 * time.Hour)
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: new("v2"), From: d.Tag})
	ok(t, err)
	if said := c.show("ann", root).Item.Said; !said.Equal(c.now()) || !c.ends(root).IsZero() {
		t.Errorf("the last word in the message is from %v, and it ends %v", said, c.ends(root))
	}
}

// "With `change --doc` a message of one's own becomes one", at any time.
func TestDocument_fromAMessage(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	keeps, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "a title", Text: "text", Keep: 10 * day})
	ok(t, err)
	id := keeps.Item.ID
	answer := c.reply("ann", id, "an answer")
	c.forward(2 * time.Hour)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: id, Document: true})
	refused(t, err, store.NotYours)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: answer.Item.ID, Document: true})
	says(t, err, store.Invalid, store.Facts{Field: "title", Problem: errcode.FieldRequired})
	p, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Document: true, Text: new("the plan")})
	ok(t, err)
	if !p.Item.Document || p.Item.Owner != "ann" || !c.ends(id).IsZero() || len(p.Woken)+len(p.Quiet) != 0 {
		t.Errorf("it is %+v, ends %v, heard by %+v", p.Item, c.ends(id), said(p))
	}
	if got := get[int](c.home, "select count(*) from items where id = ? and keep is null", id); got != 1 {
		t.Error("it keeps how long the message had to stay")
	}
	p, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: answer.Item.ID, Document: true, Title: new("notes")})
	ok(t, err)
	if !p.Item.Document || p.Item.Title != "notes" || p.Item.Answers != id {
		t.Errorf("the answer is %+v", p.Item)
	}
	c.drop("ann", c.post("ann", atX, "").Item.ID)
	taken := c.post("ann", atX, "").Item.ID
	c.drop("ann", taken)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: taken, Document: true, Title: new("t")})
	refused(t, err, store.TakenBack)
	work := c.work(c.post("ann", atX, "").Item.ID, "ann")
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: work, Document: true})
	refused(t, err, store.NoMessage)
}
