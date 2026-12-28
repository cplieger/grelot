//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Hand is a document that goes to somebody.
type Hand struct {
	Last Last
	To   string // for Give: an agent by name, or the user. Empty for nobody
	By   rule.Who
	Item int64
}

// Take makes a document that nobody has the one of whoever asks for it, and brings back one that was
// dropped. Of two at once one gets it, and the other hears who has it.
func (s *Store) Take(ctx context.Context, h Hand) (Posted, error) {
	return s.hands(ctx, h, func(ctx context.Context, w work, n node) (Posted, error) {
		no := n.Take(h.By)
		if no == rule.Already {
			p := Posted{}
			var err error
			p.Item, err = w.as(ctx, n.id)
			return p, err
		}
		if err := n.refuse(no); err != nil {
			return Posted{}, err
		}
		what := "taken"
		if n.Dropped {
			what = "opened"
		}
		return w.hand(ctx, n, h.By, move{to: h.By.Agent, what: what})
	})
}

// Give makes a document somebody else's who can read it, and wakes them, or leaves it to nobody.
func (s *Store) Give(ctx context.Context, h Hand) (Posted, error) {
	return s.hands(ctx, h, func(ctx context.Context, w work, n node) (Posted, error) {
		if err := n.refuse(n.Give(h.By)); err != nil {
			return Posted{}, err
		}
		if h.To == "" {
			return w.hand(ctx, n, h.By, move{what: "free"})
		}
		to, calls, err := w.receiver(ctx, n, h.To)
		if err != nil {
			return Posted{}, err
		}
		if to == n.Owner { // the user can give it to who has it
			var p Posted
			p.Item, err = w.as(ctx, n.id)
			return p, err
		}
		return w.hand(ctx, n, h.By, move{to: to, what: "given", words: h.To, calls: calls})
	})
}

// receiver is the agent of a name that a document can be given to.
func (w work) receiver(ctx context.Context, n node, name string) (int64, people, error) {
	calls, err := w.called(ctx, []string{name})
	if err != nil {
		return 0, calls, err
	}
	if len(calls.who) == 0 {
		return 0, calls, refuse(NoAgent, Facts{Field: "to"})
	}
	to := calls.who[0].Agent
	if !n.readers.Can(to) {
		return 0, calls, refuse(CannotRead, Facts{Field: "to"})
	}
	// Only the end of a name frees what its agent has, so one that has ended gets nothing.
	found, err := scanned(ctx, w, []any{new(int)}, "select 1 from agents where id = ? and ended_at is null", to)
	if err == nil && !found {
		err = refuse(NoAgent, Facts{Field: "to"})
	}
	return to, calls, err
}

func (s *Store) hands(ctx context.Context, h Hand, do func(context.Context, work, node) (Posted, error)) (Posted, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Posted, error) {
		n, err := w.reached(ctx, h.By, h.Item)
		if err != nil {
			return Posted{}, err
		}
		p, err := do(ctx, w, n)
		if err != nil {
			return Posted{}, err
		}
		return h.Last.ran(ctx, w, h.By, p)
	})
}

// move is another owner, nobody when to is 0, and how that came.
type move struct {
	calls people
	what  string
	words string
	to    int64
}

// hand gives a document another owner. That is a word: it does not end just when somebody begins
// with it. Its state stays the one it was, so that a file of it can still be saved.
func (w work) hand(ctx context.Context, n node, by rule.Who, m move) (Posted, error) {
	err := w.run(ctx, "update items set owner = ?2, free_at = iif(?2 is null, ?3, null), told_at = null, state = null, result = null, finished_at = null where id = ?1", n.id, orNull(m.to), w.now)
	if err == nil {
		err = w.note(ctx, n.id, by, m.what, m.words)
	}
	if err == nil {
		err = w.word(ctx, n.root)
	}
	news := n.hears(by, rule.GivenOn)
	if m.to != 0 && m.to != by.Agent {
		news = append(news, rule.News{Agent: m.to, Why: rule.Given, Wakes: true})
	}
	if err == nil {
		err = w.forget(ctx, n.id, news)
	}
	if err != nil {
		return Posted{}, err
	}
	return w.tell(ctx, n.id, n.root, news, nil, m.calls)
}
