//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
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

// Healthz answers whether the clockwork runs, and can save. It may miss two beats.
func (s *Server) Healthz() http.Handler {
	if s.store == nil {
		return health.CheckHandler(health.Check{Name: condNotOpen, Reason: notOpen})
	}
	if s.people == nil {
		return health.CheckHandler(health.Check{Name: condPeople, Reason: peopleGone})
	}
	lease := health.Lease{Interval: beat, Cycles: 3}.Duration()
	return health.CheckHandler(
		health.Check{Name: sqlitestore.CondFailing, Signal: s.clock, Reason: "the store does not take what is new"},
		health.Check{Name: condKey, Signal: health.SignalFunc(func() bool { return !s.keyGone }), Reason: keyGone},
		health.Check{Name: condClock, Signal: s.clock.Fresh(lease), Reason: "names and messages do not end in time"},
	)
}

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
// watcher can wake. Beside that the backups of the nights are made and the file of the store is kept small. While nobody has an
// account it does nothing of all that: the first save after it gives the time back.
func (s *Server) Run(ctx context.Context) error {
	if s.store == nil || s.people == nil {
		err := s.notice(ctx)
		<-ctx.Done()
		return err
	}
	t := time.NewTicker(beat)
	defer t.Stop()
	for !s.inhabited(ctx) {
		if err := s.untilBeat(ctx, t); err != nil || ctx.Err() != nil {
			return err
		}
	}
	nights, stop := context.WithCancel(ctx)
	defer stop()
	go s.nights(nights) // nothing waits for it: it can wait for a backup on a share that is silent
	if s.calls != nil {
		over := make(chan struct{})
		go func() {
			defer close(over)
			s.nightly(nights, s.calls.Night)
		}()
		defer func() { stop(); <-over }()
	}
	for {
		s.pass(ctx)
		if err := s.untilBeat(ctx, t); err != nil || ctx.Err() != nil {
			return err
		}
	}
}

func (s *Server) untilBeat(ctx context.Context, t *time.Ticker) error {
	select {
	case <-t.C:
	case <-ctx.Done():
	case <-s.store.Stopped():
		return errStopped
	}
	return nil
}

// inhabited says that somebody has an account. Without one a round of the clock is what is wrong, and nothing else.
func (s *Server) inhabited(ctx context.Context) bool {
	is, err := s.people.Inhabited(ctx)
	if is || ctx.Err() != nil {
		return is
	}
	if err = errors.Join(err, s.notice(ctx)); err != nil {
		s.log.ErrorContext(ctx, "clock.pass.failed", "error", err.Error())
	}
	s.numbers.round(s.now(), err == nil)
	s.clock.Set(err == nil)
	return false
}

// pass is one round. Whether the server is well hangs on its first save alone: one thing that cannot end, of thousands, is said
// in the log, and in the time of the last round without a fault.
func (s *Server) pass(ctx context.Context) {
	err := s.store.Beat(ctx)
	saves := err == nil
	_, nameErr := s.store.EndNames(ctx)
	workErr := s.store.Due(ctx)
	roots, rootErr := s.store.Sweep(ctx)
	if len(roots) > 0 {
		s.log.InfoContext(ctx, "items.sweep.done", "items", len(roots))
	}
	err = errors.Join(err, nameErr, workErr, rootErr, s.tell(ctx))
	s.faulty.Store(err != nil)
	err = errors.Join(err, s.notice(ctx))
	switch {
	case ctx.Err() != nil: // the server stops
		return
	case err != nil:
		s.log.ErrorContext(ctx, "clock.pass.failed", "error", err.Error())
	}
	s.numbers.round(s.now(), err == nil)
	s.clock.Set(saves)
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
	for ctx.Err() == nil {
		began := s.now()
		_, err := s.store.Night(ctx)
		if ctx.Err() != nil { // the server stops
			return
		}
		s.words.Store(err != nil)
		if err != nil {
			s.log.ErrorContext(ctx, "store.rewrite.failed", "error", err.Error())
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
