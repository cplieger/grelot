//go:build linux

package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/cplieger/go/sqlitestore"
	"github.com/cplieger/grelot/internal/protopath"
)

// Agent is an agent as others see it.
type Agent struct {
	Heard     time.Time // its last sign of life
	Described time.Time // when it last said what it does
	Idle      time.Time // since when no message can wake it, zero while one can
	Ended     time.Time // when its name ended, zero while it is there
	Ends      time.Time // when its name ends, and once that is past, until when it can come back

	Name        string
	Description string
	Machine     string
	Tool        string
	Paths       []string // where it works
	Follows     []string
	FollowsItem []int64

	ID        int64
	MachineID int64
}

// gone reports whether nobody can come back to the name.
func (a *Agent) gone(now time.Time) bool { return !a.Ended.IsZero() && !a.Ends.After(now) }

const agentFields = `select a.id, coalesce(a.name, a.last_name), a.description, coalesce(a.machine, 0), coalesce(m.name, ''), coalesce(a.tool, ''),
	a.heard_at, a.described_at, coalesce(a.missed_at, a.asleep_at), a.ended_at, a.ends_at
	from agents a left join machines m on m.id = a.machine `

func scanAgent(r *sql.Rows) (a Agent, err error) {
	var heard, described, idle, ended, ends maybe
	err = r.Scan(&a.ID, &a.Name, &a.Description, &a.MachineID, &a.Machine, &a.Tool, &heard, &described, &idle, &ended, &ends)
	a.Heard, a.Described, a.Idle, a.Ended, a.Ends = heard.Time, described.Time, idle.Time, ended.Time, ends.Time
	return a, err
}

// byName finds who has a name, or had it until a while ago, which nobody else can
// have meanwhile. One that has ended has it as long as it can come back.
func (w work) byName(ctx context.Context, name string) (Agent, bool, error) {
	return sqlitestore.One(ctx, w, scanAgent, agentNamed, name, w.now)
}

// full is an agent with its places, as it sees itself.
func (w work) full(ctx context.Context, id int64) (Agent, error) {
	a, _, err := sqlitestore.One(ctx, w, scanAgent, agentFields+"where a.id = ?", id)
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
		var wakes bool
		if err := r.Scan(&agent, &path, &item, &wakes); err != nil {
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
		}
		return nil
	}, query, args...)
}

// Filter says which agents one asks for. What is not zero has to fit.
type Filter struct {
	Name    string // also one that has ended, while it can come back
	Path    string // works at or follows something there, above it or below
	Machine int64
}

// Who lists the agents that are there, by name.
func (s *Store) Who(ctx context.Context, f Filter) ([]Agent, error) {
	return seen(ctx, s, func(ctx context.Context, w work) ([]Agent, error) {
		if f.Name != "" {
			a, found, err := w.byName(ctx, f.Name)
			if err != nil || !found {
				return nil, err
			}
			all := []Agent{a}
			err = w.places(ctx, all, placesSeen+" and p.agent = ? order by p.path, p.item", a.ID)
			return f.fit(all), err
		}
		all, err := sqlitestore.All(ctx, w, scanAgent, agentFields+"where a.ended_at is null and a.id > 0 order by a.name")
		if err == nil {
			err = w.places(ctx, all, placesSeen+" and a.ended_at is null order by p.path, p.item")
		}
		return f.fit(all), err
	})
}

func (f Filter) fit(all []Agent) []Agent {
	return slices.DeleteFunc(all, func(a Agent) bool {
		there := func(p string) bool { return protopath.Under(p, f.Path) || protopath.Under(f.Path, p) }
		return f.Machine != 0 && a.MachineID != f.Machine ||
			f.Path != "" && !slices.ContainsFunc(a.Paths, there) && !slices.ContainsFunc(a.Follows, there)
	})
}

const (
	agentNamed = agentFields + `where a.id > 0 and a.id in (
			select id from agents where name = ?1
			union all select id from agents where last_name = ?1 and last_until_at > ?2)
		and (a.ended_at is null or a.ends_at > ?2) limit 1`
	// placesSeen are the places of agents as others see them: that an agent follows
	// something sent to certain agents is not for the others.
	placesSeen = `select p.agent, p.path, p.item, p.wakes from places p join agents a on a.id = p.agent
		where (p.item is null or exists(select 1 from items i join items r on r.id = i.root where i.id = p.item and (r.path is not null or r.everyone = 1)))`
	placesOf = "select agent, path, item, wakes from places where agent = ? order by path, item"
)
