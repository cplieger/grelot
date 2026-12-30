//go:build linux

package store_test

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

func (c *cast) ask(by string, where store.Where, a store.Ask) store.Item {
	c.t.Helper()
	p, err := c.Post(c.t.Context(), store.New{By: c.by(by), Where: where, Title: "a question", Text: "why?", Ask: &a})
	if err != nil {
		c.t.Fatalf("%s asks: %v", by, err)
	}
	return p.Item
}

func (c *cast) choose(by string, id int64, choice string) store.Posted {
	c.t.Helper()
	p, err := c.Reply(c.t.Context(), store.Reply{By: c.by(by), To: id, Choice: choice})
	if err != nil {
		c.t.Fatalf("%s chooses %q: %v", by, choice, err)
	}
	return p
}

// minute lets a minute pass, with all that it brings.
func (c *cast) minute() {
	c.t.Helper()
	c.forward(time.Minute)
	ok(c.t, c.Due(c.t.Context()))
}

// silent are those who were asked and have not answered.
func (c *cast) silent(id int64) (all []string) {
	c.t.Helper()
	for _, a := range c.show("user", id).Item.Question.Asked {
		if a.At.IsZero() {
			all = append(all, a.Name)
		}
	}
	return all
}

// waits are the questions that the list of what is one's own begins with, and fails unless the answer to every call counts
// as many.
func (c *cast) waits(name string) (all []int64) {
	c.t.Helper()
	l, err := c.List(c.t.Context(), c.id[name], store.Which{Mine: true}, store.Page{})
	ok(c.t, err)
	for _, i := range l.Items {
		if q := i.Question; q == nil || !q.Closed.IsZero() || !slices.ContainsFunc(q.Asked, func(a store.Asked) bool { return a.Name == name && a.Waits }) {
			break
		}
		all = append(all, i.ID)
	}
	slices.Sort(all)
	s, err := c.Standing(c.t.Context(), c.id[name], false)
	ok(c.t, err)
	if s.Questions != len(all) {
		c.t.Errorf("%d questions wait for %s, and its list begins with %v", s.Questions, name, all)
	}
	return all
}

// "`all` is, at the moment of posting, who follows the place or has it in its paths, without the one who asks. In something
// that was sent to certain agents it is those agents."
func TestAsk(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	x := []string{"follows", "follows-above", "works", "works-above"}
	work, private := c.task("ann", atX), c.post("ann", store.Where{To: []string{"eve", "user"}}, "").Item.ID
	for name, b := range map[string]struct {
		by    string
		where store.Where
		who   []string
		want  []string
	}{
		"all at a path":                      {"ann", atX, []string{"all"}, x},
		"without the one who asks":           {"works", atX, []string{"all"}, []string{"follows", "follows-above", "works-above"}},
		"in something that lies at a path":   {"eve", in(work), []string{"all"}, x},
		"among certain agents, not the user": {"ann", in(private), []string{"all"}, []string{"eve"}},
		"also who sent it":                   {"eve", in(private), []string{"all"}, []string{"ann"}},
		"certain agents, each once":          {"ann", atX, []string{"joe", "eve", "joe"}, []string{"eve", "joe"}},
		"the user":                           {"ann", atX, []string{"user"}, []string{"user"}},
		"of everyone, all":                   {"far", store.Where{Everyone: true}, []string{"all"}, []string{"ann", "eve", "follows", "follows-above", "joe", "works", "works-above", "works-below"}},
		"who is asked beside who it is sent": {"ann", store.Where{To: []string{"eve", "joe"}}, []string{"joe"}, []string{"joe"}},
		"the one who asks among those it is": {"ann", atX, []string{"ann", "joe"}, []string{"joe"}},
	} {
		t.Run(name, func(t *testing.T) {
			q := c.ask(b.by, b.where, store.Ask{Who: b.who})
			if got := c.silent(q.ID); !slices.Equal(got, b.want) {
				t.Errorf("asked are %v, want %v", got, b.want)
			}
			ends := c.now().Add(3 * day)
			if b.who[0] == "user" {
				ends = time.Time{}
			}
			if got := q.Question; !got.Closes.Equal(ends) || !got.Closed.IsZero() || !q.Ends.IsZero() || q.State != "" {
				t.Errorf("it closes %v and ends %v, want %v and never while it is open", got.Closes, q.Ends, ends)
			}
		})
	}
	c.post("ann", atX, "")
	c.agent("late", "/workspace/x")
	if q := c.ask("ann", store.Where{Path: "/elsewhere"}, store.Ask{Who: []string{"joe"}, Closes: 4 * time.Hour, Enough: 1}); !q.Question.Closes.Equal(c.now().Add(4*time.Hour)) || q.Question.Enough != 1 {
		t.Errorf("it says %+v", q.Question)
	}
}

func TestAsk_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	yesNo := []string{"yes", "no"}
	for name, b := range map[string]struct {
		where store.Where
		ask   store.Ask
		code  string
		field string
	}{
		"nobody follows or works there": {store.Where{Path: "/elsewhere"}, store.Ask{Who: []string{"all"}}, "nobody_there", "ask"},
		"only the one who asks":         {atX, store.Ask{Who: []string{"ann"}}, "nobody_there", "ask"},
		"the user and agents":           {atX, store.Ask{Who: []string{"eve", "user"}}, "invalid", "ask"},
		"a name nobody has":             {atX, store.Ask{Who: []string{"eve", "nobody"}}, "no_agent", "ask[1]"},
		"one who cannot read it":        {toEve, store.Ask{Who: []string{"eve", "joe"}}, "cannot_read", "ask[1]"},
		"nobody at all":                 {atX, store.Ask{}, "invalid", "ask"},
		"an end for the user":           {atX, store.Ask{Who: []string{"user"}, Closes: time.Hour}, "invalid", "closes_ms"},
		"one choice":                    {atX, store.Ask{Who: []string{"eve"}, Choices: []string{"yes"}}, "invalid", "choices"},
		"eleven choices":                {atX, store.Ask{Who: []string{"eve"}, Choices: strings.Split("a b c d e f g h i j k", " ")}, "invalid", "choices"},
		"a choice twice":                {atX, store.Ask{Who: []string{"eve"}, Choices: []string{"a", "b", "a"}}, "invalid", "choices[2]"},
		"a choice with a comma":         {atX, store.Ask{Who: []string{"eve"}, Choices: []string{"a", "b, c"}}, "invalid", "choices[1]"},
		"rows without choices":          {atX, store.Ask{Who: []string{"eve"}, Rows: 2}, "invalid", "rows"},
		"101 rows":                      {atX, store.Ask{Who: []string{"eve"}, Choices: yesNo, Rows: 101}, "invalid", "rows"},
	} {
		t.Run(name, func(t *testing.T) {
			before := c.dump()
			_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: b.where, Title: "t", Ask: &b.ask})
			e, is := err.(*store.Error)
			if !is || string(e.Code) != b.code || e.Field != b.field {
				t.Errorf("the error is %v, want %s at %s", err, b.code, b.field)
			}
			if c.dump() != before {
				t.Error("something was saved")
			}
		})
	}
	for name, n := range map[string]store.New{"work": {State: rule.StateOpen}, "a document": {Document: true}} {
		n.By, n.Where, n.Title, n.Ask = c.by("ann"), atX, "t", &store.Ask{Who: []string{"eve"}}
		_, err := c.Post(t.Context(), n)
		says(t, err, store.Invalid, store.Facts{Field: "ask", Problem: errcode.FieldDuplicate})
		_ = name
	}
}

// ballot is what the answers of each agent come to, in their order: "an agent's newest answer counts", and "a later one
// replaces the rows it names".
type ballot map[string][]string

func (b ballot) choose(name string, rows int, said map[int]string) {
	if b[name] == nil {
		b[name] = make([]string, rows)
	}
	for row, choice := range said {
		b[name][row] = choice
	}
}

func (c *cast) votes(t *testing.T, id int64, want ballot, asked ...string) {
	t.Helper()
	got := c.show("user", id).Item.Question.Asked
	if len(got) != len(asked) {
		t.Fatalf("%d were asked, want %v", len(got), asked)
	}
	for _, a := range got {
		if a.At.IsZero() != (want[a.Name] == nil) || !slices.Equal(a.Chosen, want[a.Name]) {
			t.Errorf("%s has chosen %q at %v, want %q", a.Name, a.Chosen, a.At, want[a.Name])
		}
	}
}

// Three agents and four rows: answers that change, one that never comes, and a name that ends.
func TestVote(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	q := c.ask("ann", atX, store.Ask{Who: []string{"eve", "joe", "far"}, Choices: []string{"yes", "no"}, Rows: 4, Closes: 2 * day}).ID
	want := ballot{}
	c.choose("eve", q, "yes")
	want.choose("eve", 4, map[int]string{0: "yes", 1: "yes", 2: "yes", 3: "yes"})
	c.votes(t, q, want, "eve", "joe", "far")
	c.choose("eve", q, "2 no, 3 no")
	want.choose("eve", 4, map[int]string{1: "no", 2: "no"})
	c.choose("eve", q, "2 yes")
	want.choose("eve", 4, map[int]string{1: "yes"})
	c.reply("joe", q, "I have to think") // no choice, so it does not count
	c.votes(t, q, want, "eve", "joe", "far")
	p, err := c.Reply(t.Context(), store.Reply{By: rule.Who{Agent: c.id["joe"], Helper: "scout"}, To: q, Choice: "1 no, 4 yes", Text: "since it is late"})
	ok(t, err)
	want.choose("joe", 4, map[int]string{0: "no", 3: "yes"})
	c.votes(t, q, want, "eve", "joe", "far")
	if got := c.show("ann", p.Item.ID).Item.Text; got != "1 no, 4 yes\n\nsince it is late" {
		t.Errorf("others read %q", got)
	}
	c.choose("joe", q, "3 no")
	c.drop("joe", p.Item.ID)
	delete(want, "joe")
	want.choose("joe", 4, map[int]string{2: "no"})
	c.votes(t, q, want, "eve", "joe", "far")
	c.forward(day)
	c.heard("ann", "joe")
	_, err = c.EndNames(t.Context()) // eve is gone, and what it said counts
	ok(t, err)
	c.votes(t, q, want, "eve", "joe", "far")
	c.forward(day)
	c.heard("ann", "joe")
	ok(t, c.Due(t.Context()))
	c.votes(t, q, want, "eve", "joe", "far")
	if got := c.show("ann", q).Item.Question.Closed; !got.Equal(c.now()) {
		t.Errorf("it is closed at %v, want %v", got, c.now())
	}
}

// Whatever is said and taken back in whatever order: what counts is what the answers come to that are left.
func TestVote_random(t *testing.T) {
	t.Parallel()
	for seed := range uint64(3) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			c, r := newCast(t), rand.New(rand.NewPCG(seed, 6))
			names, choices, rows := []string{"eve", "joe", "far"}, []string{"yes", "no", "later"}, 1+r.IntN(5)
			q := c.ask("ann", atX, store.Ask{Who: names, Choices: choices, Rows: rows}).ID
			type answer struct {
				id   int64
				who  string
				said map[int]string
			}
			var all []answer
			for range 20 {
				c.forward(time.Minute)
				a := answer{who: names[r.IntN(3)], said: map[int]string{}}
				switch n := r.IntN(10); {
				case n < 2 && len(all) > 0:
					i := r.IntN(len(all))
					c.drop(all[i].who, all[i].id)
					all = slices.Delete(all, i, i+1)
				case n < 3:
					c.reply(a.who, q, "a word")
				default:
					var said []string
					for _, row := range r.Perm(rows)[:1+r.IntN(rows)] {
						a.said[row] = choices[r.IntN(3)]
						said = append(said, fmt.Sprintf("%d %s", row+1, a.said[row]))
					}
					if one := choices[r.IntN(3)]; r.IntN(3) == 0 {
						said = []string{one}
						for row := range rows {
							a.said[row] = one
						}
					}
					a.id = c.choose(a.who, q, strings.Join(said, ", ")).Item.ID
					all = append(all, a)
				}
				want := ballot{}
				for _, a := range all {
					want.choose(a.who, rows, a.said)
				}
				c.votes(t, q, want, names...)
			}
		})
	}
}

func TestChoose_refused(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	vote := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Choices: []string{"yes", "no"}, Rows: 2, Closes: time.Hour}).ID
	words, message := c.ask("ann", atX, store.Ask{Who: []string{"eve"}}).ID, c.post("ann", atX, "").Item.ID
	try := func(by string, id int64, choice, code string) {
		t.Helper()
		_, err := c.Reply(t.Context(), store.Reply{By: c.by(by), To: id, Choice: choice})
		e, is := err.(*store.Error)
		if !is || string(e.Code) != code {
			t.Errorf("%s chooses %q in %d: %v, want %s", by, choice, id, err, code)
		}
		if code == "no_choice" && is && (!slices.Equal(e.Choices, []string{"yes", "no"}) || e.Rows != 2) {
			t.Errorf("the refusal says %q in %d rows", e.Choices, e.Rows)
		}
	}
	try("eve", vote, "maybe", "no_choice")
	try("eve", vote, "3 yes", "no_choice")
	try("joe", vote, "yes", "not_asked")
	try("eve", words, "yes", "no_vote")
	try("eve", message, "yes", "no_vote")
	c.forward(time.Hour) // its time is over, and no clock has run yet
	try("eve", vote, "yes", "closed")
}

// The rows of the table "Waking" that speak of questions: each done among all at a path, and by helpers among certain
// agents. ann asks eve, joe and far.
func TestWaking_questions(t *testing.T) {
	t.Parallel()
	type does = func(c *cast, q int64, by func(string) rule.Who)
	reply := func(name, text, choice string) does {
		return func(c *cast, q int64, by func(string) rule.Who) {
			_, err := c.Reply(c.t.Context(), store.Reply{By: by(name), To: q, Text: text, Choice: choice})
			ok(c.t, err)
		}
	}
	all := func(steps ...does) does {
		return func(c *cast, q int64, by func(string) rule.Who) {
			for _, do := range steps {
				do(c, q, by)
				c.forward(time.Second)
			}
		}
	}
	drop := func(name string, item int64) does { // the item that was posted so long after the question
		return func(c *cast, q int64, by func(string) rule.Who) {
			_, err := c.Drop(c.t.Context(), by(name), q+item, "")
			ok(c.t, err)
		}
	}
	pass := func(d time.Duration) does {
		return func(c *cast, _ int64, _ func(string) rule.Who) { c.forward(d); ok(c.t, c.Due(c.t.Context())) }
	}
	three, vote := store.Ask{Who: []string{"eve", "joe", "far"}}, store.Ask{Who: []string{"eve", "joe", "far"}, Choices: []string{"yes", "no"}}
	enough, user := store.Ask{Who: three.Who, Enough: 2, Closes: 4 * time.Hour}, store.Ask{Who: []string{"user"}}
	// Q stands for the question, and the numbers for what was said after it
	for name, b := range map[string]struct {
		ask    store.Ask
		before does
		do     does
		want   map[string]string
	}{
		"it is asked": {three, nil, nil, map[string]string{"eve": "asks Q", "joe": "asks Q", "far": "asks Q", "one it was sent to": "sent Q"}},
		"the first answers": {
			three, nil, reply("eve", "so", ""),
			map[string]string{"ann": "counted 1 quietly"},
		},
		"the last answers": {
			three, all(reply("eve", "so", ""), reply("far", "so", "")), reply("joe", "so", ""),
			map[string]string{"ann": "allanswered Q, counted 3 quietly"},
		},
		"one of them says something else": {
			three, all(reply("eve", "so", ""), reply("far", "so", ""), reply("joe", "so", "")), reply("joe", "or so", ""),
			map[string]string{"ann": "counted 4 quietly"},
		},
		"the number that was wanted": {
			enough, reply("eve", "so", ""), reply("joe", "so", ""),
			map[string]string{"ann": "counted 2 quietly, enoughanswered Q"},
		},
		"one who was not asked": {
			three, nil, reply("follows", "I think so", ""),
			map[string]string{"ann": "answered 1"},
		},
		"a word in place of a choice": {
			vote, nil, reply("eve", "what is yes?", ""),
			map[string]string{"ann": "answered 1"},
		},
		"an answer that names the one who asked": {
			three, nil, reply("eve", "@ann what do you mean?", ""),
			map[string]string{"ann": "named 1"},
		},
		"the end": {
			enough, reply("eve", "so", ""), pass(4 * time.Hour),
			map[string]string{"ann": "ended Q"},
		},
		"the end, after nobody has said anything": {
			enough, nil, pass(4 * time.Hour),
			map[string]string{"ann": "ended Q"},
		},
		"the end, long after all have answered": {
			enough, all(reply("eve", "so", ""), reply("far", "so", ""), reply("joe", "so", "")), pass(4 * time.Hour),
			map[string]string{"ann": "ended Q"},
		},
		"the end in the same minute as the last answer": {
			enough, all(reply("eve", "so", ""), reply("far", "so", ""), func(c *cast, _ int64, _ func(string) rule.Who) { c.forward(4*time.Hour - 10*time.Second) }), all(reply("joe", "so", ""), pass(time.Minute)),
			map[string]string{"ann": "allanswered Q, counted 3 quietly"},
		},
		"the end, right after one has changed a vote that all had given long before": {
			vote, all(reply("eve", "", "yes"), reply("far", "", "yes"), reply("joe", "", "yes"), pass(3*day-time.Minute)), all(reply("joe", "", "no"), pass(time.Minute)),
			map[string]string{"ann": "counted 4 quietly, ended Q"},
		},
		"the last takes its answer back and gives another": {
			three, all(reply("eve", "so", ""), reply("far", "so", ""), reply("joe", "so", "")), all(drop("joe", 3), reply("joe", "or so", "")),
			map[string]string{"ann": "counted 4 quietly, takenback 3 quietly"},
		},
		"the same at the number that was wanted": {
			enough, all(reply("eve", "so", ""), reply("far", "so", "")), all(drop("far", 2), reply("far", "or so", "")),
			map[string]string{"ann": "counted 3 quietly, takenback 2 quietly"},
		},
		"an answer after its end, before the clock has seen it": {
			enough, func(c *cast, _ int64, _ func(string) rule.Who) { c.forward(4 * time.Hour) }, reply("eve", "so", ""),
			map[string]string{"ann": "answered 1, ended Q"},
		},
		"the user answers": {
			user, nil, reply("user", "so", ""),
			map[string]string{"ann": "answered 1"},
		},
		"the one who asked closes it": {
			three, reply("eve", "so", ""), func(c *cast, q int64, by func(string) rule.Who) {
				_, err := c.Done(c.t.Context(), store.Hand{By: by("ann"), Item: q, Result: "so it is"})
				ok(c.t, err)
			},
			map[string]string{"eve": "closed Q quietly", "joe": "closed Q quietly", "far": "closed Q quietly"},
		},
		"and says so after its end": {
			enough, all(reply("eve", "so", ""), pass(4*time.Hour)), func(c *cast, q int64, by func(string) rule.Who) {
				_, err := c.Done(c.t.Context(), store.Hand{By: by("ann"), Item: q, Result: "so it is"})
				ok(c.t, err)
			},
			map[string]string{"eve": "closed Q quietly", "joe": "closed Q quietly", "far": "closed Q quietly"},
		},
		"the user closes it": {
			three, nil, func(c *cast, q int64, _ func(string) rule.Who) {
				_, err := c.Done(c.t.Context(), store.Hand{By: c.by("user"), Item: q, Result: "no"})
				ok(c.t, err)
			},
			map[string]string{"ann": "answered 1", "eve": "closed Q quietly", "joe": "closed Q quietly", "far": "closed Q quietly"},
		},
		"the user takes it back": {
			enough, all(reply("eve", "so", ""), reply("far", "so", "")), func(c *cast, q int64, _ func(string) rule.Who) { drop("user", 0)(c, q, c.by) },
			map[string]string{"ann": "dropped Q", "eve": "takenback Q", "joe": "takenback Q", "far": "takenback Q", "one it was sent to": "takenback Q"},
		},
		"it is taken back": {
			three, nil, func(c *cast, q int64, by func(string) rule.Who) {
				_, err := c.Drop(c.t.Context(), by("ann"), q, "")
				ok(c.t, err)
			},
			map[string]string{"eve": "takenback Q", "joe": "takenback Q", "far": "takenback Q", "one it was sent to": "takenback Q"},
		},
	} {
		for _, how := range []struct {
			place string
			at    store.Where
		}{{"at a path", store.Where{Path: "/elsewhere"}}, {"by helpers, among some", store.Where{To: []string{"eve", "joe", "far", "follows"}}}} {
			t.Run(name+", "+how.place, func(t *testing.T) {
				t.Parallel()
				c := newCast(t)
				by := c.by
				if how.at.To != nil {
					by = func(name string) rule.Who {
						if name == "user" {
							return c.by(name)
						}
						return rule.Who{Agent: c.id[name], Helper: "scout"}
					}
				}
				p, err := c.Post(t.Context(), store.New{By: by("ann"), Where: how.at, Title: "a question", Ask: &b.ask})
				ok(t, err)
				q, do := p.Item.ID, b.do
				if do == nil {
					do = func(*cast, int64, func(string) rule.Who) {}
				} else {
					if b.before != nil {
						b.before(c, q, by)
					}
					for name := range c.id {
						c.news(name)
					}
				}
				do(c, q, by)
				for name := range c.id {
					got := c.news(name)
					if name == "user" { // has nothing that says what it has read
						continue
					}
					if name == "follows" && how.at.To != nil {
						name = "one it was sent to"
					}
					var want []string
					for line := range strings.SplitSeq(b.want[name], ", ") {
						why, what, _ := strings.Cut(line, " ")
						what, quietly, _ := strings.Cut(what, " ")
						if n := 0; what == "Q" {
							what = fmt.Sprint(q)
						} else if _, err := fmt.Sscan(what, &n); err == nil {
							what = fmt.Sprint(q + int64(n))
						}
						if line != "" {
							want = append(want, strings.TrimSpace(why+" "+what+" "+quietly))
						}
					}
					slices.Sort(want)
					if !slices.Equal(got, want) {
						t.Errorf("%s hears %q, want %q", name, got, want)
					}
				}
			})
		}
	}
}

// "A question to the user leaves their list with their reply, comes back with a later word of somebody else in it, and is
// closed by `done`, or when three days have passed since their last word." It is not closed while it waits for them.
func TestQuestion_user(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	work := c.task("ann", atX)
	q := c.ask("ann", in(work), store.Ask{Who: []string{"user"}}).ID
	needs := c.task("ann", atX, q)
	c.take("eve", needs)
	is := func(when string, waits bool, closes time.Time) {
		t.Helper()
		if got := c.waits("user"); slices.Contains(got, q) != waits {
			t.Errorf("%s: %v waits for the user, want %d there = %t", when, got, q, waits)
		}
		if got := c.show("eve", q).Item.Question; !got.Closes.Equal(closes) || !got.Closed.IsZero() {
			t.Errorf("%s: it closes %v, closed %v, want %v", when, got.Closes, got.Closed, closes)
		}
	}
	pass := func(d time.Duration) {
		t.Helper()
		c.forward(d)
		c.put("update agents set ends_at = ? where ended_at is null", c.now().Add(90*day).UnixMilli())
		ok(t, c.Due(t.Context()))
	}
	pass(60 * day)
	is("after two months", true, time.Time{})
	word := c.reply("eve", q, "I would keep them").Item.ID
	is("eve has a word on it", true, time.Time{})
	answer := c.reply("user", word, "the old ones").Item.ID // which is a word in the question as well
	is("the user has answered", false, c.now().Add(3*day))
	pass(2 * day)
	c.reply("eve", answer, "all of them?")
	is("eve asks back", true, time.Time{})
	pass(5 * day)
	is("the user is away", true, time.Time{})
	later := c.reply("user", q, "yes, all").Item.ID
	last := c.now()
	is("the user has answered once more", false, last.Add(3*day))
	pass(time.Minute)
	c.drop("user", later)
	is("they take that back", true, time.Time{})
	c.reply("user", q, "all but one")
	is("and say it anew", false, c.now().Add(3*day))
	c.news("eve")
	c.news("ann")
	pass(3*day - time.Millisecond)
	is("before the three days are over", false, c.now().Add(time.Millisecond))
	c.stands("before", map[int64]rule.State{needs: rule.StateWaiting})
	pass(time.Millisecond)
	if got := c.show("eve", q).Item; got.Question.Closed.IsZero() || len(c.waits("user")) != 0 {
		t.Errorf("after three days it is %+v", got.Question)
	}
	c.stands("the word of the user is there", map[int64]rule.State{needs: rule.StateGiven})
	if got, want := c.news("eve"), []string{fmt.Sprint("needdone ", q), fmt.Sprint("starts ", needs)}; !slices.Equal(got, want) {
		t.Errorf("eve hears %v, want %v", got, want)
	}
	if got := c.news("ann"); len(got) != 0 { // the answer has woken it
		t.Errorf("ann hears %v", got)
	}
	c.sound(t, "all of it")
}

// "An agent's newest answer counts", and the user's too: what somebody says after it takes nothing of it away, and only lets
// the question wait for them again. The same is there for a year.
func TestQuestion_choiceOfTheUser(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	work := c.task("ann", atX)
	vote := c.ask("ann", in(work), store.Ask{Who: []string{"user"}, Choices: []string{"yes", "no"}}).ID
	words := c.ask("ann", in(work), store.Ask{Who: []string{"user"}}).ID
	for _, q := range []int64{vote, words} {
		c.reply("user", q, "I have to think")
	}
	if got := c.waits("user"); !slices.Equal(got, []int64{vote}) {
		t.Errorf("%v waits for the user, want %d: only a choice answers a vote", got, vote)
	}
	c.forward(time.Hour)
	c.choose("user", vote, "yes")
	c.reply("user", words, "the old ones")
	when := c.now()
	is := func(after string, waits bool) {
		t.Helper()
		for q, want := range map[int64][]string{vote: {"yes"}, words: nil} {
			a := c.show("ann", q).Item.Question.Asked[0]
			if !a.At.Equal(when) || !slices.Equal(a.Chosen, want) || a.Waits != waits {
				t.Errorf("%s: of %d it says %+v, want %q at %v, and that it waits: %t", after, q, a, want, when, waits)
			}
		}
	}
	is("the answer", false)
	c.forward(time.Hour)
	c.reply("ann", vote, "thanks")
	c.reply("ann", words, "thanks")
	is("a word of the one who asked", true)
	c.done("ann", vote)
	c.done("ann", words)
	is("closed", false)
	c.done("ann", work)
	c.passes(14 * day)
	is("ended", false)
	c.passes(300 * day)
	is("months later", false)
}

// "What the user says when they close a question is an answer of theirs": it stays when the one who asked says what came of it.
func TestQuestion_theUserCloses(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	work := c.task("ann", atX)
	q, over := c.ask("ann", in(work), store.Ask{Who: []string{"user"}}).ID, c.ask("ann", in(work), store.Ask{Who: []string{"user"}}).ID
	say := func(id int64, text string) store.Posted {
		t.Helper()
		p, err := c.Done(t.Context(), store.Hand{By: c.by("user"), Item: id, Result: text})
		ok(t, err)
		return p
	}
	c.done("ann", over)
	p := say(q, "yes, but keep the old ones")
	if i := p.Item; i.ID != q || i.Question.Closed.IsZero() || i.Question.Asked[0].At.IsZero() || i.Finisher != "user" || !maps.Equal(said(p).woken, why{"ann": rule.Answered}) {
		t.Errorf("closed it is %+v with %+v, and wakes %v", i, i.Question, said(p).woken)
	}
	say(over, "one thing more")
	c.done("ann", q)
	c.done("ann", over)
	is := func(when string) {
		t.Helper()
		for id, want := range map[int64]string{q: "yes, but keep the old ones", over: "one thing more"} {
			s := c.show("ann", id)
			if s.Item.Result != "it works" || len(s.Inside) != 1 || s.Inside[0].Text != want || s.Inside[0].Author != "user" {
				t.Errorf("%s: of %d there is %q and %+v, want it works and %q of the user", when, id, s.Item.Result, s.Inside, want)
			}
		}
	}
	is("the one who asked says what came of it")
	c.done("ann", work)
	c.passes(14 * day)
	is("ended")

	own := c.ask("user", atX, store.Ask{Who: []string{"eve"}}).ID
	if p = say(own, "so it is"); p.Item.Result != "so it is" || p.Item.Count != 0 {
		t.Errorf("their own question is %+v", p.Item)
	}
}

// "Closed is a question of agents at its end, and any question by `done` or `drop` of the one who asked. A reply after that is
// an ordinary word and is not counted." "`--needs` with the number of a question: met when it is closed, dropped like a
// dropped need."
func TestQuestion_closed(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	three := store.Ask{Who: []string{"eve", "joe"}}
	q := c.ask("ann", atX, three).ID
	needs := c.task("ann", atX, q)
	ok(t, c.watched(c.session("eve")))
	if got := c.waits("eve"); !slices.Equal(got, []int64{q}) {
		t.Errorf("%v waits for eve, want %d", got, q)
	}
	c.reply("eve", q, "so")
	if len(c.waits("eve"))+1 != len(c.waits("joe")) {
		t.Errorf("%v waits for eve and %v for joe", c.waits("eve"), c.waits("joe"))
	}
	for _, by := range []string{"eve", "joe"} {
		_, err := c.Done(t.Context(), store.Hand{By: c.by(by), Item: q, Result: "x"})
		refused(t, err, store.NotYours)
		_, err = c.Drop(t.Context(), c.by(by), q, "")
		refused(t, err, store.NotYours)
	}
	c.stands("open", map[int64]rule.State{needs: rule.StateWaiting})
	if n := c.show("ann", needs).Item.Needs[0]; !n.Question || n.State != rule.StateOpen || n.Title != "a question" {
		t.Errorf("it needs %+v", n)
	}
	c.forward(2 * time.Hour) // later than a message can be changed
	p := c.done("ann", q)
	if p.Item.Result != "it works" || p.Item.Finisher != "ann" || !p.Item.Question.Closed.Equal(c.now()) || !p.Item.Ends.Equal(c.now().Add(3*day)) {
		t.Errorf("closed it is %+v, %+v", p.Item, p.Item.Question)
	}
	if len(c.waits("joe")) != 0 {
		t.Error("it still waits for joe")
	}
	c.stands("closed", map[int64]rule.State{needs: rule.StateFree})
	c.reply("joe", q, "too late")
	if got := c.silent(q); !slices.Equal(got, []string{"joe"}) {
		t.Errorf("%v have not answered, want joe: that was after its end", got)
	}
	_, err := c.Drop(t.Context(), c.by("ann"), q, "")
	refused(t, err, store.WasClosed)
	c.forward(day)
	if p = c.done("ann", q); p.Item.Result != "it works" {
		t.Errorf("its sentence is %q", p.Item.Result)
	}
	c.stands("a new sentence", map[int64]rule.State{needs: rule.StateFree})

	back := c.ask("ann", atX, three).ID
	needs = c.task("ann", atX, back)
	c.forward(2 * time.Hour)
	p, err = c.Drop(t.Context(), c.by("ann"), back, "it is clear now")
	ok(t, err)
	if want := []store.Stuck{{Item: needs, Needs: back, State: rule.StateDropped}}; !slices.Equal(p.Stuck, want) {
		t.Errorf("the answer says %+v, want %+v", p.Stuck, want)
	}
	if i := c.show("eve", back).Item; !i.TakenBack || i.Title != "a question" || i.Text != "why?" || i.Result != "it is clear now" || i.Question.Closed.IsZero() {
		t.Errorf("taken back it is %+v", i)
	}
	c.stands("taken back", map[int64]rule.State{needs: rule.StateWaiting})
	_, err = c.Done(t.Context(), store.Hand{By: c.by("ann"), Item: back, Result: "x"})
	refused(t, err, store.TakenBack)
	c.sound(t, "all of it")
}

// "Closed is a question of agents at its end": from that time on, also before the clock has seen it, for whatever somebody does
// with it.
func TestQuestion_isOver(t *testing.T) {
	t.Parallel()
	for name, do := range map[string]func(c *cast, q, answer int64){
		"who has not answered does":  func(c *cast, q, _ int64) { c.reply("joe", q, "too late") },
		"in what lies in it":         func(c *cast, _, answer int64) { c.reply("joe", answer, "too late") },
		"an answer is taken back":    func(c *cast, _, answer int64) { c.drop("eve", answer) },
		"something is put into it":   func(c *cast, q, _ int64) { c.post("joe", in(q), "") },
		"the clock comes":            func(c *cast, _, _ int64) { ok(c.t, c.Due(c.t.Context())) },
		"somebody follows, and then": func(c *cast, q, _ int64) { c.reply("follows", q, "a word"); c.reply("joe", q, "too late") },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCast(t)
			q := c.ask("ann", atX, store.Ask{Who: []string{"eve", "joe"}, Closes: 30 * time.Minute}).ID
			answer := c.reply("eve", q, "so").Item.ID
			c.forward(30 * time.Minute)
			do(c, q, answer)
			if i := c.show("ann", q).Item; !i.Question.Closed.Equal(c.now()) || i.Ends.IsZero() || !slices.Equal(c.silent(q), []string{"joe"}) {
				t.Errorf("it is %+v, ends %v, and %v have not answered, want it closed without joe", i.Question, i.Ends, c.silent(q))
			}
		})
	}
	c := newCast(t)
	q := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: 30 * time.Minute}).ID
	c.forward(30*time.Minute - time.Millisecond)
	if i := c.show("eve", q).Item; !i.Question.Closed.IsZero() || !i.Can(c.by("ann"), c.now()).Closes {
		t.Errorf("before its time it is %+v", i.Question)
	}
	c.forward(time.Millisecond)
	if i := c.show("eve", q).Item; !i.Question.Closed.Equal(c.now()) || i.Question.Asked[0].Waits || i.Can(c.by("ann"), c.now()).Closes || i.Can(c.by("ann"), c.now()).Drop == nil {
		t.Errorf("its time is over, and it is %+v", i.Question)
	}
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: q, Ask: &store.Ask{Closes: day}})
	refused(t, err, store.WasClosed)
	_, err = c.Drop(t.Context(), c.by("ann"), q, "")
	refused(t, err, store.WasClosed)
	c.news("ann")
	if p := c.done("ann", q); p.Item.Result != "it works" || len(c.news("ann")) != 0 {
		t.Errorf("it is %+v, and ann hears of it", p.Item)
	}
}

// The one who asked has heard that all have answered, an hour before the end. A clock that is put back by that hour takes both
// along, so the end is told all the same.
func TestQuestion_clockIsPutBack(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	q := c.ask("ann", atX, store.Ask{Who: []string{"eve"}, Closes: time.Hour}).ID
	c.reply("eve", q, "so")
	c.news("ann")
	c.clock.forward(-time.Hour)
	ok(t, c.Beat(t.Context()))
	c.forward(time.Hour)
	ok(t, c.Due(t.Context()))
	if got := c.news("ann"); !slices.Equal(got, []string{fmt.Sprintf("ended %d", q)}) {
		t.Errorf("ann hears %q, want that it has ended", got)
	}
}

// "`change --ask` makes a message of one's own a question within the hour, as its words can be changed; after that one asks
// anew. Who is asked is fixed from then on."
func TestChange_ask(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	id, late := c.post("ann", atX, "hello").Item.ID, c.post("ann", atX, "").Item.ID
	eve := &store.Ask{Who: []string{"eve"}, Closes: time.Hour}
	for _, name := range []string{"eve", "follows"} {
		c.news(name)
	}
	for name, b := range map[string]struct {
		by   string
		e    store.Edit
		code string
	}{
		"somebody else's": {"eve", store.Edit{Item: id, Ask: eve}, "not_yours"},
		"without anybody": {"ann", store.Edit{Item: id, Ask: &store.Ask{Closes: time.Hour}}, "invalid"},
		"and work":        {"ann", store.Edit{Item: id, Ask: eve, State: rule.StateOpen}, "invalid"},
		"work":            {"ann", store.Edit{Item: c.task("ann", atX), Ask: eve}, "no_message"},
	} {
		b.e.By = c.by(b.by)
		_, err := c.Change(t.Context(), b.e)
		if e, is := err.(*store.Error); !is || string(e.Code) != b.code {
			t.Errorf("%s: %v, want %s", name, err, b.code)
		}
	}
	c.news("follows")
	p := c.edit("ann", store.Edit{Item: id, Ask: eve})
	if !maps.Equal(said(p).woken, why{"eve": rule.Asks}) || !p.Item.Question.Closes.Equal(c.now().Add(time.Hour)) {
		t.Errorf("woken are %v, and it is %+v", said(p).woken, p.Item.Question)
	}
	if got := c.news("follows"); len(got) != 0 {
		t.Errorf("who follows the place hears %v, and nothing was said", got)
	}
	_, err := c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Ask: &store.Ask{Who: []string{"joe"}}})
	refused(t, err, store.NoMessage)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("eve"), Item: id, Ask: &store.Ask{Closes: time.Hour}})
	refused(t, err, store.NotYours)
	c.edit("ann", store.Edit{Item: id, Text: new("hello?")}) // its words are those of a message
	c.forward(30 * time.Minute)
	if p = c.edit("ann", store.Edit{Item: id, Ask: &store.Ask{Closes: 2 * day}}); !p.Item.Question.Closes.Equal(c.now().Add(2 * day)) {
		t.Errorf("it closes %v, want two days from now", p.Item.Question.Closes)
	}
	c.forward(time.Hour)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: late, Ask: eve})
	refused(t, err, store.HourOver)
	c.move("ann", id, store.Spot{Path: "/workspace/y"})
	c.done("ann", id)
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: id, Ask: &store.Ask{Closes: time.Hour}})
	refused(t, err, store.WasClosed)
}

// "Answers stay with their question: they cannot be moved out of it", nor can anything that holds one.
func TestMove_outOfAQuestion(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	theirs, agents := c.ask("ann", atX, store.Ask{Who: []string{"user"}}).ID, c.ask("ann", atX, store.Ask{Who: []string{"eve", "joe"}}).ID
	other := c.post("ann", atX, "").Item.ID
	remark := c.post("eve", in(theirs), "a remark").Item.ID
	yes, onRemark := c.reply("user", theirs, "yes").Item.ID, c.reply("user", remark, "and that too").Item.ID
	ask := c.ask("eve", in(theirs), store.Ask{Who: []string{"user"}}).ID // with an answer of its own
	c.reply("user", ask, "no")
	answer := c.reply("eve", agents, "so").Item.ID
	inIt, task := c.post("eve", in(agents), "").Item.ID, c.task("ann", in(theirs))
	for name, b := range map[string]struct {
		by   string
		item int64
		to   store.Spot
		code string // empty where it can go
	}{
		"an answer, to a path":                      {"eve", answer, store.Spot{Path: "/workspace/x"}, "answer_stays"},
		"an answer, into another item":              {"eve", answer, store.Spot{Item: other}, "answer_stays"},
		"an answer, into another question":          {"eve", answer, store.Spot{Item: theirs}, "answer_stays"},
		"an answer, further down in it":             {"eve", answer, store.Spot{Item: inIt}, ""},
		"what the user said, to a path":             {"user", yes, store.Spot{Path: "/workspace/x"}, "answer_stays"},
		"what the user said to something in it":     {"user", onRemark, store.Spot{Item: other}, "answer_stays"},
		"what they said something to":               {"eve", remark, store.Spot{Item: other}, "answer_stays"},
		"a question with their answer":              {"eve", ask, store.Spot{Path: "/workspace/x"}, ""},
		"work that nobody has answered with":        {"ann", task, store.Spot{Path: "/workspace/x"}, ""},
		"the question itself, with all its answers": {"ann", theirs, store.Spot{Item: other}, ""},
	} {
		_, err := c.moved(b.by, b.item, b.to)
		if e, is := err.(*store.Error); is && string(e.Code) != b.code || !is && (err != nil || b.code != "") {
			t.Errorf("%s: %v, want %q", name, err, b.code)
		}
	}
}

// "No question stands on the eighth level", for its answers have to lie in it.
func TestAsk_tooDeep(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	at := []int64{c.post("ann", atX, "").Item.ID}
	for range 8 {
		at = append(at, c.post("ann", in(at[len(at)-1]), "").Item.ID)
	}
	eve := &store.Ask{Who: []string{"eve"}}
	_, err := c.Post(t.Context(), store.New{By: c.by("ann"), Where: in(at[7]), Title: "t", Ask: eve})
	says(t, err, store.TooDeep, store.Facts{Field: "ask", Most: 8})
	_, err = c.Change(t.Context(), store.Edit{By: c.by("ann"), Item: at[8], Ask: eve})
	says(t, err, store.TooDeep, store.Facts{Field: "ask", Most: 8})
	q := c.ask("ann", in(at[6]), *eve).ID
	if answer := c.reply("eve", q, "so").Item; answer.Parent != q || answer.Depth != 8 {
		t.Errorf("an answer to it is %+v", answer)
	}
	bare := c.ask("ann", atX, *eve).ID
	_, err = c.moved("ann", bare, store.Spot{Item: at[7]})
	says(t, err, store.TooDeep, store.Facts{Most: 8})
	c.move("ann", bare, store.Spot{Item: at[6]})
}

// "An answer with a choice is not changed in its words, one answers again." It can be taken back like any other.
func TestChange_answerWithAChoice(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	q := c.ask("ann", atX, store.Ask{Who: []string{"eve", "joe"}, Choices: []string{"yes", "no"}}).ID
	answer := c.choose("eve", q, "yes").Item.ID
	stays := func(when string) {
		t.Helper()
		for name, e := range map[string]store.Edit{
			"its text": {Text: new("no")}, "its title": {Title: new("no")}, "work": {State: rule.StateOpen, Title: new("t")}, "a document": {Document: true, Title: new("t"), Text: new("no")},
			"a question": {Ask: &store.Ask{Who: []string{"joe"}}},
		} {
			e.By, e.Item = c.by("eve"), answer
			_, err := c.Change(t.Context(), e)
			if e, is := err.(*store.Error); !is || string(e.Code) != "voted" || !slices.Equal(e.Items, []int64{q}) {
				t.Errorf("%s: %s: %v, want voted, and the question", when, name, err)
			}
		}
	}
	stays("at once")
	c.votes(t, q, ballot{"eve": {"yes"}}, "eve", "joe")
	c.drop("eve", answer)
	c.votes(t, q, ballot{}, "eve", "joe")
	answer = c.choose("eve", q, "no").Item.ID
	c.forward(2 * time.Hour)
	stays("after the hour")
	c.change("eve", c.reply("eve", q, "since it is late").Item.ID, "since it is early")
}

// An open question keeps what it lies in, and its end counts as a word there.
func TestSweep_question(t *testing.T) {
	t.Parallel()
	c := newCast(t)
	root := c.post("ann", atX, "").Item.ID
	q := c.ask("ann", in(root), store.Ask{Who: []string{"eve"}, Closes: 40 * day}).ID
	stay := func(d time.Duration) {
		t.Helper()
		c.forward(d)
		ok(t, c.Due(t.Context()))
		if gone := c.sweep(); len(gone) != 0 {
			t.Fatalf("%v are gone", gone)
		}
	}
	stay(40*day - time.Millisecond)
	stay(time.Millisecond)
	c.lasts(root, 3*day)
	if n := get[int](c.home, "select count(*) from items where id = ?", q); n != 0 {
		t.Error("the question is still there")
	}
}
