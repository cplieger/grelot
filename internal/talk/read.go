//go:build linux

package talk

import (
	"cmp"
	"context"
	"errors"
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
	Task    uint64 // it stands in this task's conversation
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

// Page bounds a list: so many messages, and so many bytes of text, which the
// last one may pass.
type Page struct{ Messages, Bytes int }

// maxPage is the most text of one answer, however it is asked for.
const maxPage = 512 << 10

// full reports whether nothing more fits after list.
func (p Page) full(list []Message) bool {
	bytes := 0
	for i := range list {
		bytes += len(list[i].Body)
	}
	return len(list) >= p.Messages || len(list) > 0 && bytes >= min(cmp.Or(p.Bytes, maxPage), maxPage)
}

// reader turns stored messages into Messages, each agent looked up once.
type reader struct {
	r    *bolttable.ReadTx
	me   uint64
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
		ID: id, Kind: m.Kind, From: from.Name, Host: from.Host, Path: m.Path, Task: m.Task, First: m.First, Answers: m.Answers,
		Subject: m.Subject, Body: m.Body, At: m.At, Newer: m.Newer, Taken: m.Taken, Choice: m.Choice,
	}
	out.To, err = v.names(m.To)
	if err != nil {
		return out, err
	}
	if m.Kind == kindNote {
		return out, nil
	}
	if m.First != 0 {
		err = v.underFirst(&out, m)
		return out, err
	}
	err = replies(v.r, id, func(uint64, *message) { out.Replies++ })
	if err != nil || m.Question == nil {
		return out, err
	}
	out.Vote, err = v.tally(id, m.Question)
	return out, err
}

// names are the names of the agents ids, nil for none.
func (v *reader) names(ids []uint64) ([]string, error) {
	var names []string
	for _, id := range ids {
		a, err := v.agent(id)
		if err != nil {
			return names, err
		}
		names = append(names, a.Name)
	}
	return names, nil
}

// underFirst gives the reply out the subject of its first message, unless the
// reply was taken back. A first message this agent may not read is no error.
func (v *reader) underFirst(out *Message, m *message) error {
	first, err := readable(v.r, v.me, m.First)
	if _, hidden := errors.AsType[*RefusalError](err); err != nil && !hidden {
		return err
	}
	out.Task = first.Task
	if !m.Taken {
		out.Subject = first.Subject // "" where only the reply is for this agent
	}
	return nil
}

// tally says how the vote id with the question q stands, nil when its answers
// cannot be read.
func (v *reader) tally(id uint64, q *question) (*Tally, error) {
	votes, err := choices(v.r, id)
	if err != nil {
		return nil, err
	}
	t := &Tally{Wanted: q.Wanted, Until: q.Until, Closed: q.Closed}
	for _, o := range q.Options {
		opt, err := v.option(o, votes)
		if err != nil {
			return t, err
		}
		t.Options = append(t.Options, opt)
	}
	return t, nil
}

// option lists by name who chose text in votes.
func (v *reader) option(text string, votes map[uint64]string) (Option, error) {
	opt := Option{Text: text, By: []string{}}
	for who, choice := range votes {
		if choice != text {
			continue
		}
		a, err := v.agent(who)
		if err != nil {
			return opt, err
		}
		opt.By = append(opt.By, a.Name)
	}
	slices.Sort(opt.By)
	return opt, nil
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
func (t *Talk) Unread(ctx context.Context, s Speaker) (Unread, error) {
	var u Unread
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, a, err := self(r, s)
		if err == nil {
			u, _, err = count(r, id, &a)
		}
		return err
	})
	return u, err
}

// Box answers a page of the speaker's unread messages.
func (t *Talk) Box(ctx context.Context, s Speaker, page Page) (Box, error) {
	b := Box{Messages: []Message{}}
	var me uint64
	err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, a, err := self(r, s)
		if err != nil {
			return err
		}
		me = id
		if b.Unread, _, err = count(r, id, &a); err != nil {
			return err
		}
		v := reader{r, id, map[uint64]agent{}}
		return waiting(r, id, &a, func(n uint64, in *slot) error {
			if page.full(b.Messages) {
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
func (t *Talk) Read(ctx context.Context, s Speaker, upto uint64) error {
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, id uint64, a *agent) error {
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
		return nil
	})
	return err
}

// readable reads message id if agent me may; what it may not read is not
// there.
func readable(r *bolttable.ReadTx, me, id uint64) (message, error) {
	m, found, err := messages.Get(r, id)
	if err == nil && found {
		found, err = mayRead(r, me, id, &m)
	}
	if err == nil && !found {
		return message{}, refuse(NotFound, "message %d is not there", id)
	}
	return m, err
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
		switch {
		case found:
			first = &f
		case m.Path != "":
			return true, nil
		default: // nobody can say any more for whom it was
			first = &message{Kind: kindDirect}
		}
	}
	if first.Kind != kindDirect && first.Kind != kindNote || first.From == me && me != 0 || m.From == me || slices.Contains(first.To, me) {
		return true, nil
	}
	_, in, err := boxes.Get(r, slotKey{me, id})
	return in, err
}

// Conversation is a message with all replies under it.
type Conversation struct {
	Message Message
	Replies []Message
	More    bool // later replies did not fit
}

// Message answers message id with a page of the replies after number after;
// of a reply, itself alone.
func (t *Talk) Message(ctx context.Context, s Speaker, id, after uint64, page Page) (Conversation, error) {
	c := Conversation{Replies: []Message{}}
	err := t.reading(ctx, s, func(r *bolttable.ReadTx, me uint64) error {
		m, err := readable(r, me, id)
		if err != nil {
			return err
		}
		v := reader{r, me, map[uint64]agent{}}
		if c.Message, err = v.message(id, &m); err != nil {
			return err
		}
		return v.addReplies(&c, id, after, page)
	})
	return c, err
}

// addReplies adds to c the replies under id after number after, as far as the
// page takes them.
func (v *reader) addReplies(c *Conversation, id, after uint64, page Page) error {
	var failed error
	err := replies(v.r, id, func(n uint64, m *message) {
		if n <= after || m.Newer != 0 {
			return
		}
		if c.More = c.More || page.full(c.Replies); c.More {
			return
		}
		if err := v.addReply(c, n, m); failed == nil {
			failed = err
		}
	})
	return cmpErr(err, failed)
}

// addReply adds the reply n to c when this agent may read it.
func (v *reader) addReply(c *Conversation, n uint64, m *message) error {
	may, err := mayRead(v.r, v.me, n, m)
	if err != nil || !may {
		return err
	}
	out, err := v.message(n, m)
	c.Replies = append(c.Replies, out)
	return err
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
	Page
}

// History lists messages the speaker may read, the newest first. Without a
// text to look for, replies are only counted under their message. more says
// that older ones did not fit.
func (t *Talk) History(ctx context.Context, s Speaker, q *Question) ([]Message, bool, error) {
	list, more := []Message{}, false
	text := strings.ToLower(q.Text)
	err := t.reading(ctx, s, func(r *bolttable.ReadTx, me uint64) error {
		v := reader{r, me, map[uint64]agent{}}
		from, err := sender(r, q.From)
		if err != nil {
			return err
		}
		rg := bolttable.Range{Reverse: true}
		if q.Before != 0 {
			rg.To = ordkey.AppendUint64(nil, q.Before)
		}
		return messages.Scan(r, rg, func(id uint64, m *message) (bool, error) {
			if !q.asksFor(m, from, text) {
				return true, nil
			}
			may, err := mayRead(r, me, id, m)
			if err != nil || !may {
				return err == nil, err
			}
			if more = q.full(list); more {
				return false, nil
			}
			out, err := v.message(id, m)
			list = append(list, out)
			return err == nil, err
		})
	})
	return list, more, err
}

// sender is the number of the agent called name, 0 when name is "" and any
// sender will do.
func sender(r *bolttable.ReadTx, name string) (uint64, error) {
	if name == "" {
		return 0, nil
	}
	id, _, found, err := named(r, name)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, refuse(NotFound, "nobody is called @%s", name)
	}
	return id, nil
}

// asksFor reports whether m is one q looks for, whoever may read it: from is
// q's sender and text its text in small letters.
func (q *Question) asksFor(m *message, from uint64, text string) bool {
	switch {
	case m.Kind == kindNote, m.Choice != "", m.Newer != 0,
		m.First != 0 && text == "" && from == 0,
		from != 0 && m.From != from,
		q.Path != "" && (m.Path == "" || !under(m.Path, q.Path)),
		text != "" && !strings.Contains(strings.ToLower(m.Subject), text) && !strings.Contains(strings.ToLower(m.Body), text):
		return false
	}
	return true
}
