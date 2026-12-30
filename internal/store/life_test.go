//go:build linux

package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// end lets a day pass without a sign of life and ends the names.
func (h *home) end() []store.Gone {
	h.t.Helper()
	h.forward(day)
	gone, err := h.EndNames(h.t.Context())
	if err != nil || len(gone) == 0 {
		h.t.Fatalf("EndNames() = %v, %v, want somebody", gone, err)
	}
	return gone
}

// "24 hours without either end the name."
func TestEndNames(t *testing.T) {
	t.Parallel()
	ends := func(h *home) bool {
		h.t.Helper()
		gone, err := h.EndNames(h.t.Context())
		ok(h.t, err)
		return len(gone) > 0
	}
	t.Run("a day without a sign", func(t *testing.T) {
		h := newHome(t)
		h.agent("bob")
		h.forward(day - time.Second)
		if ends(h) {
			t.Error("the name ended before the day was over")
		}
		h.forward(time.Second)
		if !ends(h) {
			t.Error("the name lasts longer than a day")
		}
		if ends(h) {
			t.Error("the name ended twice")
		}
		if a := h.who("bob"); !a.Ended.Equal(h.now()) || !a.Ends.Equal(h.now().Add(3*day)) {
			t.Errorf("ended %v, can come back until %v", a.Ended, a.Ends)
		}
	})
	t.Run("everything it does is a sign", func(t *testing.T) {
		h := newHome(t)
		h.agent("bob")
		for range 5 {
			h.forward(day - time.Minute)
			_, err := h.Caller(t.Context(), h.on("one", "bob"))
			ok(t, err)
			if ends(h) {
				t.Fatal("the name ended although its agent was heard")
			}
		}
	})
	t.Run("a way to wake it is a sign", func(t *testing.T) {
		h := newHome(t)
		h.agent("bob")
		for range 72 {
			ok(t, h.watched(h.on("one", "bob")))
			h.forward(time.Hour)
			if ends(h) {
				t.Fatal("the name ended although a watcher ran")
			}
		}
		ok(t, h.Unreachable(t.Context(), h.on("one", "bob"), false))
		h.forward(day - time.Second)
		if ends(h) {
			t.Error("the day begins when the watcher stops")
		}
		h.forward(time.Second)
		if !ends(h) {
			t.Error("the name lasts longer than a day without its watcher")
		}
	})
	t.Run("a turn is not idle, and the day begins behind it", func(t *testing.T) {
		for name, c := range map[string]struct {
			over  func(*home, store.Session)
			lasts time.Duration
		}{
			"its tool broke down":   {func(*home, store.Session) {}, time.Hour},
			"it ended":              {func(h *home, on store.Session) { ok(h.t, h.Turn(h.t.Context(), on, false)) }, 50 * time.Minute},
			"the session has ended": {func(h *home, on store.Session) { ok(h.t, h.Unreachable(h.t.Context(), on, true)) }, 50 * time.Minute},
		} {
			t.Run(name, func(t *testing.T) {
				h := newHome(t)
				bob, on := h.agent("bob"), h.on("one", "bob")
				ok(t, h.Turn(t.Context(), on, true))
				h.forward(50 * time.Minute)
				c.over(h, on)
				h.forward(c.lasts - 50*time.Minute + day - time.Second)
				early, err := h.EndName(t.Context(), bob)
				ok(t, err)
				if early.Agent != 0 || ends(h) {
					t.Error("the name ended before it was idle for a day")
				}
				h.forward(time.Second)
				if !ends(h) {
					t.Error("the name lasts longer than a day behind the turn")
				}
			})
		}
	})
	t.Run("one that was heard after EndNames had looked", func(t *testing.T) {
		h := newHome(t)
		bob := h.agent("bob")
		h.forward(day)
		_, err := h.Caller(t.Context(), h.on("one", "bob"))
		ok(t, err)
		if gone, err := h.EndName(t.Context(), bob); err != nil || gone.Agent != 0 || !h.who("bob").Ended.IsZero() {
			t.Errorf("EndName() = %+v, %v, want nothing: bob was heard just now", gone, err)
		}
	})
	t.Run("the user's never does", func(t *testing.T) {
		h := newHome(t)
		h.forward(400 * day)
		if ends(h) {
			t.Error("the user's name ended")
		}
	})
}

// "What goes to everybody, or to the paths of an agent, while its name has ended, is in its inbox when it comes back."
func TestRegister_missedNothing(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	c.end()
	_, err := c.Register(t.Context(), c.on("one", "ann"), store.Details{Name: "ann"})
	ok(t, err)
	all, there := c.post("ann", store.Where{Everyone: true}, "").Item.ID, c.post("ann", atX, "").Item.ID
	c.forward(3*day - time.Second)
	for _, name := range []string{"works", "follows"} {
		if _, err := c.Register(t.Context(), c.on("one", name), store.Details{Name: name}); err != nil {
			t.Fatal(err)
		}
		if got := c.read(name).Entries; len(got) != 2 || got[0].Item.ID != all || got[1].Item.ID != there {
			t.Errorf("%s has %+v, want %d and %d", name, got, all, there)
		}
	}
	c.forward(2 * day)
	if p := c.post("ann", store.Where{Everyone: true}, ""); len(p.Missing) != 0 || slices.ContainsFunc(p.Woken, func(t store.Told) bool { return t.Name == "eve" }) {
		t.Errorf("one that cannot come back any more is told of: %+v", p)
	}
}

// "`grelot bye` ends one's name at once, and says which work becomes free by it. It is refused for nothing."
// leave gives what the last step of the save was told.
func (c *cast) leave(on store.Session) (g store.Gone, err error) {
	err = c.Leave(c.t.Context(), on, func(_ context.Context, _ *sqlitestore.Tx, got store.Gone) error { g = got; return nil })
	return g, err
}

func TestLeave(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	on := c.session("eve")
	ok(t, c.watched(on))
	ok(t, c.Turn(t.Context(), on, true))
	c.post("ann", toEve, "unread")
	unread := c.unread("eve").Waking + 1 // and the task that it is given
	task, document := c.work(c.post("eve", atX, "").Item.ID, "eve"), c.document("eve", atX, "").ID
	g, err := c.leave(on)
	ok(t, err)
	if g.Name != "eve" || !g.Until.Equal(c.now().Add(3*day)) || !slices.Equal(g.Free, []int64{task, document}) {
		t.Errorf("Leave() = %+v, want eve with %d and %d", g, task, document)
	}
	if a := c.who("eve"); !a.Ended.Equal(c.now()) || !a.Ends.Equal(g.Until) {
		t.Errorf("eve ended %v and can come back until %v", a.Ended, a.Ends)
	}
	c.take("ann", task)
	if g, err = c.leave(on); err != nil || g.Name != "" {
		t.Errorf("Leave() without a name = %+v, %v", g, err)
	}
	c.forward(day)
	a, err := c.Register(t.Context(), on, store.Details{Name: "eve"})
	if err != nil || a.ID != c.id["eve"] || c.unread("eve").Waking != unread {
		t.Errorf("back as %+v with %+v, %v", a, c.unread("eve"), err)
	}
}

// "Whoever loses its name loses its work and documents."
func TestEndNames_free(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob, eve := h.agent("bob"), h.agent("eve")
	at := h.now().UnixMilli()
	h.put(`insert into items(id, root, author, owner, path, title, text, state, begun_at, said_at, created_at) values(1, 1, ?1, ?2, '/workspace/x', 't', '', 'open', ?3, ?3, ?3)`, eve, bob, at)
	h.put(`insert into items(id, root, author, owner, path, title, text, state, finished_at, said_at, created_at) values(2, 2, ?1, ?2, '/workspace/x', 't', '', 'done', ?3, ?3, ?3)`, eve, bob, at)
	h.put(`insert into items(id, root, author, owner, path, title, text, document, said_at, created_at) values(3, 3, ?1, ?2, '/workspace/x', 't', '', 1, ?3, ?3)`, eve, bob, at)
	h.put(`insert into items(id, root, author, owner, path, title, text, state, said_at, created_at) values(4, 4, ?1, ?1, '/workspace/x', 't', '', 'open', ?2, ?2)`, eve, at)
	h.forward(time.Hour)
	_, err := h.Caller(t.Context(), h.on("one", "eve"))
	ok(t, err)
	h.forward(day - time.Hour)
	gone, err := h.EndNames(t.Context())
	ok(t, err)
	if len(gone) != 1 || gone[0].Name != "bob" || gone[0].Agent != bob || !slices.Equal(gone[0].Free, []int64{1, 3}) {
		t.Fatalf("EndNames() = %+v, want bob, and 1 and 3 free: its open work and its document, not what it finished", gone)
	}
	if owner := get[*int64](h, "select owner from items where id = 1"); owner != nil {
		t.Errorf("the work still belongs to %d", *owner)
	}
	if owner := get[*int64](h, "select owner from items where id = 2"); owner == nil || *owner != bob {
		t.Error("what bob finished keeps its owner")
	}
	if at := when(h, "select free_at from items where id = 1"); !at.Equal(h.now()) {
		t.Errorf("free since %v, want now", at)
	}
	if n := get[int64](h, "select count(*) from moves where what = 'free' and item in (1, 3) and who = ?", bob); n != 2 {
		t.Errorf("%d moves say that it is free, want 2", n)
	}
}

// 0 is nobody. A caller that forgets to say who acts is never taken for the user.
func TestNobody(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id := c.post("ann", toEve, "").Item.ID
	text := "x"
	for name, call := range map[string]func() error{
		"Post":     func() error { _, err := c.Post(t.Context(), store.New{Where: atX, Title: "t"}); return err },
		"Reply":    func() error { _, err := c.Reply(t.Context(), store.Reply{To: id, Text: "x"}); return err },
		"Change":   func() error { _, err := c.Change(t.Context(), store.Edit{Item: id, Text: &text}); return err },
		"Drop":     func() error { _, err := c.Drop(t.Context(), rule.Who{}, id, ""); return err },
		"Show":     func() error { _, err := c.Show(t.Context(), rule.Who{}, id, store.Part{}); return err },
		"At":       func() error { _, err := c.List(t.Context(), 0, store.Which{At: "/"}, store.Page{}); return err },
		"With":     func() error { _, err := c.List(t.Context(), 0, store.Which{With: "eve"}, store.Page{}); return err },
		"By":       func() error { _, err := c.List(t.Context(), 0, store.Which{By: "eve"}, store.Page{}); return err },
		"Inbox":    func() error { _, err := c.Inbox(t.Context(), 0, store.Most{Bytes: plenty}); return err },
		"Again":    func() error { _, err := c.Again(t.Context(), 0); return err },
		"Unread":   func() error { _, err := c.Unread(t.Context(), 0); return err },
		"Set":      func() error { _, err := c.Set(t.Context(), 0, store.Details{Description: "x"}); return err },
		"Follow":   func() error { return c.Follow(t.Context(), 0, store.Spot{Path: "/x"}) },
		"Unfollow": func() error { return c.Unfollow(t.Context(), 0, store.Spot{Path: "/x"}) },
	} {
		t.Run(name, func(t *testing.T) { refused(t, call(), store.NotRegistered) })
	}
	if first := get[int64](c.home, "select min(id) from agents where id <> ?", rule.User); first <= rule.User || rule.User == 0 {
		t.Errorf("the user is %d and the first agent %d", rule.User, first)
	}
}

func TestCaller(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	bob := h.agent("bob")
	for name, on := range map[string]store.Session{
		"a session without a name":         h.on("one", "nobody"),
		"the same session on another host": h.on("two", "bob"),
		"another tool":                     {Machine: h.machine("one"), Tool: "codex", ID: "bob"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.Caller(t.Context(), on)
			refused(t, err, store.NotRegistered)
		})
	}
	h.forward(time.Hour)
	me, err := h.Caller(t.Context(), h.on("one", "bob"))
	if err != nil || me.ID != bob || !me.Heard.Equal(h.now()) {
		t.Errorf("Caller() = %+v, %v, want bob, heard now", me, err)
	}
	h.end()
	_, err = h.Caller(t.Context(), h.on("one", "bob"))
	refused(t, err, store.NotRegistered)
	if a := h.who("bob"); a.Ended.IsZero() {
		t.Error("a command brought the name back: only register does")
	}
	ended := h.now()
	says(t, h.watched(h.on("one", "bob")), store.NotRegistered, store.Facts{Name: "bob", Ended: ended, Until: ended.Add(3 * day)})
	h.forward(3 * day)
	says(t, h.watched(h.on("one", "bob")), store.NotRegistered, store.Facts{Name: "bob", Ended: ended}) // too late to come back
}

// "Idle is who cannot be woken: no watcher runs ... since when."
func TestIdle(t *testing.T) {
	t.Parallel()
	h := newHome(t)
	h.agent("bob")
	ok(t, h.watched(h.on("one", "bob")))
	if a := h.who("bob"); !a.Idle.IsZero() {
		t.Errorf("idle since %v, but a watcher runs", a.Idle)
	}
	stopped := h.forward(time.Hour)
	ok(t, h.Unreachable(t.Context(), h.on("one", "bob"), false))
	h.forward(time.Hour)
	ok(t, h.Unreachable(t.Context(), h.on("one", "bob"), false))
	_, err := h.Caller(t.Context(), h.on("one", "bob"))
	ok(t, err)
	if a := h.who("bob"); !a.Idle.Equal(stopped) {
		t.Errorf("idle since %v, want %v: a command does not make it wakeable", a.Idle, stopped)
	}
}

// "Who works on a long turn is not idle, up to an hour: the end of the turn brings the
// message."
func TestTurn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		during func(*home, store.Session) // from the beginning of the turn on
		idle   time.Duration              // since when after the registration, below 0 for not at all
		free   time.Duration              // when another session can have the name, 0 for now
	}{
		"twelve minutes, without a watcher": {
			func(h *home, _ store.Session) { h.forward(12 * time.Minute) }, -1, time.Hour,
		},
		"its watcher went while it ran": {
			func(h *home, on store.Session) {
				ok(h.t, h.watched(on))
				h.forward(55 * time.Minute)
				ok(h.t, h.Unreachable(h.t.Context(), on, false))
				h.forward(2 * time.Minute)
			}, -1, 65 * time.Minute,
		},
		"an hour": {
			func(h *home, _ store.Session) { h.forward(time.Hour) }, 0, 0,
		},
		"it goes on": {
			func(h *home, on store.Session) {
				h.forward(50 * time.Minute)
				ok(h.t, h.Turn(h.t.Context(), on, true))
				h.forward(50 * time.Minute)
			}, -1, 110 * time.Minute,
		},
		"it has ended": {
			func(h *home, on store.Session) {
				h.forward(12 * time.Minute)
				ok(h.t, h.Turn(h.t.Context(), on, false))
			}, 0, 0,
		},
		"the session has": {
			func(h *home, on store.Session) {
				h.forward(12 * time.Minute)
				ok(h.t, h.Unreachable(h.t.Context(), on, true))
			}, 0, 0,
		},
		"the server was started again": {
			func(h *home, _ store.Session) {
				h.stop()
				h.forward(time.Minute)
				h.open()
				h.forward(30 * time.Minute)
			}, -1, time.Hour,
		},
		"a wake brought no reaction": {
			func(h *home, on store.Session) {
				_, err := h.Post(h.t.Context(), store.New{By: rule.Who{Agent: rule.User}, Where: store.Where{To: []string{"bob"}}, Title: "t"})
				ok(h.t, err)
				wake, err := h.Wake(h.t.Context(), on, false)
				ok(h.t, err)
				ok(h.t, h.NoReaction(h.t.Context(), on, wake))
				h.forward(12 * time.Minute)
			}, -1, time.Hour,
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHome(t)
			h.agent("bob")
			began, on := h.now(), h.on("one", "bob")
			ok(t, h.Turn(t.Context(), on, true))
			c.during(h, on)
			want := time.Time{}
			if c.idle >= 0 {
				want = began.Add(c.idle)
			}
			if a := h.who("bob"); !a.Idle.Equal(want) {
				t.Errorf("idle since %v, want %v", a.Idle, want)
			}
			_, err := h.Register(t.Context(), h.on("one", "another"), store.Details{Name: "bob"})
			if c.free == 0 {
				ok(t, err)
				if a := h.who("bob"); !a.Idle.Equal(h.now()) {
					t.Errorf("the one who has the name now is idle since %v, want now", a.Idle)
				}
				return
			}
			says(t, err, store.NameTaken, store.Facts{Name: "bob", Here: true, Seen: began, Free: began.Add(c.free)})
		})
	}
}
