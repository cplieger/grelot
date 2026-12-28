//go:build linux

package store

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/grelot/internal/rule"
)

// Where is where something new is put, just one of these.
type Where struct {
	Path     string
	To       []string // certain agents by name, or the user
	Inside   int64    // another item
	Here     bool     // all agents on the author's machine, named one by one now
	Everyone bool
}

// New is something to put somewhere.
type New struct {
	By    rule.Who
	Title string
	Text  string
	Where Where
	Keep  time.Duration // how long a message stays after the last word in it, when not [rule.MessageLasts]
}

// Reply is something to say to an item.
type Reply struct {
	By   rule.Who
	Text string
	To   int64
}

// Posted is what became of it.
type Posted struct {
	Woken   []Told
	Quiet   []Told   // who finds it in the inbox without being woken
	Cannot  []string // who is called in it and cannot read it
	Missing []string // who is called, or would have heard of it, and is not there any more
	Item    int64
}

// Told is one who hears of an item.
type Told struct {
	Idle  time.Time // since when no message can wake it, zero while one can
	Ended time.Time // when its name ended: it reads this when it comes back
	Name  string
	Old   string // the name it was called by, when that is an old one
	Why   rule.Why
	Agent int64
}

// Post puts a new item somewhere.
func (s *Store) Post(ctx context.Context, n New) (Posted, error) {
	if err := n.check(); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		me, err := w.speaker(ctx, n.By)
		if err != nil {
			return Posted{}, err
		}
		calls, err := w.called(ctx, append(rule.Names(n.Title), rule.Names(n.Text)...))
		if err != nil {
			return Posted{}, err
		}
		if n.Where.Inside == 0 {
			return w.postAt(ctx, me, n, calls)
		}
		in, err := w.item(ctx, n.By.Agent, n.Where.Inside)
		if err != nil {
			return Posted{}, err
		}
		if in.depth == rule.MaxDepth {
			return Posted{}, refuse(Invalid, "item %d lies %d levels down, and nothing goes deeper: `grelot reply %d`, or put it into an item above", in.id, rule.MaxDepth, in.id)
		}
		return w.add(ctx, in, leaf{by: n.By, title: n.Title, text: n.Text, parent: in.id, depth: in.depth + 1}, calls)
	})
}

// Reply says something to an item. An answer to an answer lies beside it.
func (s *Store) Reply(ctx context.Context, r Reply) (Posted, error) {
	if strings.TrimSpace(r.Text) == "" {
		return Posted{}, refuse(Invalid, "an answer needs a text")
	}
	if err := checkText(r.Text); err != nil {
		return Posted{}, err
	}
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		if _, err := w.speaker(ctx, r.By); err != nil {
			return Posted{}, err
		}
		to, err := w.item(ctx, r.By.Agent, r.To)
		if err != nil {
			return Posted{}, err
		}
		calls, err := w.called(ctx, rule.Names(r.Text))
		if err != nil {
			return Posted{}, err
		}
		l := leaf{by: r.By, text: r.Text, answers: to.id, parent: to.id, depth: to.depth + 1}
		if (to.answers != 0 && !to.holds) || to.depth == rule.MaxDepth {
			l.parent, l.depth = to.parent, to.depth
		}
		return w.add(ctx, to, l, calls)
	})
}

func (n *New) check() error {
	at := n.Where
	places := 0
	for _, is := range []bool{at.Path != "", len(at.To) > 0, at.Inside != 0, at.Here, at.Everyone} {
		if is {
			places++
		}
	}
	switch {
	case places != 1:
		return refuse(Invalid, "say where it goes: a path, '@<name>', here, everyone, or the number of an item")
	case !oneLine(n.Title, rule.MaxTitle):
		return refuse(Invalid, "a title is one line of 1 to %d characters: put the rest into the text", rule.MaxTitle)
	case n.Keep < 0, n.Keep > 0 && at.Inside != 0:
		return refuse(Invalid, "how long it stays is a time, and only for what lies in no other item: what lies in one stays as long as that")
	case at.Path != "":
		if err := checkPath(at.Path); err != nil {
			return err
		}
	}
	return checkText(n.Text)
}

func checkText(s string) error {
	switch {
	case len(s) > rule.MaxText:
		return refuse(Invalid, "a text has at most %d KiB, and this one has %d: put it into a file and say where that lies", rule.MaxText>>10, len(s)>>10)
	case !utf8.ValidString(s), strings.ContainsRune(s, 0): // SQLite cuts a text at a zero
		return refuse(Invalid, "this is no text: it holds bytes that are no letters")
	}
	return nil
}

// speaker is the agent that acts, or the user.
func (w work) speaker(ctx context.Context, by rule.Who) (Agent, error) {
	if by.Helper != "" && (!rule.ValidName(by.Helper) || by.Agent == rule.User) {
		return Agent{}, refuse(Invalid, "%q cannot be a helper's name: take 2 to 48 small letters, digits and dashes", by.Helper)
	}
	return w.living(ctx, by.Agent)
}

// postAt makes a new root.
func (w work) postAt(ctx context.Context, me Agent, n New, calls people) (Posted, error) {
	e := rule.Event{By: n.By, Named: calls.who, Readers: rule.Readers{Everybody: true}}
	var err error
	switch {
	case n.Where.Path != "":
		if e.Follow, err = w.around(ctx, n.Where.Path, true); err == nil {
			e.Paths, err = w.around(ctx, n.Where.Path, false)
		}
	case n.Where.Everyone:
		e.Sent, err = each[int64](ctx, w, "select id from agents where id > 0 and ended_at is null order by name")
	default:
		e.Sent, err = w.receivers(ctx, me, n.Where, &calls)
		e.Readers = rule.Readers{Author: me.ID, Sent: e.Sent}
	}
	if err != nil {
		return Posted{}, err
	}
	id, _, err := one[int64](ctx, w, `insert into items(root, author, helper, path, everyone, title, text, keep, said_at, created_at)
		values(0, ?, ?, ?, ?, ?, ?, ?, ?8, ?8) returning id`, n.By.Agent, n.By.Helper, orNull(n.Where.Path), n.Where.Everyone, n.Title, n.Text, orNull(millis(n.Keep)), w.now)
	if err == nil {
		err = w.run(ctx, "update items set root = id where id = ?", id)
	}
	if err == nil && !e.Readers.Everybody {
		err = w.run(ctx, "insert into receivers(item, agent) select ?, value from json_each(?)", id, list(e.Sent))
	}
	if err != nil {
		return Posted{}, err
	}
	news, cannot := e.Heard()
	return w.tell(ctx, id, id, news, cannot, calls)
}

// around lists who follows a path or something above it, or who works there.
func (w work) around(ctx context.Context, path string, follows bool) ([]int64, error) {
	return each[int64](ctx, w, placesAround, list(upwards(path)), follows)
}

// receivers are the certain agents that something is sent to.
func (w work) receivers(ctx context.Context, me Agent, to Where, calls *people) ([]int64, error) {
	if to.Here {
		if me.ID == rule.User {
			return nil, refuse(Invalid, "the user is on no machine: name the agents")
		}
		all, err := each[int64](ctx, w, "select id from agents where machine = ? and id <> ? and ended_at is null order by name", me.MachineID, me.ID)
		if err == nil && len(all) == 0 {
			err = refuse(NotFound, "no other agent is on this machine: `grelot who` lists all")
		}
		return all, err
	}
	named, err := w.called(ctx, to.To)
	if err != nil {
		return nil, err
	}
	if len(named.who) == 0 {
		return nil, refuse(NotFound, "nobody is called @%s: `grelot who` lists all agents", strings.Join(to.To, ", @"))
	}
	calls.join(named)
	var ids []int64
	for _, who := range named.who { // an agent and its helper are one receiver
		if !slices.Contains(ids, who.Agent) {
			ids = append(ids, who.Agent)
		}
	}
	return ids, nil
}

// leaf is an item to be put inside another.
type leaf struct {
	by      rule.Who
	title   string
	text    string
	parent  int64
	answers int64
	depth   int
}

// add puts an item inside another. to is the one it was said to, which is the one
// it lies in, or lies beside it.
func (w work) add(ctx context.Context, to node, l leaf, calls people) (Posted, error) {
	above, ids, err := w.above(ctx, to.id)
	if err != nil {
		return Posted{}, err
	}
	e := rule.Event{By: l.by, Readers: to.readers, Named: calls.who, Keeper: []rule.Who{rule.Keeper(above)}}
	if l.answers != 0 {
		e.Answered = []rule.Who{to.author}
	}
	e.Follow, err = each[int64](ctx, w, followersOf, list(ids))
	if err == nil && !to.holds && l.by.Is(to.author) {
		e.Had, err = w.had(ctx, to.id)
	}
	if err != nil {
		return Posted{}, err
	}
	id, _, err := one[int64](ctx, w, `insert into items(root, parent, answers, depth, author, helper, title, text, said_at, created_at)
		values(?, ?, ?, ?, ?, ?, ?, ?, ?9, ?9) returning id`, to.root, l.parent, orNull(l.answers), l.depth, l.by.Agent, l.by.Helper, l.title, l.text, w.now)
	if err == nil {
		err = w.run(ctx, "update items set said_at = ? where id = ?", w.now, to.root)
	}
	if err != nil {
		return Posted{}, err
	}
	news, cannot := e.Heard()
	return w.tell(ctx, id, to.root, news, cannot, calls)
}

const (
	placesAround = `select distinct p.agent from places p join agents a on a.id = p.agent
		where p.path in (select value from json_each(?)) and p.wakes = ? and a.ended_at is null order by a.name`
	followersOf = `select distinct p.agent from places p join agents a on a.id = p.agent
		where p.item in (select value from json_each(?)) and a.ended_at is null order by a.name`
)
