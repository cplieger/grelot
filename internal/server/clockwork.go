//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/sqlitestore/backup"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
)

const beat = time.Minute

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
// watcher can wake. Beside that the backups of the nights are made and the file of the store is kept small.
func (s *Server) Run(ctx context.Context) error {
	if s.store == nil {
		err := s.notice(ctx)
		<-ctx.Done()
		return err
	}
	nights, stop := context.WithCancel(ctx)
	defer stop()
	go s.nights(nights) // nothing waits for it: it can wait for a backup on a share that is silent
	if s.backups != nil {
		over := make(chan struct{})
		go func() {
			defer close(over)
			s.backupNights(nights)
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

// backupNights makes the backup of each night at the hour of the settings, in their time zone.
func (s *Server) backupNights(ctx context.Context) {
	for ctx.Err() == nil {
		set := s.set.Load()
		wait := time.Until(s.backups.Next(ctx, time.Now().In(set.Zone), int(set.Backups.Hour)))
		if wait <= 0 && ctx.Err() == nil {
			_, _ = s.backups.Run(ctx, backup.Nightly, "") // the library has logged it
			wait = beat
		}
		if !rests(ctx, min(wait, time.Hour)) {
			return
		}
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
// second copy of the file, nothing else does, and it comes again a night later.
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
		}
		for {
			wait := untilNight(began, s.now(), s.set.Load().Zone)
			if wait <= 0 {
				break
			}
			if !rests(ctx, min(wait, time.Hour)) { // the clock can be set, and the zone
				return
			}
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
