//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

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
			ok(t, h.Reachable(t.Context(), h.on("one", "bob")))
			h.forward(time.Hour)
			if ends(h) {
				t.Fatal("the name ended although a watcher ran")
			}
		}
		ok(t, h.Unreachable(t.Context(), h.on("one", "bob")))
		h.forward(day - time.Second)
		if ends(h) {
			t.Error("the day begins when the watcher stops")
		}
		h.forward(time.Second)
		if !ends(h) {
			t.Error("the name lasts longer than a day without its watcher")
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

// "Whoever loses its name loses its work and documents."
func TestEndNames_free(t *testing.T) {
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
	c := newCast(t)
	id := c.post("ann", toEve, "").Item
	text := "x"
	for name, call := range map[string]func() error{
		"Post":     func() error { _, err := c.Post(t.Context(), store.New{Where: atX, Title: "t"}); return err },
		"Reply":    func() error { _, err := c.Reply(t.Context(), store.Reply{To: id, Text: "x"}); return err },
		"Change":   func() error { _, err := c.Change(t.Context(), store.Edit{Item: id, Text: &text}); return err },
		"Drop":     func() error { _, err := c.Drop(t.Context(), rule.Who{}, id); return err },
		"Show":     func() error { _, err := c.Show(t.Context(), rule.Who{}, id, store.Part{}); return err },
		"At":       func() error { _, err := c.At(t.Context(), 0, "/", store.Page{}); return err },
		"With":     func() error { _, err := c.With(t.Context(), 0, "eve", store.Page{}); return err },
		"By":       func() error { _, err := c.By(t.Context(), 0, "eve", store.Page{}); return err },
		"Inbox":    func() error { _, err := c.Inbox(t.Context(), 0, plenty); return err },
		"Again":    func() error { _, err := c.Again(t.Context(), 0); return err },
		"Unread":   func() error { _, err := c.Unread(t.Context(), 0); return err },
		"Set":      func() error { _, err := c.Set(t.Context(), 0, store.Details{Description: "x"}); return err },
		"Follow":   func() error { return c.Follow(t.Context(), 0, store.Spot{Path: "/x"}) },
		"Unfollow": func() error { return c.Unfollow(t.Context(), 0, store.Spot{Path: "/x"}) },
	} {
		t.Run(name, func(t *testing.T) { refused(t, call(), store.NoName) })
	}
	if first := get[int64](c.home, "select min(id) from agents where id <> ?", rule.User); first <= rule.User || rule.User == 0 {
		t.Errorf("the user is %d and the first agent %d", rule.User, first)
	}
}

func TestCaller(t *testing.T) {
	h := newHome(t)
	bob := h.agent("bob")
	for name, on := range map[string]store.Session{
		"a session without a name":         h.on("one", "nobody"),
		"the same session on another host": h.on("two", "bob"),
		"another tool":                     {Machine: h.machine("one"), Tool: "codex", ID: "bob"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := h.Caller(t.Context(), on)
			refused(t, err, store.NoName)
		})
	}
	h.forward(time.Hour)
	me, err := h.Caller(t.Context(), h.on("one", "bob"))
	if err != nil || me.ID != bob || !me.Heard.Equal(h.now()) {
		t.Errorf("Caller() = %+v, %v, want bob, heard now", me, err)
	}
	h.end()
	_, err = h.Caller(t.Context(), h.on("one", "bob"))
	refused(t, err, store.NoName)
	if a := h.who("bob"); a.Ended.IsZero() {
		t.Error("a command brought the name back: only register does")
	}
	refused(t, h.Reachable(t.Context(), h.on("one", "bob")), store.NoName)
	if err := h.Reachable(t.Context(), h.on("one", "bob")); !strings.Contains(err.Error(), "`grelot register bob` brings it back until 2027-01-01 10:00 UTC") {
		t.Errorf("the refusal is %q, want the way back in it", err)
	}
	h.forward(3 * day)
	if err := h.Reachable(t.Context(), h.on("one", "bob")); strings.Contains(err.Error(), "brings it back") {
		t.Errorf("the refusal is %q, and nobody can come back to the name any more", err)
	}
}

// "Idle is who cannot be woken: no watcher runs ... since when."
func TestIdle(t *testing.T) {
	h := newHome(t)
	h.agent("bob")
	ok(t, h.Reachable(t.Context(), h.on("one", "bob")))
	if a := h.who("bob"); !a.Idle.IsZero() {
		t.Errorf("idle since %v, but a watcher runs", a.Idle)
	}
	stopped := h.forward(time.Hour)
	ok(t, h.Unreachable(t.Context(), h.on("one", "bob")))
	h.forward(time.Hour)
	ok(t, h.Unreachable(t.Context(), h.on("one", "bob")))
	_, err := h.Caller(t.Context(), h.on("one", "bob"))
	ok(t, err)
	if a := h.who("bob"); !a.Idle.Equal(stopped) {
		t.Errorf("idle since %v, want %v: a command does not make it wakeable", a.Idle, stopped)
	}
}
