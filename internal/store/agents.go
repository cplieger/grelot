//go:build linux

package store

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/protopath"
	"github.com/cplieger/grelot/internal/rule"
)

// Agent is an agent as others see it.
type Agent struct {
	Registered time.Time
	Heard      time.Time // its last sign of life
	Described  time.Time // when it last said what it does
	Reminded   time.Time // when it was last asked whether that still holds
	Idle       time.Time // since when no message can wake it, zero while one can
	Ended      time.Time // when its name ended, zero while it is there
	Ends       time.Time // when its name ends, and once that is past, until when it can come back

	Name        string
	Description string
	Machine     string
	Tool        string
	System      string   // which one its machine has, as windows
	Paths       []string // where it works
	OtherCopy   []string // the repositories of which both have a working copy on this machine, each its own
	SameCopy    []string // those where the one who asks has the same working copy
	Follows     []string
	FollowsItem []int64
	Work        []Item // what it has and has not finished, as far as the one who asks can read it

	ID              int64
	MachineID       int64
	Here            bool // on the machine of the one who asks
	SameEnvironment bool // and beside it in the same container, or in none

	environment string
	loose       bool      // no session is it, since the user has moved it
	asleep      time.Time // since when nothing is there to wake it, or a wake brought no reaction
	turnEnds    time.Time // when the turn that runs counts no longer
}

// gone reports whether nobody can come back to the name.
func (a *Agent) gone(now time.Time) bool { return !a.Ended.IsZero() && !a.Ends.After(now) }

const agentFields = `select a.id, a.name, a.description, coalesce(a.machine, 0), coalesce(m.name, ''), coalesce(a.environment, ''), coalesce(a.tool, ''), coalesce(a.system, ''),
	a.created_at, a.heard_at, a.described_at, a.reminded_at, coalesce(a.missed_at, a.asleep_at), a.turn_ends_at, a.ended_at, a.ends_at, a.id > 1 and a.session is null
	from agents a left join machines m on m.id = a.machine `

func (w work) agent(r *sql.Rows) (a Agent, err error) {
	var registered, heard, described, reminded, asleep, turnEnds, ended, ends maybe
	err = r.Scan(&a.ID, &a.Name, &a.Description, &a.MachineID, &a.Machine, &a.environment, &a.Tool, &a.System, &registered, &heard, &described, &reminded, &asleep, &turnEnds, &ended, &ends, &a.loose)
	a.Registered, a.Heard, a.Described, a.Reminded = registered.Time, heard.Time, described.Time, reminded.Time
	a.asleep, a.turnEnds, a.Ended, a.Ends = asleep.Time, turnEnds.Time, ended.Time, ends.Time
	a.Idle = w.idle(a.asleep, a.turnEnds)
	return a, err
}

// idle is since when no message can wake an agent. A turn that runs counts as one who can, and so does for a while the watcher
// that was there before this start.
func (w work) idle(asleep, turnEnds time.Time) time.Time {
	if w.time().Before(turnEnds) || asleep.Equal(at(w.started)) && w.time().Before(asleep.Add(rule.ComesBack)) {
		return time.Time{}
	}
	return asleep
}

// byName finds whom a name leads to: who has it, had it until a while ago, or can
// still come back to it.
func (w work) byName(ctx context.Context, name string) (Agent, bool, error) {
	return sqlitestore.One(ctx, w, w.agent, agentNamed, name, w.now)
}

// full is an agent with its places, as it sees itself.
func (w work) full(ctx context.Context, id int64) (Agent, error) {
	a, _, err := sqlitestore.One(ctx, w, w.agent, agentFields+"where a.id = ?", id)
	if err != nil {
		return a, err
	}
	all := []Agent{a}
	err = w.places(ctx, all, placesOf, id)
	return all[0], err
}

// places puts the rows of a query on places to their agents.
func (w work) places(ctx context.Context, all []Agent, query string, args ...any) error {
	return sqlitestore.Each(ctx, w, func(r *sql.Rows) error {
		var agent int64
		var path sql.Null[string]
		var item sql.Null[int64]
		var wakes, same bool
		var other string
		if err := r.Scan(&agent, &path, &item, &wakes, &same, &other); err != nil {
			return err
		}
		i := slices.IndexFunc(all, func(a Agent) bool { return a.ID == agent })
		if i < 0 {
			return nil
		}
		switch a := &all[i]; {
		case item.Valid:
			a.FollowsItem = append(a.FollowsItem, item.V)
		case wakes:
			a.Follows = append(a.Follows, path.V)
		default:
			a.Paths = append(a.Paths, path.V)
			if same {
				a.SameCopy = append(a.SameCopy, path.V)
			} else if other != "" && !slices.Contains(a.OtherCopy, other) {
				a.OtherCopy = append(a.OtherCopy, other)
			}
		}
		return nil
	}, query, args...)
}

// Filter says which agents one asks for. What is not zero has to fit.
type Filter struct {
	Name string // also one that has ended, while it can come back
	Path string // works at or follows something there, above it or below
	Here bool   // on the machine of the one who asks
	// Machine is the one that asks, for a session without a name.
	Machine int64
}

// Who lists the agents that are there, by name, as reader sees them, or as somebody without a name does, for 0.
func (s *Store) Who(ctx context.Context, reader int64, f Filter) ([]Agent, error) {
	if f.Path != "" {
		if err := checkPath("path", f.Path); err != nil {
			return nil, err
		}
	}
	return seen(ctx, s, func(ctx context.Context, w work) ([]Agent, error) {
		var me Agent
		if f.Here {
			me.MachineID = f.Machine
		}
		if reader != 0 {
			var err error
			if me, err = w.living(ctx, reader); err != nil {
				return nil, err
			}
		}
		all, err := w.seenBy(ctx, reader, f.Name)
		if all = f.fit(me, all); err == nil {
			err = w.workOf(ctx, reader, all)
		}
		return all, err
	})
}

// Beside are those who are at work at a path of an agent, or above or below one, with that path when it is the same for all.
func (s *Store) Beside(ctx context.Context, agent int64) (path string, names []string, err error) {
	var paths []string
	names, err = seen(ctx, s, func(ctx context.Context, w work) ([]string, error) {
		return sqlitestore.All(ctx, w, func(r *sql.Rows) (name string, err error) {
			var at string
			err = r.Scan(&name, &at)
			paths = append(paths, at)
			return name, err
		}, worksBeside, agent)
	})
	if len(slices.Compact(paths)) == 1 {
		path = paths[0]
	}
	return path, names, err
}

// Waiting are the names that have ended and that their agents can still come back to.
func (s *Store) Waiting(ctx context.Context) ([]string, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]string, error) {
		return each[string](ctx, w, "select name from agents where ended_at is not null and ends_at > ? order by name", w.now)
	})
}

// seenBy are the agents that are there, or the one with a name, with the places that
// reader may know of.
func (w work) seenBy(ctx context.Context, reader int64, name string) ([]Agent, error) {
	if name == "" {
		all, err := sqlitestore.All(ctx, w, w.agent, agentFields+"where a.ended_at is null and a.id > 1 order by a.name")
		if err != nil {
			return nil, err
		}
		return all, w.places(ctx, all, placesSeen+" and a.ended_at is null order by p.path, p.item", reader)
	}
	a, found, err := w.byName(ctx, name)
	if err != nil || !found {
		return nil, err
	}
	all := []Agent{a}
	return all, w.places(ctx, all, placesSeen+" and p.agent = ?2 order by p.path, p.item", reader, a.ID)
}

// workOf puts to each agent what it has to do, twenty pieces at most: what it has begun comes first.
func (w work) workOf(ctx context.Context, reader int64, all []Agent) error {
	for i := range all {
		ids, err := each[int64](ctx, w, workOfAgent, reader, all[i].ID)
		if err == nil && len(ids) > 0 {
			all[i].Work, err = w.items(ctx, theseItems, list(ids), lineText)
		}
		if err != nil {
			return err
		}
		slices.SortStableFunc(all[i].Work, func(a, b Item) int { return cmp.Compare(slices.Index(ids, a.ID), slices.Index(ids, b.ID)) })
	}
	return nil
}

// fit says what the agents have in common with me and leaves out who does not fit.
func (f Filter) fit(me Agent, all []Agent) []Agent {
	for i := range all {
		a := &all[i]
		a.Here = me.MachineID != 0 && a.MachineID == me.MachineID
		a.SameEnvironment = a.Here && a.environment != "" && a.environment == me.environment
	}
	return slices.DeleteFunc(all, func(a Agent) bool {
		there := func(p string) bool { return protopath.Under(p, f.Path) || protopath.Under(f.Path, p) }
		return f.Here && !a.Here ||
			f.Path != "" && !slices.ContainsFunc(a.Paths, there) && !slices.ContainsFunc(a.Follows, there)
	})
}

const (
	agentNamed = agentFields + "where a.id = (select agent from names where name = ? and (until_at is null or until_at > ?))"
	// placesSeen are the places of agents as others see them: that an agent follows
	// something sent to certain agents is not for the others.
	placesSeen = `select p.agent, p.path, p.item, p.wakes, exists(select 1 from places m where m.agent = ?1 and m.copy = p.copy),
		coalesce((select ` + repositoryAt + ` from places m join agents me on me.id = m.agent where m.agent = ?1 and me.machine = a.machine and m.copy <> p.copy and p.copy <> ''
			and substr(m.path || '/', 1, length(` + repositoryAt + `) + 1) = ` + repositoryAt + ` || '/' limit 1), '')
		from places p join agents a on a.id = p.agent
		where (p.item is null or exists(select 1 from items i join items r on r.id = i.root where i.id = p.item and (r.path is not null or r.everyone = 1)))`
	worksBeside = `select a.name, min(m.path) from places m cross join places p on p.agent <> m.agent and p.wakes = 0
			and (substr(p.path || '/', 1, length(m.path) + 1) = m.path || '/' or substr(m.path || '/', 1, length(p.path) + 1) = p.path || '/')
		join agents a on a.id = p.agent where m.agent = ? and m.wakes = 0 and a.ended_at is null group by a.id order by a.name`
	workOfAgent = "select i.id from items i indexed by items_owner cross join items r on r.id = i.root where i.owner = ?2 and i.state in ('idea', 'open') and i.owner is not null and " + readable + " order by i.begun_at is null, i.id limit 20"
	placesOf    = "select agent, path, item, wakes, 0, '' from places where agent = ? order by path, item"
)
