//go:build linux

package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func TestWho(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.agent("above", "/workspace")
	h.agent("at", "/workspace/x")
	h.agent("below", "/workspace/x/cmd")
	h.agentOn("two", "beside", "/workspace/xyz")
	follower := h.agentOn("two", "follower")
	ok(t, h.Follow(t.Context(), follower, store.Spot{Path: "/workspace/x"}))
	h.forward(time.Hour)
	h.agent("late")
	for name, c := range map[string]struct {
		filter store.Filter
		by     string
		want   []string
	}{
		"everybody, by name":                {store.Filter{}, "at", []string{"above", "at", "below", "beside", "follower", "late"}},
		"on what lies at a path, all of it": {store.Filter{Path: "/workspace/x"}, "at", []string{"above", "at", "below", "follower"}},
		"on this machine":                   {store.Filter{Here: true}, "follower", []string{"beside", "follower"}},
		"both":                              {store.Filter{Here: true, Path: "/workspace/x"}, "at", []string{"above", "at", "below"}},
		"one by name":                       {store.Filter{Name: "at"}, "at", []string{"at"}},
		"a name nobody has":                 {store.Filter{Name: "nobody"}, "at", nil},
		"the user is no agent":              {store.Filter{Name: "user"}, "at", nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := h.Who(t.Context(), h.who(c.by).ID, c.filter)
			ok(t, err)
			if !slices.Equal(names(got), c.want) {
				t.Errorf("Who() = %q, want %q", names(got), c.want)
			}
		})
	}
	h.forward(day - time.Hour)
	_, err := h.EndNames(t.Context())
	ok(t, err)
	all, err := h.Who(t.Context(), rule.User, store.Filter{})
	if err != nil || !slices.Equal(names(all), []string{"late"}) {
		t.Errorf("Who() = %q, %v, want only who is there", names(all), err)
	}
	if a := h.who("at"); a.Ended.IsZero() || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Errorf("asked for by name, one that has ended is %+v", a)
	}
}

// "`who` works without a name, and says which names have ended in the last three days."
func TestWho_nobody(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.work(c.post("ann", atX, "for all").Item.ID, "eve")
	c.work(c.post("ann", toEve, "private").Item.ID, "eve")
	all, err := c.Who(t.Context(), 0, store.Filter{Path: "/workspace/x"})
	if err != nil || !slices.Equal(names(all), []string{"follows", "follows-above", "works", "works-above", "works-below"}) {
		t.Errorf("Who() = %q, %v", names(all), err)
	}
	if all, err = c.Who(t.Context(), 0, store.Filter{Name: "eve"}); err != nil || len(all) != 1 || len(all[0].Work) != 1 || all[0].Here || all[0].SameEnvironment {
		t.Errorf("eve is %+v, %v, want what everybody can read", all, err)
	}
	c.end()
	for _, b := range []struct {
		after time.Duration
		want  int
	}{{0, 9}, {3*day - time.Second, 9}, {time.Second, 0}} {
		c.forward(b.after)
		if got, err := c.Waiting(t.Context()); err != nil || len(got) != b.want || b.want > 0 && got[0] != "ann" {
			t.Errorf("Waiting() = %q, %v, want %d", got, err, b.want)
		}
	}
}

func TestNothing(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.post("ann", atX, "")
	for path, want := range map[string]bool{"/": false, "/workspace": false, "/workspace/x": false, "/workspace/x/cmd": true, "/workspace/x0": true} {
		if got, err := c.Nothing(t.Context(), path); err != nil || got != want {
			t.Errorf("nothing at %s: %t, %v, want %t", path, got, err, want)
		}
	}
}

// "An item whose author is on another machine or in another working copy says so, as it was when it was written", and the
// answer to a post how many of those it goes to sit elsewhere.
func TestItem_elsewhere(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	id := map[string]int64{}
	register := func(machine, name, copied string) {
		t.Helper()
		d := store.Details{Name: name, Description: "works", Paths: []store.Place{{Path: "/workspace/x/cmd", Copy: copied}}}
		if copied == "" {
			d.Paths = nil
		}
		a, err := h.Register(t.Context(), h.on(machine, name), d)
		ok(t, err)
		id[name] = a.ID
	}
	register("one", "ann", "c1")
	register("one", "beside", "c1")
	register("one", "copy", "c2")
	register("one", "none", "")
	register("two", "far", "c3")
	p, err := h.Post(t.Context(), store.New{By: rule.Who{Agent: id["ann"]}, Where: store.Where{Everyone: true}, Title: "t", Inside: []store.Piece{{Word: "a", Title: "a part"}}})
	ok(t, err)
	if p.Away != 2 {
		t.Errorf("%d of those it goes to sit elsewhere, want copy and far", p.Away)
	}
	_, err = h.Set(t.Context(), id["ann"], store.Details{Paths: []store.Place{{Path: "/workspace/x", Copy: "c2"}}})
	ok(t, err)
	for name, want := range map[string]string{"ann": "", "beside": "", "none": "", "copy": "/workspace/x", "far": "one"} {
		in, err := h.Inbox(t.Context(), id[name], store.Most{Bytes: plenty})
		ok(t, err)
		s, err := h.Look(t.Context(), rule.Who{Agent: id[name]}, p.Item.ID, store.Part{})
		ok(t, err)
		if s.Item.Elsewhere != want || s.Inside[0].Elsewhere != want || name != "ann" && in.Entries[0].Item.Elsewhere != want {
			t.Errorf("for %s it was written at %q, and in its inbox so: %+v. Want %q", name, s.Item.Elsewhere, in.Entries, want)
		}
	}
	p, err = h.Post(t.Context(), store.New{By: rule.Who{Agent: rule.User}, Where: store.Where{Everyone: true}, Title: "t"})
	if s, lookErr := h.Look(t.Context(), rule.Who{Agent: id["far"]}, p.Item.ID, store.Part{}); err != nil || lookErr != nil || p.Away != 0 || s.Item.Elsewhere != "" {
		t.Errorf("the user sits nowhere: %d, %q, %v, %v", p.Away, s.Item.Elsewhere, err, lookErr)
	}
}

func TestFollow_path(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob := h.agent("bob", "/workspace/x")
	x := store.Spot{Path: "/workspace/x"}
	for range 2 {
		ok(t, h.Follow(t.Context(), bob, x))
	}
	if a := h.who("bob"); !slices.Equal(a.Follows, []string{"/workspace/x"}) || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Errorf("follows %q, works at %q", a.Follows, a.Paths)
	}
	ok(t, h.Unfollow(t.Context(), bob, x))
	if a := h.who("bob"); len(a.Follows) != 0 || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Errorf("follows %q, works at %q, want only the work: what one works on is heard anyway", a.Follows, a.Paths)
	}
	refused(t, h.Unfollow(t.Context(), bob, x), store.NotFollowed)
	refused(t, h.Follow(t.Context(), bob, store.Spot{Path: "x"}), store.Invalid)
	refused(t, h.Follow(t.Context(), bob, store.Spot{}), store.Invalid)
	refused(t, h.Follow(t.Context(), bob, store.Spot{Path: "/x", Item: 1}), store.Invalid)
	refused(t, h.Follow(t.Context(), bob, store.Spot{Item: 99}), store.NoItem)
}

// "The machine and working copy shown beside each name": what the one who asks has in
// common with each.
func TestWho_together(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	register := func(machine, name, environment string, places ...store.Place) int64 {
		t.Helper()
		a, err := h.Register(t.Context(), h.on(machine, name), store.Details{Name: name, Description: "works", Environment: environment, Paths: places})
		ok(t, err)
		return a.ID
	}
	x, y := store.Place{Path: "/workspace/x", Copy: "c1"}, store.Place{Path: "/workspace/y", Copy: "c2"}
	me := register("one", "me", "host", x, y)
	register("one", "beside", "host", x, store.Place{Path: "/workspace/x/cmd", Copy: "c1"}, store.Place{Path: "/workspace/y", Copy: "c3"})
	register("one", "in-a-container", "box", store.Place{Path: "/workspace/x", Copy: "c4"}, store.Place{Path: "/workspace/z"})
	register("one", "says-nothing", "")
	register("two", "far", "host", store.Place{Path: "/workspace/x", Copy: "c5"})
	all, err := h.Who(t.Context(), me, store.Filter{})
	ok(t, err)
	type common struct {
		here, environment bool
		copies            string
	}
	want := map[string]common{
		"me":             {true, true, "/workspace/x /workspace/y"},
		"beside":         {true, true, "/workspace/x /workspace/x/cmd"},
		"in-a-container": {true, false, ""},
		"says-nothing":   {true, false, ""},
		"far":            {false, false, ""},
	}
	for _, a := range all {
		if got := (common{a.Here, a.SameEnvironment, strings.Join(a.SameCopy, " ")}); got != want[a.Name] {
			t.Errorf("%s has %+v in common, want %+v", a.Name, got, want[a.Name])
		}
	}
	if a, err := h.Set(t.Context(), me, store.Details{Paths: []store.Place{{Path: "/workspace/x", Copy: "c4"}}}); err != nil || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Fatalf("Set() = %+v, %v", a, err)
	}
	if all, err = h.Who(t.Context(), me, store.Filter{Name: "in-a-container"}); err != nil || !slices.Equal(all[0].SameCopy, []string{"/workspace/x"}) {
		t.Errorf("in another copy now: %+v, %v", all, err)
	}
}

// R-19: "grelot detects a clash and refuses the second repo".
func TestRepository(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	in := func(path, copy, repository string) []store.Place {
		return []store.Place{{Path: path, Copy: copy, Repository: repository}}
	}
	first := h.agent("first")
	set := func(agent int64, at []store.Place) error {
		_, err := h.Set(t.Context(), agent, store.Details{Paths: at})
		return err
	}
	ok(t, set(first, in("/workspace/tools/cmd", "c1", "one.example/tools")))
	second := h.agentOn("two", "second")
	clash := store.Facts{Field: "paths[0]", Name: "first"}
	says(t, set(second, in("/workspace/tools", "c2", "two.example/tools")), store.RepositoryTaken, clash)
	if a := h.who("second"); len(a.Paths) != 0 {
		t.Errorf("the refused path is there: %q", a.Paths)
	}
	_, err := h.Register(t.Context(), h.on("two", "third"), store.Details{Name: "third", Description: "works", Paths: in("/workspace/tools/x", "c2", "two.example/tools")})
	says(t, err, store.RepositoryTaken, clash)
	ok(t, set(second, in("/workspace/tools", "c3", "one.example/tools")))        // another copy of the same
	ok(t, set(second, in("/workspace/tools-of-two", "c2", "two.example/tools"))) // under another name
	ok(t, set(first, in("/workspace/tools", "c1", "new.example/tools")))         // its own has moved
	says(t, set(second, in("/workspace/tools", "c3", "one.example/tools")), store.RepositoryTaken, clash)
	h.end()
	h.agentOn("two", "second")
	ok(t, set(second, in("/workspace/tools", "c2", "two.example/tools"))) // nobody is there any more
	twice := append(in("/workspace/new/a", "c1", "one.example/new"), store.Place{Path: "/workspace/other", Copy: "c2", Repository: "one.example/other"}, store.Place{Path: "/workspace/new", Copy: "c3", Repository: "two.example/new"})
	says(t, set(second, twice), store.RepositoryTaken, store.Facts{Field: "paths[2]"})
	twice[2].Repository = "one.example/new"
	ok(t, set(second, twice))
	twice[1].Repository, twice[1].Path = "two.example/tools", "/workspace/tools"
	ok(t, set(second, twice))
	third := h.agent("third")
	says(t, set(third, append(in("/workspace/tools", "c1", "three.example/tools"), twice...)), store.RepositoryTaken, store.Facts{Field: "paths[0]", Name: "second"})
	for name, b := range map[string]struct {
		at    []store.Place
		facts store.Facts
	}{
		"no repository lies there":  {in("/workspace", "c1", "one.example/x"), store.Facts{Field: "paths[0].repository", Problem: errcode.FieldUnknown}},
		"nor there":                 {in("/tmp/x", "c1", "one.example/x"), store.Facts{Field: "paths[0].repository", Problem: errcode.FieldUnknown}},
		"no copy of it":             {in("/workspace/x", "", "one.example/x"), store.Facts{Field: "paths[0].copy", Problem: errcode.FieldRequired}},
		"a copy that is too long":   {in("/workspace/x", strings.Repeat("c", 65), ""), store.Facts{Field: "paths[0].copy", Problem: errcode.FieldRange, Most: 64, Of: errcode.RangeCharacters}},
		"an address over two lines": {in("/workspace/x", "c1", "a\nb"), store.Facts{Field: "paths[0].repository", Problem: errcode.FieldMalformed}},
	} {
		t.Run(name, func(t *testing.T) { says(t, set(second, b.at), store.Invalid, b.facts) })
	}
}

// "the name this session's folder probably had": a new session is told whose session
// on its machine is gone, and where that worked.
func TestCaller_whoWasHere(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	had := func() []store.Had {
		t.Helper()
		_, err := h.Caller(t.Context(), h.on("one", "new"))
		refused(t, err, store.NotRegistered)
		if e, ok := errors.AsType[*store.Error](err); ok {
			return e.Had
		}
		return nil
	}
	_, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "old", Description: "works", Paths: []store.Place{{Path: "/workspace/x", Copy: "c1"}, {Path: "/workspace/x/cmd", Copy: "c1"}, {Path: "/workspace/y"}}})
	ok(t, err)
	h.agentOn("two", "far")
	_, err = h.Register(t.Context(), store.Session{Machine: h.machine("one"), Tool: "codex", ID: "s2"}, store.Details{Name: "other-tool", Description: "works"})
	ok(t, err)
	if got := had(); len(got) != 0 {
		t.Errorf("a moment after they were there: %+v, want none", got)
	}
	h.forward(time.Hour)
	h.agent("watched")
	h.forward(10 * time.Minute)
	ok(t, h.watched(h.on("one", "watched")))
	want := store.Had{Name: "old", Copies: []string{"c1"}}
	is := func(got []store.Had) bool {
		return len(got) == 1 && got[0].Name == want.Name && slices.Equal(got[0].Copies, want.Copies)
	}
	if got := had(); !is(got) {
		t.Errorf("an hour later: %+v, want %+v", got, want)
	}
	ok(t, h.Unreachable(t.Context(), h.on("one", "watched"), false))
	h.end()
	if got := had(); len(got) != 2 || got[0].Name != "watched" || !is(got[1:]) {
		t.Errorf("after both names have ended: %+v, want watched, which was there last, and %+v", got, want)
	}
	h.forward(3 * day)
	if got := had(); len(got) != 0 {
		t.Errorf("when nobody can come back: %+v, want none", got)
	}
}
