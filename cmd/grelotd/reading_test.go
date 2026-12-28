//go:build linux

package main_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/grelot/internal/wire"
)

// "Who can read: what is sent to certain agents ... can be read by its author, those
// receivers and the user, with everything inside it, on every way." Each call that can
// show an item has its line here.
func TestWhoCanRead(t *testing.T) {
	c := newCast(t)
	const word = "zebra"
	root := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Title: word + " title", Text: word + " text"}).Item
	inside := c.eve.post(wire.NewItem{In: root.ID, Title: word + " part"}).Item
	answer := c.ann.post(wire.NewItem{Answers: inside.ID, Text: "@joe @far " + word})
	if !slices.Equal(answer.CannotRead, []string{"joe", "far"}) {
		t.Errorf("named in it, and cannot read it: %+v", answer)
	}
	document := c.ann.post(wire.NewItem{In: root.ID, Title: word + " plan", Text: word, Document: true}).Item
	items := []wire.Number{root.ID, inside.ID, answer.Item.ID, document.ID}
	ask[wire.Following](c.eve, "POST", "/api/follows/add", wire.Spot{Item: inside.ID})

	lists := map[string]string{
		"at every path": "/api/items?at=/", "found at every path": "/api/items?at=/&find=" + word,
		"sent to eve": "/api/items?with=eve", "found with eve": "/api/items?with=eve&find=" + word,
		"written by ann": "/api/items?by=ann", "found by ann": "/api/items?by=ann&find=" + word, "written by eve": "/api/items?by=eve",
		"new": "/api/inbox", "new, a second time": "/api/inbox?again=true", "the agents": "/api/agents", "eve": "/api/agents?name=eve",
	}
	for name, path := range lists {
		for _, stranger := range []agent{c.joe, c.far, c.joe.helper("eve")} {
			if strings.Contains(path, "inbox") && stranger.as != "" {
				continue
			}
			answer, err := stranger.send(t.Context(), "GET", path, nil)
			got := answer.body
			if err != nil || strings.Contains(string(got), word) || strings.Contains(string(got), `"item":`) {
				t.Errorf("%s, for %s: %v\n%s", name, stranger.session, err, got)
			}
			var l struct {
				Items []json.RawMessage `json:"items"`
				Total int               `json:"total"`
			}
			if err := json.Unmarshal(got, &l); err != nil || strings.Contains(path, "/items") && (l.Total != 0 || len(l.Items) != 0) {
				t.Errorf("%s, for %s: it says that there are %d, %v", name, stranger.session, l.Total, err)
			}
		}
	}
	own := c.joe.post(wire.NewItem{Path: "/elsewhere", Title: "of joe"})
	change := wire.ChangeItem{Text: new(wire.Text("x"))}
	for name, call := range map[string]func(wire.Number) refusal{
		"opened":    func(id wire.Number) refusal { return c.joe.refused("no_item", "GET", itemPath(id, ""), nil) },
		"looked at": func(id wire.Number) refusal { return c.joe.refused("no_item", "GET", itemPath(id, ""), nil, passive) },
		"changed": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "PUT", itemPath(id, ""), change, ifMatch("1"))
		},
		"taken back": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "POST", itemPath(id, "/drop"), wire.DropItem{})
		},
		"taken": func(id wire.Number) refusal { return c.joe.refused("no_item", "POST", itemPath(id, "/take"), nil) },
		"given": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "POST", itemPath(id, "/give"), wire.GiveItem{To: "joe"})
		},
		"moved": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "PUT", itemPath(id, ""), wire.ChangeItem{Path: "/workspace/x"}, ifMatch("1"))
		},
		"made the place of another": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "PUT", itemPath(own.Item.ID, ""), wire.ChangeItem{In: id}, ifMatch(own.Tag))
		},
		"put into": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "POST", "/api/items", wire.NewItem{In: id, Title: "x"})
		},
		"answered": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "POST", "/api/items", wire.NewItem{Answers: id, Text: "x"})
		},
		"followed": func(id wire.Number) refusal {
			return c.joe.refused("no_item", "POST", "/api/follows/add", wire.Spot{Item: id})
		},
	} {
		none := call(999)
		for _, id := range items {
			hidden := call(id)
			hidden.RequestID, none.RequestID = "", ""
			if hidden.Code != none.Code || hidden.status != none.status || hidden.Message != none.Message || hidden.Remediation != none.Remediation || len(hidden.Detail) != 0 || !slices.Equal(hidden.Fields, none.Fields) {
				t.Errorf("%s: %+v tells that there is an item %d, for none it says %+v", name, hidden, id, none)
			}
		}
	}

	if got := c.eve.list("with", "eve", "find", word); !slices.Equal(ids(got.Items), []wire.Number{document.ID, answer.Item.ID, inside.ID, root.ID}) {
		t.Errorf("eve finds %v", ids(got.Items))
	}
	if got := ask[wire.Shown](c.eve, "GET", itemPath(root.ID, ""), nil); !slices.Equal(ids(got.Inside), items[1:]) {
		t.Errorf("eve opens it and sees %v", ids(got.Inside))
	}
	if got := c.eve.reads(); !slices.Equal(got, []wire.Number{root.ID, answer.Item.ID, document.ID}) {
		t.Errorf("eve has %v", got)
	}
}

var passive = header{"Wire-Passive", "?1"}
