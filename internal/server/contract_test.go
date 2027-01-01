//go:build linux

package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/httpwire/httpwiretest"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// Every answer has the shape that the table says, bounds and lists of values included.
func TestContract(t *testing.T) {
	l := newLab(t)
	defer l.end()
	l.register("ann", "eve")
	one := l.send()
	page := func() wire.Read {
		return wire.Read{Page: wire.Mark(say[wire.Inbox](l, "eve", "GET", "/api/inbox", nil).Page)}
	}
	wait := wire.Wait{WaitMS: 1}
	change := l.request("ann", "PUT", "/api/items/1", wire.ChangeItem{Title: new(wire.Line("new"))})
	change.Header.Set("If-Match", `"`+one.Tag+`"`)
	save := l.request("user", "PUT", "/api/connections/1", l.saving("", ""))
	save.Header.Set("If-Match", `"1"`)
	seen := map[string]bool{}
	for _, c := range []struct {
		row string
		r   *http.Request
	}{
		{"agents.register", l.request("joe", "POST", "/api/register", wire.Register{Name: "joe", Description: "x", Environment: "e", Paths: wire.Places{{Path: "/workspace/x", Copy: "c", Repository: "r"}}})},
		{"agents.register", l.request("new", "POST", "/api/register", wire.Register{Name: "joe"})},
		{"me.get", l.request("ann", "GET", "/api/me", nil)},
		{"me.get", l.request("new", "GET", "/api/me", nil)},
		{"me.change", l.request("ann", "POST", "/api/me/change", wire.ChangeMe{Name: "eve"})},
		{"me.change", l.request("ann", "POST", "/api/me/change", wire.ChangeMe{Name: "anna"})},
		{"agents.list", l.request("ann", "GET", "/api/agents?limit=1", nil)},
		{"agents.list", l.request("nobody", "GET", "/api/agents", nil)},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{To: wire.Names{"eve"}, Title: "@nobody", Text: "@joe"})},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{Title: "t"})},
		{"items.list", l.request("ann", "GET", "/api/items?by=ann&limit=1", nil)},
		{"items.list", l.request("ann", "GET", "/api/items?mine=true&offers=true", nil)},
		{"items.list", l.request("ann", "GET", "/api/items", nil)},
		{"events.wait", l.request("eve", "POST", "/api/events/wait", wait)},
		{"inbox.get", l.request("eve", "GET", "/api/inbox", nil)},
		{"inbox.read", l.request("eve", "POST", "/api/inbox/read", page())},
		{"items.get", l.request("ann", "GET", "/api/items/1", nil)},
		{"items.save", change},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true})},
		{"items.give", l.request("ann", "POST", "/api/items/3/give", wire.GiveItem{})},
		{"items.give", l.request("ann", "POST", "/api/items/3/give", wire.GiveItem{To: "eve"})},
		{"items.take", l.request("eve", "POST", "/api/items/3/take", nil)},
		{"items.take", l.request("ann", "POST", "/api/items/3/take", nil)},
		{"items.drop", l.request("eve", "POST", "/api/items/3/drop", wire.DropItem{Why: "over"})},
		{"items.get", l.request("ann", "GET", "/api/items/3", nil)},
		{"items.get", l.request("ann", "GET", "/api/items/3?at=2020-01-01T00:00:00Z", nil)},
		{"items.versions", l.request("ann", "GET", "/api/items/3/versions", nil)},
		{"items.drop", l.request("eve", "POST", "/api/items/3/drop", wire.DropItem{})},
		{"items.drop", l.request("ann", "POST", "/api/items/1/drop", wire.DropItem{})},
		{"items.drop", l.request("ann", "POST", "/api/items/1/drop", wire.DropItem{})},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a work item", Task: true, First: true, Needs: wire.Needs{{Words: "it is decided"}}, Inside: wire.Parts{
			{Word: "a", Title: "done long ago", State: "done", Owner: "eve", Result: "it works", At: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
			{Word: "b", In: "a", Title: "notes", Document: true},
			{Word: "c", Title: "next", State: wire.PartOpen, Needs: wire.Needs{{Part: "a"}, {Day: time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)}, {Item: 4}}},
		}})},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "a task", Task: true})},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{In: 9, Title: "one that waits", Task: true, Needs: wire.Needs{{Item: 8}}})},
		{"items.free.take", l.request("eve", "POST", "/api/items/take", wire.TakeFree{Below: "/workspace/x"})},
		{"items.free.take", l.request("ann", "POST", "/api/items/take", wire.TakeFree{})},
		{"items.take", l.request("ann", "POST", "/api/items/8/take", nil)},
		{"items.done", l.request("ann", "POST", "/api/items/8/done", wire.DoneItem{Result: "it works"})},
		{"items.done", l.request("eve", "POST", "/api/items/8/done", wire.DoneItem{Result: "it works"})},
		{"items.done", l.request("ann", "POST", "/api/items/4/done", wire.DoneItem{Result: "it works"})},
		{"items.get", l.request("ann", "GET", "/api/items/4", nil)},
		{"items.list", l.request("ann", "GET", "/api/items?at=/workspace&state=free&state=taken&offers=true", nil)},
		{"agents.list", l.request("ann", "GET", "/api/agents?name=eve", nil)},
		{"items.take", l.request("eve", "POST", "/api/items/5/take", nil)},
		{"inbox.get", l.request("eve", "GET", "/api/inbox", nil)},
		{"inbox.get", l.request("eve", "GET", "/api/inbox?again=true", nil)},
		{"follows.add", l.request("ann", "POST", "/api/follows/add", wire.Spot{Item: 1})},
		{"follows.delete", l.request("ann", "DELETE", "/api/follows?item=1", nil)},
		{"follows.delete", l.request("ann", "DELETE", "/api/follows?item=1", nil)},
		{"events.hold", l.request("eve", "POST", "/api/events/hold", wire.EndOfTurn{})},
		{"lifecycle.report", l.request("eve", "POST", "/api/lifecycle/report", wire.Report{Event: wire.SessionEnded})},
		{"events.wait", l.request("eve", "POST", "/api/events/wait", wait)},
		{"me.leave", l.request("eve", "POST", "/api/me/leave", nil)},
		{"me.leave", l.request("eve", "POST", "/api/me/leave", nil)},
		{"items.keep", l.request("user", "POST", "/api/items/8/keep", nil)},
		{"items.delete", l.request("user", "DELETE", "/api/items/8", nil)},
		{"status.get", l.request("ann", "GET", "/api/status", nil)},
		{"status.codes.all", l.request("ann", "GET", "/api/status/codes/all", nil)},
		{"items.create", l.request("ann", "POST", "/api/items", wire.NewItem{Path: "/workspace/x", Title: "which one?", Ask: wire.Names{"user"}})},
		{"needs.list", l.request("user", "GET", "/api/needs?counts=true", nil)},
		{"needs.mute", l.request("ann", "POST", "/api/needs/mute", map[string]any{"needs": []any{map[string]any{"code": "question", "id": "1", "mark": "x"}}})},
		{"needs.unmute", l.request("ann", "POST", "/api/needs/unmute", map[string]any{"needs": []any{map[string]any{"code": "question", "id": "1"}}})},
		{"needs.seen", l.request("user", "POST", "/api/needs/seen", map[string]any{"at": time.Now()})},
		{"agents.move", l.request("user", "POST", "/api/agents/move", wire.MoveAgent{Name: "ann", Key: wire.Number(l.numberOf("two"))})},
		{"connections.add", l.request("user", "POST", "/api/connections/add", l.saving("https://marotte.example", "sentinel"))},
		{"connections.get", l.request("user", "GET", "/api/connections", nil)},
		{"connections.save", save},
		{"connections.test", l.request("user", "POST", "/api/connections/test", map[string]any{"connection": 1, "template": "marotte", "tool": "claude", "agent": "nobody", "key": l.numberOf("one")})},
		{"connections.delete", l.request("user", "DELETE", "/api/connections/1", nil)},
		{"document.version", l.request("ann", "GET", "/api/version", nil)},
		{"document.get", l.request("ann", "GET", "/api/openapi.json", nil)},
		{"document.reference", l.request("ann", "GET", "/api/reference", nil)},
		{"document.api_catalog", l.request("ann", "GET", "/.well-known/api-catalog", nil)},
	} {
		seen[c.row] = true
		httpwiretest.Contract(t, l.api, []httpwiretest.Case{{Row: c.row, Request: c.r}})
	}
	settings := newSettingsLab(t)
	defer settings.end()
	for _, c := range settings.settingsCases() {
		seen[c.Row] = true
		httpwiretest.Contract(t, settings.api, []httpwiretest.Case{c})
	}
	for _, e := range l.api.Table().Endpoints {
		if !seen[e.Name] && e.Adapter != accesswire.RoutesName && !strings.HasPrefix(e.Name, "signin.") && !strings.HasPrefix(e.Name, "backups.") { // the libraries test those
			t.Errorf("%s has no case", e.Name)
		}
	}
}

// "Used by the call that does it and by the answer that offers it": each call that is blocked
// answers what the offer has said.
func TestOffers(t *testing.T) {
	l := newLab(t)
	defer l.end()
	l.register("ann", "eve", "joe")
	post := func(n wire.NewItem) wire.Number {
		n.Title = "a title"
		return say[wire.Posted](l, "ann", "POST", "/api/items", n).Item.ID
	}
	at := wire.Path("/workspace/x")
	dropped := post(wire.NewItem{Path: at, Document: true})
	message, document, free, given := post(wire.NewItem{Path: at}), post(wire.NewItem{Path: at, Document: true}), post(wire.NewItem{Path: at, Document: true}), post(wire.NewItem{Path: at, Document: true})
	taken, private := post(wire.NewItem{Path: at}), post(wire.NewItem{To: wire.Names{"eve"}, Document: true})
	call := func(who string, id wire.Number, name string) *http.Request {
		path := fmt.Sprintf("/api/items/%d", id)
		switch name {
		case "items.save":
			r := l.request(who, "PUT", path, wire.ChangeItem{Path: "/workspace/y"})
			r.Header.Set("If-Match", `"1"`)
			return r
		case "items.give":
			return l.request(who, "POST", path+"/give", wire.GiveItem{})
		case "items.done":
			return l.request(who, "POST", path+"/done", wire.DoneItem{Result: "so"})
		case "items.drop":
			return l.request(who, "POST", path+"/drop", wire.DropItem{})
		}
		return l.request(who, "POST", path+"/"+strings.TrimPrefix(name, "items."), nil)
	}
	say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/give", free), wire.GiveItem{})
	say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/give", given), wire.GiveItem{To: "eve"})
	say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", taken), wire.DropItem{})
	say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/drop", dropped), wire.DropItem{Why: "over"})
	work, other := post(wire.NewItem{Path: at, Task: true}), post(wire.NewItem{Path: at, Task: true})
	begun, open, busy := post(wire.NewItem{In: work, Task: true}), post(wire.NewItem{In: other, Task: true}), post(wire.NewItem{Path: at, Task: true})
	idea, finished := post(wire.NewItem{Path: at, Idea: true}), post(wire.NewItem{Path: at, Task: true})
	closed := post(wire.NewItem{Path: at, Task: true})
	say[wire.Posted](l, "eve", "POST", fmt.Sprintf("/api/items/%d/take", begun), nil)
	say[wire.Posted](l, "ann", "POST", fmt.Sprintf("/api/items/%d/take", busy), nil)
	say[wire.Posted](l, "joe", "POST", fmt.Sprintf("/api/items/%d/done", finished), wire.DoneItem{Result: "so"})
	say[wire.Posted](l, "joe", "POST", fmt.Sprintf("/api/items/%d/done", post(wire.NewItem{In: closed, Task: true})), wire.DoneItem{Result: "so"})
	for _, id := range []wire.Number{message, document, free, given, taken, private, dropped, work, other, begun, open, busy, idea, finished, closed} {
		for _, who := range []string{"ann", "eve", "joe"} {
			if who == "joe" && id == private {
				continue
			}
			got := say[shown](l, who, "GET", fmt.Sprintf("/api/items/%d", id), nil)
			httpwiretest.Offers(t, l.Handler(), got.Item.Offers, func(name string) *http.Request { return call(who, id, name) })
		}
	}
	if faults.MatchString(l.log.String()) {
		t.Errorf("an offer was left out:\n%s", l.log)
	}
}

// The bodies say how long things can be, and the rules that hold are those of the store.
func TestBounds(t *testing.T) {
	top := func(_, hi int) int { return hi }
	for name, b := range map[string]struct{ says, rule int }{
		"a path":        {top(wire.Path("").Bytes()), rule.MaxPath},
		"a text":        {top(wire.Text("").Bytes()), rule.MaxDocument},
		"a title":       {top(wire.Line("").Bytes()) / 4, max(rule.MaxTitle, rule.MaxDescription)},
		"an open item":  {int(top64(wire.Limit(0).Range())), 1000},
		"one more path": {top(wire.Places{}.Count()), 64},
		"a need":        {top(wire.Needs{}.Count()), rule.MaxNeeds},
		"a part":        {top(wire.Parts{}.Count()), rule.MaxParts},
	} {
		if b.says != b.rule {
			t.Errorf("%s: a body says %d, the rule %d", name, b.says, b.rule)
		}
	}
	if lo, hi := wire.Name("").Bytes(); rule.ValidName("a") || !rule.ValidName("ab") || lo != 2 || hi != 48 {
		t.Errorf("a name has %d to %d letters", lo, hi)
	}
	for _, why := range []rule.Why{rule.Sent, rule.Answered, rule.Named, rule.Keeps, rule.Follows, rule.Added, rule.AtPath, rule.Changed, rule.TakenBack, rule.Given, rule.GivenOn, rule.Moved, rule.Dropped, rule.Owns, rule.Starts, rule.NeedDone, rule.NeedDropped, rule.Finishes, rule.Opened, rule.Frees, rule.Unkept} {
		if !slices.Contains(wire.Why("").Values(), string(why)) {
			t.Errorf("the reason %q is not in the list", why)
		}
	}
}

// The states on the line are those that the rules know, but for the one that is never shown.
func TestStates(t *testing.T) {
	stored := []rule.State{rule.StateIdea, rule.StateOpen, rule.StateTaken, rule.StateDone, rule.StateDropped}
	seen := []rule.State{rule.StateIdea, rule.StateWaiting, rule.StateFree, rule.StateGiven, rule.StateTaken, rule.StateDone, rule.StateDropped}
	for name, b := range map[string]struct {
		says []string
		rule []rule.State
	}{"seen": {wire.State("").Values(), seen}, "of a part": {wire.PartState("").Values(), stored}} {
		if !slices.EqualFunc(b.says, b.rule, func(s string, r rule.State) bool { return s == string(r) }) {
			t.Errorf("%s: a body says %v, the rule %v", name, b.says, b.rule)
		}
	}
}

func top64(_, hi int64) int64 { return hi }

// What a caller hears when the store itself fails is said by the owner of its errors, but
// for a read: that can be made again, whatever became of the save before it.
func TestRefusal_ofTheStore(t *testing.T) {
	for name, b := range map[string]struct {
		err  error
		row  row
		code errcode.Code // none for one that is handed on as it is
	}{
		"nobody knows whether it was saved": {err: sqlitestore.ErrUnknown, row: *posting},
		"nothing can be read since":         {err: sqlitestore.ErrUnknown, row: row{Method: http.MethodGet}, code: httpwire.CodeStoreUnavailable},
		"the disk is full":                  {err: sqlitestore.ErrFull, row: *posting},
		"its name went while it ran": {
			err: &store.Error{Code: store.NotRegistered}, row: row{Method: http.MethodPost, Keyed: true}, code: store.NotRegistered,
		},
	} {
		got, ok := errors.AsType[*httpwire.Error](refusal(b.err, &b.row))
		if ok != (b.code != "") || ok && got.Code != b.code {
			t.Errorf("%s: %+v, want %q", name, got, b.code)
		}
	}
}

var posting = &row{Method: http.MethodPost}

// Each code of the store has its place in the catalog, or is made into one of the
// library's.
func TestCodes(t *testing.T) {
	l := newLab(t)
	defer l.end()
	table, _, err := Table(new(l.on.config()))
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../store/errors.go")
	if err != nil {
		t.Fatal(err)
	}
	all := regexp.MustCompile(` errcode\.Code += "([a-z_]+)"`).FindAllSubmatch(source, -1)
	if len(all) < 17 {
		t.Fatalf("the store has %d codes", len(all))
	}
	for _, m := range all {
		c := errcode.Code(m[1])
		e, ok := errors.AsType[*httpwire.Error](refusal(&store.Error{Code: c}, posting))
		if !ok {
			t.Fatalf("%s is no refusal", c)
		}
		if _, known := table.Catalog.Lookup(e.Code); !known {
			t.Errorf("%s has no entry in the catalog", c)
		}
	}
}

func FuzzGivenBy_roundtrip(f *testing.F) {
	for _, s := range []string{"", "a-1-2-3", "a-1-2", "a--1-2-3", "a-1-2-3-4", "-0-0-0", "a-01-2-3", "a-9223372036854775808-1-1", url.QueryEscape("a-1-2-3")} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		g, ok := givenBy(s)
		if !ok {
			return
		}
		if again, ok := givenBy(pageOf(g)); !ok || again != g || g.Page < 0 || g.Waking < 0 || g.Quiet < 0 {
			t.Errorf("%q is %+v, and written again %+v", s, g, again)
		}
	})
}
