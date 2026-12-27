//go:build linux

package store

import (
	"context"
	"path"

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
	if (p.Path == "") == (p.Item == 0) {
		return refuse(Invalid, "follow a path or the number of an item")
	}
	if p.Path != "" {
		return checkPath(p.Path)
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
			if _, err := w.item(ctx, agent, spot.Item); err != nil {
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
			err = refuse(NotFound, "you do not follow this. `grelot who @<your name>` says what you follow")
		}
		return err
	})
}

// workAt makes these the paths an agent works at.
func (w work) workAt(ctx context.Context, agent int64, paths []string) error {
	at := list(paths)
	if err := w.run(ctx, "delete from places where agent = ?1 and wakes = 0 and path not in (select value from json_each(?2))", agent, at); err != nil {
		return err
	}
	return w.run(ctx, "insert into places(agent, path, wakes) select ?1, value, 0 from json_each(?2) where true on conflict do nothing", agent, at)
}

func checkPath(p string) error {
	if !protopath.IsCanonical(p) || len(p) > rule.MaxPath || safetext.Line(p) != p {
		return refuse(Invalid, "%q is no path here: write it whole, such as /workspace/<repository>/<folder>, with at most %d bytes", p, rule.MaxPath)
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
