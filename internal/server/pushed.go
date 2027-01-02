//go:build linux

package server

import (
	"time"

	"github.com/cplieger/grelot/internal/store"
)

const (
	// pushFails is how long a tool can take no wake before nothing counts as there to wake its agent, and pushSettles how long it has
	// to take them again before a watcher that was started meanwhile ends.
	pushFails   = 2 * time.Minute
	pushSettles = 2 * time.Minute
)

// pushed is the way to an agent by the API of its tool. Each wake goes this way first, and by a watcher when the tool does not take it.
// All but the session is read and set within [sessions.of].
type pushed struct {
	*wait
	failing time.Time // since when the tool takes none, zero while it does
	healthy time.Time // since when it does, zero until the first one
	retry   time.Time // when it can be asked once more
	stuck   bool      // it did not take the last wake, so a watcher can have it
	off     bool      // it takes none for this session
	lost    bool      // nothing counts as there to wake the agent
}

// pushes has the wakes of a session go to its tool from now on.
func (s *sessions) pushes(on store.Session, agent int64) *pushed {
	p := &pushed{wait: &wait{all: s, on: on}}
	s.of(on, func(o *session) bool {
		o.push, o.agent, o.away, o.told = p, agent, false, false
		return true
	})
	return p
}

func (p *pushed) close() {
	p.all.of(p.on, func(o *session) bool {
		if o.push == p {
			o.push, o.left = nil, p.all.now()
		}
		return true
	})
}

// first says that the next wake is for the tool.
func (o *session) first() bool { return o.push != nil && !o.push.off && !o.push.stuck }

// watched says that a watcher waits, or is about to ask again.
func (o *session) watched(now time.Time) bool { return o.newest != nil || now.Sub(o.left) < askAgain }

// carried says that the tool counts as what wakes the agent.
func (o *session) carried() bool { return o.push != nil && !o.push.lost && !o.ended }

// anew has a tool asked again that took nothing for a session, which has begun or registered since.
func (s *sessions) anew(on store.Session) {
	s.of(on, func(o *session) bool {
		if p := o.push; p != nil && p.off {
			p.failing, p.stuck, p.off, p.lost = time.Time{}, false, false, false
			o.away, o.told = false, false
		}
		return true
	})
}

// step is what the server does next for such a session: look at a time or when changed is closed, or at once without a time.
type step struct {
	changed <-chan struct{}
	at      time.Time
	over    bool // another one is there in its place, or none
	lost    bool // the agent does not count as woken by it
	off     bool // the tool is not asked again for it
}

func (p *pushed) next() (n step) {
	p.all.of(p.on, func(o *session) bool {
		now := p.all.now()
		n = step{changed: o.changed, at: o.quiet(now), over: o.push != p, lost: !o.carried(), off: p.off}
		switch {
		case p.off, o.ended, p.stuck && o.newest != nil:
			n.at = now.Add(time.Hour)
		case p.stuck && o.watched(now):
			n.at = o.left.Add(askAgain)
		case p.stuck && now.Before(p.retry):
			n.at = p.retry
		}
		return false
	})
	return n
}

// missed says that a wake was given out that nobody got.
func (p *pushed) missed() (is bool) {
	p.all.of(p.on, func(o *session) bool { is = o.missed; return false })
	return is
}

// tries says whether a wake can go out now: something can have happened since the last look, and a watcher can have it meanwhile. Until
// [pushed.took] nobody has it.
func (p *pushed) tries(wake store.Wake) (can bool) {
	p.all.of(p.on, func(o *session) bool {
		if o.wake == wake && o.gives > 0 && !o.missed {
			return false
		}
		o.missed = true
		now := p.all.now()
		if can = o.push == p && !p.off && !o.ended && (!p.stuck || !o.watched(now)) && o.quiet(now).IsZero(); can {
			p.stuck = false // no watcher gives it meanwhile
		}
		return false
	})
	return can
}

// took notes that the tool has a wake, and says how often it was given out.
func (p *pushed) took(wake store.Wake) (gives int) {
	p.all.of(p.on, func(o *session) bool {
		if wake != o.wake {
			o.wake, o.gives = wake, 0
		}
		o.gives++
		now := p.all.now()
		o.woken, o.missed, o.taken, o.away, o.told = now, false, true, false, false
		p.failing, p.stuck, p.lost, gives = time.Time{}, false, false, o.gives
		if p.healthy.IsZero() {
			p.healthy = now
		}
		return true
	})
	return gives
}

// fails notes that the tool did not take a wake. It can be asked again at a time, or never with none. lost says that no wait for that is
// worth it. It reports whether nothing counts as there to wake the agent since this one.
func (p *pushed) fails(retry time.Time, lost bool) (since bool) {
	p.all.of(p.on, func(o *session) bool {
		now := p.all.now()
		if p.failing.IsZero() {
			p.failing = now
		}
		p.healthy, p.retry, p.stuck, p.off = time.Time{}, retry, true, retry.IsZero()
		if !p.lost && (lost || now.Sub(p.failing) >= pushFails) {
			p.lost, since, o.left = true, true, now.Add(-askAgain)
		}
		return true
	})
	return since
}
