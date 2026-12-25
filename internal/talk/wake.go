//go:build linux

package talk

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cplieger/bolttable/v2"
)

const (
	// bridge is how long after its last wait a watcher still counts as
	// running: it starts again after each signal.
	bridge = 90 * time.Second
	// restart is the same at the end of a turn, when it should run again.
	restart = 15 * time.Second
	// turnLapse is how long a turn lasts whose end nobody reports, and how
	// long an agent that asked something counts as at work.
	turnLapse = 5 * time.Minute
	// answerTime is how long after a signal the session must have done
	// something; else it counts as not listening.
	answerTime = 5 * time.Minute
	// longTurn is how long a turn that nobody ended still explains silence,
	// and any silence where the session's turns are not reported.
	longTurn = time.Hour
)

// again is how long after each signal the next one goes out while its
// messages stay unread. After the last there is none.
var again = [...]time.Duration{3 * time.Minute, 15 * time.Minute, time.Hour}

// wakes is what is known of each agent's session, in memory alone: after a
// restart of the server a signal comes once more, nothing worse.
type wakes struct {
	mu sync.Mutex
	m  map[uint64]*pulse
}

type pulse struct {
	look    chan struct{} // closed when there may be something new
	waits   int
	newest  *int      // the wait that counts; an older one ends
	closed  time.Time // when the last wait ended
	watched bool      // a watcher ran since the registration
	missed  bool      // the turn was held once for the stopped watcher
	sign    time.Time // the last request of the agent itself
	turn    time.Time // when the open turn was last heard of
	turns   bool      // its host reports turns
	over    bool      // the session ended; its next request takes that back
	asked   time.Time // the first signal since sign
	deaf    bool      // it did not react to that
	noted   uint64    // the newest message whose sender was told so
	held    uint64    // the newest message a turn was held for
	sent    []time.Time
	told    uint64 // the newest message a signal told of
	toldAt  time.Time
	times   int
}

func newWakes() *wakes { return &wakes{m: map[uint64]*pulse{}} }

// with runs fn on id's pulse under the lock.
func (w *wakes) with(id uint64, fn func(*pulse)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p := w.m[id]
	if p == nil {
		p = &pulse{look: make(chan struct{})}
		w.m[id] = p
	}
	fn(p)
}

// look has every wait of id look again.
func (w *wakes) look(id uint64) {
	w.with(id, func(p *pulse) {
		close(p.look)
		p.look = make(chan struct{})
	})
}

// sign records that id's session did something itself.
func (w *wakes) sign(id uint64) {
	w.with(id, func(p *pulse) { p.sign, p.over, p.deaf = time.Now(), false, false })
}

// pace reports whether id may send one more message now, and counts it.
func (w *wakes) pace(id uint64) (ok bool) {
	w.with(id, func(p *pulse) {
		minute := time.Now().Add(-time.Minute)
		p.sent = slices.DeleteFunc(p.sent, func(t time.Time) bool { return !t.After(minute) })
		if ok = len(p.sent) < perMinute; ok {
			p.sent = append(p.sent, time.Now())
		}
	})
	return ok
}

// forget drops what is known of agents that are gone.
func (w *wakes) forget(gone func(id uint64) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.m, func(id uint64, p *pulse) bool { return p.waits == 0 && gone(id) })
}

// fresh forgets what was known of id's session, for a new one.
func (w *wakes) fresh(id uint64) {
	w.with(id, func(p *pulse) {
		close(p.look)
		*p = pulse{look: make(chan struct{}), waits: p.waits, newest: p.newest, sent: p.sent, sign: time.Now()}
	})
}

// Watched reports whether a watcher of id runs, and when id was last heard
// of, the zero time when never since the server started.
func (w *wakes) Watched(id uint64) (runs bool, last time.Time) {
	w.with(id, func(p *pulse) { runs, last = p.runs(time.Now(), bridge) && !p.deaf, p.sign })
	return runs, last
}

func (p *pulse) runs(now time.Time, gap time.Duration) bool {
	return p.waits > 0 || !p.closed.IsZero() && now.Sub(p.closed) < gap
}

// Signal tells an agent to read its box: Newest is the newest message that
// wakes, Count how many of them there are.
type Signal struct {
	Newest uint64
	Count  int
}

// Wait holds until there is a signal for the speaker, and answers none when
// ctx ends first. A newer wait of the same agent ends this one: Replaced.
// leaves says that the watcher ends with a signal, so that from then on none
// runs until it is started again.
func (t *Talk) Wait(ctx context.Context, s Speaker, leaves bool) (sig *Signal, err error) {
	id, err := t.id(ctx, s)
	if err != nil {
		return nil, err
	}
	mine := t.enter(id)
	defer func() { t.leave(id, leaves && sig != nil) }()
	for {
		look, err := t.current(id, mine)
		if err != nil {
			return nil, err
		}
		now, err := t.id(ctx, s)
		if err != nil || now != id {
			return nil, unlessDone(ctx, err)
		}
		next, err := t.due(ctx, id, mine, &sig)
		if err != nil {
			return nil, unlessDone(ctx, err)
		}
		if sig != nil {
			return sig, nil
		}
		if !pause(ctx, look, next) {
			return nil, nil
		}
	}
}

// enter makes a new wait the one of id that counts, and answers its mark.
func (t *Talk) enter(id uint64) *int {
	mine := new(int)
	t.with(id, func(p *pulse) {
		p.waits++
		p.newest, p.watched, p.missed = mine, true, false
		close(p.look) // an older wait looks, and ends
		p.look = make(chan struct{})
	})
	return mine
}

// leave ends a wait of id. After a signal that ends the watcher, or the end of
// the session, no watcher counts as running.
func (t *Talk) leave(id uint64, signalled bool) {
	t.with(id, func(p *pulse) {
		p.waits--
		p.closed = time.Now()
		if signalled || p.over {
			p.closed = time.Time{}
		}
	})
}

// current refuses a wait that a newer one or the end of the session has
// ended, and else answers what tells it to look again.
func (t *Talk) current(id uint64, mine *int) (chan struct{}, error) {
	var look chan struct{}
	replaced, over := false, false
	t.with(id, func(p *pulse) { look, replaced, over = p.look, p.newest != mine, p.over })
	switch {
	case replaced:
		return nil, refuse(Replaced, "another watcher of this session runs")
	case over:
		return nil, refuse(Over, "this session has ended")
	}
	return look, nil
}

// unlessDone is err, or nil once ctx has ended: a wait that is given up has
// not failed.
func unlessDone(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// pause holds until look closes or next has passed, and reports false when ctx
// ends first.
func pause(ctx context.Context, look <-chan struct{}, next time.Duration) bool {
	timer := time.NewTimer(next)
	defer timer.Stop()
	select {
	case <-look:
	case <-timer.C:
	case <-ctx.Done():
		return false
	}
	return true
}

func (t *Talk) id(ctx context.Context, s Speaker) (id uint64, err error) {
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, _, err = self(r, s)
		return err
	})
	return id, err
}

// due puts the signal id is owed now into sig, for the wait mine alone, or
// answers how long until there may be one.
func (t *Talk) due(ctx context.Context, id uint64, mine *int, sig **Signal) (next time.Duration, err error) {
	var u Unread
	var newest uint64
	if err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		a, _, err := agents.Get(r, id)
		if err == nil {
			u, newest, err = count(r, id, &a)
		}
		return err
	}); err != nil {
		return 0, err
	}
	next = time.Hour
	if u.Wakes == 0 {
		return next, nil
	}
	t.with(id, func(p *pulse) {
		if p.newest != mine {
			next = 0 // the newer wait takes it
			return
		}
		wait, now := p.owes(time.Now(), newest)
		next = wait
		if now {
			*sig = &Signal{Newest: newest, Count: u.Wakes}
			t.counts.signal()
		}
	})
	return next, nil
}

// owes reports whether a signal for the message newest goes out now, and
// counts it as sent. next is how long until one may go out.
func (p *pulse) owes(now time.Time, newest uint64) (next time.Duration, send bool) {
	switch {
	case newest > p.told:
		if open := p.turn.Add(turnLapse).Sub(now); !p.turn.IsZero() && open > 0 {
			return open, false // the end of the turn shows it
		}
		p.times = 0
	case p.times > len(again):
		return time.Hour, false
	default:
		if wait := p.toldAt.Add(again[p.times-1]).Sub(now); wait > 0 {
			return wait, false
		}
	}
	p.told, p.toldAt = newest, now
	p.times++
	if !p.asked.After(p.sign) {
		p.asked = now
	}
	return time.Hour, true
}

// TurnBegins says that the speaker works on a prompt: until the turn ends
// no first signal goes out, since its end shows what came.
func (t *Talk) TurnBegins(ctx context.Context, s Speaker) error {
	id, err := t.id(ctx, s)
	if err == nil {
		t.with(id, func(p *pulse) { p.turn, p.turns, p.sign, p.over, p.deaf = time.Now(), true, time.Now(), false, false })
	}
	return err
}

// Rest is what stands in the way of the end of a turn.
type Rest struct {
	Unread Unread
	// Fresh says that something that wakes came since a turn was last held.
	Fresh bool
	// Stopped says, once each time, that the watcher has stopped.
	Stopped bool
}

// startTime is how long the end of a turn waits for a watcher that was just
// started.
const startTime = 2 * time.Second

// TurnEnds answers what the speaker should do before it rests. again says that
// this turn was held already: then nothing is asked for, it only ends.
func (t *Talk) TurnEnds(ctx context.Context, s Speaker, again bool) (rest Rest, err error) {
	var id, newest uint64
	if err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		me, a, err := self(r, s)
		if err == nil {
			id = me
			rest.Unread, newest, err = count(r, me, &a)
		}
		return err
	}); err != nil {
		return rest, err
	}
	if !again {
		t.settle(ctx, id)
	}
	t.with(id, func(p *pulse) {
		now := time.Now()
		p.sign, p.over, p.deaf, p.turn = now, false, false, time.Time{}
		if again {
			return
		}
		if rest.Unread.Wakes > 0 && newest > p.held { // shown now, so the next signal is a reminder
			rest.Fresh = true
			p.held, p.told, p.toldAt, p.times = newest, newest, now, 1
		}
		if p.watched && !p.missed && !p.runs(now, restart) {
			p.missed, rest.Stopped = true, true
		}
	})
	t.look(id)
	return rest, nil
}

// settle gives a watcher that ended with a signal, and was started again in
// this turn, a moment to arrive.
func (t *Talk) settle(ctx context.Context, id uint64) {
	ctx, cancel := context.WithTimeout(ctx, startTime)
	defer cancel()
	for {
		var look chan struct{}
		waits := false
		t.with(id, func(p *pulse) { look, waits = p.look, p.watched && !p.missed && !p.runs(time.Now(), restart) })
		if !waits {
			return
		}
		select {
		case <-look:
		case <-ctx.Done():
			return
		}
	}
}

// SessionEnds says that the speaker's session has ended: its watcher ends too.
// The name and its box stay.
func (t *Talk) SessionEnds(ctx context.Context, s Speaker) error {
	id, err := t.id(ctx, s)
	if err == nil {
		t.with(id, func(p *pulse) { p.over, p.closed, p.turn = true, time.Time{}, time.Time{} })
		t.look(id)
	}
	return err
}

// silent is an agent that did not react to the signal of a time, with the
// messages whose senders are to learn of it: after noted, up to told.
type silent struct {
	id, noted, told uint64
	asked           time.Time
}

// unheard lists the agents that did not react to a signal in time. A session
// in a turn is busy: the signal waits until that ends.
func (w *wakes) unheard(now time.Time) []silent {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []silent
	for id, p := range w.m {
		patience := answerTime
		if !p.turns || !p.turn.IsZero() && now.Sub(p.turn) < longTurn {
			patience = longTurn
		}
		if !p.deaf && p.asked.After(p.sign) && now.Sub(p.asked) >= patience {
			out = append(out, silent{id: id, noted: p.noted, told: p.told, asked: p.asked})
		}
	}
	return out
}

// tellUnheard tells whoever wrote to an agent that does not react. One that
// could not be written down is tried again at the next call.
func (t *Talk) tellUnheard(ctx context.Context) error {
	var failed error
	for _, s := range t.unheard(time.Now()) {
		if err := t.DB.Update(ctx, func(tx *bolttable.Tx) error { return tellSenders(tx, &s) }); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		t.with(s.id, func(p *pulse) {
			if p.asked.Equal(s.asked) {
				p.deaf, p.noted = p.asked.After(p.sign), s.told
				t.counts.deaf()
			}
		})
	}
	return failed
}

// tellSenders tells each sender of an unread message that was to wake s that
// nobody reacts there. It names nobody else's message.
func tellSenders(tx *bolttable.Tx, s *silent) error {
	a, found, err := agents.Get(tx.Read(), s.id)
	if err != nil || !found {
		return err
	}
	unread := map[uint64][]uint64{}
	if err := waiting(tx.Read(), s.id, &a, func(n uint64, sl *slot) error {
		m, found, err := messages.Get(tx.Read(), n)
		if err == nil && found && sl.Wakes && n > s.noted && n <= s.told && m.From != 0 {
			unread[m.From] = append(unread[m.From], n)
		}
		return err
	}); err != nil {
		return err
	}
	for _, from := range slices.Sorted(maps.Keys(unread)) {
		own := unread[from]
		numbers := strings.Trim(strings.ReplaceAll(fmt.Sprint(own), " ", ", "), "[]")
		text := fmt.Sprintf("@%s does not react: it was told of your message %s and did nothing since. It is read when that session runs again", a.Name, numbers)
		if err := tell(tx, time.Now(), from, own[len(own)-1], text); err != nil {
			return err
		}
	}
	return nil
}

// Tidy ends the votes whose time is over, frees the tasks of names that fell
// asleep, tells of agents that do not react, and forgets those that are gone.
func (t *Talk) Tidy(ctx context.Context) error {
	if _, err := t.closeVotes(ctx); err != nil {
		return err
	}
	if err := t.freeAsleep(ctx); err != nil {
		return err
	}
	if err := t.tellUnheard(ctx); err != nil {
		return err
	}
	return t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		t.forget(func(id uint64) bool {
			_, found, err := agents.Get(r, id)
			return err == nil && !found
		})
		return nil
	})
}
