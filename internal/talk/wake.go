//go:build linux

package talk

import (
	"context"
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
	told    uint64    // the newest message a signal told of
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
func (w *wakes) sign(id uint64) { w.with(id, func(p *pulse) { p.sign = time.Now() }) }

// fresh forgets what was known of id's session, for a new one.
func (w *wakes) fresh(id uint64) {
	w.with(id, func(p *pulse) {
		close(p.look)
		*p = pulse{look: make(chan struct{}), waits: p.waits, newest: p.newest, sign: time.Now()}
	})
}

// Watched reports whether a watcher of id runs, and when id was last heard
// of, the zero time when never since the server started.
func (w *wakes) Watched(id uint64) (runs bool, last time.Time) {
	w.with(id, func(p *pulse) { runs, last = p.runs(time.Now(), bridge), p.sign })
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
func (t *Talk) Wait(ctx context.Context, s Speaker) (*Signal, error) {
	id, err := t.id(ctx, s)
	if err != nil {
		return nil, err
	}
	mine := new(int)
	t.with(id, func(p *pulse) {
		p.waits++
		p.newest, p.watched, p.missed = mine, true, false
		close(p.look) // an older wait looks, and ends
		p.look = make(chan struct{})
	})
	defer t.with(id, func(p *pulse) {
		p.waits--
		p.closed = time.Now()
	})
	for {
		var look chan struct{}
		replaced := false
		t.with(id, func(p *pulse) { look, replaced = p.look, p.newest != mine })
		if replaced {
			return nil, refuse(Replaced, "another watcher of this session runs")
		}
		now, err := t.id(ctx, s)
		if err != nil || now != id {
			if ctx.Err() != nil {
				return nil, nil
			}
			return nil, err
		}
		sig, next, err := t.due(ctx, id)
		if err != nil || sig != nil {
			if ctx.Err() != nil {
				return nil, nil
			}
			return sig, err
		}
		timer := time.NewTimer(next)
		select {
		case <-look:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return nil, nil
		}
		timer.Stop()
	}
}

func (t *Talk) id(ctx context.Context, s Speaker) (id uint64, err error) {
	err = t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		id, _, err = self(r, s)
		return err
	})
	return id, err
}

// due answers the signal id is owed now, or how long until it may be.
func (t *Talk) due(ctx context.Context, id uint64) (sig *Signal, next time.Duration, err error) {
	var u Unread
	var newest uint64
	if err := t.DB.View(ctx, func(r *bolttable.ReadTx) error {
		a, _, err := agents.Get(r, id)
		if err == nil {
			u, newest, err = count(r, id, &a)
		}
		return err
	}); err != nil {
		return nil, 0, err
	}
	next = time.Hour
	if u.Wakes == 0 {
		return nil, next, nil
	}
	t.with(id, func(p *pulse) {
		now := time.Now()
		if newest > p.told {
			if open := p.turn.Add(turnLapse).Sub(now); !p.turn.IsZero() && open > 0 {
				next = open // the end of the turn shows it
				return
			}
			p.times = 0
		} else {
			if p.times > len(again) {
				return
			}
			if wait := p.toldAt.Add(again[p.times-1]).Sub(now); wait > 0 {
				next = wait
				return
			}
		}
		p.told, p.toldAt = newest, now
		p.times++
		sig = &Signal{Newest: newest, Count: u.Wakes}
	})
	return sig, next, nil
}

// TurnBegins says that the speaker works on a prompt: until the turn ends
// no first signal goes out, since its end shows what came.
func (t *Talk) TurnBegins(ctx context.Context, s Speaker) error {
	id, err := t.id(ctx, s)
	if err == nil {
		t.with(id, func(p *pulse) { p.turn, p.sign = time.Now(), time.Now() })
	}
	return err
}

// Rest is what stands in the way of the end of a turn.
type Rest struct {
	Unread Unread
	// Stopped says, once each time, that the watcher has stopped.
	Stopped bool
}

// TurnEnds answers what the speaker should do before it rests.
func (t *Talk) TurnEnds(ctx context.Context, s Speaker) (rest Rest, err error) {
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
	t.with(id, func(p *pulse) {
		now := time.Now()
		p.sign, p.turn = now, time.Time{}
		if rest.Unread.Wakes > 0 { // shown now, so the next signal is a reminder
			p.told, p.toldAt, p.times = newest, now, 1
		}
		if p.watched && !p.missed && !p.runs(now, restart) {
			p.missed, rest.Stopped = true, true
		}
	})
	t.look(id)
	return rest, nil
}
