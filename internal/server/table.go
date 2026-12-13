package server

import (
	"net/http"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// sessionCookie is the session cookie a person's browser carries, the
// table's one ambient credential: httpwire checks every write carrying it
// for a cross-origin request.
const sessionCookie = "__Host-auth_session"

// The table's schemes: a person's session cookie and a machine key.
const (
	schemeSession = "session"
	schemeKey     = "key"
)

var schemes = []httpwire.Scheme{
	{Name: schemeSession, Param: sessionCookie, Kind: httpwire.SchemeAPIKeyCookie},
	{Name: schemeKey, Kind: httpwire.SchemeBearer},
}

// Table answers a fresh copy of grelot's API table, every row under /api/v1.
func Table() (*httpwire.Table, error) {
	c, err := httpwire.NewCatalog(httpwire.PlainSpecs(rule.CodeSpecs()), store.CodeSpecs(), httpwire.PlainSpecs(codeSpecs), guardSpecs)
	if err != nil {
		return nil, err
	}
	return &httpwire.Table{
		Catalog: c, Prefix: "/api/v1", ClientHeader: wire.HeaderVersion, Schemes: schemes,
		Endpoints: slices.Concat(messageRows(), removalRows(), reservationRows(), taskRows(), projectRows(), eventRows(), accessRows(), meRows(), hookRows(), metaRows()),
		Sources:   feedSources, Kinds: feedKinds, Owners: []*httpwire.Owner{store.NameOwner},
	}, nil
}

// Bindings answers the handler of every row of Table; c answers the
// refusals a stream handler writes itself.
func (s *Server) Bindings(c *httpwire.Catalog) []httpwire.Binding {
	return slices.Concat(s.messageBindings(), s.removalBindings(), s.reservationBindings(), s.taskBindings(), s.projectBindings(),
		s.eventBindings(c), s.accessBindings(), s.meBindings(), s.hookBindings(), s.metaBindings())
}

// guardSpecs are the refusals of the guard that admits a row, as
// httpwiretest.AccessMatrix names them; httpwire requires PreLookup on
// every guard code.
var guardSpecs = map[errcode.Code]httpwire.Spec{
	"auth_required":             {Status: http.StatusUnauthorized, Remediation: "Send a machine key, or sign in.", NoEffect: true, PreLookup: true},
	"auth_key_invalid":          {Status: http.StatusUnauthorized, Remediation: "Create a new machine key; this one is revoked or expired.", NoEffect: true, PreLookup: true},
	"auth_session_required":     {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session; a machine key cannot.", NoEffect: true, PreLookup: true},
	"auth_key_required":         {Status: http.StatusForbidden, Remediation: "Do this with a machine key; a session cannot.", NoEffect: true, PreLookup: true},
	"auth_scope_required":       {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true, PreLookup: true},
	"auth_recent_auth_required": {Status: http.StatusForbidden, Remediation: "Sign in again, then retry.", NoEffect: true, PreLookup: true},
	"auth_forbidden":            {Status: http.StatusForbidden, Remediation: "Your account cannot do this.", NoEffect: true, PreLookup: true},
}

// GuardCodes are the codes the guard may answer for a row with Access a.
func GuardCodes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	codes := []errcode.Code{"auth_required", "auth_key_invalid"}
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
