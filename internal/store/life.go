//go:build linux

package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/rule"
)

// often is how close two signs of life have to be for the second not to be saved.
const often = 60_000

// Caller finds the agent of a session that asks for something. That is a sign of
// life, and an answer to the wake it had.
func (s *Store) Caller(ctx context.Context, on Session) (Agent, error) {
	due := false
	find := func(ctx context.Context, w work, leave bool) (a Agent, err error) {
		me, err := w.caller(ctx, on)
		switch {
		case err != nil:
			return a, err
		case leave:
			err = w.run(ctx, "update agents set heard_at = ?2, missed_at = null, ends_at = ?2 + ?4 where id = ?1 and "+unheard, me.ID, w.now, often, w.forNames())
		default:
			due, _, err = one[bool](ctx, w, "select "+unheard+" from agents where id = ?1", me.ID, w.now, often)
		}
		if err != nil {
			return a, err
		}
		return w.full(ctx, me.ID)
	}
	a, err := seen(ctx, s, func(ctx context.Context, w work) (Agent, error) { return find(ctx, w, false) })
	if err != nil || !due {
		return a, err
	}
	return left(ctx, s, find)
}

// unheard says that a sign of life at ?2 is to be saved.
const unheard = "(heard_at not between ?2 - ?3 + 1 and ?2 or heard_at <= coalesce(signalled_at, -1) or missed_at is not null)"

// caller is the agent of a session, refused when it has none, or not any more.
func (w work) caller(ctx context.Context, on Session) (Agent, error) {
	me, found, err := w.bySession(ctx, on)
	if err != nil {
		return me, err
	}
	if found && me.Ended.IsZero() {
		return me, nil
	}
	if !found {
		var name string
		var at int64
		taken, err := scanned(ctx, w, []any{&name, &at}, takenFrom, on.Machine, on.ID)
		if err != nil {
			return me, err
		}
		if taken {
			return me, refuse(TakenOver, Facts{Name: name, Taken: time.UnixMilli(at).UTC()})
		}
		had, err := w.toComeBack(ctx, on)
		if err != nil {
			return me, err
		}
		return me, &Error{Code: NotRegistered, Had: had}
	}
	return me, w.ended(me)
}

// toComeBack are the names that a new session can take back, who was there last first. The
// one who asks knows its own working copy, and so which of them was its own.
func (w work) toComeBack(ctx context.Context, on Session) (had []Had, err error) {
	all, err := sqlitestore.All(ctx, w, w.agent, agentsHere, on.Machine, on.Tool, w.now)
	for _, a := range all {
		if err != nil || len(had) == 5 {
			break
		}
		if w.canTake(a, on, a.Name) {
			h := Had{Name: a.Name}
			h.Copies, err = each[string](ctx, w, "select distinct copy from places where agent = ? and copy is not null order by copy limit 4", a.ID)
			had = append(had, h)
		}
	}
	return had, err
}

// Reachable notes that something is there to wake the agent of a session: its
// watcher runs, or a push was taken. That is a sign of life too, unless a wake
// brought no reaction. Like all that is said for a session, it is refused with
// [TakenOver] once the name belongs to another one: its watcher can stop then. It
// returns the agent.
func (s *Store) Reachable(ctx context.Context, on Session) (int64, error) {
	return saved(ctx, s, func(ctx context.Context, w work) (int64, error) {
		return w.life(ctx, on, `update agents set asleep_at = null, ends_at = iif(missed_at is null, ?2 + ?3, ends_at)
			where id = ?1 and (asleep_at is not null or (missed_at is null and ends_at <= ?2 + ?3 - ?4))`, w.forNames(), often)
	})
}

// Unreachable notes that nothing is there any more to wake the agent of a session. over
// says that the session has ended, with the turn that ran in it: nobody reacts to its last
// wake any more, so there is another one when it comes back.
func (s *Store) Unreachable(ctx context.Context, on Session, over bool) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		me, err := w.life(ctx, on, "update agents set "+unwatched+" where id = ?1 and asleep_at is null", w.forNames())
		if err == nil && over {
			err = w.nothingRuns(ctx, me)
		}
		return err
	})
}

// Begin notes that a session has begun: no turn runs in it, and its agent can be woken
// anew. That holds also when nobody could save the end of the one before.
func (s *Store) Begin(ctx context.Context, on Session) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		me, err := w.caller(ctx, on)
		if err != nil {
			return err
		}
		return w.nothingRuns(ctx, me.ID)
	})
}

// nothingRuns ends the turn of an agent and puts its last wake out of force.
func (w work) nothingRuns(ctx context.Context, agent int64) error {
	return w.run(ctx, "update agents set "+turnOver+`, turn_ends_at = null, signalled_at = null
		where id = ?1 and (turn_ends_at is not null or signalled_at is not null)`, agent, w.now, w.forNames())
}

// Turn notes that a turn has begun for the agent of a session, or goes on, and else that
// none runs any more. While one does, for [rule.LongTurn], the agent is not idle.
func (s *Store) Turn(ctx context.Context, on Session, runs bool) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		me, err := w.caller(ctx, on)
		if err != nil {
			return err
		}
		if runs {
			return w.turn(ctx, me.ID, w.now+millis(rule.LongTurn))
		}
		return w.turn(ctx, me.ID, nil)
	})
}

func (w work) turn(ctx context.Context, agent int64, ends any) error {
	return w.run(ctx, "update agents set "+turnOver+", turn_ends_at = ?4 where id = ?1 and turn_ends_at is not ?4", agent, w.now, w.forNames(), ends)
}

// turnOver counts the time of a name from the end of its turn at ?2, or from when that
// counted no longer.
const turnOver = "ends_at = max(ends_at, min(coalesce(turn_ends_at, 0), ?2) + ?3)"

// forNames is how long a name lasts from now on, in milliseconds: no less than to the end of a day that a save has promised.
func (w work) forNames() int64 {
	return max(millis(w.keep.ForNames()), w.reprieve()-w.now)
}

// unwatched is what changes from ?2 on for one that nothing can wake any more.
const unwatched = "asleep_at = ?2, ends_at = iif(missed_at is null, ?2 + ?3, ends_at)"

// life changes the row of the agent of a session. ?1 is the agent and ?2 the time.
func (w work) life(ctx context.Context, on Session, query string, more ...any) (agent int64, err error) {
	me, err := w.caller(ctx, on)
	if err != nil {
		return 0, err
	}
	return me.ID, w.run(ctx, query, append([]any{me.ID, w.now}, more...)...)
}

// Gone is a name that has ended.
type Gone struct {
	Name  string
	Free  []int64   // the open work and the documents that belong to nobody now
	Until time.Time // when its agent can no longer come back
	Agent int64
}

// EndNames ends the names of all who gave no sign for [rule.NameLasts]. Their
// messages, paths and follows wait for them.
func (s *Store) EndNames(ctx context.Context) ([]Gone, error) {
	due, err := seen(ctx, s, func(ctx context.Context, w work) ([]int64, error) {
		if ok, err := w.mayEnd(ctx); err != nil || !ok {
			return nil, err
		}
		keep, err := w.keeping(ctx)
		if err != nil {
			return nil, err
		}
		if keep.Name == 0 { // also those that have an end from before
			return nil, nil
		}
		return each[int64](ctx, w, overNames, w.now, millis(keep.ForNames()))
	})
	if err != nil {
		return nil, err
	}
	all, err := oneByOne(ctx, s, due, func(w work, ctx context.Context, id int64) (Gone, error) {
		if w.spared != 0 { // no name ends while a time that was made shorter can be put right
			return Gone{}, w.run(ctx, "update agents set ends_at = max(ends_at, ?2) where id = ?1 and ended_at is null", id, w.reprieve())
		}
		return w.endName(ctx, id)
	})
	return slices.DeleteFunc(all, func(g Gone) bool { return g.Agent == 0 }), err
}

// Leave ends the name of the agent of a session at once, as its time does.
// last runs last in that save, and gets nobody when the session has no name.
func (s *Store) Leave(ctx context.Context, on Session, last func(context.Context, *sqlitestore.Tx, Gone) error) error {
	return s.save(ctx, func(ctx context.Context, w work) error {
		var g Gone
		me, err := w.life(ctx, on, "update agents set ends_at = ?2, turn_ends_at = null where id = ?1")
		if err == nil {
			g, err = w.endName(ctx, me)
		}
		if _, nobody := errors.AsType[*Error](err); err != nil && !nobody {
			return err
		}
		return last(ctx, w.Tx, g)
	})
}

// endName ends a name when its time is still over.
func (w work) endName(ctx context.Context, id int64) (g Gone, err error) {
	name, over, err := one[string](ctx, w, `update agents set ended_at = ?1, ends_at = ?1 + ?3
		where id = ?2 and ended_at is null and ends_at <= ?1 and (turn_ends_at is null or turn_ends_at + ?4 <= ?1) returning name`,
		w.now, id, millis(w.keep.ForWaits()), w.forNames())
	if err != nil || !over {
		return g, err
	}
	g = Gone{Agent: id, Name: name, Until: at(w.now + millis(w.keep.ForWaits()))}
	err = w.run(ctx, "update names set until_at = ? where agent = ? and until_at is null", g.Until.UnixMilli(), id)
	if err == nil {
		g.Free, err = each[int64](ctx, w, freeOwned, id, w.now)
	}
	if err == nil {
		err = w.waitsFor(ctx, id)
	}
	if err != nil {
		return g, err
	}
	err = w.run(ctx, `insert into moves(item, happened_at, who, what) select value, ?, ?, 'free' from json_each(?)`,
		w.now, id, list(g.Free))
	if err != nil {
		return g, err
	}
	w.happened("agents.name.ended", "agent", name, "freed_ids", append([]int64{}, g.Free...)) // [] and not null
	return g, w.calledAtOnce(ctx, g.Free, id)
}

const (
	freeOwned = `update items set owner = null, begun_at = null, free_at = ?2, told_at = null, freed_by = null
		where owner = ?1 and (state in ('idea', 'open') or document = 1) returning id`
	takenFrom  = "select name, taken_at from agents where machine = ? and before = ? order by taken_at desc limit 1"
	agentsHere = agentFields + "where a.machine = ?1 and a.tool = ?2 and (a.ended_at is null or a.ends_at > ?3) order by a.heard_at desc limit 50"
	// a turn keeps a name as well, and its 24 hours count from when it does no longer
	overNames = "select id from agents where ended_at is null and ends_at <= ?1 and (turn_ends_at is null or turn_ends_at + ?2 <= ?1) order by ends_at limit 1000"
)
