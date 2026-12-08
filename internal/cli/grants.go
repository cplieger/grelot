package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/cplieger/grelot/v2/internal/client"
)

// The keyed reservation writes, each read back with grelot reservations.
var (
	keyedReserve = &client.Keyed{Op: "reservations.create", Check: checkReservations}
	keyedRenew   = &client.Keyed{Op: "reservations.renew", Check: checkReservations}
	keyedRelease = &client.Keyed{Op: "reservations.release", Check: checkReservations}
)

const checkReservations = "grelot reservations"

type reserveBody struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
	TTL    string `json:"ttl,omitempty"`
}

func (r *run) reserve(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	ttl := fs.String("ttl", "", "")
	reason := fs.String("reason", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one path: grelot reserve <path> --ttl=<d> --reason <why>")
	}
	canonical, _, err := r.canonical(ctx, rest)
	if err != nil {
		return err
	}
	var got client.Reserved
	body := reserveBody{Path: canonical[0], Reason: *reason, TTL: *ttl}
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/v1/reservations", Body: body, Keyed: keyedReserve}, &got); err != nil {
		return err
	}
	v := &got.Reservation
	fmt.Fprintf(r.Stdout, "grelot: reservation %d held on %s until %s; renew with grelot renew %d --ttl=<d>, release with grelot release %d\n",
		v.ID, safe(v.Path), stamp(v.Expires), v.ID, v.ID)
	return nil
}

func (r *run) release(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || !isID(rest[0]) {
		return usagef(r.verb, "name one reservation id: grelot release <reservation id>, from grelot reservations")
	}
	var got client.ReservationAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodDelete, Path: "/v1/reservations/" + rest[0], Keyed: keyedRelease}, &got); err != nil {
		return err
	}
	v := &got.Reservation
	fmt.Fprintf(r.Stdout, "grelot: reservation %d on %s released\n", v.ID, safe(v.Path))
	return nil
}

func (r *run) reservations(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) > 1 {
		return usagef(r.verb, "name at most one path: grelot reservations [<path>]")
	}
	q := url.Values{}
	if len(rest) == 1 {
		canonical, _, cerr := r.canonical(ctx, rest)
		if cerr != nil {
			return cerr
		}
		q.Set(pathParam, canonical[0])
	}
	var got client.Reservations
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: "/v1/reservations", Query: q}, &got); err != nil {
		return err
	}
	if len(got.Reservations) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no reservation")
		return nil
	}
	for i := range got.Reservations {
		v := &got.Reservations[i]
		fmt.Fprintf(r.Stdout, "reservation %d · %s · @%s%s · until %s · reason: %s%s\n",
			v.ID, safe(v.Path), safe(v.Holder), origin(v.Host, v.Relation), stamp(v.Expires), safe(v.Reason), labelFor(v.Relation))
	}
	return nil
}

type grantBody struct {
	Label string `json:"label"`
	TTL   string `json:"ttl,omitempty"`
}

func (r *run) delegate(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "revoke" {
		return r.revoke(ctx, args[1:])
	}
	fs := flags(r.verb)
	ttl := fs.String("ttl", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one label: grelot delegate <label> --ttl=<d>")
	}
	body := grantBody{Label: rest[0], TTL: *ttl}
	var got client.Granted
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/v1/delegates", Body: body}, &got); err != nil {
		return err
	}
	h := safe(got.Handle)
	fmt.Fprintf(r.Stdout, "grelot: link for @%s, unused until %s:\n  %s\n", h, stamp(got.Expires), safe(got.Link))
	fmt.Fprintln(r.Stdout, "Put this line in the subagent's prompt:")
	fmt.Fprintf(r.Stdout, "  Run `grelot help`, then register with `grelot register --delegate %s --desc <your task>`, prefix every grelot command with `grelot as %s`, never `--self`, and finish with `grelot as %s bye`.\n",
		safe(got.Link), h, h)
	fmt.Fprintln(r.Stdout, "grelot: until the link is used and its delegate has ended, add --self to your own commands, such as grelot --self inbox")
	return nil
}

func (r *run) revoke(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one label: grelot delegate revoke <label>")
	}
	var got client.Revoked
	if err := r.call(ctx, &client.Request{Method: http.MethodDelete, Path: "/v1/delegates/" + url.PathEscape(rest[0])}, &got); err != nil {
		return err
	}
	if got.Link {
		fmt.Fprintf(r.Stdout, "grelot: the unused link %s is revoked\n", safe(rest[0]))
	}
	for _, h := range got.Ended {
		fmt.Fprintf(r.Stdout, "grelot: @%s ended\n", safe(h))
	}
	return nil
}

// as runs a verb as one of this session's delegates.
func (r *run) as(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "--help" || args[0] == "-h") {
		return errHelp
	}
	if len(args) < 2 {
		return usagef(r.verb, "name the handle and the command: grelot as <handle> <command> ...")
	}
	if r.self {
		return usagef(r.verb, "--self acts as this session's own identity and as acts as a delegate: use one")
	}
	verb := args[1]
	fn, ok := verbs[verb]
	if !ok || verb == "as" {
		return usagef(r.verb, "unknown command %q after the handle: grelot help lists the commands", verb)
	}
	r.handle, r.verb = args[0], verb
	return fn(r, ctx, args[2:])
}
