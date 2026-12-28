//go:build linux

package store

import (
	"context"
	"database/sql"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// Wake is one wake of an agent.
type Wake struct {
	Mark   string // of the store that gave it
	Number int64  // 0 for none
}

// Wake returns a new wake when the agent of a session is to be woken now, and none
// otherwise. There is no second one until the agent has asked for its inbox. When the
// wake does not reach it, call [Store.WakeLost].
func (s *Store) Wake(ctx context.Context, on Session) (Wake, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Wake, error) {
		me, err := w.caller(ctx, on)
		if err != nil {
			return Wake{}, err
		}
		wake, _, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (wake Wake, err error) {
			err = r.Scan(&wake.Number, &wake.Mark)
			return wake, err
		}, takeWake, me.ID, w.now)
		return wake, err
	})
}

// WakeLost takes back a wake that did not reach its agent, unless it is settled or
// there was another since.
func (s *Store) WakeLost(ctx context.Context, on Session, wake Wake) error {
	return s.ofWake(ctx, on, wake, "update agents set signalled_at = null, missed_at = null where id = ?1 and wake = ?3 and signalled_at is not null and ?2 > 0")
}

// NoReaction notes that an agent did nothing after a wake. No message can wake it
// then, and its watcher does not keep its name. The caller decides how long to wait.
// It changes nothing when the agent did react, or there was another wake since.
func (s *Store) NoReaction(ctx context.Context, on Session, wake Wake) error {
	return s.ofWake(ctx, on, wake, `update agents set missed_at = signalled_at, ends_at = ?2 + ?4
		where id = ?1 and wake = ?3 and missed_at is null and heard_at <= signalled_at`, millis(rule.NameLasts))
}

// ofWake changes the row of the agent of a session, for a wake it had.
func (s *Store) ofWake(ctx context.Context, on Session, wake Wake, query string, more ...any) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		if err := w.marked(ctx, wake.Mark); err != nil {
			return err
		}
		_, err := w.life(ctx, on, query, append([]any{wake.Number}, more...)...)
		return err
	})
}

// Settled reports whether an agent has asked for its inbox since it had a wake, or had
// another one.
func (s *Store) Settled(ctx context.Context, on Session, wake Wake) (bool, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		if err := w.marked(ctx, wake.Mark); err != nil {
			return false, err
		}
		me, err := w.caller(ctx, on)
		if err != nil {
			return false, err
		}
		settled, _, err := one[bool](ctx, w, "select signalled_at is null or wake <> ? from agents where id = ?", wake.Number, me.ID)
		return settled, err
	})
}

// marked refuses a number that was given out before a backup was put back.
func (w work) marked(ctx context.Context, mark string) error {
	same, _, err := one[bool](ctx, w, "select mark = ? from clock", mark)
	if err == nil && !same {
		err = refuse(Restored, Facts{})
	}
	return err
}

// armed lets the next wake come. A wake that was missed is settled with it.
func (w work) armed(ctx context.Context, agent int64) error {
	if _, err := w.living(ctx, agent); err != nil {
		return err
	}
	return w.run(ctx, "update agents set signalled_at = null, missed_at = null where id = ? and signalled_at is not null", agent)
}

const takeWake = `update agents set wake = wake + 1, signalled_at = ?2 where id = ?1 and signalled_at is null
			and exists(select 1 from news n join items i on i.id = n.item join items r on r.id = i.root
				where n.agent = ?1 and n.printed_at is null and n.wakes = 1 and ` + readable + `) returning wake, (select mark from clock)`
