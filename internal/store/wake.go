//go:build linux

package store

import (
	"context"

	"github.com/cplieger/grelot/internal/rule"
)

// Wake returns the number of a new wake when the agent of a session is to be woken
// now, and 0 otherwise. There is no second one until the agent has asked for its
// inbox. When the wake does not reach it, call [Store.WakeLost].
func (s *Store) Wake(ctx context.Context, on Session) (int64, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (int64, error) {
		me, err := w.caller(ctx, on)
		if err != nil {
			return 0, err
		}
		wake, _, err := one[int64](ctx, w, takeWake, me.ID, w.now)
		return wake, err
	})
}

// WakeLost takes back a wake that did not reach its agent, unless it is settled or
// there was another since.
func (s *Store) WakeLost(ctx context.Context, on Session, wake int64) error {
	return s.life(ctx, on, "update agents set signalled_at = null, missed_at = null where id = ?1 and wake = ?3 and signalled_at is not null and ?2 > 0", wake)
}

// armed lets the next wake come. A wake that was missed is settled with it.
func (w work) armed(ctx context.Context, agent int64) error {
	if _, err := w.living(ctx, agent); err != nil {
		return err
	}
	return w.run(ctx, "update agents set signalled_at = null, missed_at = null where id = ? and signalled_at is not null", agent)
}

// NoReaction notes that an agent did nothing after a wake. No message can wake it
// then, and its watcher does not keep its name. The caller decides how long to wait.
// It changes nothing when the agent did react, or there was another wake since.
func (s *Store) NoReaction(ctx context.Context, on Session, wake int64) error {
	return s.life(ctx, on, `update agents set missed_at = signalled_at, ends_at = ?2 + ?3
		where id = ?1 and wake = ?4 and missed_at is null and heard_at <= signalled_at`, millis(rule.NameLasts), wake)
}

const takeWake = `update agents set wake = wake + 1, signalled_at = ?2 where id = ?1 and signalled_at is null
			and exists(select 1 from news n join items i on i.id = n.item join items r on r.id = i.root
				where n.agent = ?1 and n.printed_at is null and n.wakes = 1 and ` + readable + `) returning wake`
