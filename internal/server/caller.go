//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// caller is who a call comes from: a session on a machine, the agent it is and the
// helper that speaks for it. For the user it is [rule.User] alone.
type caller struct {
	on      store.Session
	machine string
	as      store.Agent // nobody while the call is about the session itself
	helper  string
	passive bool           // the program asks by itself
	unasked bool           // a program reads the answer, and no agent
	saved   []savedSection // of the settings, by this call
	already bool           // what it asked for was so before
}

func (c *caller) who() rule.Who { return rule.Who{Agent: c.as.ID, Helper: c.helper} }

func callerOf(ctx context.Context) *caller {
	c, ok := httpwire.PrincipalOf(ctx).Ext().(*caller)
	if !ok {
		return &caller{}
	}
	return c
}

// guard admits each call of the table.
type guard struct {
	s    *Server
	rows map[string]row
}

var _ httpwire.Guard = (*guard)(nil)

const schemeKey = "key"

// Codes are all that Admit refuses with.
func (*guard) Codes(a httpwire.Access) []errcode.Code {
	if a.Class == httpwire.Public {
		return nil
	}
	return []errcode.Code{codeKey, codeCaller, codeNoHelper, store.NotRegistered, store.TakenOver, codeNotOpen, httpwire.CodeAccountsUnavailable}
}

// Admit says who calls. That is a sign of life of the agent, but on a row that looks at
// the session itself.
func (g *guard) Admit(r *http.Request, name string, a httpwire.Access, _ bool) httpwire.Admission {
	if a.Class == httpwire.Public {
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	}
	machine, right := g.machine(r.Header)
	if !right {
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: codeKey}, "Bearer")
	}
	switch {
	case g.s.store == nil:
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: codeNotOpen}, "")
	case g.s.person != nil && g.s.person(r):
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("user", &caller{as: store.Agent{ID: rule.User}}), schemeKey)
	}
	return g.admit(r, name, machine)
}

// admit is Admit for a machine whose key is right.
func (g *guard) admit(r *http.Request, name, machine string) httpwire.Admission {
	called, ours := g.rows[name]
	called.nameless = called.nameless || !ours // a call of a library is about no agent
	me, unclear := said(r.Header, machine, called.helpers)
	if unclear != nil {
		return httpwire.Refuse(httpwire.Anonymous(), unclear, "")
	}
	var err error
	if me.on.Machine, err = g.s.machine(r.Context(), machine); err == nil && !called.session {
		me.as, err = g.s.heard(r.Context(), me.on)
	}
	if e, ok := errors.AsType[*store.Error](err); ok && called.nameless && (e.Code == store.NotRegistered || e.Code == store.TakenOver) {
		me.as, err = store.Agent{}, nil
	}
	if e, ok := errors.AsType[*store.Error](err); ok {
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: e.Code, Detail: factsOf(e)}, "")
	}
	if err != nil {
		g.s.log.ErrorContext(r.Context(), "caller.lookup.failed", "error_type", errorType(err))
		return httpwire.Unknown()
	}
	return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("machine:"+machine, me), schemeKey)
}

// machine is the machine that calls, and whether its key is right. One key stands for
// all of them, and a header says which one it is.
func (g *guard) machine(h http.Header) (name string, right bool) {
	key, given := textsafe.BearerCredential(h)
	return h.Get(wire.HeaderMachine), given && g.s.key.Verify(key)
}

// said is what the headers of a call from a machine say about who calls.
func said(h http.Header, machine string, helpers bool) (*caller, *httpwire.Error) {
	tool, id, _ := strings.Cut(h.Get(wire.HeaderSession), ":")
	me := &caller{machine: machine, helper: h.Get(wire.HeaderAs), passive: h.Get(httpwire.HeaderPassive) == "?1"}
	me.on.Tool, me.on.ID = tool, id
	unclear := func(what string) (*caller, *httpwire.Error) {
		return nil, &httpwire.Error{Code: codeCaller, Reason: what}
	}
	switch {
	case machine == "" || len(machine) > 128:
		return unclear("machine")
	case !toolName.MatchString(tool) || id == "" || len(id) > 256:
		return unclear("session")
	case me.helper != "" && !rule.ValidName(me.helper):
		return unclear("helper")
	case me.helper != "" && !helpers:
		return nil, &httpwire.Error{Code: codeNoHelper}
	}
	return me, nil
}

// toolName is what a tool is called. It stands in the log and before others, so it is no free text.
var toolName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// guardHeaders are the headers that only the guard reads.
func guardHeaders(rows []row, others *httpwire.Adapter) []httpwire.GuardHeader {
	all, helpers := make([]string, 0, len(rows)+len(others.Endpoints)), []string{}
	for i := range others.Endpoints {
		all = append(all, others.Endpoints[i].Name)
	}
	for _, r := range rows {
		all = append(all, r.Name)
		if r.helpers {
			helpers = append(helpers, r.Name)
		}
	}
	on := func(rows []string, required bool) []httpwire.GuardHeaderUse {
		return []httpwire.GuardHeaderUse{{Rows: slices.Clone(rows), Kind: httpwire.ShapeKey, Required: required}}
	}
	return []httpwire.GuardHeader{
		{
			Name: wire.HeaderMachine, MaxLength: 128, Uses: on(all, true),
			Description: "The name of the machine that calls, the same in every call from it.",
		},
		{
			Name: wire.HeaderSession, Pattern: `^[a-z0-9-]{1,64}:.+$`, MaxLength: 321, Uses: on(all, true),
			Description: "The tool that calls and its session, as in some-tool:8f1c. A session is one agent.",
		},
		{
			Name: wire.HeaderAs, Pattern: `^[a-z0-9][a-z0-9-]{0,46}[a-z0-9]$`, MaxLength: 48, Uses: on(helpers, false),
			Description: "The helper that speaks for the agent. Others see it as agent/helper, and what is for it goes to the agent.",
		},
	}
}

// Person answers for one who has signed in, and nobody can yet.
func (*guard) Person(context.Context, string) error {
	return &httpwire.Error{Code: httpwire.CodePersonRequired}
}
