package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/store"
	"github.com/cplieger/grelot/v2/internal/wire"
)

// The keyed reservation writes, each read back with grelot reservations.
var (
	keyedReserve = &client.Keyed{Op: "reservations.create", Check: checkReservations}
	keyedRenew   = &client.Keyed{Op: "reservations.renew", Check: checkReservations}
	keyedRelease = &client.Keyed{Op: "reservations.release", Check: checkReservations}
)

const checkReservations = "grelot reservations"

func (r *run) reserve(ctx context.Context, args []string) error {
	fs := r.jsonFlags()
	ttl := fs.String("ttl", "", "")
	reason := fs.String("reason", "", "")
	task := fs.String("task", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return usagef(r.verb, "name one path: grelot reserve <path> --ttl=<d> --reason <why> [--task T<n>]")
	}
	d, err := r.ttlMS(*ttl)
	if err != nil {
		return err
	}
	p, err := r.pathTarget(ctx, rest[0], fileHint)
	if err != nil {
		return err
	}
	body := server.ReserveBody{Path: wire.WorkPath(p), Reason: wire.Reason(*reason), TTLMS: d}
	if *task != "" {
		id, ok := taskID(*task)
		if !ok {
			return usagef(r.verb, "--task %s is not a task: name it T<n>, as grelot work prints it", safe(*task))
		}
		body.Task = &id
	}
	var got server.ReservationRow
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/reservations", Body: &body, Keyed: keyedReserve}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	fmt.Fprintf(r.Stdout, "grelot: reservation %d held on %s%s until %s; renew with grelot renew %d --ttl=<d>, release with grelot release %d\n",
		got.ID, safe(string(got.Path)), forTask(got.Task), stamp(got.Expires), got.ID, got.ID)
	return nil
}

// forTask is " for T<n>", or "" for a reservation that names no task.
func forTask(t *wire.TaskID) string {
	if t == nil {
		return ""
	}
	return " for T" + strconv.FormatUint(uint64(*t), 10)
}

// ttlMS reads a --ttl=<d> of whole minutes, 1 minute to 24 hours, as the
// milliseconds a reservation or a delegate link takes.
func (r *run) ttlMS(ttl string) (wire.TTLMS, error) {
	d, err := time.ParseDuration(days(ttl))
	if ttl == "" || err != nil || d%time.Minute != 0 || d.Milliseconds() < wire.MinTTLMS || d.Milliseconds() > wire.MaxTTLMS {
		return 0, usagef(r.verb, "--ttl=%s is not a whole number of minutes from 1m to 24h, such as --ttl=30m or --ttl=2h", safe(ttl))
	}
	return wire.TTLMS(d.Milliseconds()), nil
}

func (r *run) release(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || !isID(rest[0]) {
		return usagef(r.verb, "name one reservation id: grelot release <reservation id>, from grelot reservations")
	}
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/reservations/" + rest[0] + "/release", Keyed: keyedRelease}, nil); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: reservation %s released\n", rest[0])
	return nil
}

func (r *run) reservations(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	switch len(rest) {
	case 0:
	case 1:
		return r.pathReservations(ctx, rest[0])
	default:
		return usagef(r.verb, "name at most one path: grelot reservations [<path>]")
	}
	var got server.ReservationsAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: reservationsPath}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	if len(got.Items) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no reservation")
		return nil
	}
	for i := range got.Items {
		writeReservation(r.Stdout, &got.Items[i])
	}
	return nil
}

// reservationsPath lists reservations: the caller's, or with a path every
// one on it and the released rows there.
const reservationsPath = "/api/v1/reservations"

// pathReservations prints every reservation on the path p names, above it
// or under it, then the released rows there with their last holders.
func (r *run) pathReservations(ctx context.Context, p string) error {
	canonical, err := r.pathTarget(ctx, p, fileHint)
	if err != nil {
		return err
	}
	var got server.ReservationsAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodGet, Path: reservationsPath, Query: url.Values{pathParam: {canonical}}}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	if len(got.Items) == 0 && len(got.Released) == 0 {
		fmt.Fprintf(r.Stdout, "grelot: nobody holds %s\n", canonical)
		return nil
	}
	for i := range got.Items {
		writeReservation(r.Stdout, &got.Items[i])
	}
	for i := range got.Released {
		v := &got.Released[i]
		fmt.Fprintf(r.Stdout, "%s: free, last held by %s, %s %s ago%s\n",
			safe(string(v.Path)), previous(&v.LastHolder), freedPhrase[v.Reason], ago(max(0, r.now().Sub(v.FreedSince))), dataLabel)
	}
	return nil
}

// freedPhrase is how a line says why a hold was freed.
var freedPhrase = map[store.FreedReason]string{
	store.FreedReleased: "released", store.FreedExpired: "expired", store.FreedLeaseEnded: "lease ended",
	store.FreedSessionEnded: "session ended", store.FreedDelegateRevoked: "delegate revoked",
}

// previous is a previous holder under its current name with its presence.
func previous(p *server.PreviousHolder) string {
	ref := refName(server.IdentityRef{ID: p.ID, Name: p.Name, Registered: p.Registered})
	switch {
	case p.Presence == server.PresenceDormant && p.DormantSince != nil:
		return ref + " (dormant since " + stamp(*p.DormantSince) + ")"
	case p.Presence == server.PresenceLive:
		return ref + " (live)"
	}
	return ref
}

// writeReservation prints one held reservation on one line.
func writeReservation(w io.Writer, v *server.ReservationRow) {
	fmt.Fprintf(w, "reservation %d · %s%s · %s · until %s · reason: %s%s\n",
		v.ID, safe(string(v.Path)), forTask(v.Task), refName(v.Holder), stamp(v.Expires), safe(v.Reason), dataLabel)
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
	d, err := r.ttlMS(*ttl)
	if err != nil {
		return err
	}
	body := server.DelegateBody{Label: wire.Name(rest[0]), TTLMS: d}
	var got server.DelegateAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/delegates", Body: &body}, &got); err != nil {
		return err
	}
	h := safe(string(got.Handle))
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
	var got server.RevokeAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: "/api/v1/delegates/" + url.PathEscape(rest[0]) + "/revoke"}, &got); err != nil {
		return err
	}
	if got.Link {
		fmt.Fprintf(r.Stdout, "grelot: the unused link %s is revoked\n", safe(rest[0]))
	}
	for _, h := range got.Ended {
		fmt.Fprintf(r.Stdout, "grelot: @%s ended; its tasks and reservations are freed\n", safe(string(h)))
	}
	if !got.Link && len(got.Ended) == 0 {
		fmt.Fprintf(r.Stdout, "grelot: no link or delegate is labelled %s\n", safe(rest[0]))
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
