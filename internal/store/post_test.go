//go:build linux

package store_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func TestPost_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	alone := c.agentOn("three", "alone")
	inside := c.post("ann", atX, "").Item.ID
	for name, b := range map[string]struct {
		change func(*store.New)
		code   errcode.Code
		facts  store.Facts
	}{
		"no place":                          {func(n *store.New) { n.Where = store.Where{} }, store.Invalid, store.Facts{Field: "path", Problem: errcode.FieldRequired}},
		"two places":                        {func(n *store.New) { n.Where.Everyone = true }, store.Invalid, store.Facts{Field: "everyone", Problem: errcode.FieldDuplicate}},
		"a path that is not whole":          {func(n *store.New) { n.Where.Path = "x" }, store.Invalid, store.Facts{Field: "path", Problem: errcode.FieldMalformed}},
		"no title":                          {func(n *store.New) { n.Title = " " }, store.Invalid, store.Facts{Field: "title", Problem: errcode.FieldRequired}},
		"a title of 201 characters":         {func(n *store.New) { n.Title = strings.Repeat("é", 201) }, store.Invalid, store.Facts{Field: "title", Problem: errcode.FieldRange, Most: 200, Of: errcode.RangeCharacters}},
		"a title of two lines":              {func(n *store.New) { n.Title = "a\nb" }, store.Invalid, store.Facts{Field: "title", Problem: errcode.FieldMalformed}},
		"a text over 64 KiB":                {func(n *store.New) { n.Text = strings.Repeat("a", 64<<10+1) }, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldRange, Most: 65536, Of: errcode.RangeBytes}},
		"a text that is none":               {func(n *store.New) { n.Text = "\xff" }, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldMalformed}},
		"a text with a zero in it":          {func(n *store.New) { n.Text = "a\x00b" }, store.Invalid, store.Facts{Field: "text", Problem: errcode.FieldMalformed}},
		"to nobody who is there":            {func(n *store.New) { n.Where = store.Where{To: []string{"nobody", "none"}} }, store.NoAgent, store.Facts{Field: "to"}},
		"into an item that is not there":    {func(n *store.New) { n.Where = store.Where{Inside: 99} }, store.NoItem, store.Facts{}},
		"here, where nobody else is":        {func(n *store.New) { n.By.Agent, n.Where = alone, store.Where{Here: true} }, store.NoAgent, store.Facts{Field: "here"}},
		"here, by the user":                 {func(n *store.New) { n.By.Agent, n.Where = rule.User, store.Where{Here: true} }, store.Invalid, store.Facts{Field: "here", Problem: errcode.FieldUnknown}},
		"a time less than none":             {func(n *store.New) { n.Keep = -time.Hour }, store.Invalid, store.Facts{Field: "keep_ms", Problem: errcode.FieldMalformed}},
		"a time for something inside":       {func(n *store.New) { n.Where, n.Keep = store.Where{Inside: inside}, time.Hour }, store.Invalid, store.Facts{Field: "keep_ms", Problem: errcode.FieldUnknown}},
		"by nobody":                         {func(n *store.New) { n.By.Agent = 99 }, store.NotRegistered, store.Facts{}},
		"by a helper that has no real name": {func(n *store.New) { n.By.Helper = "A b" }, store.Invalid, store.Facts{Field: "helper", Problem: errcode.FieldMalformed}},
	} {
		t.Run(name, func(t *testing.T) {
			n := store.New{By: c.by("ann"), Where: atX, Title: "t", Text: "x"}
			b.change(&n)
			before := get[int64](c.home, "select count(*) from items")
			_, err := c.Post(t.Context(), n)
			says(t, err, b.code, b.facts)
			if after := get[int64](c.home, "select count(*) from items"); after != before {
				t.Errorf("%d items, there were %d", after, before)
			}
		})
	}
	if _, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: atX, Title: strings.Repeat("é", 200), Text: strings.Repeat("a", 64<<10)}); err != nil {
		t.Errorf("a title of 200 characters and a text of 64 KiB: %v", err)
	}
}

// "The same text to a second agent one by one: the answer says once that '@a,@b' reaches both."
func TestPost_oneByOne(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	send := func(to ...string) string { t.Helper(); return c.post("ann", store.Where{To: to}, "the same").Same }
	for i, b := range []struct {
		to   []string
		want string
	}{{[]string{"eve"}, ""}, {[]string{"eve"}, ""}, {[]string{"joe"}, "eve"}, {[]string{"far"}, ""}} {
		if got := send(b.to...); got != b.want {
			t.Errorf("post %d, to %v: %q, want %q", i+1, b.to, got, b.want)
		}
	}
	c.post("ann", store.Where{To: []string{"eve"}}, "for an hour")
	c.forward(time.Hour)
	if p := c.post("ann", store.Where{To: []string{"joe"}}, "for an hour"); p.Same != "" {
		t.Errorf("an hour later: %q had it too", p.Same)
	}
	send("eve")
	for name, p := range map[string]store.Posted{
		"another text":           c.post("ann", store.Where{To: []string{"joe"}}, "another"),
		"at a path":              c.post("ann", atX, "the same"),
		"to two":                 c.post("ann", store.Where{To: []string{"joe", "far"}}, "the same"),
		"by another":             c.post("works", store.Where{To: []string{"joe"}}, "the same"),
		"in answer to something": c.reply("ann", c.post("joe", store.Where{To: []string{"ann"}}, "").Item.ID, "the same"),
	} {
		if p.Same != "" {
			t.Errorf("%s: %q had it too", name, p.Same)
		}
	}
}

func TestPost_toSome(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	p := c.post("ann", store.Where{To: []string{"nobody", "eve", "eve/scout", "eve"}}, "")
	if !slices.Equal(p.Missing, []string{"nobody"}) || len(p.Woken) != 1 {
		t.Errorf("one of two is there: %+v", p)
	}
	if n := get[int64](c.home, "select count(*) from receivers where item = ?", p.Item.ID); n != 1 {
		t.Errorf("%d receivers, want 1", n)
	}
}

type spot struct {
	parent, answers *int64
	root            int64
	depth           int
}

func (c *cast) lies(id int64) spot {
	return spot{
		get[*int64](c.home, "select parent from items where id = ?", id), get[*int64](c.home, "select answers from items where id = ?", id),
		get[int64](c.home, "select root from items where id = ?", id), get[int](c.home, "select depth from items where id = ?", id),
	}
}

func (s spot) is(root, parent, answers int64, depth int) bool {
	same := func(p *int64, v int64) bool { return p == nil && v == 0 || p != nil && *p == v }
	return s.root == root && same(s.parent, parent) && same(s.answers, answers) && s.depth == depth
}

// "An answer to an answer lies beside it, in the same item, and names the number
// it answers. So only what is posted into something goes one level down, eight at
// most."
func TestReply_flat(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	one := c.reply("eve", root, "yes").Item.ID
	two := c.reply("joe", one, "no").Item.ID
	three := c.reply("eve", two, "why").Item.ID
	inside := c.post("joe", store.Where{Inside: root}, "").Item.ID
	in := c.reply("eve", inside, "yes").Item.ID
	task := c.work(c.reply("eve", root, "somebody should").Item.ID, "joe")
	ofTask := c.reply("ann", task, "good").Item.ID
	for name, b := range map[string]struct {
		id, parent, answers int64
		depth               int
	}{
		"the root":                         {root, 0, 0, 0},
		"an answer":                        {one, root, root, 1},
		"an answer to it":                  {two, root, one, 1},
		"and to that":                      {three, root, two, 1},
		"put inside":                       {inside, root, 0, 1},
		"an answer to what lies inside":    {in, inside, inside, 2},
		"an answer that has become a task": {ofTask, task, task, 2},
	} {
		if at := c.lies(b.id); !at.is(root, b.parent, b.answers, b.depth) {
			t.Errorf("%s lies at %+v, want %+v", name, at, b)
		}
	}
	at := root
	for range 8 {
		at = c.post("ann", store.Where{Inside: at}, "").Item.ID
	}
	if got := c.lies(at); got.depth != 8 {
		t.Fatalf("eight levels down is %d", got.depth)
	}
	_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: store.Where{Inside: at}, Title: "t"})
	says(t, err, store.TooDeep, store.Facts{Most: 8})
	last := c.reply("eve", at, "can still be answered").Item.ID
	if got := c.lies(last); !got.is(root, *c.lies(at).parent, at, 8) {
		t.Errorf("an answer to the last level lies at %+v, want beside it", got)
	}
}

func TestReply_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	open := c.post("ann", atX, "").Item.ID
	private := c.post("ann", store.Where{To: []string{"eve"}}, "").Item.ID
	for name, b := range map[string]struct {
		r    store.Reply
		code errcode.Code
	}{
		"nothing said":             {store.Reply{By: c.by("eve"), To: open, Text: "\n "}, store.Invalid},
		"too much said":            {store.Reply{By: c.by("eve"), To: open, Text: strings.Repeat("a", 64<<10+1)}, store.Invalid},
		"to nothing":               {store.Reply{By: c.by("eve"), To: 99, Text: "x"}, store.NoItem},
		"to what it cannot read":   {store.Reply{By: c.by("joe"), To: private, Text: "x"}, store.NoItem},
		"by one that is not there": {store.Reply{By: rule.Who{Agent: 99}, To: open, Text: "x"}, store.NotRegistered},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := c.Reply(t.Context(), b.r)
			refused(t, err, b.code)
		})
	}
	c.reply("user", private, "the user can")
}
