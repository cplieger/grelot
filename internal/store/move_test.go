//go:build linux

package store_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) moved(by string, id int64, to store.Spot) (store.Posted, error) {
	return c.Change(c.t.Context(), store.Edit{By: c.by(by), Item: id, To: to})
}

func (c *cast) move(by string, id int64, to store.Spot) store.Posted {
	c.t.Helper()
	p, err := c.moved(by, id, to)
	if err != nil {
		c.t.Fatalf("%s moves %d to %+v: %v", by, id, to, err)
	}
	return p
}

// chain puts items into each other, below a root or a new one, and gives them from the top down.
func (c *cast) chain(by string, where store.Where, levels int) []int64 {
	c.t.Helper()
	var all []int64
	for range levels {
		all = append(all, c.post(by, where, "").Item.ID)
		where = store.Where{Inside: all[len(all)-1]}
	}
	return all
}

// "It is told like a new item at the new place." "One save writes `root` and `depth` anew for all
// that lies in it, and works out both ends anew."
func TestMove(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	old := c.post("ann", atX, "").Item.ID
	c.forward(time.Hour)
	top := c.post("ann", store.Where{Inside: old}, "").Item.ID
	var lie []int64
	for i := range 199 {
		in := store.Where{Inside: top}
		if i%4 != 0 {
			in.Inside = lie[i-1]
		}
		if i%10 == 0 {
			lie = append(lie, c.document("ann", in, fmt.Sprintf("document %d", i)).ID)
		} else {
			lie = append(lie, c.post("ann", in, "").Item.ID)
		}
	}
	answer := c.reply("eve", top, "an answer").Item.ID
	c.forward(time.Hour)
	c.reply("joe", old, "the last word in the old one")
	other := c.post("eve", store.Where{Path: "/workspace/y"}, "").Item.ID
	inOther := c.post("eve", store.Where{Inside: other}, "").Item.ID
	before := c.show("ann", top)
	c.forward(10 * time.Hour)

	p := c.move("ann", top, store.Spot{Item: inOther})
	if p.Item.Root != other || p.Item.Parent != inOther || p.Item.Depth != 2 || p.Item.At.Path != "/workspace/y" || p.Item.Count != 200 {
		t.Errorf("moved: %+v", p.Item)
	}
	for _, m := range []struct {
		root  int64
		count int
		ends  time.Time
	}{{old, 1, c.now().Add(3 * day)}, {other, 202, time.Time{}}} {
		if got := c.show("ann", m.root).Item.Count; got != m.count || !c.ends(m.root).Equal(m.ends) {
			t.Errorf("%d holds %d and ends at %v, want %d and %v", m.root, got, c.ends(m.root), m.count, m.ends)
		}
	}
	after := c.show("ann", top)
	for i, was := range before.Inside {
		if now := after.Inside[i]; now.ID != was.ID || now.Root != other || now.Depth != was.Depth+1 || now.Parent != was.Parent || now.Answers != was.Answers || now.Text != was.Text || now.Document != was.Document {
			t.Fatalf("%+v is %+v now", was, now)
		}
	}
	if got := get[int](c.home, "select count(*) from items i left join items p on p.id = i.parent where i.root <> coalesce(p.root, i.id) or i.depth <> coalesce(p.depth + 1, 0)"); got != 0 {
		t.Errorf("%d items do not lie where their number says", got)
	}

	c.move("ann", top, store.Spot{Path: "/workspace/z"})
	if i := c.show("ann", top).Item; i.Root != top || i.Parent != 0 || i.Depth != 0 || i.At.Path != "/workspace/z" || i.Count != 200 {
		t.Errorf("at a path of its own it is %+v", i)
	}
	if i := c.show("eve", answer).Item; i.Answers != top || i.Root != top {
		t.Errorf("the answer is %+v", i)
	}
	c.move("ann", top, store.Spot{Path: "/workspace/q"})
	list, err := c.List(t.Context(), c.id["eve"], store.Which{At: "/workspace/q"}, store.Page{})
	ok(t, err)
	if !slices.Equal(ids(list.Items), []int64{top}) || c.show("ann", other).Item.Count != 1 {
		t.Errorf("at the last path lie %v", ids(list.Items))
	}
	_, err = c.moved("ann", top, store.Spot{})
	says(t, err, store.Invalid, store.Facts{Problem: errcode.FieldRequired})
}

// Who moves an answer to a path makes a root of it. What is said to it lies in it.
func TestMove_anAnswer(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	answer := c.reply("eve", root, "a thought of its own").Item.ID
	c.forward(5 * time.Hour)
	p := c.move("eve", answer, store.Spot{Path: "/workspace/y"})
	if p.Item.Answers != root || p.Item.Parent != 0 || !c.ends(answer).Equal(c.now().Add(3*day)) {
		t.Errorf("it is %+v, and ends %v", p.Item, c.ends(answer))
	}
	if said := c.reply("ann", answer, "yes").Item; said.Parent != answer || said.Root != answer || said.Depth != 1 {
		t.Errorf("an answer to it is %+v", said)
	}
}

func TestMove_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	deep := c.chain("ann", atX, 9)  // down to the last level
	three := c.chain("ann", atX, 3) // an item that holds two levels
	among := func(by string, to ...string) int64 { return c.post(by, store.Where{To: to}, "").Item.ID }
	private, same, alone, more := among("ann", "eve"), among("eve", "ann"), among("ann", "joe"), among("ann", "eve", "joe")
	users := c.post("user", store.Where{To: []string{"ann", "eve"}}, "").Item.ID
	part := c.post("eve", store.Where{Inside: private}, "").Item.ID
	everyone := c.post("ann", store.Where{Everyone: true}, "").Item.ID
	hidden := among("far", "joe")
	theirs := c.document("eve", atX, "").ID
	taken := c.post("ann", atX, "").Item.ID
	c.drop("ann", taken)
	free := c.document("far", atX, "").ID
	c.hand("far", free, "")
	c.put("update agents set ends_at = ends_at + ?", (60 * day).Milliseconds())
	at := func(item int64) store.Spot { return store.Spot{Item: item} }
	for name, b := range map[string]struct {
		by   string
		item int64
		to   store.Spot
		code errcode.Code // none for one that goes
		says store.Facts
	}{
		"into itself":                                      {"ann", three[0], at(three[0]), store.InItself, store.Facts{}},
		"into what lies in it":                             {"ann", three[0], at(three[2]), store.InItself, store.Facts{}},
		"deeper than there are levels":                     {"ann", three[0], at(deep[8]), store.TooDeep, store.Facts{Most: 8}},
		"deeper than there are levels, with what it holds": {"ann", three[0], at(deep[6]), store.TooDeep, store.Facts{Most: 8}},
		"just as deep as it can be":                        {"ann", three[0], at(deep[5]), "", store.Facts{}},
		"what is private, to a path":                       {"ann", private, store.Spot{Path: "/workspace/x"}, store.OtherReaders, store.Facts{}},
		"a part of what is private, to a path":             {"eve", part, store.Spot{Path: "/workspace/x"}, store.OtherReaders, store.Facts{}},
		"what is private, into what everybody can read":    {"ann", private, at(deep[0]), store.OtherReaders, store.Facts{}},
		"what is private, to other agents":                 {"ann", private, at(alone), store.OtherReaders, store.Facts{}},
		"what is private, to more agents":                  {"ann", private, at(more), store.OtherReaders, store.Facts{}},
		"what is private, to fewer agents":                 {"ann", more, at(private), store.OtherReaders, store.Facts{}},
		"what everybody can read, into something private":  {"ann", deep[8], at(private), store.OtherReaders, store.Facts{}},
		"what is private, to the same agents":              {"ann", private, at(same), "", store.Facts{}},
		"what is private, to the same agents and the user": {"eve", same, at(users), "", store.Facts{}},
		"what everyone was sent, to a path":                {"ann", everyone, store.Spot{Path: "/workspace/x"}, "", store.Facts{}},
		"into what one cannot read":                        {"ann", taken, at(hidden), store.TakenBack, store.Facts{}},
		"one's own, into what one cannot read":             {"ann", three[1], at(hidden), store.NoItem, store.Facts{Field: "in"}},
		"into what is not there":                           {"ann", three[1], at(9999), store.NoItem, store.Facts{Field: "in"}},
		"what one cannot read":                             {"ann", hidden, at(three[1]), store.NoItem, store.Facts{}},
		"what somebody else wrote":                         {"joe", three[1], store.Spot{Path: "/workspace/y"}, store.NotYours, store.Facts{Name: "ann"}},
		"a message, for the user":                          {"user", three[1], store.Spot{Path: "/workspace/y"}, store.NotYours, store.Facts{Name: "ann"}},
		"a document that somebody else has":                {"joe", theirs, store.Spot{Path: "/workspace/y"}, store.NotYours, store.Facts{Name: "eve"}},
		"a document, for the user":                         {"user", theirs, store.Spot{Path: "/workspace/y"}, "", store.Facts{}},
		"a document that nobody has":                       {"joe", free, store.Spot{Path: "/workspace/y"}, store.NotTaken, store.Facts{}},
		"a document that nobody has, for who wrote it":     {"far", free, store.Spot{Path: "/workspace/y"}, "", store.Facts{}},
		"both to a path and into an item":                  {"ann", three[1], store.Spot{Path: "/workspace/y", Item: deep[0]}, store.Invalid, store.Facts{Field: "in", Problem: errcode.FieldDuplicate}},
		"to what is no path":                               {"ann", three[1], store.Spot{Path: "workspace"}, store.Invalid, store.Facts{Field: "path", Problem: errcode.FieldMalformed}},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.dump()
			_, err := c.moved(b.by, b.item, b.to)
			if b.code == "" {
				ok(t, err)
				return
			}
			says(t, err, b.code, b.says)
			if c.dump() != before {
				t.Error("a refusal has changed something")
			}
		})
	}
}

// "What was sent to certain agents stays among them", also when it lies in another one now.
func TestMove_private(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	one := c.post("ann", store.Where{To: []string{"eve", "far"}}, "a secret").Item.ID
	two := c.post("far", store.Where{To: []string{"ann", "eve"}}, "another").Item.ID
	c.read("eve")
	c.move("ann", one, store.Spot{Item: two})
	for reader, sees := range map[string]bool{"eve": true, "far": true, "ann": true, "joe": false} {
		_, err := c.Show(t.Context(), c.by(reader), one, store.Part{})
		if (err == nil) != sees {
			t.Errorf("%s opens it: %v", reader, err)
		}
	}
	list, err := c.List(t.Context(), c.id["eve"], store.Which{With: "eve"}, store.Page{})
	ok(t, err)
	if !slices.Equal(ids(list.Items), []int64{two}) {
		t.Errorf("sent to eve are %v, want %d alone: the other one lies in it", ids(list.Items), two)
	}
	if e := c.ends(two); !e.IsZero() {
		t.Errorf("it ends at %v, and far has not read it", e)
	}
	c.read("ann")
	c.read("far")
	if e := c.ends(two); e.IsZero() {
		t.Error("everybody has read it, and it does not end")
	}
}

// "Without /tmp the store works": one statement changes more than 1,000 rows, and what SQLite
// writes for that lies beside the store.
func TestMove_large(t *testing.T) {
	c := newCast(t)
	top := c.post("ann", atX, "").Item.ID
	c.put(`with recursive n(i) as (select 1 union all select i + 1 from n where i < 5000)
		insert into items(root, parent, depth, author, title, text, said_at, created_at) select ?1, ?1, 1, ?2, 'a part', hex(randomblob(200)), 0, 0 from n`, top, c.id["ann"])
	other := c.post("ann", atX, "").Item.ID
	moved, seen := make(chan struct{}), make(chan []string)
	go func() {
		var all []string
		for {
			select {
			case <-moved:
				seen <- all
				return
			default:
				all = append(all, unnamed()...)
			}
		}
	}()
	c.move("ann", top, store.Spot{Item: other})
	close(moved)
	if got := c.show("ann", other).Item.Count; got != 5_001 {
		t.Errorf("%d items lie in it", got)
	}
	at := <-seen
	if want := filepath.Join(c.dir, "sqlite-live"); len(at) == 0 || slices.ContainsFunc(at, func(dir string) bool { return dir != want }) {
		slices.Sort(at)
		t.Errorf("SQLite writes its own files to %q, want %q", slices.Compact(at), want)
	}
}

// unnamed are the folders of the files that this process has open and that have no name any more, as
// those that SQLite writes for itself.
func unnamed() (all []string) {
	fds, _ := os.ReadDir("/proc/self/fd")
	for _, fd := range fds {
		p, _ := os.Readlink("/proc/self/fd/" + fd.Name())
		if p, is := strings.CutSuffix(p, " (deleted)"); is {
			all = append(all, filepath.Dir(p))
		}
	}
	return all
}
