//go:build linux

package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

func TestWho(t *testing.T) {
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
		want   []string
	}{
		"everybody, by name":                {store.Filter{}, []string{"above", "at", "below", "beside", "follower", "late"}},
		"on what lies at a path, all of it": {store.Filter{Path: "/workspace/x"}, []string{"above", "at", "below", "follower"}},
		"on this machine":                   {store.Filter{Machine: h.machine("two")}, []string{"beside", "follower"}},
		"both":                              {store.Filter{Machine: h.machine("one"), Path: "/workspace/x"}, []string{"above", "at", "below"}},
		"one by name":                       {store.Filter{Name: "at"}, []string{"at"}},
		"a name nobody has":                 {store.Filter{Name: "nobody"}, nil},
		"the user is no agent":              {store.Filter{Name: "user"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := h.Who(t.Context(), c.filter)
			ok(t, err)
			if !slices.Equal(names(got), c.want) {
				t.Errorf("Who() = %q, want %q", names(got), c.want)
			}
		})
	}
	h.forward(day - time.Hour)
	_, err := h.EndNames(t.Context())
	ok(t, err)
	all, err := h.Who(t.Context(), store.Filter{})
	if err != nil || !slices.Equal(names(all), []string{"late"}) {
		t.Errorf("Who() = %q, %v, want only who is there", names(all), err)
	}
	if a := h.who("at"); a.Ended.IsZero() || !slices.Equal(a.Paths, []string{"/workspace/x"}) {
		t.Errorf("asked for by name, one that has ended is %+v", a)
	}
}

func TestFollow_path(t *testing.T) {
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
