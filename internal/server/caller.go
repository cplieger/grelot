//go:build linux

package server

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/access"
	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sqlitestore"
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

// bind ties the cursor of a page to the agent that read it. httpwire ties it to the key of the machine alone.
func (c *caller) bind() []byte { return strconv.AppendInt(nil, c.as.ID, 10) }

// visit is a call with what its headers say about who makes it, and who that is once somebody has asked.
type visit struct {
	said http.Header
	me   *caller
}

type visitKey struct{}

// visiting lets the handlers read who calls. The headers say it of a machine alone, whose key access has looked at by then.
func visiting(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		with := r.WithContext(context.WithValue(r.Context(), visitKey{}, &visit{said: r.Header}))
		defer func() { r.Pattern = with.Pattern }() // for the log
		next.ServeHTTP(w, with)
	})
}

// caller says who makes a call of ours, and refuses it when that is unclear. It is a sign of life of the agent, but on a row that
// looks at the session itself.
func (s *Server) caller(ctx context.Context, r *row) (*caller, error) {
	p, right := accesswire.Principal(ctx)
	v, ours := ctx.Value(visitKey{}).(*visit)
	switch {
	case !right || !ours:
		return nil, errors.New("server: a call that nobody was asked about")
	case s.store == nil:
		return nil, &httpwire.Error{Code: codeNotOpen}
	case p.IsSession():
		v.me = &caller{as: store.Agent{ID: rule.User}}
		return v.me, nil
	}
	me, err := said(v.said, p.KeyLabel, r.helpers)
	if err != nil {
		return nil, err
	}
	if me.on.Machine, err = s.machine(ctx, p.KeyID, p.KeyLabel); err == nil && !r.session {
		me.as, err = s.heard(ctx, me.on)
	}
	if e, ok := errors.AsType[*store.Error](err); ok && r.nameless && (e.Code == store.NotRegistered || e.Code == store.TakenOver) {
		me.as, err = store.Agent{}, nil
	}
	if err == nil {
		v.me = me
	}
	return me, err
}

// callerOf is who makes a call, also one of a library. That is about no agent, so it needs none: a key is enough.
func (s *Server) callerOf(ctx context.Context) *caller { return s.callerIn(ctx, nil) }

// callerIn is the same in the middle of a save, where nothing can be read beside it.
func (s *Server) callerIn(ctx context.Context, tx *sqlitestore.Tx) *caller {
	v, ok := ctx.Value(visitKey{}).(*visit)
	if !ok {
		return &caller{}
	}
	if v.me != nil {
		return v.me
	}
	v.me = &caller{}
	switch p, right := accesswire.Principal(ctx); {
	case !right:
	case p.IsSession():
		v.me.as.ID = rule.User
	default:
		v.me.machine = p.KeyLabel
		if me, err := said(v.said, p.KeyLabel, true); err == nil && s.store != nil {
			if me.as, err = s.store.Behind(ctx, tx, keyNumber(p), me.on); err == nil {
				v.me = me
			}
		}
	}
	return v.me
}

// keyNumber is a key as the store knows its machine by it.
func keyNumber(p access.Principal) string { return strconv.FormatInt(p.KeyID, 10) }

type machine struct {
	name string
	id   int64
}

// machine is the number of the machine that a key belongs to, which is called what the key is called.
func (s *Server) machine(ctx context.Context, key int64, label string) (int64, error) {
	if known, ok := s.machines.Load(key); ok {
		if m := known.(machine); m.name == label { //nolint:errcheck,forcetypeassert // nothing else is stored
			return m.id, nil
		}
	}
	id, err := s.store.Machine(ctx, strconv.FormatInt(key, 10), label, s.people.Keys)
	if err == nil {
		s.machines.Store(key, machine{label, id})
	}
	return id, err
}

// said is what the headers of a call from a machine say about who calls.
func said(h http.Header, machine string, helpers bool) (*caller, error) {
	tool, id, _ := strings.Cut(h.Get(wire.HeaderSession), ":")
	me := &caller{machine: machine, helper: h.Get(wire.HeaderAs), passive: h.Get(httpwire.HeaderPassive) == "?1"}
	me.on.Tool, me.on.ID = tool, id
	switch {
	case !toolName.MatchString(tool) || id == "" || len(id) > 256:
		return nil, &httpwire.Error{Code: codeCaller, Reason: "session"}
	case me.helper != "" && !rule.ValidName(me.helper):
		return nil, &httpwire.Error{Code: codeCaller, Reason: "helper"}
	case me.helper != "" && !helpers:
		return nil, &httpwire.Error{Code: codeNoHelper}
	}
	return me, nil
}

// toolName is what a tool is called. It stands in the log and before others, so it is no free text.
var toolName = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// guardHeaders are the headers by which a machine says which of its agents calls.
func guardHeaders(rows []row, others ...*httpwire.Adapter) []httpwire.GuardHeader {
	all, free, helpers := make([]string, 0, len(rows)), []string{}, []string{}
	for _, a := range others {
		for i := range a.Endpoints {
			if slices.Contains(a.Endpoints[i].Access.Schemes, accesswire.SchemeKey) {
				free = append(free, a.Endpoints[i].Name)
			}
		}
	}
	for _, r := range rows {
		if !slices.Contains(r.Access.Schemes, accesswire.SchemeKey) {
			continue
		}
		all = append(all, r.Name)
		if r.helpers {
			helpers = append(helpers, r.Name)
		}
	}
	on := func(rows []string, required bool) httpwire.GuardHeaderUse {
		return httpwire.GuardHeaderUse{Rows: slices.Clone(rows), Kind: httpwire.ShapeKey, Required: required}
	}
	return []httpwire.GuardHeader{
		{
			Name: wire.HeaderSession, Pattern: `^[a-z0-9-]{1,64}:.+$`, MaxLength: 321, Uses: []httpwire.GuardHeaderUse{on(all, true), on(free, false)},
			Description: "The tool that calls and its session, as in some-tool:8f1c. A session is one agent.",
		},
		{
			Name: wire.HeaderAs, Pattern: `^[a-z0-9][a-z0-9-]{0,46}[a-z0-9]$`, MaxLength: 48, Uses: []httpwire.GuardHeaderUse{on(helpers, false)},
			Description: "The helper that speaks for the agent. Others see it as agent/helper, and what is for it goes to the agent.",
		},
	}
}
