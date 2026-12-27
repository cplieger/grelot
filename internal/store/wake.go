//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Wake reports whether an agent is to be woken now, and counts as the wake when it
// is: there is no second one until the agent has asked for its inbox. When the wake
// does not reach it, call [Store.WakeLost].
func (s *Store) Wake(ctx context.Context, agent int64) (bool, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (bool, error) {
		if _, err := w.living(ctx, agent); err != nil {
			return false, err
		}
		_, due, err := one[int64](ctx, w, `update agents set signalled_at = ?2 where id = ?1 and signalled_at is null
			and exists(select 1 from news n join items i on i.id = n.item join items r on r.id = i.root
				where n.agent = ?1 and n.printed_at is null and n.wakes = 1 and `+readable+`) returning id`, agent, w.now)
		return due, err
	})
}

// WakeLost takes back a wake that did not reach its agent.
func (s *Store) WakeLost(ctx context.Context, agent int64) error {
	return s.save(ctx, func(ctx context.Context, w work) error { return w.armed(ctx, agent) })
}

// armed lets the next wake come.
func (w work) armed(ctx context.Context, agent int64) error {
	if _, err := w.living(ctx, agent); err != nil {
		return err
	}
	return w.run(ctx, "update agents set signalled_at = null where id = ? and signalled_at is not null", agent)
}

// NoReaction notes that an agent did nothing after its wake. No message can wake
// it then, and its watcher does not keep its name. The caller decides how long to
// wait. It changes nothing when the agent did react.
func (s *Store) NoReaction(ctx context.Context, agent int64) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		if _, err := w.living(ctx, agent); err != nil {
			return err
		}
		return w.run(ctx, `update agents set missed_at = signalled_at, ends_at = ?2
			where id = ?1 and missed_at is null and heard_at <= signalled_at`, agent, w.now+millis(rule.NameLasts))
	})
}
