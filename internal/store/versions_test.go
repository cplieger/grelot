//go:build linux

package store_test

import (
	"bytes"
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
// day, in UTC; after 30 days nothing", and "a version by the user is not thinned out before they end".
func left(all []saving, now time.Time) (kept []saving) {
	older := all[:len(all)-1]
	for i, s := range older {
		day := s.at.Format(time.DateOnly)
		last := !slices.ContainsFunc(older[i+1:], func(o saving) bool { return o.at.Format(time.DateOnly) == day })
		if age := now.Sub(s.aside); age < 30*24*time.Hour && (age < 24*time.Hour || last || s.by == "user") {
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
	if got := c.versions("eve", d); len(got) != 0 {
		t.Errorf("after 40 days there are %+v", got)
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

// "They go with it when it ends": also with a document that the user answered with, of which their words stay.
func TestVersions_endWithIt(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	w := c.task("ann", atX)
	q := c.ask("ann", in(w), store.Ask{Who: []string{"user"}}).ID
	d := c.document("user", in(q), "v1").ID
	c.save("user", d, "v2")
	c.done("ann", q)
	c.done("ann", w)
	if gone := c.passes(14 * day); len(gone) != 1 {
		t.Fatalf("%v ended", gone)
	}
	if i := c.show("eve", d).Item; i.Text != "v2" || !i.Left || len(c.versions("eve", d)) != 0 {
		t.Errorf("left is %q, with %d versions", i.Text, len(c.versions("eve", d)))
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
	in := func(what string) bool { // the raw file, packed or not
		t.Helper()
		c.stop()
		defer c.open()
		data, err := os.ReadFile(filepath.Join(c.dir, "sqlite-live", "app.db"))
		ok(t, err)
		return bytes.Contains(data, []byte(what))
	}
	d := c.document("ann", atX, "the key is "+key).ID
	c.save("user", d, theirs)
	c.save("ann", d, "the key is not here")
	c.hand("user", d, "ann")
	if !in(key) { // a short text is packed as it is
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
	if in(key) {
		t.Error("it is still in the file")
	}
	if p = c.edit("user", store.Edit{Item: d, Forget: true}); len(c.versions("ann", d)) != 0 || p.Versions != 0 {
		t.Errorf("the user has deleted all, and there are %+v", c.versions("ann", d))
	}
	c.forward(day)
	_, err := c.Night(t.Context())
	if ok(t, err); in(theirs) {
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
