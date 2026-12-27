//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

const holdStop = "stop"

type holdRequest struct {
	For  string `json:"for"`
	Last bool   `json:"last"`
}

// holdResponse is a stop hold's answer. Counts are the deliveries past
// read and the shown cursor as it stood; Block says the hook holds the
// turn for the wake messages counted. Down is set once per down episode,
// rewaitGap after the watcher stopped, and has the hook hold the turn for
// the watcher; Wake can still read watcher then (presence.watches).
type holdResponse struct {
	Wake   string     `json:"wake"`
	Counts countsJSON `json:"counts"`
	Shown  uint64     `json:"shown"`
	Block  bool       `json:"block"`
	Down   bool       `json:"down"`
}

// eventHold is POST /v1/events/hold {for: stop, last?}, the stop hook's
// one request. A hold that blocks keeps the turn open, unless last says
// the host runs no second stop hook this turn; any other hold ends it.
func (s *Server) eventHold(r *http.Request, c store.Caller) (status int, body any, err error) {
	var req holdRequest
	if derr := decode(r, &req); derr != nil {
		return 0, nil, derr
	}
	if req.For != holdStop {
		return 0, nil, badRequest(`for must be "stop"`)
	}
	ctx := r.Context()
	held, err := s.store.Hold(ctx, c)
	if err != nil {
		return 0, nil, err
	}
	id := held.Identity.ID
	s.presence.sawStop(id)
	// Hold may have committed: a deadline passing now must not answer an
	// error for it.
	st, err := s.store.Status(context.WithoutCancel(ctx), c)
	if err != nil {
		return 0, nil, err
	}
	now := s.now()
	out := holdResponse{Counts: countsOut(held.Counts), Shown: held.Shown, Wake: s.wakeState(&st, now)}
	if out.Wake == wakeWatcher || out.Wake == wakeDown {
		out.Down = s.presence.tellDown(id, now)
	}
	if held.Counts.Wake() > 0 {
		out.Block = true
		s.log.Info("hook shown", "via", holdStop, "name", held.Identity.Name, "count", held.Counts.Total())
	}
	if out.Block && !req.Last {
		s.presence.turnSet(id, s.now())
	} else {
		s.endTurn(id)
	}
	return http.StatusOK, out, nil
}

// boundary records c's turn end or session end. A session's end is no sign
// of life, so a report sent twice moves no expiry.
func (s *Server) boundary(ctx context.Context, c store.Caller, event string) error {
	if event == eventTurnEnd {
		me, err := s.store.Seen(ctx, c)
		if err == nil {
			s.endTurn(me.ID)
		}
		return err
	}
	me, err := s.store.Acting(ctx, c)
	if err != nil {
		return err
	}
	if err := s.store.EndSession(ctx, c.Session); err != nil {
		return err
	}
	s.rewait(me.ID)
	return nil
}

// endTurn closes id's turn and wakes its standing waits, so a first nudge
// the turn deferred goes out at once.
func (s *Server) endTurn(id uint64) {
	s.presence.turnClosed(id)
	s.hub.Woke([]uint64{id})
}

// turnStart reads GET /v1/me's turn and signal parameters: start opens
// the turn, unless signal names a signal line whose seq read has reached.
type turnStart struct {
	signal uint64
	start  bool
}

func turnStartOf(r *http.Request) (turnStart, error) {
	q := r.URL.Query()
	var out turnStart
	switch q.Get("turn") {
	case "":
	case "start":
		out.start = true
	default:
		return out, badRequest(`turn must be "start" when sent`)
	}
	if v := q.Get("signal"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil || n == 0 || !out.start {
			return out, badRequest("signal must be the seq of a signal line, sent with turn=start")
		}
		out.signal = n
	}
	return out, nil
}

// open opens id's turn for a prompt, unless the prompt is a stale signal
// line, which the client's stale-signal block ends.
func (t turnStart) open(s *Server, id *store.Identity) {
	if t.start && !t.stale(id) {
		s.presence.turnSet(id.ID, s.now())
	}
}

// stale reports whether the prompt is a signal line whose seq id's read
// has reached: GET /v1/me answers it as signal_read.
func (t turnStart) stale(id *store.Identity) bool {
	return t.signal != 0 && id.Read >= t.signal
}

// inTurnWait is GET /v1/inbox?wait=: it holds until a wake delivery is
// past read when its page is served, whatever the nudge state; at wait's
// end or on Release it answers the page as it stands. Its polls count
// with Pending, which serves no page, so only the page it answers is
// recorded as served; a wait cancelled first records none. The wait is
// counted open before its first Pending, whose Seen wakes an ended
// session's identity at its commit: a first nudge that wake finds
// uncovered goes out for the messages this wait returns.
func (s *Server) inTurnWait(ctx context.Context, c store.Caller, limit int, wait time.Duration) (page store.Page, err error) {
	if wait == 0 {
		return s.store.Inbox(ctx, c, limit)
	}
	me, err := s.store.Acting(ctx, c)
	if err != nil {
		// Inbox answers the refusal, so it reads as it does with no wait.
		return s.store.Inbox(ctx, c, limit)
	}
	id := me.ID
	s.presence.inTurnOpened(id)
	defer func() { s.inTurnEnded(id, newestWake(page.Entries)) }()
	c.Held = !me.Ended
	page, err = s.holdInbox(ctx, id, c, limit, s.now().Add(wait))
	if errors.Is(err, store.ErrSessionEnded) {
		err = errSessionEnded
	}
	return page, err
}

// holdInbox is inTurnWait's loop. Its polls belong to a request already
// open, which must not reopen a session that ended meanwhile; only the first
// poll of a wait begun after the end does.
func (s *Server) holdInbox(ctx context.Context, id uint64, c store.Caller, limit int, deadline time.Time) (store.Page, error) {
	for {
		wake, release := s.hub.take(id)
		n, perr := s.store.Pending(ctx, c, limit)
		c.Held = true
		switch {
		case perr != nil:
			release()
			return store.Page{}, perr
		case n.Wake() > 0:
			p, woke, werr := s.store.Woken(ctx, c, limit)
			if werr != nil || woke {
				release()
				return p, werr
			}
		case !s.now().Before(deadline):
			release()
			return s.store.Inbox(ctx, c, limit)
		}
		err := s.hold(ctx, wake, nil, deadline)
		release()
		switch {
		case errors.Is(err, errShuttingDown):
			return s.store.Inbox(ctx, c, limit)
		case err != nil:
			return store.Page{}, err
		}
	}
}

// inTurnEnded records an in-turn wait of id ending, having returned wake
// messages up to served (0 for none), and wakes id's standing waits: one that
// looked while the wait was open deferred its first nudge with no end.
func (s *Server) inTurnEnded(id, served uint64) {
	s.presence.inTurnClosed(id, served, s.now())
	s.hub.Woke([]uint64{id})
}

// newestWake is the seq of the newest wake entry of es, 0 for none.
func newestWake(es []store.Entry) uint64 {
	var seq uint64
	for i := range es {
		if es[i].Wake {
			seq = max(seq, es[i].Seq)
		}
	}
	return seq
}

// waitParam reads the in-turn wait's wait parameter: 0 when absent.
func waitParam(r *http.Request) (time.Duration, error) {
	v := r.URL.Query().Get("wait")
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 || d > maxWait {
		return 0, badRequest("wait must be a duration from 0 to 55s, such as wait=55s")
	}
	return d, nil
}
