//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const (
	beat = time.Minute
	// afterBackup is how long after the night's backup the clockwork looks what of the night is still to do.
	afterBackup = time.Hour
)

// Healthz answers whether the clockwork runs, and can save. It may miss two beats.
func (s *Server) Healthz() http.Handler {
	if s.store == nil {
		return health.CheckHandler(health.Check{Name: "store", Reason: notOpen})
	}
	lease := health.Lease{Interval: beat, Cycles: 3}.Duration()
	return health.CheckHandler(
		health.Check{Name: "store", Signal: s.clock, Reason: "the store does not take what is new"},
		health.Check{Name: "clock", Signal: s.clock.Fresh(lease), Reason: "names and messages do not end in time"},
	)
}

// errStopped is what Run ends with when nobody knows how a save ended. The store has
// to be opened again.
var errStopped = errors.New("nobody knows whether the last save is on the disk: the store has to be opened again")

// Run lets the time pass for the store until ctx ends: once a minute it notes that the
// server runs, ends names and messages whose time is over, does for work what the time brings, and tells the store whom no
// watcher can wake. Beside that the backups of the nights are made.
func (s *Server) Run(ctx context.Context) error {
	if s.store == nil {
		err := s.notice(ctx)
		<-ctx.Done()
		return err
	}
	if s.backups != nil {
		nights, stop := context.WithCancel(ctx)
		over := make(chan struct{})
		go func() {
			defer close(over)
			s.backups.Nights(nights, func() int { return rule.NightAt })
		}()
		defer func() { stop(); <-over }()
	}
	t := time.NewTicker(beat)
	defer t.Stop()
	for {
		s.pass(ctx)
		select {
		case <-t.C:
		case <-ctx.Done():
			return nil
		case <-s.store.Stopped():
			return errStopped
		}
	}
}

// pass is one round. Whether the server is well hangs on its first save alone: one thing that cannot end, of thousands, is said
// in the log, and in the time of the last round without a fault.
func (s *Server) pass(ctx context.Context) {
	err := s.store.Beat(ctx)
	saves := err == nil
	names, nameErr := s.store.EndNames(ctx)
	for _, n := range names {
		s.log.InfoContext(ctx, "names.name.ended", "name", n.Name)
	}
	workErr := s.store.Due(ctx)
	roots, rootErr := s.store.Sweep(ctx)
	if len(roots) > 0 {
		s.log.InfoContext(ctx, "items.sweep.done", "items", len(roots))
	}
	s.night(ctx)
	err = errors.Join(err, nameErr, workErr, rootErr, s.tell(ctx))
	s.faulty = err != nil
	err = errors.Join(err, s.notice(ctx))
	switch {
	case ctx.Err() != nil: // the server stops
		return
	case err != nil:
		s.log.ErrorContext(ctx, "clock.pass.failed", "error", err.Error())
	default:
		s.numbers.passed.Set(float64(s.now().Unix()))
	}
	s.clock.Set(saves)
}

// night does what the backup of the night has not done, as when its folder is gone, and reads all of the file. When it fails, as with
// too little room for a second copy of the file, nothing else does, and it comes again a night later.
func (s *Server) night(ctx context.Context) {
	began := s.now()
	if began.Before(s.notBefore) {
		return
	}
	_, err := s.store.Night(ctx, afterBackup)
	switch {
	case ctx.Err() != nil: // the server stops
		return
	case err != nil:
		s.notBefore = rule.Night(began)
		s.log.ErrorContext(ctx, "store.rewrite.failed", "error", err.Error())
	default:
		s.notBefore = time.Time{}
	}
	if began.Before(s.examine) {
		return
	}
	problems, err := s.store.Examine(ctx)
	if ctx.Err() != nil {
		return
	}
	s.examine = rule.Night(began).Add(afterBackup)
	switch s.damaged = len(problems) > 0; {
	case err != nil:
		s.log.ErrorContext(ctx, "store.check.failed", "error", err.Error())
	case s.damaged:
		s.log.ErrorContext(ctx, "store.check.damaged", "problems", problems)
	default:
		s.log.InfoContext(ctx, "store.check.done", "seconds", s.now().Sub(began).Seconds())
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
		switch err := s.store.NoReaction(ctx, on, wake); {
		case known(err):
			s.sessions.settled(on, wake)
			s.numbers.wakes.Inc(wakeSilent)
		default:
			errs = append(errs, err)
		}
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
