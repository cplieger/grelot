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

func TestMachine(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	one, two := h.machine("one"), h.machine("two")
	if one == two || h.machine("one") != one {
		t.Errorf("one = %d, two = %d, one again = %d: a machine has a number of its own, which stays", one, two, h.machine("one"))
	}
	for _, name := range []string{"", "a\nb", strings.Repeat("x", 129)} {
		_, err := h.Machine(t.Context(), "a key", name, keys())
		refused(t, err, store.Invalid)
	}
}

// "A new key takes over the machine of its label, once the key that machine had is gone": of several the one whose agents were heard
// last, and without regard to capitals. One whose key is there still has that label only until its next call: the key was renamed.
func TestMachine_newKey(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	is := func(key, name string, want int64, there ...string) {
		t.Helper()
		if id, err := h.Machine(t.Context(), key, name, keys(there...)); err != nil || id != want {
			t.Errorf("%s of %q is machine %d, %v, want %d", key, name, id, err, want)
		}
	}
	one := h.machine("one")
	is("a second key", "one", one+1, "key of one", "a second key")
	_, err := h.Register(t.Context(), store.Session{Machine: one + 1, Tool: "claude", ID: "s"}, store.Details{Name: "zoe", Description: "works"})
	ok(t, err)
	h.forward(time.Minute)
	h.agentOn("one", "ann")
	is("a third key", "One", one, "a third key")
	if id, err := h.Machine(t.Context(), "a fourth key", "two", keys()); err != nil || id <= one+1 {
		t.Errorf("another label is machine %d, %v", id, err)
	}
	is("a fifth key", "one", one, "a fourth key")
	is("a second key", "one", one+1)
	is("a fifth key", "one", one)
	if _, err := h.Machine(t.Context(), "a sixth key", "one", func(context.Context) ([]string, error) { return nil, errors.New("closed") }); err == nil {
		t.Error("nobody knows which keys there are, and it takes a machine over")
	}
}

func TestRegister(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.forward(time.Hour) // who is there from the start counts as watched for a while
	a, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "bob", Description: "builds", Paths: at("/workspace/x", "/workspace/y")})
	ok(t, err)
	if a.Name != "bob" || a.Description != "builds" || a.Machine != "one" || a.Tool != "claude" || !slices.Equal(a.Paths, []string{"/workspace/x", "/workspace/y"}) {
		t.Errorf("registered as %+v", a)
	}
	if !a.Idle.Equal(h.now()) {
		t.Errorf("idle since %v, want now: no watcher runs yet", a.Idle)
	}
	if want := h.now().Add(day); !a.Ends.Equal(want) {
		t.Errorf("the name ends %v, want %v", a.Ends, want)
	}

	h.forward(time.Hour)
	again, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "bob", Description: "tests", Paths: at("/workspace/z")})
	ok(t, err)
	if again.ID != a.ID || again.Description != "tests" || !slices.Equal(again.Paths, []string{"/workspace/z"}) || !again.Ends.Equal(h.now().Add(day)) {
		t.Errorf("the same session again: %+v", again)
	}
}

func TestRegister_refused(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.agent("bob")
	good := store.Details{Name: "eve", Description: "builds"}
	for name, c := range map[string]struct {
		change func(*store.Session, *store.Details)
		code   errcode.Code
		facts  store.Facts
	}{
		"user is never an agent's name": {func(_ *store.Session, d *store.Details) { d.Name = "user" }, store.Invalid, store.Facts{Field: "name", Problem: errcode.FieldMalformed}},
		"a word of the commands":        {func(_ *store.Session, d *store.Details) { d.Name = "everyone" }, store.Invalid, store.Facts{Field: "name", Problem: errcode.FieldMalformed}},
		"no name":                       {func(_ *store.Session, d *store.Details) { d.Name = "" }, store.Invalid, store.Facts{Field: "name", Problem: errcode.FieldMalformed}},
		"a name of a helper":            {func(_ *store.Session, d *store.Details) { d.Name = "eve/scout" }, store.Invalid, store.Facts{Field: "name", Problem: errcode.FieldMalformed}},
		"no description":                {func(_ *store.Session, d *store.Details) { d.Description = "" }, store.Invalid, store.Facts{Field: "description", Problem: errcode.FieldRequired}},
		"an empty description":          {func(_ *store.Session, d *store.Details) { d.Description = " " }, store.Invalid, store.Facts{Field: "description", Problem: errcode.FieldRequired}},
		"a long description":            {func(_ *store.Session, d *store.Details) { d.Description = strings.Repeat("é", 281) }, store.Invalid, store.Facts{Field: "description", Problem: errcode.FieldRange, Most: 280, Of: errcode.RangeCharacters}},
		"a description of two lines":    {func(_ *store.Session, d *store.Details) { d.Description = "a\nb" }, store.Invalid, store.Facts{Field: "description", Problem: errcode.FieldMalformed}},
		"a path that is not whole":      {func(_ *store.Session, d *store.Details) { d.Paths = at("workspace/x") }, store.Invalid, store.Facts{Field: "paths[0].path", Problem: errcode.FieldMalformed}},
		"a path with dots":              {func(_ *store.Session, d *store.Details) { d.Paths = at("/workspace/../x") }, store.Invalid, store.Facts{Field: "paths[0].path", Problem: errcode.FieldMalformed}},
		"a long path":                   {func(_ *store.Session, d *store.Details) { d.Paths = at("/" + strings.Repeat("x", 1024)) }, store.Invalid, store.Facts{Field: "paths[0].path", Problem: errcode.FieldRange, Most: 1024, Of: errcode.RangeBytes}},
		"no session":                    {func(s *store.Session, _ *store.Details) { s.ID = "" }, store.Invalid, store.Facts{Field: "session", Problem: errcode.FieldMalformed}},
		"this session has a name":       {func(s *store.Session, _ *store.Details) { s.ID = "bob" }, store.HasName, store.Facts{Name: "bob"}},
	} {
		t.Run(name, func(t *testing.T) {
			on, d := h.on("one", "s1"), good
			c.change(&on, &d)
			_, err := h.Register(t.Context(), on, d)
			says(t, err, c.code, c.facts)
		})
	}
	if _, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "eve", Description: strings.Repeat("é", 280)}); err != nil {
		t.Errorf("280 characters: %v", err)
	}
}

// "`register` with the same name from the same machine brings it back for three
// days; then others can use it. Another machine cannot have it before that."
func TestRegister_back(t *testing.T) {
	t.Parallel()
	const name = "bob"
	details := store.Details{Name: name, Description: "is back", Paths: at("/workspace/new")}
	start := newClock().at
	here := func(free time.Duration) store.Facts {
		f := store.Facts{Name: name, Here: true, Seen: start}
		if free != 0 {
			f.Free = start.Add(free)
		}
		return f
	}
	for title, c := range map[string]struct {
		before  func(*home, int64)
		machine string
		code    errcode.Code // of the refusal, none when it comes back
		says    store.Facts
		new     bool // another agent of that name
	}{
		"while it can be woken in another session": {
			func(h *home, _ int64) { ok(h.t, h.watched(h.on("one", "bob"))); h.forward(time.Hour) }, "one", store.NameTaken, here(0), false,
		},
		"heard in another session a moment ago": {
			func(h *home, _ int64) { h.forward(10*time.Minute - time.Second) }, "one", store.NameTaken, here(10 * time.Minute), false,
		},
		"its watcher stopped a moment ago": {
			func(h *home, _ int64) {
				ok(h.t, h.watched(h.on("one", "bob")))
				h.forward(5 * time.Hour)
				ok(h.t, h.Unreachable(h.t.Context(), h.on("one", "bob"), false))
				h.forward(10*time.Minute - time.Second)
			}, "one", store.NameTaken, here(5*time.Hour + 10*time.Minute), false,
		},
		"its watcher stopped ten minutes ago": {
			func(h *home, _ int64) {
				ok(h.t, h.watched(h.on("one", "bob")))
				h.forward(5 * time.Hour)
				ok(h.t, h.Unreachable(h.t.Context(), h.on("one", "bob"), false))
				h.forward(10 * time.Minute)
			}, "one", "", store.Facts{}, false,
		},
		"the server started a moment ago": {
			func(h *home, _ int64) {
				h.stop()
				h.forward(5 * time.Hour)
				h.open()
				h.forward(10*time.Minute - time.Second)
			},
			"one", store.NameTaken, here(5*time.Hour + 10*time.Minute), false,
		},
		"its session is silent, nothing wakes it": {func(h *home, _ int64) { h.forward(10 * time.Minute) }, "one", "", store.Facts{}, false},
		"that, from another machine":              {func(h *home, _ int64) { h.forward(10 * time.Minute) }, "two", store.NameTaken, store.Facts{Name: name, Seen: start}, false},
		"after its end":                           {func(h *home, _ int64) { h.end() }, "one", "", store.Facts{}, false},
		"after its end, from another machine": {
			func(h *home, _ int64) { h.end() }, "two", store.NameWaits, store.Facts{Until: start.Add(4 * day)}, false,
		},
		"almost three days after its end":        {func(h *home, _ int64) { h.end(); h.forward(3*day - time.Second) }, "one", "", store.Facts{}, false},
		"almost three days, from another":        {func(h *home, _ int64) { h.end(); h.forward(3*day - time.Second) }, "two", store.NameWaits, store.Facts{Until: start.Add(4 * day)}, false},
		"three days after its end":               {func(h *home, _ int64) { h.end(); h.forward(3 * day) }, "one", "", store.Facts{}, true},
		"three days after its end, from another": {func(h *home, _ int64) { h.end(); h.forward(3 * day) }, "two", "", store.Facts{}, true},
		"three days, all of them with the server off": {
			func(h *home, _ int64) { h.end(); h.stop(); h.forward(3 * day); h.open() }, "two", store.NameWaits, store.Facts{Until: start.Add(7 * day)}, false,
		},
	} {
		t.Run(title, func(t *testing.T) {
			h := newHome(t)
			first := h.agent(name, "/workspace/old")
			ok(t, h.Follow(t.Context(), first, store.Spot{Path: "/workspace/lib"}))
			c.before(h, first)
			a, err := h.Register(t.Context(), h.on(c.machine, "another"), details)
			if c.code != "" {
				says(t, err, c.code, c.says)
				return
			}
			ok(t, err)
			if (a.ID == first) == c.new {
				t.Errorf("agent %d, the first was %d, want another one: %t", a.ID, first, c.new)
			}
			if follows := slices.Equal(a.Follows, []string{"/workspace/lib"}); follows == c.new {
				t.Errorf("follows %q, want what it followed, but for a new agent: %t", a.Follows, c.new)
			}
			if !slices.Equal(a.Paths, []string{"/workspace/new"}) || a.Description != "is back" || !a.Ended.IsZero() || !a.Ends.Equal(h.now().Add(day)) || !a.Idle.Equal(h.now()) {
				t.Errorf("came back as %+v", a)
			}
			if me, err := h.Caller(t.Context(), h.on(c.machine, "another")); err != nil || me.ID != a.ID {
				t.Errorf("the new session is agent %d, %v, want %d", me.ID, err, a.ID)
			}
			_, err = h.Caller(t.Context(), h.on("one", name))
			if !c.new {
				says(t, err, store.TakenOver, store.Facts{Name: name, Taken: h.now()}) // the session it had before has it no longer
			}
		})
	}
}

// "`grelot register bob` brings it back": just as the refusal says it, and with all
// that waited.
func TestRegister_onlyTheName(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]func(*home){
		"after its end":     func(h *home) { h.end() },
		"while it is there": func(h *home) { h.forward(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			bob := h.agent("bob", "/workspace/x")
			ok(t, h.Follow(t.Context(), bob, store.Spot{Path: "/workspace/lib"}))
			described := h.now()
			before(h)
			a, err := h.Register(t.Context(), h.on("one", "bob"), store.Details{Name: "bob"})
			ok(t, err)
			if a.ID != bob || a.Description != "works" || !a.Described.Equal(described) || !slices.Equal(a.Paths, []string{"/workspace/x"}) || !slices.Equal(a.Follows, []string{"/workspace/lib"}) {
				t.Errorf("it is back as %+v, want what it had", a)
			}
			for range 5 { // for good, not only for the rest of the days it waited
				h.forward(day - time.Minute)
				_, err = h.Caller(t.Context(), h.on("one", "bob"))
				ok(t, err)
			}
			if a := h.who("bob"); a.ID != bob {
				t.Errorf("days later the name leads to agent %d, want %d", a.ID, bob)
			}
			_, err = h.Register(t.Context(), h.on("two", "thief"), store.Details{Name: "bob", Description: "new"})
			refused(t, err, store.NameTaken)
		})
	}
}

func TestRegister_anotherNameAfterTheEnd(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	first := h.agent("bob")
	h.end()
	a, err := h.Register(t.Context(), h.on("one", "bob"), store.Details{Name: "eve", Description: "builds"})
	if err != nil || a.ID == first {
		t.Errorf("agent %d, %v, want a new one: the name of this session has ended", a.ID, err)
	}
}

func TestSet(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob := h.agent("bob", "/workspace/x")
	h.agent("eve")
	set := func(d store.Details) store.Agent {
		t.Helper()
		a, err := h.Set(t.Context(), bob, d)
		ok(t, err)
		return a
	}
	h.forward(time.Hour)
	if a := set(store.Details{Description: "tests"}); a.Description != "tests" || !a.Described.Equal(h.now()) || a.Name != "bob" || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Errorf("a new description: %+v", a)
	}
	if a := set(store.Details{Paths: at("/workspace/y")}); a.Description != "tests" || !slices.Equal(a.Paths, []string{"/workspace/y"}) {
		t.Errorf("new paths: %+v", a)
	}
	said := h.now()
	h.forward(time.Hour)
	if a := set(store.Details{Name: "rob"}); !a.Described.Equal(said) {
		t.Errorf("described %v, want %v: a new name says nothing about what it does", a.Described, said)
	}
	if a := set(store.Details{Paths: at()}); len(a.Paths) != 0 {
		t.Errorf("no paths: %+v", a)
	}
	for name, c := range map[string]struct {
		to   store.Details
		code errcode.Code
	}{
		"nothing":           {store.Details{}, store.Invalid},
		"a name in use":     {store.Details{Name: "eve"}, store.NameTaken},
		"no name of agents": {store.Details{Name: "user"}, store.Invalid},
	} {
		_, err := h.Set(t.Context(), bob, c.to)
		if refused(t, err, c.code); t.Failed() {
			t.Log(name)
		}
	}
}

// R-10 and R-11: the old name leads on for a while, and nobody takes it then.
func TestSet_name(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob := h.agent("bob")
	rename := func(to string) {
		t.Helper()
		a, err := h.Set(t.Context(), bob, store.Details{Name: to})
		if err != nil || a.Name != to || a.ID != bob {
			t.Fatalf("Set(%q) = %+v, %v", to, a, err)
		}
	}
	take := func(name string) error {
		_, err := h.Register(t.Context(), h.on("one", "other"), store.Details{Name: name, Description: "new"})
		return err
	}
	rename("rob")
	if a := h.who("bob"); a.ID != bob || a.Name != "rob" {
		t.Errorf("the old name leads to %+v, want rob", a)
	}
	h.forward(11 * time.Minute) // nothing but the old name holds the other back
	renamed := newClock().at
	says(t, take("bob"), store.NameTaken, store.Facts{Name: "rob", Here: true, Seen: renamed, Free: renamed.Add(day)})
	_, err := h.Register(t.Context(), h.on("one", "bob"), store.Details{Name: "bob", Description: "is @rob now"})
	says(t, err, store.HasName, store.Facts{Name: "rob"})
	rename("bob") // its own old name
	rename("rob")
	h.forward(day - time.Second)
	_, err = h.Caller(t.Context(), h.on("one", "bob"))
	ok(t, err)
	refused(t, take("bob"), store.NameTaken)
	h.forward(time.Second)
	if all, err := h.Who(t.Context(), rule.User, store.Filter{Name: "bob"}); err != nil || len(all) != 0 {
		t.Errorf("a day later the old name leads to %v, %v, want nobody", names(all), err)
	}
	ok(t, take("bob"))
}

// "After a change of name the old one leads to its agent for a day, and nobody else
// gets it in that time": each of them, also when it changes twice in a day.
func TestSet_nameTwice(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	rename := func(to string) {
		t.Helper()
		_, err := c.Set(t.Context(), c.id["eve"], store.Details{Name: to})
		ok(t, err)
	}
	leads := func(name, to string) {
		t.Helper()
		p, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: store.Where{To: []string{name}}, Title: "for you alone"})
		if err != nil || len(p.Woken) != 1 || p.Woken[0].Agent != c.id["eve"] || p.Woken[0].Name != to {
			t.Errorf("a message to @%s goes to %+v, %v, want @%s", name, p.Woken, err, to)
		}
	}
	take := func(name string) error {
		_, err := c.Register(t.Context(), c.on("one", "thief"), store.Details{Name: name, Description: "new"})
		return err
	}
	rename("eva")
	c.forward(12 * time.Hour)
	c.heard("ann", "eve")
	rename("evi")
	leads("eve", "evi")
	leads("eva", "evi")
	refused(t, take("eve"), store.NameTaken)
	refused(t, take("eva"), store.NameTaken)
	rename("eve") // back to its first name
	leads("evi", "eve")
	leads("eva", "eve")
	c.forward(12 * time.Hour)
	c.heard("ann", "eve")
	leads("eva", "eve")
	refused(t, take("evi"), store.NameTaken)
	refused(t, take("eve"), store.NameTaken)
	c.forward(12 * time.Hour)
	ok(t, take("eva"))
}
