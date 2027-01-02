//go:build linux

package main_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/people/peopletest"
	"github.com/cplieger/grelot/internal/server"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// cast is a server with some agents.
type cast struct {
	*running
	ann, eve, joe, far agent
}

func newCast(t *testing.T) cast {
	t.Helper()
	r := start(t, "")
	return cast{
		running: r, ann: r.register("ann"), eve: r.register("eve", "/workspace/x"), joe: r.register("joe"),
		far: r.on("two", "far").register("far"),
	}
}

// calls are the calls of the table, each with one that works and one that is refused for
// a reason of its own.
var calls = map[string]struct{ works, refused func(*testing.T, cast) }{
	"agents.register": {
		func(t *testing.T, c cast) {
			got := ask[wire.Me](c.on("two", "new"), "POST", "/api/register", wire.Register{
				Name: "new", Description: "builds", Environment: "host", Paths: wire.Places{{Path: "/workspace/x", Copy: "c1", Repository: "r1"}},
			})
			a := got.Agent
			if a.Name != "new" || a.Description != "builds" || a.Machine != "two" || a.Tool != "claude" || !slices.Equal(a.Paths, []string{"/workspace/x"}) || a.IdleSince == nil || a.RegisteredAt.IsZero() {
				t.Errorf("registered as %+v", a)
			}
			if s := got.Status; s == nil || s.Name != "new" || s.New != 0 || s.IdleSince == nil || !s.IdleSince.Equal(*a.IdleSince) {
				t.Errorf("it stands so: %+v", s)
			}
		},
		func(t *testing.T, c cast) {
			taken := c.on("two", "new").refused("name_taken", "POST", "/api/register", wire.Register{Name: "ann", Description: "x"})
			if f := taken.facts; f.Name != "ann" || f.Here || f.SeenAt == nil || f.FreeAt != nil || taken.status != http.StatusConflict {
				t.Errorf("the name of one on another machine: %+v", taken)
			}
			if f := c.on("one", "new").refused("name_taken", "POST", "/api/register", wire.Register{Name: "ann"}).facts; !f.Here || f.FreeAt == nil {
				t.Errorf("the name of another session here: %+v", f)
			}
			if f := c.ann.refused("has_name", "POST", "/api/register", wire.Register{Name: "bob", Description: "x"}).facts; f.Name != "ann" {
				t.Errorf("a session with a name: %+v", f)
			}
			field(t, c.on("one", "new").refused("invalid_body", "POST", "/api/register", wire.Register{Name: "bob"}), "description", "required")
			field(t, c.on("one", "new").refused("invalid_body", "POST", "/api/register", wire.Register{Name: "user", Description: "x"}), "name", "malformed")
			field(t, c.on("one", "new").refused("invalid_body", "POST", "/api/register", wire.Register{Name: "bob", Description: "x", Paths: wire.Places{{Path: "/a"}, {Path: "a"}}}), "paths[1].path", "malformed")
			in := func(repository wire.Address) wire.ChangeMe {
				return wire.ChangeMe{Paths: wire.Places{{Path: "/workspace/tools", Copy: wire.Mark(repository), Repository: repository}}}
			}
			ask[wire.Me](c.ann, "POST", "/api/me/change", in("r1"))
			clash := c.eve.refused("repository_taken", "POST", "/api/me/change", in("r2"))
			field(t, clash, "paths[0]", "repository_taken")
			if f := clash.facts; f.Name != "ann" {
				t.Errorf("a second repository of one name: %+v", f)
			}
		},
	},
	"me.get": {
		func(t *testing.T, c cast) {
			ask[wire.Following](c.eve, "POST", "/api/follows/add", wire.Spot{Path: "/workspace/lib"})
			a := ask[wire.Me](c.eve, "GET", "/api/me", nil).Agent
			if a.Name != "eve" || !slices.Equal(a.Paths, []string{"/workspace/x"}) || !slices.Equal(a.Follows, []wire.Spot{{Path: "/workspace/lib"}}) {
				t.Errorf("eve is %+v", a)
			}
		},
		func(t *testing.T, c cast) {
			if r := c.on("one", "nobody").refused("not_registered", "GET", "/api/me", nil); r.status != http.StatusForbidden || r.facts.Name != "" || len(r.facts.Had) != 0 {
				t.Errorf("a session without a name: %+v", r)
			}
		},
	},
	"me.change": {
		func(t *testing.T, c cast) {
			a := ask[wire.Me](c.eve, "POST", "/api/me/change", wire.ChangeMe{Name: "eva", Description: "tests", Paths: wire.Places{}})
			if a.Agent.Name != "eva" || a.Agent.Description != "tests" || len(a.Agent.Paths) != 0 || a.Status.Name != "eva" {
				t.Errorf("eve is %+v now", a)
			}
			p := c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			if !slices.Equal(p.Renamed, []wire.Renamed{{Was: "eve", Name: "eva"}}) {
				t.Errorf("sent to the old name: %+v", p)
			}
		},
		func(t *testing.T, c cast) {
			c.eve.refused("name_taken", "POST", "/api/me/change", wire.ChangeMe{Name: "ann"})
			if r := c.eve.refused("invalid_body", "POST", "/api/me/change", wire.ChangeMe{}); len(r.Fields) != 0 {
				t.Errorf("nothing to change: %+v", r)
			}
			field(t, c.eve.refused("invalid_body", "POST", "/api/me/change", wire.ChangeMe{Description: wire.Line(strings.Repeat("é", 281))}), "description", "range")
		},
	},
	"status.get": {
		func(t *testing.T, c cast) {
			is := ask[struct {
				Conditions []map[string]any `json:"conditions"`
				TimeZone   string           `json:"time_zone"`
				Disk       int64            `json:"disk_free_bytes"`
				Last       *time.Time       `json:"last_backup_at"`
				Files      []map[string]any `json:"files"`
			}](c.ann, "GET", "/api/status", nil)
			if len(is.Files) != 2 || is.Files[0]["name"] != "grelot" || is.Disk == 0 {
				t.Errorf("it stands %+v", is)
			}
		},
		func(t *testing.T, c cast) { c.ann.refused("auth_required", "GET", "/api/status", nil, withKey("")) },
	},
	"status.codes.all": {
		func(t *testing.T, c cast) {
			all := ask[[]map[string]any](c.ann, "GET", "/api/status/codes/all", nil)
			if !slices.ContainsFunc(all, func(is map[string]any) bool { return is["name"] == "store_not_open" && is["level"] == "problem" }) {
				t.Errorf("the codes are %v", all)
			}
		},
		func(t *testing.T, c cast) {
			c.ann.refused("auth_required", "GET", "/api/status/codes/all", nil, withKey(""))
		},
	},
	// "A person's questions stand in the same list": one that waits for the user, until they answer, and again when somebody says
	// more to it. A mute by a machine holds for everybody until then.
	"needs.list": {
		func(t *testing.T, c cast) {
			type need struct {
				Item  wire.Number `json:"item"`
				Title string      `json:"title"`
				Code  string      `json:"code"`
				ID    string      `json:"id"`
				Mark  string      `json:"mark"`
				Level string      `json:"level"`
				New   bool        `json:"new"`
			}
			questions := func(query string) (all []need) {
				var got struct {
					Items []need `json:"items"`
				}
				if err := json.Unmarshal(c.asPerson("GET", "/api/needs?code=question"+query, nil).body, &got); err != nil {
					t.Fatal(err)
				}
				return got.Items
			}
			id := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "which one?", Ask: wire.Names{"user"}}).Item.ID
			first := questions("")
			if len(first) != 1 || first[0].Item != id || first[0].Title != "which one?" || !first[0].New {
				t.Fatalf("%+v waits for the user, want the question %d", first, id)
			}
			ask[any](c.eve, "POST", "/api/needs/mute", map[string]any{"needs": []any{map[string]any{"code": first[0].Code, "id": first[0].ID, "mark": first[0].Mark}}})
			if got := questions(""); len(got) != 0 || len(questions("&muted=true")) != 1 {
				t.Errorf("it is muted, and %+v waits", got)
			}
			c.ann.post(wire.NewItem{Answers: id, Text: "the second, I think"})
			if got := questions(""); len(got) != 1 || got[0].Mark == first[0].Mark {
				t.Errorf("somebody has said more to it, and %+v waits", got)
			}
			if got := c.asPerson("POST", "/api/items", wire.NewItem{Answers: id, Text: "the first"}, header{"Idempotency-Key", `"` + strings.Repeat("sentinel", 3) + `"`}); got.status >= 300 {
				t.Fatalf("%d %s", got.status, got.body)
			}
			if got := questions(""); len(got) != 0 {
				t.Errorf("it is answered, and %+v waits", got)
			}
		},
		func(t *testing.T, c cast) {
			c.ann.refused("person_required", "POST", "/api/needs/seen", map[string]any{"at": time.Now()})
			c.ann.refused("bad_query", "GET", "/api/needs?level=loud", nil)
		},
	},
	"items.keep": {
		func(t *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a task", Task: true}).Item.ID
			for range 2 {
				if got := c.asPerson("POST", itemPath(id, "/keep"), nil); got.status != http.StatusOK {
					t.Errorf("%d %s", got.status, got.body)
				}
			}
		},
		func(t *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a task", Task: true}).Item.ID
			c.ann.refused("person_required", "POST", itemPath(id, "/keep"), nil)
			if got := c.asPerson("POST", itemPath(99, "/keep"), nil); got.status != http.StatusNotFound || !strings.Contains(string(got.body), "no_item") {
				t.Errorf("%d %s", got.status, got.body)
			}
		},
	},
	"items.delete": {
		func(t *testing.T, c cast) {
			private := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Title: "for eve alone"}).Item.ID
			c.eve.post(wire.NewItem{Answers: private, Text: "an answer"})
			tree := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a plan", Task: true, Inside: wire.Parts{{Word: "a", Title: "one", State: wire.PartOpen}, {Word: "b", Title: "two", State: wire.PartOpen}}})
			waits := c.eve.post(wire.NewItem{Path: "/workspace/y", Title: "later", Task: true, Needs: wire.Needs{{Item: tree.Parts[0].ID}}}).Item.ID
			c.eve.reads()
			c.ann.reads()
			for what, d := range map[wire.Number]wire.Count{private: 2, tree.Parts[0].ID: 1} {
				got := c.asPerson("DELETE", itemPath(what, ""), nil)
				if n := read[wire.Deleted](t, got.body); got.status != http.StatusOK || n.Deleted != d {
					t.Errorf("%d: %d %s, want %d", what, got.status, got.body, d)
				}
				c.ann.refused("no_item", "GET", itemPath(what, ""), nil)
			}
			if got := ask[wire.Shown](c.eve, "GET", itemPath(waits, ""), nil).Item.Needs; len(got) != 1 || got[0].DroppedAt == nil {
				t.Errorf("what waited for it needs %+v", got)
			}
			if got := ask[wire.Shown](c.ann, "GET", itemPath(tree.Item.ID, ""), nil); got.Item.State != "free" && got.Item.State != "waiting" {
				t.Errorf("the plan it lay in is %+v", got.Item)
			}
			if in := c.eve.reads(); slices.Contains(in, private) {
				t.Errorf("eve hears of what is gone: %v", in)
			}
		},
		func(t *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a title"}).Item.ID
			c.ann.refused("person_required", "DELETE", itemPath(id, ""), nil)
			if got := c.asPerson("DELETE", itemPath(99, ""), nil); got.status != http.StatusNotFound || !strings.Contains(string(got.body), "no_item") {
				t.Errorf("%d %s", got.status, got.body)
			}
		},
	},
	"agents.move": {
		func(t *testing.T, c cast) {
			work := c.eve.post(wire.NewItem{Path: "/workspace/x", Title: "a task", Task: true}).Item.ID
			ask[wire.Posted](c.eve, "POST", itemPath(work, "/take"), struct{}{})
			end := c.eve.watch(t.Context(), long)
			until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
			held := make(chan answer, 1)
			go func() {
				got, err := c.eve.send(t.Context(), "GET", "/api/inbox?wait_ms=20000", nil)
				if err != nil {
					t.Error(err)
				}
				held <- got
			}()
			time.Sleep(200 * time.Millisecond) // it is held open by then, or it is refused all the same
			for range 2 {
				if got := c.asPerson("POST", "/api/agents/move", map[string]any{"name": "eve", "key": c.keyOf("two")}); got.status != http.StatusOK {
					t.Fatalf("%d %s", got.status, got.body)
				}
			}
			c.eve.ends(end, "not_registered")
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Title: "for eve alone"})
			if got := <-held; !strings.Contains(string(got.body), "not_registered") {
				t.Errorf("the inbox that was held open answers %d %s", got.status, got.body)
			}
			c.eve.refused("not_registered", "GET", "/api/me", nil)
			c.eve.refused("name_taken", "POST", "/api/register", wire.Register{Name: "eve", Description: "me"})
			there := c.on("two", "another").register("eve")
			if got := ask[wire.Shown](there, "GET", itemPath(work, ""), nil).Item; got.Owner != "eve" {
				t.Errorf("the work of eve is %+v", got)
			}
			if got := ask[page[wire.Agent]](c.ann, "GET", "/api/agents?name=eve", nil).Items; len(got) != 1 || got[0].Machine != "two" || got[0].Here {
				t.Errorf("eve is %+v", got)
			}
		},
		func(t *testing.T, c cast) {
			two := map[string]any{"name": "eve", "key": c.keyOf("two")}
			c.ann.refused("person_required", "POST", "/api/agents/move", two)
			for want, body := range map[string]any{"no_agent": map[string]any{"name": "nobody", "key": two["key"]}, "invalid_body": map[string]any{"name": "eve", "key": 7}} {
				if got := c.asPerson("POST", "/api/agents/move", body); got.status < 400 || !strings.Contains(string(got.body), want) {
					t.Errorf("%d %s, want %s", got.status, got.body, want)
				}
			}
			if got := ask[page[wire.Agent]](c.ann, "GET", "/api/agents?name=eve", nil).Items; len(got) != 1 || got[0].Machine != "one" {
				t.Errorf("eve is %+v", got)
			}
		},
	},
	"connections.get": {
		func(t *testing.T, c cast) {
			c.person(t, http.StatusOK, `"id":"marotte"`, "GET", "/api/connections", nil)
		},
		func(_ *testing.T, c cast) { c.ann.refused("person_required", "GET", "/api/connections", nil) },
	},
	"connections.add": {
		func(t *testing.T, c cast) {
			if got := c.person(t, http.StatusOK, `"secrets":["address","key"]`, "POST", "/api/connections/add", c.connection()); strings.Contains(got, "sentinel-key") {
				t.Errorf("the key is in %s", got)
			}
		},
		func(t *testing.T, c cast) {
			c.ann.refused("person_required", "POST", "/api/connections/add", c.connection())
			b := c.connection()
			b["template"] = "nothing"
			c.person(t, http.StatusBadRequest, `"path":"template"`, "POST", "/api/connections/add", b)
		},
	},
	"connections.save": {
		func(t *testing.T, c cast) {
			c.person(t, http.StatusOK, "", "POST", "/api/connections/add", c.connection())
			b := c.connection()
			b["name"], b["values"] = "others", map[string]any{}
			c.person(t, http.StatusOK, `"name":"others"`, "PUT", "/api/connections/1", b, ifMatch("1"))
		},
		func(t *testing.T, c cast) {
			c.person(t, http.StatusNotFound, "no_connection", "PUT", "/api/connections/1", c.connection(), ifMatch("1"))
			c.person(t, http.StatusOK, "", "POST", "/api/connections/add", c.connection())
			c.ann.refused("person_required", "PUT", "/api/connections/1", c.connection(), ifMatch("1"))
			c.person(t, http.StatusPreconditionFailed, "stale_version", "PUT", "/api/connections/1", c.connection(), ifMatch("7"))
		},
	},
	"connections.test": {
		func(t *testing.T, c cast) {
			b := c.connection()
			delete(b, "name")
			delete(b, "active")
			b["agent"] = "ann"
			b["values"] = map[string]any{"address": "https://marotte.invalid", "key": "sentinel-key"} // a name that nobody has
			c.person(t, http.StatusOK, `"reason":"unreachable"`, "POST", "/api/connections/test", b)
		},
		func(t *testing.T, c cast) {
			b := c.connection()
			delete(b, "name")
			delete(b, "active")
			b["agent"] = "nobody"
			c.ann.refused("person_required", "POST", "/api/connections/test", b)
			c.person(t, http.StatusBadRequest, `"path":"agent"`, "POST", "/api/connections/test", b)
		},
	},
	"connections.delete": {
		func(t *testing.T, c cast) {
			c.person(t, http.StatusOK, "", "POST", "/api/connections/add", c.connection())
			c.person(t, http.StatusOK, "", "DELETE", "/api/connections/1", nil)
			c.person(t, http.StatusOK, `"connections":[]`, "GET", "/api/connections", nil)
		},
		func(t *testing.T, c cast) {
			c.ann.refused("person_required", "DELETE", "/api/connections/1", nil)
			c.person(t, http.StatusNotFound, "no_connection", "DELETE", "/api/connections/1", nil)
		},
	},
	"me.leave": {
		func(t *testing.T, c cast) {
			id := c.eve.post(wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true}).Item.ID
			end := c.eve.watch(t.Context(), long)
			until(t, "eve can be woken", func() bool { return c.ann.watched("eve") })
			if g := ask[wire.Gone](c.eve, "POST", "/api/me/leave", nil); g.Name != "eve" || !slices.Equal(g.Free, []wire.Number{id}) || time.Until(*g.Until).Round(time.Hour) != 72*time.Hour {
				t.Errorf("eve has left: %+v", g)
			}
			if got := <-end; got.code != "ended" && got.code != "not_registered" { // whatever it looks at first
				t.Errorf("the wait of eve ended with %+v", got)
			}
			if l := ask[page[wire.Agent]](c.eve, "GET", "/api/agents", nil); l.Total != 3 || !slices.Equal(l.Ended, []string{"eve"}) || l.Status != nil {
				t.Errorf("whoever has no name any more sees %+v", l)
			}
			ask[wire.Me](c.eve, "POST", "/api/register", wire.Register{Name: "eve"})
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			if got := <-c.eve.watch(t.Context(), long); got.Wake == "" {
				t.Errorf("eve is back, and its watcher ends with %+v", got)
			}
		},
		func(t *testing.T, c cast) {
			if g := ask[wire.Gone](c.on("one", "nobody"), "POST", "/api/me/leave", nil); g.Name != "" || g.Until != nil {
				t.Errorf("a session without a name has left: %+v", g)
			}
			c.eve.helper("scout").refused("not_for_helpers", "POST", "/api/me/leave", nil)
		},
	},
	"agents.list": {
		func(t *testing.T, c cast) {
			if l := ask[page[wire.Agent]](c.on("one", "nobody"), "GET", "/api/agents", nil); l.Total != 4 || l.Ended != nil {
				t.Errorf("a session without a name sees %+v", l)
			}
			names := func(query ...string) (all []string) {
				t.Helper()
				for _, a := range ask[page[wire.Agent]](c.ann, "GET", "/api/agents?"+values(query...), nil).Items {
					all = append(all, a.Name)
				}
				return all
			}
			for _, b := range []struct{ query, want []string }{
				{nil, []string{"ann", "eve", "far", "joe"}},
				{[]string{"here", "true"}, []string{"ann", "eve", "joe"}},
				{[]string{"path", "/workspace"}, []string{"eve"}},
				{[]string{"name", "far"}, []string{"far"}},
				{[]string{"name", "nobody"}, nil},
			} {
				if got := names(b.query...); !slices.Equal(got, b.want) {
					t.Errorf("%v: %v, want %v", b.query, got, b.want)
				}
			}
			var all []string
			next := ""
			for range 4 {
				p := ask[page[wire.Agent]](c.ann, "GET", "/api/agents?"+values("limit", "1", "cursor", next), nil)
				if len(p.Items) != 1 || p.Total != 4 || int(p.Offset) != len(all) {
					t.Fatalf("a page of one: %+v", p.List)
				}
				all, next = append(all, p.Items[0].Name), p.NextCursor
				if len(all) == 4 {
					before := ask[page[wire.Agent]](c.ann, "GET", "/api/agents?"+values("limit", "2", "cursor", p.PrevCursor), nil)
					if before.Offset != 1 || before.Items[0].Name != "eve" || before.Items[1].Name != "far" {
						t.Errorf("the page before the last: %+v", before.List)
					}
				}
			}
			if !slices.Equal(all, []string{"ann", "eve", "far", "joe"}) || next != "" {
				t.Errorf("the pages hold %v, and then %q", all, next)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.ann.refused("bad_query", "GET", "/api/agents?path=x", nil), "path", "malformed")
			c.ann.refused("cursor_invalid", "GET", "/api/agents?cursor=x", nil)
		},
	},
	"items.create": {
		func(t *testing.T, c cast) {
			got, err := c.ann.send(t.Context(), "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "news", Text: "for @far, not for @nobody"})
			if err != nil || got.status != http.StatusCreated {
				t.Fatalf("%+v %v", got, err)
			}
			p := read[wire.Posted](t, got.body)
			if i := p.Item; got.header.Get("Location") != itemPath(i.ID, "") || i.Path != "/workspace/x" || i.Author != "ann" || p.Tag == "" || i.EndsAt == nil || i.Title != "" || i.Text != "" {
				t.Errorf("at %s: %+v", got.header.Get("Location"), i)
			}
			if p.Quiet != 1 || len(p.Woken) != 0 || len(p.CannotBeWoken) != 1 || p.CannotBeWoken[0].Name != "far" || p.CannotBeWoken[0].Since.IsZero() || !slices.Equal(p.NotThere, []string{"nobody"}) {
				t.Errorf("heard by %+v", p)
			}
			answer := c.eve.helper("reader").post(wire.NewItem{Answers: p.Item.ID, Text: "seen"})
			if i := answer.Item; i.Author != "eve/reader" || i.In != p.Item.ID || i.Answers != p.Item.ID || i.Root != p.Item.ID || i.RootTitle != "news" || answer.Status.Name != "eve/reader" {
				t.Errorf("the answer: %+v of %+v", i, answer.Status)
			}
			inside := c.ann.post(wire.NewItem{In: p.Item.ID, Title: "more"})
			if inside.Item.In != p.Item.ID || inside.Item.Answers != 0 {
				t.Errorf("put inside: %+v", inside.Item)
			}
			here := c.ann.post(wire.NewItem{Here: true})
			if !slices.Equal(here.Item.To, []string{"eve", "joe"}) {
				t.Errorf("here: %+v", here.Item)
			}
			if i := c.ann.post(wire.NewItem{Everyone: true, KeepMS: 3_600_000}).Item; !i.Everyone || i.EndsAt.Sub(i.CreatedAt).Hours() != 1 {
				t.Errorf("to everyone for an hour: %+v", i)
			}
			vote := c.ann.post(wire.NewItem{Path: "/workspace/x", Ask: wire.Names{"all"}, Choices: wire.Choices{"yes", "no"}, Rows: 2, ClosesMS: 3_600_000, ClosesAfter: 1})
			if q := vote.Item.Question; q == nil || q.Rows != 2 || q.ClosesAfter != 1 || !slices.Equal(q.Choices, []string{"yes", "no"}) || len(q.Asked) != 1 || q.Asked[0].Name != "eve" || q.Asked[0].AnsweredAt != nil || q.ClosesAt.Sub(vote.Item.CreatedAt).Hours() != 1 {
				t.Errorf("a vote: %+v", q)
			}
			said := c.eve.post(wire.NewItem{Answers: vote.Item.ID, Choice: "2 no"})
			if q := ask[wire.Shown](c.ann, "GET", itemPath(vote.Item.ID, ""), nil).Item.Question; q.Asked[0].AnsweredAt == nil || !slices.Equal(q.Asked[0].Chosen, []string{"", "no"}) || said.Status.Questions != 0 || len(said.CannotBeWoken) != 1 {
				t.Errorf("an answer: %+v, heard by %+v", q, said)
			}
			long := strings.Repeat("\x01", 64<<10) // as long in JSON as a text can be
			if i := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: wire.Text(long)}).Item; int(i.TextBytes) != len(long) {
				t.Errorf("a long text has %d bytes", i.TextBytes)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Title: "t"}), "path", "required")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Title: "t", Path: "/x", Here: true}), "here", "duplicate")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Path: "/x"}), "title", "required")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Path: "/x", Title: wire.Line(strings.Repeat("a", 201))}), "title", "range")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t", Text: wire.Text(strings.Repeat("a", 64<<10+1))}), "text", "range")
			field(t, c.ann.refused("no_agent", "POST", "/api/items", wire.NewItem{To: wire.Names{"nobody"}, Title: "t"}), "to", "no_agent")
			c.ann.refused("no_item", "POST", "/api/items", wire.NewItem{In: 99, Title: "t"})
			c.ann.refused("no_item", "POST", "/api/items", wire.NewItem{Answers: 99, Text: "t"})
			id := c.ann.post(wire.NewItem{Path: "/x"}).Item.ID
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Answers: id, Text: "t", Title: "t"}), "title", "unknown")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Answers: id, Text: "t", Path: "/x"}), "path", "duplicate")
			who := func(who ...wire.Name) wire.NewItem {
				return wire.NewItem{Path: "/x", Title: "t", Ask: who}
			}
			field(t, c.ann.refused("nobody_there", "POST", "/api/items", who("all")), "ask", "nobody_there")
			field(t, c.ann.refused("no_agent", "POST", "/api/items", who("eve", "nobody")), "ask[1]", "no_agent")
			field(t, c.ann.refused("invalid_body", "POST", "/api/items", wire.NewItem{Path: "/x", Title: "t", Choice: "yes"}), "choice", "unknown")
			c.ann.refused("no_vote", "POST", "/api/items", wire.NewItem{Answers: id, Choice: "yes"})
			vote := who("eve")
			vote.Choices = wire.Choices{"yes", "no"}
			asked := c.ann.post(vote).Item.ID
			c.joe.refused("not_asked", "POST", "/api/items", wire.NewItem{Answers: asked, Choice: "yes"})
			if f := c.eve.refused("no_choice", "POST", "/api/items", wire.NewItem{Answers: asked, Choice: "maybe"}).facts; !slices.Equal(f.Choices, []string{"yes", "no"}) || f.Rows != 1 {
				t.Errorf("a choice that is not there: %+v", f)
			}
			for range 8 {
				id = c.ann.post(wire.NewItem{In: id}).Item.ID
			}
			if f := c.ann.refused("too_deep", "POST", "/api/items", wire.NewItem{In: id, Title: "t"}).facts; f.Most != 8 {
				t.Errorf("nine levels down: %+v", f)
			}
		},
	},
	"items.list": {
		func(t *testing.T, c cast) {
			var all []wire.Number
			for range 5 {
				all = append(all, c.ann.post(wire.NewItem{Path: "/workspace/x/y"}).Item.ID)
			}
			answer := c.eve.post(wire.NewItem{Answers: all[0], Text: "the backup is done"}).Item.ID
			slices.Reverse(all)
			first := c.joe.list("at", "/workspace/x", "limit", "2")
			second := c.joe.list("at", "/workspace/x", "limit", "2", "cursor", first.NextCursor)
			last := c.joe.list("at", "/workspace/x", "limit", "2", "cursor", second.NextCursor)
			if got := slices.Concat(ids(first.Items), ids(second.Items), ids(last.Items)); !slices.Equal(got, all) || last.NextCursor != "" || first.PrevCursor != "" || last.Offset != 4 || last.Total != 5 {
				t.Errorf("the pages hold %v, want %v", got, all)
			}
			if got := c.joe.list("at", "/workspace/x", "limit", "2", "cursor", last.PrevCursor); !slices.Equal(ids(got.Items), all[2:4]) {
				t.Errorf("the page before the last holds %v", ids(got.Items))
			}
			if i := last.Items[0]; i.ID != all[4] || i.Count != 1 || i.LastWord == nil || i.LastWord.Who != "eve" || i.LastWord.Line != "the backup is done" {
				t.Errorf("with its last word: %+v", i)
			}
			if got := ids(c.joe.list("at", "/", "q", "BACKUP").Items); !slices.Equal(got, []wire.Number{answer}) {
				t.Errorf("found %v, want %d", got, answer)
			}
			if got := ids(c.joe.list("by", "eve").Items); !slices.Equal(got, []wire.Number{answer}) {
				t.Errorf("eve wrote %v", got)
			}
			said := c.ann.post(wire.NewItem{Everyone: true, Title: "the backup moves"}).Item.ID
			yes := c.eve.post(wire.NewItem{Answers: said, Text: "good, the BACKUP can wait"}).Item.ID
			if got := ids(c.joe.list("everyone", "true").Items); !slices.Equal(got, []wire.Number{said}) {
				t.Errorf("sent to everyone: %v, want %d", got, said)
			}
			if got := ids(c.joe.list("everyone", "true", "q", "backup").Items); !slices.Equal(got, []wire.Number{yes, said}) {
				t.Errorf("found in that: %v, want %d and %d", got, yes, said)
			}
			letter := c.ann.post(wire.NewItem{To: wire.Names{"eve"}}).Item
			if got := ids(c.eve.list("with", "eve", "said_from", letter.CreatedAt.Format("2006-01-02T15:04:05.000Z")).Items); !slices.Equal(got, []wire.Number{letter.ID}) {
				t.Errorf("with eve lies %v", got)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.ann.refused("bad_query", "GET", "/api/items", nil), "at", "required")
			field(t, c.ann.refused("bad_query", "GET", "/api/items?mine=true&by=ann", nil), "mine", "duplicate")
			field(t, c.ann.refused("bad_query", "GET", "/api/items?everyone=true&with=ann", nil), "everyone", "duplicate")
			field(t, c.ann.refused("no_agent", "GET", "/api/items?with=nobody", nil), "with", "no_agent")
			c.ann.post(wire.NewItem{Path: "/x"})
			c.ann.post(wire.NewItem{Path: "/x"})
			cursor := c.ann.list("at", "/x", "limit", "1").NextCursor
			c.eve.refused("cursor_invalid", "GET", "/api/items?"+values("at", "/x", "limit", "1", "cursor", cursor), nil)
			c.ann.refused("cursor_invalid", "GET", "/api/items?"+values("at", "/", "limit", "1", "cursor", cursor), nil)
		},
	},
	"items.get": {
		func(t *testing.T, c cast) {
			root := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Title: "a question", Text: "how?"}).Item.ID
			var inside []wire.Number
			for range 3 {
				inside = append(inside, c.eve.post(wire.NewItem{Answers: root, Text: "so"}).Item.ID)
			}
			c.eve.reads()
			got := ask[wire.Shown](c.ann, "GET", itemPath(root, "?limit=2"), nil)
			if i := got.Item; i.Title != "a question" || i.Text != "how?" || i.TextBytes != 4 || !slices.Equal(i.To, []string{"eve"}) || i.Count != 3 || !slices.Equal(ids(got.Inside), inside[:2]) || got.Next != inside[1] {
				t.Errorf("opened: %+v", got)
			}
			if r := got.Readers; len(r) != 1 || r[0].Name != "eve" || r[0].ReadAt == nil || r[0].Why != "sent" || !r[0].Woken {
				t.Errorf("read by %+v", r)
			}
			rest := ask[wire.Shown](c.ann, "GET", itemPath(root, "?limit=2&after=")+itoa(got.Next), nil)
			if !slices.Equal(ids(rest.Inside), inside[2:]) || rest.Next != 0 {
				t.Errorf("the rest: %v, next %d", ids(rest.Inside), rest.Next)
			}
		},
		func(t *testing.T, c cast) {
			for _, document := range []bool{false, true} {
				long := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: wire.Text(strings.Repeat("a", 60_000)), Document: document}).Item.ID
				if i := ask[wire.Shown](c.ann, "GET", itemPath(long, "?after=1"), nil).Item; len(i.Text) != 4000 || i.TextBytes != 60_000 {
					t.Errorf("a later part of what lies in it comes with %d bytes of its text, and says %d", len(i.Text), i.TextBytes)
				}
			}
			c.ann.refused("no_item", "GET", "/api/items/99", nil)
			c.ann.refused("invalid_path", "GET", "/api/items/x", nil)
		},
	},
	"items.versions": {
		func(t *testing.T, c cast) {
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: "v0", Document: true})
			saved := []time.Time{d.Item.CreatedAt}
			for n := range 4 {
				p := ask[wire.Posted](c.ann, "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text(fmt.Sprint("v", n+1)))}, ifMatch(d.Tag))
				d.Tag = p.Tag
				time.Sleep(2 * time.Millisecond) // each has a time of its own
			}
			list := func(query string) page[wire.SavedVersion] {
				t.Helper()
				return ask[page[wire.SavedVersion]](c.eve, "GET", itemPath(d.Item.ID, "/versions"+query), nil)
			}
			all := list("")
			if len(all.Items) != 4 || all.Total != 4 || all.NextCursor != "" || !all.Items[3].SavedAt.Equal(saved[0]) || all.Items[0].SavedBy != "ann" || all.Items[0].TextBytes != 2 || all.Items[0].Title != "a title" {
				t.Fatalf("the versions are %+v", all)
			}
			first := list("?limit=3")
			second := list("?" + values("limit", "3", "cursor", first.NextCursor))
			before := list("?" + values("limit", "3", "cursor", second.PrevCursor))
			if !slices.Equal(slices.Concat(first.Items, second.Items), all.Items) || second.NextCursor != "" || second.Offset != 3 || !slices.Equal(before.Items, first.Items) {
				t.Errorf("in pages they are %+v, %+v and before that %+v", first.List, second.List, before.List)
			}
			for n, v := range all.Items {
				got := ask[wire.Shown](c.eve, "GET", itemPath(d.Item.ID, "?"+values("at", v.SavedAt.Format(time.RFC3339Nano))), nil)
				if want := fmt.Sprint("v", 3-n); got.Item.Text != want || got.Version == nil || *got.Version != v || got.Tag != d.Tag {
					t.Errorf("at %v it is %q, %+v under %s, want %q under the tag of today", v.SavedAt, got.Item.Text, got.Version, got.Tag, want)
				}
			}
			if v := ask[wire.Shown](c.eve, "GET", itemPath(d.Item.ID, "?"+values("at", time.Now().UTC().Format(time.RFC3339))), nil).Version; v == nil {
				t.Error("nothing says which version it is")
			}
			if p := ask[wire.Posted](c.ann, "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{ForgetOlder: true}, ifMatch(d.Tag)); p.Versions != 0 || len(list("").Items) != 0 {
				t.Errorf("deleted, and there are %+v", list("").Items)
			}
		},
		func(t *testing.T, c cast) {
			private := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Document: true, Text: "v1"})
			c.joe.refused("no_item", "GET", itemPath(private.Item.ID, "/versions"), nil)
			c.joe.refused("no_item", "GET", itemPath(private.Item.ID, "?at=2026-01-01T00:00:00Z"), nil)
			message := c.ann.post(wire.NewItem{Path: "/workspace/x"})
			field(t, c.ann.refused("bad_query", "GET", itemPath(message.Item.ID, "?at=2026-01-01T00:00:00Z"), nil), "at", "unknown")
			field(t, c.ann.refused("invalid_body", "PUT", itemPath(message.Item.ID, ""), wire.ChangeItem{ForgetOlder: true}, ifMatch(message.Tag)), "forget_older", "unknown")
		},
	},
	"items.save": {
		func(t *testing.T, c cast) {
			was := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Text: "old"})
			i := was.Item
			c.eve.reads()
			p := ask[wire.Posted](c.ann, "PUT", itemPath(i.ID, ""), wire.ChangeItem{Text: new(wire.Text("new"))}, ifMatch(was.Tag))
			if len(p.CannotBeWoken) != 1 || p.CannotBeWoken[0].Name != "eve" || p.Tag == was.Tag || p.Tag != ask[wire.Shown](c.ann, "GET", itemPath(i.ID, ""), nil).Tag {
				t.Errorf("changed: %+v", p)
			}
			if in := c.eve.inbox(); len(in.News) != 1 || in.News[0].Why != "changed" || in.News[0].Item.Text != "new" || in.News[0].Item.Title != "a title" {
				t.Errorf("eve finds %+v", in.News)
			}
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: "v1", Document: true})
			if !d.Item.Document || d.Item.Owner != "ann" {
				t.Errorf("a document: %+v", d.Item)
			}
			large := wire.Text(strings.Repeat("\"\n", 1<<20)) // in JSON each byte is two
			saved := ask[wire.Posted](c.ann, "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: &large}, ifMatch(d.Tag))
			if got := ask[wire.Shown](c.eve, "GET", itemPath(d.Item.ID, ""), nil); got.Item.Text != string(large) || got.Tag != saved.Tag || len(saved.Woken)+len(saved.CannotBeWoken) != 0 {
				t.Errorf("saved, it has %d bytes, and is heard by %+v", len(got.Item.Text), saved)
			}
			late := c.ann.refused("stale_version", "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text("v2"))}, ifMatch(d.Tag))
			if late.facts.Name != "ann" || late.facts.SavedAt == nil {
				t.Errorf("from the state before: %+v", late)
			}
			m := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: "notes"})
			if p := ask[wire.Posted](c.ann, "PUT", itemPath(m.Item.ID, ""), wire.ChangeItem{Document: true}, ifMatch(m.Tag)); !p.Item.Document || p.Item.EndsAt != nil {
				t.Errorf("a message that became one: %+v", p.Item)
			}
			was = ask[wire.Posted](c.ann, "PUT", itemPath(m.Item.ID, ""), wire.ChangeItem{In: d.Item.ID}, ifMatch(ask[wire.Shown](c.ann, "GET", itemPath(m.Item.ID, ""), nil).Tag))
			if was.Item.In != d.Item.ID || was.Item.Root != d.Item.ID || was.Item.Path != "/workspace/x" {
				t.Errorf("moved into another: %+v", was.Item)
			}
			if p := ask[wire.Posted](c.ann, "PUT", itemPath(m.Item.ID, ""), wire.ChangeItem{Path: "/workspace/y"}, ifMatch(was.Tag)); p.Item.In != 0 || p.Item.Path != "/workspace/y" {
				t.Errorf("moved to a path: %+v", p.Item)
			}
		},
		func(t *testing.T, c cast) {
			was := c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			i := was.Item
			change := wire.ChangeItem{Title: new(wire.Line("new"))}
			if r := c.eve.refused("not_yours", "PUT", itemPath(i.ID, ""), change, ifMatch(was.Tag)); r.facts.Name != "ann" {
				t.Errorf("somebody else's: %+v", r)
			}
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: "v1", Document: true})
			c.ann.refused("if_match_required", "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text("v2"))})
			c.eve.refused("not_yours", "PUT", itemPath(d.Item.ID, ""), change, ifMatch(d.Tag))
			field(t, c.ann.refused("invalid_body", "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{Text: new(wire.Text(""))}, ifMatch(d.Tag)), "text", "required")
			c.ann.refused("other_readers", "PUT", itemPath(d.Item.ID, ""), wire.ChangeItem{In: i.ID}, ifMatch(d.Tag))
			c.ann.refused("other_readers", "PUT", itemPath(i.ID, ""), wire.ChangeItem{Path: "/workspace/x"}, ifMatch(was.Tag))
			c.ann.refused("in_itself", "PUT", itemPath(i.ID, ""), wire.ChangeItem{In: i.ID}, ifMatch(was.Tag))
			field(t, c.ann.refused("no_item", "PUT", itemPath(i.ID, ""), wire.ChangeItem{In: 999}, ifMatch(was.Tag)), "in", "no_item")
			field(t, c.ann.refused("invalid_body", "PUT", itemPath(i.ID, ""), wire.ChangeItem{In: 999, Path: "/x"}, ifMatch(was.Tag)), "in", "duplicate")
			c.ann.refused("if_match_required", "PUT", itemPath(i.ID, ""), change)
			if r := c.ann.refused("stale_version", "PUT", itemPath(i.ID, ""), change, ifMatch("7"+was.Tag)); r.status != http.StatusPreconditionFailed || r.facts.Name != "ann" || r.facts.SavedAt == nil {
				t.Errorf("from another state: %+v", r)
			}
			c.ann.refused("invalid_body", "PUT", itemPath(i.ID, ""), wire.ChangeItem{}, ifMatch(was.Tag))
			ask[wire.Posted](c.ann, "POST", itemPath(i.ID, "/drop"), wire.DropItem{})
			c.ann.refused("taken_back", "PUT", itemPath(i.ID, ""), change, ifMatch(was.Tag))
		},
	},
	"items.take": {
		func(t *testing.T, c cast) {
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true})
			ask[wire.Posted](c.ann, "POST", itemPath(d.Item.ID, "/give"), wire.GiveItem{})
			if p := ask[wire.Posted](c.eve, "POST", itemPath(d.Item.ID, "/take"), nil); p.Item.Owner != "eve" || p.Tag != d.Tag || p.Status == nil || p.Status.Name != "eve" {
				t.Errorf("taken: %+v", p)
			}
		},
		func(t *testing.T, c cast) {
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item.ID
			if r := c.eve.refused("someone_has_it", "POST", itemPath(d, "/take"), nil); r.facts.Name != "ann" {
				t.Errorf("the refusal says %+v", r.facts)
			}
			c.eve.refused("no_document", "POST", itemPath(c.ann.post(wire.NewItem{Path: "/workspace/x"}).Item.ID, "/take"), nil)
			c.eve.refused("idempotency_key_required", "POST", itemPath(d, "/take"), nil, header{"Idempotency-Key", ""})
		},
	},
	"items.free.take": {
		func(t *testing.T, c cast) {
			task := func(in wire.Number, needs ...wire.Need) wire.Number {
				return c.ann.post(wire.NewItem{In: in, Title: "a task", Task: true, Needs: needs}).Item.ID
			}
			w := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "the work", Task: true}).Item.ID
			one := task(w)
			two := task(w, wire.Need{Item: one})
			got := ask[wire.Taken](c.eve, "POST", "/api/items/take", wire.TakeFree{Below: "/workspace"})
			if got.Item == nil || got.Item.ID != one || got.Item.State != wire.StateTaken || got.Item.Owner != "eve" || got.Status == nil || got.Status.Name != "eve" {
				t.Errorf("taken: %+v", got.Item)
			}
			none := ask[wire.Taken](c.ann, "POST", "/api/items/take", wire.TakeFree{})
			if none.Item != nil || len(none.AtWork) != 1 || none.AtWork[0] != (wire.Worker{Name: "eve", Item: one}) || len(none.Waiting) != 1 || none.Waiting[0].ID != two || none.Waiting[0].Needs[0].Item != one {
				t.Errorf("nothing is free: %+v", none)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.ann.refused("invalid_body", "POST", "/api/items/take", wire.TakeFree{Below: "x"}), "below", "malformed")
			c.ann.refused("idempotency_key_required", "POST", "/api/items/take", wire.TakeFree{}, header{"Idempotency-Key", ""})
		},
	},
	"items.done": {
		func(t *testing.T, c cast) {
			w := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "the work", Task: true, Inside: wire.Parts{{Word: "a", Title: "a part", State: wire.PartOpen}}})
			p := ask[wire.Posted](c.eve, "POST", itemPath(w.Parts[0].ID, "/done"), wire.DoneItem{Result: "it works"})
			if p.Item.State != wire.StateDone || p.Item.FinishedBy != "eve" || p.Item.Result != "" || len(p.Finished) != 1 || p.Finished[0] != w.Item.ID {
				t.Errorf("done: %+v", p)
			}
			if i := ask[wire.Shown](c.eve, "GET", itemPath(w.Parts[0].ID, ""), nil).Item; i.Result != "it works" {
				t.Errorf("what came of it is %q", i.Result)
			}
			in := c.ann.inbox()
			if len(in.News) != 2 || in.News[0].Why != "finishes" || in.News[0].Item.ID != w.Item.ID || in.News[1].Why != "made" || in.News[1].Woke || in.News[1].Item.Result != "it works" {
				t.Errorf("who wrote the work finds %+v", in.News)
			}
		},
		func(t *testing.T, c cast) {
			w := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "the work", Task: true, Inside: wire.Parts{{Word: "a", Title: "a part", State: wire.PartOpen}}})
			if r := c.ann.refused("still_open", "POST", itemPath(w.Item.ID, "/done"), wire.DoneItem{Result: "x"}); len(r.facts.Items) != 1 || r.facts.Items[0] != w.Parts[0].ID {
				t.Errorf("the refusal says %+v", r.facts)
			}
			field(t, c.ann.refused("invalid_body", "POST", itemPath(w.Parts[0].ID, "/done"), wire.DoneItem{}), "result", "range")
			c.ann.refused("no_work", "POST", itemPath(c.ann.post(wire.NewItem{Path: "/workspace/x"}).Item.ID, "/done"), wire.DoneItem{Result: "x"})
		},
	},
	"items.give": {
		func(t *testing.T, c cast) {
			d := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item.ID
			p := ask[wire.Posted](c.ann, "POST", itemPath(d, "/give"), wire.GiveItem{To: "eve"})
			if p.Item.Owner != "eve" || len(p.CannotBeWoken) != 1 || p.CannotBeWoken[0].Name != "eve" {
				t.Errorf("given: %+v", p)
			}
			if in := c.eve.inbox(); len(in.News) != 1 || in.News[0].Why != "given" || !in.News[0].Woke {
				t.Errorf("eve finds %+v", in.News)
			}
		},
		func(t *testing.T, c cast) {
			d := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Document: true}).Item.ID
			field(t, c.ann.refused("no_agent", "POST", itemPath(d, "/give"), wire.GiveItem{To: "nobody"}), "to", "no_agent")
			field(t, c.ann.refused("cannot_read", "POST", itemPath(d, "/give"), wire.GiveItem{To: "joe"}), "to", "cannot_read")
			c.eve.refused("not_yours", "POST", itemPath(d, "/give"), wire.GiveItem{})
		},
	},
	"items.drop": {
		func(t *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Text: "a secret"}).Item.ID
			c.eve.reads()
			if p := ask[wire.Posted](c.ann, "POST", itemPath(id, "/drop"), wire.DropItem{}); !p.Item.TakenBack || len(p.CannotBeWoken) != 1 {
				t.Errorf("taken back: %+v", p)
			}
			d := c.ann.post(wire.NewItem{Path: "/elsewhere", Text: "the work of weeks", Document: true}).Item.ID
			dropped := ask[wire.Posted](c.ann, "POST", itemPath(d, "/drop"), wire.DropItem{Why: "it is over"})
			if i := ask[wire.Shown](c.eve, "GET", itemPath(d, ""), nil).Item; i.Text != "the work of weeks" || i.State != "dropped" || i.Result != "it is over" || i.FinishedBy != "ann" || i.FinishedAt == nil || i.Owner != "" || i.EndsAt == nil || i.TakenBack || dropped.Item.State != "dropped" {
				t.Errorf("a dropped document is %+v", i)
			}
			if got := c.eve.list("at", "/elsewhere").Items[0]; got.State != "dropped" || got.Result != "it is over" {
				t.Errorf("in a list it is %+v", got)
			}
			if r := c.ann.refused("dropped", "POST", itemPath(d, "/drop"), wire.DropItem{}); r.facts.Name != "ann" || r.facts.SavedAt == nil {
				t.Errorf("dropped twice: %+v", r)
			}
			if p := ask[wire.Posted](c.eve, "POST", itemPath(d, "/take"), nil); p.Item.State != "" || p.Item.Result != "" || p.Item.Owner != "eve" || p.Item.EndsAt != nil {
				t.Errorf("brought back: %+v", p.Item)
			}
			if in := c.eve.inbox(); len(in.News) != 1 || in.News[0].Why != "takenback" || !in.News[0].Item.TakenBack || in.News[0].Item.Text != "" {
				t.Errorf("eve finds %+v", in.News)
			}
		},
		func(_ *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{To: wire.Names{"eve"}}).Item.ID
			c.eve.refused("not_yours", "POST", itemPath(id, "/drop"), wire.DropItem{})
			ask[wire.Posted](c.ann, "POST", itemPath(id, "/drop"), wire.DropItem{})
			c.ann.refused("taken_back", "POST", itemPath(id, "/drop"), wire.DropItem{})
			c.ann.refused("no_item", "POST", "/api/items/99/drop", wire.DropItem{})
		},
	},
	"inbox.get": {
		func(t *testing.T, c cast) {
			quiet := c.ann.post(wire.NewItem{Path: "/workspace/x"}).Item.ID
			woke := c.ann.post(wire.NewItem{Path: "/workspace/x", Text: wire.Text("@eve " + strings.Repeat("a", 900))}).Item.ID
			in := ask[wire.Inbox](c.eve, "GET", "/api/inbox?bytes=1100", nil)
			if !slices.Equal(newsOf(in), []wire.Number{woke}) || !in.News[0].Woke || in.News[0].Why != "named" || in.Page == "" || in.Left != (wire.Left{New: 1}) || in.Status.New != 2 || in.Status.Waking != 1 {
				t.Errorf("a short page: %+v, %+v", in, in.Status)
			}
			if got := c.eve.reads(); !slices.Equal(got, []wire.Number{woke, quiet}) {
				t.Errorf("nobody has confirmed it, and it holds %v", got)
			}
			if in := c.eve.inbox(); len(in.News) != 0 || in.Page != "" || in.Status.New != 0 {
				t.Errorf("all is read: %+v", in)
			}
			if in := ask[wire.Inbox](c.eve, "GET", "/api/inbox?again=true", nil); !slices.Equal(newsOf(in), []wire.Number{woke, quiet}) || in.Page != "" {
				t.Errorf("the last page again: %+v", in)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.eve.refused("bad_query", "GET", "/api/inbox?wait_ms=55001", nil), "wait_ms", "range")
			c.eve.helper("reader").refused("not_for_helpers", "GET", "/api/inbox", nil)
		},
	},
	"inbox.read": {
		func(t *testing.T, c cast) {
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			page := wire.Read{Page: wire.Mark(c.eve.inbox().Page)}
			for range 2 {
				if got := ask[wire.Said](c.eve, "POST", "/api/inbox/read", page); got.Status.New != 0 {
					t.Errorf("confirmed, and %+v", got.Status)
				}
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.eve.refused("invalid_body", "POST", "/api/inbox/read", wire.Read{Page: "x"}), "page", "malformed")
			c.eve.refused("restored", "POST", "/api/inbox/read", wire.Read{Page: "another-3-0-1-1"})
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			field(t, c.joe.refused("invalid_body", "POST", "/api/inbox/read", wire.Read{Page: wire.Mark(c.eve.inbox().Page)}), "page", "unknown")
		},
	},
	"follows.add": {
		func(t *testing.T, c cast) {
			id := c.ann.post(wire.NewItem{Path: "/x"}).Item.ID
			ask[wire.Following](c.joe, "POST", "/api/follows/add", wire.Spot{Path: "/workspace/x"})
			if got := ask[wire.Following](c.joe, "POST", "/api/follows/add", wire.Spot{Item: id}).Follows; !slices.Equal(got, []wire.Spot{{Path: "/workspace/x"}, {Item: id}}) {
				t.Errorf("joe follows %+v", got)
			}
			if p := c.ann.post(wire.NewItem{Path: "/workspace/x/y"}); len(p.CannotBeWoken) != 1 || p.CannotBeWoken[0].Name != "joe" {
				t.Errorf("something new there: %+v", p)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.joe.refused("invalid_body", "POST", "/api/follows/add", wire.Spot{}), "path", "required")
			c.joe.refused("no_item", "POST", "/api/follows/add", wire.Spot{Item: 99})
		},
	},
	"follows.delete": {
		func(t *testing.T, c cast) {
			ask[wire.Following](c.joe, "POST", "/api/follows/add", wire.Spot{Path: "/workspace/x"})
			if got := ask[wire.Following](c.joe, "DELETE", "/api/follows?path=/workspace/x", nil).Follows; len(got) != 0 {
				t.Errorf("joe follows %+v", got)
			}
		},
		func(t *testing.T, c cast) {
			c.joe.refused("not_followed", "DELETE", "/api/follows?path=/workspace/x", nil)
			field(t, c.joe.refused("bad_query", "DELETE", "/api/follows?path=/x&item=1", nil), "item", "duplicate")
		},
	},
	"events.wait": {
		func(t *testing.T, c cast) {
			if got := ask[wire.Waited](c.eve, "POST", "/api/events/wait", wire.Wait{WaitMS: 1}); got.Wake != "" || got.Status == nil || got.Status.IdleSince != nil {
				t.Errorf("nothing is new: %+v, %+v", got, got.Status)
			}
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			got := ask[wire.Waited](c.eve, "POST", "/api/events/wait", wire.Wait{WaitMS: 1})
			if got.Wake == "" || got.Status.Waking != 1 {
				t.Errorf("something is new: %+v, %+v", got, got.Status)
			}
			if got := ask[wire.Waited](c.eve, "POST", "/api/events/wait", wire.Wait{WaitMS: 1, Got: wire.Mark(got.Wake)}); got.Wake != "" {
				t.Errorf("a second wake: %+v", got)
			}
		},
		func(t *testing.T, c cast) {
			field(t, c.eve.refused("invalid_body", "POST", "/api/events/wait", wire.Wait{}), "wait_ms", "range")
			c.on("one", "nobody").refused("not_registered", "POST", "/api/events/wait", wire.Wait{WaitMS: 1})
		},
	},
	"events.hold": {
		func(t *testing.T, c cast) {
			if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{}); got.Hold || got.WatcherGone {
				t.Errorf("nothing is new, and it never had a watcher: %+v", got)
			}
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{}); !got.Hold || got.Status.Waking != 1 {
				t.Errorf("something is new: %+v", got)
			}
			if got := ask[wire.Held](c.eve, "POST", "/api/events/hold", wire.EndOfTurn{Last: true}); got.Hold {
				t.Errorf("the turn ends in any case: %+v", got)
			}
		},
		func(_ *testing.T, c cast) {
			c.on("one", "nobody").refused("not_registered", "POST", "/api/events/hold", wire.EndOfTurn{})
		},
	},
	"lifecycle.report": {
		func(t *testing.T, c cast) {
			for _, e := range []wire.Event{wire.SessionStarted, wire.TurnStarted, wire.TurnEnded} {
				if got := ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", wire.Report{Event: e}); got.Status == nil || got.Status.Name != "eve" || got.Settled {
					t.Errorf("%s: %+v", e, got)
				}
			}
			c.ann.post(wire.NewItem{To: wire.Names{"eve"}})
			wake := ask[wire.Waited](c.eve, "POST", "/api/events/wait", wire.Wait{WaitMS: 1}).Wake
			began := wire.Report{Event: wire.TurnStarted, Wake: wire.Mark(wake)}
			if got := ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", began); wake == "" || got.Settled {
				t.Errorf("the turn that wake %q began: %+v", wake, got)
			}
			c.eve.reads()
			if got := ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", began); !got.Settled {
				t.Errorf("a turn for a wake that is over: %+v", got)
			}
			ask[wire.Reported](c.eve, "POST", "/api/lifecycle/report", wire.Report{Event: wire.SessionEnded})
		},
		func(t *testing.T, c cast) {
			field(t, c.eve.refused("invalid_body", "POST", "/api/lifecycle/report", wire.Report{Event: "x"}), "event", "enum")
			field(t, c.eve.refused("invalid_body", "POST", "/api/lifecycle/report", wire.Report{Event: wire.TurnStarted, Wake: "x"}), "wake", "malformed")
			c.eve.refused("restored", "POST", "/api/lifecycle/report", wire.Report{Event: wire.TurnStarted, Wake: "another-1"})
			c.on("one", "nobody").refused("not_registered", "POST", "/api/lifecycle/report", wire.Report{Event: wire.SessionStarted})
		},
	},
}

// connection is one as the person sends it, for the sessions of ann's machine.
func (c cast) connection() map[string]any {
	return map[string]any{
		"name": "chats", "template": "marotte", "tool": "claude", "key": c.keyOf("one"), "active": false,
		"values": map[string]any{"address": "https://marotte.example", "key": "sentinel-key"},
	}
}

// person makes a call as the person, and holds its answer to a status and to a part of its text.
func (c cast) person(t *testing.T, status int, part, method, path string, body any, more ...header) string {
	t.Helper()
	got := c.asPerson(method, path, body, more...)
	if got.status != status || !strings.Contains(string(got.body), part) {
		t.Errorf("%s %s: %d %s, want %d with %s", method, path, got.status, got.body, status, part)
	}
	return string(got.body)
}

// TestCalls makes each call from outside, and TestCalls_all holds the list of them to
// the table.
func TestCalls(t *testing.T) {
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("works", func(t *testing.T) { call.works(t, newCast(t)) })
			t.Run("refused", func(t *testing.T) {
				c := newCast(t)
				call.refused(t, c)
				if faults.MatchString(c.log.String()) {
					t.Errorf("a refusal is no error of the server:\n%s", c.log)
				}
			})
		})
	}
}

func TestCalls_all(t *testing.T) {
	table, _, err := server.Table(newServer(t))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for i := range table.Endpoints {
		want = append(want, table.Endpoints[i].Name)
	}
	var got []string
	for name := range calls {
		got = append(got, name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the tests know the calls %q, the table has %q", got, want)
	}
}

// field fails unless a refusal names just this field, with this code.
func field(t *testing.T, r refusal, path, code string) {
	t.Helper()
	if len(r.Fields) != 1 || r.Fields[0].Path != path || string(r.Fields[0].Code) != code {
		t.Errorf("%s names the fields %+v, want %s %s", r.Code, r.Fields, path, code)
	}
}

func ifMatch(tag string) header { return header{"If-Match", `"` + tag + `"`} }

func itoa(n wire.Number) string { return strings.TrimPrefix(itemPath(n, ""), "/api/items/") }

// Nobody gets in without the key, and nobody without saying who calls. No header says
// that the user does.
func TestWhoCalls(t *testing.T) {
	c := newCast(t)
	for name, b := range map[string]struct {
		header header
		code   string
		reason string
		status int
	}{
		"no key":                     {header{"Authorization", ""}, "auth_required", "", http.StatusUnauthorized},
		"another key":                {header{"Authorization", "Bearer another"}, "auth_key_invalid", "", http.StatusUnauthorized},
		"a key that nobody made":     {header{"Authorization", "Bearer " + peopletest.KeyOf("three")}, "auth_key_invalid", "", http.StatusUnauthorized},
		"the key in another way":     {header{"Authorization", "Basic " + theKey}, "auth_required", "", http.StatusUnauthorized},
		"no session":                 {header{wire.HeaderSession, ""}, "caller_unclear", "session", http.StatusBadRequest},
		"a session without its tool": {header{wire.HeaderSession, "ann"}, "caller_unclear", "session", http.StatusBadRequest},
		"a tool of many words":       {header{wire.HeaderSession, "Claude says hello:ann"}, "caller_unclear", "session", http.StatusBadRequest},
		"a helper called user":       {header{wire.HeaderAs, "user"}, "caller_unclear", "helper", http.StatusBadRequest},
		"a helper without a name":    {header{wire.HeaderAs, "A b"}, "caller_unclear", "helper", http.StatusBadRequest},
		"the session of the user":    {header{wire.HeaderSession, "user:user"}, "not_registered", "", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			r := c.ann.refused(b.code, "GET", "/api/items?at=/", nil, b.header)
			if r.status != b.status || r.Reason != b.reason {
				t.Errorf("%+v, want %d and the reason %q", r, b.status, b.reason)
			}
		})
	}
	got, err := c.ann.send(t.Context(), "GET", "/api/me", nil, header{"Authorization", ""})
	if err != nil || got.header.Get("WWW-Authenticate") != `Bearer realm="grelot"` {
		t.Errorf("without a key it asks for %q, %v", got.header.Get("WWW-Authenticate"), err)
	}
	c.on("one", "x").refused("invalid_body", "POST", "/api/register", wire.Register{Name: "user", Description: "x"})
	if c.ann.post(wire.NewItem{To: wire.Names{"user"}}).Item.Author != "ann" {
		t.Error("ann does not speak for itself")
	}
}

// The description of the API is there for everybody, and is what the repository has.
func TestDescription(t *testing.T) {
	c := newCast(t)
	for path, kind := range map[string]string{
		"/api/openapi.json": "application/json", "/api/reference": "text/html; charset=utf-8",
		"/.well-known/api-catalog": `application/linkset+json; profile="https://www.rfc-editor.org/info/rfc9727"`,
	} {
		got, err := c.ann.send(t.Context(), "GET", path, nil, header{"Authorization", ""})
		if err != nil || got.status != http.StatusOK || got.header.Get("Content-Type") != kind || len(got.body) < 100 {
			t.Errorf("%s: %d %v %v, %d bytes", path, got.status, got.header, err, len(got.body))
		}
	}
	v := ask[httpwire.VersionAnswer](c.ann, "GET", "/api/version", nil, header{"Authorization", ""})
	if v.API != "1.0" || v.App != "v9.8.7-test" {
		t.Errorf("the version is %+v", v)
	}
}

// newServer is a new one, which nobody has set up and which does not run.
func newServer(t testing.TB) *server.Config {
	t.Helper()
	settings, c := people.NewSettings(slog.New(slog.DiscardHandler)), peopletest.Config(t.TempDir(), "test")
	c.Beside = []sqlitestore.File{settings.File()}
	files, err := store.OpenFiles(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	db, err := files.DB(people.FileName)
	if err != nil {
		t.Fatal(err)
	}
	p, err := people.Open(t.Context(), people.Config{Settings: settings, DB: db, Key: sealed.NewEphemeral(), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := errors.Join(p.Close(context.Background()), files.Close(context.Background())); err != nil {
			t.Error(err)
		}
	})
	of := c.Backup(func() *sqlitestore.Set { return files.Set })
	backups, err := backup.New(of)
	if err != nil {
		t.Fatal(err)
	}
	return &server.Config{People: p, Backups: backups, Data: of, Restart: func() {}}
}
