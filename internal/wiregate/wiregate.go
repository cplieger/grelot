// Package wiregate is how the wire rows meet access: the gate class each
// row's Access maps to, the gate's codes a row can answer, and access's own
// routes as grelot mounts them. The server's
// gate and internal/wirespec both call it, so the gate that runs and the
// contract that is generated cannot disagree. It builds on every OS and
// holds no state.
package wiregate

import (
	"slices"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesshttp"
	"github.com/cplieger/access/gate"
	"github.com/cplieger/grelot/internal/wire"
)

// Route is r's gate row, named by its ServeMux pattern. It panics on an
// Access it does not map, which is a wiring bug in wire.Routes.
func Route(r *wire.Route) gate.Route {
	g := gate.Route{Name: r.Pattern(), Method: r.Method, Path: r.Path}
	switch r.Access {
	case wire.AccessAgent:
		g.Class, g.Scope = gate.Key, wire.ScopeAgent
	case wire.AccessOwner:
		// The stream holds only a session's deadlines, so a key's stream
		// would outlive the key's revocation.
		if r.Kind == wire.KindEventStream {
			g.Class = gate.Session
			break
		}
		g.Class, g.Scope = gate.Scoped, wire.ScopeOwner
	case wire.AccessAgentOrOwner:
		g.Class, g.Scope = gate.Scoped, wire.ScopeAgentOrOwner
	case wire.AccessPublic:
		g.Class = gate.Public
	default:
		panic("wiregate: row " + r.Name + " admits no one")
	}
	return g
}

// Codes is every code the gate answers on r: its row's, then the mount's
// for a path no row matches.
func Codes(r *wire.Route) []access.Code {
	return append(gate.Codes(Route(r)), gate.MountCodes()...)
}

// AuthDescriptors are access's routes as internal/auth mounts them, under
// wire.AuthPrefix and wire.OIDCPrefix with no key scope, for the document;
// internal/auth's tests hold them equal to its Routes.
func AuthDescriptors() []accesshttp.Descriptor {
	return accesshttp.Descriptors(accesshttp.DescriptorConfig{Prefix: wire.AuthPrefix, OIDCPrefix: wire.OIDCPrefix})
}

// AuthRoute is d's gate row: public, since access's own guard checks the
// route's credential, named by its ServeMux pattern.
func AuthRoute(d *accesshttp.Descriptor) gate.Route {
	return gate.Route{Name: d.Method + " " + d.Path, Method: d.Method, Path: d.Path, Class: gate.Public}
}

// AuthCodes is every code d's route answers: access's for the route, then
// the gate's for AuthRoute and the mount's.
func AuthCodes(d *accesshttp.Descriptor) []access.Code {
	return slices.Concat(d.Codes, gate.Codes(AuthRoute(d)), gate.MountCodes())
}
