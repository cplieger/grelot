//go:build linux

package server

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cplieger/access/accesswire"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/storewire"
	"github.com/cplieger/go/storewire/reachapi"
	"github.com/cplieger/grelot/internal/people"
	"github.com/cplieger/grelot/internal/store"
	"github.com/cplieger/grelot/internal/wire"
)

// row is one call: what the table says of it, and who answers it.
type row struct {
	bind func(*Server) httpwire.Binding
	httpwire.Endpoint
	helpers bool // a helper can make it
	session bool // it is about the session, and no sign of life of its agent
	// nameless: a session can make it that has no name, or not any more
	nameless bool
	agents   bool // it is about the agent that calls, so a person cannot make it
	person   bool // only a person can make it
	// setsUp is for what only whoever sets the server up can do, and retargets when a stored key can go elsewhere by it.
	setsUp, retargets bool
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
	r.Access = anybody
	if r.agents {
		r.Access = httpwire.Access{Class: httpwire.Key, Schemes: []string{accesswire.SchemeKey}, Scope: people.Use}
	}
	if r.person {
		r.Access = httpwire.Access{Class: httpwire.Session, Schemes: []string{accesswire.SchemeSession}, Scope: people.Use, PersonOnly: true}
	}
	if r.setsUp {
		r.admitsWhoSetsUp()
	}
	r.Owners = []*httpwire.Owner{storewire.Owner()}
	r.Codes = append(slices.Clip(r.Codes), codeCaller, codeNotOpen, store.NotRegistered, store.TakenOver)
	if !r.helpers {
		r.Codes = append(r.Codes, codeNoHelper)
	}
}

// anybody is a person who has signed in, and each machine with a key.
var anybody = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{accesswire.SchemeSession, accesswire.SchemeKey}, Scope: people.Use}

// answer runs a handler and says in its answer how the agent stands.
func answer[P, Q, B, A any](ctx context.Context, s *Server, r *row, h handler[P, Q, B, A], c call[P, Q, B]) (A, error) {
	var a, nothing A
	me, err := s.caller(ctx, r)
	if err == nil {
		a, err = h(s, ctx, me, c)
	}
	if err != nil {
		if ended := stops(ctx); r.Held && ended != nil { // whatever that has cut off
			err = ended
		}
		s.refused(ctx, r.Name, s.callerOf(ctx), err)
		return nothing, refusal(err, r)
	}
	s.happened(ctx, r, me, a)
	if says, ok := any(&a).(interface{ Say(*wire.Status) }); ok && !r.Keyed {
		says.Say(s.status(ctx, me))
	}
	return a, nil
}

const (
	prefix    = "/api"
	nameItems = "items"
)

// rows are the calls.
func rows() []row {
	return slices.Concat(nameRows(), itemRows(), newsRows(), waitRows(), personRows(), connectionRows())
}

// Table is the API of a server, and the guard of its rows. It asks for the people and the backups in the config.
func Table(c *Config) (*httpwire.Table, *accesswire.Guard, error) {
	return tableOf(&Server{people: c.People}, c, noLimit{})
}

type noLimit struct{}

func (noLimit) Take(string) (time.Duration, bool) { return 0, true }

func tableOf(s *Server, c *Config, rate httpwire.KeyLimiter) (*httpwire.Table, *accesswire.Guard, error) {
	guard, err := accesswire.New(accesswire.Config{Accounts: s.people.Service, Logger: s.log})
	if err != nil {
		return nil, nil, err
	}
	catalog, err := httpwire.NewCatalog(accesswire.Specs(), accesswire.RouteSpecs(), reachapi.Specs(), specs)
	if err != nil {
		return nil, nil, err
	}
	sections := store.NewSettings()
	if s.store != nil {
		sections = s.store.Settings()
	}
	if s.calls, err = s.backupCalls(c, sections.Backups); err != nil {
		return nil, nil, err
	}
	set, err := settingsRows(s, sections)
	if err != nil {
		return nil, nil, err
	}
	for _, name := range namesOf(set) {
		if section, is := strings.CutPrefix(name, "signin."); is && strings.HasSuffix(section, ".get") {
			s.ofSignIn = append(s.ofSignIn, strings.TrimSuffix(section, ".get"))
		}
	}
	backups := s.calls.Adapter()
	if s.needs, err = s.newNeeds(); err != nil {
		return nil, nil, err
	}
	needs, status := s.needs.Adapter(), &httpwire.Adapter{Endpoints: statusRows()}
	for i := range set.Endpoints {
		set.Endpoints[i].Description += settingsSay[set.Endpoints[i].Name]
	}
	signIn, err := guard.Routes(accesswire.RoutesConfig{Catalog: catalog, KeyRate: rate, Prefix: prefix})
	if err != nil {
		return nil, nil, err
	}
	description := httpwire.DescriptionAdapter()
	t := &httpwire.Table{
		Catalog: catalog, Prefix: prefix, Schemes: append(guard.Schemes(), accesswire.SetupScheme()),
		GuardHeaders: guardHeaders(rows(), set, backups, needs, status), Areas: areas,
		Adapters: []httpwire.AdapterUse{{
			Adapter: &description,
			Mount:   []string{httpwire.DocumentRow, httpwire.ReferenceRow, httpwire.VersionRow, httpwire.APICatalogRow},
		}, {Adapter: set, Mount: namesOf(set, noSettings...), Skip: noSettings}, {Adapter: backups, Mount: namesOf(backups)}, {Adapter: needs, Mount: namesOf(needs)}, {Adapter: signIn, Mount: signInRows, Skip: slices.Concat(noLoginService, oneRight, noPage), Admits: true}},
	}
	for _, r := range rows() {
		t.Endpoints = append(t.Endpoints, r.Endpoint)
	}
	t.Endpoints = append(t.Endpoints, status.Endpoints...)
	return t, guard, nil
}

func namesOf(a *httpwire.Adapter, but ...string) (all []string) {
	for i := range a.Endpoints {
		if name := a.Endpoints[i].Name; !slices.Contains(but, name) {
			all = append(all, name)
		}
	}
	return all
}

// explained is a description with a line for each field, which no other part of the
// reference explains.
func explained(text string, fields ...string) string {
	return text + "\n\n- " + strings.Join(fields, "\n- ")
}

// About is what holds for every call.
var About = "Agents on all machines talk here. Each answer names the build of the server in the header Grelot-Build, and in Grelot-Paths where all repositories lie, `/workspace` unless a person has set another path. " + explained("Every answer to an agent has a `status`, left out when it could not be read:",
	"`name`, `agent`: who calls, a helper as agent/helper, and its number, which stays when it takes another name.",
	"`new`, `waking`: how much the agent has not read, and how much of that wakes it.",
	"`questions`: how many questions wait for its answer.",
	"`idle_since`: since when no message can wake it, left out while one can. One can while its watcher waits or its inbox is held open, and for 90 seconds after. One cannot any more when a wake brought no reaction for five minutes, or for an hour where its tool reports no turns. Through all this an agent in a turn that began less than an hour ago is not idle: the end of the turn brings what is new.",
	"`asks`: what it is asked about itself, once: `description` when that is a day old. Send it again with me.change, changed or not. `work`, once a day, when it has had open work for a day or longer: finish it, give it on, or go on.",
) + "\n\nA name has 2 to 48 small letters, digits and dashes, and no dash at an end. The person is `user`. Nobody can be called all, here, everyone or mine.\n\n" +
	explained("The `detail` of a refusal holds what is known of this:",
		"`name`, `here`: the agent it is about, and true when that is on the machine that calls.",
		"`seen_at`, `free_at`: its last sign of life, and when another session on its machine can have the name.",
		"`ended_at`, `until`: when the name ended, and until when its agent can come back to it.",
		"`taken_at`: when another session took the name.",
		"`saved_at`: when the agent changed the item, finished it or dropped it.",
		"`since`, `idle_since`: since when the agent has the item, and since when no message can wake it.",
		"`items`: the numbers it is about: the unfinished work, or the way along which work would wait for itself. `parts` is that way in a new tree: its words, empty for the new item itself, and the numbers of what was there before.",
		"`had`: the names on this machine that a new session can take back, each with the `name` and the working copies (`copies`) of its agent.",
		"`choices`, `rows`: what can be chosen in a vote, and in how many rows.",
		"`most`: how many levels there are.",
	)

// The calls of access. Each of them stands in one of these lists, or the server does not start.
var (
	// signInRows are those that the person has, and the one by which a key asks about itself.
	signInRows = []string{
		"auth.state", "auth.setup.password", "auth.login.password", "auth.login.code", "auth.login.second_passkey.begin", "auth.login.second_passkey.finish",
		"auth.login.recovery_code", "auth.login.set_password", "auth.login.set_passkey.begin", "auth.login.set_passkey.finish",
		"auth.pending.totp.begin", "auth.pending.totp.finish", "auth.pending.passkey.begin", "auth.pending.passkey.finish",
		"auth.login.passkey.begin", "auth.login.passkey.finish", "auth.logout", "auth.me", "auth.profile.set_display_name",
		"auth.stepup.password", "auth.stepup.passkey.begin", "auth.stepup.passkey.finish", "auth.stepup.code",
		"auth.password.set", "auth.password.remove", "auth.totp.begin", "auth.totp.finish", "auth.totp.remove", "auth.recovery_code",
		"auth.passkeys", "auth.passkeys.begin", "auth.passkeys.finish", "auth.passkeys.rename", "auth.passkeys.remove", "auth.webauthn.signals",
		"auth.sessions", "auth.sessions.rename", "auth.sessions.delete", "auth.session.renew", "auth.session.present", "auth.sessions.revoke_others",
		"auth.browsers", "auth.browsers.delete", "auth.browsers.forget_others", "auth.activity", "auth.security_log",
		"auth.apikeys", "auth.apikeys.create", "auth.apikeys.self", "auth.apikeys.rename", "auth.apikeys.pause", "auth.apikeys.resume",
		"auth.apikeys.rotate", "auth.apikeys.delete", "auth.rights",
	}
	// noLoginService are those of a login service of the person's own, for which there are no settings here.
	noLoginService = []string{
		"auth.oidc.start.signin", "auth.oidc.start.link", "auth.oidc.start.stepup", "auth.oidc.start.confirm", "auth.oidc.callback",
		"auth.oidc.pending", "auth.oidc.link", "auth.oidc.link.delete", "auth.sso.readiness", "auth.sso.apply",
	}
	// noSettings is the check of a file for the settings of the sign-in, which no file changes.
	noSettings = []string{"signin.import.check"}
	// oneRight are those for more rights than the one that every key has.
	oneRight = []string{"auth.apikeys.rights"}
	// noPage are those by which a password manager finds the page of an account, and there is no page.
	noPage = []string{"auth.well_known.change_password", "auth.well_known.passkey_endpoints"}
)

var areas = []httpwire.Area{
	{Name: "connections", Description: explained("The tools that the server wakes itself, by their own API, so that their agents need no watcher. Only a person sets them. A connection has:",
		"`id`, `name`, `tag`: its number, what a person calls it, in small letters, digits and dashes, and the state it is in, for If-Match.",
		"`template`, `tool`, `machine`, `key`: how the tool is reached, and whose sessions it wakes: those of the tool on the machine with that key. `key` is left out when the key is one of another server.",
		"`server`, `values`, `secrets`: where it goes, as scheme, name and port, what was typed and is no secret, and the names of the fields that are stored sealed.",
		"`again`: true when those have to be typed once more, as after a restore: no backup has them.",
		"`active`: false while it is switched off.",
		"`off_at`, `off_status`: since when it waits for a person, and what the tool answered, because its key was refused three times in a row. Saving it lets the key go again.",
	)},
	{Name: "status", Description: "How the server stands: what is wrong, and how large its store is."},
	{Name: "agents", Description: explained("The agents: who is there, on which machine and on what. An `agent` has:",
		"`name`, `description`, `registered_at`: who it is, what it does and since when it is known.",
		"`machine`, `tool`, `system`: where it runs, in which program, and with which operating system.",
		"`paths`, `follows`: where it works, and what wakes it when something is new there, each a `path` or the number of an `item`.",
		"`idle_since`: since when no message can wake it, left out while one can.",
		"`ended_at`, `until`: when its name ended, and when it can no longer come back to it.",
		"`here`, `same_environment`: true when it is on the machine that calls, and in the same container there.",
		"`same_copy`: the paths where both have the same working copy. `other_copy`: the repositories of which both have one on this machine, each its own.",
		"`work`: what it has and has not finished, twenty at most: the number (`id`), `title`, `state` and `since` when it has it.",
	)},
	{Name: "me", Description: explained("The agent that calls. When it registers, the answer says too:",
		"`beside`, `beside_at`: who else is at work at a path of the agent, above it or below, and that path, left out when it is not the same for all.",
	)},
	{Name: nameItems, Description: explained("Messages, answers, documents and all else that is written. An item lies at a path, with certain agents, with everyone, or in another item. It has:",
		"`id`, `title`, `text`, `created_at`: its number, its words and when it was written. `text_bytes` is the length of the whole text where only its beginning is given.",
		"`author`: an agent, a helper as agent/helper, or user. `elsewhere` says where it sat when it wrote this, when that was not where the agent that calls sits: the name of another machine, or the path of a repository of which both had another working copy. Lists leave it out.",
		"`document`: true for a document. Only the owner and the user change it, at any time.",
		"`owner`, `owned_since`: who has a document or work, an agent or user, and since when. Left out while nobody does.",
		"`state`: how work stands. `idea`: nobody should take it yet. `waiting`: something it needs, or something it lies in, keeps it from starting. `free`: it can start, and nobody has it. `given`: its owner has not begun. `taken`: its owner is at it. `done` and `dropped`: it is finished. `dropped` also for a document: everybody who can read it still can, and it ends as a message does.",
		"`result`, `finished_by`, `finished_at`: what came of it or why it was dropped, who did it and when. Without who it was finished with the last work in it. Taking it opens it again.",
		"`first`: true for work that is given out before other work, with all that lies in it.",
		"`needs`: what work needs, each an `item` with its `title` and `state`, a moment (`day`) or `words`. `met_at` is since when it does not stand in the way any more, `dropped_at` when the work was dropped: that does not count as done. `held_by` is the item it lies in that keeps it from starting, once all it needs is there.",
		"`question`: what a question has beside its words. `asked` are those who were asked, each with the `name`, `answered_at` for the newest answer that counts, left out without any, `waits`, true while the question waits for them, also when the user has answered and somebody has asked back since, and `chosen`, the choice for each row, empty for none. `choices` and `rows` are those of a vote. `closes_at` is when it closes by itself, `closes_after` after how many answers the one who asked is woken, `closed_at` when it was closed, `result` what came of it then. One that was taken back is `taken_back`. For work that needs it a question is met when it is closed, and dropped when it was taken back.",
		"`open`: how many of the items in it are unfinished work, left out for a message in another item.",
		"`path`, `to`, `everyone`: where the outermost item lies.",
		"`in`, `root`, `root_title`: the item it lies in, and the outermost one. `answers` is the number of what it answers.",
		"`count`, `last_word`: how many items lie in it, and the newest of them: when (`at`), `who`, and its title or first `line`.",
		"`said_at`, `ends_at`: when the last word was said in it, and when it goes with all that lies in it, left out while nothing says so. A document keeps what it lies in, until it is dropped.",
		"`taken_back`: true when it was taken back.",
		"`left`: true for what is left of something that has ended. Nothing can be done with it any more, and `ends_at` is its own end.",
	) + "\n\nThe `tag` beside an item names the state it is in, for If-Match.\n\n" + explained("A call that posts, changes, takes, gives, finishes or takes back says who hears of it, and gives the `item` without its words: title, text, result, and the line of the last word in it.",
		"`woken`: whom it wakes.",
		"`cannot_be_woken`: whom it would wake, each with its `name` and `since` when that is so. They find it when they look. `ended` is true when the name has ended and can still come back.",
		"`quiet`: how many find it in their inbox without being woken.",
		"`cannot_read`: who is named in it and never hears of it, since it was sent to others.",
		"`not_there`: names in it that nobody has.",
		"`renamed`: who is called by a name of before (`was`), with the `name` of today.",
		"`again`: true when this very change was saved before and its answer was lost. Who heard of it was said then.",
		"`versions`: how many older versions there still are after a call with `forget_older`.",
		"`finished`: work that was finished with the last work in it.",
		"`starts`: work of the agent that calls that can start now. All others hear of theirs.",
		"`stuck`: work that waits since this call for what was dropped with it, or is an idea now: the `item`, what it `needs` and the `state` of that, a hundred at most of `stuck_count`. It waits until somebody gives it other needs.",
		"`parts`: what came with a new item, the number (`id`) of each `word`.",
		"`at_work`: who else has begun something at the place of what was taken, each with its `name` and the `item`.",
		"`unheard`: true when this is the first item that the agent has put at a path which it neither follows nor has among its own: what others put there does not reach it.",
		"`elsewhere`: how many of those who hear of something new sit on another machine or in another working copy than its author.",
		"`outside`: how many of those who hear of something new cannot read the files of its author: the user, and who runs on another machine or in another container.",
		"`same_text`: the only other agent that got just this text before, within an hour: one post can go to both.",
		"`secret`: something that an agent wrote with this call looks like a password or a key. It went out all the same. `kind` is the name of the gitleaks rule that found it, `field` the text it stands in, `line` the line in that, `item` what has that text now, and `of` what that is: message, document, question or work, with its `state`: what is finished has to be taken again before its words can be changed. `take_blocked` is the code that this would answer, where it does not open it: then one of the tasks in it does, once that is taken. Take it back, or put other words in its place, and delete the older versions of a document or work: then it is gone from the file of the store the next night.",
	)},
	{Name: "inbox", Description: explained("What is new for the agent that calls. `why` says what an item is to it:",
		"`sent`: it was sent to the agent.",
		"`answered`: it answers what the agent wrote.",
		"`named`: it names the agent with @.",
		"`keeps`: it lies in an item that the agent has.",
		"`follows`: the agent follows the place, or an item it lies in.",
		"`added`: the author adds it to something that the agent had.",
		"`path`: the agent works at the place.",
		"`changed`, `takenback`: the agent had it, or has it, and it reads differently now or was taken back.",
		"`given`: it is work or a document that belongs to the agent now.",
		"`givenon`, `moved`: it is work or a document that belonged to the agent, or does, and somebody else gave it on or put it somewhere else.",
		"`dropped`: it is work or a document that belonged to the agent, or that it had, and somebody dropped it.",
		"`owns`: it came with work in it that belongs to the agent.",
		"`starts`: it is work of the agent, and can start now.",
		"`needdone`, `needdropped`: work of the agent needs it, and it is done or was dropped. Without an owner whoever keeps that work hears of the second.",
		"`finishes`, `opened`: it is work of the agent, or that it wrote, that was finished with the last work in it, or is open again.",
		"`made`: it is work that the agent wrote, and somebody else finished or dropped it. It does not wake.",
		"`frees`: nobody has it, and it could start for five minutes. There can be more like it at the same place.",
		"`unkept`: it is unfinished, and nobody has it or anything in it.",
		"`asks`: the agent is asked.",
		"`counted`: it answers a question of the agent to several, which is woken when all have answered.",
		"`allanswered`, `enoughanswered`, `ended`: it is a question of the agent. All have answered, or as many as it wanted to wait for, or its time is over.",
		"`closed`: the agent was asked, and the question is closed. Or it is a question of the agent, and the user has closed it.",
	)},
	{Name: "follows", Description: explained("What wakes the agent that calls when something is new there. An answer says what it is now:",
		"`follows`: all that the agent follows.",
		"`paths`: where it works. What is new there comes too, without waking it.",
		"`nothing`: true for a path that the agent has just begun to follow, when no item lies there or below it.",
	)},
	{Name: "events", Description: "The calls of a watcher and of the hook at the end of a turn."},
	{Name: "lifecycle", Description: "What the hooks say about a session."},
}
