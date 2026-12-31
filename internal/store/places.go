//go:build linux

package store

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/rule"
	"github.com/cplieger/grelot/internal/safetext"
)

// Spot is what an agent can follow: a path with all below it, or an item.
type Spot struct {
	Path string
	Item int64
}

func (p Spot) check() error {
	switch {
	case p.Path == "" && p.Item == 0:
		return invalid("path", errcode.FieldRequired)
	case p.Path != "" && p.Item != 0:
		return invalid("item", errcode.FieldDuplicate)
	case p.Path != "":
		return checkPath("path", p.Path)
	}
	return nil
}

// Follow has what is new there wake the agent.
func (s *Store) Follow(ctx context.Context, agent int64, spot Spot) error {
	if err := spot.check(); err != nil {
		return err
	}
	return s.save(ctx, func(ctx context.Context, w work) error {
		if _, err := w.living(ctx, agent); err != nil {
			return err
		}
		if spot.Item != 0 {
			n, err := w.item(ctx, agent, spot.Item)
			if err == nil && n.Left {
				err = refuse(Over, Facts{})
			}
			if err != nil {
				return err
			}
		}
		return w.run(ctx, "insert into places(agent, path, item, wakes) values(?, ?, ?, 1) on conflict do nothing", agent, orNull(spot.Path), orNull(spot.Item))
	})
}

// Unfollow ends that. What is new where the agent works goes on coming quietly.
func (s *Store) Unfollow(ctx context.Context, agent int64, spot Spot) error {
	if err := spot.check(); err != nil {
		return err
	}
	return s.save(ctx, func(ctx context.Context, w work) error {
		if _, err := w.living(ctx, agent); err != nil {
			return err
		}
		_, found, err := one[int64](ctx, w, "delete from places where agent = ?1 and wakes = 1 and (path = ?2 or item = ?3) returning id", agent, orNull(spot.Path), orNull(spot.Item))
		if err == nil && !found {
			err = refuse(NotFollowed, Facts{})
		}
		return err
	})
}

// Nothing says whether no item lies at a path or below it.
func (s *Store) Nothing(ctx context.Context, at string) (bool, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		from, to := bounds(at)
		none, _, err := one[bool](ctx, w, nothingAt, at, from, to)
		return none, err
	})
}

const nothingAt = "select not exists(select 1 from items indexed by items_path where path >= ?1 and path < ?3 and (path = ?1 or path >= ?2))"

// Place is a path where an agent works.
type Place struct {
	Path string
	// Copy is the working copy it has there, by a text that is the same for
	// everybody in that copy.
	Copy string
	// Repository is what the copy is one of, by a text that is the same for every
	// copy of it.
	Repository string
}

func (p Place) check(field string) error {
	if err := checkPath(field+".path", p.Path); err != nil {
		return err
	}
	if p.Copy != "" {
		if err := oneLine(field+".copy", p.Copy, 64); err != nil {
			return err
		}
	}
	if p.Repository == "" {
		return nil
	}
	switch err := oneLine(field+".repository", p.Repository, 512); {
	case err != nil:
		return err
	case p.Copy == "":
		return invalid(field+".copy", errcode.FieldRequired)
	}
	return nil
}

// repository is the path that stands for the repository p lies in, empty for one that
// lies in none. All of them lie in root.
func (p Place) repository(root string) string {
	rest, below := strings.CutPrefix(p.Path, root+"/")
	if !below {
		return ""
	}
	name, _, _ := strings.Cut(rest, "/")
	return root + "/" + name
}

// workAt makes these the paths an agent works at.
func (w work) workAt(ctx context.Context, agent int64, at []Place) error {
	said := map[string]string{}
	paths, err := w.sections.Paths.Stored(ctx, w.Tx)
	if err != nil {
		return err
	}
	for i, p := range at {
		root, taken := p.repository(paths.Value.Root), Facts{Field: fmt.Sprintf("paths[%d]", i)}
		if p.Repository == "" {
			continue
		}
		if root == "" {
			return invalid(taken.Field+".repository", errcode.FieldUnknown)
		}
		if before, twice := said[root]; twice && before != p.Repository {
			return refuse(RepositoryTaken, taken)
		}
		said[root] = p.Repository
		if err := w.standsFor(ctx, agent, root, p.Repository, taken); err != nil {
			return err
		}
	}
	places := list(at)
	if err := w.run(ctx, "delete from places where agent = ?1 and wakes = 0 and path not in (select value ->> 'Path' from json_each(?2))", agent, places); err != nil {
		return err
	}
	return w.run(ctx, `insert into places(agent, path, copy, wakes) select ?1, value ->> 'Path', nullif(value ->> 'Copy', ''), 0 from json_each(?2) where true
		on conflict(path, agent, wakes) where path is not null do update set copy = excluded.copy`, agent, places)
}

// standsFor notes which repository a path stands for. While somebody else works there
// in a copy of another one, it is refused: both would share all that lies at the path.
func (w work) standsFor(ctx context.Context, agent int64, root, repository string, f Facts) error {
	other, taken, err := one[string](ctx, w, otherRepository, root, repository, agent, root+"/", root+"0")
	if err == nil && taken {
		f.Name = other
		err = refuse(RepositoryTaken, f)
	}
	if err != nil {
		return err
	}
	return w.run(ctx, `insert into repositories(path, address) values(?, ?)
		on conflict do update set address = excluded.address where address <> excluded.address`, root, repository)
}

const otherRepository = `select a.name from repositories r cross join places p join agents a on a.id = p.agent
	where r.path = ?1 and r.address <> ?2 and p.path >= ?1 and p.path < ?5 and (p.path = ?1 or p.path >= ?4)
		and p.copy is not null and p.agent <> ?3 and a.ended_at is null order by a.name limit 1`

func checkPath(field, p string) error {
	switch {
	case len(p) > rule.MaxPath:
		return tooLong(field, rule.MaxPath, errcode.RangeBytes)
	case !protopath.IsCanonical(p), safetext.Line(p) != p:
		return invalid(field, errcode.FieldMalformed)
	}
	return nil
}

// upwards is a path and all above it.
func upwards(p string) []string {
	all := []string{p}
	for p != "/" {
		p = path.Dir(p)
		all = append(all, p)
	}
	return all
}
