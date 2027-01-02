//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const (
	beat = time.Minute
	// again is after how long the work of a night that has failed is tried once more.
	again = 15 * time.Minute
)

// Healthz answers whether the store saves, what is due is done, and no condition stands that is [health.Condition.Unhealthy]. A round that
// fails again and again is no round, and of one that hangs the conditions say nothing.
func (s *Server) Healthz() http.Handler {
	if s.store == nil {
		return health.CheckHandler(health.Check{Name: condNotOpen, Reason: notOpen})
	}
	if s.people == nil {
		return health.CheckHandler(health.Check{Name: condPeople, Reason: peopleGone})
	}
	stands := slices.DeleteFunc(s.told.Checks(), func(c health.Check) bool { return c.Name == sqlitestore.CondFailing }) // ours is sooner
	return health.CheckHandler(append([]health.Check{
		{Name: sqlitestore.CondFailing, Signal: s.clock, Reason: "the store does not take what is new"},
		{Name: condClock, Signal: health.SignalFunc(func() bool { return !s.late() }), Reason: "names and messages do not end in time"},
	}, stands...)...)
}

// noSignIn are the conditions of the key file in which no code of an authenticator app is right. While it has only gone from its place,
// the server goes by the key that it has.
var noSignIn = []string{health.KeyFileMissing().Name, health.KeyFileForeign().Name, health.KeyFileOlder().Name, health.KeyFileUnusable().Name}

// KeepsBackups says that nobody can sign in now, so nobody could take back what removes a backup. The library keeps them all for a day
// after that too, also over a start. Names and messages go by the accounts alone and end on such a day as on every other, since the agents
// go on without the key, and the work of one that is gone has to become free.
func (s *Server) KeepsBackups() bool {
	c := s.key()
	return s.people == nil || s.unread.Load() || c != nil && slices.Contains(noSignIn, c.Code)
}

// late says that no round has ended without a fault for three beats, also while one hangs.
func (s *Server) late() bool { return s.now().Sub(*s.whole.Load()) > 3*s.beat }

// Readyz answers whether the server takes calls and does what they ask.
func (s *Server) Readyz() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if s.store == nil || s.people == nil || s.stopped.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
}

// errStopped is what Run ends with when nobody knows how a save ended. The store has
// to be opened again.
var errStopped = errors.New("nobody knows whether the last save is on the disk: the store has to be opened again")

// Run lets the time pass for the store until ctx ends: once a minute it notes that the
// server runs, ends names and messages whose time is over, does for work what the time brings, and tells the store whom no
// watcher can wake. While nobody has an account, or nobody can tell, it does nothing of all that: the first save after it gives the
// time back. Beside that the file of the store is kept small and the backups of the nights are made, these also when nobody can tell:
// the library writes down that all backups stay ([Server.KeepsBackups]) only while its nights run, and a restart would forget it.
func (s *Server) Run(ctx context.Context) error {
	t := time.NewTicker(s.beat)
	defer t.Stop()
	if s.store == nil || s.people == nil {
		return s.runClosed(ctx, t)
	}
	s.numbers.due(s.now().Add(2 * s.beat)) // the first round can hang too
	ctx, stop := context.WithCancel(ctx)
	var tools sync.WaitGroup
	defer tools.Wait()
	defer stop()
	tools.Go(func() { s.relay(ctx) })
	var nights nightWork
	defer nights.end()
	for {
		if s.pass(ctx) {
			nights.stop()
		} else {
			nights.begin(ctx, s)
		}
		if err := s.untilBeat(ctx, t); err != nil || ctx.Err() != nil {
			return err
		}
	}
}

// runClosed is Run while the store or the accounts do not open: what is wrong is said, and a store that is open has its backups.
func (s *Server) runClosed(ctx context.Context, t *time.Ticker) error {
	var nights nightWork
	defer nights.end()
	if s.store != nil {
		nights.begin(ctx, s)
	}
	for {
		_ = s.notice(ctx) // the log has the error
		if err := s.untilBeat(ctx, t); err != nil || ctx.Err() != nil {
			return err
		}
	}
}

func (s *Server) untilBeat(ctx context.Context, t *time.Ticker) error {
	var stopped <-chan struct{}
	if s.store != nil {
		stopped = s.store.Stopped()
	}
	select {
	case <-t.C:
	case <-ctx.Done():
	case <-stopped:
		return errStopped
	}
	return nil
}

// pass is one round, and says whether it is certain that nobody has an account. Without one, or when nobody can tell, a round is what is
// wrong, and nothing else.
func (s *Server) pass(ctx context.Context) (empty bool) {
	inhabited, err := s.people.Inhabited(ctx)
	if ctx.Err() != nil { // the server stops
		return false
	}
	s.unread.Store(err != nil)
	tells, took := err == nil, true
	if set := s.store.Files(); inhabited && set.Lost() { // whoever makes an account has chosen to begin with nothing
		if lost := set.StartFresh(ctx); lost != nil && ctx.Err() == nil {
			s.log.WarnContext(ctx, "store.start_fresh.failed", "error", lost.Error())
		}
	}
	if inhabited {
		took, err = s.ends(ctx)
	}
	if ctx.Err() != nil {
		return false
	}
	now := s.now()
	if err == nil {
		s.whole.Store(&now)
	} else {
		s.log.WarnContext(ctx, "clock.pass.failed", "error", err.Error())
	}
	s.numbers.due(now.Add(2 * s.beat))
	s.numbers.round(now, err == nil)
	_ = s.notice(ctx) // the log has the error
	if tells {
		s.saves(took) // behind it, or a start with something wrong would be healthy for a moment
	}
	return tells && !inhabited
}

// saves notes whether the store has taken what a round saved. That it has refused one alone is a blink, and changes nothing yet.
func (s *Server) saves(took bool) {
	if took || s.blinked {
		s.clock.Set(took)
	}
	s.blinked = !took
}

// ends does what is due. took says whether the store has saved that the server runs.
func (s *Server) ends(ctx context.Context) (took bool, err error) {
	err = s.store.Beat(ctx)
	if ctx.Err() != nil {
		return false, err // the server stops, and that says nothing about the store
	}
	_, nameErr := s.store.EndNames(ctx)
	workErr := s.store.Due(ctx)
	roots, rootErr := s.store.Sweep(ctx)
	if len(roots) > 0 {
		s.log.InfoContext(ctx, "items.sweep.done", "items", len(roots))
	}
	return err == nil, errors.Join(err, nameErr, workErr, rootErr, s.tell(ctx))
}

// nightWork is the work of the nights.
type nightWork struct {
	cancel context.CancelFunc
	made   chan struct{} // closed when no backup is being made any more
	over   chan struct{} // closed when nothing of it runs any more
}

// begin has it run, unless it does, or that of before has not ended yet.
func (n *nightWork) begin(ctx context.Context, s *Server) {
	if n.cancel != nil {
		return
	}
	if n.over != nil {
		select {
		case <-n.over:
		default:
			return
		}
	}
	ctx, n.cancel = context.WithCancel(ctx)
	made, over := make(chan struct{}), make(chan struct{})
	n.made, n.over = made, over
	go func() {
		defer close(made)
		s.nightly(ctx, s.calls.Night)
	}()
	go func() {
		defer close(over)
		s.nights(ctx)
		<-made
	}()
}

func (n *nightWork) stop() {
	if n.cancel != nil {
		n.cancel()
		n.cancel = nil
	}
}

// end waits for a backup under way alone: the rest can wait for one on a share that is silent.
func (n *nightWork) end() {
	n.stop()
	if n.made != nil {
		<-n.made
	}
}

// untilNight is how long it is from now to the night after a time. It is over at once when the clock was set back since.
func untilNight(began, now time.Time, zone *time.Location) time.Duration {
	if now.Before(began) {
		return 0
	}
	return rule.Night(began.In(zone)).Sub(now)
}

// rests waits, and is false when the server stops meanwhile.
func rests(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// nights does the work of each night, and at once that of a night that was missed. When it fails, as with too little room for a
// second copy of the file, nothing else does, and it comes again after a quarter of an hour.
func (s *Server) nights(ctx context.Context) {
	for s.tells(ctx) {
		began := s.now()
		_, err := s.store.Night(ctx)
		if ctx.Err() != nil { // the server stops
			return
		}
		s.words.Store(err != nil)
		if err != nil {
			s.log.WarnContext(ctx, "store.rewrite.failed", "error", err.Error())
			if !rests(ctx, again) {
				return
			}
			continue
		}
		if !s.restsTillNight(ctx, began) {
			return
		}
	}
}

// tells waits until somebody can tell who has an account, since the work of a night deletes old versions. It is false when the server
// stops meanwhile.
func (s *Server) tells(ctx context.Context) bool {
	for s.people == nil || s.unread.Load() {
		if !rests(ctx, again) {
			return false
		}
	}
	return ctx.Err() == nil
}

// restsTillNight waits for the night after a time, and is false when the server stops meanwhile.
func (s *Server) restsTillNight(ctx context.Context, began time.Time) bool {
	for {
		wait := untilNight(began, s.now(), s.set.Load().Zone)
		if wait <= 0 {
			return true
		}
		if !rests(ctx, min(wait, time.Hour)) { // the clock can be set, and the zone
			return false
		}
	}
}

// tell tells the store whose watcher is gone, which wakes brought no reaction, and who can
// be woken anew.
func (s *Server) tell(ctx context.Context) error {
	unwatched, silent, unarmed := s.sessions.due()
	var errs []error
	for on, over := range unwatched {
		err := s.store.Unreachable(ctx, on, over)
		if known(err) && s.sessions.settled(on, store.Wake{}) && !over {
			_, err = s.store.Reachable(ctx, on) // its watcher asked again in the same moment
		}
		if !known(err) {
			errs = append(errs, err)
		}
	}
	for on, wake := range silent {
		noted, err := s.store.NoReaction(ctx, on, wake)
		if noted {
			s.numbers.silent.Inc()
		}
		if known(err) {
			s.sessions.settled(on, wake)
			err = nil
		}
		errs = append(errs, err)
	}
	for on, since := range unarmed {
		err := s.store.Rearm(ctx, on, since)
		if known(err) {
			s.sessions.armed(on, since)
			err = nil
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// known reports whether the store has taken what it was told, or refused it since the
// session has its name no longer.
func known(err error) bool {
	_, refused := errors.AsType[*store.Error](err)
	return err == nil || refused
}
