//go:build linux

package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const pathWait = "/events/wait"

func waitRows() []row {
	return []row{
		answers(row{
			session: true,
			agents:  true, Name: "events.wait", Method: http.MethodPost, Path: pathWait, Held: true, Summary: "Wait until the agent has to be woken",
			Description: explained("The call of a watcher. It stays open until something is new that wakes, or for wait_ms, and then has to be made again. There is one wake until the agent has asked for its inbox. The watcher that started last ends the others. Each of the codes replaced, pushed, ended, not_registered and taken ends a watcher for good.",
				"`started_at`: when the watcher started, the same in each of its calls.",
				"`wait_ms`: how long to hold the call open, at most 55 seconds. Make the next one within 90 seconds, or nothing counts as there to wake the agent.",
				"`got`: the last `wake` this watcher got. When a later one did not arrive, it is given once more under its number.",
				"`exits`: true for a watcher that ends with the wake it gets, so that the agent has to start it again.",
				"`wake`: wake the agent now, and send this word with `turn_started`. It is left out when nothing is due.",
			),
			Codes: []errcode.Code{codeReplaced, codePushed, codeEnded, codeStops},
		}, (*Server).wait),
		answers(row{
			agents: true, Name: "events.hold", Method: http.MethodPost, Path: "/events/hold", Summary: "Ask whether a turn can end",
			Description: explained("The call of the hook at the end of a turn. The turn goes on, once for each thing that is new and wakes, unless last says that it ends in any case. Then a wake can go out.",
				"`last`: true when the turn ends in any case, so that the answer cannot hold it.",
				"`hold`: true when something is unread that wakes and that no turn was held for yet: the agent reads its inbox before it stops.",
				"`watcher_gone`: true, once each time, when nothing waits to wake the agent once the turn has ended: its watcher has stopped, or it never started one.",
			),
		}, (*Server).hold),
		answers(row{
			session: true,
			agents:  true, Name: "lifecycle.report", Method: http.MethodPost, Path: "/lifecycle/report", Summary: "Say what has happened to a session",
			Description: explained("The call of the hooks when a session or a turn begins or ends. While a turn runs, for five minutes at most, no wake goes out: the hook at its end says what is new. That holds once the session has reported the end of a turn. For an hour at most its agent is not idle. The end of a session ends its waits, and anything else the session asks for opens it again.",
				"`event`: `session_started`, when no turn runs in it yet, `session_ended`, `turn_started` or `turn_ended`.",
				"`wake`: with `turn_started`, the word of the wake that began the turn.",
				"`settled`: true when that wake has nothing left to do, since all that wakes is read or another wake came after it. The turn can end at once.",
			),
			Codes: []errcode.Code{store.Restored, httpwire.CodeInvalidBody},
		}, (*Server).report),
	}
}

// wait gives a wake to the newest watcher of a session.
func (s *Server) wait(ctx context.Context, me *caller, c call[none, none, wire.Wait]) (out wire.Waited, err error) {
	me.unasked = true
	w, refused := s.sessions.open(me.on, c.Body.StartedAt)
	if refused != "" {
		return out, &httpwire.Error{Code: refused}
	}
	defer w.close()
	if me.as.ID, err = s.store.Reachable(ctx, me.on); err != nil {
		return out, err
	}
	w.wakes(me.as.ID)
	if got, ok := wokenBy(string(c.Body.Got)); ok && w.takes(string(c.Body.Got)) {
		s.noted(ctx, s.store.Took(ctx, me.on, got))
	}
	s.resumes(ctx, w)
	for deadline := s.now().Add(time.Duration(c.Body.WaitMS) * time.Millisecond); ; {
		l := s.sessions.outlook(me.on, w)
		switch {
		case l.ended: // its end was reported, and what this wait has said since is not true
			return out, s.over(ctx, me.on)
		case l.replaced:
			return out, &httpwire.Error{Code: codeReplaced}
		case l.pushed:
			return out, &httpwire.Error{Code: codePushed}
		case l.at.IsZero():
			out.Wake, err = s.wake(ctx, w, &c.Body)
			l.at = deadline
		}
		if err != nil || out.Wake != "" || !s.sleep(ctx, l.changed, l.at, deadline) {
			return out, cmp.Or(err, stops(ctx))
		}
	}
}

// resumes looks for a reaction to the wake that a server before this one gave.
func (s *Server) resumes(ctx context.Context, w *wait) {
	if !w.isNew() {
		return
	}
	wake, since, unknown := s.store.Unanswered(ctx, w.on)
	s.noted(ctx, unknown)
	if wake.Number != 0 {
		w.had(wake, since)
	}
}

// wake gives a wait the wake that is due, as one word, and an empty one without any.
func (s *Server) wake(ctx context.Context, w *wait, b *wire.Wait) (string, error) {
	if err := stops(ctx); err != nil {
		return "", err
	}
	wake, err := s.store.Wake(ctx, w.on, w.again(string(b.Got)))
	if err != nil || wake.Number == 0 {
		return "", err
	}
	gives := w.give(wake, b.Exits)
	if gives == 0 {
		return "", nil
	}
	s.nudged(ctx, w.on, viaWatcher, gives > 1)
	return wakeOf(wake), nil
}

// over is the answer to a wait whose session has ended.
func (s *Server) over(ctx context.Context, on store.Session) error {
	if err := s.store.Unreachable(ctx, on, true); !known(err) {
		return err
	}
	return &httpwire.Error{Code: codeEnded}
}

// stops is the refusal of a call that was held open when the server began to stop.
func stops(ctx context.Context) error {
	if errors.Is(context.Cause(ctx), http.ErrServerClosed) {
		return &httpwire.Error{Code: codeStops}
	}
	return nil
}

// sleep waits for a change or for the nearer of two times. It is false when there is
// nothing left to wait for: the deadline has passed, or the call is over.
func (s *Server) sleep(ctx context.Context, changed <-chan struct{}, at, deadline time.Time) bool {
	if deadline.Before(at) {
		at = deadline
	}
	t := time.NewTimer(at.Sub(s.now()))
	defer t.Stop()
	select {
	case <-changed:
		return true
	case <-t.C:
		return s.now().Before(deadline)
	case <-ctx.Done():
		return false
	}
}

// untilWaking returns when something is new for an agent that wakes it, or when there
// is nothing left to wait for. slept says that it was not there from the beginning.
func (s *Server) untilWaking(ctx context.Context, me *caller, long time.Duration) (slept bool, err error) {
	for deadline := s.now().Add(long); ; slept = true {
		l := s.sessions.outlook(me.on, nil)
		if l.ended {
			return slept, &httpwire.Error{Code: codeEnded}
		}
		if slept {
			if err := s.still(ctx, me); err != nil {
				return slept, err
			}
		}
		n, err := s.store.Unread(ctx, me.as.ID)
		if err != nil || n.Waking > 0 {
			return slept, err
		}
		if !s.sleep(ctx, l.changed, deadline, deadline) {
			return slept, stops(ctx)
		}
	}
}

// still is an error once the session of a call that was held open is no longer the agent that it was: its name was given to another
// machine, or another session has taken it.
func (s *Server) still(ctx context.Context, me *caller) error {
	p, _ := accesswire.Principal(ctx)
	now, err := s.store.Behind(ctx, nil, keyNumber(p), me.on) // a read, which a full store takes too
	if err == nil && (now.ID != me.as.ID || !now.Ended.IsZero()) {
		err = &store.Error{Code: store.NotRegistered}
	}
	return err
}

func (s *Server) hold(ctx context.Context, me *caller, c call[none, none, wire.EndOfTurn]) (wire.Held, error) {
	me.unasked = true
	newest, err := s.store.Newest(ctx, me.as.ID)
	goesOn := err == nil && !c.Body.Last && s.sessions.holdsFor(me.on, newest)
	s.noted(ctx, s.turn(ctx, me.on, goesOn))
	if err != nil || c.Body.Last {
		return wire.Held{}, err
	}
	if goesOn {
		s.nudged(ctx, me.on, viaHook, false)
	}
	return wire.Held{Hold: goesOn, WatcherGone: s.sessions.tellGone(me.on)}, nil
}

func (s *Server) report(ctx context.Context, me *caller, c call[none, none, wire.Report]) (out wire.Reported, err error) {
	event := c.Body.Event
	if event == wire.SessionEnded {
		s.sessions.end(me.on)
		if err = s.store.Unreachable(ctx, me.on, true); err == nil {
			s.sessions.settled(me.on, store.Wake{}) // else the clockwork says it again
		}
		return out, err
	}
	if me.as, err = s.heard(ctx, me.on); err != nil {
		return out, err
	}
	switch event {
	case wire.SessionStarted:
		s.sessions.begin(me.on)
		s.sessions.anew(me.on)
		if err = s.store.Begin(ctx, me.on); !known(err) {
			s.sessions.rearm(me.on, s.now())
		}
	case wire.TurnStarted:
		if c.Body.Wake != "" {
			wake, ok := wokenBy(string(c.Body.Wake))
			if !ok {
				return out, &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: "wake", Code: errcode.FieldMalformed}}}
			}
			out.Settled, err = s.store.Settled(ctx, me.on, wake)
			me.unasked = out.Settled // the turn ends, and nobody would read what is asked
		}
		if err == nil {
			err = s.turn(ctx, me.on, !out.Settled)
		}
	case wire.TurnEnded:
		me.unasked = true
		err = s.turn(ctx, me.on, false)
	}
	s.noted(ctx, err)
	return out, err
}

// turn notes that a turn runs, or none any more.
func (s *Server) turn(ctx context.Context, on store.Session, runs bool) error {
	s.sessions.turn(on, runs)
	return s.store.Turn(ctx, on, runs)
}

// noted logs that the store did not take what a session says of itself. The agent counts
// as idle too early or too late then.
func (s *Server) noted(ctx context.Context, err error) {
	if !known(err) && ctx.Err() == nil {
		s.log.WarnContext(ctx, "session.save.failed", "error_type", errorType(err))
	}
}

// heard finds the agent of a session that asks for something. That opens the session
// again when its end was reported.
func (s *Server) heard(ctx context.Context, on store.Session) (store.Agent, error) {
	a, err := s.store.Caller(ctx, on)
	if err == nil {
		s.sessions.back(on, a.ID)
	}
	return a, err
}

// wakeOf writes a wake as one word, and wokenBy reads it.
func wakeOf(w store.Wake) string { return fmt.Sprintf("%s-%d", w.Mark, w.Number) }

func wokenBy(word string) (store.Wake, bool) {
	mark, n, ok := numbered(word, 1)
	if !ok {
		return store.Wake{}, false
	}
	return store.Wake{Mark: mark, Number: n[0]}, true
}
