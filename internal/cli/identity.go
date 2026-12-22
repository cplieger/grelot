package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/hook"
	"github.com/cplieger/grelot/v2/internal/proctree"
	"github.com/cplieger/grelot/v2/internal/provider"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func (r *run) register(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths list
	fs.Var(&paths, "paths", "")
	desc := fs.String("desc", "", "")
	ttl := fs.String("ttl", "", "")
	link := fs.String("delegate", "", "")
	takeOver := fs.Bool("take-over", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	var b server.RegisterBody
	if *desc != "" {
		b.Description = new(wire.Text(*desc))
	}
	if *link != "" {
		if len(rest) > 0 || len(paths) > 0 || *ttl != "" || *takeOver {
			return usagef(r.verb, "a delegate registers with --delegate <link> --desc <your task> alone: its name is its handle, it declares no paths, and its lease comes from the grant")
		}
		b.Delegate = new(wire.Link(*link))
		got, serr := r.sendRegister(ctx, &b)
		if serr != nil {
			return serr
		}
		r.registered(got, true, false)
		return nil
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name the identity once: grelot register <name> --paths <path> --desc <what and why> --ttl=<d>")
	}
	b.Name, b.TakeOver = wire.Name(rest[0]), *takeOver
	return r.registerIdentity(ctx, &b, paths, *ttl)
}

// registerIdentity registers b with paths, then renews its lease to ttl
// when one is given, and prints the answer.
func (r *run) registerIdentity(ctx context.Context, b *server.RegisterBody, paths list, ttl string) error {
	lease, err := r.optTTL(ttl)
	if err != nil {
		return err
	}
	canonical, locs, err := r.canonical(ctx, paths)
	if err != nil {
		return err
	}
	b.Paths, b.Where = workPaths(canonical), new(r.placeOf(ctx, locs))
	got, err := r.sendRegister(ctx, b)
	if err != nil {
		return err
	}
	if lease != nil {
		var renewed server.IdentityRow
		if err := r.peek(ctx, &client.Request{Method: http.MethodPost, Path: mePath + "/update", Body: &server.MeUpdateBody{TTLMS: lease}}, &renewed); err != nil {
			return err
		}
		got.row, got.renewed = renewed, true
	}
	if !got.existing {
		r.descSent()
	}
	cfg, _ := r.config()
	if note := client.ProviderNote(r.Providers, r.providerFlag, cfg, client.Shell{Lookup: r.Lookup, Ancestors: proctree.Names(r.tree())}); note != "" {
		fmt.Fprintln(r.Stdout, note)
	}
	r.registered(got, false, !got.existing)
	return nil
}

// mePath is the caller's own identity row.
const mePath = "/api/me"

// codeNotFound is httpwire's code for a row that names nothing, which a
// 404 from something other than grelot's server does not carry.
const codeNotFound = "not_found"

// optTTL is ttlMS of a --ttl=<d> that may be absent, nil when it is.
func (r *run) optTTL(ttl string) (*wire.TTLMS, error) {
	if ttl == "" {
		return nil, nil
	}
	d, err := r.ttlMS(ttl)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// registeredRow is a register's answer: the identity, whether the
// session's live identity was answered unchanged (200, not 201), and
// whether --ttl then renewed its lease.
type registeredRow struct {
	row      server.IdentityRow
	existing bool
	renewed  bool
}

func (r *run) sendRegister(ctx context.Context, b *server.RegisterBody) (*registeredRow, error) {
	a, err := r.client(true)
	if err != nil {
		return nil, err
	}
	var got registeredRow
	resp, err := a.Do(ctx, r.bounded(&client.Request{Method: http.MethodPost, Path: "/api/register", Body: b}), &got.row)
	if err != nil {
		return nil, err
	}
	r.printStatus(resp.Status)
	got.existing = resp.Code == http.StatusOK
	return &got, nil
}

func workPaths(ps []string) wire.Paths {
	out := make(wire.Paths, len(ps))
	for i, p := range ps {
		out[i] = wire.WorkPath(p)
	}
	return out
}

// registered prints a register's or revive's answer: the identity card,
// then for a delegate its handle line and the manual, and for anyone else
// a pointer to the manual and, for a new identity outside a one-shot run,
// the ask to follow or start a thread. Every path to a top-level register
// or revive sends the agent to grelot help first; nothing does for a
// subagent's link.
func (r *run) registered(got *registeredRow, delegate, fresh bool) {
	switch {
	case got.existing && got.renewed:
		fmt.Fprintf(r.Stdout, "grelot: this session already has the identity @%s, returned unchanged; its lease is renewed to the --ttl given\n",
			safe(string(got.row.Name)))
	case got.existing:
		fmt.Fprintf(r.Stdout, "grelot: this session already has the identity @%s, returned unchanged with its lease; run grelot renew --ttl=<d> to extend it\n",
			safe(string(got.row.Name)))
	}
	writeCard(r.Stdout, &got.row, nil)
	fmt.Fprintln(r.Stdout)
	if delegate {
		h := safe(string(got.row.Name))
		fmt.Fprintf(r.Stdout, lineHandle+"\n", h, h)
		fmt.Fprint(r.Stdout, manual)
		return
	}
	fmt.Fprintln(r.Stdout, "grelot: grelot help is the manual, if you have not read it")
	if fresh && !hook.OneShot(r.prov, r.Lookup, r.tree) {
		r.askToFollow()
	}
}

// askToFollow prints lineFollowAThread once for a session that has not
// followed a thread from this client, and records the ask.
func (r *run) askToFollow() {
	s, err := r.session()
	if err != nil {
		return
	}
	m := hook.NewMarks(r.ConfigDir, r.now)
	if m.Has(markFollowed, s) {
		return
	}
	fmt.Fprintln(r.Stdout, lineFollowAThread)
	m.Set(markThreadAsked, s)
}

// followed records that this session's identity followed a thread or
// posted in one, which ends the asks to do either. A delegate's is not
// the session's.
func (r *run) followed() {
	if r.handle != "" {
		return
	}
	if s, err := r.session(); err == nil {
		hook.NewMarks(r.ConfigDir, r.now).Set(markFollowed, s)
	}
}

// lineFollowAThread ends a top-level register or revive of a session that
// follows nothing yet.
const lineFollowAThread = "grelot: you follow no thread yet: run `grelot follow <path>` for one your work depends on, such as a library you use; if none fits, start your work path's thread with a post saying what you work on there"

func (r *run) revive(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	ttl := fs.String("ttl", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef(r.verb, "name at most one identity: grelot revive [<name>] --ttl=<d>")
	}
	b := server.ReviveBody{Where: new(r.machineAndEnvironment(ctx))}
	if len(rest) == 1 {
		b.Name = new(wire.Name(rest[0]))
	}
	if b.TTLMS, err = r.optTTL(*ttl); err != nil {
		return err
	}
	var got server.ReviveAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/revive", Body: &b}, &got); err != nil {
		return err
	}
	if got.Moved {
		fmt.Fprintf(r.Stdout, "grelot: @%s moved to this session\n", safe(string(got.Identity.Name)))
	}
	if n := got.Unread.Wake + got.Unread.Quiet; n > 0 {
		fmt.Fprintf(r.Stdout, "grelot: %d unread: run grelot inbox\n", n)
	}
	r.registered(&registeredRow{row: got.Identity}, false, false)
	return nil
}

// fetchMe reads GET /api/me with q.
func fetchMe(ctx context.Context, api *client.API, q url.Values) (*server.MeAnswer, client.Response, error) {
	var me server.MeAnswer
	resp, err := api.Do(ctx, &client.Request{Method: http.MethodGet, Path: mePath, Query: q}, &me)
	if err != nil {
		return nil, resp, err
	}
	return &me, resp, nil
}

func (r *run) me(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	a, err := r.client(true)
	if err != nil {
		_, noHost := errors.AsType[*provider.DetectError](err)
		ns, noSession := errors.AsType[*provider.NoSessionError](err)
		if noHost || noSession && ns.Env != "" {
			return r.meWithoutSession(ctx, err)
		}
		return err
	}
	me, resp, err := fetchMe(ctx, a, url.Values{})
	if err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(me)
	}
	r.printStatus(resp.Status)
	if me.State == store.StateNone || me.Identity == nil {
		fmt.Fprintln(r.Stdout, "grelot: no identity acts for this session: grelot help says how to register")
		return nil
	}
	writeCard(r.Stdout, me.Identity, me)
	writeMe(r.Stdout, me)
	return nil
}

// meWithoutSession is grelot me in a shell that holds no host session,
// such as a terminal no agent runs in: it checks the server and the token
// with a read any caller may make, then prints why there is no identity
// to show.
func (r *run) meWithoutSession(ctx context.Context, why error) error {
	a, err := r.client(false)
	if err != nil {
		return err
	}
	q := url.Values{limitParam: {"1"}}
	resp, err := a.Do(ctx, r.bounded(&client.Request{Method: http.MethodGet, Path: identitiesPath, Query: q}), nil)
	if err != nil {
		return err
	}
	r.printStatus(resp.Status)
	fmt.Fprintf(r.Stdout, "grelot: the server at %s answers and accepts this token\n", safe(a.Addr()))
	fmt.Fprintln(r.Stdout, noSessionLine(why))
	fmt.Fprintln(r.Stdout, "grelot: run grelot me in your agent's shell for its status line and the register command")
	return nil
}

// noSessionLine says why me has no session to show. A shell where no host
// matched and no provider file failed is a plain terminal, where the
// --provider advice of the detection error is wrong, so it gets its own line.
func noSessionLine(why error) string {
	if d, ok := errors.AsType[*provider.DetectError](why); ok && len(d.Matched) == 0 && len(d.Invalid) == 0 {
		return "grelot: this shell is not an agent's session: no host's session variable is set here"
	}
	line := safe(why.Error())
	if !strings.HasPrefix(line, "grelot") {
		line = "grelot: " + line
	}
	return line
}

func (r *run) set(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	var paths list
	fs.Var(&paths, "paths", "")
	name := fs.String("name", "", "")
	desc := fs.String("desc", "", "")
	ttl := fs.String("ttl", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot set takes only --name, --paths, --desc and --ttl", rest[0])
	}
	var p server.MeUpdateBody
	if *name != "" {
		p.Name = new(wire.Name(*name))
	}
	if *desc != "" {
		p.Description = new(wire.Text(*desc))
	}
	if len(paths) > 0 {
		canonical, locs, cerr := r.canonical(ctx, paths)
		if cerr != nil {
			return cerr
		}
		p.Paths, p.Where = new(workPaths(canonical)), new(r.placeOf(ctx, locs))
	}
	if p.TTLMS, err = r.optTTL(*ttl); err != nil {
		return err
	}
	if p == (server.MeUpdateBody{}) {
		return usagef(r.verb, "name what changes: --name, --paths, --desc or --ttl=<d>")
	}
	got, err := r.updateMe(ctx, &p)
	if err != nil {
		return err
	}
	if p.Description != nil {
		r.descSent()
	}
	writeCard(r.Stdout, got, nil)
	return nil
}

func (r *run) updateMe(ctx context.Context, p *server.MeUpdateBody) (*server.IdentityRow, error) {
	var got server.IdentityRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: mePath + "/update", Body: p}, &got); err != nil {
		return nil, err
	}
	return &got, nil
}

func (r *run) renew(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	ttl := fs.String("ttl", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch {
	case len(rest) > 1:
		return usagef(r.verb, "name at most one reservation: grelot renew [<reservation id>] --ttl=<d>")
	case len(rest) == 1:
		return r.renewReservation(ctx, rest[0], *ttl)
	}
	d, err := r.ttlMS(*ttl)
	if err != nil {
		return err
	}
	got, err := r.updateMe(ctx, &server.MeUpdateBody{TTLMS: &d})
	if err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: @%s renewed for %s\n", safe(string(got.Name)), *ttl)
	return nil
}

func (r *run) renewReservation(ctx context.Context, id, ttl string) error {
	if !isID(id) {
		return usagef(r.verb, "%q is not a reservation id: grelot reservations lists them", id)
	}
	d, err := r.ttlMS(ttl)
	if err != nil {
		return err
	}
	var got server.ReservationRow
	req := &client.Request{Method: http.MethodPost, Path: "/api/reservations/" + id + "/renew", Body: &server.RenewBody{TTLMS: d}, Check: checkReservations}
	if err := r.call(ctx, req, &got); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: reservation %d on %s renewed until %s\n", got.ID, safe(string(got.Path)), stamp(got.Expires))
	return nil
}

func isID(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (r *run) bye(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "grelot bye takes no arguments")
	}
	// The answer's status line is read after the retirement, so it could
	// only ask the agent that just left to register: this line replaces it.
	err = r.peek(ctx, &client.Request{Method: http.MethodDelete, Path: mePath}, nil)
	ae, refused := errors.AsType[*client.APIError](err)
	switch {
	case refused && ae.Code == string(store.CodeHoldsWork):
		return r.listHolds(ctx)
	case refused && ae.HTTP == http.StatusNotFound && ae.Code == codeNotFound:
		fmt.Fprintln(r.Stdout, "grelot: no identity acts for this session: it is already retired, or was never registered")
		return nil
	case err != nil:
		return err
	}
	fmt.Fprintln(r.Stdout, "grelot: identity retired: its delegates ended")
	return nil
}

// listHolds prints, after a bye refused with identity_holds_work, each hold with
// the command that clears it, read from the caller's open tasks and its
// GET /api/me, then fails the command.
func (r *run) listHolds(ctx context.Context) error {
	fmt.Fprintln(r.Stdout, "grelot: nothing was retired: this identity or one of its delegates still holds work")
	tasks, err := everyPage[server.TaskRow](ctx, r, "/api/tasks", url.Values{mineParam: {"true"}, "state": {string(server.StateOpen)}})
	if err != nil {
		return err
	}
	a, err := r.client(true)
	if err != nil {
		return err
	}
	me, _, err := fetchMe(ctx, a, url.Values{})
	if err != nil {
		return err
	}
	for i := range tasks {
		t := &tasks[i]
		fmt.Fprintf(r.Stdout, "T%d %q: grelot work give T%d '@<name>' or grelot work release T%d\n", t.ID, safe(t.Title), t.ID, t.ID)
	}
	for i := range me.Reservations {
		v := &me.Reservations[i]
		fmt.Fprintf(r.Stdout, "reservation %d %s: grelot release %d\n", v.ID, safe(string(v.Path)), v.ID)
	}
	for i := range me.Delegates {
		d := safe(string(me.Delegates[i].Name))
		_, label, _ := strings.Cut(d, "/")
		fmt.Fprintf(r.Stdout, "@%s: grelot as %s work --mine and grelot as %s reservations list its holds, or grelot delegate revoke %s ends it and frees them\n", d, d, d, label)
	}
	if len(tasks)+len(me.Reservations)+len(me.Delegates) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: nothing is held now: run grelot bye again")
	}
	return &exitError{code: exitFailed}
}
