//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

func TestMachine(t *testing.T) {
	h := newHome(t)
	one, two := h.machine("one"), h.machine("two")
	if one == two || h.machine("one") != one {
		t.Errorf("one = %d, two = %d, one again = %d: a machine has a number of its own, which stays", one, two, h.machine("one"))
	}
	for _, name := range []string{"", "a\nb", strings.Repeat("x", 129)} {
		_, err := h.Machine(t.Context(), name)
		refused(t, err, store.Invalid)
	}
}

func TestRegister(t *testing.T) {
	h := newHome(t)
	a, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "bob", Description: "builds", Paths: []string{"/workspace/x", "/workspace/y"}})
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
	again, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "bob", Description: "tests", Paths: []string{"/workspace/z"}})
	ok(t, err)
	if again.ID != a.ID || again.Description != "tests" || !slices.Equal(again.Paths, []string{"/workspace/z"}) || !again.Ends.Equal(h.now().Add(day)) {
		t.Errorf("the same session again: %+v", again)
	}
}

func TestRegister_refused(t *testing.T) {
	h := newHome(t)
	h.agent("bob")
	good := store.Details{Name: "eve", Description: "builds"}
	for name, c := range map[string]struct {
		change func(*store.Session, *store.Details)
		kind   store.Kind
	}{
		"user is never an agent's name": {func(_ *store.Session, d *store.Details) { d.Name = "user" }, store.Invalid},
		"a word of the commands":        {func(_ *store.Session, d *store.Details) { d.Name = "everyone" }, store.Invalid},
		"no name":                       {func(_ *store.Session, d *store.Details) { d.Name = "" }, store.Invalid},
		"a name of a helper":            {func(_ *store.Session, d *store.Details) { d.Name = "eve/scout" }, store.Invalid},
		"no description":                {func(_ *store.Session, d *store.Details) { d.Description = " " }, store.Invalid},
		"a long description":            {func(_ *store.Session, d *store.Details) { d.Description = strings.Repeat("é", 281) }, store.Invalid},
		"a description of two lines":    {func(_ *store.Session, d *store.Details) { d.Description = "a\nb" }, store.Invalid},
		"a path that is not whole":      {func(_ *store.Session, d *store.Details) { d.Paths = []string{"workspace/x"} }, store.Invalid},
		"a path with dots":              {func(_ *store.Session, d *store.Details) { d.Paths = []string{"/workspace/../x"} }, store.Invalid},
		"a long path":                   {func(_ *store.Session, d *store.Details) { d.Paths = []string{"/" + strings.Repeat("x", 1024)} }, store.Invalid},
		"no session":                    {func(s *store.Session, _ *store.Details) { s.ID = "" }, store.Invalid},
		"this session has a name":       {func(s *store.Session, _ *store.Details) { s.ID = "bob" }, store.Taken},
	} {
		t.Run(name, func(t *testing.T) {
			on, d := h.on("one", "s1"), good
			c.change(&on, &d)
			_, err := h.Register(t.Context(), on, d)
			refused(t, err, c.kind)
		})
	}
	if _, err := h.Register(t.Context(), h.on("one", "s1"), store.Details{Name: "eve", Description: strings.Repeat("é", 280)}); err != nil {
		t.Errorf("280 characters: %v", err)
	}
}

// "`register` with the same name from the same machine brings it back for three
// days; then others can use it. Another machine cannot have it before that."
func TestRegister_back(t *testing.T) {
	const name = "bob"
	details := store.Details{Name: name, Description: "is back", Paths: []string{"/workspace/new"}}
	for title, c := range map[string]struct {
		before  func(*home, int64)
		machine string
		back    bool // the same agent again; false: refused
		new     bool // another agent of that name
	}{
		"while it can be woken in another session":     {func(h *home, id int64) { ok(h.t, h.Reachable(h.t.Context(), id)); h.forward(time.Hour) }, "one", false, false},
		"heard in another session a moment ago":        {func(h *home, _ int64) { h.forward(10*time.Minute - time.Second) }, "one", false, false},
		"its session is gone, nothing wakes it":        {func(h *home, _ int64) { h.forward(10 * time.Minute) }, "one", true, false},
		"from another machine":                         {func(h *home, _ int64) { h.forward(time.Minute) }, "two", false, false},
		"after its end":                                {func(h *home, _ int64) { h.end() }, "one", true, false},
		"after its end, from another machine":          {func(h *home, _ int64) { h.end() }, "two", false, false},
		"almost three days after its end":              {func(h *home, _ int64) { h.end(); h.forward(3*day - time.Second) }, "one", true, false},
		"almost three days, from another machine":      {func(h *home, _ int64) { h.end(); h.forward(3*day - time.Second) }, "two", false, false},
		"three days after its end":                     {func(h *home, _ int64) { h.end(); h.forward(3 * day) }, "one", false, true},
		"three days after its end, from another":       {func(h *home, _ int64) { h.end(); h.forward(3 * day) }, "two", false, true},
		"three days after, with the server off before": {func(h *home, _ int64) { h.end(); h.forward(3 * day); h.stop(); h.open() }, "two", false, false},
	} {
		t.Run(title, func(t *testing.T) {
			h := newHome(t)
			first := h.agent(name, "/workspace/old")
			ok(t, h.Follow(t.Context(), first, store.Spot{Path: "/workspace/lib"}))
			c.before(h, first)
			a, err := h.Register(t.Context(), h.on(c.machine, "another"), details)
			if !c.back && !c.new {
				refused(t, err, store.Taken)
				return
			}
			ok(t, err)
			if (a.ID == first) != c.back {
				t.Errorf("agent %d, the first was %d, want the same: %t", a.ID, first, c.back)
			}
			if follows := slices.Equal(a.Follows, []string{"/workspace/lib"}); follows != c.back {
				t.Errorf("follows %q, want what it followed: %t", a.Follows, c.back)
			}
			if !slices.Equal(a.Paths, []string{"/workspace/new"}) || a.Description != "is back" || !a.Ended.IsZero() || !a.Ends.Equal(h.now().Add(day)) {
				t.Errorf("came back as %+v", a)
			}
			if me, err := h.Caller(t.Context(), h.on(c.machine, "another")); err != nil || me.ID != a.ID {
				t.Errorf("the new session is agent %d, %v, want %d", me.ID, err, a.ID)
			}
			_, err = h.Caller(t.Context(), h.on("one", name))
			if c.back {
				refused(t, err, store.NoName) // the session it had before has it no longer
			}
		})
	}
}

func TestRegister_anotherNameAfterTheEnd(t *testing.T) {
	h := newHome(t)
	first := h.agent("bob")
	h.end()
	a, err := h.Register(t.Context(), h.on("one", "bob"), store.Details{Name: "eve", Description: "builds"})
	if err != nil || a.ID == first {
		t.Errorf("agent %d, %v, want a new one: the name of this session has ended", a.ID, err)
	}
}

func TestSet(t *testing.T) {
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
	if a := set(store.Details{Paths: []string{"/workspace/y"}}); a.Description != "tests" || !slices.Equal(a.Paths, []string{"/workspace/y"}) {
		t.Errorf("new paths: %+v", a)
	}
	if a := set(store.Details{Paths: []string{}}); len(a.Paths) != 0 {
		t.Errorf("no paths: %+v", a)
	}
	for name, c := range map[string]struct {
		to   store.Details
		kind store.Kind
	}{
		"nothing":           {store.Details{}, store.Invalid},
		"a name in use":     {store.Details{Name: "eve"}, store.Taken},
		"no name of agents": {store.Details{Name: "user"}, store.Invalid},
	} {
		_, err := h.Set(t.Context(), bob, c.to)
		if refused(t, err, c.kind); t.Failed() {
			t.Log(name)
		}
	}
}

// R-10 and R-11: the old name leads on for a while, and nobody takes it then.
func TestSet_name(t *testing.T) {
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
	refused(t, take("bob"), store.Taken)
	_, err := h.Register(t.Context(), h.on("one", "bob"), store.Details{Name: "bob", Description: "is @rob now"})
	refused(t, err, store.Taken)
	rename("bob") // its own old name
	rename("rob")
	h.forward(day - time.Second)
	_, err = h.Caller(t.Context(), h.on("one", "bob"))
	ok(t, err)
	refused(t, take("bob"), store.Taken)
	h.forward(time.Second)
	if all, err := h.Who(t.Context(), store.Filter{Name: "bob"}); err != nil || len(all) != 0 {
		t.Errorf("a day later the old name leads to %v, %v, want nobody", names(all), err)
	}
	ok(t, take("bob"))
}
