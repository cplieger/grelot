//go:build !windows

package server

import (
	"net/http"
	"strings"

	"github.com/cplieger/access"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/grelot/internal/auth"
	"github.com/cplieger/grelot/internal/obs"
	"github.com/cplieger/grelot/internal/wire"
)

// table is the gate's endpoint table, filled as the routes register.
type table struct {
	handlers map[string]http.Handler
	rows     []gate.Route
}

func newTable() *table { return &table{handlers: map[string]http.Handler{}} }

// add serves row with h.
func (t *table) add(row gate.Route, h http.Handler) { //nolint:gocritic // hugeParam: a gate row, added once at startup
	t.rows = append(t.rows, row)
	t.handlers[row.Name] = h
}

// mount serves t through one gate on mux, on each row's path with no
// method, and on the catch-all prefix behind unrouted. A method-less
// pattern keeps the path as the access line's route label and leaves a
// wrong method to the gate, which answers it 405 with Allow.
func (s *Server) mount(mux *http.ServeMux, t *table, prefix string) {
	g, err := gate.New(gate.Config{
		Authenticator: s.auth.Authenticator(), Allow: auth.Allow,
		Errors: AuthErrors(s.log, s.metrics), Audit: s.audit, Logger: s.log,
	}, t.rows, t.handlers)
	if err != nil {
		panic("server: " + err.Error())
	}
	seen := map[string]bool{}
	for i := range t.rows {
		if p := t.rows[i].Path; !seen[p] {
			seen[p] = true
			mux.Handle(p, g)
		}
	}
	mux.Handle(prefix, s.unrouted(g))
}

// unrouted answers a path no row serves: a key whose Grelot-Version this
// server does not speak gets the 426 a row would answer, so a client that
// calls a path v2 moved still learns which client to install. Any other
// request, and every path under wire.AuthPrefix, gets the gate's answer.
func (s *Server) unrouted(g http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := r.Header.Get(wire.HeaderVersion)
		if v == "" || speaks(v) || underAuth(r.URL.Path) {
			g.ServeHTTP(w, r)
			return
		}
		if p, err := s.auth.Authenticator().Authenticate(r); err != nil || !p.IsAPIKey() {
			g.ServeHTTP(w, r)
			return
		}
		w.Header().Set(wire.HeaderVersion, s.version)
		s.fail(w, r, refusal(wire.ErrUpgradeRequired, upgradeLine(v, s.version)))
	})
}

func underAuth(path string) bool {
	return path == wire.AuthPrefix || strings.HasPrefix(path, wire.AuthPrefix+"/")
}

// audit counts each credential the gate refused, by its reason.
func (s *Server) audit(_ *http.Request, e access.AuditEvent) { //nolint:gocritic // hugeParam: gate.Config.Audit's signature
	if e.Kind == "gate.failure" || e.Kind == "gate.forbidden" {
		s.metrics.AuthFailures.Inc(obs.AuthReason(e.Reason))
	}
}
