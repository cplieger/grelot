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
	g := s.gate(t.rows, t.handlers)
	seen := map[string]bool{}
	for i := range t.rows {
		if p := t.rows[i].Path; !seen[p] {
			seen[p] = true
			mux.Handle(p, g)
		}
	}
	mux.Handle(prefix, unrouted(g, s.floorGate(prefix)))
}

func (s *Server) gate(rows []gate.Route, handlers map[string]http.Handler) *gate.Gate {
	g, err := gate.New(gate.Config{
		Authenticator: s.auth.Authenticator(), Allow: auth.Allow,
		Errors: AuthErrors(s.log, s.metrics), Audit: s.audit, Logger: s.log,
	}, rows, handlers)
	if err != nil {
		panic("server: " + err.Error())
	}
	return g
}

// floorGate serves every path under prefix to an API key with the 426 a
// row answers a client this server does not speak, through a row's version
// answer and key bucket, and refuses every other credential as a key row
// does. Its rows are no wire.Routes rows.
func (s *Server) floorGate(prefix string) *gate.Gate {
	upgrade := s.versionAnswer(s.keyBucket(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, refusal(wire.ErrUpgradeRequired, upgradeLine(r.Header.Get(wire.HeaderVersion), s.version)))
	})))
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	rows := make([]gate.Route, 0, len(methods))
	handlers := make(map[string]http.Handler, len(methods))
	for _, m := range methods {
		name := "floor " + m
		rows = append(rows, gate.Route{Name: name, Method: m, Path: prefix + "{rest...}", Class: gate.Key})
		handlers[name] = upgrade
	}
	return s.gate(rows, handlers)
}

// unrouted answers a path no row serves: a request outside wire.AuthPrefix
// with a Grelot-Version this server does not speak goes to floor, so a
// client that calls a path v2 moved still learns which client to install,
// and every other request gets g's 404.
func unrouted(g, floor http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if v := r.Header.Get(wire.HeaderVersion); v == "" || speaks(v) || underAuth(r.URL.Path) {
			g.ServeHTTP(w, r)
			return
		}
		floor.ServeHTTP(w, r)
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
