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
	// Work is how much open work it has had for [rule.StillTrue] or longer. Does that still hold?
	Work int
	// Questions is how many wait for its answer.
	Questions int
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
		err = w.remind(ctx, by.Agent, &s)
	}
	if err != nil {
		return Posted{}, err
	}
	return p, l(ctx, w.Tx, p, s)
}

// Standing says how an agent stands. With ask it is asked about an old description,
// once for each it has given, and about work it has had for long, once a day.
func (s *Store) Standing(ctx context.Context, agent int64, ask bool) (Standing, error) {
	var due bool
	st, err := seen(ctx, s, func(ctx context.Context, w work) (st Standing, err error) {
		st, due, err = w.standing(ctx, agent)
		return st, err
	})
	if err == nil && due && ask {
		return left(ctx, s, func(ctx context.Context, w work, leave bool) (asked Standing, err error) {
			if asked = st; leave {
				err = w.remind(ctx, agent, &asked)
			}
			return asked, err
		})
	}
	return st, err
}

// standing reads it. due says that the agent can be asked about its description or its work.
func (w work) standing(ctx context.Context, agent int64) (s Standing, due bool, err error) {
	me, err := w.living(ctx, agent)
	if err != nil {
		return s, false, err
	}
	s = Standing{Idle: me.Idle, Name: me.Name}
	s.New, err = w.unread(ctx, agent)
	if err == nil {
		s.Questions, _, err = one[int](ctx, w, waitForOne, agent)
	}
	if err == nil && (w.time().Sub(me.Described) < rule.StillTrue || !me.Reminded.Before(me.Described)) {
		due, _, err = one[bool](ctx, w, "select "+oldWork+" > 0 and coalesce(work_asked_at, 0) <= ?2 - ?3 from agents where id = ?1", agent, w.now, millis(rule.StillTrue))
		return s, due, err
	}
	return s, true, err
}

// remind notes that an agent is asked, and about what. That is nothing when it was asked in between.
func (w work) remind(ctx context.Context, agent int64, s *Standing) (err error) {
	_, s.Old, err = one[int64](ctx, w, `update agents set reminded_at = ?2
		where id = ?1 and described_at <= ?2 - ?3 and coalesce(reminded_at, 0) < described_at returning id`, agent, w.now, millis(rule.StillTrue))
	if err == nil {
		s.Work, _, err = one[int](ctx, w, "update agents set work_asked_at = ?2 where id = ?1 and coalesce(work_asked_at, 0) <= ?2 - ?3 and "+oldWork+" > 0 returning "+oldWork, agent, w.now, millis(rule.StillTrue))
	}
	return err
}

const waitForOne = "select count(*) from asked q cross join items i on i.id = q.item where q.who = ? and q.answered_at is null and i.closed_at is null"

// oldWork counts the open work that the agent ?1 has had since ?2 - ?3 or before.
const oldWork = "(select count(*) from items i indexed by items_owner where i.owner = ?1 and i.state = 'open' and " + ownedSince + " <= ?2 - ?3)"
