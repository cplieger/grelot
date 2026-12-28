//go:build linux

package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// row is one call: what the table says of it, and who answers it.
type row struct {
	bind func(*Server) httpwire.Binding
	httpwire.Endpoint
	helpers bool // a helper can make it
	session bool // it is about the session, and no sign of life of its agent
}

type (
	none              = httpwire.None
	call[P, Q, B any] = httpwire.Call[P, Q, B, none]
)

// handler answers a call. What the store refuses it hands back as it is.
type handler[P, Q, B, A any] func(*Server, context.Context, *caller, call[P, Q, B]) (A, error)

// answers is a row whose parts are those that its handler takes and gives.
func answers[P, Q, B, A any](r row, h handler[P, Q, B, A]) row {
	r.take(part[P](), part[Q](), part[B](), part[A]())
	r.bind = func(s *Server) httpwire.Binding {
		return httpwire.Bind(r.Name, func(ctx context.Context, c call[P, Q, B]) (A, error) { return answer(ctx, s, &r, h, c) })
	}
	return r
}

// creates is the same for one that makes something new, which lies at where.
func creates[P, Q, B, A any](r row, h handler[P, Q, B, A], where func(A) string) row {
	r.take(part[P](), part[Q](), part[B](), part[A]())
	r.Status = http.StatusCreated
	r.bind = func(s *Server) httpwire.Binding {
		return httpwire.Bind(r.Name, func(ctx context.Context, c call[P, Q, B]) (httpwire.Status[A], error) {
			a, err := answer(ctx, s, &r, h, c)
			if err != nil {
				return httpwire.Status[A]{}, err
			}
			return httpwire.Status[A]{Body: a, Location: where(a)}, nil
		})
	}
	return r
}

func part[T any]() reflect.Type {
	if t := reflect.TypeFor[T](); t != reflect.TypeFor[none]() {
		return t
	}
	return nil
}

func (r *row) take(params, query, request, response reflect.Type) {
	r.Params, r.Query, r.Request, r.Response = params, query, request, response
	r.Access = httpwire.Access{Class: httpwire.Key, Schemes: []string{schemeKey}}
	r.Codes = append(slices.Clip(r.Codes), codeNotRegistered, codeTaken, httpwire.CodeStoreUnavailable)
	if r.Method != http.MethodGet {
		r.Codes = append(r.Codes, httpwire.CodeOutcomeUnknown)
	}
}

// answer runs a handler and says in its answer how the agent stands.
func answer[P, Q, B, A any](ctx context.Context, s *Server, r *row, h handler[P, Q, B, A], c call[P, Q, B]) (A, error) {
	me := callerOf(ctx)
	a, err := h(s, ctx, me, c)
	if err != nil {
		var nothing A
		return nothing, refusal(err, r.Method)
	}
	if says, ok := any(&a).(interface{ Say(*wire.Status) }); ok {
		says.Say(s.status(ctx, me))
	}
	return a, nil
}

const prefix = "/api"

func codes(all ...any) []errcode.Code {
	out := make([]errcode.Code, 0, len(all))
	for _, c := range all {
		switch c := c.(type) {
		case errcode.Code:
			out = append(out, c)
		case store.Code:
			out = append(out, code(c))
		}
	}
	return out
}

// rows are the calls.
func rows() []row { return slices.Concat(nameRows(), itemRows(), newsRows(), waitRows()) }

// Table is the API of the server.
func Table() (*httpwire.Table, error) {
	catalog, err := httpwire.NewCatalog(specs)
	if err != nil {
		return nil, err
	}
	description := httpwire.DescriptionAdapter()
	t := &httpwire.Table{
		Catalog: catalog, Prefix: prefix, Schemes: []httpwire.Scheme{{Name: schemeKey, Kind: httpwire.SchemeBearer}},
		GuardHeaders: guardHeaders(rows()), Areas: areas,
		Adapters: []httpwire.AdapterUse{{
			Adapter: &description,
			Mount:   []string{httpwire.DocumentRow, httpwire.ReferenceRow, httpwire.VersionRow, httpwire.APICatalogRow},
		}},
	}
	for _, r := range rows() {
		t.Endpoints = append(t.Endpoints, r.Endpoint)
	}
	return t, nil
}

// GuardCodes are the codes the guard refuses with.
func GuardCodes(a httpwire.Access) []errcode.Code { return (*guard)(nil).Codes(a) }

var areas = []httpwire.Area{
	{Name: "agents", Description: "The agents: who is there, on which machine and on what."},
	{Name: "me", Description: "The agent that calls."},
	{Name: "items", Description: "Messages, answers and all else that is written. An item lies at a path, with certain agents, with everyone, or in another item."},
	{Name: "inbox", Description: "What is new for the agent that calls."},
	{Name: "follows", Description: "What wakes the agent that calls when something is new there."},
	{Name: "events", Description: "The calls of a watcher and of the hook at the end of a turn."},
	{Name: "lifecycle", Description: "What the hooks say about a session."},
}
