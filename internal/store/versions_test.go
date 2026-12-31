//go:build linux

package store_test

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/storewire/settingsapi"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) versions(by string, id int64) []store.Version {
	c.t.Helper()
	all, err := c.Versions(c.t.Context(), c.by(by), id)
	ok(c.t, err)
	return all
}

// then is a document as somebody sees what it said at a time.
func (c *cast) then(by string, id int64, at time.Time) (store.Item, store.Version) {
	c.t.Helper()
	s, err := c.Show(c.t.Context(), c.by(by), id, store.Part{Then: at})
	ok(c.t, err)
	if s.Version == nil {
		c.t.Fatalf("asked for %v, %d has no version", at, id)
	}
	return s.Item, *s.Version
}

// saving is what a test has saved of a document, with the time and who did it.
type saving struct {
	at, aside time.Time // when it was saved, and when the next one took its place
	by, text  string
}

// left are those of the older ones that have to be there at a time: "all of the last 24 hours; of older ones the last of each
// day, in UTC; after 30 days nothing", but "each version that the user saved stays as long as the item".
func left(all []saving, now time.Time) (kept []saving) {
	older := all[:len(all)-1]
	for i, s := range older {
		day := s.at.Format(time.DateOnly)
		last := !slices.ContainsFunc(older[i+1:], func(o saving) bool { return o.at.Format(time.DateOnly) == day })
		if age := now.Sub(s.aside); s.by == "user" || age < 30*24*time.Hour && (age < 24*time.Hour || last) {
			kept = append(kept, s)
		}
	}
	return kept
}

// "50 saves in a day, then 40 days of the clock": what is left is what the rule says, and what it said at any time is the one
// that was saved last before that, or the oldest.
func TestVersions(t *testing.T) {
	t.Parallel()
	c, random := newCast(t), rand.New(rand.NewPCG(1, 2))
	all := []saving{{at: c.now(), by: "ann", text: "whole"}}
	d := c.document("ann", atX, "whole").ID
	save := func(by string) {
		t.Helper()
		all[len(all)-1].aside = c.now()
		all = append(all, saving{at: c.now(), by: by, text: fmt.Sprintf("text %d of %s", len(all), by)})
		c.save(by, d, all[len(all)-1].text)
	}
	is := func() {
		t.Helper()
		kept := left(all, c.now())
		var want, got []string
		for _, s := range slices.Backward(kept) {
			want = append(want, fmt.Sprint(s.at, s.by, len(s.text)))
		}
		for _, v := range c.versions("eve", d) {
			got = append(got, fmt.Sprint(v.Saved, v.By, v.Size))
		}
		if !slices.Equal(got, want) {
			t.Fatalf("at %v there are\n%s\nwant\n%s", c.now(), strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		for range 5 {
			at := c.now().Add(-time.Duration(random.Int64N(int64(45 * day))))
			want := all[len(all)-1]
			for i, s := range slices.Backward(kept) {
				if want.at.After(at) || i == 0 && s.at.After(at) {
					want = s
				}
			}
			if i, v := c.then("eve", d, at); i.Text != want.text || i.Size != len(want.text) || !v.Saved.Equal(want.at) || v.By != want.by || v.Current != (want == all[len(all)-1]) {
				t.Fatalf("at %v it said %q, saved %v by %s, want %q of %v", at, i.Text, v.Saved, v.By, want.text, want.at)
			}
		}
	}
	night := func() {
		t.Helper()
		_, err := c.Night(t.Context())
		ok(t, err)
	}
	night()
	for n := range 50 {
		c.forward(15 * time.Minute)
		save([]string{"ann", "ann", "ann", "ann", "user"}[n%5])
	}
	is()
	c.forward(5*time.Hour + 35*time.Minute) // five past three
	for n := range 40 {
		night()
		is()
		if n < 12 && n%3 == 0 { // it is saved on some of these days, too
			for range 3 {
				c.forward(time.Hour)
				save("ann")
			}
			c.forward(day - 3*time.Hour)
			continue
		}
		c.forward(day)
	}
	night()
	if got := c.versions("eve", d); len(got) != 10 || slices.ContainsFunc(got, func(v store.Version) bool { return v.By != "user" }) {
		t.Errorf("after 40 days there are %+v, want the ten of the user", got)
	}
	if i := c.show("eve", d).Item; i.Text != all[len(all)-1].text {
		t.Errorf("it says %q", i.Text)
	}
}

// "Time stands still while the server is off", also for what an owner has saved over.
func TestVersions_serverWasOff(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "whole").ID
	c.forward(time.Hour)
	c.save("ann", d, "half")
	c.stop()
	c.clock.forward(60 * day)
	c.open()
	_, err := c.Night(t.Context())
	ok(t, err)
	if i, v := c.then("ann", d, newClock().now()); i.Text != "whole" || !v.Saved.Equal(newClock().now()) {
		t.Errorf("it was %q, saved %v", i.Text, v.Saved)
	}
}

// "A save that changes title or text of a document puts what was there before aside", and nothing else does: "a move, give and
// take make no version", and what was a message has none.
func TestVersions_whatMakesOne(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.post("ann", atX, "a message").Item.ID
	c.save("ann", d, "in other words")
	is := func(what string, want ...string) {
		t.Helper()
		var got []string
		for _, v := range c.versions("eve", d) {
			i, _ := c.then("eve", d, v.Saved)
			got = append(got, v.Title+": "+i.Text+", "+v.By)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: there are %q, want %q", what, got, want)
		}
		c.forward(time.Second)
	}
	_, err := c.Show(t.Context(), c.by("eve"), d, store.Part{Then: c.now()})
	says(t, err, store.Invalid, store.Facts{Field: "at", Problem: errcode.FieldUnknown})
	c.edit("ann", store.Edit{Item: d, Document: true})
	is("it becomes a document")
	c.edit("ann", store.Edit{Item: d, To: store.Spot{Path: "/workspace/y"}})
	c.hand("ann", d, "eve")
	c.take("user", d)
	c.save("user", d, "in other words")
	is("moved, given, taken, and saved with nothing new")
	c.save("user", d, "of the user")
	is("saved", "a title: in other words, ann")
	c.hand("user", d, "ann")
	c.edit("ann", store.Edit{Item: d, Title: new("another title")})
	is("another title", "a title: of the user, user", "a title: in other words, ann")
	c.drop("ann", d)
	is("dropped", "a title: of the user, user", "a title: in other words, ann")
	c.take("eve", d)
	c.save("eve", d, "of eve")
	is("taken and saved", "another title: of the user, ann", "a title: of the user, user", "a title: in other words, ann")
	c.drop("eve", d)
	c.passes(3 * day)
	if n := get[int](c.home, "select count(*) from versions"); n != 0 {
		t.Errorf("the document has gone, and %d versions are left", n)
	}
}

// "Of the items in a question to the user, those with a word or a version of theirs stay, with all their versions of the user, for
// the year", whoever made the item, whoever changed it since and however long the plan around it was open. What they have deleted
// themselves does not come back, and outside of a question their versions go with the item.
func TestVersions_ofTheUserInAQuestion(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	theirs, anns, gone := c.document("user", in(q), "v1 of the user").ID, c.document("ann", in(q), "v1 of ann").ID, c.document("user", in(q), "sentinel").ID
	outside := c.document("user", in(w), "v1 of the user").ID
	c.forward(time.Minute)
	c.edit("user", store.Edit{Item: theirs, Title: new("the title of the user"), Text: new("v2 of the user")})
	c.save("user", anns, "of the user")
	task, finished := c.task("ann", in(q)), c.task("user", in(q))
	c.edit("user", store.Edit{Item: task, Text: new("do it so")})
	for _, d := range []int64{theirs, anns, gone, outside} {
		c.forward(time.Minute)
		c.hand("user", d, "eve")
		c.edit("eve", store.Edit{Item: d, Title: new("the title of eve"), Text: new("of eve")})
	}
	c.edit("user", store.Edit{Item: gone, Forget: true})
	c.done("user", finished) // "it works"
	c.take("eve", finished)
	_, err := c.Done(t.Context(), store.Hand{By: c.by("eve"), Item: finished, Result: "eve says so"})
	ok(t, err)
	for range 45 { // the plan goes on, and every night the older versions are looked through
		c.forward(day)
		c.put("update agents set ends_at = ? where ended_at is null", c.now().Add(1000*day).UnixMilli())
		_, err := c.Night(t.Context())
		ok(t, err)
	}
	if n := len(c.versions("eve", outside)); n != 1 {
		t.Errorf("outside of a question %d versions are left after 45 days", n)
	}
	c.done("eve", task)
	c.done("ann", q)
	c.done("ann", w)
	is := func(when string) {
		t.Helper()
		for id, want := range map[int64][]string{
			theirs:   {"the title of eve: of eve, ", "the title of the user: v2 of the user, user", "a plan: v1 of the user, user"},
			anns:     {"the title of eve: of eve, ", "a plan: of the user, user"},
			task:     {"a task: do it so, it works"},
			finished: {"a task: , eve says so", "it works"},
		} {
			s, err := c.Look(t.Context(), c.by("eve"), id, store.Part{})
			ok(t, err)
			got := []string{s.Item.Title + ": " + s.Item.Text + ", " + s.Item.Result}
			for _, v := range c.versions("eve", id) {
				old, _ := c.then("eve", id, v.Saved)
				got = append(got, old.Title+": "+old.Text+", "+v.By)
			}
			for _, w := range s.Said {
				got = append(got, w.Line)
			}
			if !slices.Equal(got, want) || s.Item.Parent != q || !s.Item.Left || s.UserText.IsZero() != (id == task || id == finished) {
				t.Errorf("%s: of %d is left %q in %d, their own text is of %v, want %q in the question", when, id, got, s.Item.Parent, s.UserText, want)
			}
		}
		for _, id := range []int64{gone, outside} {
			_, err := c.Look(t.Context(), c.by("ann"), id, store.Part{})
			refused(t, err, store.NoItem)
		}
	}
	if ended := c.passes(14 * day); len(ended) != 1 {
		t.Fatalf("%v ended", ended)
	}
	is("ended")
	for range 12 {
		c.passes(30 * day)
		_, err := c.Night(t.Context())
		ok(t, err)
	}
	is("nearly a year later")
	c.passes(6 * day)
	if n := get[int](c.home, "select count(*) from versions"); n != 0 {
		t.Errorf("the year is over, and %d versions are left", n)
	}
}

// "A sentence always counts", also with a question of an agent that the user took back with it. And of a vote of the user what could
// be chosen stays.
func TestLeft_questionsInAQuestion(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	theirs := c.ask("ann", in(q), store.Ask{Who: []string{"eve"}}).ID
	vote := c.ask("user", in(q), store.Ask{Who: []string{"ann", "eve"}, Choices: []string{"now", "in May"}, Rows: 2}).ID
	c.choose("ann", vote, "now")
	_, err := c.Drop(t.Context(), c.by("user"), theirs, "I have decided that already")
	ok(t, err)
	c.done("user", vote)
	c.done("ann", q)
	c.done("ann", w)
	if gone := c.passes(14 * day); len(gone) != 1 {
		t.Fatalf("%v ended", gone)
	}
	s, err := c.Look(t.Context(), c.by("eve"), theirs, store.Part{})
	if err != nil || len(s.Said) != 1 || s.Said[0].Line != "I have decided that already" {
		t.Errorf("what the user said to it is %+v, %v", s.Said, err)
	}
	s, err = c.Look(t.Context(), c.by("eve"), vote, store.Part{})
	if u := s.Item.Question; err != nil || u == nil || !slices.Equal(u.Choices, []string{"now", "in May"}) || u.Rows != 2 || u.Closed.IsZero() {
		t.Errorf("of the vote is left %+v, %v", s.Item, err)
	}
	if l, err := c.List(t.Context(), c.id["eve"], store.Which{At: "/workspace/x"}, store.Page{}); err != nil || l.Left != 2 { // the work, and the question to the user
		t.Errorf("it says that %d lines are left, %v", l.Left, err)
	}
	var all, fewer int // a count holds what the list would, whoever wrote it and until when
	for _, author := range []string{"", "ann", "eve", "joe", "user"} {
		for _, until := range []time.Time{{}, c.show("eve", w).Item.Created, c.show("eve", theirs).Item.Created} {
			which := store.Which{At: "/workspace/x", By: author, Until: until}
			if author == "" && until.IsZero() {
				which.Since = c.now() // nothing was said since
			}
			said, err := c.List(t.Context(), c.id["eve"], which, store.Page{})
			ok(t, err)
			which.Left = true
			has, err := c.List(t.Context(), c.id["eve"], which, store.Page{})
			ok(t, err)
			if said.Left != has.Total {
				t.Errorf("by %q until %v it says that %d lines are left, and there are %d", author, until, said.Left, has.Total)
			}
			all, fewer = max(all, has.Total), fewer+map[bool]int{true: 1}[has.Total < 2]
		}
	}
	if l, err := c.List(t.Context(), c.id["eve"], store.Which{At: "/workspace/x", Left: true}, store.Page{}); err != nil || l.Total != 2 {
		t.Errorf("there are %d, %v", l.Total, err)
	}
	if fewer == 0 {
		t.Errorf("no list has fewer, and the longest has %d", all)
	}
}

// A message that becomes work with other words in the same call keeps those of before.
func TestVersions_ofAMessage(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	for name, e := range map[string]store.Edit{
		"work": {State: rule.StateOpen, Title: new("t"), Text: new("in other words")}, "a document": {Document: true, Title: new("t"), Text: new("in other words")},
	} {
		id := c.post("user", atX, "their words").Item.ID
		c.forward(2 * time.Hour)
		e.Item = id
		c.edit("user", e)
		if all := c.versions("eve", id); len(all) != 1 {
			t.Errorf("%s: there are %+v", name, all)
		} else if i, _ := c.then("eve", id, all[0].Saved); i.Text != "their words" {
			t.Errorf("%s: it said %q", name, i.Text)
		}
	}
}

// "Who wrote the title and who wrote the text are two things": the user corrects the title of a task, and the text of the agent
// with a key in it still goes when the agent deletes the older versions, while the title of the user stays.
func TestVersions_titleAndText(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	const key = "sentinel-of-ann-0123456789"
	id := c.asks(store.New{By: c.by("ann"), Where: atX, Title: "a taks", Text: "it is " + key, State: rule.StateOpen}).Item.ID
	c.forward(time.Minute)
	c.edit("user", store.Edit{Item: id, Title: new("a task")})
	corrected := c.now()
	own := func(when string, title, text time.Time) {
		t.Helper()
		s, err := c.Look(t.Context(), c.by("eve"), id, store.Part{})
		if ok(t, err); !s.UserTitle.Equal(title) || !s.UserText.Equal(text) {
			t.Errorf("%s: the title of the user is of %v and their text of %v, want %v and %v", when, s.UserTitle, s.UserText, title, text)
		}
		c.forward(time.Minute)
	}
	own("the title is theirs", time.Time{}, time.Time{})
	c.edit("user", store.Edit{Item: id, Text: new("do it so")})
	written := c.now()
	c.forward(time.Minute)
	if p := c.edit("ann", store.Edit{Item: id, Text: new("do it so, and test it")}); len(p.Quiet) != 1 {
		t.Errorf("their text is reworded, and %+v hear of it", p.Quiet)
	}
	own("the text is not theirs any more", time.Time{}, written)
	if p := c.edit("ann", store.Edit{Item: id, Title: new("a task, tested")}); len(p.Quiet) != 1 {
		t.Errorf("their title is replaced, and %+v hear of it", p.Quiet)
	}
	last := c.versions("eve", id)[0].Saved
	own("neither is theirs", last, written)
	if p := c.edit("ann", store.Edit{Item: id, Text: new("do it so, test it, and land it"), Forget: true}); p.Versions != 3 {
		t.Errorf("%d versions have something of the user, want 3", p.Versions)
	}
	for at, want := range map[time.Time]string{corrected: "a task: ", written: "a task: do it so", last: "a task: "} {
		if i, _ := c.then("eve", id, at); i.Title+": "+i.Text != want {
			t.Errorf("of %v is left %q: %q, want %q", at, i.Title, i.Text, want)
		}
	}
	own("ann has deleted hers", last, written)
	if strings.Contains(c.dump(), key) {
		t.Error("the key is still there")
	}
}

// Whatever takes the place of words has the file written anew, and none of the words of an agent are left then:
// title and text of a message, of work and of a question, what came of work or a question, and why something was dropped.
func TestNight_wordsThatWereReplaced(t *testing.T) {
	t.Parallel()
	const key = "sentinel-0123456789-of-ann"
	text, title := new("it is "+key), new("a title with "+key)
	for name, do := range map[string]func(c *cast){
		"the text of a message": func(c *cast) {
			id := c.post("ann", atX, *text).Item.ID
			c.edit("ann", store.Edit{Item: id, Text: new("without")})
		},
		"the title of work": func(c *cast) {
			id := c.task("ann", atX)
			c.edit("ann", store.Edit{Item: id, Title: title})
			c.edit("ann", store.Edit{Item: id, Title: new("without"), Forget: true})
		},
		"the text of a question": func(c *cast) {
			id := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID
			c.edit("ann", store.Edit{Item: id, Text: text})
			c.edit("ann", store.Edit{Item: id, Text: new("without")})
		},
		"the title of a document": func(c *cast) {
			id := c.document("ann", atX, "text").ID
			c.edit("ann", store.Edit{Item: id, Title: title})
			c.edit("ann", store.Edit{Item: id, Title: new("without"), Forget: true})
		},
		"what came of work": func(c *cast) {
			id := c.task("ann", atX)
			_, err := c.Done(t.Context(), store.Hand{By: c.by("ann"), Item: id, Result: *text})
			ok(t, err)
			c.done("ann", id)
		},
		"what came of a question": func(c *cast) {
			id := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID
			_, err := c.Done(t.Context(), store.Hand{By: c.by("ann"), Item: id, Result: *text})
			ok(t, err)
			c.done("ann", id)
		},
		"why work and all in it was dropped": func(c *cast) {
			id := c.task("ann", atX)
			c.task("ann", in(id))
			for _, why := range []string{*text, "no longer needed"} {
				_, err := c.Drop(t.Context(), c.by("ann"), id, why)
				ok(t, err)
				c.take("ann", id)
			}
		},
		"why a document was dropped": func(c *cast) {
			id := c.document("ann", atX, "text").ID
			for _, why := range []string{*text, "no longer needed"} {
				_, err := c.Drop(t.Context(), c.by("ann"), id, why)
				ok(t, err)
				c.take("ann", id)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			do(c)
			if strings.Contains(c.dump(), key) {
				t.Error("it still stands in a table")
			}
			c.forward(day)
			if did, err := c.Night(t.Context()); err != nil || !did {
				t.Errorf("Night() = %t, %v, want the file written anew", did, err)
			}
			if c.inFile(key) {
				t.Error("it is still in the file")
			}
			if did, err := c.Night(t.Context()); err != nil || did {
				t.Errorf("a second Night() = %t, %v, want nothing to do", did, err)
			}
		})
	}
}

// inFile says whether this stands anywhere in the raw file. A short text that is packed stands in it as it is.
func (c *cast) inFile(what string) bool {
	c.t.Helper()
	c.stop()
	defer c.open()
	data, err := os.ReadFile(filepath.Join(c.dir, "sqlite-live", "grelot.db"))
	ok(c.t, err)
	return bytes.Contains(data, []byte(what))
}

// A version that was saved while the clock was wrong is found by the time that the list gives it.
func TestVersions_wrongClock(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1").ID
	c.clock.forward(30 * day)
	c.save("ann", d, "a month ahead")
	c.clock.forward(time.Hour - 30*day)
	c.save("ann", d, "v3")
	for _, v := range c.versions("eve", d) {
		if i, got := c.then("eve", d, v.Saved); got != v {
			t.Errorf("the version of %v is given as the one of %v, %q", v.Saved, got.Saved, i.Text)
		}
	}
}

// "Two saves at once, a save sent again after a lost answer: one version each, none doubled." An old one brought back over a
// newer state is refused like any other save.
func TestVersions_Concurrent(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "v1")
	var landed []string
	var all sync.WaitGroup
	var one sync.Mutex
	for n := range 8 {
		all.Go(func() {
			text := fmt.Sprintf("v2 of %d", n)
			_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &text, From: d.Tag, Attempt: text})
			if err == nil {
				one.Lock()
				landed = append(landed, text)
				one.Unlock()
			} else {
				refused(t, err, store.Newer)
			}
		})
	}
	all.Wait()
	if len(landed) != 1 || len(c.versions("ann", d.ID)) != 1 {
		t.Fatalf("%q have landed, with %d versions", landed, len(c.versions("ann", d.ID)))
	}
	p, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &landed[0], From: d.Tag, Attempt: landed[0]})
	if ok(t, err); !p.Again || len(c.versions("ann", d.ID)) != 1 {
		t.Errorf("sent again: %t, with %d versions", p.Again, len(c.versions("ann", d.ID)))
	}
	was, _ := c.then("ann", d.ID, c.now().Add(-time.Hour))
	c.save("user", d.ID, "v3")
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d.ID, Text: &was.Text, From: was.Tag})
	refused(t, err, store.Newer)
	if i := c.show("ann", d.ID).Item; i.Text != "v3" {
		t.Errorf("it says %q", i.Text)
	}
}

// "Who can read it can read its versions, nobody else": they and their number come out by no way.
func TestVersions_private(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", toEve, "v1").ID
	c.save("ann", d, "v2")
	if i, _ := c.then("eve", d, c.now().Add(-time.Hour)); i.Text != "v1" || len(c.versions("eve", d)) != 1 {
		t.Errorf("eve reads %q", i.Text)
	}
	_, err := c.Versions(t.Context(), c.by("joe"), d)
	says(t, err, store.NoItem, store.Facts{})
	_, err = c.Show(t.Context(), c.by("joe"), d, store.Part{Then: c.now().Add(-time.Hour)})
	says(t, err, store.NoItem, store.Facts{})
	_, err = c.Change(t.Context(), store.Edit{By: c.by("joe"), Item: d, Forget: true})
	says(t, err, store.NoItem, store.Facts{})
	_, err = c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: d, Forget: true})
	refused(t, err, store.NotYours)
	if len(c.versions("ann", d)) != 1 {
		t.Error("somebody else has deleted it")
	}
}

// "Deleted at once by the owner and the user, for a text that had a key in it": after the night it is not in the file any more.
// What the user wrote goes only by their own word.
func TestVersions_forget(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	const key, theirs = "sentinel-of-ann-0123456789", "sentinel-of-the-user-0123456789"
	d := c.document("ann", atX, "the key is "+key).ID
	c.save("user", d, theirs)
	c.save("ann", d, "the key is not here")
	c.hand("user", d, "ann")
	if !c.inFile(key) {
		t.Fatal("the version is not found in the file, so this test cannot see whether it goes")
	}
	p := c.edit("ann", store.Edit{Item: d, Text: new("nor here"), Forget: true})
	if got := c.versions("ann", d); len(got) != 1 || got[0].By != "user" || p.Versions != 1 {
		t.Errorf("left are %+v, and it says %d", got, p.Versions)
	}
	c.forward(day)
	if did, err := c.Night(t.Context()); err != nil || !did {
		t.Fatalf("Night() = %t, %v", did, err)
	}
	if c.inFile(key) {
		t.Error("it is still in the file")
	}
	if p = c.edit("user", store.Edit{Item: d, Forget: true}); len(c.versions("ann", d)) != 0 || p.Versions != 0 {
		t.Errorf("the user has deleted all, and there are %+v", c.versions("ann", d))
	}
	c.forward(day)
	_, err := c.Night(t.Context())
	if ok(t, err); c.inFile(theirs) {
		t.Error("what the user wrote is still in the file")
	}
	if i, v := c.then("ann", d, c.now().Add(-9*day)); i.Text != "nor here" || !v.Current {
		t.Errorf("it has no older version, and says %q", i.Text)
	}
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: c.post("ann", atX, "").Item.ID, Forget: true})
	says(t, err, store.Invalid, store.Facts{Field: "forget_older", Problem: errcode.FieldUnknown})
}

// "The text is checked: valid UTF-8, no NUL and no other control character but tab and line end", also of a message that becomes
// a document.
func TestDocument_isText(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "a\tb\r\nc\n").ID
	bad := store.Facts{Field: "text", Problem: errcode.FieldMalformed}
	for _, text := range []string{"\x00", "\x1b[31mred", "\x7f", "a\u0085b", "\xff"} {
		_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "t", Text: text, Document: true})
		says(t, err, store.Invalid, bad)
		_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: d, Text: &text})
		says(t, err, store.Invalid, bad)
	}
	m := c.post("ann", atX, "\x1b[31mred").Item.ID
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: m, Document: true})
	says(t, err, store.Invalid, bad)
}

// GRELOT_MEASURE=1 says how long a save of 2 MiB takes that puts another one aside, how long the list of thirty versions and one
// of them take, and how much room they need.
func TestVersions_measured(t *testing.T) {
	if _, long := asked("GRELOT_MEASURE", 0); !long {
		t.Skip("only on demand")
	}
	c := newCast(t)
	plan, err := os.ReadFile(os.Getenv("GRELOT_PLAN"))
	ok(t, err)
	text := string(bytes.Repeat(plan, rule.MaxDocument/len(plan)+1)[:rule.MaxDocument-100])
	text = strings.ToValidUTF8(text, "")
	d := c.document("ann", atX, text).ID
	took := func(what string, times int, do func(n int)) {
		var all []time.Duration
		for n := range times {
			began := time.Now()
			do(n)
			all = append(all, time.Since(began))
		}
		slices.Sort(all)
		t.Logf("%s: %v, at worst %v", what, all[len(all)/2].Round(100*time.Microsecond), all[len(all)-1].Round(100*time.Microsecond))
	}
	m := c.post("ann", atX, "").Item.ID
	took("a save of 2 MiB", 30, func(n int) { c.save("ann", d, fmt.Sprintf("%d %s", n, text)) })
	t.Logf("thirty versions of %d bytes take %d in the file", len(text), get[int64](c.home, "select sum(length(text)) from versions"))
	took("a small save", 30, func(n int) { c.save("ann", m, fmt.Sprint(n)) })
	took("the list", 30, func(int) { c.versions("eve", d) })
	took("one of them", 30, func(int) { c.then("eve", d, c.now().Add(-time.Hour)) })
	took("the document of today", 30, func(int) { c.show("eve", d) })
}

// "A version that a thinning has kept is not looked at again": another time zone makes no two days one.
func TestVersions_anotherZone(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	d := c.document("ann", atX, "one").ID // at nine in the morning
	c.forward(14 * time.Hour)
	c.save("ann", d, "two") // at eleven in the evening
	c.forward(2 * time.Hour)
	c.save("ann", d, "three") // at one in the night, which is the same day further west
	c.forward(12 * time.Hour)
	c.save("ann", d, "four")
	c.forward(2 * day)
	_, err := c.Night(t.Context())
	ok(t, err)
	before := fmt.Sprint(c.versions("ann", d))
	ok(t, c.DB().Save(t.Context(), func(ctx context.Context, tx *sqlitestore.Tx) error {
		_, err := c.Settings().General.Change(ctx, tx, "user", func(v *settingsapi.GeneralSettings) error { v.TimeZone = "America/New_York"; return nil })
		return err
	}))
	c.forward(2 * day)
	_, err = c.Night(t.Context())
	ok(t, err)
	if after := fmt.Sprint(c.versions("ann", d)); after != before {
		t.Errorf("in another zone there are\n%s\nand before\n%s", after, before)
	}
}
