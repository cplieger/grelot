package rule_test

import (
	"slices"
	"testing"

	"github.com/cplieger/grelot/internal/rule"
)

const (
	ann = rule.User + 1 + iota
	bob
	cat
	dan
	eve
)

// "Its author counted", and the user can read everything.
func TestReaders_Same(t *testing.T) {
	all := rule.Readers{Everybody: true}
	among := func(author int64, sent ...int64) rule.Readers { return rule.Readers{Author: author, Sent: sent} }
	for name, c := range map[string]struct {
		a, b rule.Readers
		want bool
	}{
		"both can be read by all":           {all, all, true},
		"one can be read by all":            {all, among(ann, bob), false},
		"the other way round":               {among(ann, bob), among(bob, ann), true},
		"one more":                          {among(ann, bob), among(ann, bob, cat), false},
		"another author":                    {among(ann, bob), among(cat, bob), false},
		"the user wrote it":                 {among(rule.User, ann, bob), among(ann, bob), true},
		"the user was sent it":              {among(ann, bob, rule.User), among(ann, bob), true},
		"the author was sent it too, twice": {among(ann, ann, bob, bob), among(bob, ann), true},
	} {
		if c.a.Same(c.b) != c.want || c.b.Same(c.a) != c.want {
			t.Errorf("%s: want %v both ways", name, c.want)
		}
	}
}

func agent(id int64) rule.Who { return rule.Who{Agent: id} }
func agents(ids ...int64) (w []rule.Who) {
	for _, id := range ids {
		w = append(w, agent(id))
	}
	return w
}

var open = rule.Readers{Everybody: true}

// The table "Waking" of the design, line by line, and what stands below it.
// What happens to work and questions comes with them.
func TestHeard(t *testing.T) {
	wakes := func(why rule.Why, ids ...int64) (n []rule.News) {
		for _, id := range ids {
			n = append(n, rule.News{Agent: id, Why: why, Wakes: true})
		}
		return n
	}
	quiet := func(why rule.Why, ids ...int64) (n []rule.News) {
		for _, id := range ids {
			n = append(n, rule.News{Agent: id, Why: why})
		}
		return n
	}
	for name, c := range map[string]struct {
		event  rule.Event
		want   []rule.News
		cannot []int64
	}{
		"a new item wakes those it is sent to": {
			rule.Event{By: agent(ann), Readers: rule.Readers{Author: ann, Sent: []int64{bob, cat}}, Sent: []int64{bob, cat}},
			wakes(rule.Sent, bob, cat), nil,
		},
		"a new item wakes who follows the place": {
			rule.Event{By: agent(ann), Readers: open, Follow: []int64{bob}}, wakes(rule.Follows, bob), nil,
		},
		"a new item wakes who is named": {
			rule.Event{By: agent(ann), Readers: open, Named: agents(bob)}, wakes(rule.Named, bob), nil,
		},
		"whoever only has the place in its paths finds it in the inbox": {
			rule.Event{By: agent(ann), Readers: open, Paths: []int64{bob}}, quiet(rule.AtPath, bob), nil,
		},
		"who follows and works there is woken once": {
			rule.Event{By: agent(ann), Readers: open, Follow: []int64{bob}, Paths: []int64{bob, cat}},
			slices.Concat(wakes(rule.Follows, bob), quiet(rule.AtPath, cat)), nil,
		},
		"named and at work there is woken": {
			rule.Event{By: agent(ann), Readers: open, Named: agents(bob), Paths: []int64{bob}}, wakes(rule.Named, bob), nil,
		},
		"an answer wakes the keeper, who is answered, who is named and who follows": {
			rule.Event{By: agent(ann), Readers: open, Keeper: agents(bob), Answered: agents(cat), Named: agents(dan), Follow: []int64{eve}},
			slices.Concat(wakes(rule.Answered, cat), wakes(rule.Named, dan), wakes(rule.Keeps, bob), wakes(rule.Follows, eve)), nil,
		},
		"something added to one's own message reaches who had it, as it reached them": {
			rule.Event{By: agent(ann), Readers: open, Keeper: agents(ann), Answered: agents(ann), Had: slices.Concat(quiet(rule.AtPath, bob), wakes(rule.Follows, cat))},
			slices.Concat(wakes(rule.Added, cat), quiet(rule.Added, bob)), nil,
		},
		"who had it quietly and is named now is woken": {
			rule.Event{By: agent(ann), Readers: open, Named: agents(bob), Had: quiet(rule.AtPath, bob)}, wakes(rule.Named, bob), nil,
		},
		"nobody is woken by what it did itself": {
			rule.Event{By: agent(ann), Readers: open, Sent: []int64{ann}, Follow: []int64{ann}, Paths: []int64{ann}, Named: agents(ann), Keeper: agents(ann), Answered: agents(ann), Had: quiet(rule.Sent, ann)},
			nil, nil,
		},
		"who cannot read it is not woken, and the sender is told": {
			rule.Event{By: agent(ann), Readers: rule.Readers{Author: ann, Sent: []int64{bob}}, Sent: []int64{bob}, Named: agents(cat, bob)},
			wakes(rule.Sent, bob),
			[]int64{cat},
		},
		"the user can read everything": {
			rule.Event{By: agent(ann), Readers: rule.Readers{Author: ann, Sent: []int64{bob}}, Named: agents(rule.User)},
			wakes(rule.Named, rule.User), nil,
		},
		"what is for a helper goes to its parent": {
			rule.Event{By: agent(ann), Readers: open, Answered: []rule.Who{{Agent: bob, Helper: "scout"}}}, wakes(rule.Answered, bob), nil,
		},
		"a helper's message is its own, so it wakes its parent": {
			rule.Event{By: rule.Who{Agent: ann, Helper: "scout"}, Readers: open, Named: agents(ann)}, wakes(rule.Named, ann), nil,
		},
		"a helper that answers itself wakes nobody": {
			rule.Event{By: rule.Who{Agent: ann, Helper: "scout"}, Readers: open, Answered: []rule.Who{{Agent: ann, Helper: "scout"}}}, nil, nil,
		},
		"an agent that answers its helper wakes nobody": {
			rule.Event{By: agent(ann), Readers: open, Answered: []rule.Who{{Agent: ann, Helper: "scout"}}}, nil, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, cannot := c.event.Heard()
			if !slices.Equal(got, c.want) {
				t.Errorf("heard by %+v, want %+v", got, c.want)
			}
			if !slices.Equal(cannot, c.cannot) {
				t.Errorf("cannot read it: %v, want %v", cannot, c.cannot)
			}
		})
	}
}

// "the owner of the nearest work or document above it, or of the root (its
// author when nobody owns it)"
func TestKeeper(t *testing.T) {
	mine := func(id int64) *int64 { return &id }
	for name, c := range map[string]struct {
		above []rule.Above // the nearest first, the root last
		want  rule.Who
	}{
		"the author of a message":                {[]rule.Above{{Author: agent(ann)}}, agent(ann)},
		"a comment on the way does not count":    {[]rule.Above{{Author: agent(bob)}, {Author: agent(ann)}}, agent(ann)},
		"the owner of the nearest work":          {[]rule.Above{{Author: agent(bob)}, {Author: agent(cat), Owner: mine(dan), Holds: true}, {Author: agent(ann), Owner: mine(ann), Holds: true}}, agent(dan)},
		"its author when nobody owns it":         {[]rule.Above{{Author: agent(cat), Holds: true}, {Author: agent(ann), Owner: mine(ann), Holds: true}}, agent(cat)},
		"the user can own work":                  {[]rule.Above{{Author: agent(cat), Owner: mine(rule.User), Holds: true}}, agent(rule.User)},
		"the owner of a root without work in it": {[]rule.Above{{Author: agent(bob)}, {Author: agent(ann), Owner: mine(eve)}}, agent(eve)},
		"a helper that wrote the message":        {[]rule.Above{{Author: rule.Who{Agent: ann, Helper: "scout"}}}, rule.Who{Agent: ann, Helper: "scout"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := rule.Keeper(c.above); got != c.want {
				t.Errorf("Keeper() = %+v, want %+v", got, c.want)
			}
		})
	}
}

// "Who can read" of the design.
func TestReaders(t *testing.T) {
	few := rule.Readers{Author: ann, Sent: []int64{bob, cat}}
	for who, want := range map[int64]bool{ann: true, bob: true, cat: true, rule.User: true, dan: false, 0: false} {
		if got := few.Can(who); got != want {
			t.Errorf("sent to certain agents: %d can read = %t, want %t", who, got, want)
		}
		if !open.Can(who) {
			t.Errorf("at a path: %d cannot read", who)
		}
	}
}
