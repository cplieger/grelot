//go:build linux

package main_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// "Up to 500 parts", in one call: all of it or nothing, and the answer gives the number for each word.
func TestTree(t *testing.T) {
	c := newCast(t)
	text := strings.Repeat("a line of the plan\n", 1<<20/500/19)
	n := wire.NewItem{Path: "/workspace/x", Title: "the plan", Task: true}
	for i := range 500 {
		p := wire.Part{Word: wire.Mark(fmt.Sprint(i)), Title: "a task", Text: wire.Text(text), State: wire.PartOpen}
		if i > 0 {
			p.Needs = wire.Needs{{Part: wire.Mark(fmt.Sprint(i - 1))}}
		}
		n.Inside = append(n.Inside, p)
	}
	p := c.ann.post(n)
	if len(p.Parts) != 500 || p.Item.Count != 500 || p.Item.Open != 500 || p.Parts[7].Word != "7" {
		t.Fatalf("it has %d numbers for %d items", len(p.Parts), p.Item.Count)
	}
	if got := ask[wire.Shown](c.eve, "GET", itemPath(p.Parts[7].ID, ""), nil).Item; got.Text != text || got.Needs[0].Item != p.Parts[6].ID || got.State != wire.StateWaiting {
		t.Errorf("the eighth is %s, needs %+v and has %d bytes", got.State, got.Needs, len(got.Text))
	}
	n.Inside = append(n.Inside, wire.Part{Word: "one more", Title: "t"})
	field(t, c.ann.refused("invalid_body", "POST", "/api/items", n), "inside", "range")
	if got := c.ann.list("at", "/workspace/x"); got.Total != 1 {
		t.Errorf("%d are there, want the one plan", got.Total)
	}
}
