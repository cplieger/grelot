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

func (c *cast) take(by string, id int64) store.Posted {
	c.t.Helper()
	p, err := c.Take(c.t.Context(), store.Hand{By: c.by(by), Item: id})
	if err != nil {
		c.t.Fatalf("%s takes %d: %v", by, id, err)
	}
	return p
}

func (c *cast) hand(by string, id int64, to string) store.Posted {
	c.t.Helper()
	p, err := c.Give(c.t.Context(), store.Hand{By: c.by(by), Item: id, To: to})
	if err != nil {
		c.t.Fatalf("%s gives %d to %q: %v", by, id, to, err)
	}
	return p
}

// "When its owner is gone, `take` makes it somebody else's."
func TestTake(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	registered := c.now()
	c.forward(time.Hour)
	d := c.document("ann", atX, "v1")
	_, err := c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: d.ID})
	says(t, err, store.HasOwner, store.Facts{Name: "ann", Since: c.now(), Idle: registered}) // she has no watcher
	if p := c.take("ann", d.ID); p.Item.Owner != "ann" || p.Item.Tag != d.Tag {
		t.Errorf("one's own is %+v", p.Item)
	}
	c.forward(day)
	_, err = c.Caller(t.Context(), c.session("eve"))
	ok(t, err)
	gone, err := c.EndNames(t.Context())
	ok(t, err)
	if !slices.ContainsFunc(gone, func(g store.Gone) bool { return g.Name == "ann" && slices.Equal(g.Free, []int64{d.ID}) }) {
		t.Fatalf("the name of ann does not end: %+v", gone)
	}
	if i := c.show("eve", d.ID).Item; i.Owner != "" || i.Text != "v1" {
		t.Errorf("nobody has it now: %+v", i)
	}
	_, err = c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: d.ID, Text: new("v2")})
	says(t, err, store.NotTaken, store.Facts{})
	p := c.take("eve", d.ID)
	if p.Item.Owner != "eve" || len(p.Woken)+len(p.Quiet) != 0 {
		t.Errorf("taken: %+v, heard by %+v", p.Item, said(p))
	}
	// a file that was written before it was taken can still be saved
	_, err = c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: d.ID, Text: new("v2"), From: d.Tag})
	ok(t, err)
	_, err = c.Register(t.Context(), c.session("ann"), store.Details{Name: "ann"})
	ok(t, err)
	if got := c.show("ann", d.ID).Item.Owner; got != "eve" {
		t.Errorf("ann is back, and it belongs to %q", got)
	}
	_, err = c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: c.post("ann", atX, "").Item.ID})
	refused(t, err, store.NoDocument)
	_, err = c.Take(t.Context(), store.Hand{By: c.by("eve"), Item: c.document("ann", store.Where{To: []string{"joe"}}, "").ID})
	refused(t, err, store.NoItem)
}

// "Two that take at once: one gets it, the other hears who has it."
func TestTake_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1").ID
	c.hand("ann", d, "")
	names := []string{"eve", "joe", "far", "works"}
	var all sync.WaitGroup
	got := make([]error, len(names))
	for i, name := range names {
		all.Go(func() { _, got[i] = c.Take(t.Context(), store.Hand{By: c.by(name), Item: d}) })
	}
	all.Wait()
	owner := c.show("ann", d).Item.Owner
	for i, err := range got {
		e, no := errors.AsType[*store.Error](err)
		if names[i] == owner && err != nil || names[i] != owner && (!no || e.Code != store.HasOwner || e.Name != owner) {
			t.Errorf("%s has it, and %s hears %v", owner, names[i], err)
		}
	}
}

// "`give <number> @name` to somebody who can read it, `give <number>` without a name leaves it to
// nobody."
func TestGive(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1").ID
	private := c.document("ann", toEve, "v1").ID
	for name, b := range map[string]struct {
		h    store.Hand
		code errcode.Code
		says store.Facts
	}{
		"what one does not have":    {store.Hand{By: c.by("eve"), Item: d, To: "joe"}, store.NotYours, store.Facts{Name: "ann"}},
		"to nobody who is there":    {store.Hand{By: c.by("ann"), Item: d, To: "nobody"}, store.NoAgent, store.Facts{Field: "to"}},
		"to one who cannot read it": {store.Hand{By: c.by("ann"), Item: private, To: "joe"}, store.CannotRead, store.Facts{Field: "to"}},
		"what one cannot read":      {store.Hand{By: c.by("joe"), Item: private, To: "joe"}, store.NoItem, store.Facts{}},
		"a message":                 {store.Hand{By: c.by("ann"), Item: c.post("ann", atX, "").Item.ID, To: "eve"}, store.NoDocument, store.Facts{}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.Give(t.Context(), b.h)
			says(t, err, b.code, b.says)
		})
	}
	if p := c.hand("ann", private, "eve"); p.Item.Owner != "eve" {
		t.Errorf("given to eve, it is %+v", p.Item)
	}
	c.hand("ann", d, "")
	if got := c.show("ann", d).Item.Owner; got != "" {
		t.Errorf("given to nobody, it belongs to %q", got)
	}
	_, err := c.Give(t.Context(), store.Hand{By: c.by("ann"), Item: d, To: "eve"})
	refused(t, err, store.NotTaken)
	c.hand("user", d, "joe")
	c.hand("user", d, "far") // the user gives on what somebody else has
	if got := c.show("ann", d).Item.Owner; got != "far" {
		t.Errorf("the user gave it to far, and it belongs to %q", got)
	}
	c.end()
	_, err = c.Register(t.Context(), c.session("far"), store.Details{Name: "far"})
	ok(t, err)
	c.take("far", d)
	_, err = c.Give(t.Context(), store.Hand{By: c.by("far"), Item: d, To: "ann"})
	says(t, err, store.NoAgent, store.Facts{Field: "to"}) // her name has ended: nobody would free it again
}

// "`drop` takes nothing away at once: the document is dropped, with the reason, belongs to nobody and can
// still be read; it ends as a message does, three days after the last word, and until then `take` brings
// it back."
func TestDrop_document(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "the work of weeks").ID
	c.reply("eve", d, "a remark of eve")
	c.hand("ann", d, "joe")
	c.put("update agents set ends_at = ends_at + ?", (60 * day).Milliseconds())
	c.forward(30 * day)
	_, err := c.Drop(t.Context(), c.by("ann"), d, "")
	says(t, err, store.NotYours, store.Facts{Name: "joe"})
	_, err = c.Drop(t.Context(), c.by("joe"), d, strings.Repeat("a", 281))
	says(t, err, store.Invalid, store.Facts{Field: "why", Problem: errcode.FieldRange, Most: 280, Of: errcode.RangeCharacters})
	when := c.now()
	_, err = c.Drop(t.Context(), c.by("joe"), d, "there is a better one")
	ok(t, err)
	i := c.show("eve", d)
	if i.Item.State != "dropped" || i.Item.Result != "there is a better one" || i.Item.Finisher != "joe" || !i.Item.Finished.Equal(when) || i.Item.Owner != "" || i.Item.TakenBack || i.Item.Text != "the work of weeks" || i.Item.Title != "a plan" {
		t.Errorf("it is %+v", i.Item)
	}
	if want := when.Add(3 * day); !c.ends(d).Equal(want) {
		t.Errorf("it ends at %v, want %v: what others put into it does not go at once", c.ends(d), want)
	}
	c.forward(day)
	for name, try := range map[string]func() error{
		"changed": func() error {
			_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d, Text: new("x")})
			return err
		},
		"moved":         func() error { _, err := c.moved("ann", d, store.Spot{Path: "/workspace/y"}); return err },
		"dropped again": func() error { _, err := c.Drop(t.Context(), c.by("user"), d, ""); return err },
		"given": func() error {
			_, err := c.Give(t.Context(), store.Hand{By: c.by("user"), Item: d, To: "eve"})
			return err
		},
	} {
		if err := try(); err == nil {
			t.Errorf("it can be %s", name)
		} else {
			says(t, err, store.Dropped, store.Facts{Name: "joe", Saved: when})
		}
	}
	p := c.take("eve", d)
	if p.Item.State != "" || p.Item.Result != "" || !p.Item.Finished.IsZero() || p.Item.Owner != "eve" || c.show("ann", d).Item.Text != "the work of weeks" || !c.ends(d).IsZero() {
		t.Errorf("brought back it is %+v, and ends %v", p.Item, c.ends(d))
	}
	c.save("eve", d, "goes on")

	private := c.document("ann", toEve, "a secret").ID
	c.drop("ann", private)
	_, err = c.Take(t.Context(), store.Hand{By: c.by("joe"), Item: private})
	refused(t, err, store.NoItem)
	other := c.document("ann", atX, "").ID
	c.reply("eve", other, "a remark")
	c.drop("user", other)
	c.lasts(other, 3*day)
}

// A dropped document counts as none: it holds nothing that is put into it, and does not make work of
// the root it lies in.
func TestDrop_documentCountsAsNone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	work := c.work(c.post("ann", atX, "").Item.ID, "ann")
	c.drop("ann", c.document("ann", store.Where{Inside: work}, "").ID)
	if e := c.ends(work); !e.IsZero() {
		t.Errorf("the open work ends at %v, since a document in it was dropped", e)
	}
	root := c.post("ann", atX, "").Item.ID
	d := c.document("eve", store.Where{Inside: root}, "").ID
	c.drop("eve", d)
	if got, want := said(c.post("joe", store.Where{Inside: d}, "a part")), (heard{woken: why{"ann": rule.Keeps}, quiet: why{}}); !got.equal(want) {
		t.Errorf("put into it, it is heard by %+v, want %+v", got, want)
	}
	c.lasts(root, 3*day)
}

// "A root with a dropped document in it stays three days after the last word at least, whatever `--keep`
// says": until then the document can be brought back.
func TestDrop_documentInAShortMessage(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Keep: time.Minute})
	ok(t, err)
	d := c.document("ann", store.Where{Inside: p.Item.ID}, "the work of weeks").ID
	c.drop("ann", d)
	c.lasts(p.Item.ID, 3*day)
}
