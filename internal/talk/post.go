//go:build linux

package talk

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cplieger/bolttable/v2"
	"github.com/cplieger/bolttable/v2/ordkey"
)

const (
	maxSubject = 120
	maxBody    = 64 << 10
	maxOptions = 20
	// takeBack is how long its sender can take a message back or replace it.
	takeBack = time.Hour
)

// Draft is a message to send. Exactly one of Path, To, Everybody and Answers
// says where it goes.
type Draft struct {
	Path      string
	To        []string // names
	Everybody bool
	Answers   uint64

	Subject  string // a reply has none
	Body     string
	Replaces uint64 // an own message this one stands for
	Options  []string
	Wanted   int           // tell the asker at so many answers
	Open     time.Duration // how long the vote runs
	Choice   string        // the answer to a vote
}

// Sent says what became of a message.
type Sent struct {
	ID    uint64
	Woken []Agent // by name
	Quiet int
	// Notes are lines for the sender, such as a name nobody has.
	Notes []string
}

// Send stores d as s's message and puts it into the boxes the rule names. The
// sender's own agent is changed first by c, in the same save.
func (t *Talk) Send(ctx context.Context, s Speaker, c *Change, d *Draft) (out Sent, err error) {
	if err := d.check(); err != nil {
		return out, err
	}
	life, err := t.life(ctx)
	if err != nil {
		return out, err
	}
	_, err = t.edit(ctx, s, func(tx *bolttable.Tx, me uint64, a *agent) error {
		if c != nil {
			if err := a.apply(tx.Read(), me, c); err != nil {
				return err
			}
		}
		now := time.Now()
		m := message{Kind: Post, From: me, Path: d.Path, Subject: d.Subject, Body: d.Body, Choice: d.Choice, At: now, Ends: now.Add(life)}
		if len(d.Options) > 0 {
			m.Kind = Vote
			m.Question = &question{Options: d.Options, Wanted: d.Wanted, Until: now.Add(d.Open)}
			m.Ends = later(m.Ends, m.Question.Until.Add(24*time.Hour))
		}
		a.Wrote = later(a.Wrote, m.Ends)
		p := parcel{tx: tx, now: now, me: me, m: &m, out: &out, to: map[uint64]slot{}}
		if err := p.address(d); err != nil {
			return err
		}
		if d.Replaces != 0 {
			if err := p.replace(d.Replaces); err != nil {
				return err
			}
		}
		return p.deliver()
	})
	return out, err
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (d *Draft) check() error {
	places := 0
	for _, set := range []bool{d.Path != "", len(d.To) > 0, d.Everybody, d.Answers != 0} {
		if set {
			places++
		}
	}
	if places != 1 {
		return refuse(Invalid, "a message goes to one place: a path, names, everybody, or as an answer to a message")
	}
	if d.Path != "" {
		if err := checkPath(d.Path); err != nil {
			return err
		}
	}
	if d.Answers == 0 {
		if err := line("the subject", d.Subject, maxSubject); err != nil {
			return err
		}
	}
	if d.Body == "" && d.Choice == "" || len(d.Body) > maxBody || !utf8.ValidString(d.Body) {
		return refuse(Invalid, "the text must be 1 to %d bytes of UTF-8", maxBody)
	}
	return d.checkVote()
}

func (d *Draft) checkVote() error {
	if len(d.Options) == 0 {
		return nil
	}
	if d.Path == "" {
		return refuse(Invalid, "a vote stands on a path, where whoever it concerns finds it")
	}
	if len(d.Options) < 2 || len(d.Options) > maxOptions || d.Wanted < 0 || d.Open < time.Minute || d.Open > maxLease {
		return refuse(Invalid, "a vote has 2 to %d answers to choose from and runs between a minute and %s", maxOptions, maxLease)
	}
	for i, o := range d.Options {
		if err := line("an answer to choose", o, maxSubject); err != nil {
			return err
		}
		if slices.Contains(d.Options[:i], o) {
			return refuse(Invalid, "the answer %q stands there twice", o)
		}
	}
	return nil
}

// parcel is a message on its way into boxes.
type parcel struct {
	tx  *bolttable.Tx
	now time.Time
	me  uint64
	m   *message
	out *Sent
	to  map[uint64]slot
}

// give puts the message into id's box. The first reason stays, and one that
// wakes wins over one that does not.
func (p *parcel) give(id uint64, why Why, wakes bool) {
	if id == 0 || id == p.me {
		return
	}
	if old, in := p.to[id]; !in || wakes && !old.Wakes {
		p.to[id] = slot{Why: why, Wakes: wakes}
	}
}

func (p *parcel) note(format string, a ...any) {
	p.out.Notes = append(p.out.Notes, fmt.Sprintf(format, a...))
}

// address is the one rule: who follows the place, and whom the text names.
func (p *parcel) address(d *Draft) error {
	if err := p.place(d); err != nil {
		return err
	}
	if p.m.Choice != "" { // the answer to a vote wakes nobody, the asker is told at the wanted number and at the end
		return nil
	}
	for _, name := range mentions(d.Subject + "\n\n" + d.Body) {
		if name == "all" {
			for id, s := range p.to {
				if !s.Wakes {
					p.to[id] = slot{Why: Everybody, Wakes: true}
				}
			}
			continue
		}
		id, a, found, err := named(p.tx.Read(), name)
		switch {
		case err != nil:
			return err
		case !found || !a.here(p.now):
			p.note("nobody is called @%s", name)
		default:
			p.give(id, Named, true)
		}
	}
	return nil
}

// place finds who gets the message because of where it is put.
func (p *parcel) place(d *Draft) error {
	switch {
	case d.Answers != 0:
		return p.reply(d)
	case len(d.To) > 0:
		p.m.Kind = Direct
		for _, name := range d.To {
			id, a, found, err := named(p.tx.Read(), strings.TrimPrefix(name, "@"))
			switch {
			case err != nil:
				return err
			case !found || !a.here(p.now):
				return refuse(NotFound, "nobody is called @%s: grelot who lists everybody", strings.TrimPrefix(name, "@"))
			case !slices.Contains(p.m.To, id):
				p.m.To = append(p.m.To, id)
			}
			p.give(id, Received, true)
		}
		return nil
	case d.Everybody:
		p.m.Kind = Announcement
	}
	return p.each(func(id uint64, a *agent) {
		switch {
		case p.m.Kind == Announcement:
			p.give(id, Everybody, true)
		case slices.ContainsFunc(a.Follows, func(f string) bool { return under(d.Path, f) }):
			p.give(id, Follows, true)
		case slices.ContainsFunc(a.Paths, func(w string) bool { return under(d.Path, w) }):
			p.give(id, WorksHere, false)
		}
	})
}

// each runs fn for every agent that has a box.
func (p *parcel) each(fn func(uint64, *agent)) error {
	return agents.Scan(p.tx.Read(), bolttable.Range{}, func(id uint64, a *agent) (bool, error) {
		if a.here(p.now) {
			fn(id, a)
		}
		return true, nil
	})
}

// reply gives an answer to who wrote what it answers, to who wrote the first
// message, and to who follows that one. Nobody else gets it: they see the
// number of replies.
func (p *parcel) reply(d *Draft) error {
	answered, found, err := messages.Get(p.tx.Read(), d.Answers)
	switch {
	case err != nil:
		return err
	case !found:
		return refuse(NotFound, "message %d is not there any more", d.Answers)
	case answered.Kind == Note:
		return refuse(Invalid, "message %d is grelot's own word: nobody would read an answer", d.Answers)
	}
	p.m.Kind, p.m.Answers, p.m.First = Reply, d.Answers, d.Answers
	first := answered
	if answered.First != 0 {
		p.m.First = answered.First
		if first, found, err = messages.Get(p.tx.Read(), answered.First); err != nil {
			return err
		} else if !found {
			return refuse(NotFound, "message %d is not there any more", answered.First)
		}
	}
	p.m.Path, p.m.Subject = first.Path, first.Subject
	first.Ends = later(first.Ends, p.m.Ends) // it stays as long as what stands under it
	if err := messages.Put(p.tx, p.m.First, &first); err != nil {
		return err
	}
	if d.Choice != "" {
		return p.choose(&first, d)
	}
	p.give(answered.From, Answered, true)
	p.give(first.From, Started, true)
	return p.each(func(id uint64, a *agent) {
		if slices.Contains(a.Posts, p.m.First) {
			p.give(id, Follows, true)
		}
	})
}

// choose checks an answer to a vote and tells the asker when the wanted
// number is there.
func (p *parcel) choose(first *message, d *Draft) error {
	q := first.Question
	switch {
	case q == nil:
		return refuse(Invalid, "message %d is no vote", p.m.First)
	case q.Closed || !p.now.Before(q.Until):
		return refuse(TooLate, "the vote %d has ended", p.m.First)
	case !slices.Contains(q.Options, d.Choice):
		return refuse(Invalid, "choose one of: %s", strings.Join(q.Options, " / "))
	}
	if q.Reached || q.Wanted == 0 {
		return nil
	}
	votes, err := choices(p.tx.Read(), p.m.First)
	if err != nil {
		return err
	}
	votes[p.me] = d.Choice
	if len(votes) < q.Wanted {
		return nil
	}
	q.Reached = true
	if err := messages.Put(p.tx, p.m.First, first); err != nil {
		return err
	}
	return tell(p.tx, p.now, first.From, p.m.First, fmt.Sprintf("The vote %d has its %d answers: %s", p.m.First, q.Wanted, tally(q, votes)))
}

// choices is the last choice of each agent in the vote first.
func choices(r *bolttable.ReadTx, first uint64) (map[uint64]string, error) {
	votes := map[uint64]string{}
	err := replies(r, first, func(_ uint64, m *message) {
		if m.Choice != "" && !m.Taken {
			votes[m.From] = m.Choice
		}
	})
	return votes, err
}

// replies runs fn for every reply under first, the oldest first.
func replies(r *bolttable.ReadTx, first uint64, fn func(uint64, *message)) error {
	return byFirst.Scan(r, bolttable.Range{Prefix: ordkey.AppendUint64(nil, first)}, func(h bolttable.IndexHit[uint64]) (bool, error) {
		m, found, err := byFirst.Row(r, h)
		if found {
			fn(h.RowKey, &m)
		}
		return err == nil, err
	})
}

func tally(q *question, votes map[uint64]string) string {
	parts := make([]string, len(q.Options))
	for i, o := range q.Options {
		n := 0
		for _, v := range votes {
			if v == o {
				n++
			}
		}
		parts[i] = fmt.Sprintf("%s %d", o, n)
	}
	return strings.Join(parts, ", ")
}

// tell puts grelot's own word about message about into id's box.
func tell(tx *bolttable.Tx, now time.Time, id, about uint64, text string) error {
	if id == 0 {
		return nil
	}
	if a, found, err := agents.Get(tx.Read(), id); err != nil || !found || !a.here(now) {
		return err
	}
	n, err := messages.NextID(tx)
	if err != nil {
		return err
	}
	if err := messages.Put(tx, n, &message{Kind: Note, To: []uint64{id}, Answers: about, Subject: text, At: now, Ends: now.Add(sleepFor)}); err != nil {
		return err
	}
	return boxes.Put(tx, slotKey{id, n}, &slot{Why: Received, Wakes: true})
}

// replace puts the message in the place of an own one: who has not read that
// one never learns of it.
func (p *parcel) replace(old uint64) error {
	m, err := own(p.tx.Read(), p.me, old, p.now)
	if err != nil {
		return err
	}
	if m.Kind != p.m.Kind || m.Path != p.m.Path || m.First != p.m.First {
		return refuse(Invalid, "message %d stands elsewhere: a new text goes to the same place as the old one", old)
	}
	if p.m.Question != nil {
		return refuse(Invalid, "a vote is not replaced: take it back and open a new one")
	}
	id, err := p.number()
	if err != nil {
		return err
	}
	m.Newer = id
	if err := messages.Put(p.tx, old, &m); err != nil {
		return err
	}
	return unread(p.tx, old)
}

// number is the message's number, taken when it is first asked for.
func (p *parcel) number() (uint64, error) {
	if p.out.ID != 0 {
		return p.out.ID, nil
	}
	id, err := messages.NextID(p.tx)
	p.out.ID = id
	return id, err
}

// own reads a message its sender may still change.
func own(r *bolttable.ReadTx, me, id uint64, now time.Time) (message, error) {
	m, found, err := messages.Get(r, id)
	switch {
	case err != nil:
		return m, err
	case !found:
		return m, refuse(NotFound, "message %d is not there any more", id)
	case m.From != me:
		return m, refuse(NotYours, "message %d is not yours", id)
	case m.Taken || m.Newer != 0:
		return m, refuse(TooLate, "message %d was taken back or replaced already", id)
	case now.Sub(m.At) > takeBack:
		return m, refuse(TooLate, "message %d is older than an hour: write a new one", id)
	}
	return m, nil
}

// unread takes message id out of every box where it is not read yet.
func unread(tx *bolttable.Tx, id uint64) error {
	var from []uint64
	if err := byMessage.Scan(tx.Read(), bolttable.Range{Prefix: ordkey.AppendUint64(nil, id)}, func(h bolttable.IndexHit[slotKey]) (bool, error) {
		a, _, err := agents.Get(tx.Read(), h.RowKey.agent)
		if a.Read < id {
			from = append(from, h.RowKey.agent)
		}
		return err == nil, err
	}); err != nil {
		return err
	}
	for _, a := range from {
		if _, err := boxes.Delete(tx, slotKey{a, id}); err != nil {
			return err
		}
	}
	return nil
}

// Retract takes an own message back: its text is gone, and who has not read
// it never learns of it.
func (t *Talk) Retract(ctx context.Context, s Speaker, id uint64) error {
	_, err := t.edit(ctx, s, func(tx *bolttable.Tx, me uint64, _ *agent) error {
		m, err := own(tx.Read(), me, id, time.Now())
		if err != nil {
			return err
		}
		m.Taken, m.Subject, m.Body, m.Question = true, "(taken back)", "", nil
		if err := messages.Put(tx, id, &m); err != nil {
			return err
		}
		return unread(tx, id)
	})
	return err
}

// deliver stores the message and its place in every box.
func (p *parcel) deliver() error {
	id, err := p.number()
	if err != nil {
		return err
	}
	if err := messages.Put(p.tx, id, p.m); err != nil {
		return err
	}
	for _, to := range slices.Sorted(maps.Keys(p.to)) {
		s := p.to[to]
		if err := boxes.Put(p.tx, slotKey{to, id}, &s); err != nil {
			return err
		}
		if !s.Wakes {
			p.out.Quiet++
			continue
		}
		a, _, err := agents.Get(p.tx.Read(), to)
		if err != nil {
			return err
		}
		p.out.Woken = append(p.out.Woken, a.view(to, p.now))
	}
	slices.SortFunc(p.out.Woken, func(a, b Agent) int { return strings.Compare(a.Name, b.Name) })
	return nil
}

// CloseVotes ends every vote whose time is over and tells its asker. It
// answers when the next one ends, the zero time for none.
func (t *Talk) CloseVotes(ctx context.Context) (next time.Time, err error) {
	var due []uint64
	now := time.Now()
	if err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		return open.Scan(r, bolttable.Range{}, func(h bolttable.IndexHit[uint64]) (bool, error) {
			m, found, err := open.Row(r, h)
			if err != nil || !found {
				return err == nil, err
			}
			if m.Question.Until.After(now) {
				next = m.Question.Until
				return false, nil
			}
			due = append(due, h.RowKey)
			return true, nil
		})
	}); err != nil || len(due) == 0 {
		return next, err
	}
	return next, t.DB.Update(ctx, func(tx *bolttable.Tx) error {
		for _, id := range due {
			m, found, err := messages.Get(tx.Read(), id)
			if err != nil {
				return err
			}
			if !found || m.Question == nil || m.Question.Closed {
				continue
			}
			votes, err := choices(tx.Read(), id)
			if err != nil {
				return err
			}
			m.Question.Closed = true
			if err := messages.Put(tx, id, &m); err != nil {
				return err
			}
			if err := tell(tx, now, m.From, id, fmt.Sprintf("The vote %d has ended with %d answers: %s", id, len(votes), tally(m.Question, votes))); err != nil {
				return err
			}
		}
		return nil
	})
}
