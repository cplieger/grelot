//go:build linux

package store

import (
	"context"
	"time"

	"github.com/cplieger/grelot/internal/rule"
)

// Standing is what each answer to an agent begins with.
type Standing struct {
	Idle time.Time // since when no message can wake it, zero while one can
	Name string
	New  Unread
	// Old: what it says about itself is [rule.StillTrue] old. Does it still hold?
	Old bool
}

// Standing says how an agent stands. With ask it is asked about an old description,
// once for each it has given.
func (s *Store) Standing(ctx context.Context, agent int64, ask bool) (Standing, error) {
	var old bool
	st, err := seen(ctx, s, func(ctx context.Context, w work) (Standing, error) {
		me, err := w.living(ctx, agent)
		if err != nil {
			return Standing{}, err
		}
		old = ask && w.time().Sub(me.Described) >= rule.StillTrue && me.Reminded.Before(me.Described)
		n, err := w.unread(ctx, agent)
		return Standing{Idle: me.Idle, Name: me.Name, New: n}, err
	})
	if err != nil || !old {
		return st, err
	}
	st.Old, err = saved(ctx, s, func(ctx context.Context, w work) (first bool, err error) {
		_, first, err = one[int64](ctx, w, `update agents set reminded_at = ?2
			where id = ?1 and described_at <= ?2 - ?3 and coalesce(reminded_at, 0) < described_at returning id`, agent, w.now, millis(rule.StillTrue))
		return first, err
	})
	return st, err
}
