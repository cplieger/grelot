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

// headerStatus carries the status line on every identity response, and
// headerIdentity the identity it names, as an opaque key that a rename
// keeps and a new identity taking the name does not.
const (
	headerStatus   = "Grelot-Status"
	headerIdentity = "Grelot-Identity"
)

// The wake states a status line names.
const (
	wakePush     = "host push"
	wakeWatcher  = "watcher"
	wakeDown     = "down"
	wakePullOnly = "pull only"
)

// statusLine is the one line the client prints before every answer to c:
// its identity, unread and wake counts, wake state and, under an hour, its
// remaining time; or the revive offer or the register command. It carries
// no peer text. It is empty when the status cannot be read. identity is the
// caller's identity key, empty whenever no live identity was read, the gone
// line included.
func (s *Server) statusLine(ctx context.Context, c store.Caller) (line, identity string) {
	st, err := s.store.Status(ctx, c)
	var se *store.Error
	switch {
	case errors.As(err, &se) && se.Kind == store.KindGone:
		return "grelot: " + se.Msg, ""
	case err != nil:
		return "", ""
	}
	now := s.now()
	identity = fmt.Sprintf("%d.%d", st.Identity.ID, st.Identity.RegisteredAt.UnixNano())
	line = fmt.Sprintf("grelot: @%s · %d unread", st.Identity.Name, st.Unread.Total())
	if n := st.Unread.Total(); n > 0 {
		line += fmt.Sprintf(" (%d wake)", st.Unread.Wake())
	}
	line += " · wake: " + s.wakeState(&st, now)
	if left := st.Identity.Expires.Sub(now); left < time.Hour {
		line += fmt.Sprintf(" · expires in %d min", max(1, int(left.Minutes())))
	}
	return line, identity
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

// setStatus writes c's status line on w, before the body. It reads past
// the route deadline, which must not take the line off a committed write.
func (s *Server) setStatus(w http.ResponseWriter, r *http.Request, c store.Caller) {
	line, identity := s.statusLine(context.WithoutCancel(r.Context()), c)
	if line != "" {
		w.Header().Set(headerStatus, line)
	}
	if identity != "" {
		w.Header().Set(headerIdentity, identity)
	}
}
