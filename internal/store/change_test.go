//go:build linux

package store_test

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) change(by string, id int64, text string) store.Posted {
	c.t.Helper()
	p, err := c.Change(c.t.Context(), store.Edit{By: c.by(by), Item: id, Text: &text})
	if err != nil {
		c.t.Fatalf("%s changes %d: %v", by, id, err)
	}
	return p
}

func (c *cast) drop(by string, id int64) store.Posted {
	c.t.Helper()
	p, err := c.Drop(c.t.Context(), c.by(by), id, "")
	if err != nil {
		c.t.Fatalf("%s drops %d: %v", by, id, err)
	}
	return p
}

// "who had read it gets it once more, and is woken if it woke them before"
func TestChange(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "@eve @joe the old text").Item.ID
	c.inbox("eve", plenty)
	c.inbox("works", plenty)
	c.forward(time.Hour)
	p := c.change("ann", id, "@eve @joe the new text")
	if got, want := said(p), (heard{woken: why{"eve": rule.Changed}, quiet: why{"works": rule.Changed}}); !got.equal(want) {
		t.Errorf("heard by %+v, want %+v", got, want)
	}
	if !c.wake("eve") || c.wake("works") {
		t.Error("eve was woken by it before, works was not")
	}
	for reader, want := range map[string]rule.Why{"eve": rule.Changed, "works": rule.Changed, "joe": rule.Named, "works-above": rule.AtPath} {
		in := c.inbox(reader, plenty)
		if len(in.Entries) != 1 || in.Entries[0].Why != want || in.Entries[0].Item.Text != "@eve @joe the new text" || !strings.HasPrefix(in.Entries[0].Item.Tag, "2-") {
			t.Errorf("%s gets %+v, want the new text once, %s", reader, in.Entries, want)
		}
	}
	if p := c.change("ann", id, "@eve @joe the new text"); len(p.Woken)+len(p.Quiet) != 0 {
		t.Errorf("the same text once more is heard by %+v", said(p))
	}
}

// "everybody you name with `@` in the text": one who is called only now has had
// nothing before.
func TestChange_callsSomebody(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "text").Item.ID
	p := c.change("ann", id, "for @eve, not for @joe or @nobody")
	if got, want := said(p), (heard{woken: why{}, quiet: why{}, cannot: []string{"joe"}, missing: []string{"nobody"}}); !got.equal(want) {
		t.Errorf("heard by %+v, want %+v", got, want)
	}
	quietly := c.post("ann", atX, "text").Item.ID
	c.change("ann", quietly, "for @works")
	if !c.wake("works") {
		t.Error("works had it quietly and is called now, and is not woken")
	}
	if in := c.read("works"); len(in.Entries) != 1 || in.Entries[0].Why != rule.Named {
		t.Errorf("works finds %+v, want it once", in.Entries)
	}
	open := c.post("ann", store.Where{Path: "/elsewhere"}, "text").Item.ID
	if got, want := said(c.change("ann", open, "for @joe")), (heard{woken: why{"joe": rule.Named}, quiet: why{}}); !got.equal(want) {
		t.Errorf("heard by %+v, want %+v", got, want)
	}
}

func TestChange_title(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "text").Item.ID
	title := "another title"
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Title: &title})
	ok(t, err)
	if i := c.show("eve", id).Item; i.Title != title || i.Text != "text" {
		t.Errorf("after a new title it is %+v", i)
	}
}

// "`drop` on a message, also within the hour, takes the text away and leaves the
// answers of others."
func TestDrop(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", atX, "@eve @joe a secret word").Item.ID
	answer := c.reply("joe", id, "why?").Item.ID
	c.inbox("eve", plenty)
	c.inbox("works", plenty)
	if got, want := said(c.drop("ann", id)), (heard{woken: why{"eve": rule.TakenBack}, quiet: why{"works": rule.TakenBack}}); !got.equal(want) {
		t.Errorf("heard by %+v, want %+v", got, want)
	}
	for _, reader := range []string{"joe", "follows", "works-above"} {
		if in := c.inbox(reader, plenty); len(in.Entries) != 0 {
			t.Errorf("%s had not read it, and gets %+v", reader, in.Entries)
		}
	}
	if in := c.inbox("eve", plenty); len(in.Entries) != 1 || !in.Entries[0].Item.TakenBack || in.Entries[0].Item.Title != "" || in.Entries[0].Item.Text != "" {
		t.Errorf("eve gets %+v, want to hear that it was taken back", in.Entries)
	}
	s := c.show("joe", id)
	if !s.Item.TakenBack || s.Item.Text != "" || !slices.Equal(ids(s.Inside), []int64{answer}) || s.Inside[0].Text != "why?" {
		t.Errorf("it shows %+v with %+v, want no text and the answer", s.Item, s.Inside)
	}
	_, err := c.Drop(t.Context(), c.by("ann"), id, "")
	refused(t, err, store.TakenBack)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Text: new(string)})
	refused(t, err, store.TakenBack)
}

func TestChange_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	private := c.post("ann", toEve, "text").Item.ID
	answer := c.reply("eve", private, "yes").Item.ID
	helpers, err := c.Post(t.Context(), store.New{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Where: atX, Title: "t"})
	ok(t, err)
	text := func(s string) *string { return &s }
	for name, b := range map[string]struct {
		e    store.Edit
		code errcode.Code
	}{
		"nothing":                         {store.Edit{By: c.by("ann"), Item: private}, store.Invalid},
		"an empty title":                  {store.Edit{By: c.by("ann"), Item: private, Title: text("")}, store.Invalid},
		"a text that is too long":         {store.Edit{By: c.by("ann"), Item: private, Text: text(strings.Repeat("a", 64<<10+1))}, store.Invalid},
		"an answer that says nothing":     {store.Edit{By: c.by("eve"), Item: answer, Text: text(" ")}, store.Invalid},
		"what somebody else wrote":        {store.Edit{By: c.by("eve"), Item: private, Text: text("x")}, store.NotYours},
		"also not the user":               {store.Edit{By: c.by("user"), Item: private, Text: text("x")}, store.NotYours},
		"a helper, what its parent wrote": {store.Edit{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Item: private, Text: text("x")}, store.NotYours},
		"what it cannot read":             {store.Edit{By: c.by("joe"), Item: private, Text: text("x")}, store.NoItem},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.Change(t.Context(), b.e)
			refused(t, err, b.code)
		})
	}
	c.change("ann", helpers.Item.ID, "an agent speaks for its helper")
	c.forward(time.Hour + time.Millisecond)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: private, Text: text("x")})
	refused(t, err, store.HourOver)
	_, err = c.Drop(t.Context(), c.by("ann"), private, "")
	refused(t, err, store.HourOver)
	_, err = c.Drop(t.Context(), c.by("eve"), private, "")
	refused(t, err, store.NotYours)
}

// "Taken back and gone: once a night ... only when a message was taken back since the last time." Until then its words can
// be in the log beside the file.
func TestNight(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	const word = "xylophone-4711"
	inFiles := func() (found bool) {
		ok(t, filepath.WalkDir(c.dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			found = found || bytes.Contains(b, []byte(word))
			return err
		}))
		return found
	}
	night := func(when string, want bool) {
		t.Helper()
		if did, err := c.Night(t.Context(), 0); err != nil || did != want {
			t.Errorf("%s: Night() = %t, %v, want %t", when, did, err, want)
		}
	}
	taken := c.post("ann", atX, word+" "+strings.Repeat("a", 6000)).Item.ID
	kept := c.post("ann", atX, "this stays").Item.ID
	question := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID
	c.drop("ann", question)
	c.forward(day)
	night("nothing was taken back but a question, which keeps its words", false)
	c.drop("ann", c.post("ann", atX, word).Item.ID)
	c.put("update items set created_at = ? where id = ?", c.now().UnixMilli(), taken)
	c.drop("ann", taken)
	c.forward(17*time.Hour - time.Millisecond) // it was nine in the morning
	night("before two in the night", false)
	if !inFiles() {
		t.Fatal("the word is not in the files, so the test would see nothing")
	}
	c.forward(time.Millisecond)
	night("at three", true)
	if inFiles() {
		t.Error("what was taken back is still in the files")
	}
	night("once is enough", false)
	c.forward(day)
	night("the night after", false)
	take := func() { c.drop("ann", c.post("ann", atX, word).Item.ID) }
	take()
	c.forward(day) // the server was busy at three
	take()
	night("one was taken back before three, and one after it", true)
	c.forward(day)
	night("one that is taken back while the file is written waits for the next night", true)
	c.forward(day)
	night("and nothing waits then", false)
	if got := c.show("eve", kept).Item.Text; got != "this stays" {
		t.Errorf("the other message is %q", got)
	}
}

// "What was taken back or ended also leaves the file."
func TestDrop_leavesTheFile(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	const word = "xylophone-4711"
	inFiles := func() (found bool) {
		c.stop()
		defer c.open()
		ok(t, filepath.WalkDir(c.dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p)
			found = found || bytes.Contains(b, []byte(word))
			return err
		}))
		return found
	}
	taken := c.post("ann", atX, word+" "+strings.Repeat("a", 6000)).Item.ID
	if !inFiles() {
		t.Fatal("the word is not in the files, so the test would see nothing")
	}
	c.drop("ann", taken)
	if inFiles() {
		t.Error("a text that was taken back is still in the files")
	}
}
