//go:build linux

package main_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/wire"
)

// can is what an agent can do with an item now, by the names of the calls.
func (a agent) can(id wire.Number) map[string]wire.Offer {
	a.r.t.Helper()
	all := map[string]wire.Offer{}
	for _, o := range ask[wire.Shown](a, "GET", itemPath(id, ""), nil).Item.Offers {
		all[o.Call] = o
	}
	return all
}

// "One rule for each of change, drop, move, take, give, used by the call that does it and by the
// answer that offers it, with the reason when it is not possible."
func TestOffers(t *testing.T) {
	c := newCast(t)
	message := c.ann.post(wire.NewItem{Path: "/workspace/x"}).Item
	answer := c.ann.post(wire.NewItem{Answers: message.ID, Text: "x"}).Item
	document := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item
	free := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(free.ID, "/give"), wire.GiveItem{})
	given := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(given.ID, "/give"), wire.GiveItem{To: "eve"})
	taken := c.ann.post(wire.NewItem{Path: "/workspace/x"}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(taken.ID, "/drop"), wire.DropItem{})
	dropped := c.ann.post(wire.NewItem{Path: "/workspace/x", Document: true}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(dropped.ID, "/drop"), wire.DropItem{Why: "over"})
	private := c.ann.post(wire.NewItem{To: wire.Names{"eve"}, Document: true}).Item

	work := func(who agent, title string) wire.Item {
		return who.post(wire.NewItem{Path: "/workspace/x", Title: wire.Line(title), Task: true}).Item
	}
	free2, mine, begun, frame := work(c.ann, "free"), work(c.ann, "of ann"), work(c.ann, "begun"), work(c.ann, "with one in it")
	ask[wire.Posted](c.ann, "POST", itemPath(mine.ID, "/give"), wire.GiveItem{To: "ann"})
	ask[wire.Posted](c.ann, "POST", itemPath(begun.ID, "/take"), nil)
	inside := c.ann.post(wire.NewItem{In: frame.ID, Task: true, Title: "in it"}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(inside.ID, "/take"), nil)
	done := work(c.ann, "done")
	ask[wire.Posted](c.ann, "POST", itemPath(done.ID, "/done"), wire.DoneItem{Result: "so"})

	question := c.ann.post(wire.NewItem{Path: "/workspace/x", Ask: wire.Names{"eve"}}).Item
	toUser := c.ann.post(wire.NewItem{Path: "/workspace/x", Ask: wire.Names{"user"}}).Item
	closed := c.ann.post(wire.NewItem{In: message.ID, Ask: wire.Names{"eve"}}).Item
	ask[wire.Posted](c.ann, "POST", itemPath(closed.ID, "/done"), wire.DoneItem{Result: "so"})

	const place, words, asks = "path in", "title text", " ask choices rows closes_ms closes_after"
	open := func(fields string) wire.Offer { return wire.Offer{Fields: strings.Fields(fields)} }
	blocked := func(code, name string) wire.Offer {
		o := wire.Offer{Blocked: code}
		if name != "" {
			o.Detail = &wire.Facts{Name: name}
		}
		return o
	}
	for name, b := range map[string]struct {
		who  agent
		item wire.Item
		want map[string]wire.Offer
	}{
		"one's own message":              {c.ann, message, map[string]wire.Offer{"items.save": open(place + " " + words + " document task idea keep_ms" + asks), "items.drop": open("")}},
		"one's own answer":               {c.ann, answer, map[string]wire.Offer{"items.save": open(place + " " + words + " document task idea" + asks), "items.drop": open("")}},
		"one's own question":             {c.ann, question, map[string]wire.Offer{"items.save": open(place + " " + words + " keep_ms closes_ms closes_after"), "items.drop": open(""), "items.done": open("")}},
		"one's own question to the user": {c.ann, toUser, map[string]wire.Offer{"items.save": open(place + " " + words + " keep_ms"), "items.drop": open(""), "items.done": open("")}},
		"one that is closed":             {c.ann, closed, map[string]wire.Offer{"items.save": open(place + " " + words), "items.drop": blocked("closed", ""), "items.done": open("")}},
		"a question one is asked":        {c.eve, question, map[string]wire.Offer{"items.save": blocked("not_yours", "ann"), "items.drop": blocked("not_yours", "ann"), "items.done": blocked("not_yours", "ann")}},
		"somebody else's message":        {c.eve, message, map[string]wire.Offer{"items.save": blocked("not_yours", "ann"), "items.drop": blocked("not_yours", "ann")}},
		"what one took back":             {c.ann, taken, map[string]wire.Offer{"items.save": blocked("taken_back", ""), "items.drop": blocked("taken_back", "")}},
		"one's own document":             {c.ann, document, map[string]wire.Offer{"items.save": open(place + " " + words + " forget_older"), "items.drop": open(""), "items.give": open("")}},
		"somebody else's document":       {c.eve, document, map[string]wire.Offer{"items.save": blocked("not_yours", "ann"), "items.drop": blocked("not_yours", "ann"), "items.take": blocked("someone_has_it", "ann"), "items.give": blocked("not_yours", "ann")}},
		"a document that nobody has":     {c.eve, free, map[string]wire.Offer{"items.save": blocked("not_taken", ""), "items.drop": blocked("not_taken", ""), "items.take": open(""), "items.give": blocked("not_taken", "")}},
		"what one wrote and gave away":   {c.ann, given, map[string]wire.Offer{"items.save": {Fields: strings.Fields(place), WordsBlocked: "not_yours"}, "items.drop": blocked("not_yours", "eve"), "items.take": blocked("someone_has_it", "eve"), "items.give": blocked("not_yours", "eve")}},
		"a document that was dropped":    {c.eve, dropped, map[string]wire.Offer{"items.save": blocked("dropped", "ann"), "items.drop": blocked("dropped", "ann"), "items.take": open(""), "items.give": blocked("dropped", "ann")}},
		"work that nobody has":           {c.eve, free2, map[string]wire.Offer{"items.save": open(place + " " + words + " task first needs idea forget_older"), "items.drop": open(""), "items.take": open(""), "items.give": open(""), "items.done": open("")}},
		"work that I was given":          {c.ann, mine, map[string]wire.Offer{"items.save": open(place + " " + words + " task first needs idea forget_older"), "items.drop": open(""), "items.take": open(""), "items.give": open(""), "items.done": open("")}},
		"work that I have begun":         {c.ann, begun, map[string]wire.Offer{"items.save": open(place + " " + words + " task first needs forget_older"), "items.drop": open(""), "items.give": open(""), "items.done": open("")}},
		"work of somebody else":          {c.eve, begun, map[string]wire.Offer{"items.save": blocked("not_yours", "ann"), "items.drop": blocked("not_yours", "ann"), "items.take": blocked("someone_has_it", "ann"), "items.give": blocked("not_yours", "ann"), "items.done": blocked("not_yours", "ann")}},
		"work with begun work in it":     {c.eve, frame, map[string]wire.Offer{"items.save": open(place + " " + words + " task first needs forget_older"), "items.drop": blocked("begun", "ann"), "items.take": open(""), "items.give": open(""), "items.done": blocked("still_open", "")}},
		"work that is done":              {c.eve, done, map[string]wire.Offer{"items.save": blocked("finished", "ann"), "items.drop": blocked("finished", "ann"), "items.take": open(""), "items.give": blocked("finished", "ann"), "items.done": blocked("not_yours", "ann")}},
		"a private document of another":  {c.eve, private, map[string]wire.Offer{"items.save": blocked("not_yours", "ann"), "items.drop": blocked("not_yours", "ann"), "items.take": blocked("someone_has_it", "ann"), "items.give": blocked("not_yours", "ann")}},
	} {
		got := b.who.can(b.item.ID)
		if len(got) != len(b.want) {
			t.Errorf("%s: there are %d offers, want %d: %+v", name, len(got), len(b.want), got)
		}
		for call, want := range b.want {
			is := got[call]
			slices.Sort(is.Fields)
			slices.Sort(want.Fields)
			if is.Blocked != want.Blocked && is.BlockedFrom == nil || !slices.Equal(is.Fields, want.Fields) || is.WordsBlocked != want.WordsBlocked || want.Detail != nil && (is.Detail == nil || is.Detail.Name != want.Detail.Name) {
				t.Errorf("%s: %s is %+v, want %+v", name, call, is, want)
			}
		}
	}
	hour := message.CreatedAt.Add(time.Hour)
	if can := c.ann.can(message.ID); can["items.save"].WordsUntil == nil || !can["items.save"].WordsUntil.Equal(hour) || can["items.drop"].BlockedFrom == nil || !can["items.drop"].BlockedFrom.Equal(hour) || can["items.drop"].Blocked != "hour_over" {
		t.Errorf("a message can be changed for an hour, and the offers say %+v", can)
	}
	if can := c.ann.can(question.ID); can["items.drop"].BlockedFrom != nil {
		t.Errorf("a question can be taken back at any time, and the offers say %+v", can)
	}

	c.ann.list("at", "/workspace/x") // it is read strictly, and has none that it was not asked for
	list := ask[page[wire.OfferedItem]](c.ann, "GET", "/api/items?"+values("at", "/workspace/x", "offers", "true"), nil)
	for i := range list.Items {
		if it := &list.Items[i]; len(it.Offers) < 2 {
			t.Errorf("a list that was asked for them has the offers %+v for %d", it.Offers, it.ID)
		}
	}
	if len(list.Items) < 5 {
		t.Errorf("the list has %d items", len(list.Items))
	}
}

// "`show mine`: one's documents, then what one has posted, newest first."
func TestMine(t *testing.T) {
	c := newCast(t)
	var want, posted []wire.Number
	for i := range 6 {
		d := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a plan", Document: true}).Item.ID
		m := c.ann.post(wire.NewItem{Path: "/workspace/x", Title: "a message", Text: "zebra"}).Item.ID
		r := c.ann.post(wire.NewItem{Answers: m, Text: "an answer"}).Item.ID
		posted = append([]wire.Number{r, m}, posted...)
		if i == 0 { // given away, it is only what she has posted
			ask[wire.Posted](c.ann, "POST", itemPath(d, "/give"), wire.GiveItem{To: "eve"})
			posted = append(posted, d)
			continue
		}
		want = append([]wire.Number{d}, want...)
	}
	private := c.eve.post(wire.NewItem{To: wire.Names{"ann"}, Document: true}).Item.ID
	ask[wire.Posted](c.eve, "POST", itemPath(private, "/give"), wire.GiveItem{To: "ann"})
	want = append(append([]wire.Number{private}, want...), posted...)
	c.eve.post(wire.NewItem{To: wire.Names{"ann"}, Title: "sent to ann"})

	if got := ids(c.ann.list("mine", "true").Items); !slices.Equal(got, want) {
		t.Fatalf("ann has %v, want %v", got, want)
	}
	var paged []wire.Number
	p := c.ann.list("mine", "true", "limit", "4")
	for {
		paged = append(paged, ids(p.Items)...)
		if p.Total != int64(len(want)) || int(p.Offset)+len(p.Items) != len(paged) {
			t.Errorf("a page says that there are %d, and %d before it", p.Total, p.Offset)
		}
		if p.NextCursor == "" {
			break
		}
		p = c.ann.list("mine", "true", "limit", "4", "cursor", p.NextCursor)
	}
	if !slices.Equal(paged, want) {
		t.Errorf("in pages of 4 it is %v, want %v", paged, want)
	}
	if back := c.ann.list("mine", "true", "limit", "4", "cursor", p.PrevCursor); !slices.Equal(ids(back.Items), want[len(want)-len(p.Items)-4:len(want)-len(p.Items)]) {
		t.Errorf("the page before the last is %v", ids(back.Items))
	}
	if got := c.ann.list("mine", "true", "find", "zebra"); got.Total != 6 {
		t.Errorf("%d of hers have the word, want 6", got.Total)
	}
	field(t, c.ann.refused("bad_query", "GET", "/api/items?mine=true&by=ann", nil), "mine", "duplicate")
}
