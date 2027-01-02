//go:build linux

package server

import (
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const (
	// askAgain is how long after its last wait, or after a start of the server, nothing is
	// there to wake an agent any more. The clockwork looks once a minute.
	askAgain = rule.ComesBack
	// confirmed is how long a page of the inbox waits for its confirmation before what
	// is on it can wake again.
	confirmed = 30 * time.Second
	// turnHolds is how long a turn keeps a wake back: the hook at its end says what is
	// new. A tool can show one in the middle of a longer turn.
	turnHolds = 5 * time.Minute
	// reacts is how long an agent may take to react to a wake, and reactsUnseen how
	// long when its tool says nothing about turns.
	reacts       = 5 * time.Minute
	reactsUnseen = time.Hour
	// forgotten is when a session without a wait is of no interest any more.
	forgotten = 24 * time.Hour
)

// sessions is what the server knows of each session: whether a watcher runs, whether a
// turn does, and the last wake. It lives in memory only. After a start nobody is
// watched until its watcher asks again.
type sessions struct {
	now   func() time.Time
	all   map[store.Session]*session
	began time.Time
	mu    sync.Mutex
}

type session struct {
	changed chan struct{} // closed when a wait has to look again
	newest  *wait         // the one that serves the session, nil while none is open
	push    *pushed       // the way by its tool, nil without one
	left    time.Time     // when the last thing ended that could wake its agent, zero before the first
	given   time.Time     // when a page was given out that nobody has confirmed
	turn    time.Time     // when the turn that runs began
	woken   time.Time     // when the last wake went out, zero after a reaction
	started time.Time     // when the watcher did that started last
	used    time.Time
	unarmed time.Time // when it asked for its inbox, and the store could only read
	wake    store.Wake
	took    string // the last wake that its watcher said it has, as far as the store knows
	agent   int64
	held    int64 // the newest of the news that a turn was held for
	gives   int   // how often the last wake went out
	reading int   // calls that hold the inbox open
	missed  bool  // the last wake was for a wait that could not take it any more
	exited  bool  // its watcher ended with the last wake
	taken   bool  // its tool has the last wake, so no watcher needs it
	away    bool  // the store knows that nothing can wake its agent
	asked   bool  // the store was asked for a wake from before the start
	told    bool  // its agent has heard that no watcher runs
	ended   bool  // the session is over
	turns   bool  // its tool says when turns begin and end
	ends    bool  // it has said when one ended
}

// wait is one call of a watcher that is held open.
type wait struct {
	all *sessions
	on  store.Session
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, all: map[store.Session]*session{}, began: now()}
}

// of runs do on a session, and has its waits look again when it says so.
func (s *sessions) of(on store.Session, do func(*session) (look bool)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	one := s.all[on]
	if one == nil {
		one = &session{changed: make(chan struct{})}
		s.all[on] = one
	}
	one.used = s.now()
	if do(one) {
		one.look()
	}
}

func (o *session) look() {
	close(o.changed)
	o.changed = make(chan struct{})
}

// news has the waits for an agent look again.
func (s *sessions) news(agent int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.all {
		if o.agent == agent {
			o.look()
		}
	}
}

// lookAll has every wait look again.
func (s *sessions) lookAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.all {
		o.look()
	}
}

// open begins a wait of a watcher that started at a time. It serves its session from now
// on in place of the one before. It is refused once the session has ended, and while a
// watcher is there that started later.
func (s *sessions) open(on store.Session, started time.Time) (w *wait, refused errcode.Code) {
	s.of(on, func(o *session) bool {
		switch {
		case o.ended:
			refused = codeEnded
		case started.Before(o.started):
			refused = codeReplaced
		default:
			w = &wait{all: s, on: on}
			o.newest, o.started = w, started
			o.exited, o.away, o.told = false, false, false
		}
		return w != nil
	})
	return w, refused
}

// wakes says whom a wait is for.
func (w *wait) wakes(agent int64) {
	w.all.of(w.on, func(o *session) bool { o.agent = agent; return false })
}

// outlook is what a call that is held open does next: end, ask for what is new, or look
// again at a time or when changed is closed.
type outlook struct {
	changed  <-chan struct{}
	at       time.Time // zero when a wake can go out now
	replaced bool
	ended    bool
	pushed   bool // the tool takes the wakes itself again
}

// outlook is the one of a wait, or with none of a call that holds the inbox open.
func (s *sessions) outlook(on store.Session, w *wait) (l outlook) {
	s.of(on, func(o *session) bool {
		now := s.now()
		l = outlook{changed: o.changed, replaced: w != nil && o.newest != w, ended: o.ended, at: o.quiet(now)}
		if w != nil && o.first() {
			l.at = now.Add(time.Hour)
			if o.push.healthy != (time.Time{}) {
				l.at = o.push.healthy.Add(pushSettles)
				l.pushed = !now.Before(l.at)
			}
		}
		return false
	})
	return l
}

// quiet is until when no wake goes out, zero when one can.
func (o *session) quiet(now time.Time) time.Time {
	switch turn, given := o.turn.Add(turnHolds), o.given.Add(confirmed); {
	case o.reading > 0:
		return now.Add(time.Hour) // the end of it is a change
	case !o.turn.IsZero() && now.Before(turn):
		return turn
	case !o.given.IsZero() && now.Before(given):
		return given
	}
	return time.Time{}
}

// again reports whether the last wake has to go out once more: a wait could not take it,
// or the watcher has got another one last, and the agent has not reacted. One that names
// none may have been started by the wake, so it goes out no third time.
func (w *wait) again(got string) (again bool) {
	w.all.of(w.on, func(o *session) bool {
		again = o.missed || !o.taken && o.gives == 1 && !o.woken.IsZero() && got != wakeOf(o.wake)
		return false
	})
	return again
}

// takes reports whether a watcher names a wake that the store does not know yet to be taken.
func (w *wait) takes(got string) (news bool) {
	w.all.of(w.on, func(o *session) bool { news, o.took = got != "" && o.took != got, got; return false })
	return news
}

// isNew reports, once, that the server knows nothing yet of a wake of the session, as after its start.
func (w *wait) isNew() (is bool) {
	w.all.of(w.on, func(o *session) bool { is, o.asked = !o.asked && o.wake.Number == 0, true; return false })
	return is
}

// had is the wake that a server before this one gave, and that nobody has reacted to: the look for a reaction goes on.
func (w *wait) had(wake store.Wake, since time.Time) {
	w.all.of(w.on, func(o *session) bool {
		if o.wake.Number == 0 {
			o.wake, o.woken = wake, since
		}
		return false
	})
}

// give hands a wake to a wait and says how often it has gone out now. It is 0 when no wake
// shall go out through this one any more: something can have happened since it looked.
func (w *wait) give(wake store.Wake, exits bool) (gives int) {
	w.all.of(w.on, func(o *session) bool {
		if wake != o.wake {
			o.wake, o.gives = wake, 0
		}
		now := w.all.now()
		o.missed = o.newest != w || o.ended || o.first() || !o.quiet(now).IsZero()
		if !o.missed {
			if o.push != nil {
				o.push.stuck = false // the next one goes by the tool first
			}
			o.gives++
			o.taken = false
			o.woken, o.exited, gives = now, exits, o.gives
		}
		return o.missed
	})
	return gives
}

func (w *wait) close() {
	w.all.of(w.on, func(o *session) bool {
		if o.newest == w {
			o.newest, o.left = nil, w.all.now()
		}
		return o.push != nil
	})
}

// back notes that a session is there, and whose it is: whatever it asks for opens it
// again, and is a reaction to the wake it had.
func (s *sessions) back(on store.Session, agent int64) {
	s.of(on, func(o *session) bool {
		was := o.ended
		o.ended, o.agent, o.woken = false, agent, time.Time{}
		return was
	})
}

// gave notes that a page of the inbox is given out, or that none waits for its
// confirmation any more. first says that none did before.
func (s *sessions) gave(on store.Session, page bool) (first bool) {
	s.of(on, func(o *session) bool {
		first, o.given = o.given.IsZero(), time.Time{}
		if page {
			o.given = s.now()
		}
		return true
	})
	return first
}

// holds counts a call that holds the inbox open: it wakes its agent as a watcher does, and
// brings what is new itself.
func (s *sessions) holds(on store.Session) (done func()) {
	s.of(on, func(o *session) bool { o.reading++; o.away = false; return false })
	return func() { s.of(on, func(o *session) bool { o.reading--; o.left = s.now(); return true }) }
}

// begin notes that a session has begun: no turn runs in it yet.
func (s *sessions) begin(on store.Session) {
	s.of(on, func(o *session) bool { o.turn = time.Time{}; return true })
}

// rearm notes since when the store owes an agent that it can be woken anew. The
// clockwork tells it again, until [sessions.armed].
func (s *sessions) rearm(on store.Session, since time.Time) {
	s.of(on, func(o *session) bool { o.unarmed = since; return false })
}

func (s *sessions) armed(on store.Session, since time.Time) {
	s.of(on, func(o *session) bool {
		if o.unarmed.Equal(since) {
			o.unarmed = time.Time{}
		}
		return true
	})
}

// posts are when each agent has posted within the last minute.
type posts struct {
	at map[int64][]time.Time
	mu sync.Mutex
}

// postsMost is how often an agent and its helpers can post within a minute: more is a loop.
const postsMost = 30

// take counts a post of an agent, or says how long none goes. What was not saved is given back.
func (p *posts) take(agent int64, now time.Time) (wait time.Duration, back func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mine := slices.DeleteFunc(p.at[agent], func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if p.at == nil {
		p.at = map[int64][]time.Time{}
	}
	p.at[agent] = mine
	if len(mine) >= postsMost && agent != rule.User {
		return mine[0].Add(time.Minute).Sub(now), nil
	}
	p.at[agent] = append(mine, now)
	return 0, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if i := slices.Index(p.at[agent], now); i >= 0 {
			p.at[agent] = slices.Delete(p.at[agent], i, i+1)
		}
	}
}

// awake reports whether something is there that can wake the agent.
func (o *session) awake() bool { return o.newest != nil || o.reading > 0 || o.carried() }

// online is for how many agents a watcher waits, or did a moment ago.
func (s *sessions) online() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	agents := map[int64]bool{}
	for _, o := range s.all {
		if !o.ended && o.agent != 0 && (o.awake() || !o.left.IsZero() && s.now().Sub(o.left) < askAgain) {
			agents[o.agent] = true
		}
	}
	return len(agents)
}

// end notes that a session is over. Its waits end with it.
func (s *sessions) end(on store.Session) {
	s.of(on, func(o *session) bool {
		*o = session{push: o.push, changed: o.changed, used: o.used, left: s.now(), started: o.started, agent: o.agent, reading: o.reading, unarmed: s.now(), ends: o.ends, ended: true}
		return true
	})
}

// turn notes that a turn has begun, or that none runs any more. One whose end nobody would report holds no wake back.
func (s *sessions) turn(on store.Session, runs bool) {
	s.of(on, func(o *session) bool {
		o.turns, o.ends, o.turn = true, o.ends || !runs, time.Time{}
		if runs && o.ends {
			o.turn = s.now()
		}
		return !runs
	})
}

// holdsFor notes that a turn has come to its end, and says whether it goes on for the news that wake its agent, up to the
// newest. Each of them does that once.
func (s *sessions) holdsFor(on store.Session, newest int64) (holds bool) {
	s.of(on, func(o *session) bool {
		holds, o.held, o.ends = newest > o.held, max(newest, o.held), true
		return false
	})
	return holds
}

// tellGone reports once each time that nothing waits to wake the agent of a session, so that
// the agent starts a watcher. One that may be about to ask again is not gone.
func (s *sessions) tellGone(on store.Session) (tell bool) {
	s.of(on, func(o *session) bool {
		left := o.left
		if left.IsZero() {
			left = s.began
		}
		tell = !o.told && !o.awake() && (o.exited || s.now().Sub(left) >= askAgain)
		o.told = o.told || tell
		return false
	})
	return tell
}

// due are the sessions that nothing can wake any more, with whether they have ended, the
// wakes that brought no reaction, and those that can be woken anew, until
// [sessions.settled] and [sessions.armed] say that the store knows of them.
func (s *sessions) due() (unwatched map[store.Session]bool, silent map[store.Session]store.Wake, unarmed map[store.Session]time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	unwatched, silent, unarmed = map[store.Session]bool{}, map[store.Session]store.Wake{}, map[store.Session]time.Time{}
	for on, o := range s.all {
		if !o.unarmed.IsZero() {
			unarmed[on] = o.unarmed
		}
		if !o.awake() && !o.left.IsZero() && !o.away && now.Sub(o.left) >= askAgain {
			unwatched[on] = o.ended
		}
		limit := reactsUnseen
		if o.turns {
			limit = reacts
		}
		busy := !o.turn.IsZero() && now.Sub(o.turn) < rule.LongTurn
		if !o.woken.IsZero() && now.Sub(o.woken) >= limit && !busy {
			silent[on] = o.wake
		}
		if !o.awake() && o.push == nil && now.Sub(o.used) >= forgotten {
			delete(s.all, on)
		}
	}
	return unwatched, silent, unarmed
}

// settled notes that the store knows of a wake that brought no reaction, and none that
// nothing can wake the agent. It reports whether something can again since.
func (s *sessions) settled(on store.Session, silent store.Wake) (awake bool) {
	s.of(on, func(o *session) bool {
		switch {
		case silent == (store.Wake{}):
			awake, o.away = o.awake(), !o.awake()
			if o.ended { // the store has put the last wake out of force as well
				o.unarmed = time.Time{}
			}
			if o.away { // now any watcher is better than none
				o.started = time.Time{}
			}
		case o.wake == silent:
			o.woken = time.Time{}
		}
		return false
	})
	return awake
}
