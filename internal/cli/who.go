package cli

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/cplieger/grelot/v2/internal/server"
)

const (
	// pathParam is the query parameter that names a path in grelot form.
	pathParam = "path"
	// identitiesPath lists the server's identities.
	identitiesPath = "/api/v1/identities"
)

func (r *run) who(ctx context.Context, args []string) error {
	fs := flags(r.verb)
	fs.BoolVar(&r.jsonOut, "json", false, "")
	repo := fs.String("repo", "", "")
	path := fs.String("path", "", "")
	holds := fs.String("holds", "", "")
	rest, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return usagef(r.verb, "unexpected %q: grelot who takes only --repo, --path, --holds and --json", rest[0])
	}
	if *holds != "" {
		return r.pathReservations(ctx, *holds)
	}
	under := ""
	switch {
	case *path != "" && *repo != "":
		return usagef(r.verb, "name --repo or --path, not both")
	case *path != "":
		if under, err = r.pathTarget(ctx, *path, threadHint); err != nil {
			return err
		}
	case *repo != "":
		under = "/workspace/" + strings.Trim(*repo, "/")
	}
	if _, err = r.client(false); err != nil {
		return err
	}
	rows, err := everyPage[server.IdentityRow](ctx, r, identitiesPath, url.Values{})
	if err != nil {
		return err
	}
	if under != "" {
		rows = worksUnder(rows, under)
	}
	if r.jsonOut {
		return r.printJSON(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(r.Stdout, "grelot: no identity matches")
		return nil
	}
	for i := range rows {
		writeIdentity(r.Stdout, &rows[i])
	}
	return nil
}

// worksUnder keeps the identities with a work path at, under or above p.
func worksUnder(rows []server.IdentityRow, p string) []server.IdentityRow {
	var out []server.IdentityRow
	for i := range rows {
		for _, w := range rows[i].Paths {
			if overlaps(string(w), p) {
				out = append(out, rows[i])
				break
			}
		}
	}
	return out
}

// overlaps reports whether one of two grelot paths is the other or under
// it.
func overlaps(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// writeIdentity prints one identity's block, with the data label on its
// header line.
func writeIdentity(w io.Writer, id *server.IdentityRow) {
	head := "@" + safe(string(id.Name))
	if id.Parent != nil {
		head += " · delegate of " + refName(*id.Parent)
	}
	fmt.Fprintln(w, head+" · registered "+stamp(id.Created)+dataLabel)
	if id.Description != "" {
		fmt.Fprintf(w, "  description: %s\n", safe(id.Description))
	}
	if len(id.Paths) > 0 {
		paths := make([]string, len(id.Paths))
		for i, p := range id.Paths {
			paths[i] = safe(string(p))
		}
		fmt.Fprintf(w, "  paths: %s\n", strings.Join(paths, ", "))
	}
}
