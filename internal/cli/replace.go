package cli

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/ids"
	"github.com/cplieger/grelot/v2/internal/rule"
	"github.com/cplieger/grelot/v2/internal/server"
	"github.com/cplieger/grelot/v2/internal/wire"
)

func (r *run) replace(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	choice := fs.String("choice", "", "")
	fs.BoolVar(&r.jsonOut, "json", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return usagef(r.verb, "name the message and the new subject: grelot replace post:<id>|announcement:<id> <subject>, the new body on stdin")
	}
	ref, err := r.parseRef(rest[0], "post:<id> or announcement:<id>")
	switch {
	case err != nil:
		return err
	case ref.Kind == ids.MessagePoll:
		return usagef(r.verb, "a poll is not replaced: retract it within its hour with grelot retract %s and open a new one", ref)
	case ref.Kind == ids.MessageAnnouncement && *choice != "":
		return usagef(r.verb, "--choice goes only with a ballot: grelot replace post:<id> <subject> --choice=<key>")
	}
	body, err := readBody(r.Stdin)
	if err != nil {
		return err
	}
	b := server.ReplaceBody{Subject: wire.Subject(rest[1]), Body: new(wire.PostText(body))}
	if *choice != "" {
		b.Choice = new(wire.OptionKey(*choice))
	}
	unreached := r.unreached(ctx, ref, body)
	var got server.ReplaceAnswer
	if err := r.call(ctx, &client.Request{Method: http.MethodPost, Path: refPath(ref) + "/replace", Body: &b}, &got); err != nil {
		return err
	}
	if r.jsonOut {
		return r.printJSON(&got)
	}
	again := fmt.Sprintf("%d readers get it again", got.Rearmed)
	if got.Rearmed == 1 {
		again = "1 reader gets it again"
	}
	fmt.Fprintf(r.Stdout, "grelot: %s replaced (thread %d) · %s\n", got.Ref, got.Thread.ID, again)
	if w := got.SecretWarning; w != nil {
		fmt.Fprintln(r.Stdout, secretLine(w, "replaced"))
	}
	switch {
	case !unreached:
	case ref.Kind == ids.MessageAnnouncement:
		fmt.Fprintln(r.Stdout, "grelot: a replace reaches only the announcement's first recipients: to wake everyone, post again to announce opening with @all")
	default:
		fmt.Fprintf(r.Stdout, "grelot: a replace reaches only the post's first recipients: name others in a comment with grelot post --about=post:%d\n", ref.ID)
	}
	return nil
}

// unreached reports whether body opens with a name the message did not
// wake when it was first posted, read from its receipts, since a replace
// delivers to no one new. On a post a new @all always counts: a comment's
// receipts, every one woken, cannot be told from an @all post's. On an
// announcement only @all can open it, unreached unless every recipient was
// woken. Unreadable receipts count as unreached, so the line errs toward
// being said.
func (r *run) unreached(ctx context.Context, ref ids.MessageRef, body string) bool {
	names := rule.OpeningNames(body)
	everyone := slices.Contains(names, rule.Everyone)
	switch {
	case len(names) == 0:
		return false
	case ref.Kind == ids.MessagePost && everyone:
		return true
	case ref.Kind == ids.MessageAnnouncement && everyone:
	case ref.Kind != ids.MessagePost:
		return false
	}
	var got server.ReceiptsAnswer
	if err := r.peek(ctx, &client.Request{Method: http.MethodGet, Path: refPath(ref) + "/receipts"}, &got); err != nil {
		return true
	}
	var woken []string
	for i := range got.Receipts {
		if got.Receipts[i].Woken {
			woken = append(woken, string(got.Receipts[i].Who.Name))
		} else if everyone {
			return true
		}
	}
	if everyone {
		return false
	}
	for _, n := range names {
		if !slices.Contains(woken, n) {
			return true
		}
	}
	return false
}
