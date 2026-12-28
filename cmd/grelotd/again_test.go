//go:build linux

package main_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// under is the header that makes a repeat of a call known.
func under(key string) header {
	return header{"Idempotency-Key", `"` + key + strings.Repeat("-", 30-len(key)) + `"`}
}

// "The same post sent twice is stored once and answered with its number, also after a
// restart, and another session with the same key gets its own."
func TestPost_again(t *testing.T) {
	r := start(t, "")
	ann, eve := r.register("ann"), r.register("eve")
	posts := map[string]wire.NewItem{
		"post":  {To: wire.Names{"eve"}, Title: "said once", Text: "in private"},
		"reply": {Answers: ann.post(wire.NewItem{To: wire.Names{"eve"}}).Item.ID, Text: "said once more"},
	}
	first := map[string]answer{}
	send := func(a agent, name string) answer {
		t.Helper()
		got, err := a.send(t.Context(), "POST", "/api/items", posts[name], under(name))
		if err != nil || got.status != 201 {
			t.Fatalf("%s of %s: %d %v\n%s", name, a.session, got.status, err, got.body)
		}
		return got
	}
	same := func(when string) {
		t.Helper()
		for name := range posts {
			again := send(ann, name)
			if !bytes.Equal(again.body, first[name].body) || again.header.Get("Location") != first[name].header.Get("Location") {
				t.Errorf("%s, %s: the repeat got\n%s\nand the first\n%s", when, name, again.body, first[name].body)
			}
		}
		if got := ann.list("by", "ann").Total; got != 3 {
			t.Errorf("%s ann has posted %d items, want 3", when, got)
		}
	}
	for name := range posts {
		first[name] = send(ann, name)
		p := read[wire.Posted](t, first[name].body)
		if p.Item.Title != "" || p.Item.Text != "" || p.Status == nil || p.Status.Name != "ann" {
			t.Errorf("the answer that is kept is %s: want how ann stands, and none of its words", first[name].body)
		}
	}
	same("at once")
	r.stop()
	r = start(t, r.dir)
	ann.r, eve.r = r, r
	same("after a restart")
	if got := eve.reads(); len(got) != 3 {
		t.Errorf("eve finds %v, want three items", got)
	}

	for who, other := range map[string]agent{"another session": eve, "its helper": ann.helper("scout")} {
		p := read[wire.Posted](t, send(other, "reply").body)
		if mine := read[wire.Posted](t, first["reply"].body); p.Item.ID == mine.Item.ID || p.Item.Author == mine.Item.Author {
			t.Errorf("%s with the same key got item %d of %s", who, p.Item.ID, p.Item.Author)
		}
	}
}

func TestPost_key(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")
	ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{Path: "/x", Title: "one"}, under("a"))
	ann.refused("idempotency_key_reused", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "two"}, under("a"))
	ann.refused("idempotency_key_required", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}, header{"Idempotency-Key", ""})
	ann.refused("idempotency_key_invalid", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}, header{"Idempotency-Key", "short"})
}
