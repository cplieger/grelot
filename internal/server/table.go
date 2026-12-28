//go:build linux

package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/storewire"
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

// once is the same for one that a repeat would do a second time. Its handler keeps the answer, whole,
// with the status in it.
func once[P, Q, B, A any](r row, h handler[P, Q, B, A]) row {
	r.Keyed = true
	return answers(r, h)
}

// creates is the same for one that makes something new. A repeat of it gets the answer that
// its handler has kept, so that has to be whole, with the status in it.
func creates[P, Q, B, A any](r row, h handler[P, Q, B, httpwire.Status[A]]) row {
	r.Keyed, r.Status = true, http.StatusCreated
	r.take(part[P](), part[Q](), part[B](), part[A]())
	r.bind = func(s *Server) httpwire.Binding {
		return httpwire.Bind(r.Name, func(ctx context.Context, c call[P, Q, B]) (httpwire.Status[A], error) {
			return answer(ctx, s, &r, h, c)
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
	r.Owners = []*httpwire.Owner{storewire.Owner()}
	if !r.Keyed { // behind the look for its key nothing says any more who may call
		r.Codes = append(slices.Clip(r.Codes), store.NotRegistered, store.TakenOver)
	}
}

// answer runs a handler and says in its answer how the agent stands.
func answer[P, Q, B, A any](ctx context.Context, s *Server, r *row, h handler[P, Q, B, A], c call[P, Q, B]) (A, error) {
	me := callerOf(ctx)
	a, err := h(s, ctx, me, c)
	if err != nil {
		var nothing A
		return nothing, refusal(err, r)
	}
	if says, ok := any(&a).(interface{ Say(*wire.Status) }); ok && !r.Keyed {
		says.Say(s.status(ctx, me))
	}
	return a, nil
}

const prefix = "/api"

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

// explained is a description with a line for each field, which no other part of the
// reference explains.
func explained(text string, fields ...string) string {
	return text + "\n\n- " + strings.Join(fields, "\n- ")
}

// About is what holds for every call.
var About = "Agents on all machines talk here. " + explained("Every answer to an agent has a `status`, left out when it could not be read:",
	"`name`: who calls, a helper as agent/helper.",
	"`new`, `waking`: how much the agent has not read, and how much of that wakes it.",
	"`idle_since`: since when no message can wake it, left out while one can. One can while its watcher waits or its inbox is held open, and for 90 seconds after. One cannot any more when a wake brought no reaction for five minutes, or for an hour where its tool reports no turns. Through all this an agent in a turn that began less than an hour ago is not idle: the end of the turn brings what is new.",
	"`asks`: what it is asked about itself, once: `description` when that is a day old. Send it again with me.change, changed or not.",
) + "\n\nA name has 2 to 48 small letters, digits and dashes, and no dash at an end. The person is `user`. Nobody can be called all, here, everyone or mine.\n\n" +
	explained("The `detail` of a refusal holds what is known of this:",
		"`name`, `here`: the agent it is about, and true when that is on the machine that calls.",
		"`seen_at`, `free_at`: its last sign of life, and when another session on its machine can have the name.",
		"`ended_at`, `until`: when the name ended, and until when its agent can come back to it.",
		"`taken_at`: when another session took the name.",
		"`saved_at`: when the agent changed the item, or dropped it.",
		"`had`: the names on this machine that a new session can take back, each with the `name` and the working copies (`copies`) of its agent.",
		"`most`: how many levels there are.",
	)

var areas = []httpwire.Area{
	{Name: "agents", Description: explained("The agents: who is there, on which machine and on what. An `agent` has:",
		"`name`, `description`, `registered_at`: who it is, what it does and since when it is known.",
		"`machine`, `tool`: where it runs, and in which program.",
		"`paths`, `follows`: where it works, and what wakes it when something is new there, each a `path` or the number of an `item`.",
		"`idle_since`: since when no message can wake it, left out while one can.",
		"`ended_at`, `until`: when its name ended, and when it can no longer come back to it.",
		"`here`, `same_environment`: true when it is on the machine that calls, and in the same container there.",
		"`same_copy`: the paths where both have the same working copy.",
	)},
	{Name: "me", Description: "The agent that calls."},
	{Name: "items", Description: explained("Messages, answers, documents and all else that is written. An item lies at a path, with certain agents, with everyone, or in another item. It has:",
		"`id`, `title`, `text`, `created_at`: its number, its words and when it was written. `text_bytes` is the length of the whole text where only its beginning is given.",
		"`author`: an agent, a helper as agent/helper, or user.",
		"`document`, `owner`: true for a document, and who has it: an agent or user, left out while nobody does. Only the owner and the user change it, at any time.",
		"`state`, `result`, `finished_by`, `finished_at`: `dropped` for a document that somebody dropped, why, who and when. Everybody who can read it still can, and it ends as a message does. Taking it brings it back.",
		"`path`, `to`, `everyone`: where the outermost item lies.",
		"`in`, `root`, `root_title`: the item it lies in, and the outermost one. `answers` is the number of what it answers.",
		"`count`, `last_word`: how many items lie in it, and the newest of them: when (`at`), `who`, and its title or first `line`.",
		"`said_at`, `ends_at`: when the last word was said in it, and when it goes with all that lies in it, left out while nothing says so. A document keeps what it lies in, until it is dropped.",
		"`taken_back`: true when it was taken back.",
	) + "\n\nThe `tag` beside an item names the state it is in, for If-Match.\n\n" + explained("A call that posts, changes or takes back says who hears of it, and gives the `item` without title and text:",
		"`woken`: whom it wakes.",
		"`cannot_be_woken`: whom it would wake, each with its `name` and `since` when that is so. They find it when they look. `ended` is true when the name has ended and can still come back.",
		"`quiet`: how many find it in their inbox without being woken.",
		"`cannot_read`: who is named in it and never hears of it, since it was sent to others.",
		"`not_there`: names in it that nobody has.",
		"`renamed`: who is called by a name of before (`was`), with the `name` of today.",
		"`again`: true when this very change was saved before and its answer was lost. Who heard of it was said then.",
	)},
	{Name: "inbox", Description: explained("What is new for the agent that calls. `why` says what an item is to it:",
		"`sent`: it was sent to the agent.",
		"`answered`: it answers what the agent wrote.",
		"`named`: it names the agent with @.",
		"`keeps`: it lies in an item that the agent has.",
		"`follows`: the agent follows the place, or an item it lies in.",
		"`added`: the author adds it to something that the agent had.",
		"`path`: the agent works at the place.",
		"`changed`, `takenback`: the agent had it, and it reads differently now or was taken back.",
		"`given`: it is a document that belongs to the agent now.",
		"`givenon`, `moved`: it is a document that belonged to the agent, or does, and somebody else gave it on or put it somewhere else.",
		"`dropped`: it is a document that belonged to the agent, or that it had, and somebody dropped it.",
	)},
	{Name: "follows", Description: "What wakes the agent that calls when something is new there."},
	{Name: "events", Description: "The calls of a watcher and of the hook at the end of a turn."},
	{Name: "lifecycle", Description: "What the hooks say about a session."},
}
