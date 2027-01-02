//go:build linux

package store_test

import (
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// cast is a home with agents whose names say what they have to do with the path
// /workspace/x.
type cast struct {
	*home
	id       map[string]int64
	one, two int64 // the machines
}

func newCast(t testing.TB) *cast {
	t.Helper()
	c := &cast{home: homeFrom(t, func() ([]byte, error) {
		theCast.once.Do(func() {
			theCast.file, theCast.err = made(func(h *home) { h.t = t; theCast.of.meet(h); h.t = nil })
		})
		return theCast.file, theCast.err
	})}
	c.id, c.one, c.two = maps.Clone(theCast.of.id), theCast.of.one, theCast.of.two
	return c
}

// theCast is met once, and each test begins with a copy.
var theCast struct {
	once sync.Once
	file []byte
	err  error
	of   cast
}

// meet registers all of the cast.
func (c *cast) meet(h *home) {
	t := h.t
	c.home, c.id = h, map[string]int64{"user": rule.User}
	for _, name := range []string{"ann", "eve", "joe"} { // nothing to do with it
		c.id[name] = c.agent(name)
	}
	c.id["works"] = c.agent("works", "/workspace/x")
	c.id["works-above"] = c.agent("works-above", "/workspace")
	c.id["works-below"] = c.agent("works-below", "/workspace/x/cmd")
	c.id["follows"] = c.agent("follows", "/workspace/x")
	c.id["follows-above"] = c.agent("follows-above")
	c.id["far"] = c.agentOn("two", "far", "/workspace/xyz")
	ok(t, c.Follow(t.Context(), c.id["follows"], store.Spot{Path: "/workspace/x"}))
	ok(t, c.Follow(t.Context(), c.id["follows-above"], store.Spot{Path: "/workspace"}))
	c.one, c.two = c.machine("one"), c.machine("two")
}

// session is where an agent of the cast speaks from.
func (c *cast) session(name string) store.Session {
	machine := c.one
	if name == "far" || name == "near" {
		machine = c.two
	}
	return store.Session{Machine: machine, Tool: "claude", ID: name}
}

func (c *cast) by(name string) rule.Who { return rule.Who{Agent: c.id[name]} }

var atX = store.Where{Path: "/workspace/x"}

func (c *cast) post(by string, where store.Where, text string) store.Posted {
	c.t.Helper()
	p, err := c.Post(c.t.Context(), store.New{By: c.by(by), Where: where, Title: "a title", Text: text})
	if err != nil {
		c.t.Fatalf("%s posts: %v", by, err)
	}
	return p
}

func (c *cast) reply(by string, to int64, text string) store.Posted {
	c.t.Helper()
	p, err := c.Reply(c.t.Context(), store.Reply{By: c.by(by), To: to, Text: text})
	if err != nil {
		c.t.Fatalf("%s replies: %v", by, err)
	}
	return p
}

// save gives a document another text.
func (c *cast) save(by string, id int64, text string) store.Posted {
	c.t.Helper()
	return c.change(by, id, text)
}

// work turns an item into open work with an owner.
func (c *cast) work(id int64, owner string) int64 {
	c.t.Helper()
	author := rule.Who{Agent: get[int64](c.home, "select author from items where id = ?", id)}
	e := store.Edit{By: author, Item: id, State: rule.StateOpen}
	if get[string](c.home, "select title from items where id = ?", id) == "" {
		e.Title = new("a title")
	}
	if _, err := c.Change(c.t.Context(), e); err != nil {
		c.t.Fatalf("make work of %d: %v", id, err)
	}
	c.hand("user", id, owner)
	return id
}

type why = map[string]rule.Why

// heard is what the answer to a post says.
type heard struct {
	woken, quiet    why
	cannot, missing []string
}

func (h heard) equal(o heard) bool {
	return maps.Equal(h.woken, o.woken) && maps.Equal(h.quiet, o.quiet) && slices.Equal(h.cannot, o.cannot) && slices.Equal(h.missing, o.missing)
}

func said(p store.Posted) heard {
	of := func(all []store.Told) why {
		out := why{}
		for _, t := range all {
			out[t.Name] = t.Why
		}
		return out
	}
	return heard{of(p.Woken), of(p.Quiet), p.Cannot, p.Missing}
}

// The table "Waking" of the design, as one sees it who posts. Each part that adds
// something to it adds its lines here.
func TestWaking(t *testing.T) {
	t.Parallel()
	atPath := why{"works": rule.AtPath, "works-above": rule.AtPath}
	following := why{"follows": rule.Follows, "follows-above": rule.Follows}
	with := func(a, b why) why { a = maps.Clone(a); maps.Copy(a, b); return a }
	for name, c := range map[string]struct {
		do   func(*cast) store.Posted
		want heard
	}{
		"a new item at a path": {
			func(c *cast) store.Posted { return c.post("ann", atX, "hello") },
			heard{woken: following, quiet: atPath},
		},
		"a new item at a path that calls somebody": {
			func(c *cast) store.Posted { return c.post("ann", atX, "hello @eve and @works") },
			heard{woken: with(following, why{"eve": rule.Named, "works": rule.Named}), quiet: why{"works-above": rule.AtPath}},
		},
		"a name in the title": {
			func(c *cast) store.Posted {
				p, err := c.Post(c.t.Context(), store.New{By: c.by("ann"), Where: store.Where{Path: "/elsewhere"}, Title: "@eve please look"})
				ok(c.t, err)
				return p
			},
			heard{woken: why{"eve": rule.Named}, quiet: why{}},
		},
		"by one who follows the path itself": {
			func(c *cast) store.Posted { return c.post("follows", atX, "hello @follows") },
			heard{woken: why{"follows-above": rule.Follows}, quiet: atPath},
		},
		"by the user": {
			func(c *cast) store.Posted { return c.post("user", atX, "hello") },
			heard{woken: following, quiet: atPath},
		},
		"@all wakes all at the path": {
			func(c *cast) store.Posted { return c.post("works", atX, "for @all, and @nobody") },
			heard{woken: why{"works-above": rule.Named, "follows": rule.Named, "follows-above": rule.Named}, quiet: why{}, missing: []string{"nobody"}},
		},
		"@all in the title": {
			func(c *cast) store.Posted {
				p, err := c.Post(c.t.Context(), store.New{By: c.by("ann"), Where: store.Where{Path: "/workspace/xyz"}, Title: "@all: it is out"})
				ok(c.t, err)
				return p
			},
			heard{woken: why{"far": rule.Named, "works-above": rule.Named, "follows-above": rule.Named}, quiet: why{}},
		},
		"@all among certain agents is those": {
			func(c *cast) store.Posted {
				return c.post("ann", store.Where{To: []string{"eve", "far"}}, "hello @all")
			},
			heard{woken: why{"eve": rule.Sent, "far": rule.Sent}, quiet: why{}},
		},
		"@all in an answer calls nobody": {
			func(c *cast) store.Posted { return c.reply("eve", c.post("ann", atX, "").Item.ID, "@all") },
			heard{woken: why{"ann": rule.Answered}, quiet: why{}, missing: []string{"all"}},
		},
		"to certain agents": {
			func(c *cast) store.Posted { return c.post("ann", store.Where{To: []string{"eve", "far"}}, "hello") },
			heard{woken: why{"eve": rule.Sent, "far": rule.Sent}, quiet: why{}},
		},
		"to all on one machine": {
			func(c *cast) store.Posted { return c.post("ann", store.Where{Here: true}, "hello") },
			heard{woken: why{"eve": rule.Sent, "joe": rule.Sent, "works": rule.Sent, "works-above": rule.Sent, "works-below": rule.Sent, "follows": rule.Sent, "follows-above": rule.Sent}, quiet: why{}},
		},
		"to everyone": {
			func(c *cast) store.Posted { return c.post("far", store.Where{Everyone: true}, "hello") },
			heard{woken: why{"ann": rule.Sent, "eve": rule.Sent, "joe": rule.Sent, "works": rule.Sent, "works-above": rule.Sent, "works-below": rule.Sent, "follows": rule.Sent, "follows-above": rule.Sent}, quiet: why{}},
		},
		"an answer wakes who wrote the item, and nobody by the path": {
			func(c *cast) store.Posted { return c.reply("eve", c.post("ann", atX, "").Item.ID, "yes") },
			heard{woken: why{"ann": rule.Answered}, quiet: why{}},
		},
		"an answer to an answer wakes both, and who is called": {
			func(c *cast) store.Posted {
				return c.reply("joe", c.reply("eve", c.post("ann", atX, "").Item.ID, "yes").Item.ID, "no, @far")
			},
			heard{woken: why{"eve": rule.Answered, "ann": rule.Keeps, "far": rule.Named}, quiet: why{}},
		},
		"put inside a message": {
			func(c *cast) store.Posted {
				return c.post("eve", store.Where{Inside: c.post("ann", atX, "").Item.ID}, "a part")
			},
			heard{woken: why{"ann": rule.Keeps}, quiet: why{}},
		},
		"put inside work that somebody owns": {
			func(c *cast) store.Posted {
				return c.post("eve", store.Where{Inside: c.work(c.post("ann", atX, "").Item.ID, "joe")}, "a part")
			},
			heard{woken: why{"joe": rule.Keeps}, quiet: why{}},
		},
		"an answer in a task of a larger work wakes the owner of the task": {
			func(c *cast) store.Posted {
				root := c.work(c.post("ann", atX, "").Item.ID, "ann")
				task := c.work(c.post("ann", store.Where{Inside: root}, "").Item.ID, "joe")
				return c.reply("far", c.reply("eve", task, "how?").Item.ID, "so")
			},
			heard{woken: why{"eve": rule.Answered, "joe": rule.Keeps}, quiet: why{}},
		},
		"who follows an item hears of what is put deep into it": {
			func(c *cast) store.Posted {
				root := c.post("ann", atX, "").Item.ID
				ok(c.t, c.Follow(c.t.Context(), c.id["far"], store.Spot{Item: root}))
				return c.reply("joe", c.post("eve", store.Where{Inside: root}, "").Item.ID, "yes")
			},
			heard{woken: why{"eve": rule.Answered, "ann": rule.Keeps, "far": rule.Follows}, quiet: why{}},
		},
		"something added to one's own message": {
			func(c *cast) store.Posted { return c.reply("ann", c.post("ann", atX, "@eve").Item.ID, "it was wrong") },
			heard{woken: why{"follows": rule.Added, "follows-above": rule.Added, "eve": rule.Added}, quiet: why{"works": rule.Added, "works-above": rule.Added}},
		},
		"something added to one's own answer reaches who had the answer": {
			func(c *cast) store.Posted {
				return c.reply("eve", c.reply("eve", c.post("ann", atX, "").Item.ID, "yes").Item.ID, "or no")
			},
			heard{woken: why{"ann": rule.Keeps}, quiet: why{}},
		},
		"one's own work is no message": {
			func(c *cast) store.Posted {
				return c.reply("ann", c.work(c.post("ann", atX, "").Item.ID, "ann"), "half done")
			},
			heard{woken: why{}, quiet: why{}},
		},
		"called by a change, one who had it quietly and has read it": {
			func(c *cast) store.Posted {
				id := c.post("ann", atX, "hello").Item.ID
				c.read("works")
				return c.change("ann", id, "hello @works")
			},
			heard{woken: why{"works": rule.Named}, quiet: why{}},
		},
		"called by a change, one who had it quietly and has not read it": {
			func(c *cast) store.Posted {
				return c.change("ann", c.post("ann", atX, "hello").Item.ID, "hello @works")
			},
			heard{woken: why{"works": rule.Named}, quiet: why{}},
		},
		"called by a change, one whom it woke before": {
			func(c *cast) store.Posted {
				return c.change("ann", c.post("ann", atX, "hello").Item.ID, "hello @follows")
			},
			heard{woken: why{}, quiet: why{}},
		},
		"somebody called who cannot read it": {
			func(c *cast) store.Posted {
				return c.post("ann", store.Where{To: []string{"eve"}}, "what @joe said")
			},
			heard{woken: why{"eve": rule.Sent}, quiet: why{}, cannot: []string{"joe"}},
		},
		"an answer among certain agents": {
			func(c *cast) store.Posted {
				return c.reply("eve", c.post("ann", store.Where{To: []string{"eve", "far"}}, "").Item.ID, "yes @joe @far")
			},
			heard{woken: why{"ann": rule.Answered, "far": rule.Named}, quiet: why{}, cannot: []string{"joe"}},
		},
		"a name nobody has": {
			func(c *cast) store.Posted { return c.post("ann", store.Where{Path: "/elsewhere"}, "@nobody and @eve") },
			heard{woken: why{"eve": rule.Named}, quiet: why{}, missing: []string{"nobody"}},
		},
		"the user, called": {
			func(c *cast) store.Posted { return c.post("ann", store.Where{To: []string{"eve"}}, "as @user said") },
			heard{woken: why{"eve": rule.Sent, "user": rule.Named}, quiet: why{}},
		},
		"a helper's message is answered": {
			func(c *cast) store.Posted {
				p, err := c.Post(c.t.Context(), store.New{By: rule.Who{Agent: c.id["ann"], Helper: "scout"}, Where: store.Where{Path: "/elsewhere"}, Title: "found"})
				ok(c.t, err)
				return c.reply("eve", p.Item.ID, "@ann/scout good")
			},
			heard{woken: why{"ann": rule.Answered}, quiet: why{}},
		},
		"a new document at a path": {
			func(c *cast) store.Posted {
				p, err := c.Post(c.t.Context(), store.New{By: c.by("ann"), Where: atX, Title: "a plan", Text: "@eve", Document: true})
				ok(c.t, err)
				return p
			},
			heard{woken: with(following, why{"eve": rule.Named}), quiet: atPath},
		},
		"a document, answered": {
			func(c *cast) store.Posted { return c.reply("eve", c.document("ann", atX, "").ID, "why?") },
			heard{woken: why{"ann": rule.Answered}, quiet: why{}},
		},
		"something added to one's own document": {
			func(c *cast) store.Posted { return c.reply("ann", c.document("ann", atX, "@eve").ID, "a remark") },
			heard{woken: why{}, quiet: why{}},
		},
		"put inside a document that somebody else has now": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.put("update items set owner = ? where id = ?", c.id["joe"], d)
				return c.reply("eve", c.post("far", store.Where{Inside: d}, "").Item.ID, "yes")
			},
			heard{woken: why{"far": rule.Answered, "joe": rule.Keeps}, quiet: why{}},
		},
		"a document that is saved, for those who had it": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "for @eve").ID
				c.read("eve")
				return c.save("ann", d, "a new text for @eve")
			},
			heard{woken: why{}, quiet: why{}},
		},
		"a document that is saved, and calls somebody for the first time": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "for @eve").ID
				c.read("works")
				return c.save("ann", d, "for @eve, @works, @joe, @follows and @nobody")
			},
			heard{woken: why{"works": rule.Named, "joe": rule.Named, "follows": rule.Named}, quiet: why{}, missing: []string{"nobody"}},
		},
		"a document that calls again whom it called before": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.save("ann", d, "for @eve")
				c.save("ann", d, "for nobody")
				return c.save("ann", d, "for @eve")
			},
			heard{woken: why{}, quiet: why{}},
		},
		"a document that the user saves": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.save("user", d, "as I want it")
				return c.save("user", d, "as I want it, @eve")
			},
			heard{woken: why{"ann": rule.Changed, "eve": rule.Named}, quiet: why{}},
		},
		"a document that is given to somebody": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.read("works")
				return c.hand("ann", d, "works")
			},
			heard{woken: why{"works": rule.Given}, quiet: why{}},
		},
		"a document that is given to nobody": {
			func(c *cast) store.Posted { return c.hand("ann", c.document("ann", atX, "").ID, "") },
			heard{woken: why{}, quiet: why{}},
		},
		"a document that is dropped by one it was given to": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "@eve and @far").ID
				c.hand("ann", d, "joe")
				c.read("joe")
				c.read("eve")
				return c.drop("joe", d)
			},
			heard{woken: why{"eve": "dropped"}, quiet: why{}},
		},
		"a document that the user drops": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "@eve").ID
				c.read("eve")
				return c.drop("user", d)
			},
			heard{woken: why{"ann": "dropped", "eve": "dropped"}, quiet: why{}},
		},
		"a document that the user moves": {
			func(c *cast) store.Posted {
				return c.move("user", c.document("ann", atX, "").ID, store.Spot{Path: "/elsewhere"})
			},
			heard{woken: why{"ann": "moved"}, quiet: why{}},
		},
		"a document that who wrote it moves, for who has it": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.hand("ann", d, "eve")
				return c.move("ann", d, store.Spot{Path: "/elsewhere"})
			},
			heard{woken: why{"eve": "moved"}, quiet: why{}},
		},
		"a document that the user saves and moves at once": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				p, err := c.Change(c.t.Context(), store.Edit{By: c.by("user"), Item: d, Text: new("as I want it"), To: store.Spot{Path: "/elsewhere"}})
				ok(c.t, err)
				return p
			},
			heard{woken: why{"ann": rule.Changed}, quiet: why{}},
		},
		"a document that the user gives on": {
			func(c *cast) store.Posted { return c.hand("user", c.document("ann", atX, "").ID, "eve") },
			heard{woken: why{"ann": "givenon", "eve": rule.Given}, quiet: why{}},
		},
		"a document that the user gives to nobody": {
			func(c *cast) store.Posted { return c.hand("user", c.document("ann", atX, "").ID, "") },
			heard{woken: why{"ann": "givenon"}, quiet: why{}},
		},
		"a document that its owner moves": {
			func(c *cast) store.Posted {
				return c.move("ann", c.document("ann", atX, "").ID, store.Spot{Path: "/elsewhere"})
			},
			heard{woken: why{}, quiet: why{}},
		},
		"a document that is taken": {
			func(c *cast) store.Posted {
				d := c.document("ann", atX, "").ID
				c.hand("ann", d, "")
				return c.take("eve", d)
			},
			heard{woken: why{}, quiet: why{}},
		},
		"a private document that is given": {
			func(c *cast) store.Posted {
				return c.hand("ann", c.document("ann", store.Where{To: []string{"eve", "far"}}, "").ID, "far")
			},
			heard{woken: why{"far": rule.Given}, quiet: why{}},
		},
		"a document that is given to the user": {
			func(c *cast) store.Posted { return c.hand("ann", c.document("ann", atX, "").ID, "user") },
			heard{woken: why{"user": rule.Given}, quiet: why{}},
		},
		"a document that is given by an old name": {
			func(c *cast) store.Posted {
				_, err := c.Set(c.t.Context(), c.id["joe"], store.Details{Name: "jim"})
				ok(c.t, err)
				return c.hand("ann", c.document("ann", atX, "").ID, "joe")
			},
			heard{woken: why{"jim": rule.Given}, quiet: why{}},
		},
		"moved to a path": {
			func(c *cast) store.Posted {
				id := c.post("ann", store.Where{Path: "/elsewhere"}, "for @eve and @works").Item.ID
				return c.move("ann", id, store.Spot{Path: "/workspace/x"})
			},
			heard{woken: following, quiet: why{"works-above": rule.AtPath}},
		},
		"moved to a path where all have had it": {
			func(c *cast) store.Posted {
				return c.move("ann", c.post("ann", atX, "").Item.ID, store.Spot{Path: "/workspace/x/cmd"})
			},
			heard{woken: why{}, quiet: why{"works-below": rule.AtPath}},
		},
		"moved to where it lies already": {
			func(c *cast) store.Posted {
				return c.move("ann", c.post("ann", atX, "").Item.ID, store.Spot{Path: "/workspace/x"})
			},
			heard{woken: why{}, quiet: why{}},
		},
		"moved into something that somebody keeps and another one follows": {
			func(c *cast) store.Posted {
				root := c.document("eve", store.Where{Path: "/elsewhere"}, "").ID
				ok(c.t, c.Follow(c.t.Context(), c.id["far"], store.Spot{Item: root}))
				return c.move("ann", c.post("ann", store.Where{Path: "/elsewhere"}, "").Item.ID, store.Spot{Item: root})
			},
			heard{woken: why{"eve": rule.Keeps, "far": rule.Follows}, quiet: why{}},
		},
		"moved into one's own message": {
			func(c *cast) store.Posted {
				root := c.post("ann", atX, "@eve").Item.ID
				return c.move("ann", c.post("ann", store.Where{Path: "/elsewhere"}, "@eve").Item.ID, store.Spot{Item: root})
			},
			heard{woken: why{"follows": rule.Added, "follows-above": rule.Added}, quiet: why{"works": rule.Added, "works-above": rule.Added}},
		},
		"a document that its owner moves, for who wrote it": {
			func(c *cast) store.Posted {
				d := c.document("follows", store.Where{Path: "/elsewhere"}, "").ID
				c.hand("follows", d, "ann")
				return c.move("ann", d, store.Spot{Path: "/workspace/x"})
			},
			heard{woken: why{"follows-above": rule.Follows}, quiet: atPath},
		},
		"moved and changed at once": {
			func(c *cast) store.Posted {
				id := c.post("ann", store.Where{Path: "/elsewhere"}, "").Item.ID
				p, err := c.Change(c.t.Context(), store.Edit{By: c.by("ann"), Item: id, Text: new("for @eve and @follows"), To: store.Spot{Path: "/workspace/x"}})
				ok(c.t, err)
				return p
			},
			heard{woken: why{"eve": rule.Named, "follows": rule.Named, "follows-above": rule.Follows}, quiet: atPath},
		},
		"what is private, moved to the same agents": {
			func(c *cast) store.Posted {
				one := c.post("ann", store.Where{To: []string{"eve", "far"}}, "").Item.ID
				return c.move("far", c.post("far", store.Where{To: []string{"ann", "eve"}}, "").Item.ID, store.Spot{Item: one})
			},
			heard{woken: why{}, quiet: why{}},
		},
		"a private document that calls one who cannot read it": {
			func(c *cast) store.Posted { return c.save("ann", c.document("ann", toEve, "").ID, "for @joe") },
			heard{woken: why{}, quiet: why{}, cannot: []string{"joe"}},
		},
		"those whose names have ended hear of a path of theirs too, while they can come back": {
			func(c *cast) store.Posted {
				item := c.post("eve", atX, "").Item.ID
				c.forward(day)
				_, err := c.Caller(c.t.Context(), c.on("one", "ann"))
				ok(c.t, err)
				_, err = c.EndNames(c.t.Context())
				ok(c.t, err)
				c.reply("ann", item, "yes")
				return c.post("ann", atX, "@eve")
			},
			heard{woken: with(following, why{"eve": rule.Named}), quiet: atPath},
		},
		"one that can no longer come back is told as gone": {
			func(c *cast) store.Posted {
				item := c.post("eve", atX, "").Item.ID
				c.forward(day)
				_, err := c.Caller(c.t.Context(), c.on("one", "ann"))
				ok(c.t, err)
				_, err = c.EndNames(c.t.Context())
				ok(c.t, err)
				c.forward(3 * day)
				return c.reply("ann", item, "yes")
			},
			heard{woken: why{}, quiet: why{}, missing: []string{"eve"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := said(c.do(newCast(t))); !got.equal(c.want) {
				t.Errorf("heard by\n%+v\nwant\n%+v", got, c.want)
			}
		})
	}
}

// "`who`, the web page and the answer to a sender say since when."
func TestPosted_idle(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	registered := c.now()
	c.forward(time.Hour)
	ok(t, c.watched(c.session("joe")))
	_, err := c.Set(t.Context(), c.id["joe"], store.Details{Name: "jim"})
	ok(t, err)
	p := c.post("ann", store.Where{To: []string{"eve", "joe"}}, "")
	if eve := p.Woken[0]; eve.Name != "eve" || eve.Agent != c.id["eve"] || !eve.Idle.Equal(registered) || eve.Old != "" {
		t.Errorf("eve has no watcher: %+v", eve)
	}
	if jim := p.Woken[1]; jim.Name != "jim" || jim.Old != "joe" || !jim.Idle.IsZero() {
		t.Errorf("joe is jim now, and can be woken: %+v", jim)
	}
	c.end()
	_, err = c.Register(t.Context(), c.on("one", "ann"), store.Details{Name: "ann", Description: "is back"})
	ok(t, err)
	if eve := c.post("ann", store.Where{To: []string{"eve"}}, "").Woken[0]; !eve.Ended.Equal(c.now()) {
		t.Errorf("the name of eve ended just now: %+v", eve)
	}
}
