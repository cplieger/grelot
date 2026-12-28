//go:build linux

package main_test

import (
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// under is the header that makes a repeat of a call known.
func under(key string) header {
	return header{"Idempotency-Key", `"` + key + strings.Repeat("-", 30-len(key)) + `"`}
}

// "Another session with the same key gets its own": to httpwire a machine is one caller.
func TestPost_keyOfASession(t *testing.T) {
	r := start(t, "")
	ann, eve := r.register("ann"), r.register("eve")
	send := func(a agent) wire.Posted {
		return ask[wire.Posted](a, "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "said once", Text: "words"}, under("a"))
	}
	first := send(ann)
	if first.Item.Title != "" || first.Item.Text != "" || first.Status == nil || first.Status.Name != "ann" {
		t.Errorf("the answer that is kept is %+v: want how ann stands, and none of its words", first)
	}
	if again := send(ann); again.Item.ID != first.Item.ID {
		t.Errorf("a repeat is item %d, the first %d", again.Item.ID, first.Item.ID)
	}
	for who, other := range map[string]agent{"another session": eve, "its helper": ann.helper("scout")} {
		if p := send(other); p.Item.ID == first.Item.ID || p.Item.Author == "ann" {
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
