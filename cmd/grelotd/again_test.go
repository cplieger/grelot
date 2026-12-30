//go:build linux

package main_test

import (
	"net/http"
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

// "What a call answers holds none of the words that were sent", so that the answer that is kept for a repeat holds no key.
func TestAnswers_holdNoWords(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")
	key := "ghp_" + "sentinel0123456789abcdefghijABCDEFGH"
	twice := func(path string, body any, field, of string) wire.Posted {
		t.Helper()
		var got answer
		for range 2 {
			var err error
			if got, err = ann.send(t.Context(), "POST", path, body, under("a"+field[:4])); err != nil || got.status >= 300 {
				t.Fatalf("%s: %d %v\n%s", path, got.status, err, got.body)
			}
			if strings.Contains(string(got.body), "sentinel") {
				t.Errorf("%s answers with what was sent: %s", path, got.body)
			}
		}
		p := read[wire.Posted](t, got.body)
		if p.Secret == nil || p.Secret.Field != field || string(p.Secret.Of) != of {
			t.Errorf("%s warns of %+v, want %s of a %s", path, p.Secret, field, of)
		}
		return p
	}
	p := twice("/api/items", wire.NewItem{Path: "/x", Title: "a plan", Task: true, Inside: wire.Parts{{Word: "a", Title: "one", Text: "text"}, {Word: "b", Title: wire.Line("with " + key), State: "open"}}}, "inside[1].title", "work")
	if p.Secret.Item != p.Parts[1].ID {
		t.Errorf("it stands in %d, and the warning is about %d", p.Parts[1].ID, p.Secret.Item)
	}
	for word, c := range map[string]struct{ state, blocked string }{"group": {"done", "all_finished"}, "single": {"dropped", ""}} {
		// "The advice asks the same rule as the command that it names."
		p := ann.post(wire.NewItem{Path: "/x", Title: "from elsewhere", Task: true, Inside: wire.Parts{
			{Word: wire.Mark(word), Title: wire.Line("with " + key), State: wire.PartState(c.state)}, {Word: "in it", In: map[string]wire.Mark{"group": "group"}[word], Title: "a task", State: "done"},
		}})
		if s := p.Secret; s == nil || string(s.State) != c.state || s.TakeBlocked != c.blocked || s.Item != p.Parts[0].ID {
			t.Errorf("%s: it warns of %+v", word, s)
		}
		if c.blocked != "" {
			ann.refused(c.blocked, "POST", itemPath(p.Parts[0].ID, "/take"), nil)
		} else {
			ask[wire.Posted](ann, "POST", itemPath(p.Parts[0].ID, "/take"), nil)
		}
	}
	twice(itemPath(p.Parts[1].ID, "/done"), wire.DoneItem{Result: wire.Line("in with " + key)}, "result", "work")
}

func TestPost_key(t *testing.T) {
	r := start(t, "")
	ann := r.register("ann")
	ask[wire.Posted](ann, "POST", "/api/items", wire.NewItem{Path: "/x", Title: "one"}, under("a"))
	ann.refused("idempotency_key_reused", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "two"}, under("a"))
	ann.refused("idempotency_key_required", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}, header{"Idempotency-Key", ""})
	ann.refused("idempotency_key_invalid", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t"}, header{"Idempotency-Key", "short"})
}

// A call that ends a name is known when it comes again: whoever has taken a name meanwhile keeps it.
func TestLeave_again(t *testing.T) {
	c := newCast(t)
	key := header{"Idempotency-Key", `"0123456789abcdef0123456789abcdef"`}
	leave := func() string {
		t.Helper()
		got, err := c.eve.send(t.Context(), "POST", "/api/me/leave", nil, key, header{"Wire-Version", wire.Version})
		if err != nil || got.status != http.StatusOK {
			t.Fatalf("%v %d\n%s", err, got.status, got.body)
		}
		return string(got.body)
	}
	first := leave()
	c.eve.register("eve")
	id := c.eve.post(wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true}).Item.ID
	if again := leave(); again != first {
		t.Errorf("sent again it says\n%s, want its first answer\n%s", again, first)
	}
	if owner := ask[wire.Shown](c.eve, "GET", itemPath(id, ""), nil).Item.Owner; owner != "eve" {
		t.Errorf("the plan belongs to %q, want eve, who is back", owner)
	}
}
