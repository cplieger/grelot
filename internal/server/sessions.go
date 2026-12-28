//go:build linux

package server

import (
	"sync"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

const (
	// askAgain is how long a watcher may take between two waits before nothing is there
	// to wake its agent any more.
	askAgain = 90 * time.Second
	// startAgain is how long it may take before its agent hears that it is gone.
	startAgain = 15 * time.Second
	// confirmed is how long a page of the inbox waits for its confirmation before what
	// is on it can wake again.
	confirmed = 30 * time.Second
	// turnLasts is how long a turn keeps a wake back: the hook at its end says what is
	// new. Behind that nobody knows whether it still runs.
	turnLasts = 5 * time.Minute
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
	now func() time.Time
	all map[store.Session]*session
	mu  sync.Mutex
}

type session struct {
	changed chan struct{} // closed when a wait has to look again
	newest  *wait         // the one that serves the session, nil while none is open
	left    time.Time     // when that ended, zero while it runs and before the first
	given   time.Time     // when a page was given out that nobody has confirmed
	turn    time.Time     // when the turn that runs began
	woken   time.Time     // when the last wake went out, zero once it is settled
	used    time.Time
	wake    store.Wake
	agent   int64
	reading int  // calls that hold the inbox open
	exited  bool // its watcher ended with the last wake
	away    bool // the store knows that its watcher is gone
	told    bool // the agent does
	ended   bool // the session is over
	turns   bool // its tool says when turns begin and end
}

// wait is one call of a watcher that is held open.
type wait struct {
	all *sessions
	on  store.Session
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, all: map[store.Session]*session{}}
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

// open begins a wait, which serves the session from now on in place of the one before.
func (s *sessions) open(on store.Session) *wait {
	w := &wait{all: s, on: on}
	s.of(on, func(o *session) bool { o.newest = w; return true })
	return w
}

// serves notes whose agent the session is, for the news of it. Its watcher runs.
func (w *wait) serves(agent int64) {
	w.all.of(w.on, func(o *session) bool {
		o.agent = agent
		if o.newest == w {
			o.left, o.exited, o.away, o.told = time.Time{}, false, false, false
		}
		return false
	})
}

// outlook is what a call that is held open does next: end, ask for what is new, or look
// again at a time or when changed is closed.
type outlook struct {
	changed  <-chan struct{}
	at       time.Time // zero when a wake can go out now
	replaced bool
	ended    bool
}

// outlook is the one of a wait, or with none of a call that holds the inbox open.
func (s *sessions) outlook(on store.Session, w *wait) (l outlook) {
	s.of(on, func(o *session) bool {
		l = outlook{changed: o.changed, replaced: w != nil && o.newest != w, ended: o.ended, at: o.quiet(s.now())}
		return false
	})
	return l
}

// quiet is until when no wake goes out, zero when one can.
func (o *session) quiet(now time.Time) time.Time {
	switch turn, given := o.turn.Add(turnLasts), o.given.Add(confirmed); {
	case o.reading > 0:
		return now.Add(time.Hour) // the end of it is a change
	case !o.turn.IsZero() && now.Before(turn):
		return turn
	case !o.given.IsZero() && now.Before(given):
		return given
	}
	return time.Time{}
}

// give hands a wake to a wait. It is false when another wait serves the session by now:
// the wake is lost then.
func (w *wait) give(wake store.Wake, exits bool) (given bool) {
	w.all.of(w.on, func(o *session) bool {
		if given = o.newest == w && !o.ended; given {
			o.wake, o.woken, o.exited = wake, w.all.now(), exits
		}
		return false
	})
	return given
}

// lost takes a wake back that did not arrive.
func (w *wait) lost() {
	w.all.of(w.on, func(o *session) bool {
		o.woken, o.exited = time.Time{}, false
		return true
	})
}

// close ends a wait. One that never served leaves no trace.
func (w *wait) close(served bool) {
	w.all.of(w.on, func(o *session) bool {
		if o.newest != w {
			return false
		}
		o.newest = nil
		if served {
			o.left, o.away = w.all.now(), false
		}
		return false
	})
}

// back notes that a session is there: whatever it asks for opens it again.
func (s *sessions) back(on store.Session) {
	s.of(on, func(o *session) bool { o.ended = false; return false })
}

// gave notes that a page of the inbox was given out, or that none waits for its
// confirmation any more. Either settles the last wake.
func (s *sessions) gave(on store.Session, page bool) {
	s.of(on, func(o *session) bool {
		o.woken, o.given = time.Time{}, time.Time{}
		if page {
			o.given = s.now()
		}
		return true
	})
}

// holds counts a call that holds the inbox open: it brings what is new itself.
func (s *sessions) holds(on store.Session, agent int64) (done func()) {
	s.of(on, func(o *session) bool { o.agent = agent; o.reading++; return false })
	return func() { s.of(on, func(o *session) bool { o.reading--; return true }) }
}

// end notes that a session is over. Its waits end with it.
func (s *sessions) end(on store.Session) {
	s.of(on, func(o *session) bool {
		*o = session{changed: o.changed, used: o.used, agent: o.agent, reading: o.reading, ended: true}
		return true
	})
}

// turn notes that a turn has begun, or that none runs any more.
func (s *sessions) turn(on store.Session, runs bool) {
	s.of(on, func(o *session) bool {
		o.turns, o.turn = true, time.Time{}
		if runs {
			o.turn = s.now()
		}
		return !runs
	})
}

// gone is since when the watcher of a session is gone, for its own agent, and zero
// while it runs or may be about to ask again. Nobody knows of one that never ran.
func (s *sessions) gone(on store.Session) (since time.Time) {
	s.of(on, func(o *session) bool { since = o.gone(s.now()); return false })
	return since
}

func (o *session) gone(now time.Time) time.Time {
	if o.newest == nil && !o.left.IsZero() && (o.exited || now.Sub(o.left) >= startAgain) {
		return o.left
	}
	return time.Time{}
}

// tellGone reports once each time that the watcher of a session is gone.
func (s *sessions) tellGone(on store.Session) (tell bool) {
	s.of(on, func(o *session) bool {
		tell = !o.told && !o.gone(s.now()).IsZero()
		o.told = o.told || tell
		return false
	})
	return tell
}

// due are the sessions whose watcher has not asked again, and the wakes that brought no
// reaction, until [sessions.settled] says that the store knows of them.
func (s *sessions) due() (unwatched []store.Session, silent map[store.Session]store.Wake) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	silent = map[store.Session]store.Wake{}
	for on, o := range s.all {
		if o.newest == nil && !o.left.IsZero() && !o.away && now.Sub(o.left) >= askAgain {
			unwatched = append(unwatched, on)
		}
		limit := reactsUnseen
		if o.turns {
			limit = reacts
		}
		if !o.woken.IsZero() && now.Sub(o.woken) >= limit {
			silent[on] = o.wake
		}
		if o.newest == nil && o.reading == 0 && now.Sub(o.used) >= forgotten {
			delete(s.all, on)
		}
	}
	return unwatched, silent
}

// settled notes that the store knows of a wake that brought no reaction, and none that
// the watcher is gone. It reports whether a watcher runs again since.
func (s *sessions) settled(on store.Session, silent store.Wake) (watched bool) {
	s.of(on, func(o *session) bool {
		switch {
		case silent == (store.Wake{}):
			watched, o.away = o.newest != nil, o.newest == nil
		case o.wake == silent:
			o.woken = time.Time{}
		}
		return false
	})
	return watched
}
