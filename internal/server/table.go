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

// Table answers a fresh copy of grelot's API table, every row under /api.
func Table() (*httpwire.Table, error) {
	c, err := httpwire.NewCatalog(httpwire.PlainSpecs(rule.CodeSpecs()), store.CodeSpecs(), httpwire.PlainSpecs(codeSpecs), guardSpecs)
	if err != nil {
		return nil, err
	}
	rows, err := sized(gated(slices.Concat(messageRows(), removalRows(), reservationRows(), taskRows(), projectRows(), eventRows(), accessRows(), meRows(), hookRows(), metaRows())))
	if err != nil {
		return nil, err
	}
	return &httpwire.Table{
		Catalog: c, Prefix: "/api", ClientHeader: wire.HeaderVersion, Schemes: schemes, Endpoints: rows,
		Sources: feedSources, Kinds: feedKinds, Owners: []*httpwire.Owner{store.NameOwner, store.DelegatesOwner}, Areas: areas,
	}, nil
}

// gated adds the delegate gate's code to every row a key calls through
// the guard's identity resolution, which is where the gate refuses.
func gated(rows []httpwire.Endpoint) []httpwire.Endpoint {
	for i := range rows {
		if keyRow(rows[i].Access) && !unresolved(rows[i].Name) {
			rows[i].Codes = append(slices.Clip(rows[i].Codes), store.CodeHasDelegates)
		}
	}
	return rows
}

// areas describe each first row-name segment of the table.
var areas = []httpwire.Area{
	{Name: "announcements", Description: "Announcements sent to every identity: their receipts, deletion, retraction and replacement."},
	{Name: "conversations", Description: "The caller's threads, each with its newest root post and unread count."},
	{Name: "delegates", Description: "One-time links a subagent registers with, and revoking a delegate."},
	{Name: "document", Description: "This API's OpenAPI document, its rendered reference and its API catalog."},
	{Name: "events", Description: "The change stream, the wake wait and the stop hook's hold."},
	{Name: "history", Description: "The root posts of threads and their comments."},
	{Name: "holders", Description: "Who holds a reservation on the given paths."},
	{Name: "identities", Description: "Identities: registering, reviving, listing and transferring them."},
	{Name: "inbox", Description: "The caller's unread messages and marking them read."},
	{Name: "lifecycle", Description: "Session and turn boundaries a client reports."},
	{Name: "me", Description: "The identity the caller acts as: reading, changing and retiring it."},
	{Name: "overview", Description: "One path's or project's tasks the caller owns, with the ready ones, the blockers and the due drafts."},
	{Name: "posts", Description: "Posts: sending one, its receipts, deletion, retraction and replacement."},
	{Name: "projects", Description: "Projects, each over one path or more, with an optional outcome."},
	{Name: "reservations", Description: "Path reservations: taking, listing, renewing and releasing them."},
	{Name: "stats", Description: "The statistics screen's chart frames."},
	{Name: "subscriptions", Description: "Following and unfollowing threads."},
	{Name: "tasks", Description: "Tasks and their lifecycle, from creation to taking the next ready one."},
	{Name: "threads", Description: "Deleting a whole thread."},
	{Name: "version", Description: "The server's build version."},
}

// Bindings answers the handler of every row of Table; c answers the
// refusals a stream handler writes itself.
func (s *Server) Bindings(c *httpwire.Catalog) []httpwire.Binding {
	return slices.Concat(s.messageBindings(), s.removalBindings(), s.reservationBindings(), s.taskBindings(), s.projectBindings(),
		s.eventBindings(c), s.accessBindings(), s.meBindings(), s.hookBindings(), s.metaBindings())
}

// guardSpecs are the refusals of the guard that admits a row; httpwire
// requires PreLookup on every guard code.
var guardSpecs = map[errcode.Code]httpwire.Spec{
	"auth_required":             {Status: http.StatusUnauthorized, Remediation: "Send a machine key, or sign in.", NoEffect: true, PreLookup: true},
	"auth_key_invalid":          {Status: http.StatusUnauthorized, Remediation: "Create a new machine key; this one is revoked or expired.", NoEffect: true, PreLookup: true},
	"auth_session_required":     {Status: http.StatusForbidden, Remediation: "Do this from a signed-in session; a machine key cannot.", NoEffect: true, PreLookup: true},
	"auth_key_required":         {Status: http.StatusForbidden, Remediation: "Do this with a machine key; a session cannot.", NoEffect: true, PreLookup: true},
	"auth_scope_required":       {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true, PreLookup: true},
	"auth_recent_auth_required": {Status: http.StatusForbidden, Remediation: "Sign in again, then retry.", NoEffect: true, PreLookup: true},
	"auth_forbidden":            {Status: http.StatusForbidden, Remediation: "Your account cannot do this.", NoEffect: true, PreLookup: true},
	codeIdentityHeader:          {Status: http.StatusBadRequest, Remediation: "Fix the identity headers the fields name. Send each at most once. Grelot-Session is <provider>:<host session id>, and register and revive need it. Grelot-As and Grelot-Self are optional: send neither, or one of them. Grelot-As names a handle: one of the session's delegates, or the session's own handle when its identity is a delegate. Grelot-Self is true. Register and revive take no Grelot-As.", NoEffect: true, PreLookup: true},
}

// GuardCodes are the codes grelot's guard may answer for a row with
// Access a: its Admitter's (AdmitterCodes) and, on a row a key calls, the
// identity headers' refusal.
func GuardCodes(a httpwire.Access) []errcode.Code {
	codes := AdmitterCodes(a)
	if keyRow(a) {
		codes = append(codes, codeIdentityHeader)
	}
	return codes
}

// AdmitterCodes are the codes an Admitter may answer for a row with
// Access a.
func AdmitterCodes(a httpwire.Access) []errcode.Code {
	codes := []errcode.Code{"auth_required", "auth_key_invalid"}
	switch a.Class {
	case httpwire.Public:
		return nil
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
