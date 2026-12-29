//go:build linux

package store_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

// rounds is how often a random test runs, more often where GRELOT_ROUNDS says so.
func rounds(usual int) int {
	if n, err := strconv.Atoi(os.Getenv("GRELOT_ROUNDS")); err == nil && n > 0 {
		return n
	}
	return usual
}

// player does things at random to a tree of work, as several agents.
type player struct {
	*cast
	*rand.Rand
	names []string
	all   []int64
	where map[int64]bool // the roots that are private to ann and eve
	log   []string
	gone  []string // whose names have ended
	is    forest   // as it is before the step
}

func (p *player) some() int64 { return p.all[p.IntN(len(p.all))] }

// back brings back everybody whose name has ended.
func (p *player) back() {
	p.t.Helper()
	for _, name := range p.gone {
		_, err := p.Register(p.t.Context(), p.session(name), store.Details{Name: name})
		ok(p.t, err)
	}
	p.names, p.gone = append(p.names, p.gone...), nil
}

// one is mostly an item that this holds for, so that a step comes to something, and else any.
func (p *player) one(is func(*piece) bool) int64 {
	var fit []int64
	for _, id := range p.all {
		if i := p.is[id]; i.work() && is(i) {
			fit = append(fit, id)
		}
	}
	if len(fit) == 0 || p.IntN(4) == 0 {
		return p.some()
	}
	return fit[p.IntN(len(fit))]
}

func (p *player) who() string { return p.names[p.IntN(len(p.names))] }

func (p *player) needs() []store.Need {
	needs := []store.Need{}
	for range p.IntN(3) {
		switch p.IntN(12) {
		case 0:
			needs = append(needs, store.Need{Words: "the user has decided"})
		case 1:
			needs = append(needs, store.Need{Day: p.now().Add(time.Duration(p.IntN(5)-1) * time.Hour)})
		default:
			needs = append(needs, store.Need{Item: p.some()})
		}
	}
	return needs
}

// step does one thing, and says what it was. Whatever is refused has changed nothing.
func (p *player) step() string {
	who, id, ctx := p.who(), p.some(), p.t.Context()
	p.is = p.forest()
	h := store.Hand{By: p.by(who), Item: id}
	mine := func(i *piece) bool { return i.unfinished() && i.owner == h.By.Agent }
	var err error
	what := ""
	switch n := p.IntN(100); {
	case n < 22:
		new := store.New{By: h.By, Title: "t", Where: in(id), First: p.IntN(6) == 0, State: []rule.State{rule.StateOpen, rule.StateOpen, rule.StateOpen, rule.StateIdea}[p.IntN(4)], Needs: p.needs()}
		switch p.IntN(8) {
		case 0:
			new.State, new.First, new.Needs = "", false, nil
		case 1:
			new.State, new.First, new.Needs, new.Document = "", false, nil, true
		case 2:
			new.Where = store.Where{Path: "/workspace/x/" + who}
		}
		var got store.Posted
		if got, err = p.Post(ctx, new); err == nil {
			p.all = append(p.all, got.Item.ID)
		}
		what = fmt.Sprintf("posts %s into %d needing %+v: %d", new.State, id, new.Needs, got.Item.ID)
	case n < 34:
		if p.IntN(2) == 0 {
			id = p.one(func(i *piece) bool { return !i.unfinished() || mine(i) })
			h.Item = id
		}
		_, err = p.Take(ctx, h)
		what = fmt.Sprintf("takes %d", id)
	case n < 50:
		below := []string{"", "/workspace/x", "/workspace/x/ann"}[p.IntN(3)]
		want := p.is.next(below, func(root int64) bool { return !p.where[root] || who == "ann" || who == "eve" })
		got := p.next(who, below)
		what = fmt.Sprintf("takes the next below %q: %d", below, got)
		if got != want {
			p.t.Fatalf("%s %s, want %d\n%s", who, what, want, strings.Join(p.log, "\n"))
		}
	case n < 66:
		id = p.one(mine)
		h.Item = id
		h.Result = "so"
		_, err = p.Done(ctx, h)
		what = fmt.Sprintf("finishes %d", id)
	case n < 71:
		_, err = p.Drop(ctx, h.By, id, "why")
		what = fmt.Sprintf("drops %d", id)
	case n < 78:
		id = p.one(mine)
		h.Item = id
		h.To = []string{"", p.who()}[p.IntN(2)]
		_, err = p.Give(ctx, h)
		what = fmt.Sprintf("gives %d to %q", id, h.To)
	case n < 84:
		e := store.Edit{By: h.By, Item: id, To: store.Spot{Item: p.some()}}
		if p.IntN(3) == 0 {
			e.To = store.Spot{Path: "/workspace/x"}
		}
		_, err = p.Change(ctx, e)
		what = fmt.Sprintf("moves %d to %+v", id, e.To)
	case n < 97:
		e := store.Edit{By: h.By, Item: p.one((*piece).unfinished)}
		id = e.Item
		switch p.IntN(4) {
		case 0:
			e.State = []rule.State{rule.StateOpen, rule.StateIdea}[p.IntN(2)]
		case 1:
			e.First = new(p.IntN(2) == 0)
		default:
			e.Needs = p.needs()
		}
		_, err = p.Change(ctx, e)
		what = fmt.Sprintf("changes %d to %q first %v needing %+v", id, e.State, e.First != nil, e.Needs)
	case n < 98:
		p.forward(time.Hour)
		err = p.Due(ctx)
		what = "an hour passes"
	case len(p.gone) > 0:
		what = "is alone, and the others come back"
		p.back()
	default: // everybody but who is awake loses the name
		p.forward(day)
		p.heard(who)
		_, err = p.EndNames(ctx)
		what = "awake alone, the others are gone"
		p.gone = slices.DeleteFunc(slices.Clone(p.names), func(name string) bool { return name == who })
		p.names = []string{who}
	}
	if e, no := errors.AsType[*store.Error](err); no {
		what += ": " + string(e.Code)
	} else if err != nil {
		p.t.Fatalf("%s %s: %v\n%s", who, what, err, strings.Join(p.log, "\n"))
	}
	return who + " " + what
}

func play(t *testing.T, seed uint64, steps int) *player {
	t.Helper()
	p := &player{cast: newCast(t), Rand: rand.New(rand.NewPCG(seed, 1)), names: []string{"ann", "eve", "joe"}, where: map[int64]bool{}}
	for _, where := range []store.Where{atX, {To: []string{"eve"}}} {
		id := p.task("ann", where)
		p.all, p.where[id] = append(p.all, id), len(where.To) > 0
	}
	for range steps {
		p.log = append(p.log, p.step())
		if wrong := p.forest().wrong(); len(wrong) > 0 {
			t.Fatalf("seed %d:\n%s\nand then:\n%s", seed, strings.Join(p.log, "\n"), strings.Join(wrong, "\n"))
		}
	}
	return p
}

// "What `take` gives out can always start; a finished tree has nothing open; no order of take, done, drop,
// change, give and moving leaves a work item that is done with open work in it, or the other way round."
// And nothing waits for ever: once nobody holds anything up any more, all of it can be finished.
func TestWork_random(t *testing.T) {
	for seed := range uint64(rounds(25)) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			p := play(t, seed, 150)
			p.back()
			p.samePlace(seed)
			p.drain(seed)
		})
	}
}

// samePlace holds the list that is asked for a state, and the item, to one another and to the design.
func (p *player) samePlace(seed uint64) {
	p.t.Helper()
	f := p.forest()
	for _, s := range []rule.State{rule.StateIdea, rule.StateWaiting, rule.StateFree, rule.StateGiven, rule.StateTaken, rule.StateDone, rule.StateDropped} {
		var want, got []int64
		for _, i := range f {
			if i.work() && f.stands(i) == s {
				want = append(want, i.id)
				if is := p.state(i.id); is != s {
					p.t.Errorf("seed %d: %d is shown as %q, want %q", seed, i.id, is, s)
				}
			}
		}
		for _, which := range []store.Which{{At: "/workspace", State: []rule.State{s}}, {With: "eve", State: []rule.State{s}}} {
			l, err := p.List(p.t.Context(), rule.User, which, store.Page{Limit: 200})
			ok(p.t, err)
			got = append(got, ids(l.Items)...)
		}
		slices.Sort(want)
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, want) {
			p.t.Errorf("seed %d: the list of all that is %q has %v, want %v", seed, s, got, want)
		}
	}
}

// drain takes away all that only somebody can decide, and then works until nothing is left.
func (p *player) drain(seed uint64) {
	p.t.Helper()
	ctx := p.t.Context()
	fails := func(what string, err error) {
		p.t.Helper()
		if _, no := errors.AsType[*store.Error](err); err != nil && !no {
			p.t.Fatalf("seed %d: %s: %v", seed, what, err)
		}
	}
	for worked := true; worked; {
		worked = false
		f := p.forest()
		for _, i := range f {
			if !i.work() || !i.unfinished() {
				continue
			}
			held := func(n want) bool {
				return n.other && !n.met || f[n.item] != nil && f[n.item].state == rule.StateDropped
			}
			if i.state == rule.StateIdea || slices.ContainsFunc(i.needs, held) {
				needs := []store.Need{}
				for _, n := range i.needs {
					if !n.other && !held(n) {
						needs = append(needs, store.Need{Item: n.item})
					}
				}
				_, err := p.Change(ctx, store.Edit{By: p.by("user"), Item: i.id, State: rule.StateOpen, Needs: needs})
				fails("what only somebody can decide goes", err)
				worked = worked || err == nil
			} else if s := f.stands(i); s == rule.StateTaken || s == rule.StateGiven || s == rule.StateFree {
				by := p.by("ann")
				if i.owner != 0 {
					by.Agent = i.owner
				}
				_, err := p.Done(ctx, store.Hand{By: by, Item: i.id, Result: "so"})
				fails("the work goes on", err)
				worked = worked || err == nil
			}
		}
	}
	var left []string
	for _, i := range p.forest() {
		if i.work() && i.unfinished() {
			left = append(left, fmt.Sprintf("%d in %d needs %+v", i.id, i.parent, i.needs))
		}
	}
	if len(left) > 0 {
		slices.Sort(left)
		p.t.Fatalf("seed %d: this waits for ever:\n%s\nafter\n%s", seed, strings.Join(left, "\n"), strings.Join(p.log, "\n"))
	}
	p.sound(p.t, "the end")
}
