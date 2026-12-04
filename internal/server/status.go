//go:build !windows

package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/cplieger/grelot/internal/store"
)

// headerStatus carries the status line on every identity response.
const headerStatus = "Grelot-Status"

// routeInbox is GET /v1/inbox.
const routeInbox = "GET /v1/inbox"

// noteUnacked ends the status line of an identity with messages an inbox
// page served and no ack covered. It names no command: only the client
// knows which form of the inbox its reader ran.
const noteUnacked = "messages from an earlier inbox page are still unread: read the inbox again, all of its output, never through head"

// The wake states a status line names.
const (
	wakePush     = "host push"
	wakeWatcher  = "watcher"
	wakeDown     = "down"
	wakePullOnly = "pull only"
)

// statusLine is the one line the client prints before every answer to c:
// its identity, unread and wake counts, wake state and, under an hour, its
// remaining time, and with note, noteUnacked when it applies; or the revive
// offer or the register command. It carries no peer text. It is empty when
// the status cannot be read.
func (s *Server) statusLine(ctx context.Context, c store.Caller, note bool) string {
	st, err := s.store.Status(ctx, c)
	var se *store.Error
	switch {
	case errors.As(err, &se) && se.Kind == store.KindGone:
		return "grelot: " + se.Msg
	case err != nil:
		return ""
	}
	now := s.now()
	line := fmt.Sprintf("grelot: @%s · %d unread", st.Identity.Name, st.Unread.Total())
	if n := st.Unread.Total(); n > 0 {
		line += fmt.Sprintf(" (%d wake)", st.Unread.Wake())
	}
	line += " · wake: " + s.wakeState(&st, now)
	if left := st.Identity.Expires.Sub(now); left < time.Hour {
		line += fmt.Sprintf(" · expires in %d min", max(1, int(left.Minutes())))
	}
	if note && st.Unacked {
		line += " · " + noteUnacked
	}
	return line
}

// wakeState is how mail wakes st's identity now.
func (s *Server) wakeState(st *store.Status, now time.Time) string {
	switch {
	case st.Parent != 0:
		return wakePullOnly
	case s.push.Reading(st.Identity.ID).wakes(now):
		return wakePush
	case !st.Identity.Ended && s.presence.online(st.Identity.ID, now):
		return wakeWatcher
	}
	return wakeDown
}

// unackedNoter is a body whose own status line carries noteUnacked only
// when it says so: an inbox page, which is the one being shown.
type unackedNoter interface{ noteUnacked() bool }

// setStatus writes c's status line on w, before body, the route's answer.
// It reads past the route deadline, which must not take the line off a
// committed write.
func (s *Server) setStatus(w http.ResponseWriter, r *http.Request, c store.Caller, body any) {
	note := true
	if n, ok := body.(unackedNoter); ok {
		note = n.noteUnacked()
	}
	if line := s.statusLine(context.WithoutCancel(r.Context()), c, note); line != "" {
		w.Header().Set(headerStatus, line)
	}
}
