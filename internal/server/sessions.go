//go:build linux

package server

import (
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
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
	woken   time.Time     // when the last wake went out, zero after a reaction
	started time.Time     // when the watcher did that started last
	used    time.Time
	wake    store.Wake
	agent   int64
	gives   int  // how often the last wake went out
	reading int  // calls that hold the inbox open
	missed  bool // the last wake was for a wait that could not take it any more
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
			o.left, o.exited, o.away, o.told = time.Time{}, false, false, false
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

// again reports whether the last wake has to go out once more: a wait could not take it,
// or the watcher has got another one last, and the agent has not reacted. One that names
// none may have been started by the wake, so it goes out no third time.
func (w *wait) again(got string) (again bool) {
	w.all.of(w.on, func(o *session) bool {
		again = o.missed || o.gives == 1 && !o.woken.IsZero() && got != wakeOf(o.wake)
		return false
	})
	return again
}

// give hands a wake to a wait and says the how-manieth time that was. It is 0 when no
// wake shall go out through it any more: something can have happened since it looked.
func (w *wait) give(wake store.Wake, exits bool) (gives int) {
	w.all.of(w.on, func(o *session) bool {
		if wake != o.wake {
			o.wake, o.gives = wake, 0
		}
		now := w.all.now()
		o.missed = o.newest != w || o.ended || !o.quiet(now).IsZero()
		if !o.missed {
			o.gives++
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
		return false
	})
}

// back notes that a session is there, and whose it is: whatever it asks for opens it
// again, and is a reaction to the wake it had.
func (s *sessions) back(on store.Session, agent int64) {
	s.of(on, func(o *session) bool {
		o.ended, o.agent, o.woken = false, agent, time.Time{}
		return false
	})
}

// gave notes that a page of the inbox is given out, or that none waits for its
// confirmation any more.
func (s *sessions) gave(on store.Session, page bool) {
	s.of(on, func(o *session) bool {
		o.given = time.Time{}
		if page {
			o.given = s.now()
		}
		return true
	})
}

// holds counts a call that holds the inbox open: it brings what is new itself.
func (s *sessions) holds(on store.Session) (done func()) {
	s.of(on, func(o *session) bool { o.reading++; return false })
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
			if o.away { // now any watcher is better than none
				o.started = time.Time{}
			}
		case o.wake == silent:
			o.woken = time.Time{}
		}
		return false
	})
	return watched
}
