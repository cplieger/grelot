//go:build linux

package server

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

const pathWait = "/events/wait"

func waitRows() []row {
	return []row{
		answers(row{
			session: true,
			Name:    "events.wait", Method: http.MethodPost, Path: pathWait, Held: true, Summary: "Wait until the agent has to be woken",
			Description: "The call of a watcher. It stays open until something is new that wakes, or for wait_ms, and then has to be made again. There is one wake until the agent has asked for its inbox. A newer watcher of the session ends the older one. Each of the codes replaced, ended, not_registered and taken ends a watcher for good.",
			Codes:       codes(codeReplaced, codeEnded),
		}, (*Server).wait),
		answers(row{
			Name: "events.hold", Method: http.MethodPost, Path: "/events/hold", Summary: "Ask whether a turn can end",
			Description: "The call of the hook at the end of a turn. The turn goes on while something is new that wakes, unless last says that it ends in any case. Then a wake can go out.",
		}, (*Server).hold),
		answers(row{
			session: true,
			Name:    "lifecycle.report", Method: http.MethodPost, Path: "/lifecycle/report", Summary: "Say what has happened to a session",
			Description: "The call of the hooks when a session or a turn begins or ends. While a turn runs, for five minutes at most, no wake goes out: the hook at its end says what is new. The end of a session ends its waits, and anything else the session asks for opens it again.",
			Codes:       codes(store.Restored, httpwire.CodeInvalidBody),
		}, (*Server).report),
	}
}

// wait gives a wake to the newest watcher of a session.
func (s *Server) wait(ctx context.Context, me *caller, c call[none, none, wire.Wait]) (out wire.Waited, err error) {
	me.unasked = true
	if s.sessions.outlook(me.on, nil).ended {
		return out, &httpwire.Error{Code: codeEnded}
	}
	served := false
	w := s.sessions.open(me.on)
	defer func() { w.close(served) }()
	if me.as.ID, err = s.store.Reachable(ctx, me.on); err != nil {
		return out, err
	}
	served = true
	w.serves(me.as.ID)
	for deadline := s.now().Add(time.Duration(c.Body.WaitMS) * time.Millisecond); ; {
		l := s.sessions.outlook(me.on, w)
		switch {
		case l.ended: // its end was reported, and what this wait has said since is not true
			return out, s.over(ctx, me.on)
		case l.replaced:
			return out, &httpwire.Error{Code: codeReplaced}
		case l.at.IsZero():
			out.Wake, err = s.wake(ctx, w, c.Body.Exits)
			l.at = deadline
		}
		if err != nil || out.Wake != "" || !s.sleep(ctx, l.changed, l.at, deadline) {
			return out, err
		}
	}
}

// wake gives a wait the wake that is due, as one word, and an empty one without any.
func (s *Server) wake(ctx context.Context, w *wait, exits bool) (string, error) {
	wake, err := s.store.Wake(ctx, w.on)
	if err != nil || wake.Number == 0 {
		return "", err
	}
	if !w.give(wake, exits) {
		s.takeBack(ctx, w, wake)
		return "", nil
	}
	s.numbers.wakes.Inc(wakeGiven)
	if a, ok := ctx.Value(arrivalKey{}).(*arrival); ok {
		a.lost = func() { s.takeBack(ctx, w, wake) }
	}
	return wakeOf(wake), nil
}

// over is the answer to a wait whose session has ended.
func (s *Server) over(ctx context.Context, on store.Session) error {
	if err := s.store.Unreachable(ctx, on); err != nil {
		return err
	}
	return &httpwire.Error{Code: codeEnded}
}

// sleep waits for a change or for the nearer of two times. It is false when there is
// nothing left to wait for: the deadline has passed, nobody waits any more or the
// server stops.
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
	case <-s.stopping:
	}
	return false
}

// untilWaking returns when something is new for an agent that wakes it, or when there
// is nothing left to wait for.
func (s *Server) untilWaking(ctx context.Context, me *caller, long time.Duration) error {
	for deadline := s.now().Add(long); ; {
		l := s.sessions.outlook(me.on, nil)
		if l.ended {
			return &httpwire.Error{Code: codeEnded}
		}
		n, err := s.store.Unread(ctx, me.as.ID)
		if err != nil || n.Waking > 0 || !s.sleep(ctx, l.changed, deadline, deadline) {
			return err
		}
	}
}

func (s *Server) hold(ctx context.Context, me *caller, c call[none, none, wire.EndOfTurn]) (wire.Held, error) {
	me.unasked = true
	n, err := s.store.Unread(ctx, me.as.ID)
	if err != nil || c.Body.Last {
		s.sessions.turn(me.on, false)
		return wire.Held{}, err
	}
	goesOn := n.Waking > 0
	s.sessions.turn(me.on, goesOn)
	return wire.Held{Hold: goesOn, WatcherGone: s.sessions.tellGone(me.on)}, nil
}

func (s *Server) report(ctx context.Context, me *caller, c call[none, none, wire.Report]) (out wire.Reported, err error) {
	event := c.Body.Event
	if event == wire.SessionEnded {
		s.sessions.end(me.on)
		return out, s.store.Unreachable(ctx, me.on)
	}
	if me.as, err = s.heard(ctx, me.on); err != nil {
		return out, err
	}
	switch event {
	case wire.TurnStarted:
		if c.Body.Wake != "" {
			wake, ok := wokenBy(string(c.Body.Wake))
			if !ok {
				return out, &httpwire.Error{Code: httpwire.CodeInvalidBody, Fields: []errcode.Field{{Path: "wake", Code: errcode.FieldMalformed}}}
			}
			out.Settled, err = s.store.Settled(ctx, me.on, wake)
		}
		if err == nil {
			s.sessions.turn(me.on, !out.Settled)
		}
	case wire.TurnEnded:
		me.unasked = true
		s.sessions.turn(me.on, false)
	}
	return out, err
}

// heard finds the agent of a session that asks for something. That opens the session
// again when its end was reported.
func (s *Server) heard(ctx context.Context, on store.Session) (store.Agent, error) {
	a, err := s.store.Caller(ctx, on)
	if err == nil {
		s.sessions.back(on)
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

type arrivalKey struct{}

// arrival is told when the answer of a wait did not reach anybody.
type arrival struct{ lost func() }

// takeBack makes a wake that was not given due again.
func (s *Server) takeBack(ctx context.Context, w *wait, wake store.Wake) {
	if err := s.store.WakeLost(context.WithoutCancel(ctx), w.on, wake); err != nil {
		s.log.ErrorContext(ctx, "wake.lost.failed", "error_type", errorType(err))
	}
	w.lost()
	s.numbers.wakes.Inc(wakeLost)
}

// arrives looks whether the answer to a wait went out. net/http holds a short one back
// until its handler has returned, so it is sent on here.
func arrives(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := &arrival{}
		in := r.WithContext(context.WithValue(r.Context(), arrivalKey{}, a))
		next.ServeHTTP(w, in)
		r.Pattern = in.Pattern // for the log and the numbers, which hold r
		if a.lost != nil && (http.NewResponseController(w).Flush() != nil || r.Context().Err() != nil) {
			a.lost()
		}
	})
}
