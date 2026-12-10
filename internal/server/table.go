package server

import (
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// Table answers a fresh copy of grelot's API table, every row under /api/v1.
func Table() (*httpwire.Table, error) {
	c := httpwire.NewCatalog()
	var errs []error
	for _, set := range []map[errcode.Code]errcode.Spec{rule.CodeSpecs(), store.CodeSpecs(), codeSpecs} {
		for _, code := range slices.Sorted(maps.Keys(set)) {
			s := set[code]
			errs = append(errs, c.Add(httpserver.ErrorCode(code), httpserver.CodeSpec{Remediation: s.Remediation, Status: s.Status, NoEffect: s.NoEffect}))
		}
	}
	for _, code := range slices.Sorted(maps.Keys(guardSpecs)) {
		errs = append(errs, c.Add(code, guardSpecs[code]))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return &httpwire.Table{
		Catalog: c, Prefix: "/api/v1", ClientHeader: wire.HeaderVersion,
		Endpoints: slices.Concat(messageRows(), removalRows(), reservationRows(), taskRows(), projectRows(), eventRows(), accessRows(), meRows(), hookRows(), metaRows()),
		Sources:   feedSources, Kinds: feedKinds,
	}, nil
}

// Bindings answers the handler of every row of Table; c answers the
// refusals a stream handler writes itself.
func (s *Server) Bindings(c *httpwire.Catalog) []httpwire.Binding {
	return slices.Concat(s.messageBindings(), s.removalBindings(), s.reservationBindings(), s.taskBindings(), s.projectBindings(),
		s.eventBindings(c), s.accessBindings(), s.meBindings(), s.hookBindings(), s.metaBindings())
}

// guardSpecs are the refusals of the guard that admits a row, as
// httpwiretest.AccessMatrix names them.
var guardSpecs = map[httpserver.ErrorCode]httpserver.CodeSpec{
	"auth_required":             {Status: http.StatusUnauthorized, Remediation: "Send a machine key, or sign in.", NoEffect: true},
	"auth_key_invalid":          {Status: http.StatusUnauthorized, Remediation: "Create a new machine key; this one is revoked or expired.", NoEffect: true},
	"auth_session_required":     {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session; a machine key cannot.", NoEffect: true},
	"auth_key_required":         {Status: http.StatusForbidden, Remediation: "Do this with a machine key; a session cannot.", NoEffect: true},
	"auth_scope_required":       {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true},
	"auth_recent_auth_required": {Status: http.StatusForbidden, Remediation: "Sign in again, then retry.", NoEffect: true},
	"auth_forbidden":            {Status: http.StatusForbidden, Remediation: "Your account cannot do this.", NoEffect: true},
}

// GuardCodes are the codes the guard may answer for a row with Access a.
func GuardCodes(a httpwire.Access) []httpserver.ErrorCode {
	if a.Class == httpwire.Public {
		return nil
	}
	codes := []httpserver.ErrorCode{"auth_required", "auth_key_invalid"}
	switch a.Class {
	case httpwire.Session:
		codes = append(codes, "auth_session_required")
	case httpwire.Key:
		codes = append(codes, "auth_key_required", "auth_scope_required")
	case httpwire.Scoped:
		codes = append(codes, "auth_scope_required", "auth_forbidden")
	}
	if a.PersonOnly {
		codes = append(codes, "person_required")
	}
	if a.RecentAuth {
		codes = append(codes, "auth_recent_auth_required")
	}
	return codes
}
