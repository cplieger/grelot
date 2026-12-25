//go:build linux

package talk

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

// Message is a message as an agent reads it.
type Message struct {
	ID      uint64
	Kind    Kind
	From    string // "" is grelot itself, or an agent that is long gone
	Host    string
	Path    string
	First   uint64
	Answers uint64
	To      []string
	Subject string
	Body    string
	At      time.Time
	Newer   uint64
	Taken   bool
	Choice  string
	Vote    *Tally
	Replies int // under a first message
	// In a box:
	Why   Why
	Wakes bool
}

// Tally is how a vote stands.
type Tally struct {
	Options []Option
	Wanted  int
	Until   time.Time
	Closed  bool
}

// Option is one answer and who chose it.
type Option struct {
	Text string
	By   []string
}

// Unread counts what an agent has not read.
type Unread struct{ Total, Wakes int }

// Box is one page of what an agent has not read, the oldest first.
type Box struct {
	Messages []Message
	Unread   Unread
}

// reader turns stored messages into Messages, each agent looked up once.
type reader struct {
	r    *bolttable.ReadTx
	seen map[uint64]agent
}

func (v *reader) agent(id uint64) (agent, error) {
	if a, in := v.seen[id]; in {
		return a, nil
	}
	a, _, err := agents.Get(v.r, id)
	v.seen[id] = a
	return a, err
}

func (v *reader) message(id uint64, m *message) (Message, error) {
	from, err := v.agent(m.From)
	if err != nil {
		return Message{}, err
	}
	out := Message{
		ID: id, Kind: m.Kind, From: from.Name, Host: from.Host, Path: m.Path, First: m.First, Answers: m.Answers,
		Subject: m.Subject, Body: m.Body, At: m.At, Newer: m.Newer, Taken: m.Taken, Choice: m.Choice,
	}
	for _, to := range m.To {
		a, err := v.agent(to)
		if err != nil {
			return out, err
		}
		out.To = append(out.To, a.Name)
	}
	if m.First != 0 || m.Kind == Note {
		return out, nil
	}
	if err := replies(v.r, id, func(uint64, *message) { out.Replies++ }); err != nil || m.Question == nil {
		return out, err
	}
	votes, err := choices(v.r, id)
	if err != nil {
		return out, err
	}
	out.Vote = &Tally{Wanted: m.Question.Wanted, Until: m.Question.Until, Closed: m.Question.Closed}
	for _, o := range m.Question.Options {
		opt := Option{Text: o, By: []string{}}
		for who, choice := range votes {
			if choice == o {
				a, err := v.agent(who)
				if err != nil {
					return out, err
				}
				opt.By = append(opt.By, a.Name)
			}
		}
		slices.Sort(opt.By)
		out.Vote.Options = append(out.Vote.Options, opt)
	}
	return out, nil
}

// waiting runs fn for every unread message of agent id, the oldest first.
func waiting(r *bolttable.ReadTx, id uint64, a *agent, fn func(uint64, *slot) error) error {
	rg := bolttable.Range{Prefix: ordkey.AppendUint64(nil, id), From: pair(id, a.Read+1)}
	return boxes.Scan(r, rg, func(k slotKey, s *slot) (bool, error) {
		err := fn(k.message, s)
		return err == nil, err
	})
}

func count(r *bolttable.ReadTx, id uint64, a *agent) (u Unread, newest uint64, err error) {
	err = waiting(r, id, a, func(n uint64, s *slot) error {
		u.Total++
		if s.Wakes {
			u.Wakes++
			newest = n
		}
		return nil
	})
	return u, newest, err
}

// Unread counts what the speaker has not read.
func (t *Talk) Unread(ctx context.Context, s Speaker) (u Unread, err error) {
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, a, err := self(r, s)
		if err == nil {
			u, _, err = count(r, id, &a)
		}
		return err
	})
	return u, err
}

// Box answers up to limit unread messages of the speaker.
func (t *Talk) Box(ctx context.Context, s Speaker, limit int) (b Box, err error) {
	b.Messages = []Message{}
	var me uint64
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, a, err := self(r, s)
		if err != nil {
			return err
		}
		me = id
		if b.Unread, _, err = count(r, id, &a); err != nil {
			return err
		}
		v := reader{r, map[uint64]agent{}}
		return waiting(r, id, &a, func(n uint64, in *slot) error {
			if len(b.Messages) == limit {
				return nil
			}
			m, found, err := messages.Get(r, n)
			if err != nil || !found {
				return err
			}
			out, err := v.message(n, &m)
			out.Why, out.Wakes = in.Why, in.Wakes
			b.Messages = append(b.Messages, out)
			return err
		})
	})
	if err == nil {
		t.sign(me)
	}
	return b, err
}

// Read marks everything up to message upto as read.
func (t *Talk) Read(ctx context.Context, s Speaker, upto uint64) (u Unread, err error) {
	_, err = t.edit(ctx, s, func(tx *bolttable.Tx, id uint64, a *agent) error {
		if upto > a.Read {
			// Only what is in the box can be read, so that a number of the
			// future hides nothing.
			newest := a.Read
			if err := waiting(tx.Read(), id, a, func(n uint64, _ *slot) error {
				if n <= upto {
					newest = n
				}
				return nil
			}); err != nil {
				return err
			}
			a.Read = newest
		}
		u, _, err = count(tx.Read(), id, a)
		return err
	})
	return u, err
}

// mayRead reports whether agent me may read message id: a direct message and
// what stands under it are for its sender, its receivers and whom it names.
func mayRead(r *bolttable.ReadTx, me, id uint64, m *message) (bool, error) {
	first := m
	if m.First != 0 {
		f, found, err := messages.Get(r, m.First)
		if err != nil {
			return false, err
		}
		if found {
			first = &f
		} else if m.Path != "" {
			return true, nil
		}
	}
	if first.Kind != Direct && first.Kind != Note || first.From == me || m.From == me || slices.Contains(first.To, me) {
		return true, nil
	}
	_, in, err := boxes.Get(r, slotKey{me, id})
	return in, err
}

// Conversation is a message with all replies under it.
type Conversation struct {
	Message Message
	Replies []Message
}

// Message answers message id with its replies; of a reply, itself alone.
func (t *Talk) Message(ctx context.Context, s Speaker, id uint64) (c Conversation, err error) {
	c.Replies = []Message{}
	err = t.reading(ctx, s, func(r *bolttable.ReadTx, me uint64) error {
		m, found, err := messages.Get(r, id)
		if err != nil {
			return err
		}
		if found {
			found, err = mayRead(r, me, id, &m)
		}
		if err != nil {
			return err
		}
		if !found {
			return refuse(NotFound, "message %d is not there", id)
		}
		v := reader{r, map[uint64]agent{}}
		if c.Message, err = v.message(id, &m); err != nil {
			return err
		}
		var inner error
		err = replies(r, id, func(n uint64, m *message) {
			may, err := mayRead(r, me, n, m)
			if err == nil && may {
				var out Message
				out, err = v.message(n, m)
				c.Replies = append(c.Replies, out)
			}
			if err != nil && inner == nil {
				inner = err
			}
		})
		if err == nil {
			err = inner
		}
		return err
	})
	return c, err
}

// reading is a read as the speaker's agent.
func (t *Talk) reading(ctx context.Context, s Speaker, fn func(*bolttable.ReadTx, uint64) error) error {
	var me uint64
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, _, err := self(r, s)
		if err != nil {
			return err
		}
		me = id
		return fn(r, id)
	})
	if err == nil {
		t.sign(me)
	}
	return err
}

// Question says which messages History looks for; empty parts ask for
// nothing.
type Question struct {
	Path   string // there or below
	From   string // a name
	Text   string // in subject or text, in any case
	Before uint64 // older than this one
	Limit  int
}

// History lists messages the speaker may read, the newest first. Without a
// text to look for, replies are only counted under their message.
func (t *Talk) History(ctx context.Context, s Speaker, q *Question) (list []Message, err error) {
	list = []Message{}
	text := strings.ToLower(q.Text)
	err = t.reading(ctx, s, func(r *bolttable.ReadTx, me uint64) error {
		v := reader{r, map[uint64]agent{}}
		from := uint64(0)
		if q.From != "" {
			id, _, found, err := named(r, q.From)
			if err != nil {
				return err
			}
			if !found {
				return refuse(NotFound, "nobody is called @%s", q.From)
			}
			from = id
		}
		rg := bolttable.Range{Reverse: true}
		if q.Before != 0 {
			rg.To = ordkey.AppendUint64(nil, q.Before)
		}
		return messages.Scan(r, rg, func(id uint64, m *message) (bool, error) {
			switch {
			case m.Kind == Note, m.Choice != "",
				m.First != 0 && text == "" && from == 0,
				from != 0 && m.From != from,
				q.Path != "" && (m.Path == "" || !under(m.Path, q.Path)),
				text != "" && !strings.Contains(strings.ToLower(m.Subject), text) && !strings.Contains(strings.ToLower(m.Body), text):
				return true, nil
			}
			may, err := mayRead(r, me, id, m)
			if err != nil || !may {
				return err == nil, err
			}
			out, err := v.message(id, m)
			list = append(list, out)
			return err == nil && len(list) < q.Limit, err
		})
	})
	return list, err
}
