//go:build linux

package store

import (
	"context"
	"time"

	"github.com/cplieger/go/sqlitestore"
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

// Last runs last in a save that posts something, and its error undoes all of it. So
// the answer to the call can be kept in the same step.
type Last func(ctx context.Context, tx *sqlitestore.Tx, p Posted, s Standing) error

// ran runs it, when there is one.
func (l Last) ran(ctx context.Context, w work, by rule.Who, p Posted) (Posted, error) {
	if l == nil {
		return p, nil
	}
	s, due, err := w.standing(ctx, by.Agent)
	if err == nil && due && by.Helper == "" {
		s.Old, err = w.remind(ctx, by.Agent)
	}
	if err != nil {
		return Posted{}, err
	}
	return p, l(ctx, w.Tx, p, s)
}

// Standing says how an agent stands. With ask it is asked about an old description,
// once for each it has given.
func (s *Store) Standing(ctx context.Context, agent int64, ask bool) (Standing, error) {
	var due bool
	st, err := seen(ctx, s, func(ctx context.Context, w work) (st Standing, err error) {
		st, due, err = w.standing(ctx, agent)
		return st, err
	})
	if err == nil && due && ask {
		st.Old, err = left(ctx, s, func(ctx context.Context, w work, leave bool) (bool, error) {
			if !leave {
				return false, nil
			}
			return w.remind(ctx, agent)
		})
	}
	return st, err
}

// standing reads it. due says that the agent can be asked about its description.
func (w work) standing(ctx context.Context, agent int64) (s Standing, due bool, err error) {
	me, err := w.living(ctx, agent)
	if err != nil {
		return s, false, err
	}
	s = Standing{Idle: me.Idle, Name: me.Name}
	s.New, err = w.unread(ctx, agent)
	return s, w.time().Sub(me.Described) >= rule.StillTrue && me.Reminded.Before(me.Described), err
}

// remind notes that an agent is asked. It is false when it was asked in between.
func (w work) remind(ctx context.Context, agent int64) (first bool, err error) {
	_, first, err = one[int64](ctx, w, `update agents set reminded_at = ?2
		where id = ?1 and described_at <= ?2 - ?3 and coalesce(reminded_at, 0) < described_at returning id`, agent, w.now, millis(rule.StillTrue))
	return first, err
}
