package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/cplieger/grelot/v2/internal/client"
)

const filesPath = "/api/files"

// hold tells others that this agent works on a file or folder. It stops
// nobody.
func (r *run) hold(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	why := fs.String("why", "", "")
	d := fs.Duration("for", time.Hour, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 || *why == "" {
		return usagef(r.verb, "name what you hold and why: grelot hold <path> --why <text> [--for=1h]")
	}
	p, err := r.place(ctx, rest[0])
	if err != nil {
		return err
	}
	var got client.HeldFiles
	if err := r.call(ctx, http.MethodPost, filesPath, map[string]any{pathParam: p, "why": *why, "seconds": int(d.Seconds())}, &got); err != nil {
		return err
	}
	fmt.Fprintf(r.Stdout, "grelot: you hold %s until %s; free it with grelot release %s\n", safe(p), stamp(got.Files[0].Until), safe(p))
	return nil
}

func (r *run) release(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	all := fs.Bool("all", false, "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 && !*all || len(rest) > 0 && *all {
		return usagef(r.verb, "name what you free: grelot release <path>, or grelot release --all")
	}
	body := map[string]string{}
	if !*all {
		if body[pathParam], err = r.place(ctx, rest[0]); err != nil {
			return err
		}
	}
	var got struct {
		Paths []string `json:"paths"`
	}
	if err := r.call(ctx, http.MethodPost, filesPath+"/free", body, &got); err != nil {
		return err
	}
	if len(got.Paths) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: you held nothing")
		return nil
	}
	fmt.Fprintf(r.Stdout, "grelot: free again: %s\n", joined(got.Paths))
	return nil
}

func (r *run) held(ctx context.Context, args []string) error {
	rest, err := parse(flags(r.verb), args)
	if err != nil {
		return err
	}
	q := url.Values{}
	for _, a := range rest {
		p, err := r.place(ctx, a)
		if err != nil {
			return err
		}
		q.Add(pathParam, p)
	}
	var got client.HeldFiles
	if err := r.ask(ctx, &client.Request{Method: http.MethodGet, Path: filesPath, Query: q}, &got); err != nil {
		return err
	}
	if len(got.Files) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: nothing is held there")
	}
	for _, f := range got.Files {
		by := "@" + safe(f.By)
		if f.Mine {
			by = "you"
		}
		fmt.Fprintf(r.Stdout, "%s · %s until %s · %s%s\n", safe(f.Path), by, stamp(f.Until), safe(f.Why), dataLabel)
	}
	return nil
}
