//go:build linux

package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/cplieger/go/sqlitestore"
)

// Wake is one wake of an agent.
type Wake struct {
	Mark   string // of the store that gave it
	Number int64  // 0 for none
}

// Wake returns a new wake when the agent of a session is to be woken now, and none
// otherwise. There is no second one until the agent has asked for its inbox: with
// again, for one that nobody got, it is the last one until then. So it is when the store was opened since, and neither the
// agent was heard behind it nor its watcher said that it has it.
func (s *Store) Wake(ctx context.Context, on Session, again bool) (Wake, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (Wake, error) {
		me, err := w.caller(ctx, on)
		if err != nil {
			return Wake{}, err
		}
		wake, _, err := sqlitestore.One(ctx, w, func(r *sql.Rows) (wake Wake, err error) {
			err = r.Scan(&wake.Number, &wake.Mark)
			return wake, err
		}, takeWake, me.ID, w.now, again, w.started)
		return wake, err
	})
}

// Wakes says whether [Store.Wake] would return one now. It notes nothing.
func (s *Store) Wakes(ctx context.Context, on Session, again bool) (bool, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		me, err := w.caller(ctx, on)
		if err != nil {
			return false, err
		}
		_, is, err := one[int64](ctx, w, "select id from agents where "+wakeIsDue, me.ID, w.now, again, w.started)
		return is, err
	})
}

// Newest is a number that grows with each news that wakes an agent, of those it has not read. It is 0 without any.
func (s *Store) Newest(ctx context.Context, agent int64) (int64, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (int64, error) {
		n, _, err := one[int64](ctx, w, newestWake, agent)
		return n, err
	})
}

// Cause is what wakes an agent.
type Cause struct {
	Name   string    // of the agent
	Oldest time.Time // when the oldest of it came
	Item   int64     // the newest of it
	News   int       // how much of it there is
}

// Cause is what wakes the agent of a session now.
func (s *Store) Cause(ctx context.Context, on Session) (Cause, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (c Cause, err error) {
		me, err := w.caller(ctx, on)
		if err != nil {
			return c, err
		}
		var oldest maybe
		_, err = scanned(ctx, w, []any{&c.News, &oldest, &c.Item}, "select count(*), min(n.came_at), coalesce(max(n.item), 0)"+unreadWakes, me.ID)
		c.Name, c.Oldest = me.Name, oldest.Time
		return c, err
	})
}

// Took notes that the watcher of a session has a wake. A wake of another store is none.
func (s *Store) Took(ctx context.Context, on Session, wake Wake) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		_, err := w.life(ctx, on, "update agents set got_wake = ?3 where id = ?1 and wake = ?3 and ?2 > 0 and (select mark from clock) = ?4", wake.Number, wake.Mark)
		return err
	})
}

// Unanswered is the last wake of the agent of a session when its watcher has it and the agent was not heard since, with when that
// was. The time that the server was off does not count, see [work.start]. Without one it is none.
func (s *Store) Unanswered(ctx context.Context, on Session) (wake Wake, since time.Time, err error) {
	wake, err = seen(ctx, s, func(ctx context.Context, w work) (wake Wake, err error) {
		me, err := w.caller(ctx, on)
		var at maybe
		if err == nil {
			_, err = scanned(ctx, w, []any{&wake.Number, &wake.Mark, &at}, unanswered, me.ID)
		}
		since = at.Time
		return wake, err
	})
	return wake, since, err
}

// NoReaction notes that an agent did nothing after a wake. No message can wake it
// then, and its watcher does not keep its name. The caller decides how long to wait.
// It changes nothing when the agent did react, or there was another wake since, and noted is false then.
func (s *Store) NoReaction(ctx context.Context, on Session, wake Wake) (noted bool, err error) {
	return saved(ctx, s, func(ctx context.Context, w work) (bool, error) {
		if err := w.marked(ctx, wake.Mark); err != nil {
			return false, err
		}
		me, err := w.caller(ctx, on)
		if err != nil {
			return false, err
		}
		name, silent, err := one[string](ctx, w, `update agents set missed_at = signalled_at, ends_at = ?2 + ?4
			where id = ?1 and wake = ?3 and missed_at is null and heard_at <= signalled_at returning name`, me.ID, w.now, wake.Number, w.forNames())
		if err == nil && silent {
			w.happened("agents.agent.unanswered", "agent", name)
		}
		return silent, err
	})
}

// Settled reports whether a wake has nothing left to do: the agent had another one
// since, or has read all that wakes it.
func (s *Store) Settled(ctx context.Context, on Session, wake Wake) (bool, error) {
	return seen(ctx, s, func(ctx context.Context, w work) (bool, error) {
		if err := w.marked(ctx, wake.Mark); err != nil {
			return false, err
		}
		me, err := w.caller(ctx, on)
		if err != nil {
			return false, err
		}
		settled, _, err := one[bool](ctx, w, "select wake <> ?2 or not "+newsWakes+" from agents where id = ?1", me.ID, wake.Number)
		return settled, err
	})
}

// Rearm lets an agent be woken anew that has asked for its inbox, when that could only be
// read. until is when it asked: a wake since then stays in force.
func (s *Store) Rearm(ctx context.Context, on Session, until time.Time) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		me, err := w.caller(ctx, on)
		if err != nil {
			return err
		}
		return w.run(ctx, "update agents set signalled_at = null where id = ? and signalled_at <= ?", me.ID, until.UnixMilli())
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

// armed lets the next wake come of an agent that is there, or with leave not set only
// looks for the agent. A wake that was missed is settled with it.
func (w work) armed(ctx context.Context, agent int64, leave bool) error {
	if _, err := w.living(ctx, agent); err != nil || !leave {
		return err
	}
	return w.run(ctx, "update agents set signalled_at = null, missed_at = null where id = ? and signalled_at is not null", agent)
}

const (
	unanswered = `select wake, (select mark from clock), signalled_at from agents
		where id = ? and got_wake = wake and missed_at is null and heard_at <= signalled_at`
	takeWake = `update agents set wake = wake + (signalled_at is null), signalled_at = ?2
		where ` + wakeIsDue + ` returning wake, (select mark from clock)`
	wakeIsDue   = `id = ?1 and (signalled_at is null or ?3 or signalled_at < ?4 and heard_at <= signalled_at and got_wake <> wake) and ` + newsWakes
	newsWakes   = "exists(select 1" + unreadWakes + ")"
	newestWake  = "select coalesce(max(n.id), 0)" + unreadWakes
	unreadWakes = ` from news n join items i on i.id = n.item join items r on r.id = i.root
		where n.agent = ?1 and n.printed_at is null and n.wakes = 1 and ` + readable
)
