package cli

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/cplieger/grelot/v2/internal/canon"
	"github.com/cplieger/grelot/v2/internal/client"
	"github.com/cplieger/grelot/v2/internal/where"
)

// noChange is the field value that keeps the identity's current one.
const noChange = "no change"

// canonical is each local path in grelot's form, with where each lies;
// "no change" passes as it is.
func (r *run) canonical(ctx context.Context, locals []string) ([]string, []canon.Location, error) {
	res, err := r.paths()
	if err != nil {
		return nil, nil, err
	}
	out := make([]string, 0, len(locals))
	var locs []canon.Location
	for _, p := range locals {
		if p == noChange {
			out = append(out, p)
			continue
		}
		loc, err := res.Path(ctx, p)
		if err != nil {
			return nil, nil, fmt.Errorf("grelot cannot name the path %s: %w", p, err)
		}
		out = append(out, loc.Canonical)
		locs = append(locs, loc)
	}
	return out, locs, nil
}

// pathTarget is a thread or path argument in grelot form. A number is an id,
// and an empty or relative path naming nothing in a clone is named by the
// working directory alone, so both are refused before anything is sent with
// a message ending on hint of the id, or <n> for a path.
func (r *run) pathTarget(ctx context.Context, p string, hint func(id string) string) (string, error) {
	res, err := r.paths()
	if err != nil {
		return "", err
	}
	why, id := safe(p)+" is an id, not a path", p
	if !isID(p) {
		loc, err := res.Target(ctx, p)
		if !errors.Is(err, canon.ErrStray) {
			if err != nil {
				return "", fmt.Errorf("grelot cannot name the path %s: %w", p, err)
			}
			return loc.Canonical, nil
		}
		why, id = safe(p)+" is relative and names nothing in a clone here", "<n>"
		if p == "" {
			why = "an empty argument names no path"
		}
	}
	return "", usagef(r.verb, "%s: name the path in full, %s/<repo>/...%s", why, r.root, hint(id))
}

// threadHint, postHint and fileHint end pathTarget's refusal for a thread, a
// post's target and a reserved file.
func threadHint(id string) string {
	return fmt.Sprintf("; run grelot history --thread %s to see a thread's path", id)
}

func postHint(id string) string { return " or post to '@name'" + threadHint(id) }

func fileHint(string) string { return "; run grelot path <local path> to convert a local path" }

// placeOf is this session's where with one checkout per repo the
// locations lie in, the first location's working tree winning.
func (r *run) placeOf(ctx context.Context, locs []canon.Location) client.Where {
	w := r.machineAndEnvironment(ctx)
	w.Checkouts = []client.Checkout{}
	for _, loc := range locs {
		c := r.checkoutOf(ctx, loc)
		if c == nil || slices.ContainsFunc(w.Checkouts, func(o client.Checkout) bool { return o.Repo == c.Repo }) {
			continue
		}
		w.Checkouts = append(w.Checkouts, *c)
	}
	return w
}

// checkoutOf is loc's checkout entry, nil outside a clone with a remote or
// where the checkout key can neither be read nor created.
func (r *run) checkoutOf(ctx context.Context, loc canon.Location) *client.Checkout {
	if loc.Clone == nil || loc.Clone.Repo == "" {
		return nil
	}
	id := where.Checkout(ctx, loc.Clone.GitDir, loc.Clone.Toplevel)
	if id == "" {
		return nil
	}
	return &client.Checkout{
		Repo: path.Join(r.root, loc.Clone.Repo), ID: id, Remote: where.Remote(loc.Clone.Remote),
	}
}

// placeHere is this session's where for a command that names no paths: the
// working directory's checkout, when one of paths lies in its repo, since
// the server keeps the entries of every other repo.
func (r *run) placeHere(ctx context.Context, paths []string) client.Where {
	w := r.machineAndEnvironment(ctx)
	w.Checkouts = []client.Checkout{}
	res, err := r.paths()
	if err != nil {
		return w
	}
	wd, err := r.Getwd()
	if err != nil {
		return w
	}
	loc, err := res.Path(ctx, wd)
	if err != nil {
		return w
	}
	c := r.checkoutOf(ctx, loc)
	if c != nil && slices.ContainsFunc(paths, func(p string) bool { return p == c.Repo || strings.HasPrefix(p, c.Repo+"/") }) {
		w.Checkouts = append(w.Checkouts, *c)
	}
	return w
}
